# Production & enterprise readiness

Honest gap ledger, ordered by leverage. "Done" means verified; everything
below is *remaining* work. For what already works see `docs/compatibility.md`
and `plan.md`.

## Security and access control

These are the difference between "self-hosted for a team that trusts itself"
and "multi-user production". Ordered first because two of them are small
diffs with a large security delta.

| Gap | State | What it takes |
| --- | --- | --- |
| ~~API token scopes not enforced~~ | **DONE** — `requireScope` gates routes: `read` for member GETs, `write` for run/project operations, `admin` for secrets/runners/settings. Sessions are scope-free; MCP tools mirror the HTTP gates (`kern_cancel_run` → write, `kern_approve_run` → admin) | — |
| ~~Org roles not enforced~~ | **DONE** — `requireRole("admin")` on the admin route group: project create, GitHub App flow, fork-gate approve, enroll tokens, runner drain/geo/delete, environments, org+project settings, secrets write, audit | Remaining: nothing enforcement-side; member UX gets 403s, not hidden controls |
| ~~No user management~~ | **DONE** — `GET/POST/PATCH/DELETE /members` (admin group): create with role, change role, remove. Removal revokes sessions + API tokens; the last owner can neither be demoted nor removed; only an owner grants owner. Settings → Members card | Remaining: no invite-by-email flow (no mailer exists — admin sets the initial password and hands it over out-of-band) |
| ~~`/api/v1/metrics` unauthenticated~~ | **DONE** — moved inside `requireAuth`; scrape with `Authorization: Bearer <token>` (read scope suffices) | — |
| ~~No security headers~~ | **DONE** - same-origin CSP (`default-src 'self'`, self-hosted fonts), `X-Content-Type-Options`, `X-Frame-Options`, `Referrer-Policy` on every response; Cloudflare Insights is opt-in via `KERN_CSP_CLOUDFLARE_INSIGHTS` | - |
| ~~Login rate limit is in-process~~ | **DONE** - login failure buckets persist in Postgres (`login_attempts` keyed by `(bucket_key, window_start)`, migration `migrations/0065_login_rate_limits.sql`) so every API replica shares the same per-IP+email limit and reset; the in-memory map is a tests-only fallback and old buckets are pruned hourly | — |
| ~~No session management UI~~ | **DONE** — `GET /auth/sessions`, `DELETE /auth/sessions/:id`, `POST /auth/sessions/revoke-others`; Settings → Sessions card lists live sessions, flags the current one, revokes individually or all others | — |
| ~~No native TLS~~ | **DONE** - optional `KERN_TLS_CERT` + `KERN_TLS_KEY` switch `cmd/api` to `ListenAndServeTLS`; both must be set together and readable at startup, while empty keeps plain HTTP behind the tunnel/proxy | — |

## Operations and reliability

