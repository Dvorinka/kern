-- +goose Up
-- Scheduler tick hot path: ActiveRunIDs only needs in_progress runs and checks
-- whether each has a waiting job to advance or no open jobs left to finalize.
-- Partial indexes keep both EXISTS probes index-only instead of scanning jobs.
CREATE INDEX IF NOT EXISTS workflow_runs_in_progress_idx
    ON workflow_runs (created_at)
    WHERE status = 'in_progress';
CREATE INDEX IF NOT EXISTS jobs_run_waiting_idx
    ON jobs (run_id)
    WHERE status = 'waiting';
CREATE INDEX IF NOT EXISTS jobs_run_open_idx
    ON jobs (run_id)
    WHERE status IN ('queued', 'waiting', 'waiting_approval', 'in_progress');

-- +goose Down
DROP INDEX IF EXISTS jobs_run_open_idx;
DROP INDEX IF EXISTS jobs_run_waiting_idx;
DROP INDEX IF EXISTS workflow_runs_in_progress_idx;
