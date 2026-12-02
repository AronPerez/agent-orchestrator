-- +goose Up
-- Off by default: Claude Code and Codex chats get the a2ui_render tool, which
-- shows read-only A2UI surfaces (tables, statuses, links) in the thread.
ALTER TABLE app_settings ADD COLUMN a2ui_chat INTEGER NOT NULL DEFAULT 0
    CHECK (a2ui_chat IN (0, 1));

-- +goose Down
ALTER TABLE app_settings DROP COLUMN a2ui_chat;
