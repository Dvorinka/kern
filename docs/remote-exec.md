# Remote execution offload (`kern exec`)

Problem: the laptop is too weak for large test suites or image builds. The fleet
is not. `kern exec` ships a working tree to a KERN runner, executes the job
there, and streams the result back so it looks local.

## Quick start

No workflow YAML is required for a one-off command:

```sh
# Android/Gradle: flags belong before --; everything after -- is the command.
kern exec --artifact app/build/outputs --pull build-results -- \
  ./gradlew assembleDebug --no-daemon --stacktrace

# Web build with a shared live preview URL.
kern exec --run 'npm ci && npm run build' --serve dist

# Existing workflow in the project.
kern exec ci --dir . --pull out/
```

`kern exec` bundles the tree, reuses the content-addressed upload when nothing
changed, dispatches to matching runners, streams step logs, extracts returned
artifacts, and exits with the run conclusion. Ctrl-C cancels the remote run.

## Design

```
laptop:  kern exec --project p --workflow <id> [--dir .] [--pull out/]
            │  1. tar.gz the working tree (git-aware: tracked + untracked, no .git)
            │     after .kernignore/--exclude filtering and size preflight
            │  2. PUT /projects/:p/source         (write auth → blob sources/<org>/<p>/<sha256>.tar.gz)
            │  3. POST /projects/:p/workflows/:id/runs {bundle_ref}
            ▼
control:   run.source.bundle_ref → claim payload
            ▼
runner:    GET /runners/jobs/:id/source → untar into workspace (replaces git clone)
           execute steps → logs/artifacts back to control plane as usual
            ▲
laptop:    4. poll step logs to stdout until the run finishes
           5. --pull: download run artifacts into ./out after completion
           6. exit code = run conclusion (0 success, 1 otherwise)
```

## Ad-hoc command ergonomics

Use `--run 'shell command'` when the command needs shell syntax, or `--` when
you want the CLI to quote argv for you. These options shape the generated
single-job workflow:

- `--artifact PATH` — repeat files, globs, or directories that must come back.
  Directories are uploaded recursively.
- `--pull DIR` — download and extract this run's artifact archives after the
  run. A single result archive extracts directly into `DIR`.
- `--runs-on linux,x64,android` — choose a fleet lane. Labels are ANDed, as in
  ordinary workflows.
- `--input key=value` / `--inputs '{"key":"value"}'` — pass dispatch inputs.
- `--detach` — return after dispatch instead of streaming logs.
- `--serve DIR` — after the command succeeds, serve a workspace-relative static
  directory until the job timeout ends it.
- `--expose PORT` — print a shared preview URL for any TCP server the command
  leaves running. `--serve` implies `--expose` at `--port` (default: a random high port).
- `--ttl 1h` — how long a preview stays up (5m–6h, default 1h). `--serve`
  counts from when serving starts; `--expose` counts from when the command
  starts, because the command is the server. At the deadline the server is
  stopped, the job finishes successfully and the URL closes.

Dependency caches need no setup. Runners point `GRADLE_USER_HOME`,
`npm_config_cache`, `pnpm_config_store_dir` and friends at their persistent
cache mount, which also carries the fleet Gradle/npm mirrors, so repeat builds
reuse downloaded dependencies. Do not add `actions/cache` steps or override
those variables: that bypasses the mirror and the local cache.

Expose runs normally detach after printing the URL; that is deliberate, because
the job is meant to keep serving after the local terminal exits. Pass `--wait`
to keep streaming anyway.

## Result-return paths

- **Files** — `actions/upload-artifact` in the remote workflow → `kern exec --pull`
  or `kern artifacts download` → local directory. Compose can mount it.
- **Docker images** — remote step `docker build` + `docker save img | gzip` →
  upload-artifact → laptop `kern compose up --run <id> [--artifact NAME]
  [--file docker-compose.yml]`. The CLI downloads the image tarball
  artifact(s), runs `docker load`, and executes `docker compose ... up
  --pull never` so compose uses the freshly loaded local tags. Pass
  `--dry-run` to print the exact `docker load` + `docker compose` plan, and
  `-- ARGS...` to forward extra compose `up` flags (for example `-- -d`).
- **Caches** — runner dependency caches persist automatically; repeat
  `kern exec` runs get faster without touching the laptop.

## Shared live previews

`--serve` is for static output. `--expose` is for a dev server or backend the
command launches itself.

### Zero-setup default: Cloudflare quick tunnels

