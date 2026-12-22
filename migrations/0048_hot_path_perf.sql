-- +goose Up
CREATE INDEX IF NOT EXISTS workflow_versions_latest_valid_trusted_idx
    ON workflow_versions (workflow_id, created_at DESC)
    WHERE valid AND trusted;
CREATE INDEX IF NOT EXISTS exec_requests_pending_idx
    ON exec_requests (created_at)
    WHERE state = 'pending';
CREATE INDEX IF NOT EXISTS jobs_runner_in_progress_idx
    ON jobs (runner_id)
    WHERE status = 'in_progress' AND runner_id IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS jobs_runner_in_progress_idx;
DROP INDEX IF EXISTS exec_requests_pending_idx;
DROP INDEX IF EXISTS workflow_versions_latest_valid_trusted_idx;
