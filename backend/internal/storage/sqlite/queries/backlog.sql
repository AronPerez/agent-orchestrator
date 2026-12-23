-- name: InsertBacklogTask :one
INSERT INTO backlog_tasks (
    id, project_id, name, prompt, issue_id, harness, model, effort, priority,
    queue_seq, status, expires_at, created_by, created_at, updated_at, origin_turn_id
) SELECT
    sqlc.arg(id), sqlc.arg(project_id), sqlc.arg(name), sqlc.arg(prompt),
    sqlc.arg(issue_id), sqlc.arg(harness), sqlc.arg(model), sqlc.arg(effort),
    sqlc.arg(priority),
    (SELECT COALESCE(MAX(queue_seq), 0) + 1 FROM backlog_tasks),
    'queued', sqlc.narg(expires_at), sqlc.arg(created_by),
    sqlc.arg(created_at), sqlc.arg(created_at), sqlc.arg(origin_turn_id)
WHERE EXISTS (SELECT 1 FROM projects WHERE projects.id = sqlc.arg(project_id) AND archived_at IS NULL)
RETURNING *;

-- name: GetBacklogTask :one
SELECT * FROM backlog_tasks WHERE id = ?;

-- Live tasks first, queued tasks in start order, then history newest first.
-- name: ListBacklogTasks :many
SELECT * FROM backlog_tasks
WHERE (sqlc.narg(project_id) IS NULL OR project_id = sqlc.narg(project_id))
  AND (sqlc.narg(task_status) IS NULL OR status = sqlc.narg(task_status))
  AND (sqlc.arg(include_history) OR status IN ('queued', 'starting', 'running'))
  AND (sqlc.narg(origin_turns) IS NULL
       OR origin_turn_id IN (SELECT CAST(j.value AS TEXT) FROM json_each(sqlc.narg(origin_turns)) AS j))
ORDER BY
    CASE status WHEN 'starting' THEN 0 WHEN 'running' THEN 0 WHEN 'queued' THEN 1 ELSE 2 END,
    CASE WHEN status IN ('starting', 'running', 'queued') THEN priority ELSE 0 END,
    CASE WHEN status IN ('starting', 'running', 'queued') THEN queue_seq ELSE 0 END,
    updated_at DESC, id
LIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);

-- name: ListBacklogIssueIDs :many
-- Tickets the backlog holds or has already worked: tracker intake leaves them alone.
SELECT DISTINCT issue_id FROM backlog_tasks
WHERE project_id = sqlc.arg(project_id) AND issue_id <> ''
  AND status IN ('queued', 'starting', 'running', 'finished');

-- name: BacklogQueuePosition :one
SELECT COUNT(*) FROM backlog_tasks
WHERE status = 'queued' AND project_id = sqlc.arg(project_id)
  AND (priority < sqlc.arg(priority)
       OR (priority = sqlc.arg(priority) AND queue_seq <= sqlc.arg(queue_seq)));

-- name: ListBacklogQueueProjects :many
SELECT DISTINCT project_id FROM backlog_tasks
WHERE status = 'queued'
  AND EXISTS (SELECT 1 FROM projects WHERE projects.id = backlog_tasks.project_id AND archived_at IS NULL)
ORDER BY project_id;

-- Check backoff after picking the head so a later task cannot jump the queue.
-- name: ClaimBacklogQueueHead :one
UPDATE backlog_tasks
SET status = 'starting', claim_count = claim_count + 1,
    claimed_at = sqlc.arg(now), lease_expires_at = sqlc.arg(lease_expires_at),
    updated_at = sqlc.arg(now)
WHERE id = (
    SELECT head.id FROM backlog_tasks head
    WHERE head.project_id = sqlc.arg(project_id) AND head.status = 'queued'
      AND EXISTS (SELECT 1 FROM projects WHERE projects.id = head.project_id AND archived_at IS NULL)
      AND (head.expires_at IS NULL OR head.expires_at > sqlc.arg(now))
    ORDER BY head.priority, head.queue_seq LIMIT 1
)
  AND (sqlc.arg(only_id) = '' OR id = sqlc.arg(only_id))
  AND (not_before IS NULL OR not_before <= sqlc.arg(now))
