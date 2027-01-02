-- +goose Up
-- Content-addressable remote build cache (CAS) entries for R12.2.
CREATE TABLE IF NOT EXISTS cas_entries (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id       uuid NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
    project_id   uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    namespace    text NOT NULL,
    digest       text NOT NULL,
    size_bytes   bigint NOT NULL,
    blob_ref     text NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,
    UNIQUE (project_id, namespace, digest)
);

CREATE INDEX IF NOT EXISTS cas_entries_project_lru_idx
    ON cas_entries (project_id, last_used_at ASC);
CREATE INDEX IF NOT EXISTS cas_entries_expires_idx
    ON cas_entries (expires_at);
CREATE INDEX IF NOT EXISTS cas_entries_blob_ref_idx
    ON cas_entries (blob_ref);

-- Recurring failure signatures for failure memory (R12.5 schema readiness).
CREATE TABLE IF NOT EXISTS failure_signatures (
    id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id              uuid NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
    project_id          uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    signature_hash      text NOT NULL,
    classification      text NOT NULL DEFAULT '',
    sample_message      text NOT NULL DEFAULT '',
    first_seen_at       timestamptz NOT NULL DEFAULT now(),
    last_seen_at        timestamptz NOT NULL DEFAULT now(),
    occurrences         int NOT NULL DEFAULT 1,
    resolved_commit_sha text NOT NULL DEFAULT '',
    resolved_at         timestamptz,
    UNIQUE (project_id, signature_hash)
);

-- Content-addressed blob reference lookup indexes so shared CAS blobs are
-- never deleted while another artifact, cache entry, or CAS entry points at them.
CREATE INDEX IF NOT EXISTS artifacts_blob_ref_idx ON artifacts (blob_ref);
CREATE INDEX IF NOT EXISTS cache_entries_blob_ref_idx ON cache_entries (blob_ref);

-- +goose Down
DROP INDEX IF EXISTS cache_entries_blob_ref_idx;
DROP INDEX IF EXISTS artifacts_blob_ref_idx;
DROP TABLE IF EXISTS failure_signatures;
DROP INDEX IF EXISTS cas_entries_blob_ref_idx;
DROP INDEX IF EXISTS cas_entries_expires_idx;
DROP INDEX IF EXISTS cas_entries_project_lru_idx;
DROP TABLE IF EXISTS cas_entries;
