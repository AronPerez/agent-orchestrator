-- +goose Up
CREATE TABLE swarm_requests (
    id                    TEXT PRIMARY KEY,
    project_id            TEXT NOT NULL,
    client_message_id     TEXT NOT NULL,
    recipient_session_id  TEXT NOT NULL,
    sent_to_session_id    TEXT NOT NULL,
    asked_by_session_id   TEXT NOT NULL DEFAULT '',
    asked_by_name         TEXT NOT NULL DEFAULT '',
    started_in_session_id TEXT NOT NULL DEFAULT '',
    started_in_name       TEXT NOT NULL DEFAULT '',
    started_from          TEXT NOT NULL DEFAULT '',
    goal                  TEXT NOT NULL,
    turn_id               TEXT NOT NULL,
    requested_at          TIMESTAMP NOT NULL,
    ended_at              TIMESTAMP,
    state                 TEXT NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'done', 'failed', 'stopped')),
    reason                TEXT NOT NULL DEFAULT '',
    reason_code           TEXT NOT NULL DEFAULT '',
    stopped_by_session_id TEXT NOT NULL DEFAULT '',
    result                TEXT NOT NULL DEFAULT '',
    workers_json          TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(workers_json)),
    result_sent_at        TIMESTAMP,
    UNIQUE (project_id, client_message_id)
);
CREATE INDEX swarm_requests_requested ON swarm_requests (project_id, requested_at DESC);

ALTER TABLE conversation_turns ADD COLUMN stopped_at TIMESTAMP;
ALTER TABLE conversation_turns ADD COLUMN stopped_by_session_id TEXT NOT NULL DEFAULT '';

-- A chat Stop can keep a queued turn for the next agent. Once it runs, the
-- press did not stop it.
-- +goose StatementBegin
CREATE TRIGGER swarm_stop_mark_outlived AFTER UPDATE OF state ON conversation_turns
WHEN OLD.state = 'queued' AND NEW.state NOT IN ('queued', 'cancelled', 'interrupted') AND NEW.stopped_at IS NOT NULL
BEGIN
    UPDATE conversation_turns SET stopped_at = NULL, stopped_by_session_id = '' WHERE id = NEW.id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER swarm_requests_project_removed AFTER UPDATE OF archived_at ON projects
WHEN OLD.archived_at IS NULL AND NEW.archived_at IS NOT NULL
BEGIN
    DELETE FROM swarm_requests WHERE project_id = NEW.id;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER swarm_requests_project_removed;
DROP TRIGGER swarm_stop_mark_outlived;
ALTER TABLE conversation_turns DROP COLUMN stopped_by_session_id;
ALTER TABLE conversation_turns DROP COLUMN stopped_at;
DROP TABLE swarm_requests;
