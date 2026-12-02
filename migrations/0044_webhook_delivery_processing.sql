-- +goose Up
ALTER TABLE webhook_deliveries
    DROP CONSTRAINT IF EXISTS webhook_deliveries_status_check,
    ADD CONSTRAINT webhook_deliveries_status_check
        CHECK (status IN ('received', 'processing', 'processed', 'ignored', 'failed'));
ALTER TABLE webhook_deliveries ADD COLUMN IF NOT EXISTS claimed_at timestamptz;

-- +goose Down
UPDATE webhook_deliveries SET status = 'received' WHERE status = 'processing';
ALTER TABLE webhook_deliveries DROP COLUMN IF EXISTS claimed_at;
ALTER TABLE webhook_deliveries
    DROP CONSTRAINT IF EXISTS webhook_deliveries_status_check,
    ADD CONSTRAINT webhook_deliveries_status_check
        CHECK (status IN ('received', 'processed', 'ignored', 'failed'));
