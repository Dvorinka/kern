-- +goose Up
-- Deployment history and promotion/rollback lineage (R6.2): links each
-- deployment to the previous deployment in its environment, records rollback
-- and promotion origin, and stores the optional post-deploy HTTP health-check
-- configuration and result.
ALTER TABLE deployments
    ADD COLUMN previous_deployment_id uuid REFERENCES deployments (id) ON DELETE SET NULL,
    ADD COLUMN rollback_of uuid REFERENCES deployments (id) ON DELETE SET NULL,
    ADD COLUMN promoted_from_env text NOT NULL DEFAULT '',
    ADD COLUMN health_url text NOT NULL DEFAULT '',
    ADD COLUMN health_status text NOT NULL DEFAULT ''
        CHECK (health_status IN ('', 'pending', 'healthy', 'unhealthy')),
    ADD COLUMN health_timeout_seconds integer NOT NULL DEFAULT 10
        CHECK (health_timeout_seconds BETWEEN 1 AND 120),
    ADD COLUMN health_expected_status integer NOT NULL DEFAULT 200
        CHECK (health_expected_status BETWEEN 100 AND 599),
    ADD COLUMN health_checked_at timestamptz,
    ADD COLUMN health_detail text NOT NULL DEFAULT '';

CREATE INDEX deployments_env_created_idx ON deployments (environment_id, created_at DESC);
CREATE INDEX deployments_env_green_idx ON deployments (environment_id, created_at DESC)
    WHERE status = 'success';
CREATE INDEX deployments_rollback_of_idx ON deployments (rollback_of)
    WHERE rollback_of IS NOT NULL;
CREATE INDEX deployments_previous_idx ON deployments (previous_deployment_id)
    WHERE previous_deployment_id IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS deployments_previous_idx;
DROP INDEX IF EXISTS deployments_rollback_of_idx;
DROP INDEX IF EXISTS deployments_env_green_idx;
DROP INDEX IF EXISTS deployments_env_created_idx;
ALTER TABLE deployments
    DROP COLUMN health_detail,
    DROP COLUMN health_checked_at,
    DROP COLUMN health_expected_status,
    DROP COLUMN health_timeout_seconds,
    DROP COLUMN health_status,
    DROP COLUMN health_url,
    DROP COLUMN promoted_from_env,
    DROP COLUMN rollback_of,
    DROP COLUMN previous_deployment_id;
