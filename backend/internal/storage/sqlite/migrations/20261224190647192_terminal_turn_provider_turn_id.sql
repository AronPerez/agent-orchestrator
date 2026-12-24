-- +goose Up
ALTER TABLE session_terminal_turns ADD COLUMN provider_turn_id TEXT NOT NULL DEFAULT '';
ALTER TABLE session_terminal_turns ADD COLUMN follow_up_request TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE session_terminal_turns DROP COLUMN follow_up_request;
ALTER TABLE session_terminal_turns DROP COLUMN provider_turn_id;
