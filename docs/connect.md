# Connecting a repository

KERN does not work like a GitHub-hosted runner pool. Nothing needs to change
inside the workflow file beyond the `runs-on` labels — and even that is only a
label match, not an image selection. Three pieces have to line up:

## 1. The GitHub App is installed on the repo

The App (`kern-ci` on the production instance, or a per-org App created via
**Projects → Connect GitHub**) is the event source. It watches `push` and
`pull_request` on every repo it can see and delivers them to
`POST /api/v1/webhooks/github`. If the App is not installed on the repo,
nothing reaches the control plane.

## 2. A KERN project is bound to the repo

```sh
kern projects create --slug myrepo --repo-full-name Dvorinka/myrepo
```

`repo_full_name` (`owner/name`) is the binding key. When a push arrives for
`Dvorinka/myrepo`, the control plane finds the project, reads
`.github/workflows/` at the pushed SHA through the contents API, compiles each
workflow, and queues a run.

For repos on the same host you can bind `local_path` instead and sync
manually, but webhook-driven runs need `repo_full_name`.

## 3. `runs-on` must match a runner's labels — usually zero YAML changes

Every registered KERN runner implicitly carries `self-hosted` and `kern`, plus
whatever `--labels` it was enrolled with. A job is claimable when its
`runs-on` set is a subset of some online runner's labels.

On this fleet every runner is also enrolled with `ubuntu-latest` and
`ubuntu-24.04`, so an unmodified GitHub workflow claiming `ubuntu-latest`
matches verbatim — the file does not need to change at all. If your runners
lack that label, point `runs-on` at `self-hosted` (or `kern`) instead, or add
the label at enroll time: `kern-runner join --labels ubuntu-latest,linux,x64`.

Two things people trip on:

- **`runs-on` is label-matching, not image selection.** The OS/toolchain
  comes from the job's `container:` (or `KERN_DEFAULT_IMAGE`, and the
  compiler's label->image map for common GitHub labels). `ubuntu-latest` as a
  *label* says "any self-hosted box answers this," nothing more.
- **Baseline job image:** Point `KERN_DEFAULT_IMAGE` at the published
  `ghcr.io/dvorinka/kern-ubuntu:26.04` image (see `.env.example`) for the
  common GitHub-hosted toolset (`curl`, `make`, `gcc`, `cmake`, `jq`, `sudo`,
  `git-lfs`, `python3`, `gh`, Playwright dependencies); bare `ubuntu:24.04`
  lacks those packages. Language toolchains remain with `setup-*` actions.

## What does NOT change

- `on:` triggers, `needs`, matrices, `if`, expressions, `env`, secrets
  scoping, `actions/checkout`, `actions/cache`, artifacts — the compiler
  handles the YAML as written. The honest feature matrix lives in
  `docs/compatibility.md`; unsupported constructs produce diagnostics, never
  silent passes.
- Secrets stay server-side. Fork PRs run with `trust_level=fork`: no secrets,
  their own cache scope, and (when `fork_gate` is set) an approval hold before
  the first job claims.

## tl;dr

Install the App, create the project, done. On this fleet `runs-on` needs no
edit at all — `ubuntu-latest` already resolves to a live runner.

## MCP (agents)

KERN exposes one task-shaped MCP server (`2025-06-18` / `2025-03-26`) over two
transports with the same auth, scopes, tenant isolation, confirmations and
audit path as the REST API:

- **Streamable HTTP:** `POST/GET/DELETE /api/v1/mcp` with `Authorization: Bearer <token>`, `Mcp-Session-Id` sessions and an SSE notification stream.
- **stdio bridge:** `kern mcp serve` forwards newline-delimited JSON-RPC from stdin to the same HTTP endpoint using the active CLI profile or `KERN_TOKEN`.

Install a client config without touching the rest of its file:

```sh
kern mcp install claude --dry-run    # sanitized KERN-entry preview; codex, cursor, opencode, vscode too
kern mcp install claude              # writes only the KERN entry, preserving existing config (0600/previous mode)
```

Or open **Connect** in the console (`/connect`): create a scoped token, copy
the config snippet for your client, and see each token's last-connected timestamp
(`api_tokens.last_used_at`, refreshed when an agent initializes MCP).

