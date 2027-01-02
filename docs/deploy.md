# Deploying KERN

This is the production deployment checklist (Linux host or container with
Docker Compose, public ingress or tunnel, GitHub App). Adjust names and URLs to
your environment; the order matters.

## Prerequisites

- A Linux host or container with Docker. On an unprivileged LXC or container,
  enable the nesting/keyctl or equivalent container features Docker needs.
- A public ingress path for webhooks: a cloudflared named tunnel, a reverse
  proxy, or any stable URL that reaches the api on port 8080.
- The repo checked out somewhere persistent, e.g. `/opt/kern/src`.

## 1. Secrets file

Copy `.env.example` to `/opt/kern/.env` and fill in at least the bootstrap values.

Only bootstrap values must live in this file: the session and secret keys, the
database URL, the listen address, the bootstrap admin, the runner join token,
and the release repo. Every other `KERN_*` setting is described by the typed
runtime registry and can be set after boot from Settings → Runtime,
`kern settings set --scope runtime <key> <value>`, or the `manage_settings`
MCP tool. A runtime write is persisted, applied live when the setting is hot,
and projected back into this file atomically for the next start, so the two
stay in step. Point `KERN_ENV_FILE` at this file when it is not
`/opt/kern/.env`. See [connect.md](connect.md#instance-runtime-settings).

The values below can be set either here (first boot, or anything a runtime
write cannot express) or from the runtime surface above:

- `KERN_SESSION_SECRET` — 32+ random characters.
- `KERN_SECRET_KEY` — exactly 32 bytes (AES-256 for stored secrets).
- `KERN_RUNNER_JOIN_TOKEN` — random shared token the runner registers with.
- `KERN_PUBLIC_URL` — the public URL, e.g. `https://kern.example.com`. Commit
  statuses and check runs link back to runs at this URL. Those links open
  without a login only when the org setting `public_ci` is `on` (Settings →
  Public runs, default off).
- `KERN_BOOTSTRAP_EMAIL` / `KERN_BOOTSTRAP_PASSWORD` — first admin login.
- `KERN_GITHUB_APP_ID`, `KERN_GITHUB_APP_PRIVATE_KEY_FILE`,
  `KERN_GITHUB_WEBHOOK_SECRET` — see section 3.
- Optional job OIDC: `KERN_OIDC_ISSUER_KEY_FILE` - an explicit PEM RSA
  (>=2048-bit) or P-256 EC signing key enabling `id-token: write` job tokens,
  and `KERN_OIDC_ISSUER_URL` to override the issuer (defaults to
  `KERN_PUBLIC_URL`). Compose mounts the host PEM from
  `KERN_OIDC_ISSUER_KEY_HOST_FILE` at `/run/kern-oidc-key.pem` read-only; set
  `KERN_OIDC_ISSUER_KEY_FILE=/run/kern-oidc-key.pem` and the host path to
  enable it. Leave the key file empty to disable the feature; the discovery
  and JWKS documents live at `/.well-known/openid-configuration` and
  `/.well-known/jwks.json`. See [job-oidc.md](job-oidc.md) for key generation,
  KERN-native signed provenance, and GitHub attestation action constraints.
- Optional native TLS: set both `KERN_TLS_CERT` and `KERN_TLS_KEY` to PEM file
  paths to switch `cmd/api` from `ListenAndServe` to `ListenAndServeTLS`.
  Leaving both empty keeps plain HTTP for a TLS-terminating tunnel/proxy;
  setting only one fails config validation at startup. Missing/unreadable
  paths also fail at startup.
- Optional org-wide quotas: `KERN_ORG_BLOB_QUOTA_MB` caps total live artifact
  bytes per organization (over-quota uploads return `413
  org_blob_quota_exceeded` and the rejected blob is deleted);
  `KERN_ORG_MAX_RUNS_PER_HOUR` caps new runs per organization per rolling hour
  (`429 org_run_quota_exceeded`). Both default to `0` (unlimited); enforcement
  is Postgres-backed and org-scoped.
- Optional: `KERN_RUNNER_CONCURRENCY` (jobs in parallel on this runner; unset
  means one worker per CPU, and `1` gives that single job every CPU unless
  `KERN_JOB_CPUS` is set), `KERN_RUNNER_MAX_CONCURRENCY` (elastic burst slot
  ceiling above `KERN_RUNNER_CONCURRENCY`, ramping +1 slot above active load
  only while CPU is below 60%, memory/IO PSI stay under half the gate, memory
  headroom is at least 2x the floor, and no claim gate is engaged; `0` = off),
  `KERN_RUNNER_LOAD_GATE` (pause claiming above n*CPU
  load; host-wide loadavg inside an LXC, so prefer `KERN_RUNNER_PSI_GATE` on
  shared hosts), `KERN_RUNNER_PSI_GATE` (Linux cgroup v2 PSI `some avg10` gate;
  the compose runner sets `cgroupns: host`, and external containerized agents
  should run with `--cgroupns host`),
  `KERN_RUNNER_MEM_LIMIT_BYTES` (explicit memory budget for runners inside
  memory-capped containers/VMs), `KERN_RUNNER_CACHE_MAX_BYTES`,
  `KERN_CACHE_CODEC` (`zstd` or `gzip`), `KERN_GIT_MIRRORS` (toggle bare-mirror
  checkouts), `KERN_JOB_CPUS` (unset uses the host CPU ceiling so idle cores
  are usable; concurrent jobs share fairly via CFS), `KERN_JOB_MEMORY`,
  `KERN_LOG_RETENTION`, `KERN_SOURCE_RETENTION`,
  `KERN_CACHE_MAX_AGE`, `SENTRY_DSN`/`SENTRY_ENVIRONMENT` (Rustrak/Sentry error
  reporting), and `OTEL_EXPORTER_OTLP_ENDPOINT`/`OTEL_EXPORTER_OTLP_PROTOCOL`/
  `OTEL_EXPORTER_OTLP_HEADERS` (OTLP/HTTP tracing; `kern-api` and
  `kern-runner` both export to it when configured, protocol must be
  `http/protobuf` or unset). Semantic conventions are pinned to
  OpenTelemetry semantic conventions v1.45.0, `OTEL_RESOURCE_ATTRIBUTES` extends the resource, and
  `OTEL_BSP_SCHEDULE_DELAY`/`OTEL_BSP_EXPORT_TIMEOUT`/
  `OTEL_BSP_MAX_EXPORT_BATCH_SIZE`/`OTEL_BSP_MAX_QUEUE_SIZE` tune batching.
  Runs persist the creating request's W3C `traceparent` and runners continue
  it as child job/step spans. `/api/v1/metrics` is rendered with
  `prometheus/client_golang` and a 15s background DB collector so scrapes do
  not run aggregate queries. A job opts into several runners with
  `strategy.split` (a count, or `auto` for the sum of free slots matching
  `runs-on`). Each shard is a full checkout.
- `KERN_GEOIP_URL` (opt-in, empty by default) - egress-IP lookup template for
  the dashboard fleet map, for example `https://ipwho.is/{ip}` (ipapi.co-shaped
  endpoints also parse). The API resolves each runner's connecting IP plus its
  own egress once; both are coarse city-level fixes the operator can override
  on the runners page. Leave empty, or set `off`/`none`, to disable remote
  lookups; runner IPs are never sent to a third party unless this is set.
- `KERN_GEOIP_MMDB` (opt-in, empty by default) - path to a local MaxMind City
  `.mmdb` file. Resolves runner IPs without any network request and is the
  preferred choice for air-gapped installs.
- `KERN_GEOCODE_URL` (opt-in, empty by default) - reverse-geocoding template
  with `{lat}` and `{lon}`, for example
  `https://nominatim.openstreetmap.org/reverse?format=jsonv2&zoom=10&lat={lat}&lon={lon}`.
  The server proxies the request; leave empty to keep reverse geocoding off
  (city/country can still be typed manually).
- `KERN_CSP_CLOUDFLARE_INSIGHTS=true` (default false) - adds
  `https://static.cloudflareinsights.com` to `script-src` only if you inject
  the Cloudflare Insights beacon yourself. The default CSP is same-origin for
  scripts/styles/fonts/connect; console fonts are self-hosted.

### GitHub App repository auto-connect

`auto_connect_repos=on` (org setting, default `off`) makes GitHub App
`installation` and `installation_repositories` webhooks auto-create missing
projects for delivered repositories and queue initial workflow discovery.
`removed`/`deleted` events are audited only; projects and historical runs are
kept. The manifest asks for `installation` +
`installation_repositories` events; pre-existing Apps must add them in GitHub
settings before deliveries arrive.

### Generic OIDC SSO (optional)

`KERN_OIDC_ISSUER` empty leaves SSO off. Local password login stays enabled
as break-glass in every configuration. To enable SSO against Dex, Keycloak,
Authentik, or any generic OIDC provider, fill in:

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

- Discovery is read from `{KERN_OIDC_ISSUER}/.well-known/openid-configuration`;
  the redirect URL must match the IdP client registration exactly and normally
  equals `${KERN_PUBLIC_URL}/api/v1/auth/oidc/callback`.
- Login uses PKCE S256, state (bound to an HttpOnly `kern_oidc_state` cookie),
  nonce, single-use `oidc_flows` rows (10 minute TTL), ID token signature via
  JWKS with kid-rotation refresh, and an asymmetric `alg` allowlist (never
  `none` or `HS*`).
- The IdP must assert `email_verified=true` before an email can link to an
  existing local account. Group claims map to `owner`, `admin`, or `member`
  with owner winning; roles sync on each SSO login. Unmapped users get
  `KERN_OIDC_DEFAULT_ROLE`.
- Set `KERN_OIDC_JIT=true` to provision unknown verified emails as
  `auth_source=oidc` users with no password hash; with the default `false` they
  receive a clear 403. Logout clears only the KERN session cookie; revoke
  sessions in Settings -> Sessions or via `DELETE /api/v1/auth/sessions/{id}`.
  See [sso-oidc.md](sso-oidc.md) for the full design and non-goals.

### Multi-org switching (optional)

A user can belong to more than one organization through `org_members`. A
browser session remembers its active org (`sessions.active_org_id`, migration
`migrations/0064_multi_org.sql`); the console header shows an org switcher only when the
user belongs to more than one org, and Settings -> Organizations lists
memberships with a Switch action.

- `GET /api/v1/orgs` lists the caller's memberships (active flag, role).
- `POST /api/v1/auth/switch-org` verifies membership and updates the calling
  session's active org (`{"org_id": "<uuid>"}` or `{"slug": "..."}`); non-members
  and foreign org ids return `404`. API tokens are not switched per session.
- `POST /api/v1/orgs` lets an existing `owner` create a new org (created with
  that user as owner) when `KERN_ALLOW_ORG_CREATE=true` (default). Set
  `KERN_ALLOW_ORG_CREATE=false` to keep a single-tenant deployment: creation
  returns `403` and `/api/v1/meta` reports `allow_org_create: false`.
- Roles, RBAC, secrets, runners, audit, and all project resources remain scoped
  to the session's active org; the exhaustive two-org isolation suite covers
  every registered REST route, all 30 canonical MCP tools (plus legacy aliases), and MCP resources.

## 2. Bring the stack up

```sh
cd /opt/kern/src
docker compose -f deployments/docker-compose.yml --env-file /opt/kern/.env up -d --build
```

The compose file runs three services: `postgres`, `api` (serves the SPA and
the API on :8080), `runner` (executes jobs; mounts the host docker socket).
The `runner` service is behind the `runner` compose profile — a bare `up`
starts only the control plane; add `--profile runner` (or
`COMPOSE_PROFILES=runner`) on hosts that should also run jobs.

Important detail: job bind mounts are resolved by the *host* docker daemon,
so the runner's work root must be the same path inside and outside its
container. The compose file already mounts `${KERN_RUNNER_WORK:-/opt/kern/work}`
at `/opt/kern/work` for exactly this reason — keep the two paths identical.
Containerized runners should additionally mount `<work-root>/_cache` at
`/kern/cache` rather than relying on the runner's symlink fallback, and keep
Docker CLI state persistent with `DOCKER_CONFIG=<work-root>/home/.docker` (the
one-liners printed by `kern runners enroll` and the web UI include both).

Verify: `curl -s localhost:8080/healthz` and log in at the web UI with the
bootstrap admin.

Shared-host sizing is part of the recipe: on a Proxmox LXC fleet, see
[runner-fleet-shared-hosts.md](runner-fleet-shared-hosts.md) for the tested
runner caps (`KERN_CONTROL_URL` over LAN, concurrency 1, `KERN_JOB_CPUS=4`,
PSI gate 25) and the conservative co-located compose-runner settings.

Set `KERN_VERSION` to the release you are deploying (`v0.4.2`, not `dev`)
before the build. An unstamped binary reports `dev`, and automatic apply
refuses to compare that.

## 2b. Multi-replica HA smoke deployment

`deployments/docker-compose.ha.yml` runs two `api` replicas (`api1`, `api2`)
behind a minimal HAProxy reverse proxy on `:8080` (stats at
`http://127.0.0.1:8404/stats`) against shared PostgreSQL and MinIO (S3 blob
driver), with a one-shot `minio-init` container creating the bucket. It is the
reproducible HA smoke target; the single-replica
`deployments/docker-compose.yml` remains the default lightweight deploy.

```sh
docker compose -f deployments/docker-compose.ha.yml --env-file /opt/kern/.env up -d --build
curl -s localhost:8080/healthz
```

- Both replicas share Postgres and MinIO. Login failure buckets live in
  `login_attempts` (migration `0065`), so the rate limit and lockout apply
  uniformly across replicas; the scheduler loop remains leader-gated by the
  Postgres advisory lock and job claiming is `FOR UPDATE SKIP LOCKED`.
  `api2` waits for `api1` to become healthy so migrations and bootstrap finish
  once before the second replica starts.
- Org-wide quotas (`KERN_ORG_BLOB_QUOTA_MB`, `KERN_ORG_MAX_RUNS_PER_HOUR`) are
  read by both replicas from the shared environment and enforced in Postgres
  transactions with the org row locked (`413 org_blob_quota_exceeded` /
  `429 org_run_quota_exceeded`).
- Native TLS is direct-to-API only: set `KERN_TLS_CERT` and `KERN_TLS_KEY` on
  a replica to serve HTTPS; the compose files terminate TLS at the ingress
  proxy/tunnel instead.
- Honest HA boundary: MCP streamable-HTTP sessions (`mcpSessions`) and live
  preview reverse-tunnel connections (`previews`) are still per-replica
  in-process state. Ordinary REST/UI traffic, webhooks, auth/session cookies,
  login limits, scheduler leadership, claiming, and S3-backed artifacts/cache
  work across replicas; use sticky routing or a single replica for MCP/preview
  sessions until those hubs are shared.

## 2a. Automatic updates

The API container cannot replace itself. Apply is a second process.

1. Settings → Automatic updates, or `kern settings set auto_update on`.
   The default is off. Turning it on does nothing until a release carries
   a signed `kern-update.json`.
2. Start the sidecar once: `docker compose -f deployments/docker-compose.yml --env-file /opt/kern/.env --profile update up -d`.
   It polls `GET /api/v1/update/plan` with the runner join token. When the
   plan says apply, it `git fetch`es the manifest's commit, fast-forwards
   `master` only, and runs `docker compose up -d --build --no-deps api`
   from `deployments/` with `KERN_VERSION` set to the release tag. A dirty
   checkout or a non-fast-forward is reported and not forced.
3. External runners (not the compose service) opt in with
   `KERN_RUNNER_UPDATE=1`. The heartbeat drives a Postgres-backed rolling
   rollout state machine (`runners.update_state`): at most one runner per
   `self-hosted` OS/arch label pool may be `pending`/`draining`/`swapping`/
   `verifying` at a time. The chosen runner drains new claims, waits for its
   in-flight jobs to finish, receives the pinned
   `ghcr.io/dvorinka/kern-runner@sha256:…` offer, replaces its container while
   preserving bind mounts, memory/cgroup settings and `--cgroupns`, and clears
   back to idle on its first healthy heartbeat reporting the target version
   (immediately releasing the pool lock for the next runner). If the new
   container crashes or fails its startup health probe within 30s the runner
   restores `<name>-prev`; if the control plane sees no healthy heartbeat
   within 5 minutes of `swapping` it marks the runner `rollback` and releases
   the pool. The compose runner leaves `KERN_RUNNER_UPDATE` unset; the sidecar
   rebuilds it.
   Bare-binary runners (`kern-runner` launched directly, e.g. the Windows
   scheduled-task deployment) take the same opt-in: instead of a container
   digest the heartbeat carries the release's `kern-runner-<os>-<arch>`
   archive URL and its sha256, the runner downloads, verifies, stages the
   new binary beside the old one, and relaunches. Windows Git Bash is the
   supported shell there — plans that assume `/usr/local/bin` will not. The
   binary's directory must be writable by the runner user (the update stages
   `<binary>.new` beside the executable before the rename); otherwise
   self-update fails with `permission denied` and the operator must install
   the release binary manually.
   Org settings `min_runner_version` (empty = off) and
   `quarantine_dev_runners` (`off` default) exclude non-compliant or `dev`
   runners from `ClaimJob` whenever at least one compliant online peer covers
   the job's `runs-on` labels; they still claim when zero compliant peers exist
   so a fleet is never stranded. Exclusions are audited as
   `runner.quarantined_excluded` (throttled per runner per hour).

