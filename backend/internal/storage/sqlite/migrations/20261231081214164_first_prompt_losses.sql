-- +goose Up
CREATE TABLE first_prompt_losses (
    turn_id TEXT NOT NULL PRIMARY KEY REFERENCES conversation_turns(id) ON DELETE CASCADE
) WITHOUT ROWID;

-- +goose Down
CREATE TEMP TABLE first_prompt_losses_guard (has_rows INTEGER NOT NULL CHECK (has_rows = 0));
INSERT INTO first_prompt_losses_guard SELECT EXISTS (SELECT 1 FROM first_prompt_losses);
DROP TABLE first_prompt_losses_guard;
DROP TABLE first_prompt_losses;
