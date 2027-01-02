-- +goose Up
-- Distinguish an operator drain from the temporary drain a rolling
-- self-update applies, so a drained runner can still update and keep its
-- operator drain state afterwards. Empty means not draining.
ALTER TABLE runners ADD COLUMN IF NOT EXISTS drain_reason text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE runners DROP COLUMN IF EXISTS drain_reason;
