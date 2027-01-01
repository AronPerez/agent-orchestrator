#!/usr/bin/env bash
# Measures a saved copy of ao.db without changing it: table and index sizes,
# free pages, and raw provider event counts by age. Prints no row contents and
# no paths, also not in an error.
#
#   scripts/measure-ao-db.sh <copy of ao.db>
#
# Exit status: 0 measured, 1 a query failed or something changed, 2 refused.
set -euo pipefail
export LC_ALL=C

db="${1:-}"
if [ $# -ne 1 ] || [ ! -f "$db" ] || [ -L "$db" ]; then
	echo "usage: ${0##*/} <copy of ao.db> (a regular file)" >&2
	exit 2
fi
folder="$(cd "$(dirname "$db")" 2>/dev/null && pwd -P)" || folder=""
if [ -z "$folder" ] || [ ! -r "$folder" ] || [ ! -r "$db" ]; then
	echo "refused: no permission to read the file or its folder" >&2
	exit 2
fi
db="$folder/$(basename "$db")"
for suffix in -wal -shm -journal; do
	if [ -e "$db$suffix" ]; then
		echo "refused: a $suffix file is next to the database, so a service may be using it" >&2
		exit 2
	fi
done

if ! work="$(mktemp -d "${TMPDIR:-/tmp}/measure-ao-db.XXXXXX" 2>/dev/null)"; then
	echo "refused: cannot create a temp folder" >&2
	exit 2
fi
trap 'rm -rf "$work"' EXIT
export SQLITE_TMPDIR="$work"

state() {
	stat -f 'size=%z changed=%Fm inode=%i' "$1" 2>/dev/null ||
		stat -c 'size=%s changed=%.9Y inode=%i' "$1" 2>/dev/null
}
snapshot() {
	state "$db"
	state "$folder"
	ls -lAn "$folder" 2>/dev/null
}
snapshot >"$work/before"
echo "file before: $(head -1 "$work/before")"

uri="file:$(printf '%s' "$db" | sed 's/%/%25/g; s/?/%3f/g; s/#/%23/g')?mode=ro&immutable=1"
failed=0
query() {
	echo
	echo "== $1"
	if ! sqlite3 -batch -init /dev/null -header -column "$uri" "$2" 2>"$work/error"; then
		# sqlite3 can name the file in its error, so only known reasons are printed.
		reason="$(grep -Eo -m1 'no such (column|table|function|module): [A-Za-z_.]+|unable to open database file|file is not a database|database disk image is malformed|disk I/O error|database or disk is full|unrecognized token|syntax error' "$work/error" | head -1)" || true
		echo "not available: ${reason:-the query failed}"
		failed=1
	fi
}

query "pages" "
SELECT page_count AS pages, page_size, freelist_count AS free_pages,
       auto_vacuum, round(page_count * page_size / 1e9, 3) AS gb
FROM pragma_page_count, pragma_page_size, pragma_freelist_count, pragma_auto_vacuum;"

query "tables and indexes, largest first" "
SELECT name, pageno AS pages, round(pgsize / 1048576.0, 1) AS mib,
       round(100.0 * unused / pgsize, 1) AS unused_pct
FROM dbstat WHERE aggregate = TRUE ORDER BY pgsize DESC LIMIT 40;"

# cleared: contents already removed. ended_7d: contents kept, session ended 7 or
# more days ago. prunable: of those, the ones the service's own rule accepts.
# no_id: events without a provider id, except turn.completed. deletable: of
# those, the ones the same rule accepts, cleared or not.
query "raw provider events by age, counted back from the newest event" "
WITH ref AS MATERIALIZED (
    SELECT substr(max(received_at), 1, 19) AS newest FROM conversation_provider_events
), ended AS MATERIALIZED (
    SELECT id, terminated_at FROM sessions, ref
    WHERE is_terminated = 1 AND terminated_at <= datetime(newest, '-7 days')
), ok AS MATERIALIZED (
    SELECT branch.id AS branch_id, convo.id AS conversation_id, owner.id AS session_id,
           owner.terminated_at, reviewer.id AS review_id
    FROM sessions AS owner
    CROSS JOIN ref
    JOIN conversation_branches AS branch ON branch.session_id = owner.id
    JOIN conversations AS convo ON convo.id = branch.conversation_id
    LEFT JOIN review AS reviewer ON reviewer.id = convo.review_id
    WHERE owner.is_terminated = 1 AND owner.activity_state = 'exited'
      AND owner.is_task_preparation = 0 AND owner.hibernated_at IS NULL
      AND owner.move_started = '' AND owner.moved_to = ''
      AND owner.terminated_at <= datetime(ref.newest, '-7 days')
      AND ((convo.scope = 'session' AND convo.session_id = owner.id
              AND convo.current_session_id = owner.id AND branch.review_id IS NULL)
          OR (convo.scope = 'review' AND convo.current_review_id = reviewer.id
              AND branch.review_id = reviewer.id AND reviewer.session_id = owner.id
              AND reviewer.is_archived = 1 AND reviewer.reviewer_activity_state = 'exited'
              AND reviewer.reviewer_handle_id = '' AND reviewer.reviewer_launch_id = ''
              AND reviewer.controller_generation = ''
              AND NOT EXISTS (SELECT 1 FROM review_run AS run WHERE run.session_id = owner.id
                  AND run.status IN ('queued', 'launching', 'running', 'cancelling'))))
      AND CASE WHEN convo.account_json IS NULL THEN TRUE
               WHEN json_valid(convo.account_json) THEN json_type(convo.account_json) = 'object'
                   AND json_extract(convo.account_json, '\$.reauthRequiredAt') IS NULL
                   AND COALESCE(json_extract(convo.account_json, '\$.reauthReason'), '') = ''
               ELSE FALSE END
      AND EXISTS (SELECT 1 FROM conversation_branches AS active
          WHERE active.id = convo.active_branch_id AND active.conversation_id = convo.id
            AND active.session_id = owner.id AND active.review_id IS branch.review_id)
      AND NOT EXISTS (SELECT 1 FROM conversation_branches AS other
          WHERE other.conversation_id = convo.id
            AND (other.session_id IS NOT owner.id OR other.review_id IS NOT branch.review_id))
      AND NOT EXISTS (SELECT 1 FROM conversation_turns AS turn
          WHERE turn.conversation_id = convo.id AND turn.state IN ('queued', 'running'))
      AND NOT EXISTS (SELECT 1 FROM session_interface_transitions AS step
          WHERE step.session_id = owner.id AND step.phase NOT IN ('completed', 'failed', 'cancelled'))
      AND NOT EXISTS (SELECT 1 FROM session_worktrees AS saved WHERE saved.session_id = owner.id)
      AND NOT EXISTS (SELECT 1 FROM session_version_moves AS move WHERE move.session_id = owner.id)
), event AS (
    SELECT julianday(newest) - julianday(substr(e.received_at, 1, 19)) AS age,
           e.payload_json IN ('null', '{}') AS cleared,
           ended.id IS NOT NULL AS ended,
           e.provider_event_id = '' AND e.method <> 'turn.completed' AS no_id,
           ok.branch_id IS NOT NULL AND substr(e.received_at, 1, 19) <= ok.terminated_at
               AND (e.review_id IS NULL OR e.review_id = ok.review_id) AS accepted
    FROM conversation_provider_events AS e CROSS JOIN ref
    LEFT JOIN ended ON ended.id = e.session_id
    LEFT JOIN ok ON ok.branch_id = e.branch_id AND ok.conversation_id = e.conversation_id
        AND ok.session_id = e.session_id
)
SELECT CASE WHEN age IS NULL THEN 'no valid time'
            WHEN age < 7 THEN printf('%d to %d days', age, CAST(age AS INTEGER) + 1)
            WHEN age < 14 THEN '7 to 14 days' WHEN age < 30 THEN '14 to 30 days'
            ELSE '30 days or more' END AS age_bucket,
       count(*) AS rows, sum(cleared) AS cleared,
       sum(NOT cleared AND ended) AS ended_7d,
       sum(NOT cleared AND ended AND accepted AND age >= 7) AS prunable,
       sum(no_id) AS no_id, sum(no_id AND accepted AND age >= 7) AS deletable
FROM event GROUP BY 1 ORDER BY min(age);"

snapshot >"$work/after"
echo
echo "file after:  $(head -1 "$work/after")"
if ! cmp -s "$work/before" "$work/after"; then
	echo "CHANGED: the file or its folder is not as it was before the run" >&2
	exit 1
fi
echo "unchanged: size, change time and folder listing are the same"
exit "$failed"
