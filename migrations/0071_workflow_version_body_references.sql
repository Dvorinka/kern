-- +goose Up
-- Orphan cleanup looks up bodies across workflows. Older inline versions
-- have no body reference and need no index entry.
CREATE INDEX workflow_versions_body_reference_idx
    ON workflow_versions (content_sha256)
    WHERE content_sha256 <> '';

-- +goose Down
DROP INDEX workflow_versions_body_reference_idx;
