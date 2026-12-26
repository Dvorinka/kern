# KERN — Implementation Plan

Status: living document. Milestones are marked when they are verifiably done, not when code exists.

## 1. Scope of this plan

KERN is a distributed, self-hosted CI/CD control plane that executes existing GitHub Actions
workflows on the operator's own infrastructure. This plan covers the path from an empty
repository to the first end-to-end milestone (M0–M3) and sketches the later phases.

## 2. Stack decisions

| Layer | Choice | Notes |
| --- | --- | --- |
| Backend | Go 1.27, modular monolith, Gin, zap | `cmd/api`, `cmd/runner`; scheduler runs in-process until multi-instance control planes are tested |
| Database | PostgreSQL 16+, versioned SQL migrations (goose) | Source of truth for workflow/job state; transactional claiming |
| Query layer | pgx v5, hand-written typed store | Deviation from the skill default (sqlc): the query surface is still moving. ADR in `docs/architecture.md`; sqlc adoption deferred, not rejected |
| Queue | PostgreSQL only | `FOR UPDATE SKIP LOCKED`, leases, heartbeats, `not_before` retry backoff. No in-memory authoritative queue (`ClaimJob` `LISTEN/NOTIFY` tracked in `ROADMAP.md` `R1.1`) |
| Execution | Docker, one container per job | no host socket on untrusted tiers, read-only root, dropped capabilities, resource limits; host executor for trusted macOS/Windows |
| Blobs | `blobs.Store` interface; filesystem driver and S3/MinIO driver | `internal/blobs/s3.go` supports streaming multipart `Put`, presigned transfers, and immutable part-manifest `Append` with compaction and context propagation; `ghcache` HA upload sessions live in Postgres with blob-store chunks |
| Frontend | **React 19 + Vite + TypeScript strict + Tailwind v4 + TanStack Query + Lucide** | React per user instruction, overriding the SolidJS line in `project.md`. Fan console design live across 16 routes with self-hosted SUSE and Red Hat Mono fonts |
| API contract | OpenAPI 3.1 spec -> generated TypeScript client (`openapi-typescript` + `openapi-fetch`) | Implemented (`openapi.yaml`, `TestOpenAPIRouteParity`, `apps/web/src/lib/api.gen.ts`). Remaining migration off hand-maintained `lib/api.ts` tracked in `ROADMAP.md` `R2.1` |
| Auth | argon2id passwords, HMAC-signed HttpOnly session cookie, hashed API tokens | Better Auth (Node) cannot run inside a Go control plane; ADR-002. Generic OIDC planned in `ROADMAP.md` `R7.1` |
| Observability | zap structured logs, Prometheus text `/metrics`, Sentry/Rustrak, OTLP/HTTP Maple | Both Sentry and OTLP are opt-in via env (`SENTRY_DSN`, `OTEL_EXPORTER_OTLP_ENDPOINT`); hardening tracked in `ROADMAP.md` `R7.4` |
| Task runner | `just` + Docker Compose | `just dev`, `just test`, `just migrate` |

## 3. Architecture

```
GitHub ──webhook──▶ api (Gin)
                      │ HMAC verify → persist delivery → dedupe
                      ▼
              workflow engine: parse → validate → model → DAG → plan
                      ▼
              PostgreSQL (runs, jobs, steps, leases, runners, blobs metadata)
                      ▼
              scheduler: single-statement claim + lease
                      ▲
      long-poll claim │ heartbeat │ log chunks │ result
                      │
              runner agent (separate host, outbound only)
                      ▼
              Docker executor: one ephemeral container per job
```

Invariants:

- YAML is never executed as parsed. The compiler produces a static plan; runners only ever see a `ClaimedJob`.
- The control plane never executes repository code.
- A runner failure never corrupts a run: expired leases are reclaimed and retried with a bounded attempt count.
- Untrusted fork `pull_request` work never receives secrets or deployment credentials. `pull_request_target` runs trusted default-branch code and may receive secrets.

## 4. Data model

