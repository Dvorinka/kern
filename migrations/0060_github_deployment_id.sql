-- +goose Up
-- GitHub Deployments API sync (R6.1): each KERN deployment maps to one
-- GitHub Deployment created on its first status transition. NULL means the
-- deployment is not yet synced (no repo binding, feature skipped, or the
-- GitHub App lacks deployments:write).
ALTER TABLE deployments
    ADD COLUMN github_deployment_id bigint;

-- +goose Down
ALTER TABLE deployments DROP COLUMN github_deployment_id;