The signature is ed25519. The public key is compiled into the API. The
private key is the GitHub secret `KERN_UPDATE_SIGNING_KEY`, used by
`.github/workflows/release.yml` after the images are pushed. A release without that asset
stays informational: the settings page shows it and nothing is applied.
The first deploy of this mechanism is still the command above. Later
releases apply themselves only after that sidecar is running and the
running version is a real dotted triple.

## 3. GitHub App

The App is the event source and the status poster.

1. Create the App (GitHub → Developer settings → GitHub Apps → New): any name,
   homepage `https://kern.example.com`, webhook URL
   `https://kern.example.com/api/v1/webhooks/github`, webhook secret = the
   `KERN_GITHUB_WEBHOOK_SECRET` value, permissions: Contents read/write,
   Commit statuses read/write, Checks read/write, Pull requests read,
   Deployments read/write, Actions read/write. Events: push,
   pull_request, check_run, check_suite, merge_group (new manifest-flow apps
   subscribe to these; pre-existing Apps must tick the events in GitHub
   settings). Checks write is what lets GitHub render the job table on the
   commit. Statuses still post if that permission is missing. Deployments
   write enables GitHub Deployment/Deployment Status sync for environment jobs
   (new manifest-flow apps request it automatically; pre-existing Apps must add
   the permission, otherwise sync degrades to a throttled warning).
