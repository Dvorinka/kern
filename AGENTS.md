# AGENTS.md - Operating Handbook for AI Agents Working on KERN

Read this entire file before editing any code in this repository. Pair it with
[ROADMAP.md](ROADMAP.md), which is the single source of truth for remaining
work from `v0.30.0` to `v1.0.0`.

## 1. Project Identity and Verified Ground Truth (`v0.30.0`, `3d93005`)

KERN (`github.com/Dvorinka/kern`, MIT, **public repository**) is a distributed,
self-hosted CI/CD control plane compatible with GitHub Actions workflow YAML.

Settled architecture (authoritative - supersedes earlier notes in `project.md`):

| Layer | Actual Implementation |
| --- | --- |
| Backend | Go 1.27, modular monolith, Gin, `zap`, CGO-free binaries |
| Database | PostgreSQL 16+, `pgx/v5` hand-written store (`MaxConns=32`), versioned `goose` SQL migrations (`0001`..`0069`) |
| Queue | PostgreSQL only (`FOR UPDATE SKIP LOCKED`, leases, heartbeats, `not_before` retry backoff). No Redis/NATS |
| Blob storage | `internal/blobs`: filesystem driver (`KERN_BLOB_DIR`) and S3/MinIO driver (`internal/blobs/s3.go`, streaming multipart `Put`, presigned transfers) |
| Auth | Local argon2id passwords, HMAC-signed HttpOnly cookie sessions (`kern_session`), hashed API tokens (`kern_...`), hashed runner tokens (`kernr_...`). No Better Auth. Generic OIDC SSO (`internal/oidc/client.go`, `R7.1`) with discovery/JWKS rotation validation, org-bound `auth_identities`, optional JIT (`auth_source=oidc`), and local break-glass login |
| Frontend | `apps/web`: React 19.3.1, Vite 8.4.4, TypeScript ~7.1.2, Tailwind v4, TanStack Query v5, Lucide, `openapi-fetch` (`apps/web/src/lib/api.gen.ts`), unified console design across 16 routes, self-hosted SUSE and Red Hat Mono fonts. **NOT SolidJS** |
| API contract | `openapi.yaml` (OpenAPI 3.1), enforced by `TestOpenAPIRouteParity`, generated client in `apps/web/src/lib/api.gen.ts` |
| AI / MCP | Streamable HTTP `/api/v1/mcp` (`2025-06-18` / `2025-03-26`), `POST`/`GET`/`DELETE`, sessions, resources, prompts, tool annotations, **29 canonical task-shaped tools** (legacy `kern_*` aliases) plus `kern mcp serve` stdio bridge |
| Observability | `zap` JSON logs, Prometheus `/api/v1/metrics` (behind auth), Sentry/Rustrak (`internal/telemetry/sentry.go`), OTLP/HTTP Maple (`internal/telemetry/tracing.go`) |
| Updates | Ed25519-signed `kern-update.json` manifest; control-plane sidecar `deployments/kern-updater.sh`; runner self-update (`KERN_RUNNER_UPDATE=1`) |

### Package Map