The 30 canonical tools are grouped by job, not by endpoint (`find_projects`,
`get_project`, `find_runs`, `get_run`, `diagnose_run`, `control_run`,
`manage_project`, `manage_runners`, `manage_deployments`, `manage_secrets`,
`manage_tokens`, `manage_org`, `manage_invites`, `list_webhooks`, `list_audit`,
`doctor`, and more). All previous `kern_*` names remain accepted as aliases for
one release. The full generated catalog, input schemas, resources, prompts and
annotations lives in [docs/mcp.md](mcp.md); every API operation's CLI/MCP
decision lives in [docs/coverage.md](coverage.md), enforced by
`go test ./internal/agentdocs` in CI.

Safety contract:

- API tokens default to the `read` scope; writes require `write`, admin operations
  require `admin` scope plus an admin/owner role.
- Risky writes (`cancel`, `approve`, `revoke`, `delete`, `drain`, `rollback`,
  `promote`, `reject`, `disconnect`, `clear_cancelled`) return a preview and
  change nothing until the call passes `confirm: true` (CLI: `--dry-run`, then `--yes`).
- Logs, summaries and workflow text are marked as untrusted data. Secret values
  are never returned; the secrets tools only accept values and list names/scopes.
- Every agent write records an audit event with the acting token's id, name and
  prefix.

`kern mcp serve` needs no extra network path: it is a stdio bridge to the
control plane, so it inherits the same project/label grants and PR restrictions.

## Autonomous CI-fixer dispatch

Configure `agent_webhook_url` / `agent_webhook_secret` in org settings (or a
project override for the URL/secret) and set `agent_auto_token=on` to receive
`ci.failure.actionable` events. Only non-retryable `code`/`config` verdicts
fire; transient `flake`/`infra`/retrying failures stay quiet. Each event POSTs
JSON signed with `X-Kern-Signature: sha256=<hmac>` and is also streamed to
authenticated clients on `GET /api/v1/events/stream` with
`?project=<slug>`-independent org scoping (SSE `event: ci.failure.actionable`).
The payload carries the `kern_diagnose_run` failure bundle and, when
`agent_auto_token=on` and the run is a pull request, a 60-minute PR-scoped MCP
token (`profile=ci-fixer`, read+write, narrow to the project and PR).

`kern_exec_repro` (write scope) is the safe pre-push validator: it accepts
`{project, ref, sha, patch_diff, command, runs_on, timeout_seconds}`, refuses
patches with escaping or `.git/` paths, generates a digest-scoped hidden
`.kern/exec/` workflow, and forces `trust_level = fork` (read-only rootfs,
dropped capabilities, no docker socket, no repository secrets, egress-filtered)
without adding a visible workflow row. It returns `run_id` and `job_ids`;
follow with `kern_wait_run` / `kern_diagnose_run`.

Scopes apply: read/list/search/wait/diagnose tools need `read`, write actions (trigger/rerun/cancel/sync/remediation/deployment approval, preview create/revoke, secret/variable writes only with admin) need `write`, and admin operations (runner management, members, org settings, audit, live exec) need `admin` plus the admin org role - matching the HTTP routes they mirror. Legacy `kern_approve_run`, `kern_set_runner_drain` and `kern_exec_job` map to the same checks.

## Auto-connect repositories on install

Set org setting `auto_connect_repos=on` (default `off`) before installing the
GitHub App. GitHub App `installation` (`created`) and
`installation_repositories` (`added`) webhooks then idempotently create a
project for each repository delivered for the matching org (matched by
registered `app_id`, then account login against the org slug, then the
single-org fallback; ambiguous multi-org deliveries are ignored rather than
guessed) and run initial workflow discovery for it. Slugs derive from the
repository name (`acme/Billing API` -> `billing-api`) with numeric suffixes
when another repository already owns the slug; re-deliveries and existing
projects are reused, never duplicated. `removed`/`deleted` deliveries are
audited (`github.installation_removed`) without deleting projects or run
history. The App manifest subscribes to both installation events.

## Instance runtime settings

Every non-bootstrap `KERN_*` control-plane variable lives in a typed registry and can be read or changed at runtime instead of hand-editing `/opt/kern/.env`. A write persists the value, applies it live when the setting is hot, and projects it back into the managed env file (`KERN_ENV_FILE`) atomically, so a restart keeps it. Bootstrap secrets (`KERN_DATABASE_URL`, `KERN_SESSION_SECRET`, `KERN_SECRET_KEY`, listen address, release repo) stay read-only and must be set in the environment.

