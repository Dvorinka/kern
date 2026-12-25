-- +goose Up
-- DB-backed rolling runner self-update coordination (R5.1): one runner per
-- label pool may be pending/draining/swapping/verifying at a time, and the
-- state survives API restarts instead of an in-memory lease.
ALTER TABLE runners
    ADD COLUMN update_state text NOT NULL DEFAULT ''
        CHECK (update_state IN ('', 'pending', 'draining', 'swapping', 'verifying', 'rollback', 'failed')),
    ADD COLUMN update_target_version text NOT NULL DEFAULT '',
    ADD COLUMN update_started_at timestamptz,
    ADD COLUMN update_error text NOT NULL DEFAULT '';

CREATE INDEX runners_update_state_idx ON runners (update_state) WHERE update_state <> '';

-- +goose Down
DROP INDEX IF EXISTS runners_update_state_idx;
ALTER TABLE runners
    DROP COLUMN IF EXISTS update_error,
    DROP COLUMN IF EXISTS update_started_at,
    DROP COLUMN IF EXISTS update_target_version,
    DROP COLUMN IF EXISTS update_state;