| Path | Responsibility |
| --- | --- |
| `cmd/api` | Control-plane binary: config, migrations, bootstrap org/admin, scheduler loop, HTTP server |
| `cmd/runner` | Runner agent binary: enroll/register, heartbeat, long-poll claim, Docker or host executor, GC, self-update |
| `cmd/kern` | CLI client: auth, projects, runs, logs, diagnose, runners, artifacts/provenance, releases, cache, secrets, vars, invites, tests, `exec`, `ssh`, `testbox`, `split`, `lint`, `optimize`, `init`, `upgrade`, `doctor`, `top` |
| `cmd/migrate` | Standalone goose migration runner (migrations also run inside `cmd/api` at boot) |
| `internal/actions` | Action metadata parser (YAML action manifests) |
| `internal/api` | Gin router, auth/RBAC/grant middleware, REST handlers, GitHub webhook worker, check-run poster, `ghcache`, live previews, MCP server, SSE `stepLogBus`, `TestOpenAPIRouteParity` |
| `internal/archivex` | Safe tar/gzip/zstd archive helpers with symlink containment |
| `internal/auth` | Password hashing (argon2id), token/session helpers |
| `internal/blobs` | `Store` interface, filesystem driver, S3/MinIO driver |
| `internal/config` | Environment config loader (`KERN_*`) |
| `internal/expressions` | GitHub Actions expression parser, evaluator, validator |
| `internal/geoip` | Coarse runner/control-plane GeoIP lookup |
| `internal/github` | GitHub App RS256 JWT, installation token cache, checks/statuses/contents API, device flow |
| `internal/offload` | Shared ad-hoc `kern exec` workflow generator |
| `internal/oidc` | Job OIDC issuer (`id-token: write`) and generic OIDC SSO client (discovery, JWKS kid rotation, PKCE S256, ID token verification) |
| `internal/orchestrator` | Run seeding, `strategy.split`, `each_runner`, `Tick`, leader advisory lock, `AdvanceRun`, cron, retention sweeps |
| `internal/runner` | Agent loop, Docker + host executors, services, composite/JS/Docker actions, egress proxy, cache/artifact transfer, test report ingestion (JUnit/go test/Playwright), live exec, preview tunnel, watchdog, diagnosis, disk GC, toolset self-heal, self-update |
| `internal/secrets` | AES-256-GCM cipher with AAD + chunked log masker |
| `internal/store` | PostgreSQL queries, `ClaimJob` CTE, `workflow_versions`, runs/jobs/steps, test_results/flakes, runners, leases, cache, artifacts/provenance, releases, environments, invites, previews, exec requests, audit, OIDC flows/auth identities |
| `internal/telemetry` | `zap` logger, Prometheus metrics helpers, Sentry init, OTLP tracing init |
| `internal/update` | Ed25519 manifest verify, compiled-in public key, rollout lease helpers |
| `internal/version` | Build-time version string (`-ldflags -X ...`) |
| `internal/workflows` | YAML model, validator, matrix expansion, reusable workflows, services, cron parser, event matching, compiler |
| `apps/web/src` | React 19 console SPA (`apps/web/src/components`, `apps/web/src/routes`, `apps/web/src/lib`, `apps/web/src/styles`) |
| `migrations/` | 69 versioned goose SQL files (`migrations/0001_init.sql`..`migrations/0069_claim_and_concurrency_indexes.sql`) |
| `deployments/` | `deployments/docker-compose.yml`, Dockerfiles, `deployments/kern-updater.sh`, `deployments/vm-scaler.sh`, `deployments/macos-vm-scaler.sh`, `deployments/install-runners.sh`, Grafana dashboard/alerts |
| `docs/` | Operator, architecture, compatibility, security, backup, and audit documentation |
| `skills/` | Bundled `kern-ops` and `kern-offload` agent skills |

## 2. Non-Negotiable Invariants (NEVER Violate)

1. **Tenant isolation (`org_id`):** Every store query, REST handler, MCP tool, exec session, artifact download, deployment action, preview endpoint, and webhook binding MUST enforce `org_id` ownership. Never accept a UUID as authorization by itself. Foreign org IDs return `404`, not `403`, to avoid existence oracles.
2. **Trust tiers:**
   - `trusted` / `protected`: privileged execution (root, rw rootfs, Docker socket, host net), repository secrets eligible, per-run `GITHUB_TOKEN` clamped by workflow `permissions:`.
   - `deployment`: sandboxed execution (uid 1000, cap-drop ALL, read-only rootfs, no socket), secrets eligible.
   - `pull_request` (same-repo, `pr_trust` off): sandboxed, NO repository secrets (`{blocked: true}`), forced read-only `GITHUB_TOKEN` (`permissions:` ignored), full egress.
   - `fork`: sandboxed, NO repository secrets, forced read-only `GITHUB_TOKEN`, internal network with allowlisted HTTP/S egress proxy, optional `fork_gate` hold.
   - Host executors (`executor = 'host'`) NEVER claim `fork` or `pull_request` jobs.
3. **Secret safety:** Encrypt secrets with AES-256-GCM bound with AAD. Mask secrets server-side and runner-side (plus claim-time tokens and `::add-mask::`). Never return secret values in API responses, MCP outputs, logs, diagnoses, or audit entries.
4. **No code execution in control plane:** `cmd/api` NEVER runs repository code or arbitrary commands. Workflows compile into a static `Plan`; runners only see a `ClaimedJob`.
5. **Honest diagnostics:** Never silently ignore an unsupported GitHub Actions feature. Emit an explicit compile diagnostic (warning or error) and keep [docs/compatibility.md](docs/compatibility.md) honest. Never fake tests, stubs, or dead buttons.
6. **Migrations (goose):** Schema changes happen ONLY via a new sequential numbered goose SQL file under `migrations/` (next free number is `0070`). Migrations are forward-only in production. Any plpgsql `$$` function body MUST be wrapped in `-- +goose StatementBegin` and `-- +goose StatementEnd` (`TestDollarQuotedBodiesUseStatementBlocks` enforces this).
7. **OpenAPI contract:** Every route added or modified in `internal/api/api.go` MUST be updated in `openapi.yaml` (`TestOpenAPIRouteParity` fails CI otherwise). Regenerate `apps/web/src/lib/api.gen.ts` whenever `openapi.yaml` changes:
   ```sh
   cd apps/web && npx -y -p openapi-typescript@7.13.0 -p typescript@5.9.3 openapi-typescript ../../openapi.yaml -o src/lib/api.gen.ts
   ```
