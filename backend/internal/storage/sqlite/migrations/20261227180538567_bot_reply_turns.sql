-- +goose Up
-- The user's message that a bot's reply was given to its orchestrator with. When
-- that message is dropped from the queue, the reply is still owed.
CREATE TABLE bot_reply_turns (
    origin_session_id TEXT NOT NULL,
    client_message_id TEXT NOT NULL,
    target_project_id TEXT NOT NULL,
    turn_id           TEXT NOT NULL,
    PRIMARY KEY (origin_session_id, client_message_id, target_project_id),
    FOREIGN KEY (origin_session_id, client_message_id, target_project_id)
        REFERENCES bot_mentions(origin_session_id, client_message_id, target_project_id) ON DELETE CASCADE
);

CREATE INDEX idx_bot_reply_turns_turn ON bot_reply_turns(turn_id);

-- +goose Down
DROP TABLE bot_reply_turns;