2. Download the private key; place it at the path in
   `KERN_GITHUB_APP_PRIVATE_KEY_FILE` and `chmod 0644` — the api container runs
   as a non-root user and must be able to read it. The compose file mounts
   `KERN_GITHUB_APP_KEY_FILE` to `/run/kern-app.pem`.
3. Install the App on the org/repos.
4. Restart the api (`docker compose ... up -d --build`) so the env takes effect.

Statuses then post as `<app-slug>[bot]` with context `kern/<workflow>`. The
browser-based manifest flow (`Connect GitHub` on the projects page) is an
alternative self-serve path for other users; it needs `KERN_PUBLIC_URL`
pointing at the public URL.

Environment-scoped jobs also create/update GitHub Deployments and Deployment
Statuses (`deployments: write`) with `environment_url` from `environment.url`
or an active preview URL and `log_url` back to the KERN run. On a
`pull_request` `closed` delivery KERN expires linked previews, closes active
PR deployments, and dispatches the project setting `on_pr_close` (a synced
workflow path or name) from the default branch head when configured.

## 3a. Deployments, promotion, rollback and health checks

Jobs that declare `environment:` leave a `deployments` row (migration
`migrations/0061_deployment_history.sql`) with lineage (`previous_deployment_id`),
`rollback_of`, `promoted_from_env`, and optional health-check fields
(`health_url`, `health_status` = `""`/`pending`/`healthy`/`unhealthy`,
`health_timeout_seconds`, `health_expected_status`, `health_checked_at`,
`health_detail`). Environment rules still apply to every dispatched run.