8. **Public repository hygiene:** `Dvorinka/kern` is PUBLIC. NEVER commit private hostnames, hypervisor/container/VM IDs, LAN or mesh IP addresses (for example RFC1918 or overlay ranges), private email addresses, API tokens, keys, or personal workstation paths. Describe production findings in generic architectural terms.
9. **Formatting and git rules:**
   - Zero emojis in code, comments, UI text, docs, commits, or PR descriptions.
   - Use standard ASCII hyphens (`-`), not em dashes, in new prose and docs.
   - Never commit directly to `master`. Create a branch per task (`feat/r1-1-listen-claim` or `fix/r1-7-exec-auth`).
   - Every commit MUST include the attribution line `Authored By: TDvorak <info@tdvorak.dev>` above any co-author trailers.
   - Do NOT push or open PRs unless explicitly instructed by the user.

## 3. Mandatory Verification Commands

Always run from repository root `/...` (do not hardcode absolute user paths in scripts).

```sh
# 1. Go build, vet, and unit tests (required for every Go change)
go build ./... && go vet ./... && go test ./... -count=1

# 2. Race detector (required when touching api, blobs, orchestrator, runner, telemetry)
go test -race ./internal/api ./internal/blobs ./internal/orchestrator ./internal/runner ./internal/telemetry

# 3. OpenAPI parity (required when touching routes or openapi.yaml)
go test ./internal/api -run TestOpenAPIRouteParity -count=1

# 4. Migration syntax and full up/down test (required when touching migrations/)
go test ./migrations -count=1
KERN_TEST_MIGRATIONS_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" \
  go test ./migrations -count=1

# 5. Store & API Postgres integration tests (required when touching internal/store/ or SQL)
KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" \
  go test ./internal/store ./internal/api -count=1

# 6. Frontend checks (required when touching apps/web/ or openapi.yaml)
cd apps/web && pnpm lint --threads=1 && pnpm build
# After R1.6 lands, also run:
cd apps/web && pnpm format:check && pnpm test

# 7. Docs drift check (run when docsync is installed)
docsync check --baseline .docsync-baseline.txt
```

Rules for skipped tests:
- A skipped test (`t.Skip`) does NOT count as passing verification for the surface you modified.
- If you modify `migrations/` or `internal/store/` and no throwaway `kern_test` Postgres database is reachable, STOP and report the gap explicitly instead of marking the task complete without DB evidence (spin up a disposable `postgres:16-alpine` container if Docker is available).

## 4. Sequential Task Execution Protocol (Follow Literally)

Execute [ROADMAP.md](ROADMAP.md) one task at a time:

1. **Select:** Open `ROADMAP.md` and pick the first unchecked `[ ]` task whose `Depends on:` tasks are all `[x]`.
2. **Read first:** Read EVERY file listed under `Files & Symbols:` for that task before writing any code. Grep callers before changing shared functions.
3. **Branch:** Run `git status` and ensure a clean working tree, then create a branch named `<type>/<task-id>-<short-slug>` (example: `feat/r1-1-claim-notify`).
4. **Implement minimally:** Implement ONLY what the task's `Implementation Specification:` asks for. Do not refactor unrelated files, add speculative flags, or skip edge cases. Follow existing repo patterns and style.
5. **Test:** Add focused unit tests, negative/edge-case tests (invalid input, auth/tenant rejection, race/timeout where relevant), and DB integration tests for SQL changes.
6. **Update docs and ledger:**
   - If you changed HTTP routes: update `openapi.yaml` and regenerate `apps/web/src/lib/api.gen.ts`.
   - If you added/changed env vars: update `.env.example` and the relevant doc (`docs/deploy.md`, `docs/retention.md`, `docs/compatibility.md`, etc.).
   - If you changed compatibility or security behavior: update `docs/compatibility.md` and/or `docs/security-isolation.md`.
   - Add a concise entry under `## [Unreleased]` in `CHANGELOG.md`.
   - Mark the task `[x]` in `ROADMAP.md` and append a one-line verification note (`Verified: <commands>`).
