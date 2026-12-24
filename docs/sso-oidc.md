# Generic OIDC SSO

Status: **implemented** in `R7.1` (generic OpenID Connect sign-in plus local
break-glass login). SAML, SCIM, back-channel logout, and multiple IdPs per
instance remain out of scope for `v1.0.0`.

## Configuration

One issuer per KERN instance. An empty `KERN_OIDC_ISSUER` turns SSO off; local
argon2id password login stays available in every configuration.

```sh
KERN_OIDC_ISSUER=https://idp.example.com/realms/kern
KERN_OIDC_CLIENT_ID=kern
KERN_OIDC_CLIENT_SECRET=...
KERN_OIDC_REDIRECT_URL=https://ci.example.com/api/v1/auth/oidc/callback
KERN_OIDC_SCOPES="openid profile email groups"
KERN_OIDC_ROLE_CLAIM=groups
KERN_OIDC_ROLE_MAP="ci-admins:admin,ci-owners:owner"
KERN_OIDC_DEFAULT_ROLE=member
KERN_OIDC_JIT=false
```

- `KERN_OIDC_ISSUER` must match the provider discovery document's `issuer`
  (`{issuer}/.well-known/openid-configuration`). Trailing slashes are
  normalized.
- `KERN_OIDC_CLIENT_ID` and `KERN_OIDC_REDIRECT_URL` are required when the
  issuer is set; the redirect URL must match the IdP registration exactly.
- `KERN_OIDC_SCOPES` defaults to `openid profile email`; scopes may be space or
  comma separated and `openid` is always included.
- `KERN_OIDC_ROLE_MAP` is a comma-separated list of `group:role` pairs with
  roles `owner`, `admin`, or `member`. Invalid entries fail config load.
- `KERN_OIDC_DEFAULT_ROLE` defaults to `member` and must be one of the three
  roles.
- `KERN_OIDC_JIT=false` (default) refuses unknown emails with a clear 403;
  `true` JIT-provisions a local account with `auth_source='oidc'` and an empty
  password hash on first login.

Providers: any generic OIDC provider works, including Dex, Keycloak, and
Authentik. The client uses only the Go standard library (discovery, token
exchange, JWKS/JWT verification) and supports `client_secret_post` and
`client_secret_basic` (selected from discovery metadata; public clients with
PKCE and no secret also work).

## Flow

1. `GET /api/v1/auth/oidc/login?next=/safe/path` loads provider discovery,
   generates `state`, `nonce`, and a PKCE S256 verifier, and stores them in
   `oidc_flows` with a 10-minute TTL. The safe `next` path falls back to `/`
   for absolute URLs, scheme-relative paths, backslashes, and control
   characters. The response sets an HttpOnly `SameSite=Lax` `kern_oidc_state`
   cookie scoped to `/api/v1/auth/oidc` and redirects 302 to the provider's
   `authorization_endpoint` with `response_type=code`, PKCE S256, `state`, and
   `nonce`.
2. `GET /api/v1/auth/oidc/callback` requires the state cookie to match the
   query `state`, atomically deletes and consumes the `oidc_flows` row (single
   use; replayed or expired states are 400 `invalid_state`), and exchanges the
   code at the token endpoint with the stored verifier. A token exchange
   failure is 502 `token_exchange_failed`.
3. ID token validation uses the discovery document's `jwks_uri`: compact JWT
   structure, an asymmetric algorithm allowlist (`RS256/384/512`,
   `PS256/384/512`, `ES256/384/512`; never `none` or `HS*`), signature via
   cached JWKS with one forced refresh when a token presents an unknown `kid`
   (key rotation without restart), exact issuer match, audience containing the
   client id (and `azp` rules for multiple audiences), required `exp`, `nbf`,
   and a constant-time `nonce` match against the flow row.
4. `email` is required and `email_verified=true` (boolean, or string `"true"`)
   is enforced **before** linking an existing local account or JIT-provisioning
   a new one. Missing/unverified email returns 403 and never creates a
   session, link, or account.
5. Identity resolution: an existing `auth_identities` row for
   `('oidc', sub)` resolves the linked user and verifies that the user is still
   a member of the identity's org. Otherwise an existing local user matched
   case-insensitively by email is linked in their primary org; if none exists
   and JIT is on, a user (`auth_source='oidc'`, empty password hash),
   membership, and identity are provisioned atomically in the instance org.
   JIT off returns 403 `user_not_provisioned`.
6. Role resolution reads `KERN_OIDC_ROLE_CLAIM` (string or string array) and
   maps groups through `KERN_OIDC_ROLE_MAP`; precedence is
   `owner > admin > member`, falling back to `KERN_OIDC_DEFAULT_ROLE` when no
   group matches. Linked/IdP users have their `org_members.role` synchronized
   on every SSO login; the last-owner guard still refuses demoting the sole
   owner. Break-glass password logins never change roles.
7. Session issuance is identical to password login: a random token is stored
   hashed in `sessions`, returned in an HttpOnly `SameSite=Lax` `kern_session`
   cookie with the configured `KERN_SESSION_TTL`, audited as `auth.login` with
   metadata `{"provider":"oidc","role":...}`, and the browser is redirected to
   the safe `next` path. Logout clears only the KERN cookie; the IdP session
   persists (standard OIDC). Sessions stay revocable from Settings -> Sessions
   or `DELETE /auth/sessions/{id}`.

## Schema

Migration `migrations/0063_oidc_sso.sql` adds:

- `users.auth_source text NOT NULL DEFAULT 'local' CHECK (auth_source IN ('local','oidc'))`.
- `oidc_flows` (`state` primary key, `nonce`, `code_verifier`, `next_path`,
  `created_at`, `expires_at`) with an expiry index; expired rows are pruned on
  new login starts.
- `auth_identities` (`id`, `user_id`, `org_id`, `provider='oidc'`, `subject`,
  `email`, `created_at`) with unique `(provider, subject)` and indexes on
  user/org. Linking a subject to a non-member user or a foreign org is refused,
  and role sync only touches the identity's bound org.

## Group to role mapping and de-provisioning

- Roles are coarse (`owner`, `admin`, `member`) and map from IdP groups:
  `KERN_OIDC_ROLE_MAP=ci-members:member,ci-admins:admin,ci-owners:owner`.
- A user removed from all mapped groups drops to `KERN_OIDC_DEFAULT_ROLE` on
  their next SSO login, not instantly; use session revocation for immediate
  access removal.

## UI and metadata

`GET /api/v1/meta` exposes `oidc_enabled`, `oidc_issuer`,
`oidc_default_role`, and `oidc_jit`. The login page renders a "Sign in with
SSO" button (carrying the safe `next` path) when `oidc_enabled=true`, and
Settings -> SSO shows a read-only status card (enabled/disabled, issuer,
default role, JIT state). Local password fields remain on the login page as
break-glass.

## What this does NOT include (v1)

- SAML - different protocol; out of scope for `v1.0.0`.
- SCIM provisioning - group sync at login covers the common case.
- Per-project IdP policies - org-level only.
- IdP-initiated logout / back-channel logout - cookie logout is enough for v1.
- Multiple IdPs per org - one issuer per instance.
