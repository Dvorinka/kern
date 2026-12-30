# KERN — Architecture

This document describes the architecture as implemented. For the product-level
specification see `project.md`; for milestone status see `plan.md`.

## Processes

| Process | Binary | Role |
| --- | --- | --- |
| Control plane | `cmd/api` | HTTP API, auth, workflow compile, scheduler loop, orchestrator, log ingestion |
| Runner agent | `cmd/runner` | Registers, long-polls for jobs, executes them in ephemeral containers (`KERN_RUNNER_EXECUTOR=host` runs them as local processes instead — trusted tiers only) |
| CLI | `cmd/kern` | Operator client (`kern`): auth, projects, runs, runners, artifacts/provenance, releases, tests, cache, secrets, vars, invites, `exec`, `ssh`, `split`, `lint`, `optimize`, `doctor`, `diagnose`, `migrate` |
| Migrator | `cmd/migrate` | Applies goose migrations and exits (also runs inside `cmd/api` at boot) |
| Updater | `deployments/kern-updater.sh` | Compose-profile sidecar that polls `GET /update/plan` and applies signed releases (git fast-forward + rebuild). External runners self-update via `KERN_RUNNER_UPDATE=1` |

The scheduler and orchestrator run in-process inside `cmd/api`. They move to a
separate scheduler process only when multi-instance control planes are tested;
the store layer uses `FOR UPDATE SKIP LOCKED` claiming so a split is safe later.

## Request flow

```
GitHub ──webhook──▶ api (HMAC verify → persist delivery → dedupe → 202)
                        │
        local sync ─────┤  project.local_path → .github/workflows/*.yml
                        ▼
        compile: parse → validate → model → matrix expand → Plan (+diagnostics)
                        ▼
        PostgreSQL: workflow_versions (immutable, keyed by commit SHA)
                    workflow_runs → jobs ('waiting') → steps
                        │
        orchestrator.Tick: promote queued runs (concurrency groups),
          reap expired leases → requeue or fail (KERN_MAX_JOB_ATTEMPTS),
          mark stale runners offline, AdvanceRun per active run
                        ▼
        jobs 'waiting' → needs terminal? → evaluate if: → 'queued'
                        ▼
        runner POST /runners/claim (long-poll) → ClaimJob SKIP LOCKED → lease
                        │
        runner: jobSecrets (blocked for fork/pull_request trust levels)
                prepare: git clone → docker pull → docker create+start
                per step: start → docker exec → stream logs → finish
                finishJob → orchestrator.AdvanceRun → FinishRunIfDone
```

## Execution isolation

Each job runs in one ephemeral container created with:

- `--user 1000:1000`, `--cap-drop ALL`, `no-new-privileges`
- read-only root filesystem; `tmpfs` for `/tmp` and `/run` (noexec, nosuid)
- `--memory`/`--cpus` limits (`KERN_JOB_MEMORY`, `KERN_JOB_CPUS`; unset CPUs use the full host ceiling so a lone job can use idle cores, while concurrent jobs share fairly through cgroup CPU weights)
- mounts: workspace, `/github/cmd` (file commands), `/kern/scripts` (read-only)
- no host Docker socket

Steps run via `docker exec` so each step reports its own exit code. File
commands (`GITHUB_ENV`, `GITHUB_PATH`, `GITHUB_OUTPUT`, `GITHUB_STEP_SUMMARY`)
are files under `/github/cmd`; the runner merges them into the env builder
between steps, matching GitHub's toolkit semantics.

Host executor (`executor.host`): the same step pipeline runs the rendered
wrapper as a local process with `cmd.Dir` = the job workspace. `jobEnv()`
supplies the `GITHUB_*`/`RUNNER_*` contract mode-aware (container paths vs
host paths); the env file, file commands, log pump, masking and lifecycle
hooks are shared unchanged. Docker-only surfaces — image pull, services,
container/job-network wiring, docker actions, orphan reaping — are skipped
or diagnosed. The claim query refuses `fork`/`pull_request` runs for host
runners, so host execution only ever sees trusted work.

Sibling containers share the job boundary but not its privileges:

- `services:` entries run on a per-job Docker network where the service name
  is a DNS alias; `--health-*` options pass through and the runner waits for
  healthy before starting steps.
- `docker://` and Dockerfile actions run as separate containers under the
  same hardening (dropped caps, no-new-privileges, read-only root).
- `node*` actions execute inside the job container against a pinned Node
  distribution the runner downloads once, verifies against `SHASUMS256.txt`,
  and mounts read-only from `<work-root>/_node`.

Checkout happens on the runner host into the workspace dir (`git clone` from
`repo_url` or `local_path`, or an uploaded source bundle from `kern exec`),
so job containers never need credentials.

## Shared live previews

Preview creation is ordinary control-plane data: a random 160-bit capability
token is returned once to the creator while only its SHA-256 hash is stored.
The runner learns about active previews on the existing job cancel-check poll
and keeps a small pool of outbound websocket connections per preview. The
control plane pools those connections in-process; an incoming capability-host
or `/p/...` request validates the token hash, consumes one stream, writes a
short control byte, and reverse-proxies the HTTP exchange to the declared TCP
port inside the job environment.

For docker jobs on Linux the runner reaches loopback in the job network
namespace through a one-shot copy of its static binary in `stdio-connect` mode
with `--network container:<job>`. That works uniformly for bridge and
host-network jobs even when the runner itself is containerized, and avoids any
inbound runner firewall rule. Host executor jobs are direct loopback dials.
Previewed servers can therefore bind `127.0.0.1`; they do not need `0.0.0.0`,
which matters because legacy host-net (`KERN_RUNNER_HOST_NET=1`) trusted
docker jobs share the runner host network namespace.

The proxy strips inbound cookies/authorization and outbound `Set-Cookie`, adds
no-referrer/nosniff/noindex headers. Application websocket upgrades are
proxied over the tunnel byte stream. The tunnel hub is intentionally in-memory
and single-process; control-plane restarts drop connections and runners reconnect. Live-preview
routing remains per-replica in-process state; use one replica or sticky routing
when preview tunnels are enabled in HA.

## Scheduler