Tables: `orgs`, `users`, `org_members`, `sessions`, `api_tokens`, `projects`, `installations`,
`webhook_deliveries`, `workflows`, `workflow_versions`, `workflow_runs`, `jobs`, `steps`,
`runners`, `job_leases`, `artifacts`, `cache_entries`, `secrets`, `environments`, `deployments`,
`releases`, `audit_events`.

Key choices: UUID keys; `run_number` unique per workflow; immutable `workflow_versions` keyed by
commit SHA; `jobs.status` constrained; logs/artifacts addressed by `blob_ref`; `lease_expires_at`
is the only authority on runner liveness.

## 5. Execution contracts

```
ParsedWorkflow  -> CompiledWorkflow{jobs, edges} -> RunPlan
JobSpec{key,name,needs,runsOn,image,env,steps,matrix,timeout,continueOnError,if}
ClaimedJob{jobID,runID,attempt,leaseID,spec,source{cloneURL,ref,sha},secrets,maskedValues}
LogChunk{jobID,stepKey,seq,ts,data}
JobResult{conclusion,exitCode,outputs,stepResults,error}
```

## 6. GitHub Actions compatibility scope

See `docs/compatibility.md` for the maintained matrix and `ROADMAP.md` Phase 3 for remaining gaps. Implemented: triggers `push`, `pull_request`, `pull_request_target`, `workflow_dispatch`, `release`, `repository_dispatch`, `workflow_run`, `schedule` (5-field UTC cron), `each_runner`; `needs`, outputs, `env`, `secrets`, `vars`, matrices with include/exclude/fail-fast, `strategy.split`, `if`/expressions, `continue-on-error`, `timeout-minutes`, `concurrency` (including `cancel-in-progress` and auto-concurrency), `permissions:` clamping, `run` steps, native `checkout`/`cache`/artifact actions, file commands (`GITHUB_ENV`, `GITHUB_OUTPUT`, `GITHUB_PATH`, `GITHUB_STEP_SUMMARY`), annotations (`::error::`/`::warning::`/`::notice::`/`::debug::`), masking (`::add-mask::`, chunked masker), fork-tier egress allowlist, composite actions (local + remote), JavaScript actions (`node*` -> pinned Node), Docker actions (`docker://` + trusted `Dockerfile`), reusable workflows (`jobs.<id>.uses`, inputs/outputs/boundary job, `secrets: inherit` + explicit maps), service containers (per-job network + `ports` + `credentials` + health waits), and environment protection (approvals, reviewers, wait timer, branch patterns). Not yet: dynamic `fromJSON` matrix, `strategy.max-parallel`, `jobs.<id>.concurrency`, `merge_group`, PR `paths` filters, caller `strategy`/`concurrency`, OIDC `id-token` (all tracked in `ROADMAP.md` Phase 3). Each unsupported construct produces an explicit diagnostic; it is never silently ignored.

## 7. Milestones

