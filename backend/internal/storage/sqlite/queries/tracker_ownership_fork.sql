-- name: FailPendingTrackerIntakeSession :exec
UPDATE tracker_intake_handled
SET state = 'handled',
    recovery_state = json_set(recovery_state, '$.failed', 'Ticket session start did not finish. Start this ticket again manually.'),
    recorded_at = ?
WHERE session_id = ? AND state = 'pending';

-- name: GetTrackerIntakeOwnershipClaim :one
SELECT project_id, issue_id, session_id, state, recovery_state
FROM tracker_intake_handled
WHERE session_id = ?;

-- name: ListFailedTrackerIntakeClaims :many
SELECT project_id, issue_id, session_id, recorded_at
FROM tracker_intake_handled
WHERE state = 'handled' AND COALESCE(json_extract(recovery_state, '$.failed'), '') <> '';

-- name: RecordTrackerIntakeOwnerProofs :execrows
UPDATE tracker_intake_handled
SET recovery_state = json_patch(recovery_state, sqlc.arg(proof_patch))
WHERE session_id = sqlc.arg(session_id)
    AND state = sqlc.arg(expected_state)
    AND recovery_state = sqlc.arg(expected_recovery);
