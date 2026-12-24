-- +goose Up
-- Distinguish terminal dead-letter rows from successful deliveries so
-- operators can inspect both timestamps in the notification delivery log.
ALTER TABLE notify_deliveries ADD COLUMN dead_at timestamptz;

-- +goose Down
ALTER TABLE notify_deliveries DROP COLUMN IF EXISTS dead_at;
