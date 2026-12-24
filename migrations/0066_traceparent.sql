-- +goose Up
-- Trace context propagation (R7.4): capture the W3C traceparent of the API
-- request that created a run so runners can continue the trace as child spans.
ALTER TABLE workflow_runs ADD COLUMN IF NOT EXISTS traceparent text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE workflow_runs DROP COLUMN IF EXISTS traceparent;
