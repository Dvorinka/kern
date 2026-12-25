-- +goose Up
-- HA login rate limiting (R7.3): failed login counters live in Postgres so
-- every API replica enforces the same per-key window. Each key accumulates in
-- fixed window_start buckets; old buckets are pruned by the hourly sweep.
CREATE TABLE login_attempts (
    bucket_key   text NOT NULL,
    window_start timestamptz NOT NULL,
    attempts     integer NOT NULL DEFAULT 0,
    updated_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (bucket_key, window_start)
);
CREATE INDEX login_attempts_window_idx ON login_attempts (window_start);

-- +goose Down
DROP INDEX IF EXISTS login_attempts_window_idx;
DROP TABLE IF EXISTS login_attempts;
