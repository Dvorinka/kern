# KERN - Product Specification (`v1.0.0`)

KERN is a distributed, self-hosted CI/CD control plane that runs standard
GitHub Actions workflow YAML on infrastructure you own. GitHub remains the
source-code host and developer interface; KERN owns workflow compilation,
scheduling, execution isolation, artifact and cache storage, deployments,
releases, observability, and the operator console.

This document describes the implemented product. For file-level architecture
and ADRs see [docs/architecture.md](docs/architecture.md); for the ordered
execution ledger and historical milestones see [ROADMAP.md](ROADMAP.md) and
[plan.md](plan.md).

## Product Principles

- **Workflows unchanged:** `.github/workflows/*.yml` is compiled statically
  into a KERN execution plan. Unsupported constructs produce explicit
  diagnostics rather than silent fallbacks.
- **No repository code in the control plane:** `cmd/api` only parses, validates,
  schedules, and records state. Runners receive a `ClaimedJob` and execute it.
- **Self-hosted fleet:** outbound-only Docker and host runners enroll with
  one-time tokens, advertise labels/capacity, stream logs and metrics, and
  update via Ed25519-signed manifests.
- **Tenant isolation:** every store query, REST route, MCP tool, artifact,
  deployment, preview, and exec session enforces `org_id` ownership. Foreign
  IDs return `404`, not `403`.
- **Honest security boundary:** `trusted`/`protected` Docker jobs run with
  privileged container access for GitHub parity; `deployment` jobs stay
  sandboxed with no Docker socket, and `pull_request`/`fork` jobs additionally
  receive no repository secrets with egress restrictions for `fork` jobs.

## Implemented Stack

| Layer | Implementation |
| --- | --- |
| Control plane | Go 1.27 modular monolith (`cmd/api`), Gin, `zap`, CGO-free binaries |
| Database | PostgreSQL 16+, `pgx/v5` hand-written store, forward-only goose migrations `0001`..`0069` |
| Queue | PostgreSQL only: `FOR UPDATE SKIP LOCKED`, leases, heartbeats, `not_before` retry backoff, `LISTEN/NOTIFY` claim wakeup |
| Runners | `cmd/runner`: Docker executor, host executor (Linux/macOS/Windows), services, egress proxy, warm standby pool, self-update |
| Workflow engine | YAML parser/validator/compiler, expression evaluator, matrices (static and runtime `fromJSON`), reusable workflows, splits, concurrency groups |
| Storage | Filesystem and S3/MinIO blob drivers, streaming multipart `Put`, immutable part-manifest `Append` with compaction, zstd/gzip archives |
| Web console | React 19 + Vite + TypeScript strict + Tailwind v4 + TanStack Query + Lucide, Fan design across 16 routes, self-hosted SUSE and Red Hat Mono fonts |
| API contract | OpenAPI 3.1 (`openapi.yaml`) enforced by `TestOpenAPIRouteParity`, generated client `apps/web/src/lib/api.gen.ts` |
| Auth | Local argon2id passwords, HMAC-signed HttpOnly sessions, hashed API/runner tokens, generic OIDC SSO with PKCE/S256 and JWKS rotation |
| AI / automation | Streamable HTTP MCP (`/api/v1/mcp`, 29 canonical task-shaped tools), resources, prompts, `kern exec` offload, live previews |
| Observability | Structured logs, OTLP/HTTP tracing with `traceparent` propagation, Prometheus client registry, Sentry hooks |
| Delivery | Single-replica Docker Compose, 2-replica HA Compose, signed updater sidecar, runner rolling self-update, `deployments/backup.sh` |

## Capability Surface

### Workflow compatibility

- Triggers: `push`, `pull_request`, `pull_request_target`, `pull_request`
  `closed` teardown, `merge_group`, `workflow_dispatch`, `repository_dispatch`,
  `release`, `workflow_run`, and 5-field UTC `schedule` cron.
- Execution graph: `needs`, job outputs, `if` conditions with status functions,
  `env`/`vars`/`secrets`/`inputs` contexts, `runs-on` labels and mappings,
  static and dynamic `fromJSON(needs.<id>.outputs.<key>)` matrices with
  `include`/`exclude`, `fail-fast`, `max-parallel`, `jobs.<id>.concurrency`,
  `strategy.split`, `each_runner`, reusable workflows (static/dynamic caller
  matrices, concurrency, inputs/outputs, secret maps), and service containers.
- Steps: `run` scripts, local/remote composite actions, pinned Node JavaScript
  actions, `docker://` and Dockerfile actions, `.github/actions` local actions,
  file commands (`GITHUB_ENV`, `GITHUB_OUTPUT`, `GITHUB_PATH`,
  `GITHUB_STEP_SUMMARY`), annotations, log masking, artifacts, `actions/cache`
  (workspace and `$HOME`-relative paths), and test report ingestion.
