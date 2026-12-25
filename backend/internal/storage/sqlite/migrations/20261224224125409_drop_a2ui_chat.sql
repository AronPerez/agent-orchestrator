-- +goose Up
ALTER TABLE app_settings DROP COLUMN a2ui_chat;

-- +goose Down
ALTER TABLE app_settings ADD COLUMN a2ui_chat INTEGER NOT NULL DEFAULT 0
    CHECK (a2ui_chat IN (0, 1));