| # | Scope | Acceptance |
| --- | --- | --- |
| M0 | Monorepo, compose, migrations, config, logging, health, auth, API skeleton, React shell | DONE — stack boots, login works, migrations applied, `just test` green (verified 2026-11-03) |
| M1 | Workflow model, parser, validator, expression evaluator, compiler, DAG | DONE — table-driven tests incl. hostile/matrix corpus, diagnostics for unsupported constructs |
| M2 | Scheduler + leases + reaper, runner agent, Docker executor, log ingestion, cancel, retry | DONE — demo workflow ran green end to end on a self-hosted runner, run #3, 2026-11-03 |
| M3 | React dashboard: overview, runs, run detail with DAG and live logs, runners | DONE — overview, projects, runs (+DAG/SSE logs/summaries), runners, secrets, artifacts, cache, environments, usage, audit, settings all live |
| M4 | GitHub App: install, webhooks, discovery, checks, summaries, rerun/cancel | DONE — RS256 JWT → installation tokens, push/pull_request/pull_request_target deliveries, statuses + check-runs as `kern-ci[bot]`, manifest Connect flow, fork approval gate. Verified live on `kern.example.com` (2026-11-04/05) |
| M5 | Actions (composite/JS/Docker), reusable workflows, services, artifacts, caches, environments | DONE — composite local+remote, `node*` on pinned Node 20 (pre/post lifecycle hooks), `docker://` + Dockerfile actions, `jobs.<id>.uses` with inputs/outputs, per-job service networks with health waits. Residual diagnostics documented in `docs/compatibility.md` (caller strategy/secrets-maps, service ports/volumes) |
| M6 | Distributed cache, BuildKit, warm pools, cache-aware placement | DONE - persistent tool caches, bare mirrors, shared BuildKit, zstd/S3 `Put`/presigned transfers, pull policy, parallel boot, bridge-privileged services, cache-aware placement/warm pool, S3 `Append` part-manifest, HA `ghcache`, and phase profiling (`R4.1`..`R4.5`) verified |
| M7 | Registry, releases, packages, deployments, approvals, rollback | DONE - environments, approvals, wait timers, branch policies, artifacts, GHCR release workflows, GitHub Deployments API sync, promotion/rollback, health checks, releases ledger, and artifact provenance attestations (`R6.1`..`R6.3`) verified |
| M8 | Hardening, backup/restore, docs, upgrade path, security audit | DONE - tenant isolation (`#368`), signed auto-update, backup script + restore drill, OpenAPI parity, Fan console, Sentry/OTel hooks, reliability/RBAC/tooling fixes (`R1.1`-`R1.7`), generic OIDC SSO (`R7.1`), multi-org UI (`R7.2`), HA/TLS/quotas (`R7.3`), OTLP/Prometheus/backup (`R7.4`), autonomous CI-fixer dispatch + `kern_exec_repro` (`R8.1`), PTY exec + `kern compose up` (`R8.2`), repo auto-connect (`R8.3`), and the `v1.0.0` release gate (`R8.4`) all verified |

## 7a. Platform Waves (`v0.18.0` - `v0.30.0`)

Post-M5 waves shipped through `v0.30.0` (PRs `#380`-`#523`): tenant `org_id` isolation and secret/grant/path hardening (`#368`), zstd streaming + S3 multipart `Put` + presigned cache/artifacts (`#369`), runner reliability/exec/cancel/log fixes (`#370`), orchestrator/workflow/expression fixes (`#371`), slot-aware `runners.concurrency` scheduling + bare-mirror checkouts + persistent BuildKit (`#372`), PSI/memory claim gates + disk auto-heal (`#373`), hot-path indexes + `LISTEN/NOTIFY` `stepLogBus` + Sentry/OTel hooks (`#374`), CLI v2 (`exec`, `ssh`, `testbox`, `split`, `lint`, `optimize`, `init`, `upgrade`, `invite`, `top`) (`#375`-`#376`), Streamable HTTP MCP with 27 tools + sessions + resources + prompts + annotations (`#377`), shared live previews (reverse tunnel + Cloudflare quick tunnels), migration `0048_hot_path_perf.sql`, and unified Fan console UI (`#519`). Remaining execution ledger: [ROADMAP.md](ROADMAP.md).

## 8. Risks

1. Action runtime depth (JS action toolkit shims, Docker actions) — highest cost, deferred to M5 with diagnostics.
2. Container isolation correctness — hostile-workflow tests gate the executor.
3. Secret leakage through logs — masking applied at ingestion, server side.
4. Scheduler starvation under concurrency groups — measured queue wait from M2.
5. GitHub API limits: external checks cannot create native Actions runs or step logs, installation tokens expire hourly, webhook retries are unordered.

## 9. Decisions taken

- Module path `github.com/dvorinka/kern`; public repository `https://github.com/Dvorinka/kern` (current release `v0.30.0`).
- React 19 dashboard (user instruction) instead of SolidJS.
- Filesystem blob driver and S3/MinIO driver behind the same `blobs.Store` interface.
- Single-tenant default org bootstrapped from `KERN_BOOTSTRAP_EMAIL`/`KERN_BOOTSTRAP_PASSWORD`.
- The scheduler loop lives in `cmd/api` for M0–M3 and moves to `cmd/scheduler` when multi-instance behaviour is tested.

