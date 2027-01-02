# Retention policies

KERN keeps history forever by default only where storage is cheap. Bounded
artifacts are governed by the env vars below; `0` disables the sweep for
that class.

## Control plane (`deployments/docker-compose.yml`, `api` service)

| Var | Default | Governs |
|---|---|---|
| `KERN_LOG_RETENTION` | `720h` | Step-log and summary blobs in the blob store (finished step logs are compacted transparently to zstd sidecars on filesystem storage) |
| `KERN_SOURCE_RETENTION` | `720h` | Uploaded `kern exec` source bundle blobs |
| `KERN_ARTIFACT_RETENTION_DAYS` | `30` | Default expiry in days for uploaded artifacts when `retention-days` is omitted (`1` to `365`) |
| `KERN_CACHE_MAX_AGE` | `168h` | `actions/cache` entries not accessed within the window |
| `KERN_CACHE_PROJECT_MAX_BYTES` | `10737418240` | Total `actions/cache` bytes per project (10 GiB); least-recently-used entries are evicted after saves and in the hourly retention sweep (including startup) |
| `KERN_CAS_PROJECT_MAX_BYTES` | `10737418240` | Total built-in CAS remote build cache bytes per project (10 GiB); least-recently-used entries are evicted after uploads and in the hourly retention sweep |
| `KERN_CAS_RETENTION` | `168h` | TTL for built-in CAS remote build cache entries |
| `KERN_UNMATCHED_JOB_TTL` | `0s` | Optional expiry duration after which queued jobs matching zero eligible online runners fail as `unmatched_runner` (`0` disables) |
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
| `KERN_RUNNER_JOB_IMAGE_MAX_AGE` | `72h` | Stale in-job Docker images unused past this age are GC'd during image sweeps |
| `KERN_BUILDX_KEEP` | `8g` | BuildKit cache budget enforced via generated BuildKit TOML config and `docker buildx prune --builder kern` |
| `KERN_RUNNER_CACHE_MAX_BYTES` | - | `_cache` dir budget; oldest entries evicted first |
| `KERN_RUNNER_TOKEN_TTL` | - | Enroll-token lifetime at mint, not data |

## Compression and deduplication

- **Step-log compaction:** Finished step-log blobs on filesystem storage are
  compressed transparently to zstd sidecars; `Open`, `ReadFrom`, `Size`,
  `Append`, `Delete`, and `List` handle both forms without changing API paths.
- **Content-addressed blobs:** Artifact, cache, and built-in CAS uploads are
  stored under the content-addressed CAS key prefix keyed by SHA-256. Identical
  payloads share one stored object, and deletion verifies `BlobRefInUse` across
  `artifacts`, `cache_entries`, and `cas_entries` before removing any CAS
  object.

## Not retained — by design

- **Run/job rows** follow the manual operator commands: `cleared` hides rows
  (`kern runs clear-cancelled`/`kern runs clear`), while `kern runs prune` and
  `kern runs delete` remove terminal rows and their artifacts/logs/source blobs.
  Postgres stays the source of truth for kept history.
- **Exec session blobs** (`exec/<job>/<exec>.{out,stdin}`) follow
  `KERN_LOG_RETENTION` — they are log-class data.
- **Artifacts** are quota-bound per project (`artifact_quota_mb`) and per
  organization (`KERN_ORG_BLOB_QUOTA_MB`, optional) and expire
  `KERN_ARTIFACT_RETENTION_DAYS` (default `30`) days after upload;
  `actions/upload-artifact`'s `retention-days` (1 to 365) overrides that per
  artifact. Uploads stream zstd when sent by modern runners, while clients
  omitting `Accept: application/zstd` receive on-the-fly gzip transcoding.
  The expiry sweep drops the row and deletes the blob only when no other row
  references it.
