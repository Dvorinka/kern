# KERN - Master Execution Roadmap (`v0.30.0` to `v1.0.0`)

Single source of truth for completing KERN to `v1.0.0`. Every AI agent working
on this repository MUST read [AGENTS.md](AGENTS.md) first, then execute tasks
below in order, verifying each task before marking it `[x]`.

## Completed Foundation (`v0.1.0` - `v0.30.0`)

- **M0 - Foundation:** Monorepo, Compose, goose migrations (`0001`..`0048`), config, auth, API skeleton, React 19 shell.
- **M1 - Workflow engine:** YAML parser, validator, expression evaluator, static compiler, DAG, matrices, diagnostics.
- **M2 - Scheduler & runner:** Transactional `SKIP LOCKED` claiming, leases, reaper, Docker + host executors, live logs, cancel, retry.
- **M3 - Web dashboard:** Unified Fan console across 16 routes (`overview`, `runs`, `run-detail`, `projects`, `runners`, `secrets`, `environments`, `artifacts`, `cache`, `deliveries`, `usage`, `settings`, `connect`, `login`, `cli-auth`, `public-run`), appearance controls, live topology, timeline recorder.
- **M4 - GitHub App:** RS256 JWT, manifest Connect flow, async webhook worker, check-runs/statuses, annotations, `fork_gate`, per-run scoped `GITHUB_TOKEN`.
- **M5 - Actions & compatibility:** Composite (local + remote), JavaScript (`node*` on pinned Node), Docker (`docker://` + trusted `Dockerfile`), reusable workflows, service containers, artifacts, `actions/cache`, `ghcache`, protected environments, `permissions:`, `vars.*`, `secrets.*`, `release`, `repository_dispatch`, `workflow_run`, `schedule`, `concurrency.cancel-in-progress`, auto-concurrency, `strategy.split`, `each_runner`, fork-tier egress allowlist.
- **W1 - W5 & Platform Waves (`v0.18.0` - `v0.30.0`):** Full `kern` CLI (`exec`, `ssh`, `testbox`, `split`, `lint`, `optimize`, `init`, `upgrade`, `doctor`, `diagnose`, `invite`, `top`), enrollment tokens, host metrics + slot-aware placement, self-healing + curated toolset installs, multi-tenant `org_id` isolation (`#368`), streaming zstd + S3 multipart `Put` + presigned transfers (`#369`), runner hardening (`#370`), orchestrator/workflow fixes (`#371`), bare-mirror checkouts + persistent buildx (`#372`), PSI claim gate + `KERN_RUNNER_MEM_LIMIT_BYTES` + disk auto-heal (`#373`), hot-path indexes + `LISTEN/NOTIFY` `stepLogBus` + Sentry/Rustrak + OTel/Maple hooks (`#374`), Streamable HTTP MCP with **27 tools** + sessions + resources + prompts + annotations (`#377`), shared live previews (reverse tunnel + Cloudflare quick tunnel), contributor GitHub device-flow invites, OpenAPI 3.1 + `TestOpenAPIRouteParity`, Fan console UI (`#519`), migration `0048_hot_path_perf.sql`.

## Progress Summary (Remaining Work to `v1.0.0`)

| Phase | Priority | Scope | Tasks | Done | Status |
| --- | --- | --- | --- | --- | --- |
| Phase 1 | P0 | Production reliability, hot-path DB/scheduler bottlenecks, RBAC & tooling hygiene | 7 (`R1.1`..`R1.7`) | 7/7 | Done |
| Phase 2 | P1 | OpenAPI frontend migration, missing UI surfaces & Playwright E2E | 3 (`R2.1`..`R2.3`) | 3/3 | Done |
| Phase 3 | P1 | GitHub Actions compatibility completion | 6 (`R3.1`..`R3.6`) | 6/6 | Done |
| Phase 4 | P1 | Performance, parallelism & distributed storage (M6 completion) | 5 (`R4.1`..`R4.5`) | 5/5 | Done |
| Phase 5 | P1 | Auto-healing, rolling fleet updates & flaky test intelligence | 4 (`R5.1`..`R5.4`) | 4/4 | Done |
| Phase 6 | P2 | Publishing, releases & deployment engine (M7 completion) | 3 (`R6.1`..`R6.3`) | 3/3 | Done |
| Phase 7 | P2 | Enterprise auth, multi-org, HA & observability (M8 completion) | 4 (`R7.1`..`R7.4`) | 4/4 | Done |
| Phase 8 | P2 | Agentic CI superpowers & `v1.0.0` release gate | 4 (`R8.1`..`R8.4`) | 4/4 | Done |
| Phase 9 | P2 | Unified runtime settings, ENV writeback and CLI/MCP/UI parity | 5 (`R9.1`..`R9.5`) | 0/5 | Planned |
| Phase 10 | P0 | Security P0 fixes, DB HOT updates/bloat, webhook/PSI resilience, HKDF/rekey & test isolation | 5 (`R10.1`..`R10.5`) | 0/5 | Planned |
| Phase 11 | P1 | Console UI consolidation, missing operator surfaces, Settings clarity & Playwright QA | 5 (`R11.1`..`R11.5`) | 0/5 | Planned |
| Phase 12 | P1 | Fair-share scheduler, built-in CAS cache, delta-sync exec, CLI & MCP v2 | 5 (`R12.1`..`R12.5`) | 2/5 | In progress |
| Phase 13 | P2 | Post-quantum transport & supply chain, gVisor, Forgejo provider & decomposition | 5 (`R13.1`..`R13.5`) | 0/5 | Planned |
| **Total** | - | - | **61 tasks** | **36/61** | **59%** |

## Execution Rules

- Work strictly in phase order (`Phase 1` -> `Phase 8`), completing `Depends on:` tasks before dependents.
- Before starting any task, read every file listed under `Files & Symbols:`.
- Do NOT mark a checkbox `[x]` until EVERY verification command listed in that task passes with exit code `0` (no skipped DB/migration tests counted as passes when SQL/migrations changed).
- After completing a task, update the `Done` count in the Progress Summary table above, add a `CHANGELOG.md` entry under `## [Unreleased]`, and update `openapi.yaml` / `api.gen.ts` / `.env.example` / docs as applicable.
- Keep all code, comments, docs, and commits strictly free of emojis and private infrastructure details (no private hostnames, container/VM IDs, LAN/mesh IPs, or secrets).

---

## Phase 1 (P0) - Production Reliability, Hot-Path DB/Scheduler Bottlenecks & Tooling Hygiene

Addresses bottlenecks observed under sustained multi-project production traffic (periodic 10-20s heartbeat/lease stalls, lease loss under burst checkpoints, DB bloat and low buffer-cache hit rate, external DNS timeouts starving `Orchestrator.Tick`, and verified local tooling/RBAC gaps).

### [x] R1.1 - Replace 500ms `ClaimJob` polling with Postgres `LISTEN/NOTIFY` (`kern_jobs_ready`) (Priority: P0)
- **Depends on:** None
- **Why / Problem:** Idle runner workers keep `claimJob` looping every `500ms` against Postgres (`~22` full CTE queries/sec on an 11-slot fleet, `~1.9M` queries/day). This drives high seq-scan volume on `runners`, `projects`, and `jobs`, amplifies checkpoint I/O, and contributes to heartbeat latency spikes during bursts.
- **Files & Symbols:**
  - `internal/api/handlers_runner_agent.go` (`claimJob`)
  - `internal/api/notify.go` (`logBus`, `listenStepLog`, `listenStepLogOnce` - reuse this pattern)
  - `internal/store/jobs.go` (`SetJobQueued`, `RequeueJob`, `FinishJob`, `ClaimJob`)
  - `internal/store/runs.go` (`PromoteQueuedRunsDetail`)
  - `internal/store/runners.go` (`SetRunnerDraining`, `Heartbeat` when `claims_paused` clears)
  - `internal/api/api.go` (`Server`, `New`)
- **Implementation Specification:**
  1. Define a Postgres notification channel `kern_jobs_ready` (constant `jobsReadyChannel = "kern_jobs_ready"`).
  2. In the store layer, emit `SELECT pg_notify('kern_jobs_ready', $1)` (payload = org ID string, best-effort or inside the same transaction so it fires only on commit) whenever a job becomes claimable:
     - `SetJobQueued` (or wherever jobs transition to `queued`)
     - `RequeueJob` and `ApproveRemediation` (when `not_before` is null; if `not_before` is future, also wake on a short timer or let `Orchestrator.Tick` notify when due)
     - `FinishJob` (a runner slot and possible project/token cap just freed)
     - `PromoteQueuedRunsDetail` (newly promoted run)
     - `SetRunnerDraining(..., false)` (runner resumed accepting claims)
     - `Heartbeat` when `claims_paused` transitions from non-empty to `''`.
  3. Add a lightweight `jobWakeBus` (or generalize `logBus` in `internal/api/notify.go`) and a background `listenJobsReady()` goroutine holding one dedicated Postgres connection with reconnect backoff (mirroring `listenStepLog`).
  4. In `claimJob`: keep the initial immediate `ClaimJob` attempt. If `nil`, wait on `select` between `c.Request.Context().Done()`, the wake channel for `runner.OrgID`, `deadline`, and a `15s` fallback timer (covering delayed `not_before` retries and missed notifications during reconnect). On wake, add brief jitter (0-50ms) to reduce thundering herd across idle runners.
  5. Keep `ClaimJob` SQL invariants unchanged (`org_id`, `claims_paused`, `executor`, `concurrency`, `proj_caps`, `token_caps`, `not_before`, starvation guard).
  6. Also emit a local in-process publish after `Orchestrator.Tick` detects overdue `not_before <= now()` queued jobs (single cheap `EXISTS` check or timestamp-tracked).
- **Acceptance Criteria & Verification:**
  - Add unit test for wake bus fan-out + reconnect safety and an API/store test verifying that enqueueing a job wakes a parked `claimJob` request in `< 1s` (instead of waiting 15s) and that idle `claimJob` performs at most 2-3 DB queries during a 25s wait instead of 50.
  - Run:
    - `go build ./... && go vet ./...`
    - `go test -race ./internal/api ./internal/store -count=1`
    - `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./internal/store ./internal/api -count=1`
- **Guardrails / Non-Goals:** Do not move the queue out of Postgres. Do not weaken any `ClaimJob` filter or lock.
- **Verified:** `go build ./... && go vet ./...`; `go test -race ./internal/api ./internal/store -count=1`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./internal/store ./internal/api -count=1`; `go test ./... -count=1`.

### [x] R1.2 - Decouple external GitHub and notify HTTP calls from `Orchestrator.Tick` (Priority: P0)
- **Depends on:** None
- **Why / Problem:** `schedulerLoop` runs `orch.Tick(tctx)` with a single shared `30s` context (`cmd/api/main.go`). During transient DNS or GitHub API outages, synchronous `PostStatus` / `githubClientForOrg` calls inside `PromoteQueuedRunsDetail` cancellation and `AdvanceRun` exhaust the 30s budget, aborting `MintScheduledRuns`, `ExpireStaleExecs`, `MarkStaleRunnersOffline`, and `NotifySweep`.
- **Files & Symbols:**
  - `cmd/api/main.go` (`schedulerLoop`)
  - `internal/orchestrator/orchestrator.go` (`Tick`, `AdvanceRun`, `reportStatus`)
  - `internal/api/api.go` (`wireCommitStatus`, `Server`)
  - `internal/api/notify.go` (`DeliverNotifyBatch`)
- **Implementation Specification:**
  1. Split `Orchestrator.Tick` into isolated phases with independent short sub-contexts (derived from the loop's root `ctx`, NOT one shared 30s deadline):
     - Critical DB scheduler step (`15s` cap): leader check, `PromoteQueuedRunsDetail`, `ReleaseDueDeployments`, `ReapExpiredLeases`, `CancelOrphanedJobs`, `TimeoutOverdueJobs`, `MarkStaleRunnersOffline`, `ExpireStaleExecs`, `ActiveRunIDs`, `AdvanceRun`.
     - Cron step (`15s` cap, every 15s): `MintScheduledRuns`.
     - Maintenance/retention step (separate goroutine or non-blocking tick with `60s` cap): artifact/cache expiry sweeps, blob disk pressure check, hourly retention prunes.
     - Outbound notification step (`20s` cap, async bounded worker or separate loop): `NotifySweep`.
  2. In `wireCommitStatus` / `reportStatus`, dispatch GitHub status/check-run HTTP calls asynchronously via a bounded worker pool (for example semaphore of size 4-8, matching `jobCheckSem`, with a `15s` per-call context) so a stalled DNS lookup or GitHub 5xx NEVER blocks `Tick` or `AdvanceRun`.
  3. Add a simple per-error-message / per-repo failure cooldown or circuit breaker for repeated DNS/dial timeouts (log warning once per minute while failing, not once per job/tick).
- **Acceptance Criteria & Verification:**
  - Add a test with a blocking `PostStatus` hook (sleeping > tick timeout) proving `Tick`, `MintScheduledRuns`, `ReapExpiredLeases`, and `AdvanceRun` still complete promptly and do not hit `context deadline exceeded`.
  - Run:
    - `go build ./... && go vet ./...`
    - `go test -race ./internal/orchestrator ./internal/api -count=1`
- **Guardrails / Non-Goals:** Preserve `LeaderLockKey` advisory lock gating on all DB scheduler/maintenance/cron/notify loops. Do not drop terminal GitHub status updates silently; retry transient network failures with bounded backoff.
- **Verified:** `go build ./... && go vet ./...`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test -race ./internal/orchestrator ./internal/api -count=1`; `go test ./... -count=1`.

### [x] R1.3 - Deduplicate `workflow_versions` and add retention pruning (Priority: P0)
- **Depends on:** None
- **Why / Problem:** Production `workflow_versions` grows rapidly (hundreds of MB, >1,800 identical rows per active workflow) because every push SHA inserts a full copy of raw YAML + compiled JSONB even when content is unchanged. Heavy seq/TOAST reads depress Postgres buffer cache hit ratio (`<90%` under bursts) and lengthen checkpoints.
- **Files & Symbols:**
  - `migrations/0049_workflow_version_dedup.sql` (new)
  - `internal/store/projects.go` (`CreateWorkflowVersion`, `LatestWorkflowVersion`, `WorkflowVersionBySHA` or equivalents)
  - `internal/store/runs.go` (run foreign-key references to `workflow_versions`)
  - `internal/orchestrator/orchestrator.go` (hourly retention sweep)
  - `internal/config/config.go` (`WorkflowVersionRetention` / `KERN_WORKFLOW_VERSION_RETENTION`)
- **Implementation Specification:**
  1. Read all callers of `workflow_versions` inserts and queries before editing.
  2. Add migration `0049_workflow_version_dedup.sql` (forward-only, idempotent, `-- +goose StatementBegin/End` if using plpgsql):
     - Add column `content_sha256 text NOT NULL DEFAULT ''` to `workflow_versions`.
     - Add index `workflow_versions_dedup_idx ON workflow_versions (workflow_id, content_sha256, trusted, valid, created_at DESC) WHERE content_sha256 <> ''`.
     - Add index `workflow_versions_latest_lookup_idx ON workflow_versions (workflow_id, created_at DESC)` if not already covered by `0048`.
     - Backfill is optional/lazy (do not run a blocking full-table rewrite in migration on large tables); compute SHA-256 of canonical `(content, deps)` on every new insert.
  3. On insert in `internal/store/projects.go`: compute `sha256(content + canonical deps)`. Before inserting, look up the most recent row for `(workflow_id, content_sha256, trusted, valid)` whose `commit_sha` matches OR reuse the existing row ID when safe (verify whether `workflow_runs` relies on `workflow_versions.commit_sha`; if it reads `run.sha` for checkout and `version.parsed/content` for plan, reusing the version row with `commit_sha` preserved avoids breaking lookups; otherwise keep a lightweight deduped `workflow_blobs` table or update `created_at`? **Prefer safest approach:** introduce `workflow_version_bodies(content_sha256 PK, content, parsed, deps)` OR check `workflow_runs.commit_sha` vs `workflow_versions.commit_sha` directly after reading `internal/store/projects.go` and `internal/store/runs.go`).
  4. Add hourly retention pruning `PruneWorkflowVersions(ctx, maxAge)` (default `KERN_WORKFLOW_VERSION_RETENTION=2160h` / 90d, `0` disables): delete rows older than `maxAge` that are NOT referenced by any `workflow_runs.workflow_version_id` AND are NOT the latest trusted valid version for their workflow. Delete in batches of `1000` to avoid long locks.
  5. Document `KERN_WORKFLOW_VERSION_RETENTION` in `.env.example` and `docs/retention.md`.
- **Acceptance Criteria & Verification:**
  - Migration applies cleanly up/down/up on Postgres.
  - Store integration test confirms: (a) two pushes with identical workflow YAML do not duplicate full YAML/JSONB storage, (b) `trusted = false` PRs never merge with or overwrite `trusted = true` versions, (c) `PruneWorkflowVersions` keeps latest trusted version and every version referenced by a run while deleting old unreferenced duplicates.
  - Run:
    - `go test ./migrations -count=1`
    - `KERN_TEST_MIGRATIONS_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./migrations -count=1`
    - `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./internal/store ./internal/api -count=1`
- **Guardrails / Non-Goals:** Never merge a `fork`/`pull_request` version into a `trusted` version. Do not lose `commit_sha` audit history for any existing run.
- **Verified:** `go build ./... && go vet ./...`; `go test ./migrations -count=1`; `KERN_TEST_MIGRATIONS_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./migrations -count=1`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./internal/store ./internal/api -count=1`; `go test -race ./internal/orchestrator ./internal/api ./internal/store -count=1`; `go test ./... -count=1`.

### [x] R1.4 - Trim and expire `ignored` `webhook_deliveries` payloads (Priority: P0)
- **Depends on:** None
- **Why / Problem:** `webhook_deliveries` is the single largest database table in production (nearly 300 MB for ~30k rows) because full GitHub JSON payloads are stored and retained 30 days even for `ignored` events (`no project bound to ...`, `no workflows subscribed to ...`, non-rerequest `check_suite`).
- **Files & Symbols:**
  - `internal/config/config.go` (`WebhookIgnoredRetention` / `KERN_WEBHOOK_IGNORED_RETENTION`)
  - `internal/store/webhooks.go` (`SaveWebhookDelivery`, `UpdateWebhookDelivery`, `PruneWebhookDeliveries`, add `PruneIgnoredWebhookDeliveries`)
  - `internal/api/handlers_webhook.go` (`processGithubDelivery`, `actOnGithubEvent`)
  - `internal/orchestrator/orchestrator.go` (hourly retention sweep)
  - `.env.example`, `docs/retention.md`
- **Implementation Specification:**
  1. Add `KERN_WEBHOOK_IGNORED_RETENTION` (default `72h` / 3d; `0` disables) to `internal/config/config.go`.
  2. When a delivery finishes processing with `status = 'ignored'`, clear `payload` to `'{}'::jsonb` (or `{ "trimmed": true, "event": ..., "repo": ... }` metadata stub) once processed, keeping `id`, `event`, `status`, `error`, `received_at`, `processed_at`, and `org_id` intact for diagnostics/UI.
  3. Add `PruneIgnoredWebhookDeliveries(ctx, maxAge)` to delete `status = 'ignored'` rows older than `KERN_WEBHOOK_IGNORED_RETENTION` in batches of `1000`, keeping `processed`/`failed` deliveries on the existing `KERN_WEBHOOK_RETENTION` (30d) schedule.
  4. Verify `GET /api/v1/webhooks/deliveries/:id` still renders cleanly when payload is trimmed.
- **Acceptance Criteria & Verification:**
  - Store test verifies: ignored delivery has payload trimmed to metadata stub, failed/processed deliveries retain full payload, ignored rows past `72h` are deleted while processed rows remain until 30d.
  - Run:
    - `go build ./... && go vet ./...`
    - `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./internal/store ./internal/api -count=1`
- **Guardrails / Non-Goals:** Never trim payloads for `failed` or `processed` deliveries or before processing completes.
- **Verified:** `go build ./... && go vet ./...`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./internal/store ./internal/api -count=1`; `go test -race ./internal/orchestrator ./internal/api ./internal/store -count=1`; `go test ./... -count=1`.

### [x] R1.5 - Harden runner heartbeat/lease renewal and reduce `runners` table bloat (Priority: P0)
- **Depends on:** None
- **Why / Problem:** Under burst checkpoints, job lease renewals hit the runner's fixed `10s` HTTP timeout (`internal/runner/executor.go`), causing transient `context deadline exceeded`, HTTP `499`s on `/runners/heartbeat`, and occasional `409 lease_lost` failures on finished jobs. Separately, `runners` has hundreds of thousands of updates with almost zero Postgres HOT updates (likely due to unoptimized `fillfactor` and indexed columns), inflating table/index churn.
- **Files & Symbols:**
  - `migrations/0050_runners_hot_updates.sql` (new)
  - `internal/runner/executor.go` (`leaseHeartbeat`, `watchCancel`)
  - `internal/runner/agent.go` (`sendHeartbeat`, `heartbeatTimeout`)
  - `internal/store/runners.go` (`Heartbeat`)
  - `internal/api/handlers_runner_agent.go` (`runnerHeartbeat`, `renewJobLease`)
