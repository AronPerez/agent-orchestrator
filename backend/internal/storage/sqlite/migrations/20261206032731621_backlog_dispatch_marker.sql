-- +goose Up
ALTER TABLE backlog_tasks ADD COLUMN dispatched_at TIMESTAMP;

-- Older daemons could dispatch any claim, so treat existing claims as ambiguous.
UPDATE backlog_tasks SET dispatched_at = updated_at WHERE status = 'starting';

CREATE INDEX backlog_tasks_project_queue ON backlog_tasks (project_id, priority, queue_seq)
WHERE status = 'queued';

-- +goose Down
DROP INDEX backlog_tasks_project_queue;
ALTER TABLE backlog_tasks DROP COLUMN dispatched_at;