RETURNING *;

-- name: RemovePendingBacklogTasksForProject :exec
UPDATE backlog_tasks
SET status = 'removed', finished_at = sqlc.arg(now), updated_at = sqlc.arg(now),
    claimed_at = NULL, lease_expires_at = NULL, not_before = NULL,
    error_message = 'Project removed'
WHERE project_id = sqlc.arg(project_id) AND status IN ('queued', 'starting');

-- name: MarkBacklogTaskDispatched :execrows
UPDATE backlog_tasks
SET dispatched_at = sqlc.arg(now), updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND claim_count = sqlc.arg(claim_count)
  AND status = 'starting' AND dispatched_at IS NULL
  AND lease_expires_at > sqlc.arg(now)
  AND (expires_at IS NULL OR expires_at > sqlc.arg(now));

-- name: MarkBacklogTaskRunning :execrows
UPDATE backlog_tasks
SET status = 'running', session_id = sqlc.arg(session_id), started_at = sqlc.arg(now),
    lease_expires_at = NULL, error_message = '', updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND status = 'starting';

-- name: FinishBacklogTask :execrows
UPDATE backlog_tasks
SET status = 'finished', finished_at = sqlc.arg(now), claimed_at = NULL,
    lease_expires_at = NULL, updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND status = 'running';

-- name: FailBacklogTask :execrows
UPDATE backlog_tasks
SET status = 'failed', finished_at = sqlc.arg(now), claimed_at = NULL,
    lease_expires_at = NULL, error_message = sqlc.arg(error_message),
    updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND status IN ('queued', 'starting', 'running');

-- name: ReleaseBacklogTask :execrows
UPDATE backlog_tasks
SET status = 'queued', claimed_at = NULL, lease_expires_at = NULL,
    dispatched_at = NULL,
    not_before = sqlc.narg(not_before), error_message = sqlc.arg(error_message),
    attempt_count = attempt_count + sqlc.arg(attempt_delta), updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND status = 'starting';

-- name: RemoveBacklogTask :execrows
UPDATE backlog_tasks
SET status = 'removed', finished_at = sqlc.arg(now), updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND status = 'queued';

-- Moving a task to the front of its band takes a queue_seq below every other
-- task, which is unique and sorts first inside any band.
-- name: BumpBacklogTask :execrows
UPDATE backlog_tasks
SET priority = sqlc.arg(priority),
    queue_seq = (SELECT MIN(other.queue_seq) - 1 FROM backlog_tasks other),
    updated_at = sqlc.arg(now)
WHERE backlog_tasks.id = sqlc.arg(id) AND backlog_tasks.status = 'queued';

-- name: ExpireBacklogTasks :execrows
UPDATE backlog_tasks
SET status = 'expired', finished_at = sqlc.arg(now),
    error_message = 'Expired while waiting in the queue', updated_at = sqlc.arg(now)
WHERE status = 'queued' AND expires_at IS NOT NULL AND expires_at <= sqlc.arg(now);

-- name: ListActiveBacklogTasks :many
SELECT * FROM backlog_tasks
WHERE status IN ('starting', 'running')
ORDER BY priority, queue_seq;

-- A slot is held by a claimed launch, or by a running task whose session is
-- live, awake, here, and mid-task (or launched inside the grace window, since
-- a new session row starts idle). Idle sessions, such as one waiting on PR
-- review, free their slot.
-- name: CountActiveBacklogSessions :one
SELECT COUNT(*) FROM backlog_tasks t
WHERE t.project_id = sqlc.arg(project_id)
  AND (
      t.status = 'starting'
      OR (t.status = 'running' AND EXISTS (
          SELECT 1 FROM sessions s
          WHERE s.id = t.session_id
            AND s.is_terminated = FALSE
            AND s.moved_to = ''
            AND s.hibernated_at IS NULL
            AND (s.activity_state IN ('active', 'waiting_input', 'blocked')
                 OR t.started_at > sqlc.arg(launched_after))
      ))
  );