| Gap | State | What it takes |
| --- | --- | --- |
| ~~Backup story is one line~~ | **DONE** — `deployments/backup.sh` (shellcheck-clean) implements the nightly custom-format `pg_dump` + optional blob tar + env copy + retention; `docs/backups.md` records restore drills (latest 2026-12-24 on scratch PostgreSQL 16: goose version 67, 39 tables, blob and env archives verified) | Remaining: repeat the drill quarterly |
| `Blob store is filesystem-only` (resolved) | **DONE** - `internal/blobs/s3.go` (minio-go): `KERN_BLOB_S3_BUCKET` switches the driver; streaming multipart `Put`, presigned transfers, immutable `.parts/<seq>-<uuid>` `S3.Append` chunks with automatic compaction (FinishStep / threshold), and context propagation are implemented (`#369`, `R4.4`). `ghcache` upload sessions/chunks live in Postgres (`gh_cache_uploads`, `gh_cache_upload_chunks`) with immutable per-offset chunk objects so any API replica serves PATCH/commit (`R4.4`) | - |
| ~~Single control-plane replica~~ | **DONE** - `orchestrator.Tick` wraps all scheduler work (promotion, deployment release, advancement, lease/runner reaping, retention sweeps, notify delivery) in a Postgres advisory lock (`LeaderLockKey`) so exactly one replica ticks at a time; job claiming is `SKIP LOCKED`-safe; login failure buckets are now Postgres-backed across replicas (`0065`); `deployments/docker-compose.ha.yml` runs two API replicas behind HAProxy on shared Postgres + MinIO for HA smoke checks (`docs/deploy.md`) | Remaining: MCP streamable-HTTP sessions and live-preview reverse tunnels are still per-replica in-process hubs (sticky routing or one replica for those features) |
| ~~Notifications are pull-only~~ | **DONE** — org `notify_url`/`notify_secret`/`notify_events`/`notify_format`, per-project `notify_url` override (`off` opts out): finished runs enqueue a `notify_deliveries` row; the leader-gated tick retries with exponential backoff (3 attempts, dead-letters beyond). `kern` envelope or Slack `{"text"}` shape, `X-Kern-Signature` HMAC | Remaining: no delivery-status UI beyond `/notifications`; no Slack slash-command surface |
| ~~No quotas~~ | **DONE** - per-project `artifact_quota_mb` enforced atomically at upload (`Store.CreateArtifactIfQuota` locks the project row `FOR UPDATE`); org-wide `KERN_ORG_BLOB_QUOTA_MB` locks the org row in the same transaction and caps live artifact bytes across all projects (`413 org_blob_quota_exceeded`, rejected blob deleted); org-wide `KERN_ORG_MAX_RUNS_PER_HOUR` counts rolling-hour `workflow_runs` under the org row lock and rejects new runs with `429 org_run_quota_exceeded` (all run paths via `Orchestrator.StartRun`); both default to `0` (unlimited) and each org has an independent bucket. Project `max_concurrent_jobs` caps in-progress job slots fleet-wide inside `ClaimJob`'s claim CTE (`proj_caps`) so one project's burst cannot starve the queue; capped jobs surface QueueReason `project concurrency cap reached` (`internal/store/concurrency_cap_test.go`) | Remaining: actions/cache is bounded per project (`KERN_CACHE_PROJECT_MAX_BYTES`) rather than org-wide; artifact/cache/log blob classes are not summed into one disk-wide org total |
| Hot-path scheduler & DB scale | **DONE** - migration `migrations/0048_hot_path_perf.sql` added partial indexes and fixed `ScheduledWorkflows` TOAST scans; `claimJob` now parks on Postgres `LISTEN/NOTIFY` (`kern_jobs_ready`, `R1.1`) instead of 500ms polling; `Orchestrator.Tick` phases have independent deadlines with async maintenance/notify and async GitHub status posts (`R1.2`); migration `migrations/0049_workflow_version_dedup.sql` shares workflow bodies by canonical hash and prunes unreferenced versions (`R1.3`); ignored webhook payloads trim to metadata stubs and expire after 72h (`R1.4`); migration `migrations/0050_runners_hot_updates.sql` adds HOT fillfactor plus pending exec/API token indexes and heartbeat/lease renewal hardening (`R1.5`); exec read RBAC and docsync drift closed (`R1.7`) | Remaining: ongoing monitoring under production load |
| `GET /api/v1/exec/:id` RBAC | **DONE** - `getExec` is on the `admin` group (admin role + admin token scope); member role and read-scoped tokens get 403 and cross-org admins 404 | Covered by `TestExecRBAC` |
| Runner drain is one-way | `drain` stops new claims; nothing cordons the api's queue or reports drain progress | Minor: a "draining" runner badge exists; in-flight ETA + bulk rollout UI tracked in `ROADMAP.md` `R2.2` / `R5.1` |
| ~~No macOS execution path~~ | **DONE** - `KERN_RUNNER_EXECUTOR=host` runs steps as local processes; `ClaimJob` refuses `fork`/`pull_request` tiers for host runners; launchd + `deployments/vm-scaler.sh` verified live | Remaining: cross-compile / arm64 fleet capacity is an operator choice |

## Enterprise surface

| Gap | State | What it takes |
| --- | --- | --- |
| ~~No SSO/OIDC~~ | **DONE** - generic OIDC SSO (`R7.1`, `docs/sso-oidc.md`): PKCE S256, server-side single-use `oidc_flows` with cookie-bound state, strict ID token validation via discovery/JWKS with `kid` rotation and asymmetric `alg` allowlist, `email_verified=true` link guard, group-to-role mapping onto `org_members` (`owner > admin > member`), optional JIT with `auth_source='oidc'`, local break-glass login retained; Login "Sign in with SSO" button + read-only Settings SSO card | Remaining: SAML/SCIM/v1 non-goals |
| Multi-org switching & UI | **DONE** - migration `migrations/0064_multi_org.sql` adds `sessions.active_org_id` (nullable, falls back to earliest membership); `GET /api/v1/orgs`, `POST /api/v1/orgs` (owner, `KERN_ALLOW_ORG_CREATE` default true), and `POST /api/v1/auth/switch-org` verify membership and switch only the calling session's active org (404 for foreign/non-member orgs, audited `org.create`/`org.switch`). Console shell renders an org switcher when the user belongs to >1 org; Settings adds an Organizations card with membership list, switch, and optional create. `internal/api/tenant_isolation_full_test.go` seeds Org A and Org B with projects, workflows, runs, jobs, steps, logs, artifacts, cache, secrets, vars, environments, deployments, runners, exec sessions, previews, invites, webhooks, audit, releases, tests, org settings/github apps, and drives Org B credentials against every registered REST route, all 29 canonical MCP tools, and MCP resources (`R7.2`) | - |
| OpenAPI contract | **DONE** - `openapi.yaml` (OpenAPI 3.1) enforced by `TestOpenAPIRouteParity`; `apps/web/src/lib/api.gen.ts` generated via `openapi-typescript` + `openapi-fetch` (`apps/web/src/lib/client.ts`); all web routes and components consume the generated client (`R2.1`) with a CI freshness check | - |
| ~~Audit log has no export or retention knob~~ | **DONE** — `GET /audit/export?from=&to=` streams JSONL (admin, RFC3339/YYYY-MM-DD bounds, oldest-first); `KERN_AUDIT_RETENTION` (default 365d) sweeps `audit_events` in the hourly retention pass | — |
| Operator UI parity | **DONE** — project detail Invites card (admin/owner), Notification deliveries tab on `/deliveries` backed by masked `GET /notifications/deliveries`, runner bulk drain/undrain/self-update actions with draining progress and missing-tools/version-skew badges, Fan dialogs for bulk confirmation, and admin role + token-scope gating across Projects, Secrets, Environments, Settings, Runners, and Run detail (`R2.2`) | — |
| ~~MCP endpoint in flight~~ | **DONE** - task-shaped MCP server over streamable HTTP and `kern mcp serve` stdio; 29 canonical tools with legacy `kern_*` aliases, previews for risky writes, token-attributed audit rows, generated `docs/mcp.md`/`docs/cli.md`/`docs/coverage.md`, and `/connect` onboarding UI | - |