When the control plane has no `KERN_PREVIEW_URL` (it reports `previews: false`
in `/meta`), the generated job starts a [Cloudflare quick
tunnel](https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/do-more-with-tunnels/trycloudflare/)
to the port and prints `KERN preview: https://<name>.trycloudflare.com`. The CLI
follows the job log until that line appears, prints the URL and detaches.

```sh
kern exec --run 'npm ci && npm run build' --serve dist
# preview https://example-words-here.trycloudflare.com
```

- No DNS, Cloudflare account or control-plane change is needed; runners only
  need outbound HTTPS. `cloudflared` is pinned, checksum-verified, and cached
  on the runner cache mount.
- Each preview gets its own hostname, so root-relative `/assets/...` URLs work.
- The first open can take ~30 s while the new name propagates.
- The URL is public and random; anyone with it can open it. It closes when
  `--ttl` runs out (default 1h) or when the job is cancelled
  (`kern runs cancel <run>`, MCP `kern_cancel_run`, or the run page), and a
  closed address never comes back.
- Cloudflare offers quick tunnels for testing and development, without an
  uptime guarantee. Use `KERN_PREVIEW_URL` for anything more.
- A tunnel failure prints `KERN preview unavailable: ...` and never fails the
  build step.

### Control-plane previews (`KERN_PREVIEW_URL`)

With `KERN_PREVIEW_URL` set, the control plane mints a random
capability URL and the runner opens outbound websocket tunnels back to it;
no inbound firewall hole is needed on the runner. Each browser request is
assigned one tunnel stream, then proxied to `127.0.0.1:<port>` inside the
job's network namespace. Binding the app to loopback is enough even when a
legacy host-net (`KERN_RUNNER_HOST_NET=1`) trusted docker job shares the
runner host network - do not use `0.0.0.0` unless you intentionally want the
runner LAN to reach the backend directly.

`--serve` uses KERN's provisioned Node runtime. If runner provisioning fails
(for example because the runner work root is on a full tmpfs), the build can
succeed while the serve step fails; use a disk-backed runner work root.

Configure `KERN_PREVIEW_URL` on the control plane:

```sh
# preferred: wildcard host mode; root-relative /assets/... URLs work naturally.
# The token must be the whole first DNS label. A dedicated preview domain is best.
KERN_PREVIEW_URL=https://{token}.example.com

# fallback: path mode, https://preview.example.com/p/<id>/<token>/
KERN_PREVIEW_URL=https://preview.example.com
```

Use a wildcard shape covered by the edge certificate. Cloudflare Universal
SSL covers the first label (`*.example.com`), so `https://{token}.example.com`
works with a normal wildcard record while `https://{token}.preview.example.com`
requires a certificate for the deeper wildcard. A dedicated preview domain or
subdomain zone avoids swallowing typo subdomains of the main zone. The wildcard
DNS record/ingress must route to the same KERN API service. Path mode needs
only one hostname but web apps that emit root-relative asset URLs may need a
`<base>` tag or relative asset paths.

Preview security properties:

- The token is 160 bits, shown once at creation, and stored only as a hash.
- Anyone with the URL can use it; share it deliberately. Dashboard/API/MCP can
  revoke it immediately.
- Preview requests strip cookies and authorization headers. Responses strip
  `Set-Cookie`, so cookie-based login does not work through a preview.
- `Referrer-Policy: no-referrer`, `nosniff`, and `noindex` are added.
- Previews end when the job ends, can be revoked, and expire after 24 hours.
- HTTP, ordinary form/static traffic, and application websocket upgrades are
  proxied through the tunnel byte stream.
- The reverse-tunnel pool is in-process in the control plane. Restarting the
  API briefly refuses preview requests while runners reconnect; multi-replica
  control planes are not yet supported.

The dashboard run page has a Live previews panel for creating and revoking
URLs. MCP exposes `kern_create_preview`, `kern_list_previews`, and
`kern_revoke_preview` for agents.

## Trust model

Exec runs are `trusted` (operator-initiated, secrets allowed) but the bundle is
treated like a checkout: it replaces `git clone`, nothing else changes about
isolation. Bundle upload requires write access; runner fetch is job-scoped token.

## Status

Implemented and verified end to end: `PUT /api/v1/projects/:p/source` (session
auth, tar.gz → `sources/<org>/<slug>/<sha256>.tar.gz`), `bundle_ref` on the run trigger,
`GET /api/v1/runners/jobs/:jobID/source` for the leasing runner, and `kern exec
<workflow> [--dir D] [--pull DIR]` which bundles via `git ls-files` (tracked +
untracked, honoured .gitignore, no `.git`), uploads, streams step logs live to
stdout, and downloads run artifacts after completion. Exit code follows the run
conclusion.

