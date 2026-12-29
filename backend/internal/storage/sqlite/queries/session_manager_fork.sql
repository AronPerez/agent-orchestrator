-- name: SetSessionManager :exec
UPDATE sessions
SET manager_session_id = sqlc.arg(manager_session_id), updated_at = sqlc.arg(updated_at)
WHERE id = sqlc.arg(id);

-- name: ListReportsToMove :many
-- The reports of a session that its new manager gets: those that wait, those in
-- delivery and those in a message its agent has not taken yet. An answer to the
-- orchestrator's own request stays with the orchestrator, and so does the note
-- that a worker went silent. One the recipient may have already stays with them.
SELECT r.* FROM reports r
WHERE r.session_id = sqlc.arg(session_id) AND r.state <> 'silent' AND r.follow_up_id = ''
  AND NOT EXISTS (SELECT 1 FROM orchestrator_follow_ups f WHERE f.status = 'fired' AND f.fired_report_id = r.id)
  AND ((r.delivery_state IN ('pending', 'claimed') AND r.maybe_sent = 0 AND r.unacknowledged_attempts = 0
        AND r.delivery_batch_id NOT LIKE '%:sent' AND r.delivery_batch_id NOT LIKE '%:sent:held')
    OR (r.delivery_state = 'acknowledged'
        AND r.delivered_turn_id IN (SELECT t.id FROM conversation_turns t WHERE t.state IN ('queued', 'running'))))
ORDER BY r.created_at, r.id;

-- name: SetReportMove :exec
UPDATE reports SET moves_to_session_id = sqlc.narg(moves_to_session_id) WHERE id = sqlc.arg(id);

-- name: ListReportsReadyToMove :many
SELECT * FROM reports
WHERE delivery_state = 'pending' AND moves_to_session_id IS NOT NULL
ORDER BY created_at, id;

-- name: MoveReport :one
-- To its new recipient the report has just arrived.
UPDATE reports
SET target_session_id = sqlc.arg(target_session_id), moves_to_session_id = NULL, moved_at = sqlc.arg(moved_at),
    available_at = sqlc.arg(available_at), delivery_batch_id = '', filter_decision = NULL, filter_reason = NULL,
    maybe_sent = 0, delivery_attempts = 0, unacknowledged_attempts = 0, last_error = '', delivered_turn_id = ''
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: RetargetReport :one
UPDATE reports SET target_session_id = sqlc.arg(target_session_id) WHERE id = sqlc.arg(id)
RETURNING *;

-- name: KeepReportBatchWithRecipient :exec
UPDATE reports SET maybe_sent = 1, moves_to_session_id = NULL
WHERE project_id = sqlc.arg(project_id) AND delivery_state = 'claimed' AND claim_token = sqlc.arg(claim_token);

-- name: LimitOpenWatchesOfSession :exec
-- The orchestrator no longer gets this worker's reports, so a watch without a
-- time limit would stay open for good.
UPDATE orchestrator_follow_ups SET due_at = sqlc.arg(due_at)
WHERE status = 'open' AND kind = 'event_watch' AND target_kind = 'worker' AND due_at IS NULL
  AND target_session_id = sqlc.arg(session_id);

-- name: DeleteManagerChangeNotices :exec
DELETE FROM manager_change_notices WHERE worker_session_id = sqlc.arg(worker_session_id);

-- name: CreateManagerChangeNotice :exec
INSERT INTO manager_change_notices (id, worker_session_id, receiver_session_id, message, created_at)
VALUES (?, ?, ?, ?, ?);

-- name: ListManagerChangeNotices :many
SELECT * FROM manager_change_notices ORDER BY created_at, id;

-- name: SetManagerChangeNoticeSending :execrows
UPDATE manager_change_notices SET sending = sqlc.arg(sending) WHERE id = sqlc.arg(id);

-- name: DeleteManagerChangeNotice :exec
DELETE FROM manager_change_notices WHERE id = sqlc.arg(id);
