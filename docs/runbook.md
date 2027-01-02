# Operations runbook

Symptom → check → fix. Start every investigation with `kern doctor` — it already
probes `/healthz`, `/readyz`, `/meta`, auth, queue pressure, webhook failures and
per-runner liveness. `kern status --watch` is the live dashboard; the same data is
in `GET /api/v1/overview`.

## Webhooks not arriving / runs never created

| Check | Where |
| --- | --- |
| Delivery persisted? | `GET /api/v1/webhooks/deliveries` (or `kern doctor` → `webhooks` row counts 24h failures + last error). Rows carry `status`, `error`, `processed_at`; payload is excluded from the list, fetch `GET /webhooks/deliveries/:id` for detail. |
| Signature failure? | The `error` column says so. Signature is HMAC over the raw body with the GitHub App webhook secret — check the App's webhook config in deploy.md §3 and that `KERN_GITHUB_APP_*` env matches the installed App. |
| App suspended / permissions? | GitHub App → Advanced → Recent Deliveries shows GitHub's side; a 4xx/5xx there means KERN rejected or was unreachable. |
| Retention | `webhook_deliveries` rows older than `KERN_WEBHOOK_RETENTION` (default 30d) are pruned — old deliveries are simply gone. |

Fix: correct the secret/permissions and redeliver from GitHub; or
`kern runs trigger` / the UI to create the run manually.

## Run stuck `queued`

The scheduler ticks every `KERN_SCHEDULER_TICK` (2s) and claims the oldest queued
job whose `runs_on` labels match an online runner. A queued job means one of:

- **No eligible runner** — `kern runners list` shows labels per runner; a
  `runs-on: macos` job with no macOS runner waits forever by design.
- **All runners busy or draining** — `draining` runners take no new claims
  (`kern runners drain|undrain <id>`); in-flight jobs finish normally.
- **`needs_docker` with no `kern-docker` runner** — docker-invoking jobs prefer
  host-executor runners advertising that label; without one they fall back to
  ordinary runners, but a fleet of only docker-executor runners still works.
- **Waiting, not queued** — environment approvals park jobs in
  `waiting`/`waiting_approval` (`kern deployments list`, approve/reject); fork
  PRs park at run level under `fork_gate`. These are intentional, not stuck.
- **Orphaned rows** — jobs whose run already concluded are reaped by
  `CancelOrphanedJobs`; if the queue count still looks wrong, check
  `kern status` vs `SELECT count(*) FROM jobs WHERE status='queued'`.
  `kern queue summary --json` breaks the queue down by project, workflow and
  status with oldest/waiting/stuck/unmatched jobs and paused runner claim
  gates; `kern queue cleanup --dry-run` then `--yes` cancels orphaned jobs.

Diagnose a specific run with `kern diagnose <run-id>` — it bundles statuses,
labels and the failing step's log tail.

## Runner offline / flapping

- Runners heartbeat every 10s; the orchestrator marks a runner `offline` after
  `StaleRunnerTimeout` (60s) of missed beats, every scheduler tick.
- `kern runners list` shows status, last heartbeat, load, disk, version.
  `kern doctor` warns per offline runner.
- Ephemeral runners offline >24h are deleted outright (credentials already dead).
- Systemd unit: `systemctl --user status kern-runner` (or the unit name from
  `kern runners install`); journal shows heartbeat failures. Common causes:
  control plane unreachable (DNS/TLS/proxy), host suspend, OOM kill.
- A runner that heartbeats but claims nothing is usually `draining` or failing
  a claim gate (`KERN_RUNNER_LOAD_GATE`, `KERN_RUNNER_PSI_GATE`,
  `KERN_RUNNER_MEM_MIN_FREE_BYTES`, or `KERN_RUNNER_MEM_LIMIT_BYTES`) - check
  the runner's own log for `load gate` / `psi pressure` / `memory` skips.