Uploads are content-addressed: the CLI hashes the filtered bundle, resolves it
through `GET /projects/:p/source/resolve`, and skips the upload entirely on a
hit; `PUT ?sha256=` stores under the digest key so the server dedupes too.

### Bundle filtering and upload ceiling

Git worktrees ship tracked files plus untracked files not excluded by
`.gitignore`; non-git directories ship everything except `.git`. Filter that
set with repeatable `--exclude` or a `.kernignore` file at the bundle root.
Both use git pathspec wildcard rules: `*` and `?` match across directory
boundaries, so `landing/*.apk` also matches `landing/fdroid/repo/app.apk`.
`.kernignore` adds the familiar file conveniences: `#` comments, trailing `/`
for directory trees, slash-free patterns at any depth, ordered
last-match-wins, and `!pattern` re-inclusion. `--exclude` rules are appended
after `.kernignore`, so they can override it:

```sh
kern exec ci --dir .   --exclude 'landing/fdroid/repo/*.apk'   --exclude '**/*.aab'
```

`.kernignore` example:

```gitignore
# release artifacts are not inputs to CI
landing/fdroid/repo/*.apk
!landing/fdroid/repo/smoke.apk
app/build/
```

Filtering happens before hashing, so an unchanged filtered tree still gets the
same content-addressed upload key. The CLI also refuses to start an upload
larger than the server-advertised source limit and prints the largest included
paths instead of leaving a raw edge `413`. The server cap is
`KERN_SOURCE_MAX_BYTES`, default `100000000` bytes (100 MB decimal, matching
common Cloudflare upload ceilings); `0` disables it for direct, unproxied
installations. The cap is a practical transport ceiling, not a request to keep
large CI inputs in git — prefer cache/artifact/object storage for those.

Since 0.21: Ctrl-C during `kern exec` cancels the remote run (fire-and-forget
is `kern runs trigger`), and the project is inferred from the directory's git
remote when `--project` and config are unset — inside a clone, `kern exec`
needs no flags at all.

## Agents

Agents offload through the same machinery; pick by capability:

- **Terminal agents** (kern CLI installed): prefer the one-command forms above.
  For Android use the fleet lane labels that match the deployment, commonly
  `android` plus an OS/arch label. The `kern-offload` skill teaches the exact
  decision rules.
- **MCP agents**: binary transfer still uses REST because MCP JSON is the wrong
  transport for large source trees. The agent creates a tar.gz locally, probes
  `GET /projects/:p/source/resolve?sha256=<digest>`, uploads misses with
  `PUT /projects/:p/source?sha256=<digest>`, then calls `kern_exec_command`
  with `command`, `bundle_ref`, optional `artifacts`, `runs_on`, `serve`, and
  `expose`. KERN generates the workflow server-side. `kern_wait_run`,
  `kern_step_log`, `kern_list_artifacts`, and bearer-token artifact downloads
  complete the loop. `kern_trigger_run` remains available for fully custom
  inline workflow YAML.
- **Enforcement**: skills are advisory and agents skip them under pressure.
  `skills/kern-offload/offload-guard.sh` is a Claude Code `PreToolUse` hook
  for the Bash tool that blocks heavy local builds (Gradle/Maven/Bazel,
  `cargo --release`, `docker build`, `flutter build`) when `MemAvailable` is
  below `KERN_OFFLOAD_MIN_MEM_GB` (default 8) or load exceeds core count, and
  answers with the `kern exec` command to run instead. `KERN_OFFLOAD=always`
  blocks regardless of pressure, `off` disables it, and a `KERN_LOCAL=1`
  prefix runs one command locally. It fails open on anything it cannot parse.
  Register it in `~/.claude/settings.json`:

  ```json
  {"hooks": {"PreToolUse": [{"matcher": "Bash", "hooks": [
    {"type": "command", "command": "~/.agents/skills/kern-offload/offload-guard.sh"}]}]}}
  ```

Not yet: compose wrapper (`kern compose up` that loads pulled images then
invokes docker compose).

## Android device verification lane

`.github/workflows/android-device-verify.yml` is the reusable verification
lane. See [android-device-lane.md](android-device-lane.md) for runner setup,
locking semantics, inputs, and a caller workflow example.
