# Configuration and settings contract

Status: planned cross-cutting workstream (2026-12-27). This document defines the
shared contract; the implementation slices are listed in [ROADMAP.md](../ROADMAP.md).

## Goal

Operators must be able to configure and operate KERN from the web Settings
page, the CLI, or MCP without editing ENV files or deployment manifests. ENV
remains supported as bootstrap and fallback input, but a setting saved from the
app, CLI, or MCP is authoritative: it wins over ENV and updates the matching
entry in the managed ENV file.

## Precedence and source of truth

Effective value order, highest first:

1. Persisted explicit override written through the app, CLI, or MCP.
2. Process ENV or the managed ENV file value, when no explicit override exists.
3. Typed schema default.

Rules:

- A `set` stores an explicit override, validates it, audits it, applies it
  immediately when hot-reloadable (otherwise marks `restart_required`), and
  writes the same value to the managed ENV file entry.
- An `unset` removes the explicit override and removes the managed ENV entry so
  ENV or the schema default can supply the value again.
- `sync` reconciles the managed ENV file from persisted overrides
  idempotently. Startup also applies persisted overrides after reading ENV and
  repairs managed ENV entries from stored settings.
- If someone edits a managed ENV entry that has an explicit override, the
  persisted override still wins. The UI, CLI, and API surface the drift and
  `sync` repairs it.
- Values marked `bootstrap_only` in the registry stay ENV-only because they are
  needed before the database or key store exists. They are shown read-only in
  settings surfaces and never written by the settings sync.
- Secret settings are sealed at rest in the database or secret store, never
  returned by read APIs, logs, CLI output, or MCP. The managed ENV file is mode
  `0600`; secret writes accept values from stdin/prompt, never positional CLI
  arguments.

## Managed ENV file

- Path: ``KERN_ENV_FILE`` (default: ``/opt/kern/.env` (production Compose layout)`), configurable for
  Compose, systemd, Helm, and development layouts.
- Writeback is atomic: hold a per-file lock, write a temporary file mode `0600`,
  fsync, rename over the target, and keep a bounded timestamped backup. Refuse
  symlinks and preserve comments, ordering, and unmanaged keys.
- The managed file contains only keys owned by the settings registry plus
  untouched lines. Writeback failure is reported as `env_sync: pending` or
  `error` with the path and reason; a failed write must not be reported as
  success. The stored override remains effective while sync is retried or the
  path is fixed.
- Bootstrap-only and release-lifecycle values are never rewritten by settings.

## One schema, all surfaces

One typed registry is the only list of settings. Each entry declares key, type,
scope, default, ENV variable, secret flag, validation, whether it is
hot-reloadable or restart-required, and whether it is bootstrap-only. The
registry feeds the UI form, API validation, generated CLI/MCP help, docs, and
tests. Adding a setting must be a one-place change plus tests.

### Web Settings

The Settings page renders registry groups and fields from the schema. Each field
shows the effective value, source badge (`App override`, `Environment`,
`Default`), ENV variable name, restart state, and validation errors. Secret
fields are write-only and show only `set` or `not set`. Actions: save, reset to
ENV/default, preview changes, and sync managed ENV file. The page reports
`env_sync` state and never requires a manual ENV file edit for normal setup.

### API

- `GET .../settings/schema`: registry metadata without secret values.
- `GET .../settings/runtime` (or app equivalent): effective values, source,
  scope, restart and `env_sync` state; secrets redacted.
- `PATCH` or `PUT .../settings/runtime`: validated batch or single-key update;
  optional dry-run preview; audit each key.
- `DELETE .../settings/runtime/:key`: unset explicit override and managed ENV
  entry.
- `POST .../settings/runtime/sync`: idempotent ENV writeback reconciliation.
- Authorization uses the app's owner/admin RBAC and write scope; mutations keep
  CSRF/origin checks and audit records. Every UI action calls these routes.

### CLI

``kern` settings list|get|set|unset|sync|diff|schema` (names may add existing
noun aliases) with `--json`, `--dry-run`, `--yes` where applicable. Secrets use
stdin or an interactive prompt. Output distinguishes effective source, restart
state, and ENV sync status. Exit codes match the app's API/CLI conventions.

### MCP

Read and write tools use the same schema, scopes, RBAC, redaction, and audit as
the API. Reads return effective values and sources without secrets. Writes
support preview first with explicit confirmation, and destructive reset/sync
follow the same confirmation rules as CLI. A read-only token cannot write. A
`schema` resource exposes the registry for agents; no human-approval-only
action is added to MCP.

## Acceptance gates

1. Precedence matrix: ENV only, default only, explicit override, ENV edit under
   override, reset, reset with invalid ENV, secret values, restart-required vs
   hot-reloadable.
2. Every setup flow that previously required a hand-edited ENV file works from
   UI, CLI, and MCP on a fresh database, with managed ENV updated.
3. Round-trip: change via UI, CLI, and MCP; restart the process; value remains
   effective and ENV matches; unset falls back; sync repairs drift.
4. Atomic writeback tests for comments, unknown keys, mode `0600`, symlink
   refusal, concurrent writers, read-only path, failed write reporting and
   backup retention.
5. Secret redaction in API, CLI, MCP, logs, audit, HTML, and error paths.
6. Audit, RBAC, CSRF, scope, and MCP confirmation parity; docs generated and
   route parity checks green.

## Bootstrap boundary for KERN

The following remain bootstrap-only in this workstream: `KERN_DATABASE_URL`, `KERN_SESSION_SECRET`, `KERN_SECRET_KEY`, `KERN_HTTP_ADDR`, `KERN_WEB_DIR`, `KERN_BOOTSTRAP_*`, the release/updater values (`KERN_VERSION`, `KERN_RELEASE_REPO`), and per-runner host bootstrap variables (`KERN_RUNNER_JOIN_TOKEN`, `KERN_RUNNER_NAME`, mounts).

Everything else that currently comes from ENV is registered as a runtime
setting and can be managed from Settings, CLI, and MCP.

## Current gap and target surfaces

`internal/config/config.go` reads `KERN_*` env values; org and project
policy currently live in `orgs.settings` JSON plus project settings
(`internal/api/handlers_misc.go`, `GET/PUT /api/v1/settings`,
`GET/PUT /api/v1/projects/:project/settings`). The UI at
`apps/web/src/routes/settings.tsx` covers org/project policy, while image,
OIDC, GitHub App, cache/retention, blob/S3, quotas, CORS, and scheduling
settings are env-only. The CLI now exposes every existing org/project policy
key via `kern settings get|list|set|unset|keys` (including `artifact_quota_mb`,
`max_concurrent_jobs`, `notify_*`, `agent_webhook_*`, `min_runner_version`,
`quarantine_dev_runners`, `auto_connect_repos`, and secret input via
stdin/prompt); MCP still reads/writes project/org policy through
`manage_settings`, with no runtime registry surface yet. Add a typed registry
and instance-settings table (next migration after
`migrations/0070_projects_archived.sql`), resolve settings over
ENV, extend the settings endpoints and UI Runtime tab, make CLI
registry-driven including `list|get|set|unset|sync|diff|schema`, and add MCP
read/preview/confirm-write tools plus a schema resource.
