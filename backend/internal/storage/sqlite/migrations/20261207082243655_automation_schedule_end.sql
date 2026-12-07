-- +goose Up
-- runs_left is how many more scheduled runs may start; NULL is no limit.
-- ended_at is set once a schedule has run out, by its end date or runs_left.
ALTER TABLE automations ADD COLUMN runs_left INTEGER CHECK (runs_left >= 0);
ALTER TABLE automations ADD COLUMN ended_at TIMESTAMP;

-- +goose Down
ALTER TABLE automations DROP COLUMN ended_at;
ALTER TABLE automations DROP COLUMN runs_left;
