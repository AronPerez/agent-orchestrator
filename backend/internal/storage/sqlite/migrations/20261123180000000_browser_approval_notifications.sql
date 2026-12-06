-- +goose Up
-- +goose StatementBegin
-- SQLite cannot widen a CHECK constraint in place. Rebuild the table to add
-- browser_approval: an agent's browser action waiting for the user, keyed by
-- source_key "browser_approval:<approval id>" so each approval resolves alone.
--
-- FORK NOTE: upstream wrote this rebuild against a table that has neither the
-- fork's session_stalled and decision_needed types nor the nullable session_id
-- and decision columns (20261117183702303, 20261118232626352). This migration
-- sorts after those, so it keeps that shape and only adds browser_approval.
-- Without this, a database holding a sessionless decision_needed row would
-- fail the copy, and every fork database would lose the decision columns.
CREATE TABLE notifications_next (
    id TEXT PRIMARY KEY,
    session_id TEXT REFERENCES sessions(id) ON DELETE CASCADE,
    project_id TEXT REFERENCES projects(id) ON DELETE CASCADE,
    pr_url TEXT NOT NULL DEFAULT '',
    type TEXT NOT NULL CHECK (type IN (
        'needs_input', 'session_stalled', 'ready_to_merge', 'pr_merged',
        'pr_closed_unmerged', 'review_completed', 'review_changes_requested',
        'decision_needed', 'browser_approval'
    )),
    title TEXT NOT NULL,
    body TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'unread' CHECK (status IN ('read', 'unread')),
    created_at TIMESTAMP NOT NULL,
    resolved_at TIMESTAMP,
    dismissed_at TIMESTAMP,
    source_key TEXT NOT NULL DEFAULT '',
    decision_call_id TEXT NOT NULL DEFAULT '',
    decision_origin_host_id TEXT NOT NULL DEFAULT ''
);

INSERT INTO notifications_next (
    id, session_id, project_id, pr_url, type, title, body, status,
    created_at, resolved_at, dismissed_at, source_key,
    decision_call_id, decision_origin_host_id
)
SELECT id, session_id, project_id, pr_url, type, title, body, status,
    created_at, resolved_at, dismissed_at, source_key,
    decision_call_id, decision_origin_host_id
FROM notifications;

DROP TABLE notifications;
ALTER TABLE notifications_next RENAME TO notifications;

CREATE INDEX idx_notifications_status_history
    ON notifications(status, created_at DESC, id DESC);
CREATE INDEX idx_notifications_history
    ON notifications(created_at DESC, id DESC);
CREATE INDEX idx_notifications_unresolved
    ON notifications(resolved_at, created_at DESC, id DESC);
CREATE INDEX idx_notifications_live_history
    ON notifications(created_at DESC, id DESC) WHERE dismissed_at IS NULL;
CREATE UNIQUE INDEX idx_notifications_open_dedupe
    ON notifications(session_id, type, pr_url)
    WHERE source_key = '' AND (status = 'unread' OR resolved_at IS NULL);
CREATE UNIQUE INDEX idx_notifications_source_dedupe
    ON notifications(source_key) WHERE source_key <> '';
CREATE INDEX idx_notifications_session ON notifications(session_id);
CREATE UNIQUE INDEX idx_notifications_decision_call
    ON notifications(decision_call_id) WHERE decision_call_id <> '';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DELETE FROM notifications WHERE type = 'browser_approval';

CREATE TABLE notifications_previous (
    id TEXT PRIMARY KEY,
    session_id TEXT REFERENCES sessions(id) ON DELETE CASCADE,
    project_id TEXT REFERENCES projects(id) ON DELETE CASCADE,
    pr_url TEXT NOT NULL DEFAULT '',
    type TEXT NOT NULL CHECK (type IN (
        'needs_input', 'session_stalled', 'ready_to_merge', 'pr_merged',
        'pr_closed_unmerged', 'review_completed', 'review_changes_requested',
        'decision_needed'
    )),
    title TEXT NOT NULL,
    body TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'unread' CHECK (status IN ('read', 'unread')),
    created_at TIMESTAMP NOT NULL,
    resolved_at TIMESTAMP,
    dismissed_at TIMESTAMP,
    source_key TEXT NOT NULL DEFAULT '',
    decision_call_id TEXT NOT NULL DEFAULT '',
    decision_origin_host_id TEXT NOT NULL DEFAULT ''
);

INSERT INTO notifications_previous (
    id, session_id, project_id, pr_url, type, title, body, status,
    created_at, resolved_at, dismissed_at, source_key,
    decision_call_id, decision_origin_host_id
)
SELECT id, session_id, project_id, pr_url, type, title, body, status,
    created_at, resolved_at, dismissed_at, source_key,
    decision_call_id, decision_origin_host_id
FROM notifications;

DROP TABLE notifications;
ALTER TABLE notifications_previous RENAME TO notifications;

CREATE INDEX idx_notifications_status_history
    ON notifications(status, created_at DESC, id DESC);
CREATE INDEX idx_notifications_history
    ON notifications(created_at DESC, id DESC);
CREATE INDEX idx_notifications_unresolved
    ON notifications(resolved_at, created_at DESC, id DESC);
CREATE INDEX idx_notifications_live_history
    ON notifications(created_at DESC, id DESC) WHERE dismissed_at IS NULL;
CREATE UNIQUE INDEX idx_notifications_open_dedupe
    ON notifications(session_id, type, pr_url)
    WHERE source_key = '' AND (status = 'unread' OR resolved_at IS NULL);
CREATE UNIQUE INDEX idx_notifications_source_dedupe
    ON notifications(source_key) WHERE source_key <> '';
CREATE INDEX idx_notifications_session ON notifications(session_id);
CREATE UNIQUE INDEX idx_notifications_decision_call
    ON notifications(decision_call_id) WHERE decision_call_id <> '';
-- +goose StatementEnd
