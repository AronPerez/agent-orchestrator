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
# A failed command, or bash itself, can name a file in its error. So only the
# messages this script writes to 3 reach the error output.
exec 3>&2 2>/dev/null
trap 'echo "stopped: a command failed unexpectedly" >&3; exit 1' ERR

db="${1:-}"
if [ $# -ne 1 ] || [ ! -f "$db" ] || [ -L "$db" ]; then
	echo "usage: ${0##*/} <copy of ao.db> (a regular file)" >&3
	exit 2
fi
folder="$(cd "$(dirname "$db")" && pwd -P)" || folder=""
if [ -z "$folder" ] || [ ! -r "$folder" ] || [ ! -r "$db" ]; then
	echo "refused: no permission to read the file or its folder" >&3
	exit 2
fi
db="$folder/$(basename "$db")"
for suffix in -wal -shm -journal; do
	if [ -e "$db$suffix" ]; then
		echo "refused: a $suffix file is next to the database, so a service may be using it" >&3
		exit 2
	fi
done

if ! work="$(mktemp -d "${TMPDIR:-/tmp}/measure-ao-db.XXXXXX")"; then
	echo "refused: cannot create a temp folder" >&3
	exit 2
fi
trap 'rm -rf "$work"' EXIT
export SQLITE_TMPDIR="$work"

# The two stats share no format option, and GNU stat -f prints the path. So the
# system decides once, and only a line of the expected form is accepted.
if [ "$(uname -s)" = Darwin ]; then
	stat_line=(/usr/bin/stat -f 'size=%z changed=%Fm inode=%i')
else
	stat_line=(stat -c 'size=%s changed=%.9Y inode=%i')
fi
state() {
	local line
	line="$("${stat_line[@]}" "$1")" || return 1
	[[ "$line" =~ ^size=[0-9]+\ changed=[0-9]+\.[0-9]+\ inode=[0-9]+$ ]] && echo "$line"
}
snapshot() {
	state "$db" && state "$folder" && ls -lAn "$folder"
}
if ! snapshot >"$work/before"; then
	echo "refused: cannot read the size and change time of the file and its folder" >&3
	exit 2
fi
read -r line <"$work/before"
echo "file before: $line"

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

# Which condition of the service's rule keeps old contents. Only events 7 or more
# days old with contents. "refused" counts events a condition refuses, "only"
# those no other condition refuses. Below that, each event counts once, under
# "exactly" the conditions that refuse it.
query "why old contents are kept: events refused by each condition of the rule, by age in days" "
WITH newest AS MATERIALIZED (
    SELECT substr(max(received_at), 1, 19) AS at FROM conversation_provider_events
), ref AS MATERIALIZED (
    SELECT at, datetime(at, '-7 days') AS week_ago FROM newest
), event AS (
    SELECT e.session_id, e.conversation_id, e.branch_id, e.review_id, substr(e.received_at, 1, 19) AS received,
           julianday(ref.at) - julianday(substr(e.received_at, 1, 19)) AS age
    FROM conversation_provider_events AS e CROSS JOIN ref
    WHERE e.payload_json NOT IN ('null', '{}')
), part AS MATERIALIZED (
    SELECT session_id, conversation_id, branch_id, review_id, received > owner.terminated_at AS late,
           sum(age < 14) AS d7, sum(age >= 14 AND age < 30) AS d14, sum(age >= 30) AS d30
    FROM event LEFT JOIN sessions AS owner ON owner.id = event.session_id
    WHERE age >= 7 GROUP BY 1, 2, 3, 4, 5
), checked AS MATERIALIZED (
    SELECT d7, d14, d30, (SELECT json_group_array(column1) FILTER (WHERE column2) FROM (VALUES
        ('session row missing', owner.id IS NULL),
        ('session open, active in the last 7 days', owner.is_terminated = 0
            AND substr(owner.activity_last_at, 1, 19) > week_ago),
        ('session open, quiet for 7 days or more', owner.is_terminated = 0
            AND (substr(owner.activity_last_at, 1, 19) > week_ago) IS NOT 1),
        ('session ended but not marked exited', owner.is_terminated = 1 AND owner.activity_state <> 'exited'),
        ('task preparation', owner.is_task_preparation <> 0),
        ('asleep', owner.hibernated_at IS NOT NULL),
        ('move started', owner.move_started <> ''),
        ('moved', owner.moved_to <> ''),
        ('no end time, last change under 7 days ago', owner.is_terminated = 1 AND owner.terminated_at IS NULL
            AND substr(owner.updated_at, 1, 19) > week_ago),
        ('no end time, last change 7 or more days ago', owner.is_terminated = 1 AND owner.terminated_at IS NULL
            AND (substr(owner.updated_at, 1, 19) > week_ago) IS NOT 1),
        ('ended under 7 days ago', owner.is_terminated = 1 AND owner.terminated_at > week_ago),
        ('end time malformed', owner.is_terminated = 1 AND owner.terminated_at IS NOT NULL
            AND strftime('%Y-%m-%d %H:%M:%S', owner.terminated_at) IS NOT owner.terminated_at),
        ('event after the end', late),
        ('project chat, now held by another session', convo.scope = 'project'
            AND convo.current_session_id IS NOT owner.id),
        ('project chat, still held by this session', convo.scope = 'project' AND convo.current_session_id = owner.id),
        ('review not archived', convo.scope = 'review' AND reviewer.is_archived IS NOT 1),
        ('review not fully stopped', convo.scope = 'review' AND (convo.current_review_id IS NOT reviewer.id
            OR reviewer.session_id IS NOT owner.id OR reviewer.reviewer_activity_state IS NOT 'exited'
            OR reviewer.reviewer_handle_id IS NOT '' OR reviewer.reviewer_launch_id IS NOT ''
            OR reviewer.controller_generation IS NOT '')),
        ('review run open', convo.scope = 'review' AND EXISTS (SELECT 1 FROM review_run AS run
            WHERE run.session_id = owner.id AND run.status IN ('queued', 'launching', 'running', 'cancelling'))),
        ('chat detached from its session', convo.scope = 'session'
            AND (convo.session_id IS NOT owner.id OR convo.current_session_id IS NOT owner.id)),
        ('branch owner missing or different', branch.id IS NULL OR branch.session_id IS NOT owner.id
            OR (convo.scope = 'session' AND (branch.review_id IS NOT NULL OR part.review_id IS NOT NULL))
            OR (convo.scope = 'review' AND (branch.review_id IS NOT reviewer.id
                OR COALESCE(part.review_id, reviewer.id) IS NOT reviewer.id))),
        ('active branch of another owner', NOT EXISTS (SELECT 1 FROM conversation_branches AS active
            WHERE active.id = convo.active_branch_id AND active.conversation_id = convo.id
              AND active.session_id = owner.id AND active.review_id IS branch.review_id)),
        ('other branch of another owner', EXISTS (SELECT 1 FROM conversation_branches AS other
            WHERE other.conversation_id = convo.id AND other.id NOT IN (part.branch_id, convo.active_branch_id)
              AND (other.session_id IS NOT owner.id OR other.review_id IS NOT branch.review_id))),
        ('login needed', CASE WHEN convo.account_json IS NULL THEN 0
            WHEN json_valid(convo.account_json) THEN (json_type(convo.account_json) = 'object'
                AND json_extract(convo.account_json, '\$.reauthRequiredAt') IS NULL
                AND COALESCE(json_extract(convo.account_json, '\$.reauthReason'), '') = '') IS NOT 1
            ELSE 1 END),
        ('turn queued', EXISTS (SELECT 1 FROM conversation_turns AS turn
            WHERE turn.conversation_id = convo.id AND turn.state = 'queued')),
        ('turn running', EXISTS (SELECT 1 FROM conversation_turns AS turn
            WHERE turn.conversation_id = convo.id AND turn.state = 'running')),
        ('switch in recovery_required', EXISTS (SELECT 1 FROM session_interface_transitions AS step
            WHERE step.session_id = owner.id AND step.phase = 'recovery_required')),
        ('switch unfinished', EXISTS (SELECT 1 FROM session_interface_transitions AS step WHERE step.session_id = owner.id
            AND step.phase NOT IN ('completed', 'failed', 'cancelled', 'recovery_required'))),
        ('worktree row, restore marker', EXISTS (SELECT 1 FROM session_worktrees AS saved
            WHERE saved.session_id = owner.id AND saved.state = 'removed')),
        ('worktree row, other state', EXISTS (SELECT 1 FROM session_worktrees AS saved
            WHERE saved.session_id = owner.id AND saved.state <> 'removed')),
        ('version move', EXISTS (SELECT 1 FROM session_version_moves AS move WHERE move.session_id = owner.id))
    )) AS reasons
    FROM part CROSS JOIN ref
    LEFT JOIN sessions AS owner ON owner.id = part.session_id
    LEFT JOIN conversations AS convo ON convo.id = part.conversation_id
    LEFT JOIN conversation_branches AS branch ON branch.id = part.branch_id AND branch.conversation_id = convo.id
    LEFT JOIN review AS reviewer ON reviewer.id = convo.review_id
), combo AS MATERIALIZED (
    SELECT reasons, json_array_length(reasons) AS n, sum(d7) AS d7, sum(d14) AS d14, sum(d30) AS d30,
           reasons <> '[]' AND sum(d7 + d14 + d30) * 1000 < (SELECT sum(d7 + d14 + d30) FROM checked) AS rare
    FROM checked GROUP BY reasons
), line AS (
    SELECT 1 AS section, value AS label, sum(d7) AS d7, sum(d7 * (n = 1)) AS only7, sum(d14) AS d14,
           sum(d14 * (n = 1)) AS only14, sum(d30) AS d30, sum(d30 * (n = 1)) AS only30
    FROM combo, json_each(reasons) GROUP BY value
    UNION ALL
    SELECT 2, 'exactly: ' || COALESCE((SELECT group_concat(value, ' + ') FROM json_each(reasons)),
               'no condition, so prunable'), d7, NULL, d14, NULL, d30, NULL
    FROM combo WHERE NOT rare
    UNION ALL
    SELECT 3, 'all ' || count(*) || ' combinations with under 0.1% of these events each',
           sum(d7), NULL, sum(d14), NULL, sum(d30), NULL
    FROM combo WHERE rare HAVING count(*) > 0
)
SELECT d7 AS refused_7_14, only7 AS only_7_14, d14 AS refused_14_30, only14 AS only_14_30,
       d30 AS refused_30, only30 AS only_30, label AS condition
FROM line ORDER BY section, d7 + d14 + d30 DESC;"

echo
if ! snapshot >"$work/after"; then
	echo "CHANGED: the file or its folder could not be read again after the run" >&3
	exit 1
fi
read -r line <"$work/after"
echo "file after:  $line"
if ! cmp -s "$work/before" "$work/after"; then
	echo "CHANGED: the file or its folder is not as it was before the run" >&3
	exit 1
fi
echo "unchanged: size, change time and folder listing are the same"
exit "$failed"
