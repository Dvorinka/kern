-- +goose Up
-- Deduplicate workflow_versions full bodies: every push SHA keeps its own
-- lightweight version row (commit_sha, diagnostics, trust), while identical
-- raw YAML + resolved deps + parsed plan live once in workflow_version_bodies.
ALTER TABLE workflow_versions
    ADD COLUMN IF NOT EXISTS content_sha256 text NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS workflow_version_bodies (
    content_sha256 text PRIMARY KEY,
    content        text NOT NULL,
    parsed         jsonb,
    deps           jsonb NOT NULL DEFAULT '{}'::jsonb
);

CREATE INDEX IF NOT EXISTS workflow_versions_dedup_idx
    ON workflow_versions (workflow_id, content_sha256, trusted, valid, created_at DESC)
    WHERE content_sha256 <> '';

CREATE INDEX IF NOT EXISTS workflow_versions_latest_lookup_idx
    ON workflow_versions (workflow_id, created_at DESC);

-- +goose Down
DROP INDEX IF EXISTS workflow_versions_latest_lookup_idx;
DROP INDEX IF EXISTS workflow_versions_dedup_idx;
DROP TABLE IF EXISTS workflow_version_bodies;
ALTER TABLE workflow_versions DROP COLUMN IF EXISTS content_sha256;
