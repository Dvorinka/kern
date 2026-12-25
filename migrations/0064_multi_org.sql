-- +goose Up
-- Multi-org switching (R7.2): a session remembers which org membership is
-- active; NULL falls back to the user's earliest membership so existing
-- single-org sessions behave unchanged.
ALTER TABLE sessions
    ADD COLUMN active_org_id uuid REFERENCES orgs (id) ON DELETE SET NULL;
CREATE INDEX sessions_active_org_idx ON sessions (active_org_id)
    WHERE active_org_id IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS sessions_active_org_idx;
ALTER TABLE sessions DROP COLUMN IF EXISTS active_org_id;
