-- +goose Up
-- strategy.max-parallel and job-level jobs.<id>.concurrency are enforced by
-- the claim query. matrix_group groups sibling matrix jobs inside one run;
-- concurrency_group holds the resolved group expression and the *_expr columns
-- preserve raw templates so reruns re-evaluate them at enqueue time.
ALTER TABLE jobs
    ADD COLUMN max_parallel int NOT NULL DEFAULT 0,
    ADD COLUMN matrix_group text NOT NULL DEFAULT '',
    ADD COLUMN concurrency_group text NOT NULL DEFAULT '',
    ADD COLUMN cancel_in_progress boolean NOT NULL DEFAULT false,
    ADD COLUMN concurrency_group_expr text NOT NULL DEFAULT '',
    ADD COLUMN concurrency_cancel_expr text NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS jobs_matrix_group_in_progress_idx
    ON jobs (run_id, matrix_group) WHERE status = 'in_progress';
CREATE INDEX IF NOT EXISTS jobs_concurrency_group_in_progress_idx
    ON jobs (concurrency_group) WHERE status = 'in_progress';

-- +goose Down
DROP INDEX IF EXISTS jobs_concurrency_group_in_progress_idx;
DROP INDEX IF EXISTS jobs_matrix_group_in_progress_idx;
ALTER TABLE jobs
    DROP COLUMN concurrency_cancel_expr,
    DROP COLUMN concurrency_group_expr,
    DROP COLUMN cancel_in_progress,
    DROP COLUMN concurrency_group,
    DROP COLUMN matrix_group,
    DROP COLUMN max_parallel;
