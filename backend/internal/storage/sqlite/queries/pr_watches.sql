-- name: UpsertPendingPRWatch :one
INSERT INTO pr_watches (
    id, session_id, project_id, session_name, pr_url, pr_number, say, created_at, expires_at
) VALUES (
    sqlc.arg(id), sqlc.arg(session_id), sqlc.arg(project_id), sqlc.arg(session_name),
    sqlc.arg(pr_url), sqlc.arg(pr_number), sqlc.arg(say), sqlc.arg(created_at), sqlc.arg(expires_at)
)
ON CONFLICT (session_id, pr_url) WHERE fired_at IS NULL DO UPDATE SET
    project_id = excluded.project_id,
    session_name = excluded.session_name,
    pr_number = excluded.pr_number,
    say = excluded.say,
    created_at = excluded.created_at,
    expires_at = excluded.expires_at
RETURNING *;

-- name: GetPRWatch :one
SELECT * FROM pr_watches WHERE id = ?;

-- name: ListPRWatchesBySession :many
SELECT * FROM pr_watches
WHERE session_id = sqlc.arg(session_id)
  AND (sqlc.arg(include_fired) OR fired_at IS NULL)
ORDER BY CASE WHEN fired_at IS NULL THEN 0 ELSE 1 END, created_at DESC, id
LIMIT 200;

-- name: DeletePendingPRWatch :execrows
DELETE FROM pr_watches
WHERE id = sqlc.arg(id) AND session_id = sqlc.arg(session_id) AND fired_at IS NULL;

-- name: ListPendingPRWatches :many
SELECT * FROM pr_watches WHERE fired_at IS NULL ORDER BY created_at, id;

-- name: ListPendingPRWatchIDsByURL :many
SELECT id FROM pr_watches WHERE pr_url = ? AND fired_at IS NULL ORDER BY created_at, id;

-- name: FirePRWatch :execrows
UPDATE pr_watches
SET fired_at = sqlc.arg(fired_at), outcome = sqlc.arg(outcome), delivery = 'pending'
WHERE id = sqlc.arg(id) AND fired_at IS NULL;

-- name: ListUndeliveredPRWatches :many
SELECT * FROM pr_watches WHERE delivery = 'pending' ORDER BY fired_at, id;

-- name: FinishPRWatchDelivery :execrows
UPDATE pr_watches
SET delivery = sqlc.arg(delivery), delivered_at = sqlc.arg(delivered_at),
    delivered_to = sqlc.arg(delivered_to), delivery_fallback = sqlc.arg(delivery_fallback)
WHERE id = sqlc.arg(id) AND delivery = 'pending';

-- name: ListProjectPRURLsByNumber :many
SELECT DISTINCT pr.url FROM pr
JOIN sessions ON sessions.id = pr.session_id
WHERE pr.number = sqlc.arg(number) AND sessions.project_id = sqlc.arg(project_id)
ORDER BY pr.url;