`ClaimJob` is a single statement: pick the oldest queued job whose `runs_on`
labels are a subset of the runner's labels, `FOR UPDATE SKIP LOCKED`, flip to
`in_progress` with a lease, insert a `job_leases` row. A least-loaded guard
makes a runner yield to any eligible online runner carrying fewer in-progress
jobs — placement prefers idle runners inside the matching label set. At equal
job counts the runner also yields to a peer whose heartbeat `cpu_percent` is
at least 15 points lower, so saturated hosts lose ties to cooler ones (#310).
Peers that cannot take the job — claim-gate-paused runners, host executors on
fork/pull_request trust, non-docker runners while a capable peer exists —
never suppress a claim.

Heartbeats carry a live utilization snapshot (`cpu_percent`, `mem_used_bytes`,
`disk_free_bytes`, `active_jobs`) stored on the runners row; the runners API
and dashboard read it back. Probes are per-OS: Linux reads /proc, Windows
uses GetSystemTimes/GlobalMemoryStatusEx, macOS uses sysctl kern.cp_time +
vm_stat. The loadavg claim gate has no Windows equivalent and stays off
there; disk and memory gates work on all three. The authoritative active-job
count stays in the jobs table — the payload field only corroborates it.

- Lease: `KERN_JOB_LEASE` (default 90s), renewed every 20s by the runner,
  including during prepare (checkout/pull) since the first implementation let
  long image pulls expire the lease mid-job.
- Placement extensions: `runners.concurrency` enables slot-aware yield
  (`load / concurrency`), `est_seconds` enables longest-pole-first ordering
  with a 180s FIFO starvation guard (the maximum wait for longest-pole
  precedence: past 180s a job drops out of DAG/longest-first ordering and
  claims FIFO ahead of fresher work at equal priority; higher priority and
  eligibility gates still apply first), and `not_before` provides jittered backoff
  on transient retries. `claimJob` makes one immediate `ClaimJob` attempt, then
  parks on Postgres `LISTEN/NOTIFY` (`kern_jobs_ready`, fanned out per org by
  `jobWakeBus` in `internal/api/notify.go`) with a 15s fallback timer and
  0-50ms wake jitter; enqueue, finish, requeue, drain-resume, heartbeat gate
  clear, and run promotion paths notify on commit, and `Orchestrator.Tick`
  wakes due `not_before` retries via `DueRetryOrgs`.
- Tick phases: leader-gated critical DB work (15s cap), cron minting (15s cap
  every 15s), async single-flight maintenance/retention sweeps (60s cap),
  and async single-flight outbound notifications (20s cap), each under its own
  context instead of one shared tick deadline. GitHub status/check posting
  runs on a bounded async worker pool (8 concurrent workers) outside `Tick`
  and `AdvanceRun`, with a 15s per-call HTTP context, bounded retry/backoff on
  transient network/5xx/429 failures, and failure warnings throttled to once
  per minute per repo and error message.
- Reaper: expired lease -> requeue, or `completed/failure` at max attempts.
- Concurrency groups: `PromoteQueuedRunsDetail` serialises runs sharing a
  group, honours `cancel-in-progress`, and applies platform auto-concurrency
  defaults unless `auto_concurrency: "off"`. Job-level concurrency and
  `strategy.max-parallel` are enforced in the `ClaimJob` CTE (`R3.2`).
- Cancellation: run/job cancel flips status; the runner's `cancel-check` and
  lease renewal both observe it and kill the in-flight step.

## Real-time logs, remote exec, MCP, invites, and dashboard

- **Live step logs:** Appended chunks publish on Postgres `LISTEN/NOTIFY`
  (`stepLogBus` in `internal/api/notify.go`) and stream to dashboard SSE
  clients without tight DB polling.
- **MCP server:** `/api/v1/mcp` implements Streamable HTTP (`2025-06-18` /
  `2025-03-26`) with `POST`/`GET`/`DELETE`, sessions (`Mcp-Session-Id`),
  resources, prompts, tool annotations, and 30 canonical task-shaped tools
  (legacy `kern_*` names remain aliases for one release). `kern mcp serve` is a
  stdio bridge to the same endpoint with the same auth/scopes; risky writes
  preview until `confirm=true`; every write is audited with the token identity;
  MCP initialize refreshes `last_used_at` for the console Connect page
  (`/connect`). The tool catalog and API coverage map are generated and
  CI-checked (`docs/mcp.md`, `docs/cli.md`, `docs/coverage.md`).
- **Remote offload (`kern exec`) and live exec (`kern ssh`):** Content-addressed
  workspace tarballs replace `git clone` for ad-hoc or registered workflows;
  live exec runs `docker exec -i` inside trusted running Docker jobs via
  heartbeat-delivered `exec_requests` rows.
- **Contributor invites:** GitHub device-flow bound invites mint PR- or
  project-scoped API tokens (`docs/contributor-access.md`).
- **Workflow version trust:** `workflow_versions.trusted` isolates untrusted
  PR and ad-hoc `kern exec` YAML from `LatestWorkflowVersion`, cron schedules,
  and runner prime runs.
- **Dashboard (`apps/web`):** React 19 + Vite 8 + Tailwind v4 + TanStack
  Query SPA with one console design across 16 routes, self-hosted SUSE and
  Red Hat Mono fonts.
- **Observability:** `zap` JSON logs, Prometheus `/api/v1/metrics` (behind
  auth), opt-in Sentry/Rustrak error reporting (`SENTRY_DSN`), and opt-in
  OTLP/HTTP tracing (`OTEL_EXPORTER_OTLP_ENDPOINT`), plus per-job phase timing
  (`metrics.phases`) and `kern optimize --profile` flamegraph output.

## Secrets

AES-256-GCM at rest (`KERN_SECRET_KEY`, exactly 32 bytes). Values are delivered
to runners only over the per-job `/secrets` endpoint, never in the claim
payload. Runs with trust level `fork` or `pull_request` get `{blocked: true}`
and no values. Log masking runs server-side at ingestion (`secrets.Masker`)
against every secret value for the run's project + org.

## Auth

- Users: argon2id passwords; sessions are random tokens stored SHA-256 hashed,
  carried in an HttpOnly cookie (`kern_session`, 14d). Cookie writes are origin
  checked (CSRF). Generic OIDC SSO (`internal/oidc/client.go`, `R7.1`) adds
  PKCE S256 login, JWKS rotation, verified-email linking, role mapping, and
  optional JIT provisioning alongside local break-glass login. Multi-org
  membership switching (`R7.2`) updates the session's active `org_id`.
- API tokens (`kern_…`) and runner tokens (`kernr_…`): random, stored hashed.
- Authorization has two axes. Token scopes (`read`/`write`/`admin`) constrain
  API tokens only — sessions are full-power. Org roles (`member`/`admin`/`owner`)
  constrain both: the admin route group (secrets, runner fleet, environments,
  org/project settings, fork-gate approve, audit, GitHub App flow) requires
  the admin role and, for tokens, the admin scope. `/metrics` sits inside auth.
- The `kern` CLI authenticates with an API token. `POST /auth/token` exchanges
  email+password for one (rate-limited, no cookie) — `kern login` uses it.
- Runner registration accepts either a one-time enrollment token (`kerne_…`,
  table `runner_enroll_tokens`, expiring, single-use, minted via
  `POST /enroll-tokens` or `kern runners enroll`) or the shared static join
  token (`KERN_RUNNER_JOIN_TOKEN`), which remains as a dev escape hatch.
  `kern-runner join` performs the exchange on the target host and writes an
  env file plus a systemd user unit; `kern-runner --config envfile` (or
  `--token`) runs on the stored credential.

## Storage

PostgreSQL is the single source of truth for run/job state. Logs and artifacts
live in the blob store (`blobs.Store` interface); steps reference them by
`log_ref`. Two drivers exist: filesystem (`KERN_BLOB_DIR`) and S3/MinIO
(`internal/blobs/s3.go`, selected by `KERN_BLOB_S3_BUCKET`, with streaming
multipart `Put` and optional presigned transfers). `S3.Append` writes
immutable part objects under `<key>.parts/<seq>-<uuid>` (per-key
serialization uses a fixed 256-shard striped lock array) and `ReadFrom`/`Open`
merge the compacted base object with the sorted prefix listing; FinishStep and
part/size thresholds compact the parts back into `<key>` and delete them.
`blobs.WithContext` propagates caller deadlines and cancellation into S3
operations. `ghcache` chunked upload sessions and chunk inventory live in
Postgres (`gh_cache_uploads`, `gh_cache_upload_chunks`, migration `0056`) with
immutable per-offset chunk objects in the blob store, so PATCH and commit work
across API replicas.

## ADR-001: pgx with hand-written scans

The query surface includes claim CTEs, reaper UPDATEs, and joined run/job
reads. Hand-written SQL with explicit `Scan` lists keeps parameter and column
mismatches visible at code-review time, and the store lives in one package so
an ORM or code generator can be adopted locally later if desired.

## ADR-002: local-first auth with OIDC SSO

The control plane is one Go binary with no Node runtime. Local argon2id
passwords, HMAC-signed HttpOnly sessions, and hashed API/runner tokens keep
user, CLI, and runner credentials on one code path (`internal/auth`). Generic
OIDC SSO (`internal/oidc/client.go`) layers federated login and JIT
provisioning on top without removing local break-glass login; SAML and SCIM
remain out of scope.

## Observability and HA

The control plane emits structured `zap` logs, Sentry-compatible error hooks,
and optional OTLP/HTTP traces with `traceparent` propagation to runner steps.
`/api/v1/metrics` is an authenticated Prometheus registry fed by a background
DB collector refreshed every 15 seconds (not per scrape). Login rate-limit
buckets, scheduler leadership, concurrency groups, and quotas are enforced in
Postgres so multiple API replicas share state; MCP streamable-HTTP sessions and
live-preview tunnels remain per-process state in the current release. Native
TLS can be enabled directly with `KERN_TLS_CERT`/`KERN_TLS_KEY`, or terminated
at a proxy/tunnel.
