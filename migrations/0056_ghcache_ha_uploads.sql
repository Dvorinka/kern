-- +goose Up
-- ghcache upload sessions live in Postgres so any API replica can serve
-- PATCH/commit (#369); updated_at lets the stale-session sweeper distinguish
-- an abandoned reservation from an active long upload on another replica.
ALTER TABLE gh_cache_uploads
    ADD COLUMN IF NOT EXISTS updated_at timestamptz NOT NULL DEFAULT now();
CREATE INDEX IF NOT EXISTS gh_cache_uploads_updated ON gh_cache_uploads(updated_at);

-- +goose Down
DROP INDEX IF EXISTS gh_cache_uploads_updated;
ALTER TABLE gh_cache_uploads DROP COLUMN IF EXISTS updated_at;