```sh
kern settings schema                       # typed registry: key, env var, type, reload behavior
kern settings list --scope runtime         # effective source (override > env > default) and drift
kern settings get --scope runtime oidc_issuer
kern settings set --scope runtime oidc_issuer https://idp.example.com
kern settings set --scope runtime oidc_client_secret   # prompts; pass `-` to read stdin
kern settings diff                         # keys whose env-file value drifted
kern settings sync --yes                   # rewrite the managed env file from persisted values
kern settings unset --scope runtime oidc_issuer --yes
```

`set --dry-run` previews without persisting. `unset` and `sync` rewrite the env file and require `--yes`. Values that are not hot-reloadable are persisted and reported under `restart_required`; everything else is live. Secrets are sealed with AES-256-GCM, masked in responses and audit rows, and never returned.

Agents reach the same surface through the `manage_settings` MCP tool: `action=schema` (read), `list_runtime`, `set_runtime` (with `key`, `value`, optional `dry_run`), and the confirm-gated `unset_runtime` and `sync_env`. The legacy `kern_get_settings`, `kern_set_settings`, `kern_unset_setting` and `kern_sync_settings_env` names alias the same actions, and the read-only `kern://settings/schema` resource serves the registry to MCP clients. Every runtime action needs the `admin` scope and the admin org role; restricted tokens cannot reach them.

## Shared runner pools and tenant tokens

A runner pool is a label. Enroll the machines that should take that work with it (`kern-runner join --labels pool-a,linux,docker`) and do not put `pool-a` on anyone else's runners. Claim matches `runs-on` as a subset of the runner's labels, and every runner already counts as `self-hosted` and `kern`. A job that asks only for `self-hosted,linux,docker` can still land on a private runner that also carries those labels. Isolation holds when the workflow's `runs-on` includes the pool label and other tenants' runners do not.

Mint one token per tenant:

```sh
kern token create --name pool-team-a --scopes read,write \
  --projects team-a --labels pool-a,linux,docker \
  --concurrency 4
```

`projects` limits every read and dispatch to those slugs. Runs, artifacts and steps outside the list look like a missing resource. Secrets, runners, org settings, audit, webhooks, usage, live exec and cache stay on a session or an unrestricted token; restricted tokens cannot reach them over REST or MCP (their MCP `tools/list` hides the tools and resources). `labels` is checked when a run is dispatched or rerun: each job's `runs-on` must be a subset of the list, and a job with no `runs-on` is refused. Empty `projects` or `labels` means no limit on that dimension (so a label- or cap-only token can still do project/run work across the org), which is how existing tokens behave, but the token remains confined to the restricted surface.

A scoped token cannot mint a wider one and can revoke only itself, so rotating a tenant does not rotate the instance token. Child tokens (REST, MCP `manage_tokens`, legacy `kern_mint_agent_token`, and invites) cannot widen scopes, projects, labels or the concurrency cap; a capped or PR-limited caller cannot mint an unlimited or broader child.

`--concurrency` caps the in-progress jobs a token's dispatches may hold across the whole fleet. Runs record the dispatching token, and the claim query skips a capped token's queued jobs once its in-progress count reaches the cap — one tenant's burst queues behind itself instead of starving the pool. `0` (the default) is uncapped, and runs from sessions, webhooks and cron are never token-capped.

The project-level cap composes with it: `kern settings set max_concurrent_jobs N --project team-a` (`0` is uncapped). A job is claimable only while both its project and its dispatch token are under budget.

Artifacts expire 90 days after upload by default; `actions/upload-artifact` accepts `retention-days` (clamped to 1–365) to shorten or extend that per artifact. The sweeper drops the row and the blob. Delete one early with `DELETE /api/v1/artifacts/:id` or `kern artifacts delete <id>`. List them with `GET /api/v1/artifacts?run_id=`.

### Server and image deploys

KERN does not build inside the serve node's Docker daemon. A shared runner that mounted a tenant's socket would be the noisy neighbor this grant exists to prevent. The job builds on the pool and pushes to a registry the serve node can pull. The deployment job records the image tag and the serve node pulls it. Static sites stay on the simpler path: the built site artifact is uploaded and served by the target host.
