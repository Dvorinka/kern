-- +goose Up
-- Drop runners_status_idx (included last_heartbeat_at, preventing HOT updates
-- on every 10s heartbeat) and replace with a partial org index covering online
-- runners without last_heartbeat_at.
DROP INDEX IF EXISTS runners_status_idx;
CREATE INDEX runners_online_org_idx
    ON runners (org_id)
    WHERE status = 'online';

-- Partial index for hourly trimming of old processed webhook delivery payloads.
CREATE INDEX webhook_deliveries_processed_trim_idx
    ON webhook_deliveries (processed_at, id)
    WHERE status = 'processed' AND processed_at IS NOT NULL AND NOT (payload ? 'trimmed');

-- Partial index for bounded backfill of legacy inline workflow_versions rows
-- into workflow_version_bodies.
CREATE INDEX workflow_versions_legacy_inline_idx
    ON workflow_versions (id)
    WHERE content_sha256 = '' AND (content <> '' OR parsed IS NOT NULL);

-- +goose Down
DROP INDEX IF EXISTS workflow_versions_legacy_inline_idx;
DROP INDEX IF EXISTS webhook_deliveries_processed_trim_idx;
DROP INDEX IF EXISTS runners_online_org_idx;
CREATE INDEX runners_status_idx ON runners (status, last_heartbeat_at);
