---
name: kern-offload
description: Offload heavy builds, tests, Android/Gradle/Kotlin/Rust/Docker work, and local web-app previews to a KERN CI fleet instead of the local machine. Use when RAM/CPU are constrained, when the user mentions kern exec, remote builds, fleet offload, or shared live preview URLs, or before running Gradle/Android/large compile/test jobs locally.
---

# kern-offload

Heavy work belongs on the KERN fleet, not on a constrained laptop. Prefer the
smallest complete path: one `kern exec` command. Do not hand-author workflow
YAML unless the job genuinely needs multiple jobs, services, caches, or custom
permissions.

## Decide quickly

Offload these:

- Gradle/Android/Kotlin/Java builds, lint, connected tests
- Rust release builds, Docker image builds, large test matrices
- Web builds whose output should be inspected through a shared preview URL
- Anything expected to pressure local RAM, CPU, thermals, or swap

Keep local: trivial edits, fast typechecks, small unit tests, commands under
about a minute.

## Preferred CLI path

Run from the repository. Project inference uses the git remote when it matches
a KERN project; pass `--project <slug>` otherwise.

```sh
# Build and pull outputs back. Flags belong before `--`.
kern exec \
  --artifact app/build/outputs \
  --pull build-results \
  -- ./gradlew assembleDebug --no-daemon --stacktrace

# Shell syntax needs --run.
kern exec --run 'npm ci && npm run build' --artifact dist --pull dist-local

# Build a static web app and receive a shared live preview URL.
kern exec --run 'npm ci && npm run build' --serve dist

# Expose a dev server started by the command.
kern exec --run 'npm run dev -- --host 127.0.0.1' --expose 5173
```

Useful flags:

- `--runs-on linux,x64` — pick the fleet lane. Labels are ANDed.
- `--input key=value` or `--inputs '{"key":"value"}'` — dispatch inputs.
- `--exclude GLOB` and `.kernignore` — keep large non-inputs out of the bundle.
- `--detach` — dispatch and return. `--wait` — keep streaming an expose run.

Runners already keep persistent Gradle/npm/pnpm caches and fleet mirrors; do not
add cache steps or override `GRADLE_USER_HOME`/`npm_config_cache`.

The command bundles tracked + untracked nonignored files, uploads
content-addressed bytes, streams logs, extracts artifacts with `--pull`, and
exits with the run conclusion. Ctrl-C cancels the remote run.

## Preview rules

- `--serve DIR` serves static output after the build command succeeds.
- `--serve` uses KERN's provisioned Node runtime; a full tmpfs runner work root breaks provisioning.
- `--expose PORT` exposes any TCP server the command leaves running.
- Bind app servers to `127.0.0.1`; the tunnel connects from inside the job.
  `0.0.0.0` is unnecessary and can expose trusted host-network jobs on the
  runner LAN.
- No setup needed: without `KERN_PREVIEW_URL` on the control plane, the job
  starts a Cloudflare quick tunnel and the CLI prints a public
  `https://<name>.trycloudflare.com` URL (first open can take ~30s). With
  `KERN_PREVIEW_URL` set, the control plane mints its own revocable URLs.
- Preview URLs are bearer-capability links. Anyone with the URL can open it.
  They expire, end with the job, and can be revoked from the run UI, API, or
  MCP.
- Cookies/authorization/proxy-authorization headers are stripped and `Set-Cookie` is removed, so
  cookie login does not work through a preview. Application websocket upgrades
  are proxied through the tunnel byte stream.
- Previews close after `--ttl` (default 1h, max 6h; MCP `ttl`). Close one
  early with `kern runs cancel <run>` or MCP `kern_cancel_run` — do that once
  the user has seen it. Quick-tunnel URLs are public, change every run, and are
  meant for showing builds, not production traffic. Over MCP the URL appears in the job log as `KERN preview: <url>`.

## MCP path

Use MCP when the agent has MCP plus a shell/HTTP client but no kern CLI. Do not
put source bytes into MCP JSON.

1. Create a tar.gz of the source locally.
2. Hash it. Probe `GET /api/v1/projects/:project/source/resolve?sha256=<digest>`.
3. On a miss, `PUT /api/v1/projects/:project/source?sha256=<digest>` with the
   same bearer token and `--data-binary`.
4. Call `kern_exec_command` with `project`, `command`, `bundle_ref`, and any
   `artifacts`, `runs_on`, `serve`, `port`, or `expose` values.
5. Wait with `kern_wait_run`; inspect with `kern_get_run` and `kern_step_log`.
6. Download artifacts with `GET /api/v1/artifacts/:id/download` and extract.
7. Manage previews with `kern_create_preview`, `kern_list_previews`, and
   `kern_revoke_preview`.

Use `kern_trigger_run` with `workflow_yaml` only when the generated one-job
shape is insufficient.

To validate a candidate patch before pushing, call `kern_exec_repro` with
`project`, `patch_diff` (unified diff, workspace-relative paths only),
`command`, and optional `runs_on`/`timeout_seconds`/`ref`/`sha`. It runs in a
forced `fork`-trust sandbox (no repository secrets, read-only rootfs, dropped
capabilities, no docker socket, egress-filtered) and returns `run_id` plus
`job_ids`; wait and diagnose like any other run. For autonomous failure
triage, subscribe to `GET /api/v1/events/stream` (SSE `ci.failure.actionable`)
or configure `agent_webhook_url` with a signed secret — events carry the
diagnose bundle and an optional 60-minute PR-scoped `ci-fixer` token.

## Enforcement hook

`offload-guard.sh` (next to this file) is a Claude Code `PreToolUse` hook for
the Bash tool. Under memory/CPU pressure it blocks heavy local builds and
replies with the `kern exec` command to run instead. When it blocks you, run
that command; do not retry locally. `KERN_LOCAL=1 <cmd>` is only for when the
user explicitly asked for a local build. Install:

```json
{"hooks": {"PreToolUse": [{"matcher": "Bash", "hooks": [
  {"type": "command", "command": "~/.agents/skills/kern-offload/offload-guard.sh"}]}]}}
```

Tune with `KERN_OFFLOAD=always|auto|off` and `KERN_OFFLOAD_MIN_MEM_GB` (default 8).
Run `offload-guard.test.sh` after editing the patterns.

## Hard rules

- Never reference the local machine's paths inside the remote command.
- Never inline secrets; use project/org secrets server-side.
- Do not offload junk workloads. Cancel mistakes with `kern runs cancel`.
- If a run is queued, inspect runner labels with `kern runners list`; most
  offload failures are label mismatches, not fleet failures.
