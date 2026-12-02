-- +goose Up
-- A project's backlog: durable queued worker tasks the daemon starts in a
-- fixed order (priority band, then queue_seq) while the project has free
-- backlog slots. A task is not a session; its status is a stored fact of its
-- own. The launched session is found by its client request id
-- 'backlog:<task id>:<claim_count>', so no column is added to sessions.
CREATE TABLE backlog_tasks (
    id               TEXT PRIMARY KEY,
    project_id       TEXT NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name             TEXT NOT NULL,
    prompt           TEXT NOT NULL,
    issue_id         TEXT NOT NULL DEFAULT '',
    harness          TEXT NOT NULL DEFAULT '',
    model            TEXT NOT NULL DEFAULT '',
    effort           TEXT NOT NULL DEFAULT '',
    priority         INTEGER NOT NULL DEFAULT 2 CHECK (priority BETWEEN 0 AND 3),
    queue_seq        INTEGER NOT NULL UNIQUE,
    status           TEXT NOT NULL CHECK (status IN ('queued', 'starting', 'running', 'finished', 'failed', 'removed', 'expired')),
    -- claim_count numbers every claim so each launch attempt has a fresh
    -- client request id; attempt_count counts only failed launches.
    claim_count      INTEGER NOT NULL DEFAULT 0 CHECK (claim_count >= 0),
    attempt_count    INTEGER NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
    not_before       TIMESTAMP,
    claimed_at       TIMESTAMP,
    lease_expires_at TIMESTAMP,
    session_id       TEXT REFERENCES sessions (id) ON DELETE SET NULL,
    started_at       TIMESTAMP,
    finished_at      TIMESTAMP,
    expires_at       TIMESTAMP,
    error_message    TEXT NOT NULL DEFAULT '',
    created_by       TEXT NOT NULL,
    created_at       TIMESTAMP NOT NULL,
    updated_at       TIMESTAMP NOT NULL
);

CREATE INDEX backlog_tasks_queue ON backlog_tasks (status, priority, queue_seq);
CREATE INDEX backlog_tasks_project ON backlog_tasks (project_id, status);
-- Deleting a session sets backlog_tasks.session_id to NULL; this keeps that
-- lookup off a table scan.
CREATE INDEX backlog_tasks_session ON backlog_tasks (session_id);

-- +goose Down
DROP TABLE backlog_tasks;