## 10. Workstreams W1–W5 (operator UX + fleet, 2026-11-03 direction)

| # | Workstream | Core of it | Status |
| --- | --- | --- | --- |
| W1 | `kern` CLI (`cmd/kern`) | Full control-plane client: auth via API token, login, projects, runs (list/trigger/cancel/rerun/logs), runners, artifacts, cache, config. Same `internal/api` contract the web app uses — no new endpoints except enrollment + settings. | DONE (2026-11-03) — verified live: login/token/config, projects+sync, runs list/show/trigger/cancel/rerun/logs, runners list/drain/enroll, artifacts download, cache list/delete, secrets, `--json` everywhere. New endpoints: `POST /auth/token` (CLI login), `GET/DELETE /cache`. |
| W2 | Runner enrollment | `kern-runner join` flow: `kern runners enroll` mints a one-time token via `POST /enroll-tokens` (auth'd, expiry, single-use, migration 0003), the join command registers, writes an env file + systemd user unit, prints status. Shared static `KERN_RUNNER_JOIN_TOKEN` kept as dev escape hatch. | DONE (2026-11-03) — join → env file → `--config` run verified end to end; token reuse returns 401. Path deviates to `/enroll-tokens`: gin rejects a static segment colliding with `/runners/:id`. |
| W3 | Fleet metrics + placement | Heartbeat carries live cpu/mem/disk + active jobs (nullable columns on runners, migration 0004). Runners page shows utilization bars; `kern runners list` shows CPU/MEM/DISK. Claim yields to any eligible runner with fewer in-progress jobs. | DONE (2026-11-03) — metrics flowing live (cpu/mem/disk per heartbeat); least-loaded guard inside the claim CTE. |
| W4 | Pipeline fan-out | The DAG already parallelizes independent jobs across runners; `strategy.matrix` is the compiled split, and `kern split` names the file buckets. Runtime fan-out is `strategy.split`: one job becomes N checkouts. | DONE — `kern split` prints `strategy.split` plus the buckets. `strategy.split: N|auto` expands at run start. |
| W5 | Self-healing runner + diagnostics | Optional `allow_fix` ladder: off / auto / approve. Fixable step failures produce a remediation proposal — deterministic, allow-listed, audit-logged, never secrets. Every failure carries a structured `diagnosis` shown in run detail and the CLI. Settings in org/project `settings` JSONB + UI toggle. | DONE (2026-11-03) — migration 0005 (`steps.diagnosis`, `settings` on orgs+projects); deterministic diagnosis on every failed step (runner-side rules: missing_binary, timeout, oom, disk, permission, network, script_failure) surfaced in getRun/`kern runs show`/web; `self_heal` policy per org+project; auto retries once after an allow-listed install; approve stores a proposal and `POST /jobs/:id/remediate` requeues the job with the fix delivered at claim. Verified live: missing_binary diagnosed, auto fix attempted and honestly reported. |

Non-negotiables stand: diagnostics never fake success; remediation is opt-in, logged to audit_events, and never receives secrets. W2/W3 precede W4/W5 — enrollment and metrics are the substrate.

## 5. Phase 9 (planned): unified runtime settings

Runtime configuration will move from raw `KERN_*` environment reads to a typed
settings registry with database overrides, ENV fallback, atomic managed ENV
writeback, and equal surfaces in the web Settings page, `kern` CLI, and MCP.
The implementation slices `R9.1`..`R9.5` and acceptance criteria are in
[ROADMAP.md](ROADMAP.md#phase-9-p2---unified-runtime-settings-env-writeback--climcpui-parity);
the behavioral contract is [docs/settings-contract.md](docs/settings-contract.md).
Bootstrap and release lifecycle values remain ENV-only.