- Gated runners and queued jobs: run `kern doctor` and `kern runners list`
  (or `--json`), then `kern runs show <run>` for jobs waiting on labels or
  gates. The run page `queue_reason` distinguishes no matching runner from
  `paused by claim gate` and project concurrency caps.
  - Disk gate (`claims_paused` contains `disk`): inspect `df -B1` on the
    work-root filesystem and `docker system df`. The runner resumes only after
    free space reaches `KERN_RUNNER_DISK_MIN_FREE_PCT + 3`; reclaim is
    automatic, including LRU cache eviction toward that target. Drain the
    runner (`kern runners drain <name>`) before manually deleting stale
    work-root job directories or Docker resources, then undrain it. Never
    delete a live job workspace or `_cache` entries while jobs are active.
  - Overload gate (`claims_paused` contains `overload`): on Linux inspect
    `/sys/fs/cgroup/{cpu,memory,io}.pressure` inside the runner cgroup scope
    and compare with host CPU load. Prefer `KERN_RUNNER_PSI_GATE` over
    `KERN_RUNNER_LOAD_GATE` on LXC/shared hosts and keep
    `--cgroupns host` on containerized agents. CPU-only PSI from a job hitting
    its own `--cpus` quota is ignored when a slot is free and host CPU is below
    80% busy; memory/IO pressure and a genuinely busy host still pause claims.
  - Memory gate: check `MemAvailable`/cgroup headroom against
    `KERN_RUNNER_MEM_MIN_FREE_BYTES` and `KERN_RUNNER_MEM_LIMIT_BYTES`; drain
    and inspect a runaway job rather than disabling the gate.
  - No matching runner: verify the job's `runs-on` labels, runner `labels`,
    trust tier (host executors cannot run `fork`/`pull_request`), and whether
    the only matching runners are offline or draining. Restore the runner or
    fix the workflow labels; do not bypass tenant/trust filters.
- Version drift / self-update: runners with `auto_update` on pull the signed
  `kern-update.json` manifest published with each GitHub release; the compose
  deployment uses the `kern-updater` sidecar instead. `kern runners list`
  shows the reported version — a runner stuck on an old version either has
  auto-update off or its manifest fetch is failing (check runner logs for
  `update` lines, and that the release actually published
  `kern-update.json` + `.sig`). An idle-off / `wake_on_demand` runner only
  updates while online, so start it and let its next heartbeat pick up the
  offer; per-pool updates roll one runner at a time.
- Rolling rollout state: `runners.update_state` walks one runner per
  `self-hosted` OS/arch pool through `pending` -> `draining` (new claims
  paused, waits for in-flight jobs) -> `swapping` -> `verifying` -> `''` on
  the first healthy heartbeat carrying `update_target_version`. A runner stuck
  in `swapping` longer than 5 minutes is flagged `rollback` (with `update_error`) and
  the pool lock is released; `failed` comes from the runner's update-status
  report. Check `runners` rows for `update_state`/`update_error`, and the
  runner container logs for `new container failed startup probe` (the agent
  restores `<name>-prev` on a crash or failed health probe). A replacement
  container may re-register while the old runner is draining or in an update
  state even if the timeout already marked it `rollback`. To retry after a
  terminal `rollback`/`failed`, run `kern runners self-update <runner> on`
  (or restart the runner on the target release; a matching-version heartbeat
  clears the state automatically).
- Quarantine policy: `min_runner_version` / `quarantine_dev_runners` exclude
  old/dev runners only while a compliant online peer covers the matching
  labels; if a job waits with a compliant peer offline, check
  `kern runners list` and the `runner.quarantined_excluded` audit rows.

## Shared preview returns 502/404/410

- `404` means the URL id/token is wrong, the preview expired, or the job ended.
  List state on the run page or `GET /api/v1/jobs/:id/previews`.
- `410` is deliberate end-of-life: revoked, expired, or job completion.
- `502` means no runner tunnel stream was available or the target port refused
  the connection. Check that the job is still running, the server listens on
  the exact port, and it binds `127.0.0.1` or the job interface. Reload after a
  second; tunnel lanes reconnect with backoff after an API restart.
- If creation says previews are disabled, configure `KERN_PREVIEW_URL` and
  restart the API. It must be a different host from `KERN_PUBLIC_URL`.
