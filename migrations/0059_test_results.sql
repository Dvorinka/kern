-- +goose Up
-- Flaky test intelligence (R5.4): per-test results ingested from recognized
-- runner test reports (JUnit XML, go test -json, Playwright JSON). Rows are
-- pruned by KERN_TEST_RESULTS_RETENTION (default 30d).
CREATE TABLE test_results (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id  uuid NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    workflow_id uuid NOT NULL REFERENCES workflows (id) ON DELETE CASCADE,
    run_id      uuid NOT NULL REFERENCES workflow_runs (id) ON DELETE CASCADE,
    job_id      uuid NOT NULL REFERENCES jobs (id) ON DELETE CASCADE,
    sha         text NOT NULL DEFAULT '',
    job_key     text NOT NULL DEFAULT '',
    test_name   text NOT NULL,
    status      text NOT NULL CHECK (status IN ('pass', 'fail', 'skip')),
    duration_ms bigint NOT NULL DEFAULT 0 CHECK (duration_ms >= 0),
    message     text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX test_results_run_idx ON test_results (run_id, created_at);
CREATE INDEX test_results_job_idx ON test_results (job_id);
CREATE INDEX test_results_project_created_idx ON test_results (project_id, created_at DESC);
CREATE INDEX test_results_project_sha_idx ON test_results (project_id, sha, test_name, created_at DESC);

-- +goose Down
DROP TABLE IF EXISTS test_results;
