# KPI baseline — 2026-12-24 (post-optimization)

Fresh measurements taken after the `v1.0.0` optimization phases (R1.1-R8.4)
closed. Host names are intentionally generic (`runner-a`..`runner-g`) and no
private infrastructure identifiers are recorded.

Two sources are reported:

1. **Live deployment scrape** — authenticated `GET /api/v1/metrics` on the
   running release-line deployment (v0.30.0 binary before this release's new
   Prometheus client/phase histogram deploy). Fleet: 7 registered runners,
   6 online.
2. **Local verification stack** — this release built from the tagged commit
   (`cmd/api` + `cmd/runner` + scratch PostgreSQL 16 on loopback, one inline
   job on `node:24-alpine`). Used for the new `kern_job_phase_duration_seconds`
   histogram, queue-wait sample, and PostgreSQL cache/table-size stats that
   the live scrape does not expose.

## Live deployment — queue wait (`kern_job_queue_wait_seconds`, trailing 24h)

n = 415, sum = 38,647.6s → average 93.3s (`kern_job_queue_seconds_avg`),
p95 gauge 719.5s (`kern_job_queue_seconds_p95`).

| ≤ bucket | jobs | cumulative |
| --- | --- | --- |
| 1s | 281 | 67.7% |
| 5s | 286 | 68.9% |
| 15s | 309 | 74.5% |
| 60s | 334 | 80.5% |
| 300s | 369 | 88.9% |
| 900s | 413 | 99.5% |
| 3600s | 415 | 100% |

Two-thirds of runs claim in under a second; the long tail is burst capacity
(300s-900s) rather than scheduler cost.

## Live deployment — claim query (`kern_claim_query_seconds`)

Since the API process started: n = 4,256,163 observations, sum = 7,689.08s →
average **1.81ms per claim query**.

| ≤ bucket | observations | cumulative |
| --- | --- | --- |
| 5ms | 4,220,129 | 99.15% |
| 10ms | 4,246,272 | 99.77% |
| 25ms | 4,255,330 | 99.98% |
| 50ms | 4,255,775 | 99.99% |
| 5s (+Inf) | 4,256,163 | 100% |

## Live deployment — step duration (`kern_step_duration_seconds`, trailing 24h)

n = 2,183, sum = 91,841.6s → average 42.1s.

| ≤ bucket | steps | cumulative |
| --- | --- | --- |
| 1s | 949 | 43.5% |
| 5s | 1,396 | 63.9% |
| 15s | 1,684 | 77.1% |
| 60s | 1,958 | 89.7% |
| 300s | 2,090 | 95.7% |
| 900s | 2,174 | 99.6% |
| 3600s | 2,183 | 100% |

## Live deployment — scheduler tick (`kern_scheduler_tick_duration_seconds`)

n = 106,319, sum = 3,675.71s → average **34.6ms per tick**.

| ≤ bucket | ticks | cumulative |
| --- | --- | --- |
| 10ms | 88,594 | 83.3% |
| 25ms | 104,418 | 98.2% |
| 50ms | 104,986 | 98.7% |
| 100ms | 105,083 | 98.8% |
| 1000ms | 105,553 | 99.3% |

## Live deployment — counts and cache

| Metric | Value |
| --- | --- |
| `kern_runs_total` | 10,621 |
| `kern_runs_success_total` | 7,416 |
| `kern_runs_failure_total` | 2,317 |
| `kern_runs_active` | 0 |
| `kern_jobs_queued` / `kern_jobs_running` | 0 / 0 |
| `kern_runners_online` | 6 of 7 registered |
| `kern_cache_lookups_total` | exact 228, prefix 4, miss 418 → 35.7% hit rate (232/650) |

Runner utilization at scrape: all 7 active-job gauges 0; reported CPU 0.0%
(offline/just-restarted sample), ~4.6-5.0% on four busy peers and 31.3% on
one; memory-used gauges 1.16GB-16.99GB; disk-free gauges 12.1GB-181.5GB.
The deployment reports 56.3GB free of 117.8GB (47%) on the blob volume.

## Local verification — `kern_job_phase_duration_seconds`

Single inline job on `node:24-alpine` (queue → checkout → image metadata/pull
check → exec), scraped from `/api/v1/metrics` after completion:

| Phase label | Duration |
| --- | --- |
| `queue_ms` | 4ms |
| `image_pull_ms` | 8,748ms |
| `checkout_ms` | 21ms |
| `exec_ms` | 1,157ms |
| `total_ms` | 38,307ms |

The live v0.30.0 binary predates this histogram's deployment; the new
Prometheus client collector exposes it on the next rollout. Job outcome:
1 run success, 1 job success, 1 step (avg step 1.14s, sum 1.14s); queue wait
27.5ms (`kern_job_queue_seconds_avg`/p95) and claim query n=3, sum 160.6ms
(cold-start average 53.5ms; steady-state production average is 1.81ms).

## Local verification — PostgreSQL cache hit ratio and table sizes

Measured on the scratch PostgreSQL 16 database after migrations through
`0067` and the verification job:

| Metric | Value |
| --- | --- |
| `blks_hit` / `blks_read` | 91,389 / 116 |
| Buffer cache hit ratio | **99.87%** |
| Database size | 10MB |
| `jobs` | 224 kB |
| `workflow_runs` | 136 kB |
| `workflow_versions` | 104 kB |
| `runners` | 88 kB |
| `sessions` | 88 kB |
| `deployments` | 80 kB |
| `steps` | 80 kB |
| `projects` | 64 kB |

## What the numbers say

- **Claim path is cheap:** 1.81ms average across 4.25M claims, with 99.15%
  under 5ms; queue waits are fleet capacity/burst shaped, not scheduler cost.
- **Scheduler ticks stay bounded:** 98.2% of 106k ticks finish under 25ms;
  independent phase contexts and async GitHub/notify dispatch keep stall
  outliers rare (<1% past 100ms).
- **Step distribution is normal-ish for self-hosted CI:** 77% of steps finish
  under 15s, 90% under a minute; the tail is long build/test jobs.
- **Postgres hot path is cache-resident on the verification stack:** 99.87%
  buffer hit ratio with <1MB hot tables after migrations `0048`-`0067`
  (workflow version bodies deduped, ignored webhook payloads trimmed,
  `fillfactor` tuned for HOT runner updates).
- **Cache hit rate is traffic-dependent:** the live deployment's cumulative
  process counter shows 228 exact + 4 prefix restores against 418 misses
  (35.7%); cache saves only fire when workflows actually declare
  `actions/cache` (or runner caches opt in). The runner's persistent tool
  caches are outside this counter.