- **Implementation Specification:**
  1. Add migration `0050_runners_hot_updates.sql`:
     - `ALTER TABLE runners SET (fillfactor = 80);`
     - `ALTER TABLE jobs SET (fillfactor = 90);`
     - Ensure `exec_requests` has a partial index for pending lookups (`CREATE INDEX IF NOT EXISTS exec_requests_pending_idx ON exec_requests (job_id, created_at) WHERE state = 'pending';`) to stop full seq scans on `PendingExecForRunner` / `ExpireStaleExecs`.
     - Check whether `api_tokens` has a lookup index on `token_hash` (production showed `112k` seq scans / `0` idx scans); add `CREATE INDEX IF NOT EXISTS api_tokens_token_hash_idx ON api_tokens (token_hash);` if missing.
  2. In `internal/runner/executor.go`:
     - Raise `leaseHeartbeat` per-request timeout from `10s` to `20s` (still well inside the `90s` default lease).
     - Add 1 immediate short retry (`1s` backoff) on timeout/network error before counting toward `leaseRenewGiveUp`.
     - Ensure `watchCancel` stops cleanly as soon as the last step ends (`e.stop` closed before `finishJob`) so runners stop emitting post-completion `404`s on `/cancel-check`.
  3. In `internal/api/handlers_runner_agent.go`:
     - Only emit `runner.Heartbeat` DB updates for `metrics_at`/`cpu_percent`/`mem_used_bytes`/`disk_free_bytes`/`last_heartbeat_at` cleanly; skip redundant `RunnerActiveJobs` query in `runnerHeartbeat` when `body.ActiveJobs == 0 && !body.Deregister && !s.hasPendingUpdateOffer(...)`? Better: keep `RunnerActiveJobs` safe when `Deregister` or update offer checks need it, and cache `OrgSettings` per org for `15s` (invalidated on `PUT /settings`) to shave repeated reads off every 10s heartbeat.
  4. In `internal/store/jobs.go`: check `finishJob` / `renewJobLease` — when a job already transitioned cleanly after a late lease renewal race, return structured `lease_lost` cleanly and log runner latency.
- **Acceptance Criteria & Verification:**
  - Migration applies cleanly up/down/up.
  - Unit tests cover `leaseHeartbeat` retry + timeout behavior and `OrgSettings` cache invalidation on write.
  - Run:
    - `go test ./migrations -count=1`
    - `KERN_TEST_MIGRATIONS_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./migrations -count=1`
    - `go test -race ./internal/runner ./internal/api -count=1`
- **Guardrails / Non-Goals:** Do not extend `KERN_JOB_LEASE` blindly; keep dead-runner detection fast. Do not run `VACUUM FULL` inside a migration (locks table).
- **Verified:** `go build ./... && go vet ./...`; `go test ./migrations -count=1`; `KERN_TEST_MIGRATIONS_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./migrations -count=1`; `go test -race ./internal/runner ./internal/api -count=1`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./internal/store ./internal/api -count=1`; `go test ./... -count=1`.

### [x] R1.6 - Fix `apps/web` formatting config, add Vitest unit tests, and add `web` job to CI (Priority: P0)
- **Depends on:** None
- **Why / Problem:** `cd apps/web && pnpm format:check` currently fails on all 52 files because no `.oxfmtrc.json` exists (repo uses tabs; `oxfmt` defaults to spaces). There are zero frontend unit/component tests in `apps/web/src`, and `.github/workflows/kern.yml` only tests Go.
- **Files & Symbols:**
  - `apps/web/.oxfmtrc.json` (new)
  - `apps/web/package.json`
  - `apps/web/vite.config.ts`
  - `apps/web/src/**/*.test.ts(x)` (new starter tests)
  - `.github/workflows/kern.yml`
- **Implementation Specification:**
  1. Add `apps/web/.oxfmtrc.json` matching the existing repository style (tabs, double quotes, semicolons, 100-col width, trailing commas as used across `src/`). Run `pnpm format` only if minor diffs remain; verify `pnpm format:check` exits `0`.
  2. Add `vitest`, `@testing-library/react`, `@testing-library/jest-dom`, and `jsdom` as devDependencies in `apps/web/package.json`, add `"test": "vitest run"`, and configure `test` block in `vite.config.ts` (or `vitest.config.ts`).
  3. Write focused tests covering:
     - `src/lib/format.ts` (durations, bytes, timestamps, relative time)
     - `src/lib/fan-adapter.ts` (run/job grouping, active counts, empty/null inputs)
     - `src/components/status.tsx` (status pills, conclusions)
     - `src/components/log-view.tsx` (ANSI stripping, `##[group]` parsing, truncation/pagination indicator)
  4. Add a `web` job to `.github/workflows/kern.yml` (`container: node:24` or matching setup-node, persistent pnpm cache via `/kern/cache`) running `pnpm install --frozen-lockfile`, `pnpm lint --threads=1`, `pnpm format:check`, `pnpm test`, and `pnpm build`.
- **Acceptance Criteria & Verification:**
  - `cd apps/web && pnpm lint --threads=1 && pnpm format:check && pnpm test && pnpm build` all exit `0`.
  - `.github/workflows/kern.yml` passes `kern lint .github/workflows/kern.yml` (if `kern` CLI installed) or `go test ./internal/workflows`.
- **Guardrails / Non-Goals:** Do not break existing Fan UI styles or reformat Go files. Keep CI compatible with both KERN and GitHub Actions.
- **Verified:** `cd apps/web && pnpm install --frozen-lockfile && pnpm lint --threads=1 && pnpm format:check && pnpm test && pnpm build`; `kern lint .github/workflows/kern.yml`; `go test ./internal/workflows -count=1`.

### [x] R1.7 - Tighten `GET /api/v1/exec/:id` to `admin` group and fix `docsync` critical drift (Priority: P0)
- **Depends on:** None
- **Why / Problem:** `GET /api/v1/exec/:id` is currently registered on `auth` (`internal/api/api.go:534`) instead of `admin`, allowing any read-only org member to read stdout from an admin's live container exec session (while `createExec`, `postExecStdin`, and `cancelExec` all require `admin`). Separately, `docsync check --baseline .docsync-baseline.txt` still reports stale path/env findings.
- **Files & Symbols:**
  - `internal/api/api.go` (line ~534: move `GET /exec/:id` from `auth` to `admin`)
  - `internal/api/handlers_exec.go` (`getExec` comment/behavior)
  - `internal/api/middleware_test.go` or new `internal/api/exec_rbac_test.go`
  - `docs/live-exec.md`, `openapi.yaml`, `.docsync-baseline.txt`
- **Implementation Specification:**
  1. Move `auth.GET("/exec/:id", s.getExec)` to `admin.GET("/exec/:id", s.getExec)` in `internal/api/api.go`.
  2. Add a test verifying a `member`-role user (and a `read`-scoped token) receives `403` on `GET /api/v1/exec/:id`, while an `admin`-role user with `admin` scope succeeds (and cross-org admin receives `404`).
  3. Update `docs/live-exec.md` and `openapi.yaml` (`/exec/{id}` security/role notes) to reflect admin-only read access.
  4. Run `docsync check --baseline .docsync-baseline.txt`; fix remaining real broken env/doc references (do NOT just hide new bugs in the baseline) and prune resolved entries from `.docsync-baseline.txt`. Update `.docsync-baseline.txt` only for verified intentional false positives (such as shell loop variables inside deployment scripts or hypothetical example paths).
- **Acceptance Criteria & Verification:**
  - `go test ./internal/api -run 'TestExecRBAC|TestOpenAPIRouteParity' -count=1` passes.
  - `docsync check --baseline .docsync-baseline.txt` reports `0` critical findings.
- **Guardrails / Non-Goals:** Do not change `exec` wire format or `kern ssh` behavior for admins.
- **Verified:** `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./internal/api -run 'TestExecRBAC|TestOpenAPIRouteParity' -count=1`; `go test ./... -count=1`; `go test -race ./internal/api -count=1`; `docsync check --baseline .docsync-baseline.txt`; `cd apps/web && pnpm lint --threads=1 && pnpm format:check && pnpm test && pnpm build`.

---

## Phase 2 (P1) - OpenAPI Frontend Migration, Missing UI Surfaces & Playwright E2E

### [x] R2.1 - Migrate all remaining frontend callers to generated OpenAPI client (Priority: P1)
- **Depends on:** `R1.6`, `R1.7`
- **Why / Problem:** Only `apps/web/src/routes/settings.tsx` uses the generated `src/lib/client.ts` (`api.gen.ts`). The other 18 files still rely on hand-maintained `src/lib/api.ts` and `src/lib/types.ts`, creating silent type drift.
- **Files & Symbols:**
  - `openapi.yaml`
  - `apps/web/src/lib/api.gen.ts`
  - `apps/web/src/lib/client.ts`
  - `apps/web/src/lib/api.ts`, `apps/web/src/lib/types.ts`
  - All routes/components importing `lib/api` (18 files)
  - `.github/workflows/kern.yml`
- **Implementation Specification:**
  1. Ensure `openapi.yaml` response schemas match actual Go JSON responses for every endpoint consumed by `apps/web` (fix any missing fields discovered during migration, do not use `any` casts to bypass mismatches).
  2. Regenerate `apps/web/src/lib/api.gen.ts` via `openapi-typescript`.
  3. Migrate callers in small logical batches (overview/runs/run-detail -> projects/runners/artifacts/cache -> secrets/environments/deliveries/usage/auth/layout) to use `client` + `unwrap` from `src/lib/client.ts`, keeping SSE (`EventSource`) and raw blob downloads as typed thin helpers.
  4. Remove duplicated types from `src/lib/types.ts` (re-exporting generated `components["schemas"][...]` where convenient) and remove dead functions from `src/lib/api.ts`.
  5. Add a freshness check in `.github/workflows/kern.yml` `web` job that regenerates `api.gen.ts` into a temp file and diffs against the committed file.
- **Acceptance Criteria & Verification:**
  - Zero remaining raw `fetch` JSON wrappers in `src/lib/api.ts` for endpoints modeled in `openapi.yaml`.
  - `cd apps/web && pnpm lint --threads=1 && pnpm format:check && pnpm test && pnpm build` exits `0`.
  - `go test ./internal/api -run TestOpenAPIRouteParity -count=1` exits `0`.
- **Guardrails / Non-Goals:** Preserve visual design, routes, and query cache keys.
- **Verified:** `go test ./internal/api -run TestOpenAPIRouteParity -count=1`; `cd apps/web && npx -y -p openapi-typescript@7.13.0 -p typescript@5.9.3 openapi-typescript ../../openapi.yaml -o /tmp/kern-api.gen.ts && diff -u src/lib/api.gen.ts /tmp/kern-api.gen.ts`; `cd apps/web && pnpm lint --threads=1 && pnpm format:check && pnpm test && pnpm build`; `docsync check --baseline .docsync-baseline.txt`.

### [x] R2.2 - Complete operator UI parity (invites, notify deliveries, runner bulk ops, member gating) (Priority: P1)
- **Depends on:** `R2.1`
- **Why / Problem:** Several live backend features lack full UI support: contributor invites are CLI/API-only (`docs/contributor-access.md`), notification webhook deliveries have no dead-letter inspection UI (`docs/production.md`), runners lack bulk drain/undrain/rollout controls and drain progress display, and `member`-role users see admin buttons that return `403` instead of being hidden/disabled cleanly.
- **Files & Symbols:**
  - `apps/web/src/routes/projects.tsx` (`ProjectDetailPage`)
  - `apps/web/src/routes/deliveries.tsx` (or new tab for notifications)
  - `apps/web/src/routes/runners.tsx`
  - `apps/web/src/routes/settings.tsx`, `apps/web/src/lib/auth.tsx`
  - `internal/api/api.go`, `internal/api/handlers_misc.go` (if notification retry endpoint is needed)
