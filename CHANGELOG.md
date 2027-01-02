# Changelog

All notable changes to KERN. Format follows [Keep a Changelog](https://keepachangelog.com/);
versions follow [SemVer](https://semver.org/) — minor bumps for features, patch for fixes.

## [Unreleased]

### Added

- Runner drain reason (`drain_reason`, migration
  `0076_runner_drain_reason.sql`) distinguishing an operator drain from a
  rolling-update drain; `kern runners list`, `kern queue summary` and the
  Fleet UI now show drain state/reason and pending update target/error.
  `kern runners drain` warns and refuses (`--force` to override) to drain the
  last online eligible runner(s); `kern runners undrain` is documented in
  help and supports bulk selectors.
- Runner self-check reports broken git mirrors, stale job workspaces,
  unwritable cache, and broken warm-pool slots through heartbeat capabilities;
  `kern doctor` surfaces these plus drain capacity and failed/stuck updates.
  The scheduler logs a rate-limited warning when queued jobs have no eligible
  runner, and queue reasons distinguish draining runners from missing labels.
- Smart scheduler (`R12.1`, migration `0075_smart_scheduler_and_profiles.sql`):
  work-conserving per-project fair-share ordering, reverse-DP DAG critical-path
  tie-breaking, shared host-group CPU/memory budgeting (`KERN_HOST_GROUP`,
  `KERN_HOST_CPU_BUDGET`, `KERN_HOST_MEM_BUDGET`), runner light fast-lane slots
  (`KERN_RUNNER_LIGHT_SLOTS`) with `--cpu-shares` and 2-CPU/1536 MiB light caps,
  solo work-conserving CPU expansion (`KERN_JOB_CPUS_MAX`), async capability
  discovery, trigger-time unmatched-runner warnings, and opt-in
  `KERN_UNMATCHED_JOB_TTL` expiry.
- Built-in Content-Addressable Remote Build Cache (`R12.2`, migration
  `0074_cas_and_failure_memory.sql`): `cas_entries` and `failure_signatures`
  tables, `HEAD/GET/PUT /api/v1/runners/jobs/:jobID/cas/:namespace/:digest`
  with HKDF-signed job-scoped `cas1.*` tokens, SHA-256 verification, read-only
  `403` guards for `fork`/`pull_request`, per-project LRU eviction
  (`KERN_CAS_PROJECT_MAX_BYTES`, `KERN_CAS_RETENTION`), and `KERN_CAS_URL` /
  `KERN_CAS_TOKEN` injection (plus opt-in `KERN_CAS_SCCACHE=1`).
- Transparent `.zst` step-log compaction on filesystem storage, content-addressed
  `cas/` deduplication across artifacts/caches/CAS with `BlobRefInUse` checks,
  zstd artifact upload/download with on-the-fly gzip transcoding for legacy
  clients, stdout test-output parsing (Go, Vitest, Jest, Playwright, Cargo,
  Pytest) with 2 MiB in-memory capture, and opt-in project `auto_split=on`
  command sharding with LPT timing balance.

### Changed

- Default artifact retention (`KERN_ARTIFACT_RETENTION_DAYS`) drops from 90 to
  30 days (explicit `retention-days` still overrides within 1 to 365).
- BuildKit GC seeds `buildkitd.toml` and runs `docker buildx prune --builder kern`
  capped by `KERN_BUILDX_KEEP` (default lowered from `20g` to `8g`); routine
  image GC sweeps stale in-job Docker images via `KERN_RUNNER_JOB_IMAGE_MAX_AGE`
  (default `72h`).
- Mirror checkouts skip `--tags --force` unless the ref is a tag, the event is
  `release`, or checkout requests `fetch-tags` / `fetch-depth: 0`.
- `AdvanceRunnerUpdate` clears sticky `failed`/`rollback` states automatically
  when a newer target release is offered.

### Fixed

- Rolling self-update no longer races the replacement container's
  registration: the swapping timeout now allows 5 minutes for image pulls,
  and a static-join replacement may re-register a runner that is draining or
  in an update state (`pending`/`draining`/`swapping`/`verifying`/`rollback`/
  `failed`) instead of getting 409 `runner_already_online` and restart-looping.
  `kern runners self-update <runner> on` also retries nodes whose previous
  update failed without manual container recreation.
- Shared git mirrors never fetch with `--depth=1` and automatically
  `--unshallow` when already shallow. A shallow mirror broke in-workflow
  `git merge-base origin/master HEAD` checks (the `changes` job failed
  silently with exit 1 even though checkout succeeded).
- `verifyGitWorkspace` passes `-c safe.directory=*` to git, so sandboxed
  (`pull_request`/`fork`) jobs whose workspace is chowned to `jobUID` no
  longer fail the native `actions/checkout` step's worktree check with
  `detected dubious ownership`.
- Warm-pool containers now receive the runner-owned job environment
  (`RUNNER_TEMP`, `GITHUB_*`, capability contract) through the per-step env
  file, and the warm slot is borrowed before checkout and remote-action
  prefetch so the workspace and actions mounts contain the prepared job
  files. This fixes trusted jobs failing in composite actions with unset
  `RUNNER_TEMP` or seeing an empty workspace on warm containers.
- Warm-pool jobs now borrow their standby container before checkout, so the
  git worktree lands in the workspace that container mounts; checkout clears
  the workspace in place (preserving the warm mount inode) and verifies a
  usable `.git` worktree before steps run, retrying from a clean workspace
  once and failing loudly with an actionable error otherwise. `actions/checkout`
  no longer reports a 0s success against an empty workspace.
- Operator-drained runners now still converge during rolling self-updates
  (their manual drain reason is preserved across the swap and healthy
  heartbeat), and enabling `self-update` clears sticky `failed`/`rollback`
  update state so operators can retry without recreating the container.
- `RegisterRunner`, `InsertRunner`, and `Heartbeat` now cast
  `host_mem_budget_bytes` as `bigint` in `GREATEST(...)` so runners reporting
  `KERN_HOST_MEM_BUDGET` >= 2 GiB no longer fail registration with a Postgres
  `int4` encoding error.
- `kern runs wait` retries transient gateway/transport errors (for example a
  502 from a proxy) until the run concludes or `--timeout` expires instead of
  aborting the wait with a bare HTTP error.
- `kern runs list --branch B` matches pull-request runs by head branch
  (`source.head_ref`) as well as push refs, accepts `refs/heads/` prefixes,
  and the CLI shows the head branch for PR runs.
- `deployments/api.Dockerfile` copies `apps/web/pnpm-workspace.yaml` into the
  web build stage so the lockfile's `js-yaml` override matches a frozen pnpm
  install during image builds.
- Pin the transitive `js-yaml` dependency (via `openapi-typescript`) to
  4.3.3 via a pnpm override, clearing GHSA-2xrw-5p2q-h55j from the OSV scan.
- Privileged jobs get a per-job `BUILDX_CONFIG` seeded with the shared
  `kern` builder, so concurrent builds no longer overwrite each other's
  `current` builder or corrupt `instances` metadata. `docker/setup-buildx-action`
  state stays inside the job's home directory and the shared builder cache
  is still reused. Host executors also ensure the shared builder exists.
- Blob storage rejects keys with internal `..` segments, backslashes, NUL
  bytes, or absolute/volume paths in both filesystem and S3 drivers. Source
  bundle and cache upload references validate keys before ownership-prefix
  checks, closing a cross-tenant blob traversal and existence-oracle path.
- Job teardown reaps Docker Compose named volumes and networks labeled for
  that job's project, and `COMPOSE_PROJECT_NAME` now defaults to the job UUID
  so nested-directory compose runs stay isolated and reclaimable.
- Services with a workflow `--health-cmd` are probed directly on the 500ms
  readiness poll cadence instead of waiting for Docker's health interval
  (typically 5s).
- Runner job containers use the full host CPU ceiling when `KERN_JOB_CPUS` is
  unset. A lone or skewed job can use idle cores while concurrent jobs share
  fairly through cgroup CPU weights, instead of every job being capped at an
  equal share. In-flight `docker stats` probes are cancelled on job stop so
  cleanup and runner slot release never wait out the 8s sample timeout.
- CLI invite and browser-login tests use a test-only poll floor instead of
  real-time 5s/2s sleeps, and the dogfood `KERN CI` Go job trusts Go's test
  cache across unchanged packages.
- Runner heartbeats use the claim gate's memory budget and refresh physical
  capacity on Windows. Scheduler comparisons prioritize free RAM on OOM
  retries and keep warm caches from overriding memory pressure.
- Docker services support bounded `--tmpfs` and `--shm-size`. Set
  `KERN_POSTGRES_TMPFS=1` to opt in to ephemeral PostgreSQL data storage.
  Cleanup removes anonymous service volumes.
- Linux tool installs respect `KERN_TOOL_BIN` and clean up failed downloads.
  Go test timeouts take precedence over negative connection probes.
- `kern top` resolves the active context. `kern doctor` distinguishes idle
  wake-on-demand runners and still reports outdated versions.
- Diagnostics reuse organization counts. Migration 0071 indexes workflow
  body references for orphan cleanup.
- The authenticated `GET /api/v1/events/stream` SSE bus no longer carries any
  credential in its broadcast payloads; SSE tokens are minted by a dedicated
  webhook-only endpoint and never echoed to other subscribers.
- Admin API tokens are honoured behind a configurable proxy list
  (`KERN_TRUSTED_PROXIES`) with a resolved-IP email rate limiter, so login and
  invite throttling no longer keys off a spoofable `X-Forwarded-For`.
- Runner enrollment hardens `KERN_RUNNER_JOIN_TOKEN` with a per-IP register
  rate limit and a `409` on online token collision; preview tokens are minted
  at 256 bits (52 base32 chars) and evicted from memory 24h after close.
- Production deployments send HSTS on HTTPS responses, and the fork egress
  proxy refuses private/link-local targets unless `KERN_EGRESS_ALLOW_PRIVATE=1`
  explicitly re-enables them.
- Secret and session signing keys support zero-downtime rotation: HKDF-SHA256
  domain separation (`kern-ghcache-jwt-v1`, `kern-ghcache-dl-v1`,
  `kern-oidc-req-v1`), `KERN_SECRET_KEY_PREVIOUS`/`KERN_SESSION_SECRET_PREVIOUS`
  fallback for reads, and a transactional `POST /api/v1/system/rekey` that
  re-seals one org at a time with a `dry_run` preview.

### Added

- Job OIDC release hardening: Compose deployments now forward
  `KERN_OIDC_ISSUER_KEY_FILE`/`KERN_OIDC_ISSUER_URL` and mount
  `KERN_OIDC_ISSUER_KEY_HOST_FILE` read-only; `write-all` permissions include
  workflow-only scopes (`id-token`, `attestations`, `artifact-metadata`);
  `id-token` is filtered out of GitHub installation-token mints; claim-time
  warnings explain disabled/ineligible OIDC and first-step logs surface them;
  `/api/v1/meta` exposes `job_oidc_enabled`/`job_oidc_issuer` and `kern doctor`
  reports job OIDC status. Added KERN-native signed provenance:
  `POST /api/v1/runners/jobs/{jobID}/attestations` returns a DSSE in-toto/SLSA
  bundle signed with the issuer key, `kern attest create|verify` and
  `scripts/kern_attest.py` create/verify bundles against JWKS, and the release
  workflow signs release checksums when job OIDC is available. Workflow
  compile warns that `actions/attest-build-provenance`/`actions/attest`
  require GitHub-issued OIDC and Sigstore trust and points to the KERN
  alternative. Docs: `docs/job-oidc.md`.
- Systemd-capable privileged runner profile: Linux host executors on a
  systemd host auto-detect systemd, advertise `kern-systemd`, export
  `KERN_JOB_SYSTEMD=true` and `systemd` in `KERN_JOB_CAPABILITIES`, and fall
  back to `user.Current` for `USER`/`LOGNAME` on bare systemd units.
  `KERN_RUNNER_LABELS_ONLY=1` suppresses automatic OS/arch/docker labels so a
  dedicated `kern-systemd` pool never claims generic `ubuntu-latest` jobs.
  Jobs whose shell steps invoke `systemd-run`, `loginctl enable-linger` or
  user-scope `systemctl` fail preflight (`systemd_unavailable`) before
  package installs on Docker/non-systemd executors, with runtime systemd
  errors diagnosed the same. `runs-on` `vars.*`/`inputs.*` expressions no
  longer emit a false compile warning (both resolve at seed time). Docs cover
  the non-root host-runner setup (passwordless sudo, linger, Docker group,
  dedicated labels).
- CLI failure-inspection and CI-gate automation: `kern runs logs --failed`
  selects only `failure`/`timed_out` steps and falls back to a failed job's
  masked job error when prepare/preflight failed before a step log existed;
  `kern runs wait --failed-logs`, `kern runs trigger --watch --failed-logs`,
  and `kern runs rerun --failed --watch --failed-logs` print failed-step
  summaries and logs while preserving the run-conclusion exit code;
  `kern runs trigger --trust-level trusted|protected|deployment|pull_request|fork`
  exposes manual-dispatch trust selection; `kern runs show` now prints job
  errors, non-zero step exit codes, and direct `runs logs --failed` /
  `diagnose` hints; `kern doctor` warns when online docker runners lack the
  `kern-privileged`/`kern-sandboxed` capability labels; and `runs logs`
  headers include the job name so multi-job output is unambiguous.
- Runner capability and failure-metadata fixes from the Parcelot PR debugging
  pass: job containers now set standard `USER`, `LOGNAME`, `HOME`, `SHELL` and
  `RUNNER_ENVIRONMENT`; every job exports `KERN_TRUST_LEVEL`,
  `KERN_JOB_PRIVILEGED` and `KERN_JOB_CAPABILITIES`; docker runners advertise
  `kern-privileged` and `kern-sandboxed` capability labels; workflows can
  request the privileged profile with `runs-on: [self-hosted,
  kern-privileged]` or `KERN_JOB_PRIVILEGED=1` (sandboxed tiers fail preflight
  with a `privilege_required` diagnosis; same-repo PRs are promoted only by
  `pr_trust=trusted`, fork PRs never); sandboxed containers get an actionable
  `/kern/sandbox-bin/sudo` shim ahead of image sudo and stock `no new
  privileges` failures classify as `privilege_required`. GitHub check
  summaries and commit status descriptions now name the last failed
  `<job>/<step>` with exit code, masked diagnosis, a direct session-authenticated
  KERN log URL and (in check text) the masked log-tail excerpt; prepare
  failures surface the masked job error. Container hardening flags are
  unchanged.
- Project lifecycle end to end: `DELETE /api/v1/projects/{project}` (admin)
  cancels active runs/jobs, cascades all project-owned rows, removes artifacts,
  cache, logs, source bundles and other project blobs, and audits
  `project.delete`; `GET /projects/{project}/delete-impact` is the dry-run
  preview, `PATCH /projects/{project}` archives/unarchives (archived projects
  refuse new runs with `409 project_archived`), and
  `POST /projects/{project}/clear` prunes terminal runs and cache. CLI
  `kern projects delete|archive|unarchive|clear`, MCP `manage_project`
  actions, and the project detail UI expose the same operations. Migration
  `0070_projects_archived.sql` adds `projects.archived_at`.
- Operator queue and maintenance CLI/API: `kern queue summary|oldest|waiting|stuck|unmatched|runners|cleanup`
  (`GET /queue/summary`, `POST /queue/cleanup`) reports queue depth by
  project/workflow/status with claim-gate reasons, paused runners, unmatched
  jobs, lease/stuck state and job age; `kern system diagnostics|storage|maintenance`
  (`GET /system/diagnostics`, `POST /system/maintenance`) reports database,
  table sizes/bloat/seq scans, org row counts, artifact/cache/log storage,
  blob-disk usage, queue wait p95 and retention/sweep status, and runs safe
  allowlisted `VACUUM (ANALYZE)`/`ANALYZE` or batched org-scoped prune
  targets. `kern runs prune|clear|delete|cancel-stale`, `kern artifacts prune`,
  and `kern cache prune` cover terminal run cleanup, hiding runs, stale PR/ref
  cancellation, and bulk artifact/cache blob cleanup with `--dry-run` previews,
  `--yes` gates, audit rows and reclaimed-blob counts.
- Artifact/cache list filters and pagination: `GET /artifacts` and `GET /cache`
  accept `project`, `name`/`key`, `older_than_seconds`, `min_size`/`max_size`,
  `limit` and `offset`; `kern artifacts list --all` / `kern cache list --all`
  page through the full result set, and both support the same filters with
  human size suffixes (`1GB`, `512MB`).
- `kern settings get|list|set|unset|keys` now covers every org and project
  policy key the API accepts, including `artifact_quota_mb`,
  `max_concurrent_jobs`, `notify_*`, `agent_webhook_*`,
  `min_runner_version`, `quarantine_dev_runners`, `auto_connect_repos`,
  `prime_workflow`, `prime_auto`, `on_pr_close`, `icon_path`, and secret keys
  through stdin/prompt only.
- MCP `manage_system` tool (30 canonical tools) plus new
  `manage_project`/`control_run`/`manage_artifacts` actions, with preview-first
  confirmation, admin/role/scope checks, tenant isolation, and audit rows.
- Runbook note for Postgres parallel query `/dev/shm` exhaustion (`No space
  left on device`) and Compose `shm_size` guidance; retention/runbook docs
  updated for manual cleanup commands.

### Changed

- Redesigned the web console around the logo: work comes in on the left, meets
  in one hub and fans out to your machines. The overview draws exactly that,
  with every project on one side and every machine with its slots on the other.
  What is broken is the headline, with its cause, its log and its fix in place.
- Every page uses the same drawing. Runs hang off the branch they ran on, a run
  is a graph of its jobs, environments and machines fan out from their hub,
  secrets, artifacts, caches and settings hang off what they belong to, and
  usage shows which project's hours went to which machine.
- Navigation is one bar at the bottom of the screen on desktop and phone.
- Colour means status only: turquoise running, red failed, amber waiting for a
  person, grey passed. Light and dark themes are new, and the interface is set
  in self-hosted SUSE with Red Hat Mono for machine text. The logo, routes and
  API are unchanged.
- The setting for fixing known failures is only in Settings; Fleet had a copy.
- The console is self-contained by default: SUSE and Red Hat Mono are served
  from `/fonts` with no Google Fonts request, GeoIP and reverse geocoding are
  opt-in (`KERN_GEOIP_URL`, `KERN_GEOIP_MMDB`, `KERN_GEOCODE_URL`) with a plain
  "Location off" state, and the Cloudflare Insights CSP allowance is opt-in
  (`KERN_CSP_CLOUDFLARE_INSIGHTS`).
- Integrated the Fan console branch with the complete CLI/MCP operator surface
  (`#533`) and the engine speed/concurrency work (`#529`): the Connect page now
  uses the Fan design, all three project-scope MCP guards and token-attributed
  audit rows are kept, and migration `0069` plus the claim/cap behavior remain
  intact.
- Runner cache archive extraction (`archivex.ExtractSplitAuto`) now extracts
  directly into the workspace and home roots in a single pass with lazy home
  directory creation instead of re-compressing and triple-passing cache tars;
  artifact compression uses `zstd.SpeedFastest` (bounded concurrency) and
  `gzip.BestSpeed`.
- Runner Docker `prepare()` runs checkout, image pull/metadata inspection,
  buildx/node setup, egress/service network setup, service image pulls, and
  remote action prefetch in parallel (`errgroup`), uses single `docker run -d`
  with an inline sudo shim keepalive, skips creating a per-job bridge network
  for serviceless privileged jobs, uses per-mirror git locks with a same-SHA
  local fast-path, moves stale-free work roots into `_trash/` for background
  removal, and uses stale-while-revalidate background pulls for mutable tags
  under `PullPolicySmart`.
- Runner CPU utilization sampling prefers bounded cgroup v2 `cpu.max`/`cpu.stat`
  counters and caches samples for 2s so concurrent workers and heartbeats do not
  collapse delta windows; `memAvailable()` reuses recent container samples from
  the per-job metrics sampler before calling `docker stats`. Added opt-in
  `KERN_RUNNER_MAX_CONCURRENCY` elastic burst slots (ramping +1 above active
  load while CPU < 60%, memory/IO PSI < half gate, and memory >= 2x floor) and
  immediate worker/heartbeat wake signals when claim gates clear.
- Control-plane hot paths: lowered `claimStarveAfterSeconds` from `600` to
  `180` (a maximum 180s wait before FIFO precedence at equal priority;
  higher priority and eligibility gates still order ahead), added DAG-unblocking job priority among equal-priority fresh jobs,
  materialized runner active loads once in `ClaimJob`, scoped `proj_caps` and
  `token_caps` to the runner's org, short-circuited concurrency-group
  cancellation when no queued job carries a group (migration
  `0069_claim_and_concurrency_indexes.sql`), added single-query
  `Store.JobForRunner`, combined `RenewLease` and `AppendStepLog` into single
  CTEs, streamed `ghCacheUpload` PATCH bodies straight to blob storage without
  buffering 256 MiB in heap, compiled `secrets.Masker` with a lazy
  `strings.Replacer`, raised `maskerForJob` TTL to 5 minutes, reused
  `claimed.Project` and minted clone/run GitHub tokens in parallel in
  `respondWithClaim`, triggered coalesced scheduler ticks on run starts,
  approvals, reruns, and concurrency-group completions, and fanned out
  webhook processing across 4 repository-sharded FIFO workers.
- Webhook processing scales to 16 workers with a coalesced overflow wake, and
  the runner IO claim gate is decoupled from the CPU/memory gate: `io.pressure
  some-avg60` is compared against `KERN_RUNNER_IO_PSI_GATE` (default
  `max(PSI_GATE*2, 50)`) instead of reusing the avg10 threshold, so a busy disk
  no longer stalls claims on a quiet CPU. Runner heartbeats jitter `+-15%`
  (`8.5s..11.5s`) to spread fleet load, and the scheduler throttles
  deployment release, orphan cancellation, and stale exec expiry to 10s.
- Migration `0072` drops the oversized `runners_status_idx`, adds
  `runners_online_org_idx`, `webhook_deliveries_processed_trim_idx`, and
  `workflow_versions_legacy_inline_idx`, and enables HOT updates on the runner
  heartbeat path. The scheduler sweeps processed webhook payloads
  (`KERN_WEBHOOK_PROCESSED_PAYLOAD_TTL`, default 24h) and clears terminal step
  specs (`KERN_STEP_SPEC_RETENTION`, default 168h) to bound table growth.
- Artifacts, cache, releases, and disk cleanup merged into one `/storage` page
  with tabs, a shared search and project filter, a blob-store gauge, a storage
  breakdown, and preview-then-delete bulk prune dialogs for artifacts and cache.
  `/artifacts` and `/cache` redirect to the matching tab, carrying their
  filters, and the dock, command palette, and audit links point at the new page.

### Added

- `pnpm demo` in `apps/web` runs the console on sample data without an API, and
  `pnpm demo:build` writes it to a single HTML file.
- Complete CLI and MCP operator/agent surface: generated API coverage map
  (`docs/coverage.md`) enforced by `go test ./internal/agentdocs` in CI; 29
  canonical task-shaped MCP tools with rich schemas/annotations/examples,
  legacy `kern_*` aliases kept for one release; stdio transport via
  `kern mcp serve` alongside streamable HTTP `/api/v1/mcp`; `kern mcp install
  <claude|codex|cursor|opencode|vscode>` atomic config merge with diff preview;
  preview-before-confirm for risky MCP writes and `--dry-run`/`--yes` for
  destructive CLI commands; untrusted-data markers on logs; token-attributed
  audit rows for every agent write; `/connect` console page for scoped tokens,
  client snippets and last-connected timestamps; generated `docs/cli.md`,
  `docs/mcp.md`, `docs/coverage.md` and `llms.txt`; CLI profile login via
  stdin/env only (no token argument), new `orgs`, `members`, `sessions`,
  `audit`, `deliveries`, `notifications`, `usage`, `github-app`, `previews`,
  `steps`, `metrics`, `runs jobs/counts/queued/tests/clear-cancelled`,
  `projects disable/source`, and `runners map/geo/control-geo` commands.
- Large finished logs use windowed rendering with background page loading
  (100k lines stays at ~140 DOM rows), keep search over the whole loaded log,
  and preserve active searches while pages arrive. Failed steps open at their
  first error line without scrolling the page away from the run header.
- Run diagnostics include queue reasons on queued jobs, a last-green baseline
  comparison, and recent similar failures. Run/job/project list endpoints
  support private ETag revalidation with 304 responses.
- Added `internal/store` queue-reason and run-compare queries, admin/secret
  redaction and log-masking authorization tests, `docs/dependencies.md`, and an
  exact skipped-test inventory in `docs/testing.md`.
- Typed runtime settings registry (`internal/settings`): every `KERN_*`
  control-plane variable is declared with type, scope, secret flag, hot-reload
  flag, and bootstrap-only marker, exposed at `GET /api/v1/settings/schema` and
  in generated agent docs. A TTL resolver applies `override > env > default`,
  redacts secrets, and flags drift against `KERN_ENV_FILE`.
- Instance settings persist to `instance_settings` (migration `0073`) with
  optimistic revisions, startup load/apply before the blob store and
  orchestrator are built, and `GET/PATCH /api/v1/settings/runtime`,
  `DELETE /api/v1/settings/runtime/{key}`, and
  `POST /api/v1/settings/runtime/sync` (owner/admin, `write`/`admin` scope,
  CSRF/origin check, audit, restart-required metadata, `dry_run` preview).
  Atomic managed ENV writeback is per-file locked, `0600`, fsync+rename,
  backup-bounded, symlink-refusing, and preserves unmanaged lines; the web
  Settings page gains a source-badged Runtime panel with write-only secret
  fields and reset/sync controls.
- `kern settings` gains a registry-driven instance scope: `settings
  schema|list|diff|sync`, `settings get|set|unset --scope runtime`, `--json`,
  `--dry-run`, and a `--yes` gate for the writes that rewrite the managed env
  file, with source/restart/env-sync output. The MCP `manage_settings` tool
  mirrors it with `schema`, `list_runtime`, `set_runtime` and the confirm-gated
  `unset_runtime`/`sync_env`; `kern_get_settings`, `kern_set_settings`,
  `kern_unset_setting` and `kern_sync_settings_env` alias the same actions, and
  `kern://settings/schema` serves the registry as an MCP resource.
- `TestE2ERuntimeSettingsLifecycle` proves the fresh-install contract end to
  end: a `kern-api` started with bootstrap ENV only is configured over the CLI
  and MCP, the values land in the managed env file (mode 0600, comments kept),
  survive a restart, report drift after an external edit, repair with
  `settings sync`, and drop with `settings unset`, while a secret is never
  echoed to the CLI, a response, or the audit trail. `docs/deploy.md` now scopes
  `/opt/kern/.env` to bootstrap values and points runtime settings at
  Settings/CLI/MCP.

### Removed

- The runner slot matrix and per-runner CPU sparkline; Fleet shows the same
  slots and load on each machine.

### Fixed

- Multi-slot Docker runners no longer let a sibling job's `git worktree prune`
  delete a live checkout: the host-side `/github/workspaces/<job>` symlink is
  created before mirror checkout rewrites the worktree admin gitdir to its
  container path, so prune sees every running worktree as valid.
- Final visual QA pass on the Fan console: canceled and skipped synthetic step
  logs return a complete `next_offset` and load-more stops on non-progress
  instead of duplicating lines or showing false truncation; Connect technical
  definition rows span the card and minted tokens wrap readably, token creation
  matches Settings lifetime/expiry semantics, revoke uses confirmation plus an
  announced status, duplicate Copy controls are removed, and the closed Create
  card keeps content height; Dock and hub landmarks/accessible names, mobile
  Settings label wrapping, and the 390px Overview summary bar with
  running/waiting counts and active-runs link are fixed.
- Console polish across every route: raised failed-pill and log line-number
  contrast to WCAG AA, stopped long queue-reason notes overflowing the 390px
  overview, kept map labels inside the canvas on small screens, showed queue
  reasons in overview row notes, and refreshed all six `docs/showcase/*.png`
  panels from the unified Fan demo with synthetic data.
- Unknown addresses, missing runs and pages that crash now say so and offer a
  way back, instead of a raw router error or endless loading.
- Hardened the engine performance slice after adversarial review: secret
  writes/deletes now invalidate cached job maskers and chunked log streams,
  failed masker builds are not cached, claim-time maskers drop any previous
  attempt's streams, burst-slot reservations are atomic and deny unknown
  CPU/memory readings, background image refreshes start only after the job's
  containers are up (credentialed service pulls stay synchronous), truncated
  `ghcache` PATCH bodies return 400 with detached orphan cleanup, and
  migration `0069` builds both indexes with `CREATE INDEX CONCURRENTLY`
  outside a transaction.
- Database integration suites waiting for the shared test-database advisory
  lock now poll `pg_try_advisory_lock` instead of blocking inside a query, so
  waiters no longer hold snapshots that stall migration `0069` under parallel
  `go test ./...` with `KERN_TEST_DATABASE_URL` set.
- Self-update rollouts can start on online claim-gate-paused runners (for
  example disk-latched runners) so they receive the runner binary that repairs
  their reclaim path; active jobs still drain before the swap.
- Disk claim-gate recovery now uses the same hysteresis resume target as the
  gate: while latched (including between the pause threshold and threshold + 3
  points), reclaim runs, evicts just enough LRU cache to reach the resume
  target when cap-fraction sweeps would free nothing, and falls back to unused
  image pruning when idle.
- Linux PSI overload gate ignores CPU-only pressure from job containers
  throttled by their own `--cpus` quota when a worker slot is free and host
  CPU utilization is below 80%; memory/IO pressure and CPU pressure on a busy
  host still pause claims. CPU PSI is now sampled per controller.
- The bundled compose runner passes `KERN_RUNNER_PSI_GATE` through from `.env`
  and sets `cgroup: host` (host cgroup namespace) so PSI covers its job
  containers.
- Widened `TestClaimJobWakesOnEnqueue` from a 1s to 2s threshold (still far
  below the 15s fallback) to stop `-race`/parallel-package scheduling flakes;
  the wake path itself is unchanged.
- Runbook now documents concrete recovery steps for gated runners, queued
  jobs, disk/overload/memory gates, missing-runner labels, and version drift.

- Scheduler tick no longer scans every in-progress run: `ActiveRunIDs` now
  returns only runs with a `waiting` job to gate or no open jobs left to
  finalize, and migration `0068_scheduler_active_run_indexes.sql` adds partial
  indexes for the in-progress run and per-run job probes. Under a burst this
  cuts per-tick `AdvanceRun` work from O(active runs) to O(advanceable runs).
- Runner cgroup PSI resolves the LXC container cgroup (`lxc.payload.<id>` or
  `lxc/<id>`) from `/proc/self/cgroup` instead of always reading
  `/sys/fs/cgroup/*.pressure`; with `--cgroupns host` that root is the
  hypervisor host, so a noisy neighbour could pause every runner on the host.
  Memory cgroup probes also read the runner's own cgroup path.
- Disk claim-gate recovery re-signals reclaim on every pressure probe and runs
  safe stale-workspace/stale-tmp sweeps while jobs are active, so cache/image
  reclaim is retried promptly after the last job finishes instead of waiting
  for the 15-minute periodic sweep while claims stay latched.
- `finishJob` advances the run DAG before posting the GitHub job check, so a
  slow GitHub API or DNS stall can no longer delay downstream job dispatch.

## [1.0.0] - 2026-12-25

### Added

- KERN `v1.0.0` release gate: all 36 roadmap tasks complete (`R1.1`..`R8.4`).
  Recorded post-optimization KPI baseline (`docs/kpi-baseline.md`) and a
  scratch PostgreSQL backup/restore drill (`docs/backups.md`), updated the
  compatibility and production ledgers, and marked `plan.md` M6/M7/M8 done.
  Full Go unit/race/Postgres migration suites, web lint/format/unit/build/E2E,
  docsync and security scans pass on the release branch.

- Added GitHub App repository auto-connect (`R8.3`): org setting
  `auto_connect_repos=on` (default `off`) makes `installation` (`created`)
  and `installation_repositories` (`added`) webhooks idempotently create
  missing projects for the delivered repositories with safely derived,
  collision-suffixed slugs and run initial workflow discovery. Org resolution
  uses registered `app_id`, then account login vs org slug, then the
  single-org fallback, and refuses ambiguous multi-org deliveries.
  `removed`/`deleted` events are audited via `github.installation_removed`
  without deleting projects or run history. The App manifest now subscribes
  to `installation` and `installation_repositories`; sessions and webhook
  deliveries bind installation events to the resolved org.

- Added optional PTY framing for live exec and the `kern compose up` image-load
  wrapper (`R8.2`): migration `0067_exec_tty.sql` adds `tty`, `tty_cols`,
  `tty_rows` on `exec_requests`; `POST /api/v1/jobs/:id/exec` accepts
  `tty: true`, `POST /api/v1/exec/:id/resize` records client dimensions
  (admin-only, 409 once finished), and the runner wraps `docker exec -i -t`
  in util-linux `script` on POSIX with initial `stty` sizing and resize
  signaling. `kern ssh --tty` enables raw terminal mode only on a real TTY
  with a guaranteed `term.Restore` on return/error/panic and forwards
  `SIGWINCH` resizes. Exec remains admin-only and restricted to
  trusted/protected Docker runs (`deployment` is now refused alongside
  `fork`/`pull_request`). Added `kern compose up --run <id> [--artifact NAME]
  [--file FILE] [--dry-run] [-- ARGS...]`, which downloads run-built image
  tarballs, runs `docker load`, and invokes `docker compose ... up --pull
  never`; `--dry-run` prints the exact plan. Updated `openapi.yaml`,
  `apps/web/src/lib/api.gen.ts`, `docs/live-exec.md`, and
  `docs/remote-exec.md`.

- Added autonomous CI-fixer dispatch and the sandboxed `kern_exec_repro` MCP
  tool (`R8.1`): org/project `agent_webhook_url` + encrypted
  `agent_webhook_secret` settings (SSRF-guarded, same dial checks as
  `notify_url`) and org opt-in `agent_auto_token`; a run concluding
  `failure` with a non-retryable `code`/`config` verdict emits a signed
  `ci.failure.actionable` webhook (HMAC `X-Kern-Signature`) and publishes the
  event on the authenticated `GET /api/v1/events/stream` SSE bus, carrying the
  `kern_diagnose_run` bundle plus an optional 60-minute PR-scoped `ci-fixer`
  MCP token. `kern_exec_repro` (write scope) validates a candidate diff and
  command in a forced `fork`-trust run with a digest-scoped hidden
  `.kern/exec/` workflow, rejecting escaping/`.git` paths and never adding a
  visible workflow row. Transient `flake`/`infra`/retrying failures are
  suppressed. MCP surface is now 30 tools.
- Added `v1.0.0` branded showcase artboards and architecture diagram under
  `docs/showcase/` and `docs/brand/architecture.svg`, fully embedded in a
  rewritten open-source README; refreshed CONTRIBUTING, SECURITY, issue/PR
  templates, docs index, `project.md`, `plan.md`, porting, deployment,
  production, and KPI guides, removed stale design mockups and flat v0.29
  screenshots, scrubbed private project/host references, and updated the Usage
  daily chart to accessible buttons so bars render correctly.

- Hardened observability (`R7.4`): `/api/v1/metrics` now renders via
  `prometheus/client_golang` (`prometheus.NewRegistry` + `promhttp.HandlerFor`)
  with a background DB collector refreshing the org snapshot every 15s instead
  of running aggregate queries on every scrape; `internal/telemetry` is backed
  by the same client so exposition parses as Prometheus 0.0.4 text. OTLP/HTTP
  tracing pins semantic conventions to v1.45.0, validates
  `OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf`, honors `OTEL_BSP_*` batching
  knobs, and `cmd/runner` exports spans when configured. Migration
  `0066_traceparent.sql` persists the creating request's W3C `traceparent` on
  `workflow_runs`; claims carry it to runners, which continue the trace as
  child job/step spans. Added executable, `shellcheck`-clean
  `deployments/backup.sh` (custom-format `pg_dump`, optional blob tar, `.env`
  copy, configurable retention) and documented its env contract in
  `docs/backups.md` and `docs/deploy.md`.

- Added multi-replica HA completeness, native TLS, and org-wide quotas
  (`R7.3`): migration `0065_login_rate_limits.sql` adds `login_attempts`
  keyed by `(bucket_key, window_start)`; `loginLimiter` now persists failure
  buckets in Postgres so rate limits and successful-login resets are shared
  across API replicas (in-memory fallback only for tests) and old buckets are
  pruned with the hourly retention sweep. Optional `KERN_TLS_CERT` +
  `KERN_TLS_KEY` switch `cmd/api` from `ListenAndServe` to
  `ListenAndServeTLS` with startup validation that both files are set and
  readable; plain HTTP remains the default. New org-wide quotas:
  `KERN_ORG_BLOB_QUOTA_MB` caps live artifact bytes per org atomically across
  projects (`413 org_blob_quota_exceeded`, rejected blob deleted);
  `KERN_ORG_MAX_RUNS_PER_HOUR` caps rolling-hour runs per org inside
  `CreateRun` with the org row locked (`429 org_run_quota_exceeded`), applied
  to all `Orchestrator.StartRun` paths; both default to `0` (unlimited).
  Added `deployments/docker-compose.ha.yml` (two API replicas behind HAProxy
  with shared Postgres + MinIO) and updated `.env.example`, `docs/deploy.md`,
  `docs/production.md`, `docs/compatibility.md`, `docs/retention.md`,
  `AGENTS.md`, and `ROADMAP.md`.

- Added multi-org management, the console org switcher, and an exhaustive
  two-org isolation suite (`R7.2`): migration `0064_multi_org.sql` adds
  nullable `sessions.active_org_id` (fallback to earliest membership preserves
  single-org sessions). New routes: `GET /api/v1/orgs` (memberships with
  active flag + role), `POST /api/v1/orgs` (existing owners create an org they
  own; gated by `KERN_ALLOW_ORG_CREATE`, default `true`, `403` when disabled,
  `409` duplicate slug), and `POST /api/v1/auth/switch-org` (verifies
  membership, updates only the calling session's active org, `404` foreign
  orgs, audited `org.create`/`org.switch`). `/api/v1/meta` reports
  `allow_org_create`. The Fan shell shows an org switcher only when the user
  belongs to >1 org; Settings adds an Organizations card with membership
  switching and optional creation. Added
  `internal/api/tenant_isolation_full_test.go`: seeds Org A and Org B with
  projects, workflows, runs, jobs, steps, logs, artifacts, cache, secrets,
  vars, environments, deployments, runners, exec sessions, previews, invites,
  webhook deliveries, notification deliveries, audit events, releases, test
  results, org/project settings, and GitHub Apps, then drives Org B against
  every registered REST route, all 28 MCP tools, and MCP resources, expecting
  `404`/empty filtered lists and asserting Org A remains untouched. Closed
  isolation gaps uncovered by the suite: foreign run diagnose/stream, MCP
  diagnose/wait/resource reads, cross-org member role oracle, silent success
  deleting foreign GitHub Apps/API tokens, foreign deployment approval 409s,
  and JIT runner creation failing on the invalid `pending` status (now inserts
  `offline` with nil labels normalized); `secrets.DecryptAAD` now rejects
  malformed nonce lengths instead of panicking. Updated `openapi.yaml`,
  `apps/web/src/lib/api.gen.ts`, `.env.example`, `docs/deploy.md`,
  `docs/compatibility.md`, `docs/production.md`, `AGENTS.md`, and `ROADMAP.md`.

- Added generic OIDC / SSO authentication (`R7.1`): migration
  `0063_oidc_sso.sql` adds `oidc_flows` (server-side single-use PKCE/state/nonce
  rows, 10m TTL), `auth_identities` (provider+subject unique, org-bound), and
  `users.auth_source` (`local` default, `oidc` for JIT users). `internal/oidc`
  gains a stdlib OIDC client (discovery, JWKS cache with `kid` rotation refresh,
  PKCE S256, code exchange, strict ID token verification: issuer, audience/azp,
  exp/nbf/nonce, asymmetric alg allowlist never `none`/`HS*`).
  `GET /api/v1/auth/oidc/login` persists state/nonce/verifier and redirects;
  `GET /api/v1/auth/oidc/callback` enforces the browser-bound state cookie and
  single-use flow, requires `email_verified=true`, links an existing local
  account or JIT-provisions when `KERN_OIDC_JIT=true`, maps IdP groups to
  `owner > admin > member` (`KERN_OIDC_ROLE_MAP`/`KERN_OIDC_DEFAULT_ROLE`),
  syncs roles for linked users, and sets a normal revocable `kern_session`
  cookie with a safe `next` redirect. Empty `KERN_OIDC_ISSUER` keeps SSO off
  and local password login as break-glass. New env vars documented in
  `.env.example`: `KERN_OIDC_ISSUER`, `KERN_OIDC_CLIENT_ID`,
  `KERN_OIDC_CLIENT_SECRET`, `KERN_OIDC_REDIRECT_URL`, `KERN_OIDC_SCOPES`,
  `KERN_OIDC_ROLE_CLAIM`, `KERN_OIDC_ROLE_MAP`, `KERN_OIDC_DEFAULT_ROLE`,
  `KERN_OIDC_JIT`. `/api/v1/meta` reports `oidc_enabled`, `oidc_issuer`,
  `oidc_default_role`, and `oidc_jit`; the login page shows "Sign in with SSO"
  when enabled and Settings adds a read-only SSO status card. Updated
  `openapi.yaml`, `apps/web/src/lib/api.gen.ts`, `docs/sso-oidc.md`,
  `docs/deploy.md`, `docs/compatibility.md`, `docs/production.md`,
  `AGENTS.md`, and `ROADMAP.md`; added mock-IdP tests for PKCE happy path,
  state/nonce mismatch, JWKS kid rotation, unverified-email link refusal, role
  precedence, JIT on/off, break-glass local login, and org isolation.

### Changed

- Polished Secrets, Deliveries, and Cache pages with descriptive aria labels on
  icon actions and search inputs, pressed/expanded filter states, meter roles
  for cache sizes, explicit button types, and ASCII punctuation cleanup. Added
  7 Vitest cases (86 total); live landing/console E2E (14/14) and visual checks
  at 390px/1440px in both themes passed.
- Added the releases ledger and artifact provenance attestations (`R6.3`):
  migration `0062_releases_provenance.sql` enriches `releases` with `org_id`,
  `sha`, `run_id`, `notes`, `published_at`, and `updated_at` plus tenant/project
  indexes. `on: release` webhooks now upsert a tenant-scoped release row per
  bound project (the same tag updates on `edited`/`published`; `deleted` is
  ignored), exposed at `GET /projects/{project}/releases` and
  `GET /releases` with read RBAC and org isolation. Every uploaded artifact
  exposes `GET /artifacts/{id}/provenance`: an in-toto Statement v1 /
  SLSA-style metadata document carrying subject name + SHA-256, builder runner
  ID/name/version, and invocation repo/ref/sha/workflow/run/actor/timestamps,
  explicitly labeled `attestation: "metadata"` and `signed: false` (no
  Sigstore/cosign claim, no run source secrets). Added `kern releases list`
  and `kern artifacts provenance <id>` with JSON output, plus Artifacts page
  Releases tab and provenance viewer/download with Vitest coverage. Updated
  `openapi.yaml`, `apps/web/src/lib/api.gen.ts`, `docs/deploy.md`,
  `docs/compatibility.md`, `AGENTS.md`, and `ROADMAP.md`.
- Polished dashboard, run-detail, and runner pages: RunsChart day bars are
  keyboard-accessible buttons with tooltips and descriptive labels,
  ActivityMap decorative legend keys are hidden from screen readers, and
  focus-visible/reduced-motion styles were added. Run Detail now exposes a
  Trace/Gantt toggle wiring `RunGantt` with phase ticks and critical-path
  highlighting, and its log viewer adds `role=log`, live status/count
  announcements, keyboard line navigation, and pressed-state toggles. The
  Runners route lazy-loads FleetMap/GeoPicker, cutting its initial JS chunk by
  about 84%, with meter ARIA roles and improved focus states. Added 36
  frontend unit tests (77 total), with live Playwright landing/console E2E and
  visual checks passing across 390px-1440px in both themes.
- Added deployment promotion, rollback, lineage, and post-deploy health checks
  (`R6.2`): migration `0061_deployment_history.sql` adds
  `previous_deployment_id`, `rollback_of`, `promoted_from_env`, and
  `health_url`/`health_status`/`health_timeout_seconds`/
  `health_expected_status`/`health_checked_at`/`health_detail` to
  `deployments`. Added `POST /deployments/{id}/rollback` (last successful
  deployment before the target, branch-policy checked, protects existing
  approval/wait rules, retires the replaced green deployment to
  `rolled_back`, audited `deployment.rollback`) and
  `POST /projects/{project}/environments/{name}/promote` (`from_env` plus
  optional `sha`/`run_id`, branch/approval gated, audited
  `deployment.promote`). Post-deploy HTTP health checks run asynchronously on
  successful environment job completion, persist `healthy`/`unhealthy` results,
  skip failed deployments, and reject private/loopback/metadata targets unless
  `KERN_DEPLOY_ALLOW_PRIVATE=true` (config bool parsing, `.env.example`).
  `kern deployments` gains `history`/`list` timeline output with health and
  lineage plus `promote`/`rollback` actions; the Environments page shows
  lineage/health and Promote/Rollback controls with Vitest coverage. Added
  reusable workflow templates under `deployments/examples/` (Docker Compose,
  SSH, HTTP webhook with OIDC, Kubernetes `kubectl apply`) documented in
  `docs/deploy.md` and compiled by a test. Updated `openapi.yaml`,
  `apps/web/src/lib/api.gen.ts`, `docs/deploy.md`, `docs/compatibility.md`,
  and `ROADMAP.md`.
- Added bidirectional GitHub Deployments sync and PR-close environment
  teardown (`R6.1`): migration `0060_github_deployment_id.sql` adds nullable
  `deployments.github_deployment_id`. Environment-scoped deployment
  transitions (`waiting_approval` -> `queued` -> `in_progress` ->
  `success`/`failure`, including cancelled/rejected) create one GitHub
  Deployment and post Deployment Statuses through the GitHub REST API with
  `environment_url` from the job `environment.url` or active preview URL and
  `log_url` to the KERN run. Sync rides the existing bounded async status
  worker from `R1.2`, so scheduler ticks and runner requests never block on
  GitHub; the manifest now requests `deployments: write` and HTTP 403 /
  pre-existing Apps missing the permission degrade to a throttled warning.
  `pull_request` `closed` webhooks find runs matching the PR ref/number, end
  linked previews and tunnels, close active PR deployments, and dispatch the
  optional `on_pr_close` project setting workflow from the default-branch head
  with trust `trusted`. Updated `docs/compatibility.md`, `docs/deploy.md`,
  `openapi.yaml`, `apps/web/src/lib/api.gen.ts`, and `AGENTS.md` migration
  counts.
- Added flaky test ingestion, quarantine tracking, CLI/MCP surfaces, and a Run
  detail `Tests` tab (`R5.4`): migration `0059_test_results.sql` adds
  `test_results` (project/workflow/run/job ids, SHA, job key, test name,
  pass/fail/skip, duration, failure message, timestamp) pruned by
  `KERN_TEST_RESULTS_RETENTION` (30d default). Runners auto-detect JUnit XML,
  `go test -json`, and Playwright JSON reports in the workspace on job
  completion (bounded size/count, best-effort) and post them to
  `POST /runners/jobs/{jobID}/tests` with runner lease/org binding. Flake
  scores flag same-SHA fail-to-pass flips or a >20% flip rate over 14 days via
  `GET /projects/{project}/flakes`, `kern tests flakes`, and MCP
  `kern_list_flakes`; `GET /runs/{id}/tests` powers the compact Tests tab with
  passed/failed/skipped/flaky counts and failure messages. Project setting
  `flaky_quarantine` (`off` default) exports the comma-separated flaky names
  as `KERN_QUARANTINED_TESTS` only to trusted/CI jobs. Updated `openapi.yaml`,
  `apps/web/src/lib/api.gen.ts`, `.env.example`, `docs/retention.md`, and
  `docs/compatibility.md`.
- Added authoritative OOM inspection, memory-tier retry boost, and sharper
  `network` diagnoses (`R5.3`): migration `0058_job_mem_boost.sql` adds
  `jobs.mem_boost_factor` (default 1). After a non-zero Docker step exit the
  runner checks `docker inspect .State.OOMKilled` and cgroup `memory.events`
  `oom_kill > 0` to emit an authoritative `oom` diagnosis even when the tool
  swallowed SIGKILL. Automatic `oom` retries record a clamped 1.5x boost
  (max 2x, capped by the runner's reported memory ceiling and host memory at
  execution), keep OOM anti-affinity, and prefer eligible peers with more
  free RAM; untrusted `fork`/`pull_request` runs never receive the boost and
  boosted jobs bypass the warm pool. Loopback `ERR_CONNECTION_REFUSED` /
  `ECONNREFUSED` on `localhost`/`127.0.0.1`/`::1` is classified
  `local_connection_refused` (app boot failure) instead of transient
  `network`; external network failures keep their retryable classification.
  Updated `docs/compatibility.md` and `docs/runner-contract.md`.
- Added service container TCP readiness probes, health diagnostics, and a single bounded recreate (`R5.2`): services without a Docker `HEALTHCHECK` that declare `ports:` are actively TCP-dialed on every published port over IPv4/IPv6 loopback or the job container's bridge addresses until all accept connections, bounded at 2 minutes and honoring cancellation. Unhealthy/exited services retain state until cleanup, capture masked `State.Health.Log`, `State.OOMKilled`, `State.ExitCode`, and the last 30 log lines into the first step log and structured `service_oom`/`service_crashed` diagnosis (marked retryable when transient), and get one bounded recreate-and-retry on a transient non-zero startup crash before step 1. Both verdicts join transient auto-requeue classification and docs/compatibility.md and docs/runner-contract.md document the behavior.
- Added Postgres-backed rolling runner self-update coordination and version
  quarantine (`R5.1`): migration `0057_runner_rollout.sql` adds
  `runners.update_state` (`''`/`pending`/`draining`/`swapping`/`verifying`/
  `rollback`/`failed`), `update_target_version`, `update_started_at`, and
  `update_error`. The in-memory `runnerOffer` lease is replaced by one
  rollout per `self-hosted` OS/arch pool: drain new claims, wait for active
  jobs, swap preserving full container config, verify on the first healthy
  matching-version heartbeat, and release immediately; 90s without a
  heartbeat flags `rollback`. `selfupdate.go` now probes the new container's
  startup health and restores `<name>-prev` on crash/failed probe. Org
  settings `min_runner_version` and `quarantine_dev_runners` (default `off`)
  exclude non-compliant/dev runners in `ClaimJob` only when a compliant peer
  covers the job's labels, with fallback when zero compliant peers exist and
  throttled `runner.quarantined_excluded` audit events. Updated
  `docs/deploy.md`, `docs/runbook.md`, `docs/compatibility.md`, `openapi.yaml`,
  and `apps/web/src/lib/api.gen.ts`.
- Added per-job phase timing instrumentation (`queue_ms`, `image_pull_ms`,
  `checkout_ms`, `services_ms`, `cache_restore_ms`, `exec_ms`, `total_ms`)
  persisted additively inside `jobs.metrics.phases`, exported through the
  `kern_job_phase_duration_seconds` Prometheus histogram, rendered as phase
  boundary ticks with critical-path highlighting in `gantt.tsx`, and surfaced
  in `kern optimize --profile` with Speedscope flamegraph export and
  right-sizing recommendations.
- Replaced S3 `Append` read-modify-write with immutable part objects under
  `<key>.parts/<seq>-<uuid>`. `ReadFrom`/`Open` merge the compacted base with
  sorted parts, FinishStep and part/size thresholds compact back into `<key>`
  and delete the parts, Put/Delete reclaim parts, per-key locking uses a fixed
  256-shard striped mutex array (no per-key map leak), and S3 operations accept
  caller contexts through `blobs.WithContext`. `ghcache` HA uploads now track
  chunk activity via `gh_cache_uploads.updated_at` (migration
  `0056_ghcache_ha_uploads.sql`) so multi-replica PATCH/commit sessions remain
  live while active and only idle reservations are swept. Updated
  `docs/architecture.md`, `docs/production.md`, and `plan.md` (`R4.4`).
- Added cache-aware runner placement and an optional warm standby pool
  (`R4.3`). `FinishJob` records recent `(runner_id, project_id)` affinity
  (migration `0055_runner_affinity.sql`) and `ClaimJob` uses it as a soft
  tiebreak among equally utilized, eligible peers without suppressing claims
  when the warm peer is busy, draining or paused. `KERN_RUNNER_WARM_POOL=N`
  (default `0` off) keeps up to `N` pre-created `KERN_DEFAULT_IMAGE`
  containers (`sleep infinity`) for `trusted`/`protected` docker jobs,
  resets each on borrow and destroys it after the job (single-use; never
  reused or served to `fork`/`pull_request`). Updated `.env.example`,
  `docs/compatibility.md`, and `docs/runner-contract.md`.
- Privileged docker jobs now default to a per-job bridge network with
  `host.docker.internal:host-gateway` and the docker socket still mounted.
  Port-declaring service containers share the job container netns
  (`--network container:<job>`), so concurrent jobs declaring the same port
  (for example `5432`) run in parallel instead of serializing behind
  `hostPortLocks`; `KERN_RUNNER_HOST_NET=1` restores legacy `--network host`
  with host-port locking. `fork`/`pull_request` jobs never receive host
  networking or the host-gateway alias. Updated `docs/runner-contract.md`,
  `docs/security-isolation.md`, `docs/compatibility.md`, and `.env.example`.
- Polished the authenticated console shell: added a keyboard skip-to-content
  link, branded loading state with reduced-motion support, `aria-live` nav
  attention badges, removed the polling-driven brand letter-spacing that caused
  cumulative layout shift, disabled skeleton shimmer under reduced-motion, and
  hardened the shared E2E login helper against the new password visibility
  toggle. Added Vitest coverage (`layout.test.tsx`); 36 frontend tests pass.
- Completed GitHub Actions compatibility polish: `actions/cache` now accepts
  workspace-relative and `~/`/`$HOME/` paths under the job's isolated HOME
  with traversal and symlink-escape rejection and restored-UID ownership;
  `shell: pwsh`, `python`/`python3`, and Windows-host `cmd` render native
  scripts with clear missing-interpreter diagnostics; and
  `.github/workflows/android-device-verify.yml` detaches the lock heartbeat
  pipe, probes standard SDK roots, selects existing AVDs/device profiles
  instead of hardcoding `pixel_6`, and invokes Windows batch tools with
  `cygpath -w` and `cmd.exe //c`.
- Upgraded the unauthenticated landing/sign-in experience with an animated
  interactive `HeroFanMark` SVG (cord draw-in, flowing pulses, node halos,
  hover/focus/click branch highlighting and synced kind legend), feature
  highlights, live `/meta` version and environment badges, a persisted
  paper/ink theme toggle, password visibility and Caps Lock feedback,
  accessible error wiring (`role=alert`, `aria-invalid`, `aria-describedby`),
  responsive single-column layout from 390px through 1440px, reduced-motion
  support, and refreshed metadata/social/theme-color tags in `index.html`.
  Added Vitest coverage (`login.test.tsx`) and live-backend Playwright E2E
  coverage (`e2e/landing.spec.ts`).
- Added a live-backend Playwright E2E suite (`apps/web/playwright.config.ts`,
  `apps/web/e2e/`, `pnpm test:e2e`) covering login/logout and session
  revocation, overview/runs filters, run detail job/step/log search/copy and
  rerun-failed, projects/settings/Invites, fleet filters/drain/env validation,
  appearance persistence, command palette keyboard/focus behavior, and
  responsive overflow at 1440x900 and 390x844 in light/dark themes. Fixed the
  usage chart's 30-day axis labels to render only every Nth label so mobile
  width stays within the viewport. Documented the disposable API/Postgres E2E
  setup in `CONTRIBUTING.md`.
- Added operator UI parity: a project-detail Invites card (create one-time
  GitHub-verified invite links, copy the accept URL/command, list invite
  state, revoke), a Notification deliveries tab on `/deliveries` backed by
  `GET /notifications/deliveries` with server-masked target URLs and
  `delivered_at`/`dead_at`/attempts/`last_error` timestamps, and an admin
  dead-letter inspection log. Migration
  `migrations/0051_notify_deliveries_dead_at.sql` records terminal dead
  letters separately; success clears stale failure text. Runners now show
  draining in-flight counts and elapsed time, bulk Drain/Undrain/Self-update
  actions with a Fan delete dialog, and clear missing-tools/version-skew
  badges. Admin-only controls across Runners, Projects, Secrets,
  Environments, Settings, and Run detail are gated by the authenticated
  user's role and `/auth/me` token scopes, with disabled tooltips and
  read-only labels.
- Migrated every `apps/web` route and component from the hand-maintained
  `src/lib/api.ts` fetch wrapper to the generated OpenAPI client
  (`src/lib/client.ts` + `api.gen.ts`), re-exported the generated schema
  types from `src/lib/types.ts`, and removed the duplicated API wrapper and
  hand-written interfaces. Completed the `openapi.yaml` schemas (missing
  response types, request bodies, and query parameters) for all endpoints
  consumed by the console, including SSE/log and reverse-geocode helpers,
  and added an `openapi client freshness` diff step to the `web` CI job.
- Replaced the 500ms runner `ClaimJob` polling loop with Postgres
  `LISTEN/NOTIFY` on `kern_jobs_ready`: enqueue, job finish, retry backoff,
  candidate remediation approval, run promotion, runner drain resume, and
  heartbeat claim-gate clears notify per org on commit, waking parked claim
  long-polls through `jobWakeBus` with a 15s fallback timer and 0-50ms wake
  jitter. Idle 25s claim waits now issue 2-3 `ClaimJob` queries instead of
  about 50, and `Orchestrator.Tick` wakes due `not_before` retries through
  `DueRetryOrgs`.
- Split `Orchestrator.Tick` into independent deadline phases (critical DB
  work 15s, cron minting 15s, async single-flight maintenance 60s, async
  single-flight notifications 20s) and moved GitHub commit-status/check-run
  posting onto a bounded async worker pool outside `Tick` and `AdvanceRun`
  with 15s per-call contexts, bounded transient retry/backoff, and throttled
  failure warnings so DNS/GitHub outages cannot starve scheduling.
- Restricted `GET /api/v1/exec/:id` to the `admin` group (admin role plus
  admin API token scope): org members and read-scoped tokens receive 403 and
  foreign-org admins receive 404. Updated `openapi.yaml`/`api.gen.ts` and
  `docs/live-exec.md`, expanded `.env.example` coverage for KERN/CLI/runner
  environment knobs, fixed stale documentation paths, and pruned
  `.docsync-baseline.txt` to verified intentional false positives so
  `docsync check --baseline .docsync-baseline.txt` reports 0 findings.
- Ignored GitHub webhook deliveries now trim their stored payload to a
  `{"trimmed": true, "event": ..., "repo": ...}` metadata stub once
  processing finishes, and ignored rows expire after
  `KERN_WEBHOOK_IGNORED_RETENTION` (default `72h`, batched 1000 deletes)
  while processed/failed deliveries keep full payloads under
  `KERN_WEBHOOK_RETENTION`.

### Added

- Added runner image pull control and parallel boot: `KERN_RUNNER_PULL_POLICY`
  (`always`, `if-not-present`, `smart` default) treats digest/semver refs as
  immutable and gives mutable tags a 15-minute TTL; image metadata (PATH,
  uid-1000 home, bash presence) is memoized by content ID in memory and in a
  bounded JSON cache file so unprivileged jobs skip throwaway
  `docker run --rm` probes; `uses:` steps reset `/github/cmd/*` directly on
  the host instead of firing an empty `docker exec`; service pulls/starts/
  health waits and pre-hook remote action fetches run with bounded errgroup
  concurrency while failures remain declaration-ordered and service
  credentials stay isolated in throwaway `--config` dirs.
- Added GitHub-compatible job OIDC token issuance (`id-token: write`).
  `internal/oidc` loads an explicit RSA (RS256) or P-256 EC (ES256) PEM key
  from `KERN_OIDC_ISSUER_KEY_FILE` (empty disables cleanly with a clear log,
  never an ephemeral key), serves `/.well-known/openid-configuration` and
  `/.well-known/jwks.json` using `KERN_OIDC_ISSUER_URL` or `KERN_PUBLIC_URL`,
  and signs job JWTs. Eligible `trusted`/`protected`/`deployment` jobs with
  `permissions: {id-token: write}` receive `ACTIONS_ID_TOKEN_REQUEST_URL` and
  a short-lived job-scoped HMAC `ACTIONS_ID_TOKEN_REQUEST_TOKEN` (masked like
  other claim credentials); `GET /api/v1/runners/jobs/{jobID}/oidc-token`
  verifies the bound active `in_progress` job and mints a 5-minute JWT with
  standard claims for the requested audience, masking the returned JWT in
  logs. `fork`/`pull_request` runs, missing `id-token: write`, finished/wrong
  jobs, and missing audiences are refused.
- Added reusable-workflow caller matrix, concurrency, failure propagation, and
  workflow_dispatch input defaults. Static caller `strategy.matrix` entries
  expand into distinct prefixed subgraphs (`caller_0_called`, ...) with
  matrix `with:`/name/concurrency interpolation, enforcing the 256-combination
  cap and `maxCalls` before resolving remote workflows; caller `concurrency:`
  is wired onto every job in its subgraph via the R3.2 job-level concurrency
  fields. Migration `migrations/0054_job_boundary.sql` marks synthetic caller
  boundary jobs so a failed or cancelled called job makes
  `needs.<caller>.result` report failure/cancelled instead of skipped, and
  `workflow_dispatch` runs now fill omitted declared inputs from their
  `default` values while required inputs without a value return HTTP 400
  (`missing_input`).
- Added GitHub merge queue (`on: merge_group`) and pull-request `paths`/
  `paths-ignore` filters. `internal/github.Client.ListPullRequestFiles`
  paginates `GET /repos/{repo}/pulls/{n}/files` at `per_page=100` up to
  GitHub's 3000-file PR cap with 429 `Retry-After`/backoff retries; webhook
  processing lazily fetches a PR's changed files once per delivery when a
  subscribed `pull_request`/`pull_request_target` workflow declares path
  filters and skips with a declared diagnostic when the lookup fails.
  `paths-ignore` now skips only when every changed file is ignored, matching
  GitHub (a `README.md` edit beside a code change still runs). `merge_group`
  `checks_requested` webhooks start trusted runs at `head_ref`/`head_sha`
  with `github.event.merge_group.*` populated, `types`/`branches` filters are
  honoured, `destroyed` cancels active runs matching that `head_sha` or
  `head_ref`, and the App manifest subscribes to `merge_group`.
- Enforced `strategy.max-parallel` and job-level `jobs.<id>.concurrency`.
  Migration `migrations/0053_job_concurrency_max_parallel.sql` adds
  `max_parallel`, `matrix_group`, resolved `concurrency_group` /
  `cancel_in_progress`, raw concurrency expression columns and partial
  in-progress indexes on `jobs`; dynamic-matrix children inherit the template
  fields. `ClaimJob` caps concurrent matrix siblings per `(run_id,
  matrix_group)`, serializes job-level concurrency groups per `(project_id,
  concurrency_group)` with pending queue depth 1, and cancels the older
  in-progress job, its steps, lease and deployment when a newer queued job
  sets `cancel-in-progress: true`. Enqueue-time resolution evaluates job
  concurrency against the full `github`/`inputs`/`vars`/`matrix`/`needs`
  context, and the old `max-parallel` and job-level concurrency compile
  warnings are removed.
- Added dynamic `strategy.matrix` evaluation: a whole-expression matrix
  (`${{ fromJSON(needs.<id>.outputs.<key>) }}`) or dynamic axis value now
  compiles to one waiting placeholder carrying the raw matrix/template
  (`migrations/0052_dynamic_matrix.sql`), and `Orchestrator.AdvanceRun`
  evaluates the job `if:` first, then expands it against the `needs` context
  with the 256-job cap enforced before any Cartesian allocation. Expanded
  children are inserted transactionally to replace the placeholder, share the
  logical `job_key` for `needs` aggregation, and fail loudly on invalid JSON,
  empty results, duplicates, or cap overflow.
- Frontend tooling: `apps/web/.oxfmtrc.json` codifies the repository style
  (tabs, double quotes, semicolons, 100-column width, trailing commas),
  Vitest with Testing Library and jsdom is configured with unit tests for
  `format.ts`, `fan-adapter.ts`, `status.tsx`, and `log-view.tsx`, and the
  `KERN CI` workflow now runs a `web` job (frozen pnpm install, lint, format
  check, tests, build) with pnpm cached under `/kern/cache`.
- Migration `migrations/0050_runners_hot_updates.sql` sets `runners`/
  `jobs` fillfactor for HOT updates and adds the pending exec-request and
  `api_tokens.token_hash` lookup indexes. Runner lease renewal now uses a 20s
  per-request timeout and one 1s retry on timeout/network/5xx errors before
  counting toward give-up, cancel/lease watchers stop cleanly at job end,
  heartbeat preserves omitted metrics and skips unneeded active-job lookups,
  and org settings are cached for 15s on heartbeats with invalidation on
  settings writes.
- Migration `migrations/0049_workflow_version_dedup.sql` adds
  `workflow_versions.content_sha256` plus a shared `workflow_version_bodies`
  table so identical workflow YAML, compiled plan, and resolved deps store
  once across commit SHAs while each commit keeps its own version row and
  trusted flag. Untrusted writes cannot overwrite trusted rows for the same
  commit, and the hourly retention sweep prunes unreferenced versions past
  `KERN_WORKFLOW_VERSION_RETENTION` (default `2160h`/90d, batches of 1000)
  while keeping the latest trusted valid version and every version referenced
  by a run.

## [0.30.0] - 2026-12-22

### Added

- Unified Fan console design across the web app (`Overview`, `Runs`,
  `Run detail`, `Projects`, `Project detail`, `Fleet`, and `Login`),
  including shared pattern marks, interactive `LiveFan` topology,
  push-grouped dispatch ledger and activity strip, side-by-side timeline
  recorder with error-line focus and copy confirmation, portfolio health
  strip with workflow fan-out cards, fleet slot matrix with dark-stage
  world map filtering and CPU sparklines, and `WorkspaceNav` across
  secondary pages.
- Appearance controls in `Settings`: theme (`System`, `Light`, `Dark`),
  interface density (`Comfortable`, `Compact`), live refresh cadence
  (`Fast`, `Balanced`, `Manual`), and reduced-motion preference, all
  persisted across reloads and restored before first paint.
- Batched `GET /api/v1/projects?summary=1` summaries (run aggregates,
  recent runs, default-branch run, and jobs) and additive
  `active_job_list` on `GET /api/v1/runners`, documented in
  `openapi.yaml` and synced in `apps/web/src/lib/api.gen.ts`.
- Migration `migrations/0048_hot_path_perf.sql` adding partial indexes
  for latest valid trusted workflow versions, pending exec requests, and
  in-progress jobs per runner, plus Postgres tuning defaults in
  `deployments/docker-compose.yml`.
- Postgres integration tests covering latest-only `ScheduledWorkflows`,
  `RunProjects`, org-scoped `JobsForRunsInOrg`, `ProjectSummaries`, and
  `RunnerActiveJobSummaries`, plus down/re-up verification of the
  latest migration in `TestMigrationsApply`.

### Fixed

- Rewrote `ScheduledWorkflows` with `JOIN LATERAL (... ORDER BY
  created_at DESC LIMIT 1)` to eliminate full-table TOAST scans and
  prevent removed cron schedules from firing; throttled cron polling to
  15s and moved `ExpireStaleExecs` to leader-only ticks.
- Eliminated heartbeat and step-finish stalls by loading `OrgSettings`
  once per heartbeat, detaching non-terminal `postJobCheck` calls with
  per-job locking, and coalescing release checks with singleflight
  stale-while-revalidate.
- Suppressed repeated GitHub 422 status errors for 15 minutes, skipped
  status posts for `bundle_ref`/`exec` runs and commit-status writes for
  scheduled runs, and rate-limited OpenTelemetry export errors.
- Fixed `RunProjects` querying `workflow_runs` instead of `runs`,
  org-scoped `runsJobs`, mapped duplicate project slugs to HTTP 409 and
  missing projects to HTTP 404, and cancelled background scheduler
  context on HTTP startup failure.
- Fixed `/runners` world map endpoint (`/instance/map`), project detail
  variables endpoint (`/vars?project=...`), empty-array null guards on
  `Usage`, world map label collision avoidance, and responsive header
  layout across `320px`-`1440px`.

## [0.29.0] - 2026-12-16

### Added

- API handler panics are reported to the configured Sentry DSN (Rustrak)
  and traces go to Maple (OTEL); Sentry init is a no-op when
  SENTRY_DSN is unset, and SENTRY_*/OTEL_* pass through Docker Compose
  and .env.example.

### Fixed

- Job containers now get a SHA-verified `gh` (2.104.0) from pinned
  tarballs, so release jobs calling `gh release download` work on
  containerized runners.
- Security hardening: secret masking/redaction across notifiers and
  API responses; runner GitHub tokens scoped per-run instead of broad
  org tokens; workflow version trust column plus migration
  `migrations/0047_workflow_version_trust.sql`; grant scoping and
  path traversal guards in API handlers; path handling hardened in
  the runner executor and docker-action steps.

## [0.28.1] - 2026-12-16

### Fixed

- GH cache reserve is idempotent for existing keys: buildx 0.38+ failed
  whole builds (`cache_exists` 409) when its `cache-to: type=gha` export
  hit a key a previous run had saved. Reserve now opens an upload session
  and commit keeps deduping, so the first saver's content still wins.

## [0.28.0] - 2026-12-15

### Added

- Resumable invite accept for headless agents: the pending device flow is
  saved next to the CLI config (0600), `kern invite accept --no-wait` starts
  it and exits, and `kern invite claim` (or a plain re-run of `accept`)
  resumes polling with the same device code instead of minting a new one.
- `KERN_RUNNER_MEM_LIMIT_BYTES`: a declared memory budget for a runner
  container inside a memory-capped LXC/VM, where host probes report host
  RAM. The memory claim gate then measures limit − agent − running job
  containers, and registration reports the limit as `memory_bytes`.
- `KERN_GIT_MOUNT` in every job's environment: a ready-made
  `-v <cache source>:/kern/cache:ro` mount arg so sibling containers
  (`docker run -v "$PWD:/repo" ...`) can resolve the worktree `.git`.
- `kern lint` warns (`sibling-git-scan`) when a step runs a git-mode
  scanner in a sibling container that cannot resolve the workspace `.git`
  — the pattern where `gitleaks git` silently scans 0 commits and exits 0.

### Fixed

- `kern lint` no longer warns `ghcr-token` on the documented PAT-first
  fallback `secrets.GHCR_TOKEN || secrets.GITHUB_TOKEN` (the reversed
  expression still warns).
- `kern doctor` no longer fails for project-scoped tokens: fleet-wide
  checks report `skip`, the token's project endpoints are checked
  directly, and `kern runners list` points scoped users at
  `kern diagnose <run-id>`.

## [0.27.0] - 2026-12-12

### Added

- Previews from `kern exec --serve` / `--expose` now expire: `--ttl`
  (MCP `ttl`, 5m–6h) defaults to 1 hour, after which the server stops, the job
  finishes successfully and the URL closes. Before this a forgotten preview
  stayed public, holding a runner slot, until the 6-hour job timeout.
  Cancelling the run still closes it at once.

## [0.26.0] - 2026-12-12

### Added

- `kern exec --serve` / `--expose` work with no setup: when the control plane
  has no `KERN_PREVIEW_URL`, the job opens a Cloudflare quick tunnel and the
  CLI prints a public `https://<name>.trycloudflare.com` URL. Each preview gets
  its own hostname, so apps using `/assets/...` paths work. MCP `kern_exec_job`
  does the same. `/meta` now reports `previews`.

## [0.25.1] - 2026-12-12

### Removed

- The generated `kern exec` workflow no longer adds its own Gradle/npm/pnpm
  cache steps (added in 0.25.0). Runners already keep those caches on their
  persistent mount with the fleet Gradle mirror, and the override bypassed both.

### Fixed

- The v0.25.0 control plane crash-looped on startup: migration
  `0046_previews.sql` failed with `unterminated dollar-quoted string`. Nothing
  was applied, so upgrading to v0.25.1 runs the corrected migration cleanly.
  New tests reject function bodies that goose would split and, given
  `KERN_TEST_MIGRATIONS_URL`, apply every migration to a real database.
- Runners kept failing docker builds with `no builder "kern" found` after the
  cache sweep evicted the shared buildx builder's metadata. The sweep now keeps
  it, and each job recreates the builder if it is missing.
- `kern exec --pull` fails when an artifact comes back empty instead of
  reporting `0 entries` as success.
- The control plane picks up a new release as soon as GitHub reports it,
  instead of up to an hour later.
- The offload guard hook no longer blocks commands that only mention a build
  tool inside a quoted string or heredoc, such as editing code that contains
  `"./gradlew build"`.

## [0.25.0] - 2026-12-12

### Added

- `kern exec --run 'CMD'` (or `kern exec -- CMD`) runs one command on the fleet
  without a workflow file. `--artifact PATH` uploads outputs and `--pull DIR`
  extracts them locally; `--runs-on`, `--input` and `--inputs` pick the lane
  and pass inputs. MCP `kern_exec_command` does the same for agents without the CLI.
- Shared live previews: `kern exec --serve DIR` serves a built static site and
  `--expose PORT` exposes a dev server, each behind an expiring capability URL
  tunnelled from the job. Manage them from the run page, the API or MCP
  (`kern_create_preview`, `kern_list_previews`, `kern_revoke_preview`).
  Requires `KERN_PREVIEW_URL` on the control plane.
- `skills/kern-offload/offload-guard.sh`, a Claude Code `PreToolUse` hook that
  blocks heavy local builds (Gradle, Maven, Bazel, `cargo --release`,
  `docker build`, `flutter build`) under memory or CPU pressure and replies
  with the `kern exec` command to run instead.
- `kern exec` prints a heartbeat while the run waits for a runner.
- `kern exec` keeps Gradle, npm and pnpm dependency caches between runs, so
  repeat Android builds skip the dependency download.

### Fixed

- `kern exec` cancels the remote run on SIGTERM as well as Ctrl-C, so tool
  timeouts no longer leave runs queued on the fleet.
- Inline workflows are stored per content digest, so two ad-hoc runs from the
  same checkout no longer overwrite each other's stored definition.
- Archive extraction stays beneath its destination even through symlinked
  directories, and artifact names can no longer influence runner temp paths.

## [0.24.3] - 2026-12-11

### Added

- The control plane keeps its blob disk from filling. Every minute it checks
  free space and, below `KERN_BLOB_MIN_FREE_PERCENT` (default 15%), evicts the
  least-recently-used `actions/cache` entries across all projects until the
  floor holds. Per-project caps alone could add up to more than the disk.
- `kern doctor` reports the blob disk as `storage` (warn below the floor,
  fail under 3% free). `/api/v1/overview` returns it as `storage`, and
  `/metrics` as `kern_blob_disk_free_bytes` and `kern_blob_disk_total_bytes`.

### Fixed

- The self-updater prunes Docker build cache and dangling images after a
  failed build, so a build that ran out of disk succeeds on the next retry.

## [0.24.2] - 2026-12-11

### Fixed

- MCP `resources/list` and `resources/templates/list` advertise only what the
  token can read. A token limited to one pull request saw the fleet-status
  resource and the run and project templates, then got an error reading them.

### Changed

- The API image runs on Alpine 3.25. Bumped OpenTelemetry (1.48), otelpgx
  (0.14), `golang.org/x/sys` and the web dependencies (Vite 8.4.1, DOMPurify
  3.5.1).

## [0.24.1] - 2026-12-11

### Fixed

- The signed update manifest lists only the full `kern-<tag>-<os>-<arch>`
  bundles. v0.24.0 also listed the CLI-only archives under keys like
  `kern-cli-v0.24.0-linux-amd64`, which manifest verification rejects, so
  v0.24.0 could not self-update the control plane or runners.

## [0.24.0] - 2026-12-11

### Added

- CLI-only release archives (`kern-cli-<tag>-<os>-<arch>`): `.tar.gz` for
  Linux and macOS, `.zip` for Windows. Windows arm64 joins the release matrix.
- `install.sh` (Linux/macOS) and `install.ps1` (Windows) install the CLI from
  the latest or a pinned release and verify it against `SHA256SUMS`.
- Contributor invites (`kern invite create|list|revoke|accept`,
  `/projects/{project}/invites`). An invite gives one GitHub account a
  scoped token for a project or a single pull request. Claiming requires
  approving GitHub's device flow as that account, so a link that leaks into
  PR history cannot be used by anyone else. PR-scoped tokens can read, rerun
  and cancel only their PR's runs, over REST and MCP. MCP `tools/list` only
  advertises tools the token can call. Needs `KERN_GITHUB_CLIENT_ID` with
  device flow enabled. See `docs/contributor-access.md`.
- `GET /auth/me` returns the token's grant (scopes, projects, PR, GitHub
  login); `kern whoami` prints it.

### Security

- Bump `golang.org/x/net` to v0.64.0 (GO-2026-7051 IDNA CPU exhaustion,
  GO-2026-7052 HTTP/2 trailer CPU exhaustion).
- MCP `kern_exec_job` now enforces the same admin scope and admin role as
  `POST /jobs/:id/exec`, and is refused to project-scoped tokens.

### Fixed

- `kern upgrade` never found a release asset: it looked for
  `kern-<os>-<arch>` while releases ship `kern-<tag>-<os>-<arch>.tar.gz`, it
  would have written the archive itself over the binary, and it ignored
  `SHA256SUMS`. It now picks the CLI archive (falling back to the full
  bundle), requires a matching `SHA256SUMS` entry, extracts the binary, and
  on Windows moves the running `kern.exe` aside before replacing it.
- Egress-restricted fork jobs no longer inherit operator runner env
  overrides. Private package mirrors (`GOPROXY`, npm registry) pointed fork
  jobs at hosts the allowlist proxy cannot reach, so dependency installs
  failed before project code ran.
- Docker failures in untrusted pull-request jobs diagnose as
  `docker_unavailable` with an accurate suggestion; committed merge-conflict
  markers diagnose as `conflict_markers`.
- Fork jobs refused by the egress allowlist proxy diagnose as
  `egress_blocked`, naming the blocked host, instead of a generic
  `script_failure`. The class is not retried.
- `pull_request` event payloads include `head.repo.fork`.
- Corrected reversed macOS amd64/arm64 checksums in the `osv-scanner` toolset
  self-heal plan; both values now match the upstream v2.7.1 SHA256SUMS.

## [0.23.6] - 2026-12-08

### Fixed

- `actions/download-artifact` compatibility now implements the `pattern` and
  `merge-multiple` inputs. Filtered merged downloads — including release
  artifact collection — extract matching artifacts into the requested directory
  instead of always creating one subdirectory per artifact.

## [0.23.5] - 2026-12-08

### Fixed

- Mirror-checkout worktrees override the bare mirror's `core.bare=true` in
  worktree-local config, so in-job Git commands and Go VCS stamping see a real
  worktree.
- Release binary builds disable Go VCS stamping explicitly; release versions
  already come from ldflags, and stamping must not make runner checkout bugs
  release-blocking.
- Composite-action expression contexts now populate `github.action_path`, so
  actions that build tooling from their own checkout — including HEXU — no
  longer compile from a `null` directory.

## [0.23.4] - 2026-12-08

### Fixed

- Mirror-checkout worktrees now rewrite the reciprocal admin `gitdir` pointer
  for job containers, restoring in-job `git status` and Go VCS stamping.
- The shared buildx builder is registered through `BUILDX_CONFIG` in the
  persistent cache, so privileged image builds can resolve `BUILDX_BUILDER=kern`
  without sharing registry credentials.

## [0.23.3] - 2026-12-08

### Fixed

- `kern migrate` now resolves the remote repository's symbolic default branch
  instead of silently writing `main` when `--branch` is omitted. Repositories
  still using `master` no longer fail their first sync before workflow
  discovery.
- Shell step working directories now interpolate expressions before script
  execution, so valid matrix defaults such as `${{ matrix.app }}` no longer
  become literal directory names.
- Per-job caches for untrusted pull-request runs are now explicitly writable
  by the job user, fixing setup actions such as `setup-python` that failed
  before installing their toolcache.

## [0.23.2] - 2026-12-08

### Changed

- Runner forces off the built-in cache of `actions/setup-go` and
  `actions/setup-node` when the job uses the runner's persistent cache dirs,
  removing a redundant 1-1.5 GB tar/upload/restore per job and the matching
  control-plane cache bloat. `KERN_SETUP_CACHE=1` keeps the action cache.
- Claim ordering gains a starvation guard: a job queued longer than 10
  minutes drops out of longest-pole-first ordering and claims FIFO ahead of
  fresher work, so short jobs from small projects no longer wait behind a
  steady stream of long builds (fleet data: 40-60s jobs waited a median
  18-19 minutes).

### Fixed

- Runner self-update now preserves `--cgroupns host` when it replaces its
  container. Dropping it silently turned `KERN_RUNNER_PSI_GATE` into a probe
  of the agent's own idle cgroup. The `kern runners enroll` docker hint now
  includes `--cgroupns host`.

## [0.23.1] - 2026-12-06

### Fixed

- MCP HTTP transport now binds sessions to their authenticated project,
  classifies body read errors as client errors instead of internal errors, and
  aligns MCP documentation with the implemented tools.
- CLI `commandUsage` metadata now covers all subcommands and emits structured
  JSON errors consistently when `--json` is requested.
- Runner heartbeat timeouts are raised to 20s and client cancellation is
  handled cleanly without spurious failure reporting.

### Dependencies

- Updated `pnpm` to v12.24.0 and `lucide-react` to v1.84.0 in the web UI.

## [0.23.0] - 2026-12-03

### Added

- Release migration preflight: `GET /projects/:project/workflows/:id/readiness`
  and `kern projects readiness` now report disabled workflows, tag-trigger
  mismatches, exact runner-label coverage, missing config references, and the
  GHCR/GitHub-token failure mode before a tag is cut; the runner action cache
  now preseeds the v4/v7 Docker actions used by current release workflows.
- Documented the tag-release migration path in `docs/release-migration.md`,
  including dual GitHub/KERN GHCR credentials and safe cutover ordering.

### Fixed

- KERN's own release workflow now fails fast on KERN when `GHCR_TOKEN` is
  absent and otherwise prefers that PAT over the GitHub App token while keeping
  the legacy GitHub `GITHUB_TOKEN` fallback intact.

## [0.22.1] - 2026-12-03

### Fixed

- Kotlin/Java compilation failures now classify as deterministic `compile_error`
  even when the same Gradle log contains registry or network noise, preventing
  incorrect transient-retry remediation advice.

## [0.22.0] - 2026-12-02

### Added

- `kern exec` now supports repeatable `--exclude` rules and root `.kernignore`
  files using git pathspec wildcard semantics before content-addressed bundling.
- Source upload preflight now reads the server-advertised byte limit and fails
  locally with the largest included paths instead of uploading into a raw edge
  `413`; `/meta` exposes `source_max_bytes` and `KERN_SOURCE_MAX_BYTES`
  (default 100 MB decimal, `0` unlimited) is enforced server-side without
  silently truncating oversized archives.
- Added reusable `workflow_call` lane
  `.github/workflows/android-device-verify.yml` plus operator documentation for
  serialized Android emulator verification, APK install/launch, screenshots,
  logcat artifacts, and cleanup.
- Completed `kern exec --help` with workflow selection, filtering, dedupe,
  project inference, artifact pull, and Ctrl-C cancellation semantics.

## [0.21.3] - 2026-12-02

### Fixed
- `applySelfUpdate` now retries transient `docker pull` failures (3 attempts,
  2s/4s backoff), and both `dockerOutput` and `runnerUpdateStatusReport`
  preserve the tail of long error output so `kern doctor` surfaces the actual
  failure line instead of layer-download progress headers.
- `runnerUpdateStatusReport` now releases the fleet-wide `runnerOffer` lease on
  failure with a per-runner cooldown (`Lease.Fail`) so one failing runner no
  longer stalls other idle runners for 15 minutes.
- `finishJob` now runs post-commit GitHub check-run upserts and `AdvanceRun`
  asynchronously under a 60s detached context, terminal run check-run sweeps fan
  out up to 4 concurrent updates, and `Agent.executeJob` retries transient
  `finishJob` errors with exponential backoff (treating retry `409` conflicts
  as committed).
- `ghCacheLookup`, `ghCacheReserve`, and `cacheRestore` self-heal dangling
  `cache_entries` rows whose backing blob is missing rather than failing saves
  with `409 cache_exists`; `ghCacheLookup` also records `prefix` vs `exact` hit
  metrics accurately.
- Runner disk GC reclaims expired `/kern/cache.legacy-*` directories left by
  cache symlink migration after 7 days (non-symlink directories only, idle-gated).
- `deployments/kern-updater.sh` uses positional arguments for `docker compose`
  invocations instead of unquoted `$PROF`/`$UP` expansion (SC2086).

## [0.21.2] - 2026-12-02

### Fixed
- Cache storage is now bounded per project: `KERN_CACHE_PROJECT_MAX_BYTES`
  (default 10 GiB) evicts least-recently-used `actions/cache` entries after
  saves and during the hourly retention sweep (including on startup), matching
  GitHub's repository cache policy. Also deletes concatenated cache blobs when
  `ghCacheCommit` fails to persist the DB row, and passes cache retention env
  vars through `deployments/docker-compose.yml`. Unbounded cache growth could
  otherwise fill the control-plane blob volume and wedge Postgres (2026-12-02
  production incident).
- Stale-webhook recovery sweeper (`sweepStaleWebhooks`): widened the
  `webhook_deliveries_status_check` constraint to permit `'processing'`, added a
  `claimed_at` lease timestamp (migration `0044`) so active claims are not
  re-claimed by `received_at`, and abandoned unprocessed deliveries older than
  24 hours instead of replaying weeks-old events.
- Annotated tag pushes (`refs/tags/*`) now resolve `head_commit.id` (the commit
  SHA) instead of the tag-object SHA in `after`, fixing `422 No commit found
  for SHA` errors when posting GitHub check runs and commit statuses.
- Private-repo mirror checkouts pass `CloneToken` to `git worktree add` (fixing
  lazy promisor fetches on `--filter=blob:none` mirrors) and isolate
  `persistGitPushAuth` via `git config --worktree` so per-run tokens never
  leak into shared mirror config. Removed duplicate `job_id` fields in
  `leaseHeartbeat` logs.
- `finishJob` detaches post-commit cleanup (`postJobCheck`, `FailExecsForJob`,
  `Orch.AdvanceRun`) from `c.Request.Context()` so a runner disconnecting right
  after the request cannot cancel run advancement.
- `deployments/kern-updater.sh` prunes dangling Docker images and legacy build
  cache after recreates.
- Runner reliability sweep: `runs list --status failure|success|skipped`
  now matches the conclusion values the CLI renders, built-in
  `secrets.GITHUB_TOKEN` no longer appears as an undefined secret reference,
  reusable git mirrors strip stale persisted CloneToken auth headers before
  fetching, containerized-runner provisioning mounts `/kern/cache` and uses a
  persistent Docker config dir, and Windows cargo/rustc `os error 32`
  archive-lock failures classify as transient with a Defender/indexer
  exclusion hint.

## [0.21.1] - 2026-11-26

### Added
- Source-bundle reclamation: the hourly retention sweep now drops uploaded
  workspace bundles (`sources/`) no run created within
  `KERN_SOURCE_RETENTION` (default 30 days) still references. Bundles are
  re-uploadable content-addressed cache - worst case is one re-upload.
  Previously they accumulated forever.

### Fixed
- Runner self-update preserves host configuration and accurately reports update
  failures across the rolling fleet upgrade chain.

## [0.21.0] - 2026-11-25

### Added
- Agent offload surface: `kern_trigger_run` (MCP) now accepts `workflow_yaml`,
  `workflow_path`, and `bundle_ref` — the same inline/bundle trigger core as
  `POST /projects/:p/runs` (extracted into a shared helper). MCP agents can
  offload heavy builds (Android/Gradle, Rust, docker images, big suites) to the
  fleet end-to-end: REST `PUT /projects/:p/source` for the binary upload,
  `kern_trigger_run` to start, `kern_wait_run`/`kern_step_log` to watch,
  `GET /artifacts/:id/download` for results. New `offload_heavy_build` MCP
  prompt documents the exact sequence for CLI-less agents.
- `kern exec` infers the project from the directory's git remote when
  `--project` and config are unset — inside a clone it needs no flags.
- `kern exec` Ctrl-C now cancels the remote run instead of leaking fleet time
  (fire-and-forget remains `kern runs trigger`).

### Fixed
- Inline-trigger compile failures keep their diagnostics in the error message
  instead of a bare "workflow does not compile".
- Deployment: postgres service gains `restart: unless-stopped` in
  `deployments/docker-compose.yml` — a missing restart policy turned a host
  reboot into a multi-hour control-plane outage (2026-11-25 incident).

## [0.20.1] - 2026-11-23

### Fixed
- Credential lookups no longer report a store/database failure as
  `401 invalid_token`: a missing row is still a 401, but a real store error is
  now `500 internal`. A postgres outage previously invalidated every API token,
  session, and runner token fleet-wide (CT908 full-disk incident, which wedged
  the v0.20.0 release build for ~25 minutes). Password-login paths (`POST
  /auth/login`, `/auth/cli/token`) reported store errors as
  `invalid_credentials` the same way — fixed too.
- `gh-incoming` cache-upload chunks no longer leak: the chunk object is
  deleted when its `InsertGHChunk` row write fails, and the 10-minute upload
  sweeper now also reclaims rowless `gh-incoming/*` objects left behind by
  crashes between blob write and row commit. The blob store gained `List`
  for this (filesystem + S3 drivers).
- CLI device-auth `verification_url` now uses the configured public origin
  (`KERN_PUBLIC_URL`) instead of the request origin, so it advertises
  `https://` when the API sits behind a TLS-terminating proxy.

## [0.20.0] - 2026-11-23

### Added
- Browser-backed CLI authentication (`kern auth login` / `kern login`) via
  short-lived device verification codes (`/auth/cli`, `/api/v1/auth/cli/*`):
  interactive server URL picker with connectivity probe, automatic browser
  launch + one-click web approval page, plus `--no-browser`, `--with-token`, and
  `--email`/`--password` automation modes.
- Multi-server CLI contexts (`kern context list|use|current|set-url|rm`,
  `kern auth status|switch`, global `-u`/`--url`, `-c`/`--context`, `-p`/`--project`,
  `-j`/`--json`, `KERN_URL`/`KERN_CONTEXT`), `kern open` web dashboard launcher,
  TTY-aware status colors, command typo suggestions, and expanded `runs trigger`
  (`--split`, `--split-auto`, `--runners`, `-f key=value`, `--watch`/`-w`, `--open`),
  `runs list` (`--branch`/`-b`, `--cause`, duration column), `runs remediate --dismiss`,
  and `settings` (`auto_concurrency`, `prime_workflow`, `prime_auto`) flags.
- Runtime workflow dispatch controls on project detail pages and the trigger API:
  support `each_runner` fan-out, explicit `runners` targeting, and dynamic runtime
  sharding (`split` / `split_auto`) for jobs without workflow-declared splits.
  Sharded jobs now also receive 0-based `KERN_SHARD_INDEX` and `KERN_SHARD_TOTAL`
  alongside `KERN_SHARD` and `KERN_SHARDS`.
- Exposed `auto_concurrency`, `max_transient_retries`, `disk_alert_pct`, `toolset`,
  `prime_workflow`, and `prime_auto` across the settings API and web UI.
- Expanded step diagnosis and autoheal coverage: `cache_permissions` (`EACCES`
  under `/kern/cache`) is now fixable via autoheal, plus new autohealable
  diagnoses for `stale_lock` (`.git/index.lock`), `pkg_lock` (`dpkg` interrupted),
  and `npm_cache` (`EINTEGRITY`). Run detail now displays a structured Autoheal
  Remediation card with one-click Approve & retry and Dismiss actions, plus
  single-job re-run (`Re-run job`) and `config_warnings` surfacing.
- Runs page search input and server-side failure `classification` filter, linked
  directly from Usage failure-cause rows.
- Fleet Health KPI strip, filter pills (`All`/`Online`/`Busy`/`Issues`), search,
  accurate concurrency slot display, executor/label/drift badges, and structured
  runner cards on the Runners page.

### Changed
- Full web UI visual overhaul across light (`paper`) and dark (`ink`) themes:
  rebalanced dark-mode KPI and login surfaces, eliminated topbar navigation
  clipping at 1440px, fixed `.runrow` action alignment and mobile webhook banner
  wrapping, added FleetMap label collision avoidance, collapsed shard suffixes in
  Overview legend, improved plaintext variable and top-event KPI readability, and
  route-level `React.lazy()` code splitting (reducing main bundle from 842 kB to
  246 kB).
- Improved `ClaimJob` auto-assign scheduling tiebreak: when two eligible runners
  have equal slot utilization and CPU within margin, jobs yield to the peer with
  >15% more free memory headroom.
- Resolved Dependency Dashboard (#409) safe updates: removed deprecated
  `@types/dompurify`, updated `oxfmt` to `0.79.0`, `doublestar/v4` to `v4.10.7`,
  and `klauspost/compress` to `v1.20.5`.

### Fixed
- GHA chunked cache commits (`POST .../artifactcache/caches/:id`): atomically
  read uploaded chunk metadata in a transaction before deleting the reservation
  row, preventing PostgreSQL `ON DELETE CASCADE` from wiping chunk rows prior to
  commit (`ClaimGHUpload`).
- Multi-runner fan-out (`each_runner`) and explicit `runners` targeting:
  `ClaimJob` and `UnmatchedQueuedJobs` now implicitly include each runner's own
  name in its effective label set, and `expandEachRunner` always assigns unique
  `job @ runner` keys even when a runner's stored labels omit its own name
  (preventing `jobs_run_id_key_key` unique constraint violations).

## [0.19.3] - 2026-11-22

### Fixed
- The shared `kern` buildx builder is now registered under the runner
  home (`<WorkRoot>/home/.docker`) that job containers mount at
  `/github/home`. Previously the instance lived in the agent's own
  home, so `BUILDX_BUILDER=kern` failed inside every privileged job
  with `no builder "kern" found` (observed: a real-world Release `server`
  GoReleaser docker builds). Orphaned `buildx_buildkit_kern0`
  containers from agent-home registrations are removed on recreate.
- Mirror checkout now passes `--tags --force` when fetching, matching
  `git clone` tag visibility. GoReleaser and other release tooling
  require tags to exist locally; the mirror previously fetched only the
  target ref, so release jobs failed with `git doesn't contain any
  tags` (observed: a real-world Release `server` job). Worktrees share
  mirror refs, so fetched tags are visible inside the job.

## [0.19.2] - 2026-11-22

### Fixed
- Git checkouts on native docker-executor runners: `checkoutViaMirror`
  ran git against the literal container path `/kern/cache`, which on
  hosts where the agent is not itself containerized resolved to a stale
  unrelated directory — mirrors and worktree admin dirs never reached
  the tree job containers mount, so every in-job git command failed with
  `fatal: not a git repository` (observed: a real-world Release
  prepare/server jobs, CI `dorny/paths-filter`). The agent now links
  `/kern/cache` to `<WorkRoot>/_cache` at startup; stale real
  directories are moved aside, never deleted.
- Untrusted docker jobs (per-job cache mount) now skip mirror checkout
  and take the direct-clone path — a shared `_repos` mirror can never be
  visible inside their container.
- `_repos` mirrors are exempt from the bounded-cache sweep: they back
  live job worktrees, and the idle gate cannot be trusted across agent
  restarts.


## [0.19.1] - 2026-11-22

### Fixed
- Runner disk autoheal: images pulled by steps through the docker socket
  or left by in-job `docker build` have no ledger entry and accumulated
  unbounded (observed: 254 images / ~38G on one runner at 95% disk). The
  critical tier now also runs `docker image prune -af`, idle-gated, so
  unreferenced images are reclaimed instead of only dangling layers.
- Fleet self-update convergence: the offer lease held its full 15-minute
  window even after the holder reached the target version — the lease is
  now released when a heartbeat reports the runner at/past the release,
  and runners wait up to 4 minutes for a transient busy state (claim
  long-poll, job teardown) before failing the attempt and backing off.


## [0.19.0] - 2026-11-22

### Added
- Automatic concurrency grouping for workflows that declare none: CI
  events (`pull_request*`, `push`) get a platform default group per
  (workflow, PR|branch) so a new commit supersedes the stale run
  instead of piling up — `pull_request*` cancels in-progress, `push`
  cancels on non-default branches and serializes on the default branch.
  `auto_concurrency: "off"` in project or org settings disables;
  explicit `concurrency:` always wins.

### Fixed
- Privileged jobs declaring `services:` failed every retry with
  `network kern-svc-<job> not found` — the per-job bridge was only
  created on the unprivileged path (#410).
- Root-run docker actions poisoned the shared `/kern/cache` with
  root-owned files, breaking later uid-1000 `npm ci`/`pnpm` steps; the
  runner now hands cache ownership back after each action, docker
  actions mount the job-scoped cache, and `EACCES` cache failures
  classify as `cache_permissions` instead of `missing_binary` (#411).
- CLI/diagnose polish: single `v` version prefix everywhere, jobs stamp
  runner name/version at claim time so `kern runs show`/`diagnose`
  report historical identity, successful `continue-on-error` steps no
  longer dump 8KB log tails, and undefined `secrets.*`/`vars.*`
  references warn in step setup and `kern diagnose` (#413).


## [0.18.1] - 2026-11-22

### Fixed
- Startup panic: `0037_runner_concurrency.sql` and
  `0037_webhook_delivery_org.sql` shared goose version 37 after merging
  from parallel PRs, crash-looping the API at migrate. Renumbered to
  0042; neither file was applied anywhere yet.

## [0.18.0] - 2026-11-22

### Security
- Enforced `org_id` tenant isolation across the store layer and every
  API/MCP handler. Foreign resources resolve to not-found (no existence
  oracles), run/cache/artifact/job prefix lookup is org-scoped, and grant
  scoping applies before ambiguity decisions (#368).
- Fork and pull-request trust boundaries: fork/PR runs are untrusted by
  default — interactive exec is denied, fork cache writes are isolated
  per pull request, and untrusted runs can never reach the privileged
  service-registry path (#368).
- Secrets, masking, grants and RBAC: masked token display everywhere
  (including `kern auth` output), grant-scoped tokens can no longer learn
  about out-of-grant projects, and path-safety checks block traversal in
  artifact/cache/job/run prefixes (#368).

### Added
- Streamable-HTTP MCP transport with real sessions: `initialize` mints a
  `Mcp-Session-Id`, `GET /mcp` serves the session SSE channel, `DELETE`
  closes it, and `kern_wait_run` emits `notifications/progress` for
  clients that pass `_meta.progressToken`. Stateless POST remains valid
  (#377).
- MCP tool expansion: `kern_diagnose_run`, `kern_search_logs`,
  `kern_wait_run`, `kern_sync_project`, `kern_list_artifacts`, plus ops
  surface — `kern_doctor`, `kern_predict_run`, `kern_optimize_project`,
  `kern_mint_agent_token`, remediation/deployment approvals and
  `kern_exec_job` sandboxed exec on trusted live jobs (#377).
- MCP resources and prompts for agent-native CI workflows (#377).
- `kern optimize --profile <run>`: queue-vs-exec waterfall, longest
  `needs`-DAG critical path, and `--flamegraph` speedscope JSON.
  `kern top` ships a dependency-free fleet dashboard. `kern upgrade`
  verifies sha256 against the release checksum asset. `kern init`
  bootstraps projects (#376).
- `kern testbox --with-needs` executes the transitive `needs:` DAG in
  dependency order; `-i`/`--interactive` on `kern diagnose` opens an
  alternate-screen pager. `kern runs watch` multiplexes run/job/step/log
  SSE (#376).
- `GET /runs/:id/diagnose` single-bundle endpoint feeding `kern
  diagnose`, `kern optimize --profile`, MCP diagnosis and web UI
  (#376).
- Web UI: job/step deep links (`?job=&step=`), `#L<n>` log anchors with
  group collapse and incremental `LogView`, gantt queue-wait and
  critical-path segments, bulk runner drain/undrain/delete, Command-K
  quick actions, copy-AI-diagnosis, URL-synced filters (#378).
- Runner protocol additions: `GET /runs/:id/stream` multiplexed SSE,
  runner-side `/cache/:key/prepare|commit` presigned upload pair,
  `cache/restore?direct=1` signed-download handoff, LISTEN/NOTIFY live
  log wakeups, opt-in OpenTelemetry, `/metrics` Prometheus exposition
  (#374, #369).

### Changed
- Scheduling is slot-aware: runners report concurrency, the fleet
  scheduler yields to free slots, longest-pole-first ordering, DAG
  advancement to fixpoint per call, and matrix sibling fail-fast
  cancellation preserved (#372).
- Runner speed: warm toolchain caches, bare-mirror checkouts via
  `git worktree`, persistent BuildKit builder for privileged jobs,
  parallel service image pulls, digest-pinned image skip, passwd probe
  memoization (#372).
- Cache archives default to zstd (klauspost/compress) with magic-sniffed
  restore — gzip blobs and mixed fleets keep working;
  `KERN_CACHE_CODEC=gzip` opts back (#369).
- ghcache chunked uploads are now HA-safe: sessions live in Postgres and
  chunks land as immutable per-offset blob objects, so any API replica
  serves any PATCH and commit claims the row atomically (#369).

### Fixed
- Security: fork cache-scope poisoning, unmasked tokens, grant/RBAC
  bypasses, secret path traversal (#368).
- Workflow engine: orchestrator run/job races, condition-gating holes,
  GHA expression semantics, matrix, reusable-workflow secrets, cron
  `dow=7`, YAML decoding edge cases (#371).
- Runner reliability: live-exec deadlock/truncation, port-forward
  half-close, service registry credentials, zombie containers,
  cancellation/watchdog races, log-loss ordering and chunking (#370).
- Healing: disk/memory GC bugs, reactive mid-run remediation,
  rolling self-update, flaky quarantine, service health recovery
  (#373).
- Performance: hot-path indexes, N+1 collapse, per-request decrypt
  storm, sync webhooks, invalid Prometheus races, hot polling (#374).
- CLI: global flag stripping, 60s timeout kills, log truncation,
  testbox host-container reaping, short-ID traps, `--json`/NDJSON,
  completions and OpenAPI/SKILL parity (#375).
- Web: broken rerun/undrain controls, log truncation, SSE freeze, the
  150-request detail fan-out (replaced by `GET /runs/jobs` batch),
  Command-K semantics, placeholder and legend correctness (#378).
- Cache: cross-scope poisoning, fork host-cache RCE, blob OOMs, mutex
  stalls, symlink preservation, unique blob refs (#369).

## [0.17.0] - 2026-11-21

### Added
- Security scanning dogfoods on every push/PR via
  `.github/workflows/security.yml`: Trivy filesystem scan (vuln +
  misconfig + secret, HIGH/CRITICAL gate), OSV-Scanner dependency CVEs,
  Gitleaks working-tree and git-history secret scans, and a CycloneDX
  SBOM uploaded as a run artifact. A weekly cron rescan surfaces newly
  published CVEs without a code change.
- `kern doctor` warns when a runner's version trails the fleet's newest
  comparable release — a stuck self-update used to surface only as
  unexplained behavioural drift.
- `KERN_RUNNER_PSI_GATE` — optional cgroup-v2 PSI overload gate for Linux
  runners. When set, claiming pauses while the worst PSI `some avg10`
  across cpu/memory/io exceeds the threshold, replacing the loadavg gate.
  PSI is hierarchical per-cgroup, so an LXC runner measures its own
  container instead of the hypervisor host's loadavg — a saturated
  neighbour no longer pauses healthy runners fleet-wide. Unreadable PSI
  falls back to the loadavg gate; `0` keeps existing behaviour.
- Curated install plans for the security scanners `trivy`, `osv-scanner`
  and `gitleaks` — pinned releases with per-arch sha256 digests across
  Linux, Windows and macOS, matching the `gh`/`minisign` self-heal
  contract. Declare them in the org `toolset` setting and host executors
  keep every runner scanner-equipped; `trivy` reports unsupported on
  Windows ARM64 because upstream ships no such asset.

### Fixed
- Prepare-phase git clone/fetch transport deaths (`RPC failed`,
  `Could not resolve host`, `remote end hung up`) now classify as
  transient and auto-requeue under `max_transient_retries` instead of
  failing the job outright. Auth failures still classify `prepare`.
- Host toolset drift can now clear. `missingToolsReport` returned a
  pointer to a nil slice once a sweep came back clean, which marshals to
  JSON `null`; the server reads `null` as "no report" and keeps the
  stored list, so healed drift stayed recorded forever. Empty reports
  now serialize as `[]`.
- Host toolset self-heal now covers macOS executors. The curated `gh`
  and `minisign` install plans only had Linux and Windows branches, so a
  Darwin host reported permanent drift it could never heal (`gh` installs
  from the pinned macOS zip for amd64/arm64 into a writable PATH dir;
  `minisign` has no pinned Intel macOS binary upstream, so it installs
  via Homebrew when present and reports the gap otherwise).
- `npm config get cache` no longer fails inside jobs on host executors.
  npm redacts UUID-looking values and refuses to print them; the per-job
  work root is a UUID, so a HOME-derived cache path made
  `actions/setup-node`'s `cache: npm` lookup exit 1 (seen on the macOS
  runner). `npm_config_cache` now points at the shared uuid-free
  `_cache/npm` dir, which also warms the npm cache across jobs.

## [0.16.0] - 2026-11-19

### Added
- API tokens take optional `projects` and `labels` grants. A project list
  limits the token to those slugs (other projects, secrets, runners and
  MCP return 403; run ids outside the grant look like a 404). A label
  list is a runner pool: dispatch and rerun refuse a job whose `runs-on`
  is not a subset of the list. Empty lists stay org-wide. A scoped token
  cannot mint a wider token or revoke any token but itself.
  `kern token create --projects S --labels pool-a` and
  `kern artifacts delete <id>`. (#356)
- Per-token job concurrency caps for shared-pool tenants.
  `kern token create --concurrency N` (or `max_concurrent` on
  `POST /auth/tokens`) limits how many in-progress jobs that token's
  dispatches may hold fleet-wide; the claim query queues the excess
  behind the token's own running work instead of letting one tenant
  flood the pool. `0` stays uncapped, sessions/webhooks/cron are never
  token-capped, and a capped token cannot mint a higher or unlimited
  cap. Runs record their dispatching token in
  `workflow_runs.dispatch_token_id`. (#356)
- `actions/upload-artifact` honours `retention-days` (clamped to
  1–365, default 90), forwarded as `?retention_days=` on the upload.
  Re-uploading an existing name refreshes its expiry. (#356)

### Fixed
- A runner that loses its job lease (control plane requeued it, or
  renewals fail for longer than the lease window) now kills the local
  job instead of leaving the container to write. Disk-budget samples
  give `du` eight seconds and do not fall through to a full tree walk
  on timeout. `docker stats` samples use the same bound.
- The disk sweep removes containers a job started whose labels still
  name a `/github/workspaces/<job>` that is gone. Compose test stacks
  are not named `kern-*`, so the old sweep left them running.

## [0.15.1] - 2026-11-17

### Fixed
- Windows host-executor toolset heal: curated `gh`/`minisign` install
  plans branch on `uname -s` and pull the pinned win64/win-arm64
  archives into `KERN_TOOL_BIN` — the first writable, non-system,
  absolute PATH directory — instead of hardcoding Linux tarballs and
  `/usr/local/bin`, which do not exist under Git Bash. Uncurated tools
  no longer attempt the Linux-only apt/apk fallback on Windows; they
  stay in `missing_tools` with a named warning, and identical
  still-missing sets back off for 30 minutes instead of re-downloading
  every sweep. (#353)

### Changed
- Dependency bumps: go module group — pgx 5.13.0, minio-go 7.4.1,
  goose 3.30.1, x/crypto 0.59.0, x/term 0.48.0 (#351); apps/web npm
  group — lucide-react 1.73.0, marked 18.2.0, vite 8.3.8,
  @vitejs/plugin-react 6.3.0, oxlint 1.93.0, oxfmt 0.78.0 (#352).

## [0.15.0] - 2026-11-17

### Added
- Per-project job concurrency quota: `max_concurrent_jobs` caps how many
  runner slots one project may hold fleet-wide, enforced atomically
  inside `ClaimJob`'s claim CTE — one repo's CI burst can no longer
  starve the queue. `0` (default) is uncapped. Exposed via project
  settings API, `kern settings set max_concurrent_jobs <n> --project S`,
  openapi, and a Job concurrency field on the project page; capped jobs
  surface `project concurrency cap reached` in QueueReason. (#348)

### Fixed
- Docs: compatibility ledger corrected — explicit reusable-workflow
  caller `secrets:` maps already ship via `callSecretsMap`; only caller
  `strategy`/`concurrency` remain diagnostic. (#348)

## [0.14.0] - 2026-11-17

### Added
- Self-healing job environments: curated install plans for `gh` and
  `minisign` (release tarballs, arch resolved in-shell) replace the
  doomed `apt-get install gh`; `tauri-driver`/`pnpm` report named
  toolchain hints. New diagnosis kinds `build_killed` (transient,
  auto-requeues), `stale_lock` and `pnpm_store` (fixable). Org setting
  `toolset` rides heartbeats so host executors report
  `runner.toolset_drift` audits; `self_heal=auto` installs through the
  same curated plans. `kern runners`/`kern doctor` surface drift.
  `deployments/install-runners.sh` derives `lxc-<CT>` labels instead of
  hardcoding `lxc-901`; `ci-cleanup.sh` sweeps stale ployz-build dirs
  and verifies the pnpm store. (#345, closes #344)
- System-wide web colour grammar: `catColor()` pinned hues for events
  and environments, `jobTint()` ties job/workflow names to their
  fingerprint segment colour, `projectColor()` applies everywhere a
  project slug renders including the usage donut. Applied across runs,
  overview, run detail, gantt, queue, fleet map, public run, projects,
  deliveries, environments, cache, artifacts, secrets and usage. (#341)

## [0.13.0] - 2026-11-12

### Added
- Live per-job check progress: a running job's check title reads
  `name: step X/Y` and the summary narrates the current step, queue wait,
  and a median-history ETA — refreshed at every step boundary. Check
  `started_at`/`completed_at` no longer reset on mid-run updates. (#331)
- Public run JSON progress: `GET /api/v1/public/runs/:id` (org
  `public_ci`) now returns `current_step`, `step_number`, `step_count`,
  `queue_wait_seconds`, `eta_seconds` per job — the session-free surface
  for agents and API consumers. (#331)
- Median-history ETA: `StepMedians` prices each step at p50 wall-clock
  over the workflow's last 90 days; steps without history fall back to
  the job-local median. (#335)
- Release fast path: tag pushes and `release` events seed jobs with
  priority 10 unless the workflow sets one; reruns stay boosted. (#334)
- `KERN_SCALER_WATCH`: vm-scaler ticks in-process every N seconds instead
  of once per timer pass, waking scaled-to-zero hosts near queue time;
  `deployments/kern-scaler.service.example` ships a matching unit, and
  `KERN_VM_START_COOLDOWN` bounds start re-fires during boot. (#334)
- Disk reclaimer hardening: the work-root sampler tightens to 5s past
  70% of budget; an unset `KERN_JOB_DISK` falls back to half the free
  filesystem at job start; host executors get the same sampler as
  containers; `go-build*`/`pip-*`/`cargo-*` join the stale-temp sweeps;
  BuildKit prune keeps the newest cache up to `KERN_BUILDX_KEEP`
  (default 20 GiB) instead of wiping it. (#333)

### Fixed
- `disk_full` and `disk_quota` are transient-retry kinds: the job
  requeues within `max_transient_retries`, warns and audits
  `runner.disk_requeue`, and claim anti-affinity lands the retry on a
  different runner while an eligible peer is online. (#332)

## [0.12.0] - 2026-11-12

### Added
- Check-run `output.text`: failed and timed-out job/run checks now carry a
  masked markdown excerpt — failing step name, exit code, diagnosis, and a
  4 KiB log tail (capped at 8000 chars, inside GitHub's output limits) — so
  a failed lane can be diagnosed without opening the console. (#324)
- `check_run.rerequested` and `check_suite.rerequested` webhook support:
  GitHub's Re-run button now resets the matching KERN jobs through the
  existing rerun machinery — a per-job check reruns that lane plus its
  dependents, a run or suite rerequest resets everything that did not
  succeed. (#323)
- Warn-tier idle reclaim: under non-critical disk pressure with no job in
  flight the runner now also sweeps aged `/tmp` scratch (72h) and tightens
  the persistent cache to a 3/4 floor — previously only the critical tier
  escalated past `docker prune`.
- `kern doctor` fleet advisories: runners below the recommended minimums
  (40 GiB disk total, 10 GiB free, 4 GiB RAM) report a warn with the
  recommended size, so undersized hosts are caught before claim gates flap.
- GitHub App manifest now requests `actions: write` so trusted workflows
  can dispatch follow-up runs (`gh workflow run`) with the per-run
  GITHUB_TOKEN (#322). Apps installed before this grant must accept the
  permission update in their GitHub settings.
- Failure diagnosis recognises "Resource not accessible by integration"
  and names the missing GitHub App scope as the fix, and a missing `gh`
  binary points at the kern baseline image instead of an apt install that
  cannot succeed.

### Changed
- Overview `Live now` renders compact rows instead of one large card per
  run: each row is a single fingerprint bar where every job is a segment
  on the run's clock, tinted by stage hue (lint/build/web) with running
  blue, failure red, and queued hatched — a matrix run no longer stacks a
  lane per job into a wall of cards. The overview is ~44% shorter on a
  busy fleet, and nine live runs fit in one viewport.
- Recent-runs rows gain the same slim fingerprint strip in their
  previously empty rail slot, so every row reads as a pipeline at a
  glance.

### Fixed
- `ACTIONS_RUNTIME_TOKEN` is now a real HS256 JWT carrying `ac`/`exp`/`nbf`
  claims, which buildx's `type=gha` cache backend requires before it will
  call `ACTIONS_CACHE_URL` — docker lanes using `cache-from: type=gha`
  failed in seconds with "token contains an invalid number of segments".
  Legacy `kc1` tokens minted before the switch still validate so running
  jobs keep cache access. (#321)
- Overview at phone widths: commit-graph lanes no longer consume a
  quarter of the viewport under 760px, the fifth KPI cell spans the grid
  instead of orphaning, and activity-map cells are capped so the map
  stops ballooning on small screens.
- Run detail's job-picker chips now wrap instead of pushing the page
  ~220px past the viewport edge on narrow screens; `main` clips
  horizontal overflow defensively.
- Vite dev proxy sets `changeOrigin`, so `KERN_API_ORIGIN` can point at a
  remote/tunnel origin that rejects a `localhost` Host header.
- Phone-width pass on remaining pages: page-header and card-header action
  rows now wrap under the title below 640px instead of clipping off the
  right edge (Projects, Secrets, Environments, Settings). Project detail
  fields go single-column on phones, mono KV values break long URLs, and
  the runners self-heal row wraps instead of crushing its label.
- Login art panel in dark mode: the connector illustration now uses theme
  variables instead of hardcoded white, so it renders dark-on-light when
  the panel inverts — previously an invisible white-on-white logo.

## [0.11.0] - 2026-11-11

### Added
- Host-load-aware scheduling: among equally job-loaded peers a runner now
  yields the claim to a runner whose heartbeat `cpu_percent` is at least
  15 points lower, so saturated hosts lose placement ties to cooler ones.
  Peers that cannot take the job — claim-gate-paused runners, host
  executors on fork/pull_request trust, non-docker runners while a
  `kern-docker` peer exists — no longer suppress claims they could never
  take. (#318, #310)
- Cross-platform host metrics: heartbeat `cpu_percent`/`mem_used_bytes`
  probes now populate on Windows (GetSystemTimes/GlobalMemoryStatusEx)
  and macOS (sysctl `kern.cp_time`/`vm.loadavg` + `vm_stat`), not just
  Linux `/proc`. The disk and memory claim gates therefore work on
  Windows and macOS hosts; the loadavg gate works on Linux and macOS
  (no Windows equivalent). (#318)
- `KERN_JOB_CONTAINER_ID`/`KERN_JOB_CONTAINER` expose the job container's
  id and name to steps for `docker inspect`/`exec` in DinD fixtures.
  (#317, #315)

### Fixed
- Orphan sweeps silently removed nothing: `docker ps -aq --format ...`
  makes the CLI ignore `--format` and print bare ids, so name parsing
  always failed — `kern-svc-*`/`kern-job-*`/`kern-egro-*` containers
  leaked indefinitely. Sweeps now use `docker ps -a --format` (no `-q`)
  and run before service port acquisition with one retry after a
  port-bind failure. (#317, #308)
- Infra-classified prepare failures (port allocation, network setup,
  `signal: killed`, OOM kills) now match transient signatures and
  requeue instead of failing the run. (#317, #309)
- Self-heal `java` remediation installs a real JDK per distro
  (`default-jdk-headless`, `openjdk21`, `java-21-openjdk-headless`)
  instead of the bare `java` package name. (#317, #313)
- Disk claim gate gains hysteresis: claims resume only after free space
  recovers to threshold + 3 points, ending boundary flapping on shared
  hosts. (#317, #311, #312)
- Trusted host-network job containers cannot `docker network connect` —
  documented in `docs/runner-contract.md` with the loopback-port
  workaround for DinD fixtures. (#317, #316)
- Host-executor `$GITHUB_ENV` propagation covered by an end-to-end test.
  (#317, #314)

## [0.10.0] - 2026-11-11

### Added
- Host-executor services: trusted `host` jobs with a working docker
  daemon on the machine (`kern-docker` label) now run declared
  `services:` natively — per-job bridge, declared `ports:` published on
  `127.0.0.1`, sibling services resolving by name. Port-less services
  stay DNS-reachable from sibling services only; no daemon logs an
  explicit skip instead of silently ignoring. (#304)
- Runner labels sync on every heartbeat, so token-mode runners that
  never re-register pick up their configured-name label and
  `each_runner`/`runs-on: <name>` pinning works for the whole fleet.
  (#303)

### Fixed
- Agent panic on failed action pre-resolution: `preFailed` was written
  on every resolution error path but never initialised — a transient
  action fetch failure panicked the entire agent mid-job and killed
  in-flight step processes (the intermittent Windows-runner
  `assignment to entry in nil map` crashes). (#305)
- `overLoaded()` warned on every heartbeat under sustained load; the
  gate now latches and logs transitions like the disk/memory gates.
  (#303)
- Daemon-death classification no longer reports `daemon_gone` on hosts
  with no docker binary at all — a job's own docker-client error stays
  user error when the host never promised a daemon. (#303)

## [0.9.0] - 2026-11-11

### Added
- Prime runs: `each_runner` on trigger bodies (`kern runs trigger
  --each-runner`) fans every job into one pinned copy per online runner,
  and project settings `prime_workflow` + `prime_auto=on` fire a warm-up
  run automatically when a new runner registers — cache/toolchain priming
  for cold hosts through the normal compile→claim→sandbox pipeline, no
  YAML extensions. Runners now advertise their configured name as a
  label, so `runs-on: <runner-name>` pins a host. (#293)
- Per-job container telemetry: peak cpu/memory/disk collected into
  `jobs.metrics` during docker jobs now surfaces on `kern runs show` and
  the web run detail. (#294)
- Fork-tier egress accounting: the job egress proxy's `NetIO` is sampled
  alongside container stats into `jobs.metrics.egress_bytes`, and the
  runners list shows a 24h-per-runner total. (#295)
- `kern doctor` lints the fleet: risky runner `env` overrides
  (`PATH`/`DOCKER_HOST`/proxy vars that leak into every job), project
  workflow health and diagnostics, and recent `missing_binary` runs —
  the empty-toolcache symptom class. (#296)
- Job/step profiling: `runs show` and the run detail show job duration
  and queue wait (`queued_at`→`started_at`), plus per-step durations in
  the CLI. (#297)
- Live claim-gate observability: runners report their engaged claim
  gates (`disk`, `memory`, `overload`) on every heartbeat into
  `runners.claims_paused` (migration 0033). Queued-job diagnostics now
  distinguish "matching runner(s) paused by claim gate" from "no online
  runner matches", split auto-capacity excludes paused runners, the web
  runner list renders `paused (<reasons>)`, and `kern doctor` warns.
  (#298)
- `daemon_gone` failure class: a dead docker daemon mid-step is
  diagnosed by signature plus a lazy `docker version` probe — infra when
  the daemon is gone, user error when a job's own docker client has no
  socket. The kind joins the transient set, so the job auto-requeues
  onto a healthy runner; the prepare-phase form is covered too. (#300)

### Fixed
- Idle-gated toolcache sweep removes markerless and empty
  `_toolcache/<tool>/<ver>` installs that previously counted as
  installed after interrupted fetches or partial GC (#286). The
  `<ver>`+`.complete` eviction unit stays atomic. (#291)
- Triggering a `disabled: true` workflow now returns HTTP 409
  `workflow_disabled` instead of a generic 500 (#289). (#292)
- The persistent cargo cache evicts in per-crate / per-repo units —
  `registry/src`, `git/{db,checkouts}`, and file-level `cache`/`index`
  entries — instead of dropping the whole registry tree as one unit at
  the cache cap. (#299)

### Changed
- `KERN_CACHE_MAX_BYTES` default raised 1 GiB → 10 GiB, matching
  GitHub's own per-entry cache ceiling — the old cap rejected real
  rust-cache saves (~1.4 GB) with `cache_too_large` (#290). The env var
  still lowers it for small deployments. (#301)

## [0.8.3] - 2026-11-11

### Fixed
- Job containers keep the job image's own `PATH` tail when prepending the
  provisioned node bin dir, instead of replacing it with a fixed base list —
  the v0.8.2 prepend broke toolchain images (`golang:1.27` jobs failed with
  `go: command not found`). The image's `Config.Env` `PATH` is probed at
  container create; host executors stop overriding `PATH` at all.
- Provisioned node runtimes now run `corepack enable` at install time, so
  `yarn`/`yarnpkg`/`pnpm`/`pnpx` shims exist in `_node` on every runner.
  setup-node's `yarn --version` probe previously only passed where a stale
  enable had left shims in the writable toolcache. Existing provisions
  self-heal on next job via a shim probe.
- The GitHub cache-service commit path no longer fails `500`: the pending
  upload's temp file was opened `O_WRONLY` but read at commit, so every
  cache save errored `bad file descriptor` (warn-only — restores masked it).

## [0.8.2] - 2026-11-11

### Fixed
- Job containers now prepend the provisioned node20 bin dir to `PATH`, so
  JavaScript actions can resolve `yarn`, `yarnpkg`, and `corepack`. This fixes
  `setup-node@v4` failing `yarn --version` when `cache: yarn` sees a lockfile;
  run steps already received the same path through `GITHUB_PATH`.

## [0.8.1] - 2026-11-10

### Added
- `jobs.<id>.resources` workflow key (KERN extension): `{memory, cpus,
  disk}` folds into the `KERN_JOB_*` env the executor already honours —
  cgroup memory/CPU limits and the work-root disk budget. Explicit env
  values win; trusted tiers only. GitHub ignores the key.

### Fixed
- Runner `version` and work-root disk capacity now ride every heartbeat
  instead of staying at their register-time values. A token-mode runner
  (one that authenticates with a runner token and never re-registers)
  reported its enroll-time version forever, so the control plane kept
  offering the same self-update every hold window — a download/swap/re-exec
  loop that never converged.
- The runner skips a self-update offer that names the version it is already
  running, so a stale `runners.version` can no longer re-install the same
  binary in a loop.
- Binary self-update no longer leaks its `kern-update-*` staging directory:
  `syscall.Exec`/`os.Exit` relaunch skips deferred cleanup, so the dir is
  removed before relaunching. On hosts with a small `/tmp` (tmpfs) the leak
  filled the filesystem until the update download itself ran out of space.

## [0.8.0] - 2026-11-10

### Added
- First-class failure classification: `jobs.classification` rolls the first
  failed step's diagnosis kind up to the job (prepare-phase failures that
  never reached a step get a class derived from the job error —
  `disk_full`, `network`, `timeout`, `infra`, `prepare`; lease-reaper and
  timeout watchdogs classify `infra`/`timeout`). Exposed on `/runs` items
  (run-level rollup of the first classified job), run detail, `kern runs
  list --json`, and `kern_jobs_finished_total{conclusion,classification}`.
- Env/secret audit trail: the runner writes a `KERN: env:` line into the
  first step's log at job start listing every materialized env var, secret,
  and var NAME — never a value — so missing or stale env is a 30-second
  diagnosis instead of a guess. Untrusted runs simply show no secrets.
- Maven mirror insecure-protocol opt-in: the seeded Gradle init script now
  sets `allowInsecureProtocol` when `KERN_MAVEN_MIRROR` is plain http, so a
  LAN pull-through cache no longer fails plugin resolution with "Using
  insecure protocols with repositories, without explicit opt-in, is
  unsupported". https mirrors are unaffected.

### Changed
- Web dashboard mobile + touch polish: horizontally scrollable run/artifact
  tables, always-visible row actions on touch devices, tighter gutters.
- Toolchain pins moved to Go 1.27 across `go.mod`, the KERN CI container,
  `release.yml` setup-go and both build-stage Dockerfiles.
- Release web stage builds on `node:26-alpine` (was 22).
- Baseline job image rebased to `ubuntu:26.04` with the matching package set
  (`libicu78`, `libvpx12`, `libx264-165`); the published tag is now
  `ghcr.io/dvorinka/kern-ubuntu:26.04`. Fleets pinned to `:24.04` keep the
  frozen 24.04 image — upgrading is an operator `.env` change.
- Dependency bumps: actions/upload-artifact v7, actions/download-artifact
  v8, docker/login-action v4, docker/setup-buildx-action v4,
  softprops/action-gh-release v3, apps/web npm group (tailwind 4.3.5,
  react-query 5.107, lucide 1.70, vite 8.3.6, oxlint 1.92, oxfmt 0.77),
  golang.org/x/sys 0.50.0.

## [0.7.9] - 2026-11-10

### Added
- Fleet Maven Central mirror: the runner seeds
  `<work-root>/_cache/gradle/init.d/kern-mirror.init.gradle` and sets
  `GRADLE_USER_HOME` to the shared cache, so every job image resolves
  dependencies through the Google pull-through mirror first (declared
  repositories kept as fallback; `FAIL_ON_PROJECT_REPOS` projects get the
  mirror via `dependencyResolutionManagement` only). `KERN_MAVEN_MIRROR`
  overrides the URL — a LAN pull-through cache slots in with no code change.
  Side effect: Gradle dependencies/wrappers/build-cache persist across jobs.
- Transient-failure auto-retry: a failed job whose failed steps are all
  `network`/`oom` class (or whose prepare-phase error matches the same
  transient signatures) is requeued automatically, bounded by the new
  `max_transient_retries` org/project setting (default 1, 0 disables,
  `inherit` at project level). Script/test/lint failures never retry.
- Diagnosis taxonomy: Gradle daemon disappearance,
  `DaemonDisappearedException`, `OutOfMemoryError`, and `signal: killed`
  classify as `oom` with the job's `KERN_JOB_MEMORY` ceiling in the message;
  registry 429/5xx, connection resets and socket timeouts classify as
  `network` instead of `script_failure`.

- Persistent Rust + global npm caches: `CARGO_HOME` points at
  `_cache/cargo` (registry/git db survives jobs — the Tauri release legs
  re-downloaded gigabytes of crates cold every run) and `NPM_CONFIG_PREFIX`
  at a writable per-job dir so `npm i -g` inside actions (tauri-action)
  stops failing on the image's root-owned prefix.
- Per-job resource hints: trusted workflows may set `KERN_JOB_MEMORY`,
  `KERN_JOB_CPUS` and `KERN_JOB_DISK` in job env to override the runner's
  container ceilings; untrusted runs keep defaults. `KERN_JOB_DISK` (also
  runner-side, e.g. `30g`) arms a work-root sampler that aborts the job
  with a `disk_quota` diagnosis instead of letting it die on ENOSPC.
- No-output watchdog: a step silent for `KERN_STEP_SILENCE_TIMEOUT`
  (default 600s) gets a `ps`/`jstack` dump into its log; at twice the
  interval it is killed and classified `hang` — distinct from wall-clock
  `step_timeout` and diagnosable instead of opaque.

- Per-workflow disable switch: `PATCH /projects/:project/workflows/:id`
  `{disabled}` (project page gets Disable/Enable buttons) gates every run
  path — webhook deliveries report the workflow as skipped, schedules stop
  minting, dispatch and rerun refuse. Sync preserves the flag, so a disable
  survives re-syncs; useful for keeping GitHub-Actions-owned pipelines
  (e.g. `release.yml`) from double-firing on KERN.

### Fixed
- `$GITHUB_ENV` parity: values a step appends to `GITHUB_ENV` now join the
  `env` expression context, so `${{ env.X }}` in a later step's `env:` or
  `run:` resolves the exported value like GitHub does. A step's own `env:`
  map is also part of the context for its expressions and run body.
- Disk reclaim under load: `maybePruneDisk` ran nothing while jobs were
  active, so pressure only ever grew during builds. Docker prunes
  (stopped containers, dangling images, unused networks, build cache) now
  run under load — running resources count as in-use and are skipped —
  while ledger-image/workspace/cache sweeps stay idle-gated.

## [0.7.8] - 2026-11-09

### Added
- Host-runner self-update: binary-installed runners replace their own
  executable when the signed update manifest advertises a newer release
  (`KERN_RUNNER_UPDATE=1`), including Windows builds — the release matrix
  now ships `kern.exe`.
- Per-runtime Node provisioning for JavaScript actions: `node24` actions
  run on Node v24.22.2 instead of the single v20.18.1 pin; `node12`/`node16`
  keep the v20 fallback. Distributions are fetched lazily per release under
  `<work-root>/_node/<release>` with `SHASUMS256.txt` verification.
- `GET /projects/:project/workflows` returns each workflow's latest-version
  compile `diagnostics`; the secrets page surfaces a persistent `ghcr-token`
  card with remediation steps while the warning exists and `GHCR_TOKEN` is
  absent.

### Fixed
- GHCR authentication guidance end to end: workflow lint warns when a
  registry login uses the GitHub token (`ghcr-token` diagnostic), run
  diagnosis reports the `ghs_*` installation-token denial, and
  `docs/porting.md` documents the `GHCR_TOKEN` convention — GitHub App
  tokens cannot push to GHCR regardless of granted scopes.
- `kern.yml` no longer sets `jobs.<id>.priority` — a KERN-only key that
  GitHub Actions rejects during workflow validation, which produced 0s
  `jobs:[]` failures on push and tag events while PR runs passed.

### Removed
- `.github/workflows/ci.yml` — duplicate of the KERN CI lanes; KERN CI
  covers go/web/docs fleet-side.

## [0.7.7] - 2026-11-09

### Added
- `GITHUB_REF_NAME`, `GITHUB_REF_TYPE`, `GITHUB_HEAD_REF`, `GITHUB_BASE_REF`
  (PR runs), `GITHUB_RUN_ATTEMPT`, `GITHUB_REPOSITORY_OWNER`,
  `GITHUB_GRAPHQL_URL` and `GITHUB_TRIGGERING_ACTOR` now reach the step
  environment — previously they existed only in the `github.*` expression
  context, so `echo "version=${GITHUB_REF_NAME#v}" >> $GITHUB_OUTPUT`
  wrote an empty output and `steps.<id>.outputs` resolved empty (kern#247).
- Homebrew distribution: `brew install dvorinka/tap/kern` installs the CLI
  with shell completions; the release workflow bumps the tap formula on
  every tag.
- `/webhooks/deliveries` accepts `status`/`event` filters and returns
  whole-table `total`, `counts` and `events`; `/artifacts` and `/cache`
  return a `stats` aggregate; `/runs` `counts` adds `success`,
  `completed` and `median_seconds`.

### Fixed
- Dashboard pages no longer derive stats from bounded list windows:
  overview "runs today" counted only the newest 100 runs, project cards
  and project health read a global `/runs?limit=200` window, and the
  deliveries/artifacts/cache KPIs counted only the fetched page. All now
  read server-side aggregates.
- `docs` CI job runs docsync from its release binary — its module needs
  go >= 1.27.1 while the project pins 1.26 and the fleet pins
  `GOTOOLCHAIN=local`.
- `kern-ubuntu` parity image now ships Playwright's full Ubuntu 24.04
  dependency set (chromium, firefox, webkit + tools/fonts) and the
  tauri release-lane packages (`libwebkit2gtk-4.1-dev`, `libgtk-3-dev`,
  `libayatana-appindicator3-dev`, `librsvg2-dev`, `patchelf`,
  `desktop-file-utils`, `minisign`, `qemu-user`, `shellcheck`,
  `libev-dev`), so `playwright install --with-deps` and the per-job
  `sudo apt-get install` steps resolve to no-ops instead of reinstalling
  every run. Untrusted lanes could not satisfy these at all (read-only
  rootfs, no privilege escalation); the libs must live in the image.
- Per-job GitHub check runs: every job now posts its own
  `kern/<workflow> / <job>` check (queued on claim-gate, in_progress on
  claim, completed on finish), so a pull request shows per-job status
  instead of only the run-level aggregate. A terminal sweep on run
  completion lands final checks for jobs that never reported mid-run —
  fail-fast sibling cancels, run cancels, and pre-seed skips.
- `KERN_ACTIONS_PRESEED` warms the persistent `_actions` cache at runner
  startup and hourly, so a cold runner's first jobs do not fetch common
  actions mid-step. Unset seeds a built-in fleet set (setup-*, docker,
  release lanes); a comma-separated `owner/repo@ref` list replaces it;
  `off` disables.
- Audit coverage for runner registration (`runner.register`, actorless
  like `runner.enroll`), API-token deletion (`token.delete`), and the
  MCP `kern_set_runner_drain` path; `runner.drain` events now carry the
  direction (`draining=true|false`) so undrain is distinguishable.
- Global log search: `GET /logs/search?q=` greps step-log blobs
  server-side, newest runs first, bounded by candidate count, bytes
  scanned, deadline and hit cap. `kern logs --search <q>` prints hits as
  `run# job step n:line`; `--project`, `--limit`, and an optional run-id
  positional narrow the scan.
- Per-job resource metrics: the runner samples `docker stats` every 15s
  while a job container runs and reports peak CPU% and memory on
  `jobs.metrics` (migration 0029) via the finish payload. Host executors
  leave the field empty.
- Live-job exec channel + `kern ssh` (#132, #133):
  `POST /jobs/:id/exec` queues a command against an in_progress job; the
  leasing runner picks it up on heartbeat and runs it inside the job
  container (`docker exec -i`), streaming output to a session blob
  (migration 0030). `kern ssh <job-id|run-id> [--job KEY] [-c CMD]` opens a
  line-mode shell when `-c` is absent; stdin streams both directions.
  Admin role + trusted runs only — fork/pull_request jobs are refused, and
  host executors have no container to enter. PTY framing is deliberately
  out of scope; full-screen programs will not render.
- `kern testbox [workflow] [--job KEY] [--dir DIR] [--env-file F]` (#143):
  runs one workflow job locally through the real docker executor — bundle
  the working tree, execute inside an in-process shim of the runner API
  (logs to stdout, artifacts to `.kern-testbox/artifacts`, caches always
- `docs/retention.md` + `docs/airgap.md` (#142): operator pages for every
  retention env var (log/cache/webhook/audit/notify TTLs, runner image and
  cache budgets) and a sealed-network install path — mirrored ghcr images,
  `_actions`/`_node` cache preseed, `KERN_ACTIONS_GIT_BASE`, self-update off.
  miss). No control plane, no push; exit code follows the job conclusion.
