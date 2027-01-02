-- +goose Up
-- Smart scheduler, shared host-group budgeting, and runner capability discovery.
ALTER TABLE runners
    ADD COLUMN IF NOT EXISTS host_group text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS host_cpu_budget int NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS host_mem_budget_bytes bigint NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS capabilities jsonb NOT NULL DEFAULT '{}'::jsonb;

ALTER TABLE jobs
    ADD COLUMN IF NOT EXISTS est_cpu_milli int NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS est_mem_bytes bigint NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS resource_class text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS critical_path_seconds double precision NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS jobs_queued_class_idx
    ON jobs (priority DESC, queued_at)
    WHERE status = 'queued';

CREATE INDEX IF NOT EXISTS runners_host_group_online_idx
    ON runners (org_id, host_group)
    WHERE status = 'online' AND host_group <> '';

-- +goose Down
DROP INDEX IF EXISTS runners_host_group_online_idx;
DROP INDEX IF EXISTS jobs_queued_class_idx;

ALTER TABLE jobs
    DROP COLUMN IF EXISTS critical_path_seconds,
    DROP COLUMN IF EXISTS resource_class,
    DROP COLUMN IF EXISTS est_mem_bytes,
    DROP COLUMN IF EXISTS est_cpu_milli;

ALTER TABLE runners
    DROP COLUMN IF EXISTS capabilities,
    DROP COLUMN IF EXISTS host_mem_budget_bytes,
    DROP COLUMN IF EXISTS host_cpu_budget,
    DROP COLUMN IF EXISTS host_group;