7. **Verify:** Run EVERY command listed in the task's `Acceptance Criteria & Verification:` section plus the applicable gates from Section 3. Fix all errors before proceeding.
8. **Diff audit:** Run `git diff` and check for: leaked secrets or private infrastructure identifiers, emojis, accidental deletions, debug prints, or unrelated changes.
9. **Commit locally:** Stage explicit file paths (never `git add -A` on a shared tree) and commit with `Authored By: TDvorak <info@tdvorak.dev>`. Then move to the next unchecked task.

Circuit breaker: If a verification check fails twice on the same root cause, stop guessing, summarize exact errors and files checked, and report the blocker clearly to the user.

## 5. Known Codebase Pitfalls

| Pitfall | Detail and Rule |
| --- | --- |
| Gin wildcard collision | Gin panics if a static route collides with a param segment (for example `/runners/jit` vs `/runners/:id`). That is why enrollment uses `POST /enroll-tokens` and JIT creation uses `POST /runners`. Check `internal/api/api.go` before naming new routes. |
| Goose `$$` body splitting | Without `-- +goose StatementBegin` / `-- +goose StatementEnd`, goose splits plpgsql functions on `;` and crash-loops `cmd/api` at startup. Always run `go test ./migrations`. |
| `workflow_versions.trusted` | Untrusted PRs and ad-hoc `kern exec` bundles must never pollute `LatestWorkflowVersion`, cron schedules, or runner prime runs. Always keep `trusted = true AND valid = true` filters. |
| `ClaimJob` CTE invariants | Do not weaken `p.org_id = me.org_id`, `claims_paused = ''`, host-executor exclusion of `fork`/`pull_request`, `runners.concurrency` slot-ratio yield, `proj_caps`/`token_caps` `FOR UPDATE`, `not_before`, or the starvation guard (current `claimStarveAfterSeconds = 180`, a maximum 180s wait before FIFO precedence; higher priority and eligibility gates still apply first). |
| Runner work-root & cache paths | Containerized jobs mount `<work-root>/_cache` at `/kern/cache` and use `/github/cmd` for file commands. Host executors run directly on the host OS with isolated `HOME` and `KERN_TOOL_BIN` on Windows. |
| `oxfmt` config | `apps/web/.oxfmtrc.json` carries the repo style (tabs, double quotes, semicolons, 100-col, trailing commas); generated `apps/web/src/lib/api.gen.ts` and `apps/web/src/lib/world-land.ts` are ignored. Run `pnpm format:check` from `apps/web` before committing UI or docs changes. |
| `GET /api/v1/exec/:id` RBAC | Admin-only on the `admin` group (admin role + admin token scope), covered by `TestExecRBAC`; keep create/read/stdin/cancel admin-gated. |
| `TestOpenAPIRouteParity` | Every Gin route in `internal/api/api.go` (stripped of `/api/v1`, `:param` converted to `{param}`) must exist under the matching HTTP method in `openapi.yaml`. |
| `openapi-typescript` peer TypeScript | `openapi-typescript` 7.13 declares a `typescript` ^5.x peer while the app builds on TypeScript 7; use the pinned TypeScript 5 regeneration command in Section 2 (the CI `web` job runs the same freshness diff). |
| `buildx` builder metadata | Never let runner cache GC delete `_cache/buildx`; jobs expect `BUILDX_BUILDER=kern` to self-heal if missing. |
| `GHCR_TOKEN` vs `GITHUB_TOKEN` | GitHub App installation tokens (`ghs_*`) cannot push container packages to GHCR. Keep `secrets.GHCR_TOKEN \|\| secrets.GITHUB_TOKEN` (PAT-first order). |
| Public docs/issues | Never paste real production IPs, hypervisor hostnames, container/VM IDs, tokens, or emails into repo files, issues, or PRs. |

## 6. Key Reference Docs

- [ROADMAP.md](ROADMAP.md) - Ordered execution backlog (`R1.1`..`R8.4`) to `v1.0.0`.
- [plan.md](plan.md) - High-level milestone ledger (`M0`..`M8`, `W1`..`W5`).
- [project.md](project.md) - Original product specification (see top notice for settled deviations).
- [docs/architecture.md](docs/architecture.md) - Implemented architecture and ADRs.
- [docs/compatibility.md](docs/compatibility.md) - Honest GitHub Actions feature matrix.
- [docs/security-isolation.md](docs/security-isolation.md) - Trust tiers, egress policy, masking, sandboxing.
- [docs/production.md](docs/production.md) - Production/enterprise gap summary.
- [docs/sso-oidc.md](docs/sso-oidc.md) - Generic OIDC SSO design and behavior (`R7.1`, implemented).
- [docs/audits/2026-11-21-platform-audit.md](docs/audits/2026-11-21-platform-audit.md) - Audit findings and 2026-12-24 resolution ledger.
