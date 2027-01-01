-- name: CreateReport :one
INSERT INTO reports (
    id, session_id, project_id, state, note, message, created_at, available_at,
    settlement_deadline, repeat_count, verification_state, verification_evidence,
    verification_started_at, verification_completed_at, verification_workspace_revision,
    verification_interaction_at, target_session_id, delivery_state, follow_up_id,
    waiting_on_session_id
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: CreateReportIfAbsent :one
INSERT INTO reports (
    id, session_id, project_id, state, note, message, created_at, available_at,
    settlement_deadline, repeat_count, verification_state, verification_evidence,
    verification_started_at, verification_completed_at, verification_workspace_revision,
    verification_interaction_at, target_session_id, delivery_state, follow_up_id,
    waiting_on_session_id
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO NOTHING
RETURNING *;

-- name: CreateReportOutput :exec
INSERT INTO report_outputs (report_id, position, kind, reference, label)
VALUES (?, ?, ?, ?, ?);

-- name: GetReport :one
SELECT * FROM reports WHERE id = ?;

-- name: ListReportOutputs :many
SELECT * FROM report_outputs WHERE report_id = ? ORDER BY position;

-- name: ListReportsBySession :many
SELECT * FROM reports WHERE session_id = ? ORDER BY created_at, id;

-- name: ListLatestDoneReportsBySessions :many
-- Batch projection for session cards. A done report without verification is
-- still returned so clients can distinguish unverified completion from no
-- completion report at all.
WITH wanted_session AS (
    SELECT CAST(j.value AS TEXT) AS session_id
    FROM json_each(?) AS j
)
SELECT
    r.session_id,
    r.id,
    r.verification_state,
    r.verification_evidence,
    r.verification_started_at,
    r.verification_completed_at,
    r.verification_workspace_revision,
    r.verification_interaction_at,
    EXISTS (
        SELECT 1
        FROM reports later
        WHERE later.session_id = r.session_id
          AND (
              later.created_at > r.created_at
              OR (later.created_at = r.created_at AND later.id > r.id)
          )
    ) AS superseded
FROM reports r
JOIN wanted_session ON wanted_session.session_id = r.session_id
WHERE r.state = 'done'
  AND NOT EXISTS (
      SELECT 1
      FROM reports newer
      WHERE newer.session_id = r.session_id
        AND newer.state = 'done'
        AND (
            newer.created_at > r.created_at
            OR (newer.created_at = r.created_at AND newer.id > r.id)
        )
  );

-- name: ListWaitsBySessions :many
-- One session can return several rows, all the same wait; the first began it.
WITH wanted_session AS (
    SELECT CAST(j.value AS TEXT) AS session_id
    FROM json_each(?) AS j
)
SELECT r.session_id, r.id, r.waiting_on_session_id, r.note, r.created_at
FROM reports r
JOIN wanted_session ON wanted_session.session_id = r.session_id
WHERE r.state = 'waiting' AND r.waiting_on_session_id <> ''
  AND NOT EXISTS (
      SELECT 1
      FROM reports later
      WHERE later.session_id = r.session_id
        AND later.state <> 'silent' AND substr(later.id, 1, 13) <> 'rpt_contract_'
        AND (later.waiting_on_session_id <> r.waiting_on_session_id OR later.note <> r.note)
        AND (
            later.created_at > r.created_at
            OR (later.created_at = r.created_at AND later.id > r.id)
        )
  )
ORDER BY r.created_at, r.id;

-- name: ListReportedPRURLs :many
SELECT o.reference FROM report_outputs o
JOIN reports r ON r.id = o.report_id
WHERE r.session_id = ? AND o.kind = 'pr_created'
ORDER BY r.created_at, r.id, o.position;

-- name: ListReportsByProject :many
SELECT * FROM reports WHERE project_id = ? ORDER BY created_at, id;

-- name: ListPendingReportSchedule :many
SELECT * FROM reports
WHERE delivery_state = 'pending'
ORDER BY available_at, created_at, id
LIMIT ?;

-- name: ListPendingReportsByProjectSchedule :many
SELECT * FROM reports
WHERE project_id = ? AND target_session_id = ? AND delivery_state = 'pending'
ORDER BY available_at, created_at, id
LIMIT ?;

-- name: ListPendingReportsOfDoneProjects :many
SELECT * FROM reports
WHERE delivery_state = 'pending' AND (project_id, target_session_id) IN (
  SELECT project_id, target_session_id FROM reports
  WHERE delivery_state = 'pending' AND state = 'done' AND filter_decision IS NOT 'ride_along'
)
ORDER BY project_id, target_session_id, available_at, created_at, id;

-- name: AssignPendingReportsToBatch :exec
UPDATE reports
SET delivery_batch_id = sqlc.arg(delivery_batch_id)
WHERE project_id = sqlc.arg(project_id) AND target_session_id = sqlc.arg(target_session_id)
  AND delivery_state = 'pending' AND delivery_batch_id = '';

-- name: ClaimPendingReportsByBatch :many
UPDATE reports
SET delivery_state = 'claimed', claim_token = sqlc.arg(claim_token),
    claimed_at = sqlc.arg(claimed_at), delivery_attempts = delivery_attempts + 1,
    last_error = '', delivered_turn_id = ''
WHERE project_id = sqlc.arg(project_id) AND delivery_state = 'pending'
  AND delivery_batch_id = sqlc.arg(delivery_batch_id)
RETURNING *;

-- name: AcknowledgeReportBatch :many
UPDATE reports
SET delivery_state = 'acknowledged', acknowledged_at = sqlc.arg(acknowledged_at),
    delivered_turn_id = sqlc.arg(delivered_turn_id)
WHERE project_id = sqlc.arg(project_id) AND delivery_state = 'claimed'
  AND claim_token = sqlc.arg(claim_token)
RETURNING *;

-- name: ReleaseReportBatch :many
UPDATE reports
SET delivery_state = 'pending',
    available_at = CASE WHEN filter_decision = 'ride_along' THEN available_at ELSE min(available_at, sqlc.arg(available_at)) END,
    claim_token = '', claimed_at = NULL, last_error = sqlc.arg(last_error)
WHERE project_id = sqlc.arg(project_id) AND delivery_state = 'claimed'
  AND claim_token = sqlc.arg(claim_token)
RETURNING *;

-- name: DeferReportBatch :many
UPDATE reports
SET delivery_state = 'pending', available_at = max(available_at, sqlc.arg(available_at)),
    claim_token = '', claimed_at = NULL, last_error = sqlc.arg(last_error)
WHERE project_id = sqlc.arg(project_id) AND delivery_state = 'claimed'
  AND claim_token = sqlc.arg(claim_token)
RETURNING *;

-- name: FailReportBatch :many
UPDATE reports
SET delivery_state = CASE WHEN moves_to_session_id IS NULL THEN 'failed' ELSE 'pending' END,
    claim_token = '', claimed_at = NULL, last_error = sqlc.arg(last_error)
WHERE project_id = sqlc.arg(project_id) AND delivery_state = 'claimed'
  AND claim_token = sqlc.arg(claim_token)
RETURNING *;

-- name: GetReportInterrupt :one
SELECT last_interrupted_at FROM report_worker_interrupts WHERE session_id = ?;

-- name: PutReportInterrupt :exec
INSERT INTO report_worker_interrupts (session_id, last_interrupted_at)
VALUES (?, ?)
ON CONFLICT(session_id) DO UPDATE SET last_interrupted_at = excluded.last_interrupted_at;

-- name: ListPendingReports :many
SELECT * FROM reports
WHERE delivery_state = 'pending' AND available_at <= ?
ORDER BY created_at, id
LIMIT ?;

-- name: ClaimReport :one
UPDATE reports
SET delivery_state = 'claimed', claim_token = sqlc.arg(claim_token),
    claimed_at = sqlc.arg(claimed_at), delivery_attempts = delivery_attempts + 1,
    last_error = '', delivered_turn_id = ''
WHERE id = sqlc.arg(id) AND delivery_state = 'pending' AND available_at <= sqlc.arg(claimed_at)
RETURNING *;

-- name: AcknowledgeReport :one
UPDATE reports
SET delivery_state = 'acknowledged', acknowledged_at = sqlc.arg(acknowledged_at)
WHERE id = sqlc.arg(id) AND delivery_state = 'claimed' AND claim_token = sqlc.arg(claim_token)
RETURNING *;

-- name: ReleaseReport :one
UPDATE reports
SET delivery_state = 'pending', available_at = sqlc.arg(available_at),
    claim_token = '', claimed_at = NULL, last_error = sqlc.arg(last_error)
WHERE id = sqlc.arg(id) AND delivery_state = 'claimed' AND claim_token = sqlc.arg(claim_token)
RETURNING *;

-- name: RequeueClaimedReports :execrows
UPDATE reports
SET delivery_state = 'pending', claim_token = '', claimed_at = NULL,
    maybe_sent = 1, moves_to_session_id = NULL,
    last_error = 'delivery claim recovered after daemon restart'
WHERE delivery_state = 'claimed';

-- name: IncrementUnacknowledgedReportBatch :many
UPDATE reports
SET unacknowledged_attempts = unacknowledged_attempts + 1
WHERE project_id = sqlc.arg(project_id) AND delivery_state = 'claimed'
  AND claim_token = sqlc.arg(claim_token)
RETURNING unacknowledged_attempts;

-- name: AbandonSubagentReports :exec
-- What subagents had for a session that was stopped or has ended.
UPDATE reports
SET delivery_state = 'abandoned'
WHERE target_session_id = sqlc.arg(target_session_id) AND delivery_state = 'pending'
  AND session_id IN (SELECT id FROM sessions WHERE kind = 'subagent');

-- name: AbandonReportsFrom :exec
UPDATE reports
SET delivery_state = 'abandoned'
WHERE session_id = sqlc.arg(session_id) AND state = sqlc.arg(state) AND delivery_state = 'pending';

-- name: AwaitsSubagents :one
-- A subagent owes a result until it has reported on its newest turn, and the
-- session awaits it until that report is delivered.
SELECT EXISTS (
    SELECT 1 FROM sessions child
    WHERE child.parent_session_id = sqlc.arg(session_id) AND child.parent_host_id = '' AND child.kind = 'subagent' AND child.is_terminated = 0 AND child.started_by_user = 0
      AND NOT EXISTS (
          SELECT 1 FROM reports r
          WHERE r.session_id = child.id AND r.id IN ('subagent:start:' || child.id, 'subagent:' || (
              SELECT m.turn_id FROM conversations c
              JOIN conversation_messages m ON m.conversation_id = c.id
              JOIN conversation_turns t ON t.id = m.turn_id
              WHERE c.session_id = child.id
                AND t.rolled_back_at IS NULL AND t.promoted_to_turn_id IS NULL AND t.state <> 'cancelled'
              GROUP BY m.turn_id ORDER BY MIN(m.sequence) DESC LIMIT 1
          ))
      )
) OR EXISTS (
    SELECT 1 FROM reports r
    JOIN sessions child ON child.id = r.session_id AND child.kind = 'subagent'
    WHERE r.target_session_id = CAST(sqlc.arg(session_id) AS TEXT) AND r.delivery_state IN ('pending', 'claimed')
);

-- name: ListPendingReportsBySession :many
SELECT * FROM reports
WHERE session_id = ? AND delivery_state = 'pending'
ORDER BY created_at, id;

-- name: GetLatestReportBySession :one
SELECT * FROM reports
WHERE session_id = ?
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: SetReportFilterDecision :execrows
UPDATE reports
SET filter_decision = sqlc.arg(filter_decision), filter_reason = sqlc.arg(filter_reason),
    available_at = sqlc.arg(available_at)
WHERE id = sqlc.arg(id) AND delivery_state = 'pending';

-- name: RetireFilteredReport :execrows
UPDATE reports
SET delivery_state = 'acknowledged', claim_token = sqlc.arg(claim_token),
    claimed_at = sqlc.arg(retired_at), acknowledged_at = sqlc.arg(retired_at),
    filter_decision = sqlc.arg(filter_decision), filter_reason = sqlc.arg(filter_reason)
WHERE id = sqlc.arg(id) AND delivery_state = 'pending';

-- name: AddReportRepeats :execrows
UPDATE reports
SET repeat_count = repeat_count + sqlc.arg(repeats)
WHERE id = sqlc.arg(id) AND delivery_state = 'pending';

-- name: ListRideAlongReportsCreatedBefore :many
SELECT id, project_id FROM reports
WHERE delivery_state = 'pending' AND filter_decision = 'ride_along' AND state IN ('checkpoint', 'waiting', 'silent') AND created_at <= sqlc.arg(cutoff)
  AND filter_reason IS NOT sqlc.arg(held_reason) AND filter_reason IS NOT sqlc.arg(stopped_reason)
ORDER BY created_at, id;

-- name: ListWaitingDoneReports :many
SELECT * FROM reports
WHERE delivery_state = 'pending' AND state = 'done' AND filter_decision = 'ride_along'
ORDER BY project_id, created_at, id;

-- name: GetRecentDeliveredReportBySessionState :one
SELECT * FROM reports
WHERE session_id = sqlc.arg(session_id) AND state = sqlc.arg(state) AND delivery_state = 'acknowledged'
  AND acknowledged_at >= sqlc.arg(since) AND filter_decision IS NOT 'hold'
ORDER BY acknowledged_at DESC, id DESC
LIMIT 1;

-- name: HoldPendingProjectReports :execrows
UPDATE reports
SET filter_decision = 'ride_along',
    filter_reason = CASE WHEN filter_decision = 'ride_along' AND filter_reason NOT LIKE sqlc.arg(cooldown_pattern) THEN filter_reason ELSE sqlc.arg(filter_reason) END,
    available_at = sqlc.arg(available_at),
    delivery_batch_id = CASE WHEN instr(delivery_batch_id, CAST(sqlc.arg(stopped_prefix) AS TEXT)) = 1 THEN delivery_batch_id ELSE '' END
WHERE project_id = sqlc.arg(project_id) AND target_session_id = '' AND delivery_state = 'pending';

-- name: ListHeldReports :many
SELECT * FROM reports
WHERE delivery_state = 'pending' AND filter_reason = sqlc.arg(filter_reason)
ORDER BY project_id, created_at, id;

-- name: ListReportIDsByProjectSince :many
-- A routine's own hidden workers are left out: their results are not a change in the project.
SELECT r.id FROM reports r
WHERE r.project_id = ? AND r.created_at > ?
  AND r.session_id NOT IN (SELECT s.id FROM sessions s WHERE s.requested_output = 'routine')
ORDER BY r.created_at, r.id;

-- name: SetReportsWakeKey :exec
UPDATE reports SET wake_key = sqlc.arg(wake_key)
WHERE id IN (sqlc.slice(ids));

-- The last done report of a session is its result, so it is never listed: open
-- or ended, it stays, with its outputs, as long as the session row does. A later
-- report is what marks that result superseded, so the newest report of a session
-- with a done report is never listed either.
-- name: ListRetainableReportIDs :many
SELECT r.id FROM reports r
WHERE r.project_id = sqlc.arg(project_id) AND r.created_at < sqlc.arg(cutoff) AND r.delivery_state = 'acknowledged'
  AND NOT (r.state = 'done'
    AND r.id = (SELECT d.id FROM reports d WHERE d.session_id = r.session_id AND d.state = 'done'
      ORDER BY d.created_at DESC, d.id DESC LIMIT 1))
  AND NOT (r.id = (SELECT l.id FROM reports l WHERE l.session_id = r.session_id
      ORDER BY l.created_at DESC, l.id DESC LIMIT 1)
    AND EXISTS (SELECT 1 FROM reports d WHERE d.session_id = r.session_id AND d.state = 'done'))
ORDER BY r.created_at, r.id
LIMIT sqlc.arg(row_limit);

-- name: DeleteReportsByIDs :execrows
DELETE FROM reports
WHERE delivery_state = 'acknowledged' AND id IN (sqlc.slice(ids));

-- Written with the message that carries the claimed reports, before they are
-- acknowledged. It stays on a report that goes back to pending, since the message
-- is in the chat all the same, until the next claim.
-- name: NoteReportsCarriedByTurn :exec
UPDATE reports
SET delivered_turn_id = sqlc.arg(turn_id)
WHERE delivery_state = 'claimed' AND claim_token = sqlc.arg(claim_token);

-- A queued message cancelled before it was sent handed its reports to another.
-- One not acknowledged yet is with this, so the late acknowledgement finds nothing.
-- name: MoveReportsToTurn :many
UPDATE reports
SET delivery_state = 'acknowledged', acknowledged_at = COALESCE(acknowledged_at, sqlc.arg(moved_at)),
    claim_token = CASE claim_token WHEN '' THEN delivered_turn_id ELSE claim_token END,
    claimed_at = COALESCE(claimed_at, sqlc.arg(moved_at)), delivered_turn_id = sqlc.arg(to_turn_id)
WHERE delivery_state IN ('pending', 'claimed', 'acknowledged') AND delivered_turn_id = sqlc.arg(from_turn_id)
RETURNING id;

-- A message that never reached its agent took these reports with it. The batch
-- id keys the send, so a new one keeps the retry from matching that message.
-- One that waited after a person's Stop (domain.ReportHeldStopped) got its next
-- message, so it is due like the rest.
-- name: RequeueReportsOfUndeliveredTurn :exec
UPDATE reports
SET delivery_state = 'pending', claim_token = '', claimed_at = NULL, acknowledged_at = NULL,
    delivered_turn_id = '', maybe_sent = 0,
    available_at = CASE WHEN filter_reason = 'held: stopped' THEN created_at ELSE available_at END,
    delivery_batch_id = delivery_batch_id || ':again:' || delivered_turn_id
WHERE delivery_state IN ('pending', 'claimed', 'acknowledged') AND delivered_turn_id = sqlc.arg(turn_id);