- **Promote** (`POST /api/v1/projects/{project}/environments/{name}/promote`,
  write scope; `kern deployments promote <from-env> <to-env> --project P`):
  body carries `from_env` and optional `sha` or `run_id` (default = newest
  successful deployment in the source environment). The target environment's
  branch policy is checked before dispatch; a protected target still gates the
  job behind its approvals/wait/reviewers. The new run is pinned to the source
  ref/SHA and tagged `promoted_from_env`, and the action is audited as
  `deployment.promote`.
- **Rollback** (`POST /api/v1/deployments/{id}/rollback`, write scope;
  `kern deployments rollback <deployment-id>`): picks the newest successful
  deployment before the given one in the same environment, rejects when none
  exists, enforces the environment branch policy, and dispatches a new trusted
  run pinned to that ref/SHA tagged `rollback_of`. A successful deployment
  being replaced is retired to `rolled_back`; the replacement still obeys the
  environment's approval/wait rules. Audited as `deployment.rollback`.
- **Post-deploy HTTP health check**: pass `health_url` (and optional
  `health_timeout_seconds`, `health_expected_status`) when triggering a run,
  promoting, or rolling back. On a successful environment job finish the API
  performs an asynchronous HTTP GET in a bounded worker pool and persists
  `healthy`/`unhealthy` with HTTP detail; failed deployments are never
  checked. URLs must be `http(s)` with no embedded credentials, and literal
  loopback/private/link-local/metadata targets are rejected; hostnames are
  dial-checked after DNS resolution so redirection cannot reach a private
  address. Set `KERN_DEPLOY_ALLOW_PRIVATE=true` only when you intentionally
  probe internal/loopback targets.
