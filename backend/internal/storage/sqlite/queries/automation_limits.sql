-- name: SetAutomationRunsLeft :exec
UPDATE automations SET runs_left = ? WHERE id = ?;

-- name: SetAutomationEndedAt :exec
UPDATE automations SET ended_at = ? WHERE id = ?;

-- Count one started scheduled run against its automation's limit, ending the
-- schedule with the last one. A Run now never counts.
-- name: CountDownAutomationRuns :exec
UPDATE automations
SET runs_left = runs_left - 1,
    ended_at = CASE WHEN runs_left = 1 THEN sqlc.arg(now) ELSE ended_at END
WHERE id = (SELECT automation_id FROM automation_runs r WHERE r.id = sqlc.arg(run_id) AND r.manual = 0)
  AND runs_left > 0;

-- name: SkipRunsBeyondLimit :exec
UPDATE automation_runs
SET status = 'skipped', finished_at = sqlc.arg(now), updated_at = sqlc.arg(now),
    error_message = 'Skipped: the run limit was reached'
WHERE status = 'pending' AND manual = 0
  AND automation_id = (SELECT automation_id FROM automation_runs r WHERE r.id = sqlc.arg(run_id))
  AND EXISTS (SELECT 1 FROM automations a WHERE a.id = automation_runs.automation_id AND a.runs_left = 0);

-- name: GetPreviousAutomationRun :one
SELECT id, automation_id, scheduled_for, session_id, status, attempt_count,
    claimed_at, lease_expires_at, started_at, finished_at, error_message,
    created_at, updated_at, prompt, dedupe_key, manual
FROM automation_runs
WHERE automation_id = ? AND scheduled_for < ?
ORDER BY scheduled_for DESC, id DESC
LIMIT 1;

-- name: MarkAutomationRunSkipped :execrows
UPDATE automation_runs
SET status = 'skipped', finished_at = ?, claimed_at = NULL,
    lease_expires_at = NULL, error_message = ?, updated_at = ?
WHERE id = ? AND status IN ('pending', 'spawning');

-- A skipped occurrence retires the scheduled runs still waiting before it.
-- name: SkipWaitingAutomationRuns :exec
UPDATE automation_runs
SET status = 'skipped', finished_at = sqlc.arg(now), updated_at = sqlc.arg(now),
    claimed_at = NULL, lease_expires_at = NULL, error_message = sqlc.arg(reason)
WHERE automation_id = sqlc.arg(automation_id) AND status = 'pending' AND manual = 0
  AND scheduled_for < sqlc.arg(before);

-- name: DeleteAutomationRun :execrows
DELETE FROM automation_runs WHERE id = ?;

-- name: CountOpenAutomationSessions :one
SELECT COUNT(DISTINCT s.id)
FROM automation_runs r
JOIN sessions s ON s.id = r.session_id
WHERE r.automation_id = ? AND s.is_terminated = 0 AND s.moved_to = '';

-- The newest turn a session has finished with, to see a usage-limit refusal.
-- name: GetLatestSettledSessionTurn :one
SELECT t.state, t.error_message, t.completed_at, t.usage_limit_resets_at
FROM conversation_turns t
JOIN conversations c ON c.id = t.conversation_id
WHERE t.handled_by_session_id = sqlc.arg(session_id) AND c.scope IN ('session', 'project')
  AND t.state NOT IN ('queued', 'running')
  AND t.rolled_back_at IS NULL AND t.promoted_to_turn_id IS NULL
  AND t.branch_id = c.active_branch_id
ORDER BY t.requested_at DESC, t.rowid DESC
LIMIT 1;
