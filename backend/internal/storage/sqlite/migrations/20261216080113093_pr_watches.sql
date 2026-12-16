-- +goose Up
-- No foreign key to sessions: a watch outlives its watcher and then goes to
-- the project's orchestrator.
CREATE TABLE pr_watches (
    id                TEXT PRIMARY KEY,
    session_id        TEXT NOT NULL,
    project_id        TEXT NOT NULL DEFAULT '',
    session_name      TEXT NOT NULL DEFAULT '',
    pr_url            TEXT NOT NULL,
    pr_number         INTEGER NOT NULL DEFAULT 0,
    say               TEXT NOT NULL,
    created_at        TIMESTAMP NOT NULL,
    expires_at        TIMESTAMP NOT NULL,
    fired_at          TIMESTAMP,
    outcome           TEXT NOT NULL DEFAULT '' CHECK (outcome IN ('', 'merged', 'closed', 'untracked', 'expired')),
    delivery          TEXT NOT NULL DEFAULT '' CHECK (delivery IN ('', 'pending', 'sent', 'no_session')),
    delivered_at      TIMESTAMP,
    delivered_to      TEXT NOT NULL DEFAULT '',
    delivery_fallback BOOLEAN NOT NULL DEFAULT FALSE,
    CHECK ((fired_at IS NULL) = (outcome = '')),
    CHECK ((fired_at IS NULL) = (delivery = ''))
);

CREATE UNIQUE INDEX pr_watches_pending ON pr_watches (session_id, pr_url) WHERE fired_at IS NULL;
CREATE INDEX pr_watches_pending_pr ON pr_watches (pr_url) WHERE fired_at IS NULL;
CREATE INDEX pr_watches_undelivered ON pr_watches (fired_at) WHERE delivery = 'pending';
CREATE INDEX pr_watches_session ON pr_watches (session_id, created_at);

-- +goose Down
DROP TABLE pr_watches;