- **CLI / UI**: `kern deployments list|history [--env E]` prints the timeline
  with health and lineage, and the Environments page shows the same history
  with Promote/Rollback controls gated by write access. `GET /api/v1/deployments`
  returns the new fields for every deployment.
- **Reusable workflows**: copy the templates under `deployments/examples/`
  for Docker Compose, SSH/rsync, HTTP webhook (with job OIDC `id-token: write`
  when `KERN_OIDC_ISSUER_KEY_FILE` is configured), and Kubernetes
  `kubectl apply`. Every step runs on a runner; the API never opens SSH,
  executes `kubectl`, or runs Docker itself.

## 3b. Releases ledger and artifact provenance

Release webhook deliveries (`on: release`) upsert an org-scoped releases
ledger row per bound project (`releases` table, migration
`migrations/0062_releases_provenance.sql`): `tag`, `name`, `sha`, linked
`run_id`, `prerelease`, `draft`, `notes`, and `published_at`. The same tag is
updated on `edited`/`published` deliveries and `deleted` deliveries are
ignored. Read it with `GET /api/v1/projects/{project}/releases`,
`GET /api/v1/releases` (optional `?project=`), `kern releases list
[--project S]`, or the Releases tab on the Artifacts page. Both endpoints
require read auth and are scoped to the caller's org.

