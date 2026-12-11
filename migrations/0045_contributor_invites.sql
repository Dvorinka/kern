-- +goose Up
-- Contributor access: an invite is a single-use, expiring promise of an API
-- token for one GitHub account. The claim proves that account through the
-- GitHub device flow, so a link leaked into PR history is useless to anyone
-- else. The token it mints is an ordinary project-scoped api_tokens row,
-- optionally narrowed to one pull request.
ALTER TABLE api_tokens ADD COLUMN pull_request int NOT NULL DEFAULT 0;
ALTER TABLE api_tokens ADD COLUMN github_login text NOT NULL DEFAULT '';

CREATE TABLE access_invites (
    id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    org_id              uuid NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
    project_id          uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    created_by          uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    profile             text NOT NULL CHECK (profile IN ('viewer', 'contributor', 'maintainer')),
    pull_request        int  NOT NULL DEFAULT 0,
    github_login        text NOT NULL,
    secret_hash         text NOT NULL,
    token_ttl_seconds   int  NOT NULL,
    max_concurrent_jobs int  NOT NULL DEFAULT 1,
    expires_at          timestamptz NOT NULL,
    claimed_at          timestamptz,
    claimed_github_id   bigint,
    token_id            uuid REFERENCES api_tokens(id) ON DELETE SET NULL,
    revoked_at          timestamptz,
    created_at          timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX access_invites_project_idx ON access_invites (project_id, created_at DESC);

-- +goose Down
DROP TABLE access_invites;
ALTER TABLE api_tokens DROP COLUMN github_login;
ALTER TABLE api_tokens DROP COLUMN pull_request;