- If assets 404 in path mode but work locally, the app emits root-relative
  asset URLs. Use wildcard preview mode or rebuild with a relative/base path.
- Cookie sign-in cannot work through the proxy by design: inbound cookies are
  stripped and outbound `Set-Cookie` is removed. Use a tokenless/demo path or
  test auth locally.
- Runner logs containing `preview tunnel` show dial/websocket failures. A
  containerized runner needs Docker available for the one-shot
  `stdio-connect` helper; that helper uses the already local
  `kern-egress:local` static-runner image.

## Runner host disk full

Symptoms: jobs die with `ENOSPC` mid-step, `docker` errors, runner GC warnings.

- Job containers write under `KERN_RUNNER_WORK`; per-job dirs are swept when
  stale, remote actions cache by SHA under `_cache/_actions`, node/tool caches
  under `_node`/`_toolcache`.
- Below `KERN_RUNNER_DISK_MIN_FREE_PCT` (default 10, `0` disables) the runner
  prunes reclaimable Docker space. Safe stale-workspace and stale-tmp sweeps
  run even while jobs are active; cache/image reclaim stays idle-gated and is
  retried on each pressure probe after the last job finishes.
- Under the critical tier — free below `KERN_RUNNER_DISK_CRITICAL_FREE_PCT`
  (default 5) or `KERN_RUNNER_DISK_CRITICAL_FLOOR_BYTES` (default 2 GiB),
  whichever trips first — the runner additionally drops ledger images unused
  >24h, workspaces >2h, and evicts `_cache` to half its cap. Cache/image
  removal remains idle-gated; workspace/tmp removal runs while active.
- `KERN_RUNNER_MEM_MIN_FREE_BYTES` (default 1 GiB, `0` disables) pauses
  claims while host `MemAvailable` sits below the floor — a job claimed
  under memory pressure would swap or OOM mid-step and starve neighbours
  on shared hosts.
- `KERN_RUNNER_IMAGE_MAX_AGE` GCs pulled job images; `KERN_RUNNER_PREPULL`
  keeps hot images local.
- Manual: `docker system df` then `docker image prune` / `docker builder prune`
  on the runner host; delete stale `_work`-style dirs older than your job
  retention.
- Co-located fleets share the filesystem: GH Actions `_work` dirs and KERN job
  workspaces on the same host add up fast — see issue #206 for the known
  capacity ceiling on 79G CTs.

## Host toolset drift

Symptoms: runner log repeats `host toolset drift` with a `missing` list, and
either `toolset heal failed` or `toolset tool has no windows install plan`.

- The org `toolset` setting (comma list, e.g. `gh,minisign`) is diffed against
  the runner's PATH every sweep (~30 heartbeats); drift rides the heartbeat as
  `missing_tools` so the fleet view shows it.
- With `self_heal=auto` the runner installs missing tools from curated,
  checksum-pinned plans — `gh`, `minisign`, `trivy`, `osv-scanner` and
  `gitleaks` have plans; any other name gets
  the generic package-manager template (apt/apk/dnf) on Linux only.
- Identical still-missing sets back off for 30 minutes
  (`toolsetHealCooldown`) instead of re-downloading every sweep; a changed
  set retries immediately. Persistent failure means the plan cannot work on
  that host — read the `toolset heal failed` error, do not wait for retries.
- Windows host executors install under Git Bash into `KERN_TOOL_BIN` — the
  first writable, non-system, absolute PATH directory the runner picks itself
  (`C:\Program Files`, `C:\Windows`, `C:\ProgramData` are refused even when
  writable). Tools without a curated plan are skipped with a warning rather
  than fed Linux package-manager commands. If `KERN_TOOL_BIN` resolution
  fails, every PATH dir is system, non-writable, or MSYS-only (`/usr/bin`,
  `~/bin`) — put a user-writable bin dir on the runner's PATH and restart.
- Manual fix on any host: install the tool onto PATH yourself; the next sweep
  clears the drift report.

## Postgres maintenance

