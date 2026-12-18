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

-- name: RecordFailedTrackerIntakeRelease :execrows
UPDATE tracker_intake_handled
SET recovery_state = json_set(recovery_state,
    '$.capacityReleased', json('true'),
    '$.releasedRuntimeLaunchId', sqlc.arg(released_launch),
    '$.releasedRuntimeHandleIds', json(sqlc.arg(released_handles)),
    '$.releasedControllerGeneration', sqlc.arg(released_controller),
    '$.controllerGeneration', sqlc.arg(controller_generation),
    '$.runtimeTeardownCompletedLaunchId', sqlc.arg(completed_launch),
    '$.runtimeTeardownCompletedHandleIds', json(sqlc.arg(completed_handles)),
    '$.cleanupConfirmed', json(sqlc.arg(cleanup_confirmed)))
WHERE session_id = sqlc.arg(session_id)
  AND state = 'handled'
  AND COALESCE(json_extract(recovery_state, '$.failed'), '') <> ''
  AND recovery_state = sqlc.arg(expected_recovery);
