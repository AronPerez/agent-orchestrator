-- +goose Up
CREATE TABLE swarm_deleted_subagent_starts (
    parent_session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    created_at TIMESTAMP NOT NULL
);
CREATE INDEX idx_swarm_deleted_subagent_starts_parent
    ON swarm_deleted_subagent_starts (parent_session_id, created_at);

-- +goose StatementBegin
CREATE TRIGGER swarm_keep_deleted_subagent_start
AFTER DELETE ON sessions
WHEN OLD.kind = 'subagent' AND OLD.is_terminated = 1 AND OLD.is_task_preparation = 0
  AND EXISTS (SELECT 1 FROM sessions WHERE id = OLD.parent_session_id)
BEGIN
    INSERT INTO swarm_deleted_subagent_starts (parent_session_id, created_at)
    VALUES (OLD.parent_session_id, OLD.created_at);
END;
-- +goose StatementEnd

-- +goose Down
CREATE TEMP TABLE swarm_deleted_subagent_starts_guard (has_rows INTEGER NOT NULL CHECK (has_rows = 0));
INSERT INTO swarm_deleted_subagent_starts_guard SELECT EXISTS (SELECT 1 FROM swarm_deleted_subagent_starts);
DROP TABLE swarm_deleted_subagent_starts_guard;
DROP TRIGGER swarm_keep_deleted_subagent_start;
DROP TABLE swarm_deleted_subagent_starts;
