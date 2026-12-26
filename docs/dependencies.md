# External dependencies

Everything KERN itself needs outside its own binary and the console assets
bundled into it. The default install needs only PostgreSQL and Docker on
runners; every other service is opt-in and can be disabled or replaced.

## Required

| Dependency | Used for | When it is down | Turn off or replace |
| --- | --- | --- | --- |
| PostgreSQL 16+ | Queue, runs, jobs, steps, secrets ciphertext, sessions, audit, settings, OAuth/OIDC flow state, login rate limits | Control plane cannot start or serve API/console; runners cannot claim work | Point `KERN_DATABASE_URL` at another Postgres; no in-memory fallback |
| Docker Engine + CLI on every Docker-mode runner | Job containers, service containers, image pulls, Buildx, job image probes, cache/egress containers | Docker-mode runners cannot claim or execute jobs; host-executor runners continue independently | `KERN_RUNNER_EXECUTOR=host` for trusted-only hosts; Docker is still required for container jobs |
| GitHub (today) | Webhooks and PR events, GitHub App installation tokens, clone/fetch/push, check runs and commit statuses, remote `uses:` action downloads, release metadata | Existing queued/running jobs continue, local `kern` CLI/API/MCP, console, scheduler, local/host checkouts, stored caches/artifacts and manual runs keep working. New webhook-triggered runs pause; check runs/statuses are skipped or retried later; App tokens cannot mint (no private clone/push, no `GITHUB_TOKEN`); uncached remote actions and Node downloads fail | Point `KERN_GITHUB_API_URL` at GitHub Enterprise Server; use local-path or uploaded-source projects; preseed `_actions`/`_node`; mirror registries for images |
| `nodejs.org` (Node dist) | Downloads pinned Node 20/24 into the runner `_node` toolcache for JavaScript actions, `setup-node`, and `node` on PATH | JS actions and Node-dependent workflows fail until the toolcache is present; shell steps that do not use Node continue | Preseed `<work_root>/_node/` or mirror the dist host; see [airgap.md](airgap.md) |
| `ghcr.io` and job registries | Published `kern-api`, `kern-runner`, `kern-ubuntu` images and any workflow job/service images | Pulls fail; already-local images and `KERN_RUNNER_PULL_POLICY=if-not-present` continue | Mirror images into a private registry and set `KERN_DEFAULT_IMAGE`/`KERN_ARM64_IMAGE` or job image refs |

### What still works while GitHub is unavailable

KERN is designed so the control plane is not on the critical path of a running
build. While `github.com` / `api.github.com` are unreachable:

- The API, console, MCP, login (local passwords and local OIDC provider),
  scheduler, queue, runner heartbeats, live logs, artifacts, caches, tests,
  environments, approvals, deployments, and notifications to your own
  endpoints continue to operate.
- Runs already queued with a reachable repository path, uploaded source
  bundle, or local checkout continue to execute and finish if their actions and
  images are already cached. `GITHUB_TOKEN` and clone tokens are absent, so
  jobs that push back or clone private repositories fail.
- Inbound webhooks cannot arrive, so GitHub-triggered pushes, pull requests,
  and releases stop creating runs until connectivity returns. Use
  `POST /api/v1/projects/{project}/workflows/{workflowID}/runs`, the CLI, or
  the console to trigger runs manually.
- Check-run/status publication and GitHub Deployments sync are best-effort;
  requests fail and are retried by their workers or logged, never blocking job
  completion or API writes.

## Optional integrations (off by default)

