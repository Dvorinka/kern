# Testing and skipped tests

KERN's Go suite runs without external services where possible; database,
migration, and S3 live tests are explicitly gated by environment variables so
a plain `go test ./...` never truncates a developer's database or calls a live
object store.

## Local commands

Start a throwaway PostgreSQL 16 database (or point at an isolated scratch
database whose name contains `kern_test`), then export both DSNs:

```sh
docker run -d --name kern-test-pg --memory 768m \
  -e POSTGRES_USER=kern -e POSTGRES_PASSWORD=kern -e POSTGRES_DB=kern_test \
  -p 127.0.0.1:5432:5432 postgres:16-alpine

createdb -h 127.0.0.1 -U kern kern_test_mig   # or via psql in the container
export KERN_TEST_DATABASE_URL="postgres://kern:kern@127.0.0.1:5432/kern_test?sslmode=disable"
export KERN_TEST_MIGRATIONS_URL="postgres://kern:kern@127.0.0.1:5432/kern_test_mig?sslmode=disable"

go build ./... && go vet ./... && go test ./... -count=1
go test -race ./internal/api ./internal/archivex ./internal/orchestrator ./internal/runner ./internal/secrets -count=1
```

The store/API/orchestrator integration suites take a Postgres advisory lock so
parallel `go test` packages cannot truncate each other's scratch tables. The
migration suite applies every migration up, rolls the newest back down, and
re-applies it; it refuses any database whose name does not contain
`kern_test`.

Console and end-to-end commands:

```sh
cd apps/web
pnpm install --frozen-lockfile
pnpm lint --threads=1
pnpm format:check
pnpm test
pnpm build
pnpm test:e2e   # needs a live local kern-api + scratch Postgres (see e2e/helpers.ts)
```

## Skip policy

- A skipped DB/migration test counts as **not run** unless its required
  environment is genuinely unavailable; `docs/testing.md` records which tests
  ran in the last verified run and why the rest were skipped.
- A `t.Skip` that hides a failure on a supported platform is a bug, not a
  pass. Linux with GNU coreutils, git, `sh`, and a scratch Postgres is the
  reference environment; the tests below only skip when a real capability is
  absent.
- Never mark a task complete with skipped tests for the surface that changed;
  see `ROADMAP.md` exit criteria.

## Environment-gated skip inventory

The following tests contain explicit skips. With the scratch Postgres and
migration DSNs above, every `KERN_TEST_DATABASE_URL` / `KERN_TEST_MIGRATIONS_URL`
gated test runs; the remaining skips are capability-gated (S3, platform
features, or optional host tools).

| Area / test | Gate | Why it exists | Verified in this environment |
| --- | --- | --- | --- |
| `migrations.TestMigrationsApply` | `KERN_TEST_MIGRATIONS_URL` | Needs an empty throwaway database; runs full up/down/up | Run with scratch DB |
| `internal/store` DB integration (`testStore`) | `KERN_TEST_DATABASE_URL` | Truncates tables; refuses databases not named `*kern_test*` | Run with scratch DB |
| `internal/api` DB integration (`TestCachedOrgSettingsInvalidatesOnWrite`, webhook filters, source upload, claim notify, `TestExecRBAC`, ghcache, quota, OIDC matrix, webhook detail, workflow readiness, orgs, SSO, tenant isolation, contributor invites, HA limits) | `KERN_TEST_DATABASE_URL` | Real store/API/replica behavior against Postgres; all skip together when the DSN is unset | Run with scratch DB |
| `internal/orchestrator` DB integration (`advance_test.go`) | `KERN_TEST_DATABASE_URL` | Scheduler/advance behavior against Postgres | Run with scratch DB |
| `internal/blobs.TestS3LiveRoundTrip` | `KERN_TEST_S3_ENDPOINT` + bucket | Live MinIO/S3 round-trip; needs a real object-store endpoint and credentials | Not run here (no S3/MinIO service); covered by filesystem driver tests |
| `internal/archivex` / `internal/runner` openat2 + symlink tests | Linux kernel `openat2` / symlink support | Security regression tests only run where the OS primitives exist | Run on Linux reference host |
| `internal/runner` fake-docker scripts (`services_parallel_test`, `hostnet_test`, `services_readiness_test`) | POSIX `sh` on `PATH` | Fake Docker CLI is a shell script; Windows has no POSIX shell | Run on Linux reference host |
| `internal/runner/executor_test` git/sh/symlink tests | git, `sh`, POSIX symlink semantics | Exercise real worktree/mirror/env behavior | Run on Linux reference host |
| `internal/runner.TestServiceTCPProbeIPv6Loopback` | IPv6 loopback available | TCP readiness probe against `::1` | Run when loopback IPv6 is enabled |
| `internal/runner.TestNodeArchive` | Supported host/arch | Only Linux/macOS/Windows on amd64/arm64 are valid runner hosts | Run on supported host |
| `internal/runner.TestInstallPlansParseAsShell` | `sh` available | Parses generated install plans with the shell | Run on Linux reference host |
| `internal/blobs.TestFilesystemUsage` | Filesystem usage support | `statfs`-style free/total reporting | Run on Linux filesystem |
| `cmd/kern.TestGeneratedPreviewTTLExpiresCleanly` | `timeout(1)` installed | Uses GNU `timeout` to prove preview expiry | Run when `timeout` is available |

## Last verified run

Run on the `feat/console-sovereignty-craft` branch with a local scratch
PostgreSQL 16 container and `KERN_TEST_DATABASE_URL` /
`KERN_TEST_MIGRATIONS_URL` pointing at isolated `kern_test*` databases. The
exact skipped-test list from that run is recorded in the PR verification
section; any test that still skipped for an environment reason is listed
above. Real-time browser checks (1440 px and 390 px, light and dark) and the
100k-line log measurement are recorded in the same PR.