Every uploaded artifact already records its archive SHA-256. `GET
/api/v1/artifacts/{id}/provenance` returns an in-toto Statement v1 / SLSA
provenance v1-style document whose subject carries the artifact name and
SHA-256 and whose predicate records the builder runner ID/name/version plus
invocation repo, ref, SHA, workflow, run ID/number, actor, event, and
timestamps. It selects only whitelisted metadata, never run source payloads or
secrets. KERN does not sign attestations with Sigstore/cosign unless a real
signing key is configured; the response is explicitly labeled `attestation:
"metadata"` and `signed: false`. Inspect or download it from the Artifacts
page provenance viewer or with `kern artifacts provenance <id>` (`--json` for
the full document).

## 4. Ingress for webhooks

A cloudflared named tunnel works without opening ports:

```sh
cloudflared tunnel create kern
# config.yml: tunnel: <id>; credentials-file; ingress: hostname kern.example.com → http://localhost:8080; catch-all 404
cloudflared tunnel route dns kern kern.example.com
systemd unit: cloudflared tunnel run kern
```

The tunnel's URL must match both the App webhook URL and `KERN_PUBLIC_URL`.

### Shared live preview ingress

`kern exec --serve/--expose` and the run UI's Live previews panel are disabled
until `KERN_PREVIEW_URL` names a public host that also reaches the API. Prefer
wildcard host mode because web apps commonly emit root-relative asset URLs:

