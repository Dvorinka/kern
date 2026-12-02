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
| ~~No security headers~~ | **DONE** — CSP (`default-src 'self'` + Google Fonts allowances), `X-Content-Type-Options`, `X-Frame-Options`, `Referrer-Policy` on every response | — |
| Login rate limit is in-process | `loginLimiter` lives in api memory — correct for one replica, silently weakens per-replica in a multi-replica future | Move to Postgres or the shared cache when multi-instance lands; not before |
| ~~No session management UI~~ | **DONE** — `GET /auth/sessions`, `DELETE /auth/sessions/:id`, `POST /auth/sessions/revoke-others`; Settings → Sessions card lists live sessions, flags the current one, revokes individually or all others | — |
| No native TLS | The api speaks HTTP; TLS terminates at the tunnel/proxy | Acceptable while ingress is the tunnel. Optional `KERN_TLS_CERT`/`KERN_TLS_KEY` is a small `ListenAndServeTLS` switch if an operator ever needs it |

## Operations and reliability

| Gap | State | What it takes |
| --- | --- | --- |
| ~~Backup story is one line~~ | **DONE** — `docs/backups.md`: nightly `pg_dump` + blob-dir sync script, retention, and a restore drill | Remaining: verify a restore once per quarter, not just write it |
| ~~Blob store is filesystem-only~~ | **DONE** — `internal/blobs/s3.go` (minio-go): `KERN_BLOB_S3_BUCKET` switches the driver; verified live against an S3-compatible endpoint. `Append` is read-modify-write — live log streaming rules out multipart | Remaining: part-manifest scheme if single logs regularly exceed tens of MB |
| ~~Single control-plane replica~~ | **DONE** — `orchestrator.Tick` wraps all scheduler work (promotion, deployment release, advancement, lease/runner reaping, retention sweeps, notify delivery) in a Postgres advisory lock (`LeaderLockKey`); exactly one replica ticks at a time, a dead leader's lock dies with its connection. Job claiming was already `SKIP LOCKED`-safe | Remaining: the login limiter stays in-process (row above) — per-replica limits under multi-replica deploys |
| ~~Notifications are pull-only~~ | **DONE** — org `notify_url`/`notify_secret`/`notify_events`/`notify_format`, per-project `notify_url` override (`off` opts out): finished runs enqueue a `notify_deliveries` row; the leader-gated tick retries with exponential backoff (3 attempts, dead-letters beyond). `kern` envelope or Slack `{"text"}` shape, `X-Kern-Signature` HMAC | Remaining: no delivery-status UI beyond `/notifications`; no Slack slash-command surface |
| ~~No quotas~~ | **PARTIAL** — project `artifact_quota_mb` enforced atomically at upload: `Store.CreateArtifactIfQuota` locks the project row `FOR UPDATE` inside the insert transaction, so concurrent uploads serialize and the byte sum can never exceed the cap (`internal/store/artifact_quota_test.go` covers the race). Same-name overwrites replace rather than add; over-quota uploads get `413 quota_exceeded` and the blob is dropped. `artifact_bytes`/`artifact_quota_mb` exposed on project settings; editable in the project page. Project `max_concurrent_jobs` caps in-progress job slots fleet-wide, enforced inside `ClaimJob`'s claim CTE (`proj_caps`) so one project's burst cannot starve the queue; capped jobs surface QueueReason `project concurrency cap reached` (`internal/store/concurrency_cap_test.go`) | Remaining: run-rate quotas; blob-store-wide cap (artifacts are the dominant blob class today) |
| Runner drain is one-way | `drain` stops new claims; nothing cordons the api's queue or reports drain progress | Minor: a "draining" runner badge exists; an in-flight-job ETA would be nice, not required |
| ~~No macOS execution path~~ | **DONE (code)** — `KERN_RUNNER_EXECUTOR=host` runs steps as local processes; `runners.executor` persists the mode; `ClaimJob` refuses `fork`/`pull_request` tiers for host runners (mandatory trust gate, tested). Darwin runners default to host and advertise `macos` labels — the old `linux-*` leak is fixed. Docker actions/`services:`/`container:` emit diagnostics on host | Remaining: launchd packaging on VM + the Proxmox host `qm` scaler live-verified (`deployments/macos-vm-scaler.sh`, see `docs/autoscaling.md`) |

## Enterprise surface

| Gap | State | What it takes |
| --- | --- | --- |
| No SSO/OIDC | Local argon2id only (ADR-002). The biggest real enterprise blocker | Scoped in `docs/sso-oidc.md` (generic OIDC, Dex/Keycloak/Authentik, group→role onto `org_members`, local break-glass, JIT with `email_verified` link guard). Implementation waits on an IdP choice — do not build against a hypothetical provider |
| Single-org effectively | `orgs`/`org_members` exist; no org switching, creation, or cross-org admin in UI or API | Multi-org UI is mostly frontend; untested multi-tenancy means scoping bugs are likely — audit `org_id` filters when it matters |
| ~~No OpenAPI contract~~ | **DONE** — `openapi.yaml` (OpenAPI 3.1) covers the `/api/v1` surface; `apps/web/src/lib/api.gen.ts` generated via `openapi-typescript` + `openapi-fetch` (`src/lib/client.ts`), sessions domain migrated as the first consumer | Remaining: migrate remaining domains off `lib/api.ts` incrementally; regenerate on spec changes |
| ~~Audit log has no export or retention knob~~ | **DONE** — `GET /audit/export?from=&to=` streams JSONL (admin, RFC3339/YYYY-MM-DD bounds, oldest-first); `KERN_AUDIT_RETENTION` (default 365d) sweeps `audit_events` in the hourly retention pass | — |
| ~~MCP endpoint in flight~~ | **DONE** — merged as PR #36; scope/role gates applied in the same PR as HTTP enforcement | — |

## Compatibility tail (workflow surface)

Carried over from `docs/compatibility.md` — none of these block production,
they bound which workflows run unmodified.

- Reusable-workflow callers: `strategy`/`concurrency` on the caller job
  remain explicit diagnostics; `secrets: inherit` and explicit `secrets:`
  maps both work (called jobs share the caller project's secret delivery).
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

## Milestones not started

| Milestone | Scope |
| --- | --- |
| M6 | Distributed cache backend, BuildKit builds, warm runner pools, cache-aware placement |
| M7 | Registry, releases, packages, deployment tracking, rollback |
| M8 | Backup/restore automation, security audit, upgrade runbooks (this document is the first artefact) |

## Suggested order

1. ~~Token-scope enforcement + role middleware + `/metrics` auth + security
   headers~~ — **DONE**.
2. ~~User management (create/invite/list/role)~~ — **DONE**. The instance is
   multi-user in fact; a member invite email flow can wait for an IdP.
3. ~~Backup runbook + S3 blob driver~~ — **DONE** (`docs/backups.md`,
   `internal/blobs/s3.go`). The instance is recoverable; run the restore
   drill once to prove it.
4. OpenAPI spec — contract for everything that integrates next.
5. OIDC — the real enterprise gate; schedule it against an actual IdP,
   not in the abstract.
