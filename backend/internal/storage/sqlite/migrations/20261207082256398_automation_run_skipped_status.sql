-- A skipped run never started: a rule that runs more than once a day passed
-- over it, and error_message says why. SQLite cannot ALTER a CHECK constraint,
-- so rewrite the table's schema text. writable_schema changes run outside a
-- transaction; RESET forces SQLite to reparse the schema. The replacements are
-- no-ops on a schema that already has the value.

-- +goose NO TRANSACTION
-- +goose Up
-- +goose StatementBegin
PRAGMA writable_schema = ON;
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE sqlite_master SET sql = replace(sql, '''completed'', ''failed''))', '''completed'', ''failed'', ''skipped''))')
WHERE type = 'table' AND name = 'automation_runs';
-- +goose StatementEnd
-- +goose StatementBegin
PRAGMA writable_schema = RESET;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TEMP TABLE IF NOT EXISTS automation_run_skipped_guard (valid INTEGER NOT NULL CHECK (valid = 1));
-- +goose StatementEnd
-- +goose StatementBegin
INSERT INTO automation_run_skipped_guard (valid)
SELECT instr(sql, '''completed'', ''failed'', ''skipped''))') > 0
FROM sqlite_master WHERE type = 'table' AND name = 'automation_runs';
-- +goose StatementEnd
-- +goose StatementBegin
DROP TABLE automation_run_skipped_guard;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
UPDATE automation_runs SET status = 'failed' WHERE status = 'skipped';
-- +goose StatementEnd
-- +goose StatementBegin
PRAGMA writable_schema = ON;
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE sqlite_master SET sql = replace(sql, '''completed'', ''failed'', ''skipped''))', '''completed'', ''failed''))')
WHERE type = 'table' AND name = 'automation_runs';
-- +goose StatementEnd
-- +goose StatementBegin
PRAGMA writable_schema = RESET;
-- +goose StatementEnd
