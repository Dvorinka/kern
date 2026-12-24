-- +goose Up
-- OOM retry memory-tier boost (R5.3): automatic oom requeues record a bounded
-- multiplier applied to the next attempt's job memory limit. Default 1 means
-- no boost; the runner still clamps the boosted limit to its host ceiling and
-- ignores the factor for untrusted fork/pull_request runs.
ALTER TABLE jobs
    ADD COLUMN mem_boost_factor double precision NOT NULL DEFAULT 1
        CHECK (mem_boost_factor >= 1 AND mem_boost_factor <= 2);

-- +goose Down
ALTER TABLE jobs DROP COLUMN IF EXISTS mem_boost_factor;
