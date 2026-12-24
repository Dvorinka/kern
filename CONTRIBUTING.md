# Contributing to KERN

Thanks for your interest in KERN. KERN is a distributed, self-hosted CI/CD
control plane written in Go with a React 19 web console - contributions should
meet production standards for correctness, security, and clarity.

By participating in this project, you agree to abide by our
[Code of Conduct](CODE_OF_CONDUCT.md).

## Prerequisites

- Go 1.27+
- Docker (for integration containers and runner execution)
- PostgreSQL 16+
- Node.js 24+ and `pnpm` (for `apps/web`)
- [`just`](https://github.com/casey/just) (recommended task runner)

Read [AGENTS.md](AGENTS.md) for non-negotiable engineering invariants and
[ROADMAP.md](ROADMAP.md) for the milestone history and active plan.

## Local Setup

```sh
just dev      # control plane on :8080 (migrations + bootstrap admin run at boot)
just runner   # runner agent, enrolls and heartbeats against :8080
cd apps/web && pnpm install --frozen-lockfile && pnpm dev   # console on :5173
```

## Verification Gates

Run the checks that cover your change before opening a pull request:

```sh
# Go build, vet, and unit tests
go build ./... && go vet ./... && go test ./... -count=1

# Race detector (required for api, blobs, orchestrator, runner, telemetry)
go test -race ./internal/api ./internal/blobs ./internal/orchestrator ./internal/runner ./internal/telemetry -count=1

# OpenAPI route parity and generated TypeScript client freshness
go test ./internal/api -run TestOpenAPIRouteParity -count=1
cd apps/web && npx -y -p openapi-typescript@7.13.0 -p typescript@5.9.3 \
  openapi-typescript ../../openapi.yaml -o /tmp/kern-api.gen.ts && \
  diff -u src/lib/api.gen.ts /tmp/kern-api.gen.ts

# Postgres migrations and store/API integration tests
KERN_TEST_MIGRATIONS_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" \
  go test ./migrations -count=1
KERN_TEST_DATABASE_URL="postgres://kern:kern@localhost:5432/kern_test?sslmode=disable" \
  go test ./internal/store ./internal/api -count=1

# Frontend lint, format, unit tests, and build
cd apps/web && pnpm lint --threads=1 && pnpm format:check && pnpm test && pnpm build
```

A skipped database or migration test does not count as passing verification.
Use a disposable `postgres:16-alpine` container when no local `kern_test`
database is running.

## Browser E2E Tests

The Playwright suite (`apps/web/e2e/`) runs against a live `kern-api` instance
backed by disposable PostgreSQL and the built web bundle (`KERN_WEB_DIR=apps/web/dist`),
never mocked endpoints.

```sh
cd apps/web && pnpm install --frozen-lockfile && pnpm exec playwright install chromium
KERN_E2E_URL=http://127.0.0.1:8082 \
KERN_E2E_EMAIL=admin@kern.local \
KERN_E2E_PASSWORD=kern-admin-password \
  pnpm test:e2e
```

Optional environment variables: `KERN_E2E_RUNNER_JOIN_TOKEN` (default
`kern-runner-join`) and `KERN_E2E_CHROMIUM_PATH` (points at an existing
Chrome/Chromium binary when browser downloads are unavailable).

## Non-Negotiable Rules

- **Tenant isolation:** Every store query, REST handler, MCP tool, artifact,
  exec session, deployment, and preview enforces `org_id`. Foreign org IDs
  return `404`, not `403`.
- **Trust tiers:** Repository secrets and `id-token: write` are never issued to
  `fork` or `pull_request` tiers. Host executors never claim untrusted jobs.
- **Static control plane:** `cmd/api` never runs repository code. Workflows
  compile into static plans.
- **Migrations:** Schema changes happen only via sequential forward-only goose
  SQL files under `migrations/`. Wrap plpgsql `$$` bodies in
  `-- +goose StatementBegin` and `-- +goose StatementEnd`.
- **OpenAPI parity:** Every route added or modified in `internal/api/api.go`
  must update `openapi.yaml` and regenerate `apps/web/src/lib/api.gen.ts`.
- **Honest diagnostics:** Unsupported GitHub Actions features emit explicit
  compile diagnostics. Keep [docs/compatibility.md](docs/compatibility.md)
  accurate.
- **Public repository hygiene:** Never commit secrets, tokens, private
  hostnames, LAN/mesh IP addresses, or personal workstation paths.
- **Formatting and commits:** Use standard ASCII hyphens and no emojis in code,
  docs, commits, or PRs. Work on a feature branch (never commit directly to
  `master`).

## Where to Start

Browse [docs/README.md](docs/README.md) for the full documentation index.
Good first contributions include workflow compatibility edge cases, expression
functions, CLI ergonomics, store/API integration tests, and console
accessibility improvements. Open an issue before starting large architectural
changes.
