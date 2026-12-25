-- +goose Up
-- ClaimJob short-circuits concurrency-group cancellation when no queued job
-- declares a group, and PromoteQueuedRuns scans queued runs in FIFO order.
CREATE INDEX IF NOT EXISTS jobs_queued_concurrency_group_idx
    ON jobs (concurrency_group)
    WHERE status = 'queued' AND concurrency_group <> '';
CREATE INDEX IF NOT EXISTS workflow_runs_queued_idx
    ON workflow_runs (created_at, id)
    WHERE status = 'queued';

-- +goose Down
DROP INDEX IF EXISTS workflow_runs_queued_idx;
DROP INDEX IF EXISTS jobs_queued_concurrency_group_idx;
