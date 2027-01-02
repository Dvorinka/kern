# Retention policies

KERN keeps history forever by default only where storage is cheap. Bounded
artifacts are governed by the env vars below; `0` disables the sweep for
that class.

## Control plane (`deployments/docker-compose.yml`, `api` service)

| Var | Default | Governs |
|---|---|---|
| `KERN_LOG_RETENTION` | `720h` | Step-log and summary blobs in the blob store |
| `KERN_SOURCE_RETENTION` | `720h` | Uploaded `kern exec` source bundle blobs |
| `KERN_CACHE_MAX_AGE` | `168h` | `actions/cache` entries not accessed within the window |
| `KERN_CACHE_PROJECT_MAX_BYTES` | `10737418240` | Total `actions/cache` bytes per project (10 GiB); least-recently-used entries are evicted after saves and in the hourly retention sweep (including startup) |
| `KERN_BLOB_MIN_FREE_PERCENT` | `15` | Free-space floor of the blob filesystem. Checked every minute; below it, least-recently-used `actions/cache` entries are evicted across all projects until the floor holds. Artifacts and logs are never evicted for space. `kern doctor` reports the disk as `storage` |
| `KERN_WEBHOOK_RETENTION` | `720h` | `webhook_deliveries` rows |
| `KERN_WEBHOOK_IGNORED_RETENTION` | `72h` | `ignored` `webhook_deliveries` rows (payloads are trimmed to a metadata stub once processing finishes) |
| `KERN_WEBHOOK_PROCESSED_PAYLOAD_TTL` | `24h` | Trims `processed` `webhook_deliveries` payloads to a metadata stub after this age (`failed` rows retain full payloads) |
| `KERN_AUDIT_RETENTION` | `8760h` | `audit_events` rows (one year) |
| `KERN_NOTIFY_RETENTION` | `720h` | `notify_deliveries` rows |
| `KERN_WORKFLOW_VERSION_RETENTION` | `2160h` | Unreferenced `workflow_versions` rows older than 90d (the latest trusted valid version per workflow and any version referenced by a run are always kept); content bodies are deduplicated by SHA-256 across commits |
| `KERN_TEST_RESULTS_RETENTION` | `720h` | `test_results` rows older than 30d (flake scoring uses the last 14d) |
| `KERN_STEP_SPEC_RETENTION` | `168h` | Clears `steps.spec` on terminal runs older than 7d while keeping status, exit codes, timing, and log references |
| `KERN_SESSION_TTL` | — | Web session lifetime, not data retention |

`login_attempts` rows are internal rate-limit buckets pruned automatically
with the hourly retention sweep after 24h; no operator knob is required.

## Runner

| Var | Default | Governs |
|---|---|---|
| `KERN_RUNNER_IMAGE_MAX_AGE` | `168h` | Pulled job images unused past this age are GC'd |
| `KERN_RUNNER_CACHE_MAX_BYTES` | — | `_cache` dir budget; oldest entries evicted first |
| `KERN_RUNNER_TOKEN_TTL` | — | Enroll-token lifetime at mint, not data |

## Not retained — by design

- **Run/job rows** follow the manual operator commands: `cleared` hides rows
  (`kern runs clear-cancelled`/`kern runs clear`), while `kern runs prune` and
  `kern runs delete` remove terminal rows and their artifacts/logs/source blobs.
  Postgres stays the source of truth for kept history.
- **Exec session blobs** (`exec/<job>/<exec>.{out,stdin}`) follow
  `KERN_LOG_RETENTION` — they are log-class data.
- **Artifacts** are quota-bound per project (`artifact_quota_mb`) and per
  organization (`KERN_ORG_BLOB_QUOTA_MB`, optional) and expire 90 days after
  upload by default; `actions/upload-artifact`'s `retention-days`
  (1–365) overrides that per artifact. The expiry sweep drops the row
  and the blob.