## Compatibility tail (workflow surface)

Carried over from `docs/compatibility.md` — none of these block production,
they bound which workflows run unmodified.

- Reusable-workflow callers: static `strategy.matrix` and `concurrency:` are
  wired onto expanded subgraphs and failed/cancelled callees propagate to
  `needs.<caller>.result`; dynamic caller matrices remain an explicit
  diagnostic. `secrets: inherit` and explicit `secrets:` maps both work
  (called jobs share the caller project's secret delivery).
- Service containers: `credentials` (throwaway docker login for the pull)
  and `ports` honoured; `volumes` warn-and-ignore; service logs stream into
  the active step's log under `service:<name>`.
- `permissions:` enforced for `GITHUB_TOKEN` scope — the per-run token is
  minted clamped to workflow/job permissions ∩ installation grants.
- `::error::`/`::warning::`/`::notice::` annotations parsed, stored per
  step, shown in run detail, and posted to GitHub check runs on completion
  (`debug` and file-less annotations stay KERN-only).
- Job `container:` honours `image` and `env`; `credentials`/`ports`/
  `volumes`/`options` warn-and-ignore.
- OIDC `id-token`, expression arithmetic (GitHub has none either), some
  edge-case function semantics — diagnostics, not silence.
- `actions/cache`: workspace-relative paths only; per-entry size cap via
  `KERN_CACHE_MAX_BYTES` (default 10 GiB) and per-project total cap via
  `KERN_CACHE_PROJECT_MAX_BYTES` (default 10 GiB, least-recently-used eviction).

## Milestones remaining (`ROADMAP.md`)

See [ROADMAP.md](../ROADMAP.md) for the full 36-task ordered backlog (`R1.1`..`R8.4`) covering:

| Milestone | Scope | Active Roadmap Phases |
| --- | --- | --- |
| P0 Reliability & Hygiene | `LISTEN/NOTIFY` claiming, tick HTTP isolation, `workflow_versions` dedup, ignored webhook trimming, lease hardening, `oxfmt`/Vitest/CI, `exec` RBAC | Phase 1 (`R1.1`..`R1.7`) |
| UI & Compat | OpenAPI client migration, missing UI cards, Playwright E2E, dynamic matrix, `max-parallel`/job concurrency, `merge_group`/PR `paths`, OIDC `id-token` | Phases 2-3 (`R2.1`..`R3.6`) |
| M6 | Pull policy, parallel boot, bridge-privileged services, cache-aware placement, warm pools, S3 `Append` part-manifest, phase profiling | Phase 4 (`R4.1`..`R4.5`) |
| Auto-heal & Flakes | DB-backed rolling runner rollout, service TCP probes, authoritative OOM retry, flaky test ingestion/quarantine | Phase 5 (`R5.1`..`R5.4`) |
| M7 | GitHub Deployments sync, PR-close teardown, promotion/rollback/health checks, releases ledger, artifact provenance | Phase 6 (`R6.1`..`R6.3`) |
| M6/M7/M8 & `v1.0.0` | All 36 roadmap tasks (`R1.1`..`R8.4`) complete: reliability/performance, OpenAPI console + E2E, Actions compatibility, M6 storage/cache, auto-heal/flakes, M7 deployments/releases, OIDC/multi-org/HA/observability, CI-fixer dispatch, PTY exec/compose, repo auto-connect, release gate | DONE (`v1.0.0`) |

## Completed security & ops order

1. ~~Token-scope enforcement + role middleware + `/metrics` auth + security headers~~ - **DONE**.
2. ~~User management (create/invite/list/role)~~ - **DONE**.
3. ~~Backup runbook + S3 blob driver~~ - **DONE** (`docs/backups.md`, `internal/blobs/s3.go`).
4. ~~OpenAPI spec + parity test~~ - **DONE** (`openapi.yaml`, `TestOpenAPIRouteParity`).
5. ~~Phase 7/8 completion and `v1.0.0` release gate~~ - **DONE** (`ROADMAP.md` 36/36; see `CHANGELOG.md` `[1.0.0]`, `docs/kpi-baseline.md`, `docs/backups.md`).