```sh
KERN_PREVIEW_URL=https://{token}.example.com
```

The literal `{token}` is required and must be the whole first DNS label.
Cloudflare Universal SSL covers `*.example.com`, so `{token}.example.com` works
with the normal wildcard record. `{token}.preview.example.com` is a deeper
name and requires a certificate that covers that deeper wildcard. Prefer a
dedicated preview domain/zone so the wildcard does not capture typo subdomains
of the main zone. Create the matching proxied wildcard DNS record (for example
`*.example.com`) and add the same wildcard hostname to the cloudflared ingress
before the catch-all, pointed at `http://localhost:8080`.

Path mode is the simpler fallback:

```sh
KERN_PREVIEW_URL=https://preview.example.com
```

It creates `/p/<preview-id>/<token>/` URLs. It needs only one hostname, but
single-page apps must use relative assets or a correct `<base>` tag. Do not
point `KERN_PREVIEW_URL` at `KERN_PUBLIC_URL`; separating the host keeps the
dashboard's cookies and CSP away from untrusted preview content.

## 5. Sync a project and dogfood

In the UI (or `kern` CLI): create a project bound to a GitHub repo (`owner/name`),
then Sync — the api reads the repo's `.github/workflows/*` via the App/PAT and
stores compiled versions. The next push fires a webhook delivery → a run → a
commit status on the pushed SHA.

## 6. Operations notes

- Redeploy: `cd /opt/kern/src && git pull && docker compose -f deployments/docker-compose.yml --env-file /opt/kern/.env up -d --build`.
- Runner envs live in `.env`; the runner re-registers on restart (upserts by
  org+name), so a new image does not need a fresh enroll token.
- `/api/v1/metrics` exposes Prometheus text format behind auth — scrape with
  `Authorization: Bearer <api token>` (a `read`-scoped token is enough).
  `/healthz`/`/readyz` stay open for probes.
- Shared live previews reverse-tunnel out of runners, so runners need no
  inbound ports. Tunnel state is in the API process; an API restart briefly
  returns 502 for previews while runners reconnect. The two-replica HA smoke
  compose runs shared Postgres + MinIO with Postgres-backed login limits, but
  preview tunnels and MCP sessions remain in-process, so sticky routing (or
  one replica) is still needed for those specific features.