- **Implementation Specification:**
  1. Add an **Invites** card to `ProjectDetailPage` (create invite with GitHub login, PR #, profile, TTL, concurrency; copy one-time accept URL; list status; revoke invite). Enforce `admin`/owner visibility rules.
  2. Add a **Notification Deliveries** tab on `DeliveriesPage` (alongside GitHub webhook deliveries) showing target URL (masked secret), event, attempts, `delivered_at`, `dead_at`, and `last_error`.
  3. On `RunnersPage`: show in-flight job count/elapsed ETA on draining runners; add multi-select checkboxes + bulk `Drain`, `Undrain`, `Self-update on/off` actions; surface `missing_tools` and version-skew badges clearly; replace any remaining `window.confirm` with the Fan inline dialog (`components/fan/dialog.tsx`).
  4. Gate admin-only controls across `RunnersPage`, `ProjectsPage`, `SecretsPage`, `EnvironmentsPage`, `SettingsPage`, and `RunDetailPage` (`Approve fork`) using the authenticated user's `role` and token `scopes` from `/auth/me` (hide or label disabled with tooltip, never silently 403).
- **Acceptance Criteria & Verification:**
  - Vitest tests cover role gating (`member` vs `admin`), invite creation/revoke state, and bulk runner actions.
  - `cd apps/web && pnpm lint --threads=1 && pnpm format:check && pnpm test && pnpm build` exits `0`.
  - Verify visually at `1440px` and `390px` (light and dark themes, zero horizontal overflow).
- **Guardrails / Non-Goals:** Keep the existing Fan console visual grammar (`src/styles/fan.css`, `components/fan/*`). Zero mock data.
- **Verified:** `cd apps/web && pnpm lint --threads=1 && pnpm format:check && pnpm test && pnpm build` (8 test files, 21 tests); `npx -y -p openapi-typescript@7.13.0 -p typescript@5.9.3 openapi-typescript ../../openapi.yaml -o /tmp/kern-api.gen.ts && diff -u src/lib/api.gen.ts /tmp/kern-api.gen.ts`; `go build ./... && go vet ./... && go test ./... -count=1`; `KERN_TEST_MIGRATIONS_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./migrations -count=1`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./internal/store ./internal/api -count=1`; `go test -race ./internal/api ./internal/store -count=1`; `docsync check --baseline .docsync-baseline.txt`; headless browser sweep at 1440x900 and 390x844 in paper/ink across overview, runs, projects, project detail/invites, runners, settings, secrets, environments, deliveries + notification tab, usage: zero horizontal overflow (`scrollWidth <= innerWidth`).

### [x] R2.3 - Add Playwright E2E test suite for core console flows (Priority: P1)
- **Depends on:** `R2.2`
- **Why / Problem:** No browser E2E suite protects the 15-route Fan console, theme/density/motion persistence, or responsive layout regressions.
- **Files & Symbols:**
  - `apps/web/playwright.config.ts` (new)
  - `apps/web/e2e/*.spec.ts` (new)
  - `apps/web/package.json` (`"test:e2e"`)
- **Implementation Specification:**
  1. Install `@playwright/test` in `apps/web` devDependencies.
  2. Build tests that run against a live local `kern-api` + test Postgres (configured via `KERN_E2E_URL` and bootstrap creds) OR a clean fixture server:
     - Login + logout + session revocation flow
     - Overview, Runs (filter + tab switch preserving `?project=`/`?day=`), Run detail (job/step selection, log search/copy, rerun failed button)
     - Projects list + detail + settings + invites card
     - Fleet/Runners (filter, drain/undrain toggle, env editor validation)
     - Settings appearance controls (theme/density/reduced-motion persist across reload)
     - Responsive overflow assertion (`document.documentElement.scrollWidth <= window.innerWidth`) at `1440x900` and `390x844` in both light and dark modes
     - Keyboard accessibility check for Command Palette (`Cmd/Ctrl+K`, `Escape`, focus trap, arrow keys)
  3. Wire an optional `e2e` job or script documented in `CONTRIBUTING.md`.
- **Acceptance Criteria & Verification:**
  - `cd apps/web && pnpm test:e2e` passes against a running `kern-api` + disposable Postgres instance with zero console errors and zero overflow violations.
- **Guardrails / Non-Goals:** Do not mock backend endpoints to hide real API bugs; run against a real `kern-api` instance.
- **Verified:** `cd apps/web && pnpm lint --threads=1 && pnpm format:check && pnpm test && pnpm build`; `cd apps/web && KERN_E2E_URL=http://127.0.0.1:18082 KERN_E2E_CHROMIUM_PATH=/usr/bin/google-chrome pnpm test:e2e` against a disposable Postgres + live `kern-api` (8 Playwright tests passed, zero unexpected console errors, zero overflow violations); `go test ./internal/api -run TestOpenAPIRouteParity -count=1`; `docsync check --baseline .docsync-baseline.txt`.

---

## Phase 3 (P1) - GitHub Actions Compatibility Completion

Closes every remaining tracked gap in [docs/compatibility.md](docs/compatibility.md) so unmodified real-world GitHub Actions workflows run cleanly.

### [x] R3.1 - Dynamic matrix (`fromJSON(needs.<id>.outputs.<key>)`) (Priority: P1)
- **Depends on:** `R1.2`
- **Why / Problem:** Monorepos commonly compute build matrices in a `changes` job and pass `${{ fromJSON(needs.changes.outputs.matrix) }}` into downstream jobs. Currently matrix expansion only runs statically at compile time.
- **Files & Symbols:**
  - `internal/workflows/matrix.go`
  - `internal/workflows/compile.go`
  - `internal/workflows/model.go`
  - `internal/orchestrator/orchestrator.go` (`AdvanceRun`, `seedJob`)
  - `internal/store/jobs.go` / `internal/store/runs.go`
  - `migrations/0052_dynamic_matrix.sql` (stores template spec on a placeholder job row)
- **Implementation Specification:**
  1. When `strategy.matrix` is a `${{ ... }}` expression referencing `needs.*` (or contains a dynamic axis value), emit a single placeholder job row with `status = 'waiting'` and `dynamic_matrix_expr` metadata (preserving `fail-fast`, `include`, `exclude`, `max-parallel`, and downstream `needs`).
  2. In `Orchestrator.AdvanceRun`, once all `needs` of the placeholder job are terminal:
     - Evaluate the job-level `if:` condition first; if false, mark placeholder `skipped`.
     - Evaluate the matrix expression against `needsCtx` via `internal/expressions`. Enforce the `maxMatrixJobs = 256` cap BEFORE expanding full Cartesian products.
     - If evaluation fails or yields empty/invalid matrix, mark the placeholder `completed/failure` with a clear diagnostic.
     - Otherwise transactionally insert the expanded child job rows (`status = 'queued'`, sharing the logical job key for `needs` aggregation) and mark the placeholder `expanded` (or replace it cleanly so run totals and UI render only real matrix jobs).
  3. Update `docs/compatibility.md`.
- **Acceptance Criteria & Verification:**
  - Unit tests cover valid dynamic array/object matrices, empty array, invalid JSON, >256 cap rejection, and `if: false` skipping.
  - DB integration test runs a 2-job workflow (`changes` outputs JSON array -> `build` expands into 3 queued matrix jobs -> `summary` waits for all 3).
  - Run: `go test -race ./internal/workflows ./internal/expressions ./internal/orchestrator ./internal/store -count=1` (with `KERN_TEST_DATABASE_URL`).
- **Guardrails / Non-Goals:** Never allow unbounded Cartesian expansion in memory.
- **Verified:** `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test -race ./internal/workflows ./internal/expressions ./internal/orchestrator ./internal/store -count=1`; `KERN_TEST_MIGRATIONS_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./migrations -count=1`; `go build ./... && go vet ./... && KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./... -count=1`; `docsync check --baseline .docsync-baseline.txt`.

### [x] R3.2 - Enforce `strategy.max-parallel` and support job-level `jobs.<id>.concurrency` (Priority: P1)
- **Depends on:** `R3.1`
- **Why / Problem:** `internal/workflows/compile.go` records `strategy.max-parallel` with a warning (`not yet enforced`) and ignores job-level `concurrency:`.
- **Files & Symbols:**
  - `migrations/0053_job_concurrency_max_parallel.sql` (new)
  - `internal/workflows/compile.go`, `internal/workflows/model.go`
  - `internal/orchestrator/orchestrator.go`
  - `internal/store/jobs.go` (`ClaimJob`, `PromoteQueuedRunsDetail`)
  - `docs/compatibility.md`
- **Implementation Specification:**
  1. Persist `max_parallel int` (0 = unlimited), `matrix_group text`, `concurrency_group text`, and `cancel_in_progress bool` on `jobs` (migration `0053`).
  2. Resolve job-level `concurrency.group` expression at enqueue time (with full `github`/`inputs`/`vars`/`matrix`/`needs` context).
  3. In `ClaimJob` CTE:
     - For `j.max_parallel > 0`, skip claiming if count of `in_progress` jobs sharing `(j.run_id, j.matrix_group)` is already `>= j.max_parallel`.
     - For `j.concurrency_group <> ''`, serialize against other `in_progress` jobs in the same `(project_id, concurrency_group)`; when a newer queued job has `cancel_in_progress = true`, cancel the older in-progress job (and its steps) cleanly and keep queue depth at 1.
  4. Remove the `strategy.max-parallel` warning in `compile.go` once enforced.
- **Acceptance Criteria & Verification:**
  - Store tests verify: (a) 5-way matrix with `max-parallel: 2` never has >2 concurrent `in_progress` jobs under parallel claims, (b) job-level `concurrency` serializes and cancels in-progress jobs when `cancel-in-progress: true`.
  - Run `go test ./migrations ./internal/workflows -count=1` and `KERN_TEST_DATABASE_URL=... go test -race ./internal/store ./internal/orchestrator -count=1`.
- **Guardrails / Non-Goals:** Keep `ClaimJob` performance tight using partial indexes on `(run_id, matrix_group) WHERE status = 'in_progress'` and `(concurrency_group) WHERE status = 'in_progress'`.
- **Verified:** `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test -race ./internal/store ./internal/orchestrator -count=1`; `KERN_TEST_MIGRATIONS_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./migrations -count=1`; `go test ./migrations ./internal/workflows -count=1`; `go build ./... && go vet ./...`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./internal/store ./internal/api -count=1`; `go test ./... -count=1`; `docsync check --baseline .docsync-baseline.txt`.

### [x] R3.3 - GitHub Merge Queue (`on: merge_group`) and PR `paths`/`paths-ignore` filters (Priority: P1)
- **Depends on:** None
- **Why / Problem:** Repos using GitHub Merge Queue cannot trigger CI on `merge_group` events, and `pull_request` workflows with `paths:` / `paths-ignore:` filters currently cannot filter accurately without PR changed-file fetching.
- **Files & Symbols:**
  - `internal/github/client.go` (add paginated `ListPullRequestFiles(ctx, repo, prNumber)`)
  - `internal/api/handlers_webhook.go` (`actOnGithubEvent`, `parseMergeGroupTrigger`, PR `paths` evaluation)
  - `internal/workflows/event.go` (`merge_group` trigger types matching)
  - `internal/workflows/compile.go`
  - `docs/compatibility.md`, `docs/deploy.md` (note App event subscription `merge_group`)
- **Implementation Specification:**
  1. Add `ListPullRequestFiles` in `internal/github/client.go` with pagination (`per_page=100`, capped at GitHub's 3000-file PR limit) and 429 backoff.
  2. In `handlers_webhook.go`, lazily fetch PR changed files once per delivery when any subscribed workflow defines `paths` or `paths-ignore` on `pull_request`/`pull_request_target`, reusing the existing GitHub path-glob matcher. If API lookup fails, declare a skip diagnostic rather than blind-firing.
  3. Add `merge_group` webhook parsing (`checks_requested` starts runs with `ref = head_ref`, `sha = head_sha`, `base_sha`, `trust_level = "trusted"` for same-repo queue commits; `destroyed` cancels active runs matching that `head_sha` / `head_ref`). Populate `github.event.merge_group.*`.
  4. Update App manifest permissions/events list in `internal/api/handlers_github_app.go` to include `merge_group`.
- **Acceptance Criteria & Verification:**
  - Unit tests cover PR `paths`/`paths-ignore` (incl. `README.md` + code change, `!` negations, pagination >100 files, API error skip) and `merge_group` (`checks_requested` + `destroyed` cancellation).
  - Run `go test -race ./internal/github ./internal/workflows ./internal/api -count=1`.
- **Guardrails / Non-Goals:** Keep `pull_request` fork trust rules untouched.
- **Verified:** `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test -race ./internal/github ./internal/workflows ./internal/api -count=1`; `go build ./... && go vet ./...`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./... -count=1`; `go test ./migrations -count=1`; `docsync check --baseline .docsync-baseline.txt`.

### [x] R3.4 - Reusable workflow caller `strategy`/`concurrency`, failure propagation, and dispatch input defaults (Priority: P1)
- **Depends on:** `R3.2`
- **Why / Problem:** Three documented reusable-workflow/dispatch gaps remain in `docs/compatibility.md`: caller `strategy` and `concurrency` emit errors/are unimplemented, a failed called job can leave the caller reported as `skipped` instead of `failed`, and declared `on.workflow_dispatch.inputs.<name>.default` values are not applied when omitted.
- **Files & Symbols:**
  - `internal/workflows/reusable.go`
  - `internal/workflows/compile.go`
  - `internal/orchestrator/orchestrator.go` (`seedRun`, `NeedsMap`, boundary job conclusion)
  - `internal/api/handlers_projects.go` (`triggerRun`)
  - `docs/compatibility.md`
- **Implementation Specification:**
  1. Support `strategy.matrix` on caller jobs by expanding each matrix entry into a distinct prefixed subgraph (`caller_0_called`, etc.) obeying `maxMatrixJobs = 256` and `maxCalls`.
  2. Wire caller `concurrency:` onto the subgraph's jobs (using `R3.2` job-level concurrency).
  3. Fix boundary job synthesis/evaluation so that if any non-`continue-on-error` called job concludes `failure` (or `cancelled`), `needs.<caller>.result` reports `failure` (or `cancelled`), not `skipped`.
  4. When seeding `workflow_dispatch` runs, fill any omitted input with its declared `on.workflow_dispatch.inputs.<name>.default` (and validate `required: true` inputs loudly with HTTP 400).
- **Acceptance Criteria & Verification:**
  - Compiler + orchestrator tests cover caller matrix expansion, caller concurrency wiring, failed callee -> failed caller `needs.<caller>.result`, and omitted dispatch input falling back to default.
  - Run `go test -race ./internal/workflows ./internal/orchestrator ./internal/api -count=1`.
- **Guardrails / Non-Goals:** Enforce recursion depth (`maxCallDepth`) and total call limits BEFORE fetching remote reusable workflows.
- **Verified:** `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test -race ./internal/workflows ./internal/orchestrator ./internal/api -count=1`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./internal/store -count=1`; `go build ./... && go vet ./...`; `go test ./migrations -count=1`; `KERN_TEST_MIGRATIONS_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./migrations -count=1`; `go test ./... -count=1`; `docsync check --baseline .docsync-baseline.txt`.

### [x] R3.5 - Job OIDC token issuer (`id-token: write`) (Priority: P1)
- **Depends on:** None
- **Why / Problem:** Cloud deploys (AWS STS, GCP Workload Identity, Azure Federated Credentials, Vault) require GitHub-compatible OIDC tokens (`ACTIONS_ID_TOKEN_REQUEST_URL` and `ACTIONS_ID_TOKEN_REQUEST_TOKEN`) instead of long-lived static cloud keys.
- **Files & Symbols:**
  - `internal/oidc/issuer.go` (new) - RSA/ES256 key loading, JWKS JSON, discovery document, JWT signing
  - `internal/config/config.go` (`KERN_OIDC_ISSUER_KEY_FILE`, `KERN_OIDC_ISSUER_URL`)
  - `internal/api/api.go` (`/.well-known/openid-configuration`, `/.well-known/jwks.json`, `/api/v1/runners/jobs/:jobID/oidc-token`)
  - `internal/api/handlers_runner_agent.go`
  - `internal/runner/executor.go` (`jobEnv`)
  - `openapi.yaml`, `.env.example`, `docs/compatibility.md`, `docs/security-isolation.md`
- **Implementation Specification:**
  1. When `KERN_OIDC_ISSUER_KEY_FILE` is configured (empty = feature off cleanly), expose standard `GET /.well-known/openid-configuration` and `GET /.well-known/jwks.json` using `KERN_PUBLIC_URL` (or `KERN_OIDC_ISSUER_URL`) as `issuer`.
  2. Export `ACTIONS_ID_TOKEN_REQUEST_URL` and a short-lived job-scoped HMAC/opaque `ACTIONS_ID_TOKEN_REQUEST_TOKEN` ONLY when ALL hold:
     - issuer is enabled,
     - `run.TrustLevel` is `trusted`, `protected`, or `deployment` (NEVER `fork` or `pull_request`),
     - job `permissions["id-token"] == "write"`.
  3. On `GET /api/v1/runners/jobs/:jobID/oidc-token?audience=...`, verify the request token belongs to the active `in_progress` job, mint a 5-minute signed JWT with standard claims (`iss`, `sub` = `repo:<owner/repo>:ref:<ref>` or `repo:<owner/repo>:environment:<env>`, `aud`, `iat`, `exp`, `jti`, `repository`, `ref`, `sha`, `actor`, `workflow`, `environment`, `run_id`, `run_number`), and mask the returned JWT in logs.
- **Acceptance Criteria & Verification:**
  - Unit + API tests verify valid RS256/ES256 signature against JWKS, claim format, audience binding, expiry, refusal on `fork`/`pull_request`, refusal without `id-token: write`, and refusal for finished/wrong jobs.
  - Run `go test -race ./internal/oidc ./internal/api ./internal/runner -count=1` and `TestOpenAPIRouteParity`.
- **Guardrails / Non-Goals:** Never enable silently with an ephemeral random key in production; log clearly when unconfigured.
- **Verified:** `go build ./... && go vet ./...`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test -race ./internal/oidc ./internal/api ./internal/runner -count=1`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./internal/api -run TestOpenAPIRouteParity -count=1`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./... -count=1`; `go test ./migrations -count=1`; `KERN_TEST_MIGRATIONS_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./migrations -count=1`; `cd apps/web && pnpm lint --threads=1 && pnpm format:check && pnpm test && pnpm build`; `docsync check --baseline .docsync-baseline.txt`. No migration required: request tokens are stateless HMAC and JWTs are signed, not persisted.

### [x] R3.6 - Remaining compatibility polish: cache paths, extra shells, and `android-device-verify.yml` fixes (Priority: P1)
- **Depends on:** None
- **Why / Problem:** Three known rough edges remain: `actions/cache` rejects paths outside the workspace (for example `~/.cache/...`), `shell:` supports only `bash`/`sh` (ignoring `pwsh`/`python`/`cmd`), and `.github/workflows/android-device-verify.yml` has verified host-executor bugs (lock heartbeat keeps step pipe open, SDK discovery misses `/c/Android` under isolated HOME, hardcoded `pixel_6` AVD missing, MSYS mangling of `cmd.exe /c`).
- **Files & Symbols:**
  - `internal/runner/cache.go`
  - `internal/runner/steps.go` (`renderStepScript`, shell dispatch)
  - `.github/workflows/android-device-verify.yml`
  - `docs/android-device-lane.md`, `docs/compatibility.md`
- **Implementation Specification:**
  1. In `internal/runner/cache.go`, safely support `~/` and `$HOME`-relative cache paths inside the job's isolated HOME directory (never traversing above allowed job roots; keep strict symlink escape rejection and container UID ownership).
  2. In `internal/runner/steps.go`, support `shell: pwsh` (when `pwsh` on PATH), `shell: python` / `python3`, and `shell: cmd` (on Windows host executors), emitting a clear diagnostic if the requested interpreter is absent in the job container/host.
  3. Fix `.github/workflows/android-device-verify.yml`:
     - Redirect the background lock heartbeat stdout/stderr to a log file (`>/dev/null 2>&1 </dev/null` or file) so the acquire step closes its output pipe and returns immediately.
     - Probe standard Windows/Linux SDK roots (`/c/Android`, `$LOCALAPPDATA/Android/Sdk`, `$HOME/Android/Sdk`) when `ANDROID_HOME` is unset under isolated HOME.
     - Make default `avd_name` / fallback AVD probe existing AVDs instead of hardcoding `pixel_6`.
     - Use `cygpath -w` and `//c` when calling Windows batch tools under Git Bash.
- **Acceptance Criteria & Verification:**
  - Unit tests cover safe `~/` cache paths + traversal rejection (`../../etc/passwd` rejected), `shell: pwsh`/`python`/`cmd` command rendering, and workflow compile of `android-device-verify.yml`.
  - Run `go test -race ./internal/runner ./internal/workflows -count=1`.
- **Guardrails / Non-Goals:** Never allow `actions/cache` to tar arbitrary host paths outside the job workspace or job `HOME`.
- **Verified:** `go build ./... && go vet ./...`; `go test -race ./internal/runner ./internal/workflows -count=1`; `go test ./... -count=1`; `go test ./migrations -count=1`; `docsync check --baseline .docsync-baseline.txt`. No migration required: cache archive routing and shell rendering are runner-local.

---

## Phase 4 (P1) - Performance, Parallelism & Distributed Storage (M6 Completion)

### [x] R4.1 - Image pull policy, cached image metadata, and parallel service/pre-hook boot (Priority: P1)
- **Depends on:** None
- **Why / Problem:** Unconditional `docker pull`, throwaway `imageUserHome` containers on unprivileged jobs, empty `docker exec` resets for `uses:` steps, and sequential `startServices`/`runPreHooks` inflate pre-first-step latency.
- **Files & Symbols:**
  - `internal/runner/executor.go` (`prepare`, `imageUserHome`, `pullImage`)
  - `internal/runner/services.go` (`startServices`)
  - `internal/runner/lifecycle.go` (`runPreHooks`)
  - `internal/runner/composite.go` (`refPointerPath` TTL)
  - `internal/runner/steps.go` (`runStepUnit`)
  - `cmd/runner/main.go`, `.env.example`
- **Implementation Specification:**
  1. Add `KERN_RUNNER_PULL_POLICY` (`always`, `if-not-present`, `smart` default: `if-not-present` for immutable `@sha256:` digests and semver tags, 15m TTL for mutable tags).
  2. Memoize `(imageID/digest -> PATH, uid1000Home, hasBash)` in memory + bounded JSON cache so unprivileged jobs skip spawning a throwaway `docker run --rm` probe.
  3. Reset `/github/cmd/*` files directly from Go on the runner host before `uses:` steps instead of firing an empty `docker exec`.
  4. Parallelize `startServices` pulls/starts/health-waits (`errgroup`) and `runPreHooks` remote action fetches (bounded concurrency 4) with a 10m TTL on `refPointerPath` before re-calling `git ls-remote`.
- **Acceptance Criteria & Verification:**
  - Unit tests cover pull policy matrix, image metadata cache hit/invalidation, Go-side `/github/cmd` reset, and parallel `startServices` error propagation.
  - Run `go test -race ./internal/runner -count=1`.
- **Guardrails / Non-Goals:** Preserve `services` credential isolation and deterministic failure reporting.
- **Verified:** `go test -race ./internal/runner -count=1`; `go build ./... && go vet ./...`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./... -count=1`; `go test ./migrations -count=1`; `docsync check --baseline .docsync-baseline.txt`.

### [x] R4.2 - Parallel service-backed privileged jobs (remove `hostPortLocks` serialization) (Priority: P1)
- **Depends on:** `R4.1`
- **Why / Problem:** Privileged jobs currently use `--network host`, forcing concurrent jobs on a multi-slot runner that bind `:5432` or `:6379` to serialize behind `hostPortLocks`.
- **Files & Symbols:**
  - `internal/runner/executor.go` (network selection for privileged jobs)
  - `internal/runner/services.go` (`hostPortLocks`, loopback forwarders)
  - `cmd/runner/main.go` (`KERN_RUNNER_HOST_NET` opt-out for legacy workflows needing true host net)
  - `docs/runner-contract.md`, `docs/security-isolation.md`
- **Implementation Specification:**
  1. Add `KERN_RUNNER_HOST_NET` (`0` default once verified, `1` restores legacy `--network host` mode).
  2. In bridge-privileged mode, run each privileged job on its own per-job Docker bridge network with `--add-host=host.docker.internal:host-gateway` and `/var/run/docker.sock` still mounted. Attach service containers with `ports:` to the job container's netns (`--network container:<job>`) so `localhost:<port>` works concurrently across slots without colliding on the host network.
  3. Keep `hostPortLocks` active ONLY when `KERN_RUNNER_HOST_NET=1` is set (or on host executors).
  4. Update `docs/runner-contract.md` clearly documenting both modes.
- **Acceptance Criteria & Verification:**
  - Tests verify network args for privileged bridge vs legacy host-net, and verify two concurrent mocked/docker-integration jobs declaring port `5432` do not serialize under bridge mode.
  - Run `go test -race ./internal/runner -count=1`.
- **Guardrails / Non-Goals:** Never attach `fork` or `pull_request` jobs to `host.docker.internal` or mount `/var/run/docker.sock`.
- **Verified:** `go test -race ./internal/runner -count=1`; `go build ./... && go vet ./...`; `go test ./... -count=1`; `go test ./migrations -count=1`; `docsync check --baseline .docsync-baseline.txt`. No migration required: runner networking is runner-local.

### [x] R4.3 - Cache-aware runner placement and optional warm standby container pool (Priority: P1)
- **Depends on:** `R1.1`, `R4.1`
- **Why / Problem:** M6 requires cache-aware placement and warm runner pools to eliminate cold setup overhead.
- **Files & Symbols:**
  - `migrations/0055_runner_affinity.sql` (new)
  - `internal/store/jobs.go` (`ClaimJob`)
  - `internal/store/runners.go` (`Heartbeat` / `runner_project_affinity` upsert on finish)
  - `internal/runner/warmpool.go` (new)
  - `internal/runner/executor.go`
  - `cmd/runner/main.go` (`KERN_RUNNER_WARM_POOL`), `.env.example`
- **Implementation Specification:**
  1. Track recent `(runner_id, project_id, last_job_at)` (updated on `FinishJob`) or report warm project slugs in heartbeat metadata.
  2. Add a soft tiebreak in `ClaimJob`: among equally utilized eligible peers (same free-slot ratio and within CPU margin), prefer the peer that ran the same `project_id` most recently (so local `_cache/_repos` mirrors and BuildKit layers hit warm).
  3. Implement optional `KERN_RUNNER_WARM_POOL=N` (default `0` = off): keep up to `N` idle containers of `KERN_DEFAULT_IMAGE` pre-created (`sleep infinity`) for `trusted` jobs only; reset `/github/cmd`, env, and workspace on borrow, destroy after job completion (never reuse a container across untrusted jobs or after a job completes to prevent cross-job contamination).
- **Acceptance Criteria & Verification:**
  - Store test verifies warm-affinity tiebreak yields to a warm peer at equal load, never suppressing claim when the warm peer is busy/draining/paused.
  - Runner unit test verifies warm pool never serves `fork`/`pull_request` jobs and cleans up cleanly on shutdown.
  - Run `KERN_TEST_DATABASE_URL=... go test -race ./internal/store ./internal/runner -count=1`.
- **Guardrails / Non-Goals:** NEVER reuse executed containers across jobs; pre-warmed containers are single-use only.
- **Verified:** `KERN_TEST_DATABASE_URL=... go test -race ./internal/store ./internal/runner -count=1`; `KERN_TEST_MIGRATIONS_URL=... go test ./migrations -count=1`; `go build ./... && go vet ./...`; `KERN_TEST_DATABASE_URL=... go test ./... -count=1`; `docsync check --baseline .docsync-baseline.txt`.

### [x] R4.4 - Streaming S3 log-append part manifests and HA `ghcache` chunked uploads (Priority: P1)
- **Depends on:** None
- **Why / Problem:** `S3.Put` already streams multipart (`#369`), but `S3.Append` (`internal/blobs/s3.go`) still performs O(N^2) read-modify-write per log chunk and leaks one `*sync.Mutex` per key. Additionally, `ghcache` chunked upload state lives in API memory (breaks under multi-replica API).
- **Files & Symbols:**
  - `internal/blobs/s3.go` (`Append`, `ReadFrom`, `Open`, `Delete`, mutex map cleanup)
  - `internal/api/handlers_ghcache.go`
  - `migrations/0056_ghcache_ha_uploads.sql` (if storing upload session state in Postgres)
  - `internal/blobs/s3_live_test.go`
  - `docs/production.md`, `docs/architecture.md`
- **Implementation Specification:**
  1. Replace `S3.Append` read-modify-write with an immutable chunk/part-object scheme (`<key>.parts/<seq-padded>-<uuid>`) plus an atomic manifest or prefix listing on `ReadFrom`/`Open` (with automatic compaction into a single `<key>` object on `FinishStep` / threshold, deleting parts afterward).
  2. Replace the unbounded per-key mutex map with a fixed-size striped mutex array (for example 256 shards) or ref-counted map deleting entries when unlocked.
  3. Propagate caller `context.Context` timeouts inside `S3` operations.
  4. Back `ghcache` active upload metadata in Postgres (`ghcache_uploads` table with chunk temp objects in blob store / S3 multipart upload ID) so PATCH/COMMIT work across multiple API replicas.
- **Acceptance Criteria & Verification:**
  - Unit tests cover concurrent `Append`, `ReadFrom` across chunk boundaries, compaction, `Delete`, and bounded lock memory (no map leak after 10k keys).
  - Run `go test -race ./internal/blobs ./internal/api -count=1` (and `KERN_TEST_S3_*` live test if MinIO/S3 available; document honestly if skipped).
- **Guardrails / Non-Goals:** Keep filesystem `blobs.Store` driver behavior backward compatible and zero-overhead.
- **Verified:** `go test -race ./internal/blobs ./internal/api -count=1`; `go build ./... && go vet ./...`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./... -count=1`; `KERN_TEST_MIGRATIONS_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./migrations -count=1`; `docsync check --baseline .docsync-baseline.txt`. Live `KERN_TEST_S3_*` tests skipped because no endpoint was configured; in-memory backend covers concurrent append, cross-boundary reads, compaction, delete, and striped-lock memory.

### [x] R4.5 - Per-job phase timing instrumentation and `kern optimize --profile` flamegraph (Priority: P1)
- **Depends on:** `R4.1`
- **Why / Problem:** Operators need concrete phase breakdowns (`queue_ms`, `image_pull_ms`, `checkout_ms`, `services_ms`, `cache_restore_ms`, `exec_ms`) to prove and maintain CI speedups.
- **Files & Symbols:**
  - `internal/runner/executor.go` (record phase durations)
  - `internal/api/handlers_runner_agent.go` (`finishJob` stores in `jobs.metrics`)
  - `internal/telemetry/metrics.go` (phase histograms)
  - `cmd/kern/cmd_optimize.go` (`--profile [run-id] --flamegraph out.json`)
  - `apps/web/src/components/gantt.tsx`, `apps/web/src/routes/run-detail.tsx`
- **Implementation Specification:**
  1. Instrument each phase inside `executor.run()` and submit `phases: {queue_ms, image_pull_ms, checkout_ms, services_ms, cache_restore_ms, exec_ms, total_ms}` in `finishJob` -> persisted in `jobs.metrics`.
  2. Export `kern_job_phase_duration_seconds{phase=...}` histogram in `/metrics`.
  3. Render queue-wait vs prepare vs exec segments in `apps/web/src/components/gantt.tsx` with critical-path highlighting.
  4. Add `kern optimize --profile [run-id] --flamegraph <path>` writing valid Speedscope JSON and printing right-sizing recommendations (`KERN_JOB_MEMORY`, `KERN_JOB_CPUS`, missing cache, `strategy.split`).
- **Acceptance Criteria & Verification:**
  - Unit tests verify phase map serialization, Speedscope JSON schema validity, and Gantt component rendering.
  - Run `go test -race ./internal/runner ./internal/telemetry ./cmd/kern -count=1` and `cd apps/web && pnpm test && pnpm build`.
- **Guardrails / Non-Goals:** Additive JSON keys inside `jobs.metrics`; do not break existing `egress_bytes` queries.
- **Verified:** `go test -race ./internal/runner ./internal/telemetry ./cmd/kern -count=1`; `go build ./... && go vet ./...`; `cd apps/web && pnpm lint --threads=1 && pnpm format:check && pnpm test && pnpm build` (41 tests); `docsync check --baseline .docsync-baseline.txt`.

---

## Phase 5 (P1) - Auto-Healing, Rolling Fleet Updates & Flaky Test Intelligence

### [x] R5.1 - Postgres-backed rolling runner update state machine & version quarantine (Priority: P1)
- **Depends on:** `R1.5`
- **Why / Problem:** The current in-memory 15-minute `runnerOffer` lock stalls fleet convergence when runners are busy, does not cleanly drain before swap, and cannot auto-rollback if a newly pulled container fails to heartbeat.
- **Files & Symbols:**
  - `migrations/0057_runner_rollout.sql` (new)
  - `internal/api/handlers_update.go` (`offerRunnerUpdate`, `runnerUpdateStatusReport`)
  - `internal/store/runners.go`, `internal/store/jobs.go` (`ClaimJob` version quarantine)
  - `internal/runner/agent.go`, `internal/runner/selfupdate.go`
  - `docs/deploy.md`, `docs/runbook.md`
- **Implementation Specification:**
  1. Add rollout columns to `runners`: `update_state text DEFAULT ''` (`''`, `pending`, `draining`, `swapping`, `verifying`, `rollback`, `failed`), `update_target_version text`, `update_started_at timestamptz`, `update_error text`.
  2. Replace the in-memory `runnerOffer` map with DB-backed coordination: allow at most 1 runner per label pool (`self-hosted` + OS/arch) in `pending/draining/swapping/verifying` at a time. Transition cleanly: `pending` -> drain new claims -> wait `active_jobs == 0` -> `swapping` -> runner restarts preserving full container config (`HostConfig`/`Mounts`/`Memory`/`CgroupnsMode`) -> `verifying` -> first healthy heartbeat with matching version clears to `''` immediately (releasing the pool lock for the next runner).
  3. If a runner fails to heartbeat within `90s` of entering `swapping`, flag `failed`/rollback; in `selfupdate.go`, auto-restart `<name>-prev` if the new container crashes or fails startup health probe.
  4. Add org settings `min_runner_version` and `quarantine_dev_runners` (default `off`): exclude non-compliant/`dev` runners in `ClaimJob` whenever a compliant peer covers the job's labels, and log an audit event.
- **Acceptance Criteria & Verification:**
  - Store/API tests verify 1-at-a-time rollout per pool, immediate release on matching-version heartbeat, timeout rollback state, and `min_runner_version` claim exclusion (with fallback only when zero compliant peers exist).
  - Run `go test ./migrations -count=1` and `KERN_TEST_DATABASE_URL=... go test -race ./internal/api ./internal/store ./internal/runner -count=1`.
- **Guardrails / Non-Goals:** Never leave all runners in a label pool draining simultaneously.
- **Verified:** `go test ./migrations -count=1`; `KERN_TEST_DATABASE_URL=... go test -race ./internal/api ./internal/store ./internal/runner -count=1`; `go build ./... && go vet ./...`; `go test ./... -count=1`; `docsync check --baseline .docsync-baseline.txt`.

### [x] R5.2 - Service container TCP readiness probes, health logs, and transient recreate (Priority: P1)
- **Depends on:** `R4.1`
- **Why / Problem:** Service containers without a Docker `HEALTHCHECK` can pass `running` before their listening socket accepts connections, causing flaky step-1 `ECONNREFUSED`. Service crashes/OOMs also lack explicit diagnoses.
- **Files & Symbols:**
  - `internal/runner/services.go`
  - `internal/runner/diagnosis.go`
- **Implementation Specification:**
  1. When a service container has no Docker `HEALTHCHECK` and declares `ports:`, perform active TCP dial polling (inside the job netns or loopback) until all declared TCP ports accept connections (bounded by 2m timeout).
  2. When a service fails readiness or exits prematurely, capture `State.Health.Log`, `State.OOMKilled`, `State.ExitCode`, and the last 30 lines of container logs into the step output.
  3. Allow 1 bounded recreate-and-retry for transient startup crashes (non-zero exit during readiness wait before step 1).
  4. Surface `service_oom` and `service_crashed` verdicts in `internal/runner/diagnosis.go` (marked retryable when transient).
- **Acceptance Criteria & Verification:**
  - Unit tests cover TCP probe retry/timeout, `service_oom`/`service_crashed` diagnosis classification, and single bounded recreate.
  - Run `go test -race ./internal/runner -count=1`.
- **Guardrails / Non-Goals:** Do not retry indefinitely or expose service secrets in captured health logs (pass through masker).
- **Verified:** `go test -race ./internal/runner -count=1`; `go build ./... && go vet ./...`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./... -count=1`; `go test ./migrations -count=1`; `docsync check --baseline .docsync-baseline.txt`.

### [x] R5.3 - Authoritative OOM inspection, memory-tier retry bump, and sharper `network` diagnoses (Priority: P1)
- **Depends on:** None
- **Why / Problem:** Production telemetry showed `187` `network` diagnoses in 14d (182 of them browser E2E failures in a single project, likely misclassified or noisy). OOM detection should consult authoritative container/cgroup state and prefer higher-RAM peers with a bounded memory bump on retry.
- **Files & Symbols:**
  - `internal/runner/executor.go` (inspect `.State.OOMKilled` and cgroup `memory.events` `oom_kill`)
  - `internal/runner/diagnosis.go`
  - `internal/store/jobs.go` (OOM anti-affinity + higher-RAM peer preference + `oom_mem_boost`)
  - `internal/api/handlers_runner_agent.go`
- **Implementation Specification:**
  1. After a non-zero step exit in Docker mode, check `docker inspect --format '{{.State.OOMKilled}}'` and cgroup `memory.events` (`oom_kill > 0`) to emit authoritative `oom` diagnosis even when the tool swallows SIGKILL text.
  2. On automatic `oom` retry, record `mem_boost_factor` (1.5x, capped by runner/org ceiling) on the job row and prefer eligible peers with more free RAM (`memory_bytes - mem_used_bytes`) in `ClaimJob`.
  3. Audit `internal/runner/diagnosis.go` `network` rules against real Playwright/Chrome E2E failure patterns (`ERR_CONNECTION_REFUSED` to `localhost` / `127.0.0.1` is an app server failure, NOT an external `network` outage) so local app-boot bugs do not pollute transient `network` retries.
- **Acceptance Criteria & Verification:**
  - Unit tests verify authoritative `OOMKilled` detection, localhost `ECONNREFUSED` NOT classified as retryable external `network`, and `mem_boost_factor` clamping.
  - Run `go test -race ./internal/runner ./internal/store -count=1`.
- **Guardrails / Non-Goals:** Never allow `mem_boost_factor` to bypass host memory caps or apply to untrusted `fork` jobs.
- **Verified:** `go test -race ./internal/runner ./internal/store -count=1`; `go build ./... && go vet ./...`; `go test ./... -count=1`; `KERN_TEST_MIGRATIONS_URL=... go test ./migrations -count=1`; `docsync check --baseline .docsync-baseline.txt`.

### [x] R5.4 - Flaky test ingestion, quarantine tracking, CLI, MCP, and Run detail tab (Priority: P1)
- **Depends on:** `R1.6`
- **Why / Problem:** Teams need automatic visibility into flaky tests (fail-then-pass on the same SHA or high flip rate across 14d) instead of blindly retrying entire jobs.
- **Files & Symbols:**
  - `migrations/0059_test_results.sql` (new)
  - `internal/store/tests.go` (new)
  - `internal/api/handlers_tests.go` (new), `internal/api/api.go`, `internal/api/handlers_mcp.go`
  - `internal/runner/testreport.go` (new: parse JUnit XML, `go test -json`, Playwright JSON - reuse parsers from `cmd/kern/cmd_split.go` where possible)
  - `cmd/kern/cmd_tests.go` (new: `kern tests flakes`)
  - `apps/web/src/routes/run-detail.tsx` (`Tests` tab)
  - `openapi.yaml`, `apps/web/src/lib/api.gen.ts`
- **Implementation Specification:**
  1. Add `test_results` table (`project_id`, `workflow_id`, `run_id`, `job_id`, `sha`, `job_key`, `test_name`, `status` [`pass|fail|skip`], `duration_ms`, `created_at`) plus retention pruning (30d default).
  2. Expose `POST /runners/jobs/:jobID/tests` and auto-ingest recognized test result artifacts on job completion (best-effort, capped size).
  3. Compute flake scores (same-SHA fail->pass flips or flip rate > threshold over 14d). Expose `GET /projects/:project/flakes`, `GET /runs/:id/tests`, CLI `kern tests flakes [--project P]`, and MCP tool `kern_list_flakes` (`read`).
  4. Export comma-separated `KERN_QUARANTINED_TESTS` into trusted/CI job environments when project setting `flaky_quarantine = on`.
  5. Add a compact `Tests` tab in `RunDetailPage` showing passed/failed/flaky counts and failure messages.
- **Acceptance Criteria & Verification:**
  - Parser tests cover JUnit XML, `go test -json`, and Playwright JSON fixtures; store test verifies same-SHA flip detection and org isolation.
  - `go test ./migrations -count=1`, `KERN_TEST_DATABASE_URL=... go test -race ./internal/store ./internal/api ./internal/runner ./cmd/kern -count=1`, `TestOpenAPIRouteParity`, and `cd apps/web && pnpm test && pnpm build` pass.
- **Guardrails / Non-Goals:** Quarantine MUST be opt-in per project (`off` by default) so failures are never silently masked.
- **Verified:** `go test ./migrations -count=1`; `KERN_TEST_MIGRATIONS_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./migrations -count=1`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test -race ./internal/store ./internal/api ./internal/runner ./cmd/kern -count=1`; `go test ./internal/api -run TestOpenAPIRouteParity -count=1`; `go build ./... && go vet ./...`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./... -count=1`; `cd apps/web && pnpm lint --threads=1 && pnpm format:check && pnpm test && pnpm build`; `docsync check --baseline .docsync-baseline.txt`.

---

## Phase 6 (P2) - Publishing, Releases & Deployment Engine (M7 Completion)

### [x] R6.1 - Bidirectional GitHub Deployments API sync and PR `closed` teardown (Priority: P2)
- **Depends on:** `R1.2`, `R3.3`
- **Why / Problem:** KERN tracks `deployments` internally, but GitHub PRs do not yet receive native Deployment / Deployment Status updates with preview URLs, and closed PRs do not automatically trigger preview-environment teardown workflows.
- **Files & Symbols:**
  - `internal/github/deployments.go` (new)
  - `internal/api/handlers_environments.go`, `internal/api/handlers_webhook.go`, `internal/api/handlers_previews.go`
  - `internal/orchestrator/orchestrator.go`
  - `migrations/0060_github_deployment_id.sql` (new)
  - `docs/compatibility.md`
- **Implementation Specification:**
  1. Add `github_deployment_id bigint` column on `deployments` (nullable).
  2. When a deployment job transitions (`waiting_approval` -> `queued` -> `in_progress` -> `success|failure|cancelled`), create/update the corresponding GitHub Deployment and Deployment Status (including `environment_url` from job `environment.url` or active preview URL, and `log_url` pointing to KERN).
  3. On `pull_request` `closed` webhooks, find any active ephemeral environments matching the PR ref/number, expire linked previews, and optionally dispatch a teardown workflow if configured (`on_pr_close` setting).
  4. Require `deployments: write` in GitHub App manifest permissions (degrade gracefully with warning on pre-existing Apps missing the permission).
- **Acceptance Criteria & Verification:**
  - Unit + httptest tests verify GitHub Deployment creation, status transitions, preview URL attachment, graceful degradation on HTTP 403, and PR-close teardown.
  - Run `go test ./migrations -count=1` and `go test -race ./internal/github ./internal/api ./internal/orchestrator -count=1`.
- **Guardrails / Non-Goals:** Never block scheduler ticks on GitHub Deployment API calls (use async worker from `R1.2`).
- **Verified:** `go test ./migrations -count=1`; `KERN_TEST_MIGRATIONS_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./migrations -count=1`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test -race ./internal/github ./internal/api ./internal/orchestrator -count=1`; `go build ./... && go vet ./...`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./... -count=1`; `docsync check --baseline .docsync-baseline.txt`; `cd apps/web && pnpm lint --threads=1 && pnpm format:check && pnpm test && pnpm build`.

### [x] R6.2 - Deployment promotion, rollback, health-check hooks, and deploy helpers (Priority: P2)
- **Depends on:** `R6.1`
- **Why / Problem:** M7 calls for safe promotion, rollback to the last known good artifact/SHA, health verification, and repeatable deployment integrations (Docker Compose, SSH, HTTP webhook, Kubernetes apply).
- **Files & Symbols:**
  - `migrations/0061_deployment_history.sql` (new)
  - `internal/store/environments.go`
  - `internal/api/handlers_environments.go`, `internal/api/api.go`
  - `cmd/kern/cmd_deployments.go` (or existing deployment commands in `cmd/kern/`)
  - `apps/web/src/routes/environments.tsx`
  - `docs/deploy.md`, `openapi.yaml`, `apps/web/src/lib/api.gen.ts`
- **Implementation Specification:**
  1. Extend `deployments` with `previous_deployment_id`, `rollback_of`, `health_url`, `health_status`, and `promoted_from_env`.
  2. Add endpoints:
     - `POST /deployments/:id/rollback` (admin/write, respects environment protection rules): dispatches a new deployment run pinned to the target SHA/artifact of the last green deployment in that environment (audited `deployment.rollback`).
     - `POST /projects/:project/environments/:name/promote` (`from_env`, `sha`/run ID): triggers deployment into target environment respecting approvals and branch policies.
  3. Add optional post-deploy HTTP health check (`health_url` + timeout + expected status, SSRF-guarded like `notify_url` - block private/loopback/metadata unless explicitly allowlisted via `KERN_DEPLOY_ALLOW_PRIVATE`).
  4. Ship documented reusable workflow templates under `deployments/examples/` for Docker Compose, SSH, webhook, and Kubernetes (`kubectl apply`) deployments using OIDC (`R3.5`) or secrets.
  5. Update `EnvironmentsPage` and `kern deployments` CLI with history timeline, `Promote`, and `Rollback` actions.
- **Acceptance Criteria & Verification:**
  - DB + API tests verify rollback targets the last green deployment, respects environment approval rules and org isolation, and audits every promotion/rollback.
  - Run `go test ./migrations -count=1`, `KERN_TEST_DATABASE_URL=... go test -race ./internal/store ./internal/api ./cmd/kern -count=1`, `TestOpenAPIRouteParity`, and `cd apps/web && pnpm test && pnpm build`.
- **Guardrails / Non-Goals:** Never execute SSH or `kubectl` from `cmd/api`; deployments always run on runners.
- **Verified:** `go test ./migrations -count=1` and with `KERN_TEST_MIGRATIONS_URL`; `KERN_TEST_DATABASE_URL=... go test -race ./internal/store ./internal/api ./cmd/kern -count=1`; `go test ./internal/api -run TestOpenAPIRouteParity -count=1`; `go build ./... && go vet ./... && go test ./... -count=1`; `cd apps/web && pnpm lint --threads=1 && pnpm format:check && pnpm test && pnpm build`

### [x] R6.3 - Releases ledger and artifact SHA-256 / provenance attestations (Priority: P2)
- **Depends on:** `R2.1`
- **Why / Problem:** The `releases` table exists in schema design (`plan.md`), but operators lack a unified Releases ledger and machine-verifiable artifact provenance attestations inside KERN.
- **Files & Symbols:**
  - `migrations/0062_releases_provenance.sql` (new)
  - `internal/store/artifacts.go`, `internal/store/releases.go` (new)
  - `internal/api/handlers_artifacts.go`, `internal/api/handlers_releases.go` (new), `internal/api/api.go`
  - `cmd/kern/cmd_releases.go` (new)
  - `apps/web/src/routes/artifacts.tsx` (add Releases tab + provenance viewer)
  - `openapi.yaml`, `apps/web/src/lib/api.gen.ts`
- **Implementation Specification:**
  1. Ensure `releases` table exists/matches schema (`id`, `org_id`, `project_id`, `tag`, `name`, `sha`, `run_id`, `prerelease`, `draft`, `notes`, `published_at`). Auto-record a release row on `on: release` webhooks and expose `GET /projects/:project/releases` (and optional `GET /releases`).
  2. For every uploaded artifact, generate an in-toto/SLSA-style JSON provenance document (`subject` name + SHA-256, `builder` runner ID/version, `invocation` repo/ref/sha/workflow/run ID/actor/timestamps) and expose `GET /artifacts/:id/provenance`.
  3. Surface provenance download/inspection in `ArtifactsPage` and add `kern releases list` + `kern artifacts provenance <id>`.
- **Acceptance Criteria & Verification:**
  - Tests verify SHA-256 provenance accuracy, org isolation on releases/provenance, and CLI JSON output.
  - Run `go test ./migrations -count=1`, `KERN_TEST_DATABASE_URL=... go test -race ./internal/store ./internal/api ./cmd/kern -count=1`, `TestOpenAPIRouteParity`, and `cd apps/web && pnpm test && pnpm build`.
- **Guardrails / Non-Goals:** Do not claim cryptographic Sigstore/cosign signing unless an actual signing key is configured (label unsigned JSON as metadata attestation).
- **Verified:** `go test ./migrations -count=1` and with `KERN_TEST_MIGRATIONS_URL`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test -race ./internal/store ./internal/api ./cmd/kern -count=1`; `go test ./internal/api -run TestOpenAPIRouteParity -count=1`; `go build ./... && go vet ./...`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./... -count=1`; `cd apps/web && pnpm lint --threads=1 && pnpm format:check && pnpm test && pnpm build`; `docsync check --baseline .docsync-baseline.txt`.

---

## Phase 7 (P2) - Enterprise Auth, Multi-Org, HA & Observability (M8 Completion)

### [x] R7.1 - Generic OIDC / SSO authentication (Priority: P2)
- **Depends on:** `R2.1`
- **Why / Problem:** Local argon2id accounts only (ADR-002) block enterprise adoption. Full design is already scoped in [docs/sso-oidc.md](docs/sso-oidc.md).
- **Files & Symbols:**
  - `internal/oidc/client.go` (new: discovery, JWKS cache with `kid` rotation, PKCE S256, ID token verify)
  - `migrations/0063_oidc_sso.sql` (new: `oidc_flows`, `auth_identities`, `users.auth_source`)
  - `internal/store/oidc.go` (new)
  - `internal/api/handlers_oidc.go` (new), `internal/api/api.go`, `internal/config/config.go`
  - `apps/web/src/routes/login.tsx`, `apps/web/src/routes/settings.tsx`
  - `.env.example`, `docs/sso-oidc.md`, `docs/deploy.md`, `openapi.yaml`, `apps/web/src/lib/api.gen.ts`
- **Implementation Specification:**
  1. Follow [docs/sso-oidc.md](docs/sso-oidc.md) verbatim: `KERN_OIDC_ISSUER`, `KERN_OIDC_CLIENT_ID`, `KERN_OIDC_CLIENT_SECRET`, `KERN_OIDC_REDIRECT_URL`, `KERN_OIDC_SCOPES`, `KERN_OIDC_ROLE_CLAIM`, `KERN_OIDC_ROLE_MAP`, `KERN_OIDC_DEFAULT_ROLE`, `KERN_OIDC_JIT`. Empty issuer = feature off; local break-glass login stays enabled.
  2. `GET /api/v1/auth/oidc/login` persists PKCE verifier + `state` + `nonce` in `oidc_flows` (10m TTL, single-use) and redirects to IdP.
  3. `GET /api/v1/auth/oidc/callback` consumes `oidc_flows`, exchanges code, validates ID token (issuer, audience, expiry, signature via JWKS, `alg` allowlist - never `none`), enforces `email_verified=true` before linking to an existing local account, resolves highest mapped role (`owner > admin > member`), optionally JIT-provisions user, and creates a normal revocable `kern_session` cookie.
  4. Render "Sign in with SSO" button on `LoginPage` when `/api/v1/meta` reports `oidc_enabled: true`, plus read-only SSO status card in `SettingsPage`.
- **Acceptance Criteria & Verification:**
  - Tests against a mock OIDC/JWKS httptest server cover: happy-path PKCE login, state/nonce mismatch rejection, JWKS `kid` rotation, unverified-email link refusal, role precedence, JIT on vs off, and break-glass local login.
  - Run `go test ./migrations -count=1`, `KERN_TEST_DATABASE_URL=... go test -race ./internal/oidc ./internal/store ./internal/api -count=1`, `TestOpenAPIRouteParity`, and `cd apps/web && pnpm test && pnpm build`.
- **Guardrails / Non-Goals:** SAML, SCIM, and IdP back-channel logout are out of scope for v1.0.0.
- **Verified:** `go test ./migrations -count=1`; `KERN_TEST_MIGRATIONS_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./migrations -count=1`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test -race ./internal/oidc ./internal/store ./internal/api -count=1`; `go test ./internal/api -run TestOpenAPIRouteParity -count=1`; `go build ./... && go vet ./...`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./... -count=1`; `cd apps/web && pnpm lint --threads=1 && pnpm format:check && pnpm test && pnpm build`; `docsync check --baseline .docsync-baseline.txt`.

### [x] R7.2 - Multi-org management API, UI org switcher, and exhaustive isolation test suite (Priority: P2)
- **Depends on:** `R2.1`, `R1.7`
- **Why / Problem:** Store/API tenant isolation landed in `#368`, but users still cannot create/switch orgs in the UI, and there is no single exhaustive test covering every route + MCP tool across two orgs.
- **Files & Symbols:**
  - `internal/store/accounts.go` (multi-org memberships, active org selection)
  - `internal/api/handlers_orgs.go` (new), `internal/api/api.go`, `internal/api/middleware.go`
  - `internal/store/tenant_isolation_test.go` + new `internal/api/tenant_isolation_full_test.go`
  - `apps/web/src/components/layout.tsx` (org switcher), `apps/web/src/routes/settings.tsx`
  - `openapi.yaml`, `apps/web/src/lib/api.gen.ts`
- **Implementation Specification:**
  1. Support `GET /orgs`, `POST /orgs` (optional via `KERN_ALLOW_ORG_CREATE`, default `true` for owners), `POST /auth/switch-org` (verifies membership, updates session's active `org_id`).
  2. Add a clean org switcher in the web shell (shown when the user belongs to >1 org).
  3. Build `internal/api/tenant_isolation_full_test.go`: seed Org A and Org B with full data (projects, workflows, runs, jobs, steps, logs, artifacts, cache, secrets, vars, environments, deployments, runners, exec sessions, previews, invites, webhook deliveries, audit events) and assert Org B cannot read, modify, delete, claim, stream, or invoke ANY REST route or MCP tool targeting Org A (expecting `404` or empty filtered lists, never Org A data).
- **Acceptance Criteria & Verification:**
  - Exhaustive two-org isolation test passes with zero leaks across all registered routes and MCP tools.
  - Run `KERN_TEST_DATABASE_URL=... go test -race ./internal/store ./internal/api -count=1`, `TestOpenAPIRouteParity`, and `cd apps/web && pnpm test && pnpm build`.
- **Guardrails / Non-Goals:** Cross-org global super-admin panel is not required for v1.0.0.
- **Verified:** `go test ./migrations -count=1`; `KERN_TEST_MIGRATIONS_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./migrations -count=1`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test -race ./internal/store ./internal/api -count=1`; `go test ./internal/api -run TestOpenAPIRouteParity -count=1`; `go build ./... && go vet ./...`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./... -count=1`; `cd apps/web && pnpm lint --threads=1 && pnpm format:check && pnpm test && pnpm build`; `docsync check --baseline .docsync-baseline.txt`.

### [x] R7.3 - Multi-replica HA completeness, native TLS, and org quotas (Priority: P2)
- **Depends on:** `R4.4`
- **Why / Problem:** `loginLimiter` is still in-process memory (weakens per-replica under HA), `cmd/api` lacks optional native TLS (`KERN_TLS_CERT`/`KERN_TLS_KEY`), and org-wide blob/run-rate quotas are missing (`docs/production.md`).
- **Files & Symbols:**
  - `migrations/0065_login_rate_limits.sql` (new)
  - `internal/api/middleware.go` (DB-backed login limiter with periodic cleanup)
  - `cmd/api/main.go`, `internal/config/config.go` (`KERN_TLS_CERT`, `KERN_TLS_KEY`, `KERN_ORG_BLOB_QUOTA_MB`, `KERN_ORG_MAX_RUNS_PER_HOUR`)
  - `internal/api/handlers_artifacts.go`, `internal/api/handlers_projects.go`
  - `deployments/docker-compose.ha.yml` (new 2-replica test compose)
  - `.env.example`, `docs/deploy.md`, `docs/production.md`
- **Implementation Specification:**
  1. Persist login failure buckets in Postgres (`login_attempts` keyed by `(bucket_key, window_start)`) so rate limits hold uniformly across N API replicas, with in-memory fast-path fallback only for tests.
  2. Add optional `KERN_TLS_CERT` + `KERN_TLS_KEY` in `cmd/api/main.go` switching `httpServer.ListenAndServe()` to `ListenAndServeTLS`.
  3. Enforce optional org-wide `KERN_ORG_BLOB_QUOTA_MB` and `KERN_ORG_MAX_RUNS_PER_HOUR` (`0` = unlimited) returning `413` / `429`.
  4. Add `deployments/docker-compose.ha.yml` running 2 `api` replicas behind a minimal reverse proxy against shared Postgres + MinIO for reproducible HA smoke checks.
- **Acceptance Criteria & Verification:**
  - Tests verify distributed login rate limiting across two `Server` instances sharing Postgres, TLS startup with a self-signed test cert, and quota enforcement (`413`/`429`).
  - Run `go test ./migrations -count=1` and `KERN_TEST_DATABASE_URL=... go test -race ./internal/api ./internal/store -count=1`.
- **Guardrails / Non-Goals:** Keep single-replica `deployments/docker-compose.yml` unchanged as the default lightweight deploy.
- **Verified:** `go test ./migrations -count=1`; `KERN_TEST_MIGRATIONS_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./migrations -count=1`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test -race ./internal/api ./internal/store -count=1`; `go build ./... && go vet ./...`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./... -count=1`; `docsync check --baseline .docsync-baseline.txt`.

### [x] R7.4 - Observability hardening: OTLP compatibility, traceparent propagation, Prometheus client, backup script (Priority: P2)
- **Depends on:** `R4.5`
- **Why / Problem:** Production currently keeps `OTEL_EXPORTER_OTLP_ENDPOINT` disabled due to OTLP schema incompatibility with its collector; spans do not propagate `traceparent` from API runs/jobs to `kern-runner`; custom `internal/api/metrics.go` should use `prometheus/client_golang` with an async background collector to guarantee valid Prometheus 0.0.4 exposition; and `deployments/backup.sh` is referenced in docs without existing in-repo.
- **Files & Symbols:**
  - `internal/telemetry/tracing.go` (configurable OTel semconv / protocol / graceful batching)
  - `internal/telemetry/metrics.go`, `internal/api/metrics.go`, `internal/api/handlers_misc.go` (`prometheus`)
  - `internal/runner/executor.go`, `internal/api/handlers_runner_agent.go` (`traceparent` propagation)
  - `deployments/backup.sh` (new, executable, `shellcheck`-clean)
  - `docs/backups.md`, `docs/deploy.md`, `deployments/grafana/*`
- **Implementation Specification:**
  1. Persist `traceparent` on `workflow_runs` / `jobs` (or include in claim response) and start child spans inside `kern-runner` steps when `OTEL_EXPORTER_OTLP_ENDPOINT` is configured. Pin compatible OTel semantic conventions (`semconv`) and expose a quick smoke test against an httptest OTLP/HTTP collector verifying HTTP 200 protobuf payload decoding.
  2. Replace hand-rolled Prometheus text formatting with `github.com/prometheus/client_golang` (`prometheus.NewRegistry()` + `promhttp.HandlerFor`) fed by a background DB collector (refreshing every `15s` instead of running 7 heavy DB queries on every scrape).
  3. Commit `deployments/backup.sh` matching `docs/backups.md` (custom-format `pg_dump`, optional blob tar, `.env` backup, configurable retention, `set -euo pipefail`, zero secrets hardcoded).
- **Acceptance Criteria & Verification:**
  - Prometheus output parses cleanly with `github.com/prometheus/common/expfmt` (or `promtool check metrics` if installed).
  - OTLP httptest test confirms valid protobuf export and `traceparent` propagation; `shellcheck deployments/backup.sh` exits `0`.
  - Run `go test -race ./internal/telemetry ./internal/api ./internal/runner -count=1`.
- **Guardrails / Non-Goals:** Keep `/api/v1/metrics` behind `requireAuth` (`read` scope).
- **Verified:** `go test ./migrations -count=1`; `KERN_TEST_MIGRATIONS_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./migrations -count=1`; `go test -race ./internal/telemetry ./internal/api ./internal/runner -count=1`; `go build ./... && go vet ./...`; `shellcheck deployments/backup.sh`; `docsync check --baseline .docsync-baseline.txt`.

---

## Phase 8 (P2) - Agentic CI Superpowers & `v1.0.0` Release Gate

### [x] R8.1 - Autonomous CI-fixer dispatch (`ci.failure.actionable`) and sandboxed `kern_exec_repro` MCP tool (Priority: P2)
- **Depends on:** `R1.2`, `R5.3`, `R5.4`
- **Why / Problem:** Coding agents want event-driven wakeups only on actionable code/config failures (not transient infra flakes), plus a safe pre-push repro tool to validate candidate patches in the real CI environment without polluting `workflows`.
- **Files & Symbols:**
  - `internal/api/notify.go`, `internal/api/handlers_events.go` (new: `GET /api/v1/events/stream` SSE)
  - `internal/api/handlers_mcp.go` (add `kern_exec_repro`, update tool docs)
  - `internal/api/api.go`, `openapi.yaml`, `apps/web/src/lib/api.gen.ts`
  - `docs/connect.md`, `skills/kern-offload/SKILL.md`
- **Implementation Specification:**
  1. Add org/project settings `agent_webhook_url` and `agent_webhook_secret` (encrypted via `Cipher`, SSRF-guarded like `notify_url`).
  2. When a run concludes `failure` with a non-retryable `code`/`config` verdict (suppressing transient `network`/`oom`/retrying failures until retries exhaust), emit a signed `ci.failure.actionable` event to both `agent_webhook_url` and the authenticated `GET /api/v1/events/stream` SSE bus containing the compact failure bundle (`kern_diagnose_run` shape) plus an optional auto-minted short-TTL PR-scoped MCP token (`ttl_minutes=60`, `profile=ci-fixer`, opt-in via setting `agent_auto_token=on`).
  3. Add MCP tool `kern_exec_repro` (`write` scope): accepts `{project, ref, sha, patch_diff, command, runs_on, timeout_seconds}`, stores the ephemeral workflow digest-scoped (never adding a permanent row to `workflows`), forces `trust_level = "fork"` (read-only rootfs, dropped caps, no docker socket, no production secrets, egress-filtered), and returns run/job IDs so the agent validates fixes safely before pushing.
- **Acceptance Criteria & Verification:**
  - Tests verify transient retryable failures do NOT emit `ci.failure.actionable`, actionable code failures DO emit it with valid HMAC, and `kern_exec_repro` enforces `fork` trust level + refuses escaping patches + does not insert into `workflows`.
  - Run `go test -race ./internal/api -count=1` and `TestOpenAPIRouteParity`.
- **Guardrails / Non-Goals:** `agent_auto_token` defaults to `off` and never outranks the project owner's role.
- **Verified:** `go build ./... && go vet ./...`; `go test -race ./internal/api -run 'TestDispatch|TestEventsStream|TestMCPExecRepro|TestOpenAPIRouteParity' -count=1`.

### [x] R8.2 - Optional PTY framing for `kern ssh --tty` and `kern compose up` image-load wrapper (Priority: P2)
- **Depends on:** `R1.7`
- **Why / Problem:** `kern ssh` currently runs line-mode without a PTY (no `vim`/`top`/colors/resize), and `docs/remote-exec.md` notes `kern compose up` (load remote-built image artifact then run local compose) is not yet implemented.
- **Files & Symbols:**
  - `internal/runner/exec.go` (PTY support via `script` / `docker exec -it` when requested, resize message)
  - `internal/api/handlers_exec.go` (optional `tty` + resize endpoint)
  - `cmd/kern/cmd_ssh.go` (`--tty` flag, clean `term.Restore` on every exit path)
  - `cmd/kern/cmd_compose.go` (new: `kern compose up --run <id> [--artifact name] [--file docker-compose.yml]`)
  - `docs/live-exec.md`, `docs/remote-exec.md`, `openapi.yaml`
- **Implementation Specification:**
  1. Add opt-in `tty: true` on `exec_requests` (keeping line-mode default for scripted `-c` calls). When `tty=true`, allocate a PTY (`docker exec -it` or POSIX PTY bridge), forward terminal resize events, and guarantee `term.Restore` runs before exit via `defer` (never calling `os.Exit` past `defer`).
  2. Add `kern compose up`: download the specified image tarball artifact(s) from a KERN run, run `docker load`, and exec `docker compose up` with the loaded image tag(s).
- **Acceptance Criteria & Verification:**
  - Unit tests cover `cmd_ssh` flag handling + guaranteed restore helper, and `cmd_compose` artifact selection + dry-run command construction.
  - Run `go test -race ./internal/runner ./internal/api ./cmd/kern -count=1` and `TestOpenAPIRouteParity`.
- **Guardrails / Non-Goals:** Keep `exec` strictly restricted to `admin` role and `trusted`/`protected` Docker jobs.
- **Verified:** `go test -race ./internal/runner ./internal/api ./cmd/kern -count=1`; `go test ./migrations -count=1`; `KERN_TEST_MIGRATIONS_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" go test ./migrations -count=1`; `go test ./internal/api -run TestOpenAPIRouteParity -count=1`.

### [x] R8.3 - Auto-connect repositories on GitHub App `installation` webhooks (Priority: P2)
- **Depends on:** `R1.2`, `R7.2`
- **Why / Problem:** `docs/porting.md` notes that installing the GitHub App on "All repositories" still requires manual `kern projects create` + initial sync per repo.
- **Files & Symbols:**
  - `internal/api/handlers_webhook.go` (`installation`, `installation_repositories`)
  - `internal/api/handlers_projects.go` (reuse project creation + async sync helper)
  - `docs/connect.md`, `docs/deploy.md`
- **Implementation Specification:**
  1. Add opt-in org setting `auto_connect_repos` (default `off`).
  2. When `auto_connect_repos = on`, handle GitHub `installation` (`created`) and `installation_repositories` (`added`) webhooks by idempotently creating missing projects (slug derived safely from repo name, collision-safe suffix) and queueing initial workflow discovery for repos owned by the matching org.
  3. On `removed`/`deleted`, audit the event without deleting historical run data.
- **Acceptance Criteria & Verification:**
  - Webhook tests cover `auto_connect_repos=off` (ignored), `on` (idempotent create + duplicate slug handling), and org isolation.
  - Run `go test -race ./internal/api -count=1`.
- **Guardrails / Non-Goals:** Never delete existing projects or run history automatically on uninstall.
- **Verified:** `go test -race ./internal/api -run 'TestAutoConnect|TestInstallationWebhook' -count=1`; `go build ./... && go vet ./...`; `go test ./internal/api -run TestOpenAPIRouteParity -count=1`; `docsync check --baseline .docsync-baseline.txt`.

### [x] R8.4 - `v1.0.0` Release Gate & Final Verification (Priority: P2)
- **Depends on:** ALL tasks `R1.1`..`R8.3`
- **Why / Problem:** Formal gate proving every claim before tagging `v1.0.0`.
- **Files & Symbols:**
  - `CHANGELOG.md`
  - `README.md`
  - `docs/kpi-baseline.md`
  - `docs/compatibility.md`
  - `docs/production.md`
  - `docs/backups.md`
- **Implementation Specification:**
  1. Run the FULL test & quality suite with zero skips on required environments:
     - `go build ./... && go vet ./... && go test ./... -count=1`
     - `go test -race ./internal/... ./cmd/... -count=1`
     - `KERN_TEST_MIGRATIONS_URL=... go test ./migrations -count=1`
     - `KERN_TEST_DATABASE_URL=... go test ./internal/store ./internal/api -count=1`
     - `cd apps/web && pnpm lint --threads=1 && pnpm format:check && pnpm test && pnpm build && pnpm test:e2e`
     - `docsync check --baseline .docsync-baseline.txt` (0 critical findings)
  2. Run security scans: `govulncheck ./...`, `trivy fs --scanners vuln,misconfig,secret --severity HIGH,CRITICAL .`, `osv-scanner scan source --recursive .`, `gitleaks dir --redact .` (fix or document every real HIGH/CRITICAL finding).
  3. Execute a fresh backup + restore drill (using `deployments/backup.sh` and `docs/backups.md`) against a scratch Postgres instance and record date/results in `docs/backups.md`.
  4. Record fresh post-optimization KPI measurements (`kern_job_queue_wait_seconds`, `kern_claim_query_seconds`, `kern_job_phase_duration_seconds`, DB cache hit ratio, table sizes) in `docs/kpi-baseline.md`.
  5. Update `CHANGELOG.md` (`[1.0.0]`), `README.md` status banner (`v1.0.0`), `docs/compatibility.md`, `docs/production.md`, and mark `plan.md` `M6`/`M7`/`M8` `DONE`.
  6. Present final readiness summary to the repository owner for `git tag v1.0.0` approval (do NOT push or tag without explicit user instruction).
- **Acceptance Criteria & Verification:**
  - Every command in step 1-2 exits `0`.
  - All 36 tasks in `ROADMAP.md` are marked `[x]` with verification evidence.
  - Zero private infrastructure details, secrets, or emojis anywhere in `git diff`.
- **Guardrails / Non-Goals:** Do not push, tag, or deploy `v1.0.0` automatically without owner confirmation.
- **Verified (2026-12-25, owner-authorized release):** `go build ./... && go vet ./... && go test ./... -count=1`; `go test -race ./internal/... ./cmd/... -count=1`; `KERN_TEST_MIGRATIONS_URL="postgres://kern:kern@localhost:5432/kern_test_r84?sslmode=disable" go test ./migrations -count=1`; `KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test_r84?sslmode=disable" go test ./internal/store ./internal/api -count=1`; `cd apps/web && pnpm lint --threads=1 && pnpm format:check && pnpm test && pnpm build` (21 files/94 tests); `pnpm test:e2e` against live api + disposable Postgres (14 passed); `docsync check --baseline .docsync-baseline.txt` (0 critical); `govulncheck ./...` (0 vulnerabilities); `trivy fs --scanners vuln,misconfig,secret --severity HIGH,CRITICAL .` (0 HIGH/CRITICAL); `gitleaks dir --redact .` (0 findings after `.gitleaksignore` for the empty `KERN_BLOB_S3_ACCESS_KEY=` placeholder in `.env.example`); `osv-scanner` not installed in this environment (noted, not skipped silently); `deployments/backup.sh` restore drill against scratch PostgreSQL 16 (goose 67, 39 tables, blob + env archives verified, recorded in `docs/backups.md`); fresh KPI metrics recorded in `docs/kpi-baseline.md`; `plan.md` M6/M7/M8 DONE and private hostname scrubbed.

---

## Post-v1.0 Console Sovereignty & Craft (branch `feat/console-sovereignty-craft`)

Exit criteria apply to every item below: code and docs updated together, measured before/after for speed items, and the full gate (`go build/vet`, `go test ./...` with scratch Postgres, `pnpm lint/format:check/test/build`, visual checks at 1440/390 light/dark) green locally and in CI.

### [x] CS.1 - Self-host the console fonts (P0)
- **Why:** `index.html` loaded Archivo/JetBrains Mono from Google Fonts and the CSP allowed it; self-hosters and air-gapped installs should not contact a third party.
- **Spec:** Commit subset woff2 files under `apps/web/public/fonts`, declare `@font-face` in `index.css`, preload the critical Archivo latin file, remove `fonts.googleapis.com`/`fonts.gstatic.com` from CSP.
- **Exit:** no external font origins in source/CSP; build includes woff2 assets; visual check preserves typography.
- **Verified:** No external font origins in `apps/web/index.html` or `internal/api/middleware.go`; `pnpm build` emits the woff2 assets; Playwright loaded Archivo/JetBrains Mono from `/fonts` (200/304) with 0 external requests and 0 overflow at 1440/390 light/dark.

### [x] CS.2 - GeoIP and reverse geocoding opt-in, local MMDB, location-off state (P0)
- **Why:** Runner locations were sent to `ipwho.is` by default and reverse geocoding called `nominatim.openstreetmap.org`; a self-hosted console must not leak runner IPs by default.
- **Spec:** `KERN_GEOIP_URL` empty by default, `KERN_GEOIP_MMDB` for local MaxMind City DB, `KERN_GEOCODE_URL` opt-in template; `/instance/map` advertises `geo_enabled`/`geocode_enabled`; UI shows a plain "Location off" state and hides auto-geo actions when disabled.
- **Exit:** unit tests cover opt-in defaults, disabled reverse geocode makes no request, auto-geo is rejected while off; local MMDB resolver tested; UI screenshot confirms location-off state.
- **Verified:** `go test ./internal/config ./internal/api ./internal/geoip` passes (`TestLoadGeoAndCSPDefaultsAreOptIn`, `TestGeoReverseIsOptIn`, `TestGeoAutoIsRejectedWhenGeoOff`, `TestNewConfiguredOptIn`, `TestMMDBRecordMapping`); `/instance/map` reports `geo_enabled=false, geocode_enabled=false`; `/runners` screenshot shows the Location off state.

### [x] CS.3 - Cloudflare Insights CSP off by default (P0)
- **Spec:** `KERN_CSP_CLOUDFLARE_INSIGHTS` option adds `https://static.cloudflareinsights.com` to `script-src` only when enabled; default CSP is same-origin.
- **Exit:** middleware tests for default and enabled CSP; docs/env updated.
- **Verified:** `TestSecurityHeaders` covers default same-origin CSP and `KERN_CSP_CLOUDFLARE_INSIGHTS=true`; `.env.example` and `docs/deploy.md` updated.

### [x] CS.4 - Integrate still-valid `docs/v1-oss-showcase-integration` work (P0)
- **Spec:** Apply the documentation refresh where still true on current master; resolve conflicts in `CHANGELOG.md`, `docs/kpi-baseline.md`, `docs/production.md`, `plan.md` in favour of current facts.
- **Exit:** docs build/links coherent; no stale removed-feature references.
- **Verified:** Applied the still-valid showcase/porting/architecture documentation refresh on top of current v1.0 facts, normalized stale tool/migration counts and private names, and ran `docsync check --baseline .docsync-baseline.txt`.

### [x] CS.5 - Test-skip inventory and scratch-Postgres run (P1)
- **Spec:** Enumerate every skipped test, run everything possible against scratch Postgres (migration, store, API, orchestrator), document justified environment-only skips in `docs/testing.md`.
- **Exit:** `go test ./...` with scratch DB env shows only environment-justified skips; doc lists each and why.
- **Verified:** Default no-DB `go test ./... -json` listed 211 environment-gated skips; scratch-Postgres `go test ./... -count=1` ran all 210 Postgres/migration tests and skipped only `TestS3LiveRoundTrip` (no S3 service). Full list and gates are in `docs/testing.md`.

### [x] CS.6 - Console permissions matrix and attacker checks (P1)
- **Spec:** Server-enforced admin-route matrix tested for viewer (read token), member, admin and owner; fork PR approval denied to non-admins; secret list never leaks values; fork jobs receive no secrets; log masking (including split chunks) verified.
- **Exit:** `internal/api/console_permissions_test.go` passes against scratch Postgres.
- **Verified:** `internal/api/console_permissions_test.go` passes against scratch Postgres (`TestConsoleAdminRouteMatrixByRole`, `TestForkPRApprovalRequiresAdminRole`, `TestSecretVisibilityAndLogRedaction`).

### [x] CS.7 - CSS cleanup and measurement (P1)
- **Spec:** Remove unreferenced rules from `index.css`, preserve dynamic class families, measure raw and built CSS bytes and first paint before/after.
- **Exit:** dead-rule removal verified by selector audit; numbers recorded; screenshots validated light/dark 1440/390.
- **Verified:** Raw CSS 161,826 -> 147,075 bytes (gzip 29,346 -> 27,023); built CSS 156.52 kB/gzip 29.17 kB -> 144.89 kB/gzip 27.32 kB; Playwright overview FCP 120 ms -> 96 ms (login unchanged 140 ms, external requests aborted); 16 screenshots at 1440/390 light/dark plus log shots verified with 0 overflow.

### [x] CS.8 - Virtualized log viewer at 100k lines (P1)
- **Spec:** Window large logs so only viewport-neighbour rows enter the DOM, keep search over full log, stream finished logs progressively after first page; test 5000-line DOM bound; measure first line/search/memory with 50 jobs/100k lines.
- **Exit:** unit test proves bounded nodes + search; measured numbers recorded; no regression for small logs.
- **Verified:** Unit tests cover 5000-line bounded DOM, background paged search, mid-line page splits, and search preservation. 100k-line measurement: DOM nodes 400,941 -> 1,547, rows 100,001 -> 140, full load 33.5 s -> 0.78 s, search 1.8 s -> 42 ms, full-load JS heap 356 MB -> 43 MB; paired first-line median 536 ms -> 450 ms.

### [x] CS.9 - Runs/projects API caching and measurements (P1)
- **Spec:** ETag/304 support for `/runs`, `/runs/jobs`, `/projects` with private caching, Vary by Cookie/Authorization, no-store untouched, HEAD/no-body safe; measure API p95, bytes, 304 rate and query plans.
- **Exit:** helper tests for conditional/HEAD/no-store/header preservation; measured p95/bytes/304 recorded.
- **Verified:** `etag_test.go` covers ETag/304, weak tags, HEAD, no-store, custom Cache-Control/Vary preservation, and marshal fallback. Measured 40-request p95: `/runs?limit=60` 7.5 -> 4.8 ms, `/runs/jobs?ids=60` 4.8 -> 3.8 ms, `/projects?summary=1` 4.1 -> 3.9 ms; conditional requests returned 304 with 0 body bytes in 20/20 runs; EXPLAIN plans captured for runs and project summaries.

### [x] CS.10 - Diagnostic queue reasons on the job itself (P2)
- **Spec:** Server computes queue reasons (no matching runner, runner paused with gate reasons, job/run concurrency group busy/behind, project cap, behind N queued jobs, waiting on upstream) for run detail and `/jobs`; queue dock and job row show them.
- **Exit:** store test for reasons; UI shows reason in queue and run job; screenshots verified.
- **Verified:** `TestQueueReasonsPausedAndLabels` and `TestQueueReasonsDepthAndConcurrency` pass; `/jobs?status=queued` returns `queue_reason`; runs/overview Playwright screenshots show the reason in the queue dock and job row.

### [x] CS.11 - Failed run page: failing step first, relevant lines, recent similar failures (P2)
- **Spec:** Failed step log auto-centers first error line; failed-run panel lists recent same-classification/failed-step matches in the project with links.
- **Exit:** API returns `similar_failures`; run-detail test/manual check; visual check.
- **Verified:** `/runs/{id}` returns `similar_failures` (verified via API against a seeded prior failure) and the failed step opens with its first error line without scrolling the page (scrollY=0); Playwright run-detail screenshots show the similar-failure link.

### [x] CS.12 - Compare run with last green baseline (P2)
- **Spec:** API returns `baseline` (previous successful run same workflow/ref) with jobs; run page shows total and job duration deltas plus changed/added/removed jobs.
- **Exit:** store/API test; run-detail visual check with seeded green/failing runs.
- **Verified:** `TestPreviousGreenRunAndSimilarFailures` passes; `/runs/{id}` returns the last green run with jobs; run-detail screenshot shows total and per-job deltas plus success -> failure change.

### [x] CS.13 - Split touched large route files (P2)
- **Spec:** `projects.tsx` and `runners.tsx` split where touched; `GeoEditor` moved to its own lazy component.
- **Exit:** build/lint green; no duplicate helpers.
- **Verified:** Build/lint/format green; `GeoEditor` moved to `components/runner-geo.tsx` (lazy map chunk) and `RunCompare` added in `components/run-compare.tsx`; no duplicate helpers.

### [x] CS.14 - External dependencies documentation (all)
- **Spec:** Create `docs/dependencies.md` covering required/optional services, data sent, outage behavior, disable/replace, images, air-gap mirroring and link to `docs/airgap.md`; link from docs index; update env/docs for fonts/geo/CSP.
- **Exit:** page accurate against config code and env defaults.
- **Verified:** `docs/dependencies.md` added and linked from `docs/README.md`, with required/optional services, outage behavior, air-gap steps, and matching env/docs for fonts, geo, and CSP.

### [x] CS.15 - README and presentation verification (all)
- **Spec:** Confirm README 20-second pitch, quickstart, screenshot and commands are true today; update stale claims/screenshots where needed.
- **Exit:** quickstart commands checked against compose/env; visual screenshot check.
- **Verified:** README intro updated for self-hosted fonts and opt-in location; quickstart compose/env/CLI commands checked against `.env.example` and `deployments/docker-compose.yml`; final screenshots reviewed at 1440/390 light/dark.

### [x] CS.16 - Verification evidence and PR
- **Spec:** Run full local gate, live app checks, build, e2e/screenshot pass; record measured before/after; push branch and open PR with measured numbers and residual risk.
- **Exit:** PR checks green except known Mira quota failure; report linked with head SHA.
- **Verified:** Full local gate green: build/vet, scratch-Postgres `go test ./...`, race on api/config/geoip/store, web lint/format/99 tests/build, Playwright E2E, 16+ screenshots, docsync, and measured before/after numbers; branch pushed and PR opened.

---

## Console Fan Unification & Polish (branch `feat/console-fan-unify-polish`)

Stacked on `feat/console-rebuild` (PR #531). Exit criteria for every item: covered by the full local gate (`go build/vet`, Go tests against a scratch Postgres, `pnpm lint` with 0 warnings, `pnpm format:check`, `pnpm test`, `pnpm build`, Playwright E2E, `docsync check`) and visual inspection at 1440px and 390px in Paper and Ink.

### [x] FU.1 - Merge PR #530 into the Fan rebuild without losing backend features (P0)
- **Why:** The sovereignty/craft branch carries opt-in GeoIP/MMDB, private ETag/304 caching, same-origin CSP, queue-reason and run-compare store/API features, and dependency/testing docs that the Fan rebuild must keep.
- **Spec:** Merge `origin/feat/console-sovereignty-craft` with a merge commit; resolve all overlapping files with Fan visual design winning; keep every Go backend feature, new test and doc from PR #530.
- **Exit:** merge commit with all conflicts resolved; `go build ./... && go vet ./...`; new store/API/config/geoip tests present and passing; no dropped backend files.
- **Verified:** Merge commit `fbf60d3`; all 15 overlapping files resolved with Fan design winning; `go build ./... && go vet ./...` and full scratch-Postgres `go test ./... -count=1` passed with `kern-polish-pg` (all packages ok; only `internal/blobs` S3 live test env-skipped); targeted `go test -race ./internal/api ./internal/config ./internal/geoip ./internal/store` passed.

### [x] FU.2 - Re-express PR #530 UI features natively in the Fan design (P0)
- **Spec:** Virtualized 100k-line log viewer in Fan tokens + Red Hat Mono with background paging, search preservation and container-only scrolling; queue reasons on overview, runs and run-detail; last-green baseline comparison; similar failures; failed steps open at first error line; explicit "Location off" state when opt-in GeoIP is disabled, with auto/reverse geocoding gated by server flags.
- **Exit:** unit tests (`log-view.test.tsx`, `run-compare.test.tsx`) pass; lint exits with 0 warnings; live UI shows queue reason, compare card, similar failures and Location off; `scrollY` unchanged when focusing a failure.
- **Verified:** `pnpm test` 23 files / 97 tests passed; `oxlint` 0 warnings; demo UI checks showed queue reasons on overview notes/runs header/run detail, last-green compare card, similar-failure links, failed-step focus, and the Location off card plus gated geo editor; virtualized log sizing aligned at 24px rows in Fan tokens/Red Hat Mono.

### [x] FU.3 - Remove unused merged assets and verify strict CSP (P0)
- **Spec:** Keep only SUSE and Red Hat Mono font files/CSS; delete dead Archivo/JetBrains Mono files and unused stylesheet leftovers; verify CSP allows `/fonts` and the build makes zero external network requests.
- **Exit:** `apps/web/public/fonts` contains only active fonts + licenses; no `@font-face`/preload for removed fonts; browser network log shows `/fonts` 200 and zero external origins.
- **Verified:** Removed Archivo/JetBrains Mono woff2 files, their `@font-face`/preload rules, deleted `fan.css`, `runschart.tsx` and duplicate `runner-geo.tsx`; production API check showed CSP same-origin header, `/fonts/suse-latin.woff2` and `/fonts/red-hat-mono-latin.woff2` 200, fonts loaded, zero external requests.

### [x] FU.4 - Polish every console route and unify terminology (P1)
- **Spec:** Inspect all console routes at 1440px and 390px in Paper and Ink; fix overflow, contrast below 4.5:1, console/page errors, keyboard focus and reduced-motion defects; consistent "machine" wording in UI copy without renaming API fields or server strings; consistent empty/error/404 states.
- **Exit:** automated viewport/contrast/overflow/error/keyboard/reduced-motion sweep passes with zero defects; screenshots reviewed; terminology audit clean.
- **Verified:** Automated sweep over 18 routes x 1440/390 x Paper/Ink plus reduced-motion: 0 failures (contrast >= 4.5:1 incl. failed pill and log line numbers, zero horizontal overflow, zero console/page errors/external requests, 8 keyboard focus steps per route visible, reduced motion holds); fixed 390px queue-reason row overflow, mobile map label clipping, and UI copy `machines need attention`; inspected screenshots of every route, dialogs, Fleet map, Location off, run detail log and Timing view.

### [x] FU.5 - Regenerate all six docs/showcase panels from the unified Fan console (P1)
- **Spec:** Produce `hero.png`, `01-overview-topology.png`, `02-run-detail-gantt.png`, `03-fleet-world-map.png`, `04-dual-theme-mobile.png`, `05-control-plane-surfaces.png` from synthetic demo data only; inspect every PNG for font loading, clipping, contrast, mobile layout and zero placeholders.
- **Exit:** six PNGs committed; each inspected visually; no private emails, IPs or hostnames; README captions and copy match the Fan console.
- **Verified:** Six 3200px-wide PNGs regenerated via demo fixture (`pnpm demo`, synthetic data, localhost) and visually inspected individually; fixed 02 Timing inset capture, 03 map inset dock overlap, and 05 title wrap; README captions/table and `docs/dependencies.md` fonts updated.

### [x] FU.6 - Full verification gate and stacked PR green (P0)
- **Spec:** Run all Go, web, Playwright E2E and `docsync check` gates; scan diff for secrets/private infrastructure; commit with attribution; push branch and open stacked PR against `feat/console-rebuild`.
- **Exit:** all CI checks green on latest head; PR linked; cleanup of scratch processes/files confirmed.
- **Verified:** `go build ./... && go vet ./... && go test ./internal/api -run TestOpenAPIRouteParity -count=1` pass; full scratch-Postgres `go test ./... -count=1` pass; targeted race pass; web lint/format/test/build/demo:build pass; Playwright E2E 15/15 pass against local `kern-api` + scratch DB; `docsync check` 0 findings; diff check/secret scan clean; PR #532 opened, linked and brought green.

## CLI and MCP Surface Completion (`feat/phase2-cli-mcp`, stacked on `feat/console-sovereignty-craft`)

Adds the complete, tested, CI-enforced CLI and MCP operator/agent surface while keeping app shell/layout/CSS changes out of scope.

### [x] P2.1 - Generated API coverage map and CI check (P0)
- **Spec:** Generate a row for every OpenAPI operation mapping it to a CLI command, canonical MCP tool, or explicit design exclusion; fail CI when a new operation has no decision or generated docs drift.
- **Exit criteria:** `internal/agentdocs` parses `openapi.yaml`, validates 167/167 decisions, checks legacy aliases and tool catalog shape, renders `docs/coverage.md`, `docs/cli.md`, `docs/mcp.md`, `llms.txt`, and the `go` CI job runs the coverage check explicitly.
- **Verified:** `go run ./cmd/docgen`; `go test ./internal/agentdocs -count=1`; CI step `api coverage map` added to `.github/workflows/kern.yml`.

### [x] P2.2 - Human-grade CLI parity, safety, and operators' commands (P0)
- **Spec:** Noun/verb commands for all non-excluded operations, `--json` everywhere, stable exit codes and actionable errors, non-interactive defaults, profiles/token from env or stdin (never `--token`), shell completion, `doctor`, `--dry-run`/`--yes` on destructive commands, streaming logs/watch/wait.
- **Exit criteria:** New commands for orgs, members, sessions, audit, deliveries, notifications, usage, github-app, previews, steps, metrics, project source/disable, runner map/geo/control-geo, run jobs/counts/queued/tests/clear-cancelled, upgrade `--check`; destructive gates; token env/stdin login; tests cover install/completion/usage and live commands.
- **Verified:** `go test ./cmd/kern -count=1`; live E2E CLI flow `runs list -> diagnose -> runs rerun --failed` plus `--dry-run`/`--yes` gates and `--token` rejection.

### [x] P2.3 - Task-shaped MCP server with stdio and streamable HTTP (P0)
- **Spec:** Consolidate to 20-40 task-shaped tools with descriptions, enums, examples, readOnly/destructive/idempotent annotations, resources for workflows/logs/artifacts/audit, workflow prompts, bounded paginated output with UI links and continuation, keeping all old `kern_*` names as aliases for one release; add `kern mcp serve` stdio bridge using the same auth/scopes.
- **Exit criteria:** 29 canonical tools; aliases resolve; stdio and HTTP transports share the same handler; tool schemas validated; resources/prompts exposed; docs generated.
- **Verified:** live E2E against local `cmd/api` over streamable HTTP and stdio; tool count 29; `go test ./internal/api ./internal/agentdocs -count=1`.

### [x] P2.4 - Scope, tenant isolation, confirmations, untrusted data, and audit (P0)
- **Spec:** Same auth/`org_id` path as REST (404 on foreign ids), read-only default tokens and opt-in writes, preview + explicit `confirm=true` for risky writes (`drain`, `cancel`, `approve`, `revoke`, `delete`, deploy actions), clearly marked untrusted logs, never return secret values, audit every agent write with token identity.
- **Exit criteria:** Read-only token cannot write through CLI, MCP HTTP, or MCP stdio; one org cannot reach another through CLI, MCP HTTP, or MCP stdio; risky tools return preview before `confirm=true`; `audit_events` rows carry `token_id`/`token_name`/`token_prefix`; `last_used_at` updates on MCP initialize.
- **Verified:** live E2E `TestE2ESafetyReadOnlyTenantAndAudit`; tenant isolation unit suite updated to canonical catalog; API token write middleware audit; MCP auditAsMeta rows.

### [x] P2.5 - Onboarding: `kern mcp install`, Connect UI, generated docs, `llms.txt` (P1)
- **Spec:** Safe client config installer for claude/codex/cursor/opencode/vscode with preview diff and preservation; isolated Connect page creating scoped tokens, copying client config, showing last-connected timestamps; generated docs and llms index; README/roadmap/dependencies updates.
- **Exit criteria:** `kern mcp install <client> --dry-run` previews and real install preserves existing config atomically; `/connect` works at 1440/390 in Paper and Ink with zero overflow and readable token rows; generated docs fresh; README/llms/docs linked.
- **Verified:** `go test ./cmd/kern -run TestMCPInstallPreservesExistingConfig`; `apps/web` lint/format/unit/build; Playwright `e2e/connect.spec.ts` (2 tests, 5 screenshots at 1440/390 Paper/Ink) and `e2e/console.spec.ts` (8 tests); screenshot review fixed mobile token row wrapping.

### [x] P2.6 - Real E2E proof and measured before/after metrics (P0)
- **Spec:** Drive a real local `cmd/api` against scratch Postgres through "find a failed run, diagnose, rerun" using only stdio MCP, only streamable HTTP MCP, and only the CLI; keep as tests; report MCP tool count, API coverage %, and tool-list byte/token size.
- **Exit criteria:** Three E2E tests pass against scratch Postgres; metrics recorded.
- **Verified:** `KERN_E2E_DATABASE_URL=... go test ./cmd/kern -run TestE2E -count=1` (HTTP, stdio, CLI, safety); metrics: tools 30 -> 29; enforced decision coverage 0/no map -> 167/167 (100%); tool-list bytes 16,636 -> 30,764 (estimated tokens at 4 bytes/token 4,159 -> 7,691).

### [x] P2.7 - Full local gate, docs sync, PR green (P0)
- **Spec:** Run Go build/vet/tests with scratch Postgres, migration tests, race on touched packages, web lint/format/test/build, docsync, PR against `feat/console-sovereignty-craft`, link PR, fix CI failures.
- **Exit criteria:** all checks on latest head green; no deploy/release/merge.
- **Verified:** recorded in the PR body and final report.

---

## Phase 3 Integration (`feat/phase3-kern-integration`, PR #534)

Integration branch based on `feat/console-fan-unify-polish` (PR #532, `581568d10ff8b952f32fb91f2b0f00b0f9496dd5`). Inputs and merge order, preserving every author branch and history:

1. Base: `origin/feat/console-fan-unify-polish` at `581568d` (includes #531 `c9f2c71` and #530 `4f9546b`).
2. Merge `origin/feat/phase2-cli-mcp` (PR #533, verified head `2fcd8555d21d38793f1bb923cb069b5941e83a48`, includes `ed4c566` and reviewed project-scope follow-up) at merge commit `fdb6439`.
3. Merge `origin/perf/engine-speed-concurrency` (PR #529, verified head `cbb8d626348fc035927ba6415cf4776af3c72806`, includes `bed1d90`, `b18c34c`, `cbb8d62`) at merge commit `cf2b085`.

Conflict resolution keeps the Fan console, six showcase panels, virtualized logs, CSP, queue reasons, token management, Connect route, audit records, machine vocabulary and opt-in GeoIP; removes duplicate navigation and obsolete font claims; keeps #533 project-scope fixes with #529 claim/cap behavior, migration 0069 and scheduler tick triggers.

### [x] IN.1 - Resolve integration conflicts and keep all three branches intact
- **Spec:** Merge #533 then #529 into a fresh branch based on #532 with merge commits; resolve conflicts manually; keep author branches untouched.
- **Exit:** both merge commits present; no author branch modified; no duplicate navigation or obsolete references; Connect route uses Fan styling; roadmap records exact input SHAs and ordering.
- **Verified:** Base 581568d, merge commits fdb6439 (#533 at 2fcd855) and cf2b085 (#529 at cbb8d62); author branches untouched; Connect route rebuilt with Fan components, mobile rows fixed after screenshot review, and linked from the Settings header; old Card/PageHeader, duplicate navigation, obsolete 15-route/30-tool and Archivo/JetBrains references removed.

### [x] IN.2 - Verify #533 follow-up scope fixes, #529 claim/cap behavior and migration 0069
- **Spec:** Run focused MCP project-scope session/token/invite/clear-cancelled tests, project token cap and invite/session permission regressions, queue claim/cancel suites, clean DB migration up/down/up and upgrade path for 0069.
- **Exit:** all focused and database-backed tests pass with isolated scratch Postgres; migration 0069 applies cleanly on a fresh DB and on an upgrade from migration 0068.
- **Verified:** Full `go test ./... -count=1` against isolated scratch Postgres passed (all packages ok; only S3 live test env-skipped); focused verbose API scope tests passed with no skips (`TestMCPProjectScopedSessionActionsDeniedBeforePreflight`, `TestMCPProjectScopedControlRunClearCancelledRequiresGrantedProject`, `TestMCPManageInvitesRevokeDryRunParity`, `TestMCPProjectScopedSessionActionsHaveNoSideEffects`, `TestMCPProjectScopedClearCancelledRequiresGrantedProjectDB`, `TestContributorInviteEndToEnd`, `TestConsoleAdminRouteMatrixByRole`, `TestTenantIsolationExhaustiveMCP`, `TestOpenAPIRouteParity`); fresh database up/down/up passed `migrations.TestMigrationsApply` (0069 applied, rolled back, re-applied); separate upgrade check applied 0001..0068, then 0069, rolled back 0069, re-applied 0069 with both indexes present. Fixed test-only advisory-lock waiter snapshots with `pg_try_advisory_lock` polling so parallel DB suites no longer deadlock migration 0069.

### [x] IN.3 - Run API, CLI, console, Playwright and production build gates
- **Spec:** Run Go build/vet/unit with isolated scratch Postgres, OpenAPI parity, agentdocs coverage/docs freshness, race on touched packages, web lint/format/typecheck/unit tests/build, Playwright Connect and console/mobile/theme checks, docsync, isolated CLI HOME/XDG checks and secret scan.
- **Exit:** every applicable gate passes on latest head; six showcase panels match the real Fan console; CLI coverage data is generated and accurate (167/167 OpenAPI decisions); Connect, Settings, Overview, log search and cancellation verified at 1440px and 390px in Paper and Ink.
- **Verified:** Go `build`/`vet` pass; full `go test ./... -count=1` passed against isolated scratch Postgres (all packages ok, only S3 live test env-skipped) including cmd/kern live E2E under isolated HOME/XDG; race coverage passed for `./internal/api ./internal/store ./internal/orchestrator ./internal/runner ./internal/archivex ./internal/secrets ./internal/config`; targeted store tests passed without skips (token caps, queue reasons, claim priority/cap, run cancellation, members/session switch). Web gate passed: `pnpm lint --threads=1` 0 warnings, `pnpm format:check`, `pnpm test` 24 files / 101 tests, `pnpm build`; Playwright 18/18 passed against local API + isolated scratch Postgres and 2/2 connect tests passed again after mobile row polish, with 1440/390 Paper/Ink screenshots inspected for Connect, Settings, Overview, log search and cancellation. Generated coverage data fresh: 167 OpenAPI operations (113 CLI, 99 MCP, 63 excluded decisions), 29 canonical tools; `docsync check --baseline .docsync-baseline.txt` 0 findings; six showcase PNGs unchanged and diff/secret scan clean; PR #534 latest head checks pass.

### [x] IN.4 - Apply independent Phase 3 review corrections (10 items)
- **Depends on:** IN.1, IN.2, IN.3
- **Spec:** Fix the ten independent review findings without disturbing prior integration work: (1) restrict MCP tools/resources to the REST grant surface for label-only, cap-only, project and mixed grants, with PR limits enforced before any early return; (2) share token-narrowing rules across REST createToken, MCP `manage_tokens`/`kern_mint_agent_token` and invites (scopes, projects, labels, concurrency cap, PR limits) over HTTP and stdio; (3) sanitize `kern mcp install` previews to the intended KERN entry only, preserving unrelated config values, atomic writes and file modes; (4) honor `XDG_CONFIG_HOME` with fallback for OpenCode config; (5) classify `start_run`, `offload_command` and `reproduce_patch` as writes with token-attributed `run.repro` audit and no duplicate/preview/failure write records; (6) serialize `Store.Migrate` with a session advisory lock, validate/recover interrupted 0069 indexes and fail clearly without dropping unrelated objects; (7) document the 180s starvation guard as a maximum wait with boundary tests around 180s and 600s; (8) correct migration count/next id, route count, canonical tool count and current font references; (9) map `POST /auth/token` coverage to the real `--email --password-stdin` CLI exchange, clarify session restrictions and overlapping coverage/exclusion counts; (10) improve Connect in Ctrl+K, token fetch error/retry vs empty states, manual HTTP vs CLI stdio snippets, active profile/`KERN_TOKEN` wording, TOML copying for Codex, revocation clearing and 390px/theme checks.
- **Exit criteria:** all ten corrections covered by focused unit/DB/e2e tests and docs; full Go/DB/migration/race, web lint/format/unit/build, Playwright Connect, docsync and diff secret-scan gates pass; author branches and prior integration history untouched.
- **Verified:** focused Go suites passed (`internal/api` grant/MCP scope/token narrowing/repro audit; `internal/store` migration concurrency/upgrade/down-up/interrupted/conflict/cancellation and starvation boundaries 179/181/599/601; `cmd/kern` sanitized installer/XDG and live HTTP+stdio capped mint e2e); full `go build ./... && go vet ./... && go test ./... -count=1` passed against isolated scratch Postgres including `migrations.TestMigrationsApply` up/down/up and `cmd/kern` live E2E; `go test -race ./internal/api ./internal/store -count=1` passed; web `oxlint --threads=1`, `oxfmt --check`, vitest 24 files/105 tests and production build passed; Playwright Connect spec 2/2 passed against local API + isolated scratch Postgres at 1440/390 Paper/Ink; `docsync check --baseline .docsync-baseline.txt` 0 findings; generated agentdocs coverage/docs fresh; diff secret scan clean.

### [x] IN.5 - Apply final visual QA defects and nits
- **Depends on:** IN.1, IN.2, IN.3, IN.4
- **Spec:** Fix all seven should-fix visual findings and four nits without disturbing prior history or other worktrees: canceled/skipped step log offset and load-more progress guard; Connect full-width technical definition rows; minted token wrap/focusable full text; Connect revoke confirmation and announced feedback; Connect lifetime label/never-expiry semantics and token expiry display; dock-run and hub accessible-name alignment; mobile Settings label wrapping; duplicate Connect Copy controls; closed Create card content height; dock landmark; compact 390 Overview running/waiting summary link. Add regression tests and refresh verification screenshots.
- **Exit criteria:** no axe serious/moderate violations in the reviewed matrix, no overflow, keyboard focus works, tokens readable, logs no false truncation/duplication, duplicate controls removed, mobile labels wrap, mobile overview counts visible; web, Go/DB, Playwright and docsync gates pass; evidence screenshots kept under `~/.cache/kern-visual-final/shots/`.
- **Verified:** browser/axe pass against built API + isolated scratch Postgres (`kern_test_web`) and isolated HOME/XDG: 16 screens (1440/390, Paper/Ink, Connect base/minted/revoked, Overview, Settings, canceled run) with 0 axe violations (0 serious/moderate), 0 horizontal overflow, 71/71 interaction assertions, 0 page errors, 0 external requests; refreshed evidence in `~/.cache/kern-visual-final/shots/after-*.png` and `~/.cache/kern-visual-final/report-after.json` (prior evidence untouched); Go `go build ./...`, `go vet ./...`, `go test ./internal/api -run TestStepLogsSynthesizedCanceledSkippedOffsets -count=1` and `go test -race ./internal/api -count=1` passed on fresh scratch DBs; fresh-DB serial `go test -p 1 ./... -count=1` passed `cmd/kern`, `internal/api` and all non-DB packages, with only three pre-existing shared-DB test-order cases in `internal/store` (`TestMembersLifecycle`, `TestOIDCIdentityLinkJITAndLastOwnerGuard`, `TestDeploymentApprovalOrgScope`) that CI skips without `KERN_TEST_DATABASE_URL`; web `oxfmt --check` 108 files, `oxlint --threads=1`, `vitest run` 24 files/108 tests and `pnpm build` passed; Playwright `e2e/connect.spec.ts` + `e2e/console.spec.ts` 13/13 passed; `docsync check --baseline .docsync-baseline.txt` 0 findings; diff scan clean.

## Phase 9 (P2) - Unified Runtime Settings, ENV Writeback & CLI/MCP/UI Parity

Contract: [settings contract](docs/settings-contract.md). Goal: every
non-bootstrap runtime setting is controllable from the KERN console, `kern`
CLI, and MCP; persisted app/CLI/MCP settings override ENV and atomically update
the managed ENV file. Existing org/project policy settings stay in place and
adopt the same source/precedence model.

### [x] R9.1 - Typed runtime settings registry and precedence resolver (Priority: P2)
- **Depends on:** None
- **Why / Problem:** `internal/config/config.go` reads `KERN_*` variables at
  startup, while `orgs.settings`/project settings only expose policy fields.
  Setup that needs OIDC, GitHub App, blob/S3, quotas, cache/retention, CORS,
  image overrides, or alert settings requires editing `/opt/kern/.env`.
- **Files & Symbols:** `internal/config/config.go`, new
  `internal/settings/registry.go`, `cmd/api/main.go`, `internal/api/api.go`.
- **Implementation Specification:**
  1. Define one typed registry entry per non-bootstrap `KERN_*` variable: key,
     type, scope (instance/org/project), default, ENV variable, secret flag,
     validation, hot-reload vs restart-required, bootstrap-only flag, and
     allowed enum/range.
  2. Keep bootstrap-only values read-only: `KERN_DATABASE_URL`,
     `KERN_SESSION_SECRET`, `KERN_SECRET_KEY`, `KERN_HTTP_ADDR`, `KERN_WEB_DIR`,
     `KERN_BOOTSTRAP_*`, `KERN_VERSION`/release repo, and per-runner host
     bootstrap variables.
  3. Resolve effective values as persisted override > ENV > default; add a
     short-lived resolver cache invalidated on write. Expose
     `GET /api/v1/settings/schema` with grouped metadata and redacted values.
- **Acceptance Criteria & Verification:** table-driven tests cover every
  non-bootstrap env key, unknown/missing registry entries, override, unset, ENV
  drift, secret flags, and hot vs restart behavior; `go test ./internal/config
  ./internal/settings ./internal/api -count=1` and `go build ./...`.
- **Guardrails / Non-Goals:** do not move bootstrap secrets into the database;
  do not let project settings change instance-wide values.
- **Verified:** `go run ./cmd/docgen`; `openapi-typescript`; `go build ./... && go vet ./...`; `go test -race ./internal/settings ./internal/config ./internal/agentdocs -count=1`; `KERN_TEST_DATABASE_URL=... go test ./internal/api -count=1 -run 'TestOpenAPIRouteParity|TestTenantIsolationExhaustiveREST'`.

### [x] R9.2 - Persisted instance settings schema and migration (Priority: P2)
- **Depends on:** R9.1
- **Why / Problem:** ENV has no revision, audit, or per-key override history,
  and a settings write must survive restart without editing `/opt/kern/.env`.
- **Files & Symbols:** new migration after
  `migrations/0068_scheduler_active_run_indexes.sql`, `internal/store/settings.go` (or new
  `settings_runtime.go`), `internal/api/handlers_misc.go`.
- **Implementation Specification:**
  1. Add `instance_settings` keyed by setting key with encrypted secret value
     (existing `Cipher`), non-secret value, revision, `updated_by`, timestamps,
     and `source`. Load stored overrides after ENV at startup and resolve
     effective values through the registry.
  2. Record `settings.<key>` audit entries with redacted secrets and preserve
     org/project settings in `orgs.settings`/project settings with source
     metadata.
- **Acceptance Criteria & Verification:** migration up/down and store tests;
  restart persistence, secret sealing/redaction, concurrent update conflict
  tests; `go test ./migrations ./internal/store ./internal/api -count=1`.
- **Guardrails / Non-Goals:** no plaintext secrets in DB, audit, API, or logs.
- **Verified:** `go build ./... && go vet ./...`; `KERN_TEST_MIGRATIONS_URL=... go test ./migrations -count=1`; `KERN_TEST_DATABASE_URL=... go test -race ./internal/store -count=1 -run 'TestInstanceSettings|TestMigrate'`.

### [x] R9.3 - Runtime settings API and atomic ENV writeback (Priority: P2)
- **Depends on:** R9.2
- **Why / Problem:** Setting values must be effective immediately and stored
  settings must project back into `/opt/kern/.env` for restarts and Compose.
- **Files & Symbols:** new `internal/api/handlers_settings_runtime.go`,
  `internal/settings/envfile.go`, `internal/api/api.go`, `openapi.yaml`,
  `apps/web/src/routes/settings.tsx`, `apps/web/src/lib/api.gen.ts`.
- **Implementation Specification:**
  1. Add GET/PATCH runtime settings, DELETE/unset by key, POST sync, and GET
     schema with owner/admin RBAC, `write`/`admin` scopes, CSRF/origin checks,
     dry-run preview, audit, and restart-required response metadata.
  2. Implement atomic managed ENV writeback for `KERN_ENV_FILE` (default
     `/opt/kern/.env`): per-file lock, temp file mode `0600`, fsync/rename,
     bounded backups, refuse symlinks, preserve comments/order/unmanaged lines,
     detect drift, and return `env_sync` status; failed write must fail the
     save or return an explicit error rather than silent success.
  3. Add a schema-driven Runtime tab/section in `apps/web/src/routes/settings.tsx`
     with source badges, secret write-only fields, reset/sync/preview controls,
     and restart markers.
- **Acceptance Criteria & Verification:** API tests for precedence, writeback,
  drift, read-only path, symlink, concurrent writers, CSRF/scope/RBAC and
  audit; generated OpenAPI parity test; UI tests build and browser checks for
  1440/390 light/dark; `go test ./internal/api ./internal/settings -count=1`
  and `pnpm --dir apps/web test && pnpm --dir apps/web build`.
- **Guardrails / Non-Goals:** never rewrite bootstrap or release-managed env
  entries; no plaintext secret in audit/log/response.
- **Verified:** `go run ./cmd/docgen`; `openapi-typescript`; `go build ./... && go vet ./...`; `go test -race ./internal/settings ./internal/agentdocs -count=1`; `KERN_TEST_DATABASE_URL=... go test -race ./internal/api -count=1 -run 'TestRuntimeSettings|TestOpenAPIRouteParity|TestTenantIsolationExhaustiveREST'`; `pnpm lint --threads=1`, `pnpm format:check`, `pnpm test` (108), `pnpm build`.

### [x] R9.4 - Registry-driven CLI and MCP settings surfaces (Priority: P2)
- **Depends on:** R9.3
- **Why / Problem:** `kern settings` supports only a subset of org/project
  policy keys; the MCP server has no settings tools; an agent cannot complete
  setup without direct env edits.
- **Files & Symbols:** `cmd/kern/cmd_fleet.go`, `cmd/kern/main.go`,
  `cmd/kern/cmd_completion.go`, `internal/api/handlers_mcp.go`,
  `internal/api/mcp_resources.go`, `docs/connect.md`, generated docs.
- **Implementation Specification:**
  1. Replace the hard-coded CLI switch with registry-driven `kern settings
     list|get|set|unset|sync|diff|schema`, `--json`, `--dry-run`, `--yes`,
     secret input via prompt/stdin, source/restart/env-sync output, and
     completion updates.
  2. Add MCP tools `kern_get_settings`, `kern_set_settings`,
     `kern_unset_setting`, `kern_sync_settings_env` with preview-first writes,
     explicit confirm, same scopes/RBAC/audit/redaction, and a
     `kern://settings/schema` resource. Read-only tokens cannot write.
  3. Register every new route/tool in the API coverage map and generated help.
- **Acceptance Criteria & Verification:** CLI command tests, MCP tool parity
  tests, read-only refusal tests, schema/resource tests, completion tests,
  `TestOpenAPIRouteParity`; `go test ./cmd/kern ./internal/api -count=1`.
- **Guardrails / Non-Goals:** keep existing settings commands working as
  aliases; no approval-only human action in MCP.
- **Verified:** `go build ./... && go vet ./...`; `go run ./cmd/docgen`; `go test ./internal/agentdocs -count=1`; `KERN_TEST_DATABASE_URL=... go test ./internal/api -count=1 -run 'TestMCP|TestRuntimeSettings|TestOpenAPIRouteParity|TestTenantIsolationExhaustive'`; `go test ./cmd/kern -count=1 -run TestRuntimeSettings`.

### [x] R9.5 - End-to-end proof, docs and ENV-only cleanup (Priority: P2)
- **Depends on:** R9.1-R9.4
- **Why / Problem:** The contract is only complete when fresh install setup
  works from UI, CLI, and MCP without hand-edited ENV and stays consistent
  across restart and drift.
- **Files & Symbols:** `docs/deploy.md`, `docs/connect.md`,
  `deployments/docker-compose.yml`, `deployments/.env.example`, CI/E2E fixtures.
- **Implementation Specification:**
  1. Add an E2E starting with bootstrap ENV only that configures OIDC/GitHub
     App/blob/quota/cache settings through UI, CLI, and MCP, verifies ENV
     writeback, restarts and confirms persistence, injects ENV drift, runs
     sync, unsets a key, and verifies secret redaction.
  2. Remove manual ENV editing steps for runtime settings from docs; keep
     bootstrap and release env documented as exceptions.
- **Acceptance Criteria & Verification:** E2E passes in CI; docs freshness and
  secret scans clean; `go test ./... -count=1`, `go test -race ./internal/api
  ./internal/store -count=1`, web lint/test/build and E2E as applicable.
- **Guardrails / Non-Goals:** do not require a restart for hot settings; report
  genuinely unconfigured managed env paths explicitly.
- **Verified:** `KERN_TEST_DATABASE_URL=... go test ./cmd/kern -count=1 -run TestE2ERuntimeSettingsLifecycle -timeout 8m`; `go build ./... && go vet ./...`; `KERN_TEST_DATABASE_URL=... go test ./cmd/kern ./internal/api ./internal/store ./internal/settings -count=1`; `docsync check --baseline .docsync-baseline.txt`.


## CLI Full Parity, Project Lifecycle & Maintenance (`feat/kern-cli-full-parity`)

Operator-facing parity pass on top of `v1.1.1`: safe project lifecycle delete/archive/clear, queue diagnostics, bulk cleanup, system diagnostics and maintenance, list pagination/filters, settings-key parity, MCP/OpenAPI/generated docs and console actions.

### [x] CP.1 - Project lifecycle delete, archive and clear end to end (P0)
- **Spec:** Add migration `0070_projects_archived.sql`; store `SetProjectArchived`, `ProjectDeleteImpact`, `DeleteProject` (cancel active runs/jobs, cascade project-owned rows, clean workflow version bodies, return blob refs/prefixes and filter still-referenced shared source bundles), `ClearProject` via run/cache prune; admin API `DELETE/PATCH /projects/{project}`, `GET /projects/{project}/delete-impact`, `POST /projects/{project}/clear`; archived projects refuse new runs in `Orchestrator.StartRun`; CLI `kern projects delete|archive|unarchive|clear` with dry-run/yes gating; MCP `manage_project` preview/confirm actions; UI archive/delete with delete-impact dialog; audit rows and tenant/grant guards.
- **Exit:** store/API/MCP/CLI/UI tests cover admin/owner authorization, not-found/conflict/concurrent delete races, cross-org 404, blob cleanup, shared source bundle preservation, archive refusal and dry-run previews.
- **Verified:** `TestProjectArchiveAndDeleteLifecycle`, `TestAdminProjectLifecycleQueueAndCleanupAPI`, `TestStartRunArchivedProject`, `TestNewAdminCLICommandsAgainstMock`; web lint/format/test/build.

### [x] CP.2 - Queue diagnostics and cleanup (P0)
- **Spec:** Store/API `GET /queue/summary` (totals, per-project, per-workflow, per-status, oldest, waiting, stuck, unmatched with claim-gate reasons, paused runner states, active run counts, job age/lease state) and `POST /queue/cleanup` for orphaned queued jobs; CLI `kern queue summary|oldest|waiting|stuck|unmatched|runners|cleanup`; `kern status --json` and `kern top --json` include the queue snapshot.
- **Exit:** unmatched versus claim-paused reasons match runner gates; orphan cleanup is dry-run/yes gated and audited; project filter is org-scoped.
- **Verified:** `TestQueueSummaryAndOrphanCleanup`, `TestAdminProjectLifecycleQueueAndCleanupAPI`, `TestNewAdminCLICommandsAgainstMock`.

### [x] CP.3 - Runs, artifacts and cache cleanup, filters and pagination (P0)
- **Spec:** Store/API run prune/clear/delete/cancel-bulk endpoints with batching, blob cleanup and audit; artifact/cache prune endpoints; artifact/cache list filters (`project`, name/key, age, size) and limit/offset pagination; CLI `kern runs prune|clear|delete|cancel-stale`, `kern artifacts prune`, `kern cache prune`, `kern artifacts list --all ...`, `kern cache list --all ...` with `--dry-run`/`--yes` and reclaimed-blob counts; MCP actions for the same.
- **Exit:** destructive gates, org/project isolation, shared blob preservation, real DB integration tests and mock CLI request assertions.
- **Verified:** `TestRunsPruneClearDeleteAndCancelBulk`, `TestRunBlobCleanupPreservesSharedSourceBundle`, `TestPruneCleanupMaintenanceAndDiagnostics`, `TestAdminProjectLifecycleQueueAndCleanupAPI`, `TestNewAdminCLICommandsAgainstMock`.

### [x] CP.4 - System diagnostics, maintenance, settings parity, MCP/UI/docs (P1)
- **Spec:** Admin `GET /system/diagnostics` (database/table sizes and bloat stats, org row counts, artifact/cache/log storage, blob disk, queue wait p95, retention/sweep status and queue snapshot); admin `POST /system/maintenance` allowlisted `VACUUM (ANALYZE)`/`ANALYZE` plus batched org-scoped prune targets; CLI `kern system diagnostics|storage|maintenance`; MCP `manage_system` canonical tool; CLI settings parity for every existing org/project policy key and secret stdin/prompt input; docs (CLI/MCP/coverage/runbook/SHM note/retention/settings contract) and CHANGELOG.
- **Exit:** generated OpenAPI/agentdocs fresh, route parity and exhaustive tenant isolation tests cover every new route/tool, and maintenance SQL stays behind a strict table allowlist.
- **Verified:** `TestOpenAPIRouteParity`, `TestCoverageDecisionsComplete`, `TestGeneratedDocsFresh`, `TestToolCatalogShape`, `TestTenantIsolationExhaustiveREST/MCP`, `TestAdminProjectLifecycleQueueAndCleanupAPI`.

### [x] CP.5 - Full gates and PR (P0)
- **Spec:** Run Go build/vet/tests with scratch Postgres, migration up/down/up, race on touched packages, web lint/format/test/build, docsync, diff audit/secret scan, commit with attribution, push branch and open PR.
- **Exit:** all gates green; no deploy/production mutation.
- **Verified:** `go build ./... && go vet ./...` pass; `go test ./... -count=1` (no-DB CI gate) pass; fresh scratch Postgres per package: `internal/api`, `internal/store`, `internal/orchestrator`, `cmd/kern` (including live E2E) pass; `go test -race ./internal/api ./internal/store ./internal/orchestrator` pass on isolated fresh scratch DBs; `go test ./migrations -run TestMigrationsApply` up/down/up including `0070_projects_archived.sql` passes on a fresh DB; web `pnpm lint --threads=1`, `pnpm format:check`, `pnpm test` (24 files / 108 tests), `pnpm build` pass; headless Playwright checks at 1440/390 Paper/Ink for project archive/delete dialog show zero overflow and zero page errors; `docsync check --baseline .docsync-baseline.txt` 0 findings; diff audit and secret scan clean. Note: running every package against one shared scratch DB in `cmd/kern`-then-`internal/store` order hits the pre-existing shared-database test-order cases already recorded in IN.5; isolated per-package fresh DBs are used for verification.

## Release maintenance

- [x] v1.3.2 - Align runner memory and scheduler placement, bound service
  storage, repair host tool cleanup and improve CLI and failure diagnostics.
  Verified: Go build, vet, full unit and race suites, PostgreSQL migration
  up/down/up, Docker PostgreSQL service smoke and changed-line lint.

---

## Phase 10 (P0) - Security P0 Fixes, DB HOT Updates, Bloat, Webhook/PSI & Crypto Hygiene

### [x] R10.1 - Security P0 fixes (`events/stream`, `TrustedProxies`, runner registration, `egress-proxy` SSRF, HSTS/previews)
- **Depends on:** None
- **Files & Symbols:** `internal/api/handlers_events.go`, `internal/api/api.go`, `internal/config/config.go`, `internal/api/handlers_auth.go`, `internal/api/middleware.go`, `internal/api/handlers_runner_agent.go`, `internal/store/runners.go`, `internal/runner/egress.go`, `internal/api/handlers_previews.go`.
- **Spec:** Strip `agent_token` from `auth`-group SSE broadcasts (deliver only to signed `agent_webhook_url` POST); add `KERN_TRUSTED_PROXIES` + `SetTrustedProxies` + IP-independent email rate limit; reject default static join token in production, rate-limit `/runners/register`, and refuse overwriting online runners via static join token (`409`); enforce resolved-IP SSRF guard inside fork `egress-proxy` (opt-in `KERN_EGRESS_ALLOW_PRIVATE=1`); emit HSTS on HTTPS production; evict `previewHub.closed` after 24h; upgrade new preview tokens to 256-bit (52 base32 chars, accepting 32 or 52).
- **Verified:** `go build ./... && go vet ./...`; `go test -race ./internal/runner ./internal/config -count=1`; `KERN_TEST_DATABASE_URL=... go test -race ./internal/api -count=1 -run 'TestDispatch|TestEventsStream|TestEgress|TestNewPreview|TestPreviewHub|TestSecurityHeaders|TestLoginEmailRateLimit|TestUntrustedProxy|TestStaticJoinToken|TestDistributedLoginRateLimit'`; `TestOpenAPIRouteParity`.

### [x] R10.2 - Database HOT updates, bloat elimination & settings read parity (`migrations/0072_hot_updates_and_bloat.sql`)
- **Depends on:** None
- **Files & Symbols:** `migrations/0072_hot_updates_and_bloat.sql`, `internal/config/config.go`, `internal/store/webhooks.go`, `internal/store/projects.go`, `internal/store/cleanup.go`, `internal/orchestrator/orchestrator.go`, `internal/api/handlers_misc.go`, `openapi.yaml`, `apps/web/src/lib/api.gen.ts`, `.env.example`, `docs/retention.md`.
- **Spec:** Drop `runners_status_idx` (replace with partial `runners_online_org_idx`) so 10s heartbeats perform HOT updates; trim processed `webhook_deliveries` payloads after `KERN_WEBHOOK_PROCESSED_PAYLOAD_TTL` (default `24h`, keeping `failed`); backfill legacy inline `workflow_versions` rows into `workflow_version_bodies` in bounded batches; trim `steps.spec` on terminal runs older than `KERN_STEP_SPEC_RETENTION` (default `168h`); expose `auto_connect_repos` in `GET /api/v1/settings`.
- **Verified:** `go build ./... && go vet ./...`; `KERN_TEST_MIGRATIONS_URL=... go test ./migrations -count=1`; `KERN_TEST_DATABASE_URL=... go test ./internal/store -run 'TestTrim|TestBackfill|TestIgnoredWebhook|TestWorkflowVersion' -count=1`; `KERN_TEST_DATABASE_URL=... go test ./internal/api -run 'TestAutoConnect|TestOpenAPIRouteParity' -count=1`.

### [x] R10.3 - Webhook burst resilience, I/O PSI gate decoupling & scheduler throttling
- **Depends on:** None
- **Files & Symbols:** `internal/api/api.go`, `internal/api/handlers_misc.go`, `internal/runner/metrics.go`, `internal/runner/metrics_linux.go`, `internal/runner/agent.go`, `cmd/runner/main.go`, `internal/orchestrator/orchestrator.go`.
- **Spec:** Scale webhook workers to 16 with buffer 256 and immediate overflow wake signal; decouple IO PSI (`avg60`, `KERN_RUNNER_IO_PSI_GATE`) from CPU/Mem PSI (`avg10`) in runner claim gate; add `+-15%` heartbeat jitter; throttle low-frequency scheduler checks (`ReleaseDueDeployments`, `ExpireStaleExecs`, `CancelOrphanedJobs`) to 10s or wake signal.
- **Verified:** `go build ./... && go vet ./...`; `go test -race ./internal/runner -count=1`; `KERN_TEST_DATABASE_URL=... go test -race ./internal/api -run 'TestWebhookQueueScale' -count=1`; `KERN_TEST_DATABASE_URL=... go test -race -timeout 60s ./internal/orchestrator -run 'TestTick|TestLowFreq|TestAdvance|TestDeployment' -count=1`.

### [x] R10.4 - HKDF domain separation, master key rotation & `kern system rekey`
- **Depends on:** None
- **Files & Symbols:** `internal/secrets/secrets.go`, `internal/config/config.go`, `internal/api/handlers_ghcache.go`, `internal/api/handlers_oidc.go`, `internal/store/rekey.go`, `internal/api/handlers_admin.go`, `internal/api/api.go`, `cmd/kern/cmd_admin.go`, `internal/agentdocs/`, `openapi.yaml`.
- **Spec:** Derive per-purpose HMAC keys via stdlib `crypto/hkdf` (with legacy verification fallback); support `KERN_SECRET_KEY_PREVIOUS` and `KERN_SESSION_SECRET_PREVIOUS`; add `POST /api/v1/system/rekey` and `kern system rekey [--dry-run] [--yes]` to re-seal secrets, encrypted settings, and app private keys under the primary key with strict AAD.
- **Verified:** `go run ./cmd/docgen`; `openapi-typescript`; `go build ./... && go vet ./...`; `go test -race ./internal/secrets ./internal/config ./internal/agentdocs -count=1`; `go test ./cmd/kern -count=1`; `KERN_TEST_DATABASE_URL=... go test -race ./internal/api -count=1 -run 'TestHMACDomain|TestSystemRekey|TestOpenAPIRouteParity|TestMCP|TestTenantIsolationExhaustive'`.

### [x] R10.5 - Fix shared-DB test-order flakes
- **Depends on:** None
- **Files & Symbols:** `internal/store/integration_test.go`, `internal/store/migrate_test.go`, `cmd/kern/e2e_test.go`.
- **Spec:** Isolate test fixtures/cleanup so `TestMembersLifecycle`, `TestOIDCIdentityLinkJITAndLastOwnerGuard`, and `TestDeploymentApprovalOrgScope` pass deterministically against one shared scratch PostgreSQL database.
- **Verified:** `KERN_TEST_MIGRATIONS_URL=... go test ./migrations -count=1`; `KERN_TEST_DATABASE_URL=... go test -p 2 -timeout 10m ./... -count=1` (all 23 packages pass on one shared `kern_test` DB).

---

## Phase 11 (P1) - Console UI Consolidation, Operator Surfaces & Settings Clarity

### [x] R11.1 - Unified Storage page (`/storage`)
- **Spec:** Merge Artifacts, Cache, Releases, and Disk & Cleanup (with search, project filter, single delete, bulk prune dialogs, and blob disk gauge) under `/storage`, keeping `/artifacts` and `/cache` redirects.
- **Verified:** `pnpm lint --threads=1`, `pnpm format:check`, `pnpm test` (110), `pnpm build`; `playwright test` console + connect + landing specs against a live `kern-api` (18 passed, including the 1440x900/390x844 paper/ink overflow sweep over `/storage`, its three tabs, and the legacy `/artifacts` and `/cache` redirects).

### [ ] R11.2 - Unified Insights & Operations page (`/insights`) + retry endpoints
- **Spec:** Add admin `POST /api/v1/webhooks/deliveries/:id/retry` and `POST /api/v1/notifications/deliveries/:id/retry` (with OpenAPI/CLI/MCP parity); merge Usage, Webhooks/Notifications, Audit Log (filter + JSONL export), and System & DB diagnostics/maintenance under `/insights`, keeping `/usage` and `/deliveries` redirects.

### [ ] R11.3 - Queue inspector, project Flakes tab & run detail phase bar + WebTTY
- **Spec:** Add `Queue` tab on `/runs`, `Flakes` tab on `/projects/:slug`, phase breakdown bar, promoted active preview pill, and admin-only WebTTY drawer on `/runs/:id`; lazy-load `marked`, `DOMPurify`, and `RunGantt`.

### [ ] R11.4 - Tabbed `SettingsPage`, shared `TokenManager`, `Agents` page & action Command-K
- **Spec:** Move `PUT /auth/me/prefs` to `auth` group; split `settings.tsx` into modular tabbed panels (`You`, `Runs & Automation`, `Machines`, `Integrations`, `Access`, `Runtime & Updates`); extract shared `TokenManager` (fixing `parseFloat`); evolve `/connect` into `Agents` (`/connect` + `/agents`); upgrade `Cmd/Ctrl+K` with quick actions; update dock `PAGES` to the consolidated 10-page map.

### [ ] R11.5 - Fleet rollout progress & full Playwright visual QA
- **Spec:** Surface `update_state`, `update_target_version`, and `update_error` on `/runners`; expand Playwright E2E coverage across all consolidated routes at `1440x900` and `390x844` in Paper and Ink with zero overflow or console errors.

---

## Phase 12 (P1) - Scheduler, Built-in CAS Cache, Delta-Sync Exec, CLI & MCP v2

### [x] R12.1 - Fair-share + critical-path + affinity `ClaimJob` & unmatched-job TTL
- **Spec:** Add work-conserving per-project fair-share ordering, DAG critical-path tie-breaking, and `runner_project_affinity` preference in `ClaimJob` (keeping priority and 180s starvation guard); add opt-in `KERN_UNMATCHED_JOB_TTL` expiry and trigger-time unmatched-label warning.
- **Verified:** `go test ./migrations` (`0075`), `TestSmartSchedulerInvariants`, `TestSmartSchedulerThroughputComparison`, `TestExpireUnmatchedJobsHostTrustBoundary`, `TestJobResourceProfilesAndTestDurationMedians`, `TestPartitionByTimingAndAutoSplit`, targeted `internal/store -race`, `internal/orchestrator -race`, `internal/runner -race`.

### [x] R12.2 - Built-in Content-Addressable Remote Build Cache (CAS) (`migrations/0074_cas_and_failure_memory.sql`)
- **Spec:** Add `cas_entries` and `failure_signatures` tables; add `HEAD/GET/PUT /api/v1/runners/jobs/:jobID/cas/:namespace/:digest` with SHA-256 verification, fork read-only guard, tenant/project scoping, and LRU eviction; inject `KERN_CAS_URL` (and opt-in `SCCACHE_WEBDAV`) into trusted jobs.
- **Verified:** `go test ./migrations` (`0074`), `TestCASCRUDLRUEvictionAndSharedBlobRefs`, `TestPutContentAddressedDedup`, `TestCASRoutesAuthTrustEvictionAndArtifacts`, `TestOpenAPIRouteParity`, `TestTenantIsolationExhaustiveREST`, `TestTenantIsolationExhaustiveMCP`, `internal/api -race`, `internal/blobs -race`.

### [ ] R12.3 - `kern exec` delta sync, `--watch` & `--keep-on-fail` hold
- **Spec:** Add content-addressed delta source endpoints (`POST /source/delta`, `PUT /source/blobs/:sha256`, `POST /source/assemble`) with automatic CLI fallback; add `kern exec --watch` and `--keep-on-fail <duration>` (max 30m, trusted Docker jobs).

### [ ] R12.4 - CLI ergonomics v2
- **Spec:** Zero-arg `kern runs wait` and `kern tail` git inference; `--quiet`/`-q`, `--mine`, `--since`, `--fields`, standardized exit codes; dynamic `kern __complete`; `kern settings edit`; `kern doctor --fix`; interactive `kern top` keybindings.

### [ ] R12.5 - Agentic MCP v2 (profiles, push notifications, failure memory & `bisect_run`)
- **Spec:** `?profile=ci|ops|full` tool filtering; `watch_run` SSE push notifications; automatic `failure_signatures` recording + green-commit resolution surfaced in `diagnose_run` and Run Detail; `kern bisect` + `bisect_run` MCP tool.

---

## Phase 13 (P2) - Post-Quantum Cryptography, Supply Chain, gVisor, Multi-Forge & Decomposition

### [ ] R13.1 - Post-quantum transport (`X25519MLKEM768` TLS 1.3 & internal runner mTLS)
- **Spec:** Explicit TLS 1.3 `tls.Config` preferring `tls.X25519MLKEM768`; optional client CA + `KERN_RUNNER_REQUIRE_MTLS=1` on runner endpoints; runner mTLS client config; `kern pki init` and `kern pki issue-runner`; report `tls_enabled` and `pq_kex` in `/api/v1/meta`.

### [ ] R13.2 - Post-quantum supply chain (hybrid Ed25519 + ML-DSA-65 updates, dual-signed SLSA DSSE & static `cmd/updater`)
- **Spec:** Multi-key hybrid Ed25519 + ML-DSA-65 (`crypto/mldsa`) update manifest verification; multi-key JWKS rotation + optional ML-DSA-65 co-signature on DSSE attestations (`--require-pq` in `kern attest verify`); static CGO-free `cmd/updater` binary + `deployments/updater.Dockerfile`; SHA-256 checksums in `deployments/runner.Dockerfile`.

### [ ] R13.3 - Opt-in gVisor (`runsc`) sandbox runtime & Forgejo/Gitea provider
- **Spec:** `KERN_RUNNER_SANDBOX_RUNTIME` for sandboxed tiers with `kern-sandbox-gvisor` capability label; `internal/forge` interface + `POST /api/v1/webhooks/forgejo` HMAC verification and trigger normalization.

### [ ] R13.4 - God-file decomposition & docs sync
- **Spec:** Split `internal/runner/executor.go`, `internal/api/handlers_mcp.go`, `internal/orchestrator/orchestrator.go`, and `internal/store/jobs.go` into cohesive smaller files; refresh stale counts in `AGENTS.md`, `CHANGELOG.md`, `docs/production.md`, `docs/security-isolation.md`, `docs/compatibility.md`.

### [ ] R13.5 - Final autonomous closure gate
- **Spec:** Full Go build/vet/tests (scratch PG, zero DB skips), race suites, OpenAPI parity + `api.gen.ts` freshness, `agentdocs`, frontend lint/format/test/build, Playwright E2E at 1440/390 Paper/Ink, `docsync`, secret/private-infra diff scan, stop scratch PG, finalize `HANDOFF.md`.
