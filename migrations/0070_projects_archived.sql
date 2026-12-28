-- +goose Up
-- Soft archive for projects: archived projects keep their history and
-- configuration visible but refuse new runs until unarchived. Hard deletion
-- stays a separate explicit operation.
ALTER TABLE projects ADD COLUMN archived_at timestamptz;
CREATE INDEX projects_org_archived_idx ON projects (org_id, archived_at);

-- +goose Down
DROP INDEX IF EXISTS projects_org_archived_idx;
ALTER TABLE projects DROP COLUMN IF EXISTS archived_at;
