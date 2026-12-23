-- +goose Up
ALTER TABLE backlog_tasks ADD COLUMN origin_turn_id TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE backlog_tasks DROP COLUMN origin_turn_id;