- Shells: `bash`, `sh`, `pwsh`/`powershell` when available, `python`/`python3`,
  and Windows `cmd`; missing interpreters fail with clear diagnostics.

### Execution and fleet

- Docker jobs use locked-down ephemeral containers (`uid 1000`, dropped caps,
  `no-new-privileges`, read-only rootfs, noexec tmpfs, resource limits) with
  trust-tier overrides only for `trusted`/`protected` jobs.
- Host executors run trusted jobs as local processes on Linux, macOS, and
  Windows; `ClaimJob` never assigns `fork`/`pull_request` jobs to them.
- Services run on per-job Docker networks with `ports`, `credentials`,
  health-check waits, TCP readiness polling, bounded recreate, and masked
  health diagnostics.
- Scheduling enforces project/token concurrency caps, `max-parallel`,
  job-level concurrency with `cancel-in-progress`, cache-aware runner
  affinity, OOM memory-tier retries, and slot-aware placement.
- Pull policy, image metadata cache, parallel service boot/pre-hooks, warm
  standby containers, and reusable per-job cache mounts reduce cold-start
  latency.

### Security and operations

- AES-256-GCM secrets with AAD; server- and runner-side log masking.
- Webhook HMAC verification, GitHub App installation tokens scoped by
  permissions, fork gate approvals, SSO/JIT role mapping, multi-org switching,
  API token scope/role enforcement, and Postgres-backed login rate limits.
- Audit log with export and retention; backup/restore script and docs;
  native TLS option; org blob and run-rate quotas.
- Job OIDC token issuer (`id-token: write`) with discovery/JWKS and 5-minute
  audience-bound tokens for trusted tiers only.

### Deployments, releases, and intelligence

- Protected environments with approvals, wait timers, branch policies, and
  GitHub Deployments API sync.
- Promotion, rollback to last green deployment, post-deploy SSRF-guarded HTTP
  health checks, and reusable deployment examples (Compose, SSH, webhook,
  Kubernetes).
- Release ledger from GitHub release webhooks and unsigned in-toto/SLSA-style
  artifact provenance metadata with SHA-256 subjects.
- Per-job phase timings (`queue`, `image_pull`, `checkout`, `services`,
  `cache_restore`, `exec`, `total`) persisted in `jobs.metrics.phases`,
  exported to Prometheus, shown in the console Gantt view, and used by
  `kern optimize --profile`.
- Flaky test ingestion (JUnit XML, `go test -json`, Playwright JSON),
  14-day flip scoring, opt-in `KERN_QUARANTINED_TESTS` export, CLI
  `kern tests flakes`, MCP `kern_list_flakes`, and a Run detail Tests tab.

### Interfaces

- REST API under `/api/v1` with OpenAPI 3.1 contract and generated client.
- Streamable HTTP MCP at `/api/v1/mcp` with scoped tools, resources, prompts,
  and session support.
- `kern` CLI: auth, projects, runs, logs, diagnose, runners, artifacts,
  provenance, releases, cache, secrets, vars, invites, tests, `exec`, `ssh`,
  `testbox`, `split`, `lint`, `optimize`, `init`, `upgrade`, `doctor`, `top`.
- `cmd/api` also serves the compiled Fan console (`KERN_WEB_DIR`) and exposes
  Prometheus metrics at `/api/v1/metrics` behind authenticated read scope.

## Compatibility Boundaries

See [docs/compatibility.md](docs/compatibility.md) for the maintained matrix.
Notable intentional boundaries:

- Dynamic `strategy.matrix` on reusable-workflow caller jobs remains an
  explicit compile diagnostic; static caller matrices are supported.
- Job `container:` options other than `image`/`env`, service `volumes`, and
  `strategy.split` combined with `environment` remain explicit diagnostics.
- Deployment branch policy supports explicit patterns/allowed refs; there is
  no external branch-protection provider source.
- Provenance attestations are unsigned metadata unless a signing key is
  configured; Sigstore/cosign is not claimed.
- Multi-replica MCP streamable sessions and live-preview reverse tunnels remain
  per-process; route sticky or use one replica for those features.

## Verification Contract

Every change is expected to pass the repository gates in
[AGENTS.md](AGENTS.md) and [CONTRIBUTING.md](CONTRIBUTING.md): `go build ./...`,
`go vet ./...`, full `go test ./...` with PostgreSQL, race tests for affected
packages, migration up/down tests, OpenAPI parity and client freshness,
frontend lint/format/Vitest/build, and documentation drift checks.
