-- +goose Up
-- Generic OIDC SSO (R7.1): server-side single-use PKCE flow rows, linked
-- external identities bound to their org, and an auth source marker so
-- JIT-provisioned accounts carry no local password. Existing accounts default
-- to auth_source='local' and stay usable as break-glass logins.
ALTER TABLE users
    ADD COLUMN auth_source text NOT NULL DEFAULT 'local'
        CHECK (auth_source IN ('local', 'oidc'));

CREATE TABLE oidc_flows (
    state         text PRIMARY KEY,
    nonce         text NOT NULL,
    code_verifier text NOT NULL,
    next_path     text NOT NULL DEFAULT '/',
    created_at    timestamptz NOT NULL DEFAULT now(),
    expires_at    timestamptz NOT NULL
);
CREATE INDEX oidc_flows_expires_at_idx ON oidc_flows (expires_at);

CREATE TABLE auth_identities (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    org_id     uuid NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    provider   text NOT NULL CHECK (provider IN ('oidc')),
    subject    text NOT NULL,
    email      text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (provider, subject)
);
CREATE INDEX auth_identities_user_idx ON auth_identities (user_id);
CREATE INDEX auth_identities_org_idx ON auth_identities (org_id);

-- +goose Down
DROP INDEX IF EXISTS auth_identities_org_idx;
DROP INDEX IF EXISTS auth_identities_user_idx;
DROP TABLE IF EXISTS auth_identities;
DROP INDEX IF EXISTS oidc_flows_expires_at_idx;
DROP TABLE IF EXISTS oidc_flows;
ALTER TABLE users DROP COLUMN IF EXISTS auth_source;
