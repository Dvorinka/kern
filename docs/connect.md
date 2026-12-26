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

`/api/v1/mcp` speaks the Model Context Protocol (`2025-06-18` / `2025-03-26` streamable HTTP): `POST` handles JSON-RPC requests (stateless or session-bound via `Mcp-Session-Id`), `GET` opens the session's SSE notification stream, and `DELETE` closes the session. Any MCP-capable agent connects with an API token — create one under Settings → API tokens or `kern login`.

Client config:

```json
{
  "mcpServers": {
    "kern": {
      "url": "https://kern.example.com/api/v1/mcp",
      "headers": { "Authorization": "Bearer <token>" }
    }
  }
}
```

Tools cover project inspection, the run/job lifecycle, logs, runners, diagnostics, and scoped agent token minting:

| Domain | Tools (30 total) |
| --- | --- |
| Projects | `kern_list_projects`, `kern_get_project`, `kern_sync_project`, `kern_optimize_project` |
| Runs | `kern_list_runs`, `kern_get_run`, `kern_trigger_run`, `kern_rerun_run`, `kern_approve_run`, `kern_cancel_run`, `kern_diagnose_run`, `kern_wait_run`, `kern_predict_run` |
| Offload & Previews | `kern_exec_command`, `kern_exec_repro`, `kern_create_preview`, `kern_list_previews`, `kern_revoke_preview` |
| Jobs & Deployments | `kern_remediate_job`, `kern_approve_deployment`, `kern_exec_job` |
| Logs & Artifacts | `kern_step_log` (tail by default, `offset` to page), `kern_search_logs`, `kern_list_artifacts` |
| Runners & Health | `kern_list_runners`, `kern_set_runner_drain`, `kern_doctor` |
| Secrets & Tokens | `kern_list_secrets` (names and scopes only, never values), `kern_mint_agent_token` |

Write actions are audited under the token owner's identity. Secrets and raw logs stay masked server-side — the endpoint exposes nothing the console doesn't. Cache, environments, webhooks, settings, members and audit export remain HTTP-only for now.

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

Scopes apply: read/list/search/wait/diagnose tools need `read`, run triggers/reruns/cancellations/sync/remediation/deployment approval need `write`, and `kern_approve_run`/`kern_set_runner_drain`/`kern_exec_job` need `admin` plus the admin org role — matching the HTTP routes they mirror.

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

## Shared runner pools and tenant tokens

A runner pool is a label. Enroll the machines that should take that work with it (`kern-runner join --labels pool-a,linux,docker`) and do not put `pool-a` on anyone else's runners. Claim matches `runs-on` as a subset of the runner's labels, and every runner already counts as `self-hosted` and `kern`. A job that asks only for `self-hosted,linux,docker` can still land on a private runner that also carries those labels. Isolation holds when the workflow's `runs-on` includes the pool label and other tenants' runners do not.

Mint one token per tenant:

```sh
kern token create --name pool-team-a --scopes read,write \
  --projects team-a --labels pool-a,linux,docker \
  --concurrency 4
```

`projects` limits every read and dispatch to those slugs. Runs, artifacts and steps outside the list look like a missing resource. Secrets, runners, org settings and MCP stay on a session or an unrestricted token. `labels` is checked when a run is dispatched or rerun: each job's `runs-on` must be a subset of the list, and a job with no `runs-on` is refused. Empty `projects` or `labels` means no limit, which is how existing tokens behave.

A scoped token cannot mint a wider one and can revoke only itself, so rotating a tenant does not rotate the instance token. A capped token likewise cannot mint a higher or unlimited cap.

`--concurrency` caps the in-progress jobs a token's dispatches may hold across the whole fleet. Runs record the dispatching token, and the claim query skips a capped token's queued jobs once its in-progress count reaches the cap — one tenant's burst queues behind itself instead of starving the pool. `0` (the default) is uncapped, and runs from sessions, webhooks and cron are never token-capped.

The project-level cap composes with it: `kern settings set max_concurrent_jobs N --project team-a` (`0` is uncapped). A job is claimable only while both its project and its dispatch token are under budget.

Artifacts expire 90 days after upload by default; `actions/upload-artifact` accepts `retention-days` (clamped to 1–365) to shorten or extend that per artifact. The sweeper drops the row and the blob. Delete one early with `DELETE /api/v1/artifacts/:id` or `kern artifacts delete <id>`. List them with `GET /api/v1/artifacts?run_id=`.

### Server and image deploys

KERN does not build inside the serve node's Docker daemon. A shared runner that mounted a tenant's socket would be the noisy neighbor this grant exists to prevent. The job builds on the pool and pushes to a registry the serve node can pull. The deployment job records the image tag and the serve node pulls it. Static sites stay on the simpler path: the built site artifact is uploaded and served by the target host.