- `kern exec` source uploads are capped by `KERN_SOURCE_MAX_BYTES` (default
  `100000000` bytes, `0` unlimited). Keep it at or below any reverse-proxy
  upload ceiling; Cloudflare-proxied installs commonly cannot raise it above
  100 MB without changing the edge plan/configuration.
- Retention: `KERN_LOG_RETENTION` sweeps step logs/summaries,
  `KERN_CACHE_MAX_AGE` evicts stale actions/cache entries,
  `KERN_CACHE_PROJECT_MAX_BYTES` bounds total actions/cache storage per project
  with least-recently-used eviction after saves,
  `KERN_BLOB_MIN_FREE_PERCENT` (default 15) evicts the fleet's least-recently-used
  cache whenever the blob disk drops below that much free space,
  `KERN_WEBHOOK_RETENTION` prunes `webhook_deliveries` rows, artifacts expire after
  90 days, `KERN_RUNNER_IMAGE_MAX_AGE` GCs pulled job images on the runner, and
  old `login_attempts` buckets are pruned with the hourly retention sweep.
- Runner disk hygiene: stale per-job dirs under `KERN_RUNNER_WORK` are swept,
  remote actions are cached by commit SHA under `_cache/_actions`, and when
  free space drops below `KERN_RUNNER_DISK_MIN_FREE_PCT` (default `10`, `0`
  disables) the runner prunes reclaimable Docker space while idle. Below the
  critical bounds (`KERN_RUNNER_DISK_CRITICAL_FREE_PCT` default `5` or
  `KERN_RUNNER_DISK_CRITICAL_FLOOR_BYTES` default `2 GiB`) it also removes
  ledger images unused >24h, workspaces >2h old, and halves the `_cache`
  floor.
  `KERN_RUNNER_PREPULL` (comma-separated images) keeps hot images local so
  job pulls skip the registry. Claims also pause while host `MemAvailable`
  drops below `KERN_RUNNER_MEM_MIN_FREE_BYTES` (default `1 GiB`, `0`
  disables) so a saturated host does not take doomed work.
- Postgres lives in the `kern-db` volume — back it up with `docker exec
  <pg> pg_dump -U kern kern`. Autovacuum defaults are adequate at current
  scale; under heavy `jobs`/`steps` churn watch `pg_stat_user_tables`
  `n_dead_tup` and tighten per-table `autovacuum_vacuum_scale_factor` if the
  ratio stays high.
- The runner-side persistent cache (mounted into jobs at `/kern/cache`)
  lives under `KERN_RUNNER_WORK/_cache`; delete it freely to force cold runs.
- Fork-PR egress: `fork`-trust jobs run on a per-job `--internal` network
  whose only way out is a sibling allowlist proxy the runner builds itself
  (`kern-runner egress-proxy`, scratch image `kern-egress:local` under the
  work root). Defaults cover GitHub + major registries; tune with
  `KERN_EGRESS_ALLOWLIST` on the runner or disable with
  `KERN_RUNNER_EGRESS=off`. If the built-in proxy proves too narrow for
  your fleet, the operator alternative is an egress proxy of your choice:
  run it on the docker host, point `KERN_EGRESS_ALLOWLIST` at nothing and
  instead give fork jobs reachability by other means — today that means
  `KERN_RUNNER_EGRESS=off` plus your own network-level controls (a
  filtered egress gateway, host firewall, or a corporate proxy enforced
  by `HTTP_PROXY` at the docker-daemon/network layer). KERN does not yet
  support plugging an external proxy into the internal network; that is
  the documented gap, not a hidden one. See `docs/security-isolation.md`.
- JIT runners: `POST /api/v1/runners` (admin token) returns a ready
  `kern-runner --token … --control …` credential flagged ephemeral; the
  agent self-deregisters after `KERN_RUNNER_EPHEMERAL_IDLE` (default 2m)
  with no active jobs. Set `KERN_RUNNER_EPHEMERAL=1` on the spawned
  agent.
