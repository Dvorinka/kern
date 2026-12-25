-- +goose Up
-- Mark the synthetic job that represents a reusable-workflow call so the
-- orchestrator can propagate a called job's failure/cancellation into
-- needs.<caller>.result instead of leaving the caller skipped.
ALTER TABLE jobs ADD COLUMN boundary boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE jobs DROP COLUMN boundary;
