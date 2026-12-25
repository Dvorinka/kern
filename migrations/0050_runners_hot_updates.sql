-- +goose Up
-- Reduce runners/jobs update bloat with HOT-friendly fillfactor and cover
-- hot lookups that previously seq-scanned.
ALTER TABLE runners SET (fillfactor = 80);
ALTER TABLE jobs SET (fillfactor = 90);

DROP INDEX IF EXISTS exec_requests_pending_idx;
CREATE INDEX IF NOT EXISTS exec_requests_pending_idx
    ON exec_requests (job_id, created_at)
    WHERE state = 'pending';

CREATE INDEX IF NOT EXISTS api_tokens_token_hash_idx
    ON api_tokens (token_hash);

-- +goose Down
DROP INDEX IF EXISTS api_tokens_token_hash_idx;
DROP INDEX IF EXISTS exec_requests_pending_idx;
CREATE INDEX IF NOT EXISTS exec_requests_pending_idx
    ON exec_requests (created_at)
    WHERE state = 'pending';
ALTER TABLE jobs SET (fillfactor = 100);
ALTER TABLE runners SET (fillfactor = 100);
