# Contributing to KERN

Thanks for your interest. KERN is a distributed, self-hosted CI/CD platform
written in Go — the bar for contributions is production quality, not prototypes.

## Setup

Requires Go 1.27+, Docker, PostgreSQL 16, `just`, and Node/pnpm for `apps/web`.

Read [AGENTS.md](AGENTS.md) for engineering invariants and [ROADMAP.md](ROADMAP.md)
for the ordered backlog (`R1.1`..`R8.4`) to `v1.0.0`.

```sh
just dev      # control plane on :8080 (migrations + bootstrap run at boot)
just runner   # runner agent, registers against :8080
just build && just test && just vet
go test ./internal/api -run TestOpenAPIRouteParity -count=1
cd apps/web && pnpm install && pnpm build && pnpm lint
```

Store integration tests require `KERN_TEST_DATABASE_URL` pointing at a throwaway
Postgres database whose name contains `kern_test`. Migration up/down tests
require `KERN_TEST_MIGRATIONS_URL`.

## Browser E2E tests

The Playwright suite (`apps/web/e2e/console.spec.ts`, script `pnpm test:e2e`)
runs against a real `kern-api` with a disposable Postgres database and the
built web bundle (`KERN_WEB_DIR=apps/web/dist`), never mocked endpoints. It
uses the bootstrap admin credentials and drives a real runner claim/step/log
session through the runner HTTP protocol to seed a failed and passed run.

```sh
cd apps/web && pnpm install && pnpm exec playwright install chromium
# Start a disposable Postgres + kern-api (for example on :8082 with
# KERN_WEB_DIR=apps/web/dist, KERN_DATABASE_URL pointing at the throwaway DB,
# and KERN_BOOTSTRAP_EMAIL/PASSWORD set), then:
KERN_E2E_URL=http://127.0.0.1:8082 \
KERN_E2E_EMAIL=admin@kern.local \
KERN_E2E_PASSWORD=kern-admin-password \
  pnpm test:e2e
```

`KERN_E2E_URL`, `KERN_E2E_EMAIL`, `KERN_E2E_PASSWORD` and
`KERN_E2E_RUNNER_JOIN_TOKEN` (default `kern-runner-join`) configure the run.
`KERN_E2E_CHROMIUM_PATH` optionally points Playwright at an installed
Chrome/Chromium binary when browser downloads are unavailable. The suite
asserts zero unexpected console errors and zero horizontal overflow at
`1440x900` and `390x844` in both light and dark themes.

## Rules

- All schema changes via versioned goose migrations only.
- Secrets are AES-256-GCM at rest, masked server-side in logs, never delivered
  to `fork`/`pull_request` trust levels. Do not weaken this.
- The control plane never executes repository code; the runner only ever sees
  a `ClaimedJob`.
- Unsupported GitHub Actions features must produce compile diagnostics —
  never silently ignore them. Keep `docs/compatibility.md` honest.
- `gofmt`, `go vet`, `go test` (including `TestOpenAPIRouteParity`) and `pnpm build` must pass before opening a PR.

## Scope

See [ROADMAP.md](ROADMAP.md) for remaining work (`R1.1`..`R8.4`), `plan.md`
for completed milestones, and `docs/compatibility.md` for the feature matrix.
Good first contributions: workflow-compat edge cases, expression functions,
store tests, dashboard polish. Discuss large changes in an issue first.