| Integration | Configuration | Data sent | If it is down | Disable / replace |
| --- | --- | --- | --- | --- |
| S3 / MinIO blob storage | `KERN_BLOB_S3_BUCKET`, `KERN_BLOB_S3_ENDPOINT`, `KERN_BLOB_S3_*`; otherwise local filesystem at `KERN_BLOB_DIR` | Logs, artifacts, caches, source bundles, summaries | Uploads/downloads fail; control plane metadata still works | Unset bucket to use local disk; or use any S3-compatible endpoint |
| Sentry-protocol error reporting (Rustrak) | `SENTRY_DSN`, `SENTRY_ENVIRONMENT` | Panics/errors with stack traces and request context; secrets are not attached | Errors are only logged locally; service keeps running | Leave `SENTRY_DSN` empty |
| OTLP/HTTP traces (Maple) | `OTEL_EXPORTER_OTLP_ENDPOINT` (or `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`), `OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf`, `OTEL_EXPORTER_OTLP_HEADERS` | Job/step/tick spans and attributes (no secret values) | Traces are dropped; work continues | Leave endpoint empty |
| Remote GeoIP lookup | `KERN_GEOIP_URL` (opt-in; `{ip}` placeholder) | Runner/control-plane egress IP sent to the configured provider | Runner stays unplaced; heartbeats and jobs unaffected | Leave empty (default). Use a local MMDB instead |
| Local MaxMind City MMDB | `KERN_GEOIP_MMDB` (path to a MaxMind City `.mmdb` file) | No network traffic; IP looked up locally | Start fails fast if the configured file is missing; fix/remove the path | Leave empty; place runners manually |
| Reverse geocoding | `KERN_GEOCODE_URL` (opt-in template with `{lat}`/`{lon}`) | Coordinates of the map pin being labelled, sent to the configured provider | City/country fields stay blank; map pin still saves coordinates | Leave empty (default); type city/country manually |
| Map tiles / basemaps | None. The fleet map and geo picker draw bundled Natural Earth land and border geometry in the app | Nothing leaves the browser | Not applicable | Not needed; air-gapped installs get the same map |
| Cloudflare Web Analytics beacon CSP allowance | `KERN_CSP_CLOUDFLARE_INSIGHTS=true` (off by default) | Only relevant if you add the Cloudflare Insights script yourself; KERN does not inject it | Console unaffected | Leave false (default); the CSP allows only same-origin scripts |
| GitHub project icons/avatars | Remote URLs already allowed in `img-src` (`raw.githubusercontent.com`, `avatars.githubusercontent.com`) | Browser requests icon/avatar URLs | Icons fall back to generated marks | Host icon files locally or avoid external icon paths |
| Fonts | Self-hosted under `/fonts` (SUSE, Red Hat Mono woff2 subsets) served by the control plane | Nothing; no Google Fonts request | Console falls back to system sans/mono | No configuration needed |
| MCP client (Claude Code, Codex, Cursor, OpenCode, VS Code) | Optional; `kern mcp install <client>` writes the local stdio/HTTP entry, or connect a client directly to `/api/v1/mcp` | No effect on KERN itself; agents cannot connect until a client is configured | Do not install; use the `kern` CLI or REST/OpenAPI surface instead | Server needs nothing installed beyond its own binary |

The console CSP is same-origin for scripts, styles, fonts, and network calls;
`KERN_CSP_CLOUDFLARE_INSIGHTS=true` is the only switch that adds a third-party
script origin.

## Container images

- `ghcr.io/dvorinka/kern-api:<tag>` - control plane plus embedded console.
- `ghcr.io/dvorinka/kern-runner:<tag>` - runner agent.
- `ghcr.io/dvorinka/kern-ubuntu:24.04` (multi-arch) - default parity job
  image; bare `ubuntu:24.04`, `node:*`, `golang:*`, `postgres:*` etc. are pulled
  as workflows request them.
- Docker CLI and `buildx` on the runner host (or mounted from the runner
  image); privileged jobs mount a copy of the runner's Docker CLI.
- PostgreSQL image for the bundled Compose stack (`postgres:16-alpine`).
- Optional: MinIO for the Compose HA stack, and your own toolchain images.

## Build and CI dependencies

These are needed to build, test, or package KERN, not to run a finished
release binary:

| Tool | Needed for | Notes |
| --- | --- | --- |
| Go 1.27 toolchain | `cmd/api`, `cmd/runner`, `cmd/kern`, `cmd/migrate` builds and Go tests | CGO-free static binaries; no runtime dependency on Go |
| Node.js + pnpm 12 | Console build, Vitest, oxlint/oxfmt, Playwright e2e | `apps/web` only; the built assets are embedded in `kern-api` (or served from `KERN_WEB_DIR`) |
| Playwright Chromium | `pnpm test:e2e` and visual checks | Optional; not needed for runtime or unit tests |
| Docker Engine + Compose | Building/pushing `kern-api`/`kern-runner` images, running the bundled Compose/HA stacks, and all Docker-mode job tests | Local dev stack uses `deployments/docker-compose.yml`; tests use throwaway Postgres containers |
| PostgreSQL client / server tools | Migration tests, backup/restore drills, local scratch DBs | Production always needs Postgres; client tools are dev/ops conveniences |
| `just` | Repository task shortcuts (`justfile`) | Optional convenience; direct `go`/`pnpm` commands work without it |
| GitHub Actions (repo CI) | Running the repository's hosted CI pipelines and KERN dogfood workflows | Not part of a self-hosted installation; see `.github/workflows/` and `docs/deploy.md` |

## Air-gapped install

On a sealed network, mirror the control-plane/runner images, `kern-ubuntu`,
every job/service image, the Git repositories for remote `uses:` actions, and
the `_node` toolcache. Use `KERN_GITHUB_API_URL`, `KERN_ACTIONS_GIT_BASE`,
`KERN_RUNNER_PULL_POLICY=if-not-present`, a local MMDB, and a local path or
uploaded-source project instead of github.com. See [airgap.md](airgap.md) for
the full checklist and `KERN_ACTIONS_PRESEED`.
