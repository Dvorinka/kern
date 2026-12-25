-- +goose Up
-- Releases ledger (R6.3): enrich the existing releases table with tenant
-- scoping, the tagged commit SHA, linked run, release notes, published time
-- and update time so webhook deliveries can upsert a tenant-isolated ledger.
-- Artifact provenance needs no column: it is derived from persisted artifact,
-- run, job and runner metadata so existing artifacts gain attestations too.
ALTER TABLE releases RENAME COLUMN body TO notes;

ALTER TABLE releases
    ADD COLUMN org_id uuid REFERENCES orgs (id) ON DELETE CASCADE,
    ADD COLUMN sha text NOT NULL DEFAULT '',
    ADD COLUMN run_id uuid REFERENCES workflow_runs (id) ON DELETE SET NULL,
    ADD COLUMN published_at timestamptz,
    ADD COLUMN updated_at timestamptz NOT NULL DEFAULT now();

UPDATE releases r
SET org_id = p.org_id
FROM projects p
WHERE p.id = r.project_id AND r.org_id IS NULL;

DELETE FROM releases WHERE org_id IS NULL;

ALTER TABLE releases ALTER COLUMN org_id SET NOT NULL;

CREATE INDEX releases_org_created_idx
    ON releases (org_id, published_at DESC NULLS LAST, created_at DESC);
CREATE INDEX releases_project_created_idx
    ON releases (project_id, created_at DESC);
CREATE INDEX releases_run_idx ON releases (run_id) WHERE run_id IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS releases_run_idx;
DROP INDEX IF EXISTS releases_project_created_idx;
DROP INDEX IF EXISTS releases_org_created_idx;

ALTER TABLE releases
    DROP COLUMN IF EXISTS updated_at,
    DROP COLUMN IF EXISTS published_at,
    DROP COLUMN IF EXISTS run_id,
    DROP COLUMN IF EXISTS sha,
    DROP COLUMN IF EXISTS org_id;

ALTER TABLE releases RENAME COLUMN notes TO body;