- Backups and restore drill: [backups.md](backups.md). The dump alone is not a
  backup until a restore has been rehearsed.
- `KERN_SECRET_KEY` lives in `.env` — secrets are AES-256 at rest; losing `.env`
  loses the data even with a perfect dump.
- Autovacuum defaults are adequate at current scale; under heavy
  `jobs`/`steps` churn watch `pg_stat_user_tables.n_dead_tup` and tighten
  per-table `autovacuum_vacuum_scale_factor` (deploy.md §6).
- Operator diagnostics: `kern system diagnostics` (or `--json`) reports the
  database size, allowlisted table size/bloat/seq-scan stats, org row counts,
  artifact/cache/log storage sums, blob-disk free space, queue wait p95 and
  retention/sweep status. Safe maintenance is `kern system maintenance
  vacuum|analyze|prune ...`; destructive prune targets require `--dry-run`
  review then `--yes`, and batch through the same org-scoped paths as the API.
- Parallel query shared memory: the default container `/dev/shm` is only
  64 MB, so a large parallel hash/sort can fail with
  `could not resize shared memory segment ... No space left on device`
  (SQLSTATE 53100). Raise `shm_size` (Compose `shm_size: 256mb` or Docker
  `--shm-size=256m`), or reduce `max_parallel_workers_per_gather` for the
  database, rather than retrying the query.
- Connection sanity: `docker exec <pg> psql -U kern -d kern -c 'select count(*)
  from jobs'` — the compose service is `kern-db`/`postgres` depending on your
  `.env`; check `docker compose ps` for the real name.

## Log / artifact retention

| Data | Knob | Default |
| --- | --- | --- |
| Step logs + run summaries | `KERN_LOG_RETENTION` | 30d |
| `webhook_deliveries` rows | `KERN_WEBHOOK_RETENTION` | 30d |
| `ignored` `webhook_deliveries` rows | `KERN_WEBHOOK_IGNORED_RETENTION` | 3d |
| `audit_events` rows | `KERN_AUDIT_RETENTION` | 365d |
| `notify_deliveries` rows | `KERN_NOTIFY_RETENTION` | 30d |
| Unreferenced `workflow_versions` rows | `KERN_WORKFLOW_VERSION_RETENTION` | 90d |
| `test_results` rows | `KERN_TEST_RESULTS_RETENTION` | 30d |
| Artifacts | fixed expiry | 90d |
| Action cache entries | `KERN_CACHE_MAX_AGE` / `KERN_CACHE_PROJECT_MAX_BYTES` / `KERN_CACHE_MAX_BYTES` | 7d / 10 GiB per project / 10 GiB per archive |
| Blob disk free space | `KERN_BLOB_MIN_FREE_PERCENT` | 15% floor; least-recently-used cache is evicted fleet-wide below it |

Time-based sweeps run in the orchestrator loop (including on startup); the project cache byte cap is enforced both after cache saves and in the hourly sweep. Operators can also run bounded manual cleanup after reviewing a `--dry-run` preview with `--yes`: `kern runs prune`/`clear`/`delete`/`cancel-stale`, `kern artifacts prune`, `kern cache prune`, `kern queue cleanup`, `kern projects clear`/`delete`, and `kern system maintenance prune --target ...`. List commands (`kern artifacts list`, `kern cache list`) support `--project`, `--older-than`, `--min-size`/`--max-size`, name/key filters, `--limit`/`--offset`, and `--all` for full pagination. Project deletion cascades rows and removes project-owned blobs; typed confirmations and audit rows apply to every write.

## Deploy / rollback

Redeploy: `cd /opt/kern/src && git pull --ff-only && docker compose
--env-file /opt/kern/.env -f deployments/docker-compose.yml up -d --build`
(deploy.md §6). The updater sidecar recreates `api` on new images — check
`docker ps` for stale `kern-api` processes after an update (a second api
process once caused split-brain, #195/#178). Rollback = check out the previous
tag and redeploy; schema migrations are forward-only, so read
`docs/backups.md` before assuming a downgrade is safe.
