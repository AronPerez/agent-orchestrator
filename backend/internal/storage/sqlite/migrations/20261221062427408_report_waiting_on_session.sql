-- +goose Up
ALTER TABLE reports ADD COLUMN waiting_on_session_id TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE reports DROP COLUMN waiting_on_session_id;
