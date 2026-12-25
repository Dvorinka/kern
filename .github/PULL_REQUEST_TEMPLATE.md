## Problem

<!-- What changed and why. Link the related issue if one exists. -->

## Solution

<!-- Concise summary of the behavior change. -->

## Verification

- [ ] `go build ./... && go vet ./... && go test ./... -count=1`
- [ ] `go test -race` run on affected packages (`api`, `blobs`, `orchestrator`, `runner`, `telemetry`)
- [ ] `KERN_TEST_DATABASE_URL` / `KERN_TEST_MIGRATIONS_URL` run (if SQL or `migrations/` changed)
- [ ] `openapi.yaml` updated, `TestOpenAPIRouteParity` green, `apps/web/src/lib/api.gen.ts` regenerated (if routes changed)
- [ ] `cd apps/web && pnpm lint --threads=1 && pnpm format:check && pnpm test && pnpm build` (if UI or OpenAPI changed)
- [ ] Docs updated (`docs/`, `CHANGELOG.md`) and no private hostnames, IPs, or secrets introduced
