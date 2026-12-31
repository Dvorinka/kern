# Security & isolation model

What KERN actually guarantees when it runs code, verified against
`internal/runner`, `internal/api` and `internal/store` — not aspirational.
Every row below names the code that enforces it. Where a guarantee does not
exist, this document says so.

Scope: single or multi-replica KERN control plane, jobs executed by
`kern-runner` agents on Docker or host executors. Multi-org `org_id` tenant
isolation is enforced across store, API, MCP, exec, and artifacts (`#368`);
`GET /api/v1/exec/:id` is restricted to `admin` (`R1.7`), and the exhaustive
two-org REST + MCP isolation suite (`R7.2`) protects every route and tool.

## Trust tiers

Trust is assigned when a run is created and stored on `runs.trust_level`.

| Tier | Assigned when | Executor profile |
| --- | --- | --- |
| `trusted` | `push`, `schedule`, `release`-class triggers, `pull_request_target`, `merge_group`, manual/API runs (default), same-repo `pull_request` when the project's `pr_trust` setting is on | **privileged** - see below |
| `protected` | manual/API opt-in only | **privileged** |
| `deployment` | manual/API opt-in only | sandboxed, but secrets-eligible |
| `pull_request` | `pull_request` event, same-repo head, `pr_trust` off | sandboxed, no repo secrets, forced read-only `GITHUB_TOKEN`, full egress |
| `fork` | `pull_request` event, fork head (`head.repo.fork` or different full name) | sandboxed, no repo secrets, forced read-only `GITHUB_TOKEN`, **allowlisted egress** |

`pull_request_target` cannot be subscribed as a GitHub App event; a
`pull_request` delivery synthesizes it and the run executes the base repo's
default-branch code, hence `trusted`.

Fork runs can additionally be held in `awaiting_approval` by the project
`fork_gate` setting (`off` | `all` | `first-time` on `author_association`),
approved via `POST /runs/:id/approve`.

## Executor isolation matrix

`executor.privileged()` (`internal/runner/executor.go`) returns true for
`trusted` and `protected` only. Everything else gets the sandbox column.

| Control | privileged (`trusted`, `protected`) | sandboxed (`pull_request`, `fork`, `deployment`) |
| --- | --- | --- |
| Step user | root (`execUID` → 0, `sudo` shim installed) | uid 1000 (`jobUID`) |
| Linux capabilities | unrestricted | `--cap-drop ALL` |
| Privilege escalation | unrestricted | `--security-opt no-new-privileges` |
| Root filesystem | writable | `--read-only` |
| `/tmp`, `/run` | image defaults | tmpfs `noexec,nosuid`, 512m/64m |
| CPU / memory | `KERN_JOB_CPUS`/`KERN_JOB_MEMORY` or host ceiling | same limits, default host CPUs / 1g |
| `/var/run/docker.sock` | **mounted** — `docker`, `buildx`, `compose` work | **never mounted** |
| Network | per-job bridge `kern-svc-<job>` with `--add-host=host.docker.internal:host-gateway` by default; `--network host` only with `KERN_RUNNER_HOST_NET=1` | per-job bridge; `fork` additionally confined - see egress |
| Workspace/actions/cache mounts | rw | actions dir mounted `:ro`; cache shared per scope |
| Checkout | host-side `git clone` with a claim-time installation token (never enters the container) | same |

Job containers are created with `docker create --rm` and removed on cleanup;
the workspace lives under the runner work root and is deleted per job.
Docker-action and lifecycle-hook sibling containers
(`internal/runner/dockeraction.go`, `internal/runner/lifecycle.go`) receive the same
hardening flags as the job container.

## Capability signals and privileged runtime requests

The execution profile is visible to workflows and operators instead of being
inferred from an opaque failure:

- Runner labels: docker-executor runners advertise `kern-privileged` (can run
  the trusted/protected profile: root, writable rootfs, docker socket) and
  `kern-sandboxed` (can run the hardened untrusted profile). A Linux host
  executor directly on a systemd host advertises `kern-systemd` (capability
  env `systemd`); it can run trusted jobs requiring `systemd-run --user` or a
  user D-Bus session. Host executors still never claim `pull_request` or
  `fork` work. `kern doctor` warns when an online docker runner still lacks
  the container capability labels so a fleet upgrade lands before workflows
  request them.
- Job environment: every job receives `KERN_TRUST_LEVEL`,
  `KERN_JOB_PRIVILEGED` (`true`/`false`), `KERN_JOB_SYSTEMD` (`true` on a
  systemd host executor, `false` everywhere else) and
  `KERN_JOB_CAPABILITIES` (comma-separated: `privileged` or `sandboxed`, plus
  `root`/`sudo`, `uid-1000`/`no-new-privileges`/`read-only-rootfs`, `container`
  or `host-executor`/`host-user`, `systemd`, `docker-socket`,
  `writable-rootfs`, `host-network`, `egress-restricted` as applicable).
  Standard login variables (`USER`, `LOGNAME`, `HOME`, `SHELL`,
  `RUNNER_ENVIRONMENT`) are set in job containers; host steps inherit the
  runner user with a `user.Current` fallback.
- Explicit request: a workflow can request the privileged profile with
  `runs-on: [self-hosted, kern-privileged]` or job env
  `KERN_JOB_PRIVILEGED=1`. On `trusted`/`protected` runs the request is
  already satisfied. On `pull_request`, `fork` or `deployment` runs the job
  fails before any image pull or container start with a `privilege_required`
  diagnosis naming the actual trust level and the remedy. Same-repo
  `pull_request` runs are promoted only by the project's `pr_trust=trusted`
  setting; `fork` runs can never be promoted by a workflow or runner label.
  The request value is consumed by the runner; steps always observe the actual
  `KERN_JOB_PRIVILEGED` and `KERN_JOB_CAPABILITIES` values because workflow
  env cannot override those reserved keys.
- Sandboxed jobs mount a read-only `sudo` shim ahead of the image's own sudo.
  It exits non-zero with a plain explanation and remediation instead of the
  stock `no new privileges` message; the image's `--cap-drop ALL`,
  `--security-opt no-new-privileges`, read-only rootfs, uid 1000 and noexec
  tmpfs are unchanged. The runner also classifies a stock `no new privileges`
  failure (for example a direct `/usr/bin/sudo` call) as `privilege_required`.
  The shim and capability env vars never grant privileges.
- Systemd profile: Docker job containers never have systemd PID 1. A job
  whose shell steps invoke `systemd-run`, `loginctl enable-linger` or
  user-scope `systemctl` fails preflight with `systemd_unavailable` on
  non-systemd executors, before package installs or container start. Run such
  jobs on a Linux host executor on a systemd host (`kern-systemd` label,
  dedicated non-root user with passwordless sudo/linger/Docker group, and
  `KERN_RUNNER_LABELS_ONLY=1` so the dedicated pool does not claim generic
  `ubuntu-latest` work); see
  [docs/runner-contract.md](runner-contract.md#systemd-capable-privileged-host-runner-profile).
  Host executors remain trusted-tier only and never claim `pull_request` or
  `fork` jobs.

Operator-managed runner environment overrides are withheld from
egress-restricted `fork` jobs. Those jobs execute hostile code, and runner
env commonly carries private mirror endpoints, internal hosts, credentials
or fleet tuning that is both sensitive and unreachable through the
allowlisted proxy. Trusted/unrestricted jobs keep the documented override
behavior.

**Residual, by design:** the privileged tier mounts the host Docker socket.
That is root-equivalent on the runner host — it is the documented price of
`docker`/`compose` step parity and is why `fork`/`pull_request`/`deployment`
can never reach it. Do not add trust tiers casually. Default bridge-mode
privileged docker jobs still receive `host.docker.internal` (host-gateway) to
reach the daemon host; `fork` and `pull_request` jobs never receive that alias
or host networking. `KERN_RUNNER_HOST_NET=1` restores legacy `--network host`
for privileged docker jobs only; service ports then publish on the host
loopback and serialize through `hostPortLocks` (see
[docs/runner-contract.md](runner-contract.md)).

## Check and status metadata for failed runs

A KERN check run is not a GitHub Actions job, so GitHub has no Actions log for
it. To keep failures inspectable from check/status metadata without opening the
dashboard or exposing full logs:

- The commit status description names the last failed `<job>/<step>` (capped at
  GitHub's 140-character limit) when one exists.
- The run and per-job check-run `output.summary` include a **Failed step**
  block with exit code, masked diagnosis kind/summary/suggestion and a
  **Logs** link. Prepare/preflight failures without a failed step include the
  masked job error instead.
- The check-run `output.text` includes each failed step's masked log tail and
  the same direct log link. The link is always
  `<public-url>/runs/<run-id>?job=<job>&step=<n>`, which requires KERN session
  authentication and org/project authorization even when `public_ci` is on;
  full logs remain on the authenticated `GET /api/v1/steps/:id/logs` route and
  `kern runs logs`.
- Check-run `details_url` keeps the existing public-or-private run page link.

## Job OIDC tokens (`id-token: write`)

Job OIDC is off unless `KERN_OIDC_ISSUER_KEY_FILE` points at an explicit PEM
RSA (>=2048-bit, RS256) or P-256 EC (ES256) private key. The control plane
never generates an ephemeral key; when the file is empty it logs that the
feature is disabled and the discovery/JWKS routes return 404.

When enabled, the issuer URL is `KERN_OIDC_ISSUER_URL` or `KERN_PUBLIC_URL`,
and `/.well-known/openid-configuration` plus `/.well-known/jwks.json` are
served unauthenticated. A job receives `ACTIONS_ID_TOKEN_REQUEST_URL` and
`ACTIONS_ID_TOKEN_REQUEST_TOKEN` only when all three hold:

1. the issuer is configured;
2. `runs.trust_level` is `trusted`, `protected`, or `deployment` - `fork` and
   `pull_request` never receive an id-token request credential;
3. the job's effective `permissions:` map has `id-token: write`.

The request token is an HMAC-signed, job-bound, short-lived credential
(`oidc1.<jobID>.<exp>.<sig>`), masked in job logs alongside clone, GitHub,
and cache tokens. `GET /api/v1/runners/jobs/{jobID}/oidc-token?audience=...`
requires either that request token (bound to the exact job) or the claimed
runner's token; it refuses non-`in_progress` jobs, foreign/unknown jobs,
ineligible trust tiers or permissions, and missing audiences. Issued tokens
are 5-minute JWTs signed with the configured key, carry the standard claims
(`iss`, `sub`, `aud`, `iat`, `exp`, `jti`, `repository`, `ref`, `sha`,
`actor`, `workflow`, `environment`, `run_id`, `run_number`), and are added
to the job's server-side masker immediately so echoed tokens cannot land in
stored logs, summaries, or annotations.

`POST /api/v1/runners/jobs/{jobID}/attestations` enforces the same job,
trust, and `id-token: write` gate and returns a DSSE-signed in-toto/SLSA
provenance bundle over job-supplied file digests. The signing key never
leaves the control plane; the response carries only the public issuer URL,
key id, JWKS URL, and signature. `id-token` is a workflow permission only
and is never forwarded to GitHub's app installation-token API. When the
issuer is disabled or the trust tier is ineligible, claim-time warnings
record the reason on the job and the runner prints it in the first step's
environment audit. See [job-oidc.md](job-oidc.md) for the compatibility
constraints of GitHub's `actions/attest-build-provenance` and the KERN
alternative.

## Host executor (bare metal / macOS)

Runners carry an `executor` column (`docker` default, `host` opt-in via
`KERN_RUNNER_EXECUTOR`; darwin defaults to `host`). Host mode runs steps as
local processes in `<work-root>/<job>` — no container, no namespaces, no
seccomp. It exists for platforms where containers are not the substrate
(macOS runners for Xcode/iOS work).

The trust boundary is enforced at **claim time**, not at execution time:
`ClaimJob` excludes `fork` and `pull_request` trust tiers for
`executor = 'host'` runners (`internal/store/jobs.go`), the same boundary
that gates secrets eligibility. A host runner therefore only ever sees
`trusted`/`protected`/`deployment` work — code the org already controls.

Unsupported substrate features fail loudly, never silently: `container:`,
`services:`, `runs.image:` Docker actions and `uses: docker://` emit KERN
diagnostics (job image/services are warned as ignored at prepare; docker
actions fail the step). Composite and JavaScript actions work — Node is
provisioned per-platform (`linux`/`darwin` tarballs).

## Network egress policy

Default (non-privileged, non-fork): the job container sits on the default
Docker bridge or a per-job `kern-svc-<job>` bridge when portless services
exist - ordinary NAT egress, same as a GitHub-hosted runner. Privileged
docker jobs sit on their own per-job bridge by default with ordinary NAT
egress; `KERN_RUNNER_HOST_NET=1` puts them back on the host network.

`fork` trust is stricter (`internal/runner/egress.go`):

1. `docker network create --internal kern-ego-<job>` — an internal network
   has **no external route**. DNS still resolves via the embedded resolver,
   but no packet can leave the bridge toward the internet. The docker
   bridge gateway IP (the host itself) remains reachable — standard
   user-defined-bridge behavior, identical to the existing `kern-svc-*`
   service networks; host services should not rely on that path being
   firewalled.
2. A per-job proxy container (`kern-egro-<job>`, alias `kern-egress`) joins
   that internal network **and** the default bridge. It runs
   `kern-runner egress-proxy` — this same binary packaged into a minimal
   image the runner builds once (`<workroot>/_egress`, tag
   `kern-egress:local`): `scratch` for the static shipped binaries, a
   locally present busybox/alpine for dynamic dev builds. No required
   external image pull.
3. The proxy is a minimal forward proxy: `CONNECT` allowed only to
   `:443` on allowlisted hosts; plain-HTTP forwarding allowed on ports
   80/443 to allowlisted hosts. Everything else gets 403. It cannot be
   turned into a generic TCP relay (no SSH, no arbitrary ports).
4. The job container, its service containers, and every docker-action /
   lifecycle sibling container receive `HTTP(S)_PROXY=http://kern-egress:3128`
   (both cases) plus `NO_PROXY` covering localhost and service names.
   Workflow `env:` cannot override the proxy variables — the executor
   forces them.

Allowlist defaults cover GitHub (git smart-HTTP, API, `githubusercontent`
CDNs, `ghcr.io`) and the major package registries (npm, PyPI, Go module
proxy, Docker Hub, Maven, NuGet, RubyGems, crates.io, Gradle). Suffix
matching: `github.com` covers `*.github.com`, never `notgithub.com`.

Operator controls (runner env):

- `KERN_EGRESS_ALLOWLIST=a,b,c` — replaces the default list entirely.
- `KERN_RUNNER_EGRESS=off` — disables the restriction (escape hatch;
  documented, audited by being explicit).

Coverage is HTTP/S only. Tools that ignore proxy env vars (raw sockets,
`ssh`, `nc`, custom TCP protocols, `docker` client inside the job — which
has no socket anyway) cannot egress at all: fail closed. Image pulls and
`git clone` are unaffected — the daemon and the host-side checkout resolve
them before the container exists.

`pull_request` (same-repo, unpromoted) keeps full egress deliberately:
the code comes from a repo member's branch, matching GitHub's own trust
posture. Widening `fork`-style egress to it is a config decision, not a
code change — deferred until the fleet breakage data exists.

If proxy setup fails, the job fails with an `egress policy:` error — it
never falls back to open egress.

## Shared live previews

Previews are an explicit outbound-access feature, not a silent port publish:

- Creation requires authenticated write access in the job's org. Project-scoped
  tokens are confined by the same project grant; PR-scoped contributor tokens
  cannot create or revoke previews. Anyone who receives the resulting URL can
  use it — it is a bearer capability, so share and revoke it deliberately.
- Tokens are 160 random bits. The API returns the token once at creation and
  stores only a SHA-256 hash. Preview rows expire, are ended when jobs finish,
  and can be revoked.
- The runner tunnel endpoint requires the job-scoped runner credential and
  verifies that runner, job and preview rows belong together before pooling a
  websocket. Runners initiate all tunnel connections outbound; no inbound
  runner firewall access exists.
- Preview HTTP strips inbound `Cookie`/`Authorization`/`Proxy-Authorization` and removes outbound
  `Set-Cookie`, adds no-referrer/nosniff/noindex headers, and is never routed
  through the dashboard SPA fallback. Application websocket upgrades pass
  through the same capability-authenticated byte tunnel.
- A preview can expose a fork job's listening service to URL holders while the
  job runs. That does not weaken the egress allowlist for outbound traffic,
  but it is still an explicit publication decision; do not create previews for
  untrusted jobs casually.

The generated `kern exec --serve` static server binds `127.0.0.1`. This is
sufficient because the tunnel target dial joins the job network namespace, and
it avoids accidentally publishing on the runner LAN when legacy host-net
(`KERN_RUNNER_HOST_NET=1`) privileged jobs share the host network namespace.
The same guidance applies to custom `--expose` servers.

## Credentials

### Clone token

At claim time the control plane mints a GitHub App installation token
(`App.CloneToken`) used **only** by the runner's host-side `git clone` —
passed as an `http.extraHeader`, never written to `.git/config`, never
mounted into the container, masked in logs. It is the cached
installation token (repo checkout needs it for private repos; per-claim
minting would burn the installation's token-creation rate limit).

### `GITHUB_TOKEN`

For trust levels where `secretsEligibleTrust` holds (everything except
`fork` and `pull_request`), the claim response carries `github_token`:

- Minted per claim via `App.RunToken` — a repository-scoped installation
  token (`repositories: [name]`), ~1h expiry, never persisted.
- The workflow/job `permissions:` map is the **ceiling**: job-level map
  replaces workflow-level outright; the minted set is intersected with
  the installation's granted permissions and each level is clamped
  downward (`admin`→`write`→`read`). A workflow can narrow, never widen.
  A ceiling granting nothing the installation holds fails the mint; the
  job then runs without `GITHUB_TOKEN` (logged, not faked).
- No `permissions:` block -> the token carries the installation's default
  grants for that repository (GitHub's permissive-default parity).
- `fork`/`pull_request` runs receive NO repository secrets (`jobSecrets`
  returns `blocked: true`), while they DO receive a forced **read-only**
  `GITHUB_TOKEN` (`permissions:` block ignored, GitHub parity so API-backed
  actions such as `paths-filter` or `github-script` work).

Additional hardening shipped since `v0.18`:
- `workflow_versions.trusted` isolates untrusted PR and ad-hoc `kern exec`
  YAML from `LatestWorkflowVersion`, cron schedules, and runner prime runs.
- `::add-mask::` and chunked boundary masking prevent split-chunk secret leaks.
- `KERN_RUNNER_MEM_LIMIT_BYTES` bounds memory claim gates inside memory-capped
  containers/VMs.
- `KERN_GIT_MOUNT` exposes the bare-mirror cache read-only to sibling scanner
  containers (`#459`).

The runner injects `GITHUB_TOKEN` through the same env-file path as
secrets, so shell steps, JS actions and docker-action containers all see
it. Both run tokens (clone + GitHub) join the runner-side log masker —
the server masker only knows stored secrets.

## Secret masking audit

Secrets are AES-256-GCM at rest, write-only via API after creation, and
masked wherever they could surface:

| Channel | Control |
| --- | --- |
| Step logs | server-side `secrets.Masker` at ingest (longest-first substring) **plus** runner-side `logMask` covering the per-run clone/`GITHUB_TOKEN` values the server cannot know |
| Step diagnosis JSON | `maskDiagnosis` recursively masks every string before `FinishStep` persists it (covers `detail`, `agent_prompt`, nested remediation) |
| Job error | masked with the job's masker before `FinishJob` persists it; surfaces in dashboard, notifications, MCP |
| Public run page | diagnosis trimmed to `kind`/`summary`/`suggestion` — `detail` never leaves the authenticated view |
| Notifications | built from masked `diagnosis->>summary` and masked `job.Error` |
| Check-run payloads to GitHub | workflow/job/step names, statuses, masked step diagnosis fields (kind/summary/suggestion), a masked log-tail excerpt and a direct session-authenticated KERN log URL; raw diagnosis `detail`, full logs and env stay behind KERN auth |
| `audit_events` | records secret **names** on write/delete, never values |

**Known residual (GitHub parity, documented not fixed):** artifacts and
step/job `outputs` are job-authored *data*, not logs — they are not masked
(any byte-level masking would corrupt binaries, and GitHub itself does not
mask these channels either). A job that prints a secret to stdout is
covered; a job that writes it into an artifact or `GITHUB_OUTPUT` is not.
Artifact downloads require authentication; outputs feed `needs.*` within
the run. Treat secrets-in-artifacts as an operator concern, same as
GitHub.

Secret rotation is an ops procedure (create new → update consumers →
delete old); there is no auto-rotation.

## Ephemeral / JIT runners

`runners.ephemeral` (migration 0014 backfilled `false` for pre-existing
rows — the column defaulted `true` but was never written):

- `POST /api/v1/runners` (admin) mints a runner credential marked
  ephemeral — the JIT endpoint for external scalers
  (actions-runner-controller, custom autoscalers). Gin cannot route
  `/runners/jit` beside the `/runners/:id` wildcard; the collection POST
  is the endpoint. Name collisions return 409 rather than rotating an
  existing runner's credential (`Store.InsertRunner`, no upsert).
- `KERN_RUNNER_EPHEMERAL=1` (or `true`) puts the agent in JIT mode:
  `KERN_RUNNER_EPHEMERAL_IDLE` (default 2m) with zero active jobs sends
  `deregister: true` on the heartbeat; the control plane deletes the row
  (audited `runner.deregister`) only when no jobs remain, and the runner
  exits. The token dies with the row — it cannot rejoin.
- Stale ephemeral runners offline >24h are deleted by the store sweeper.

## Docker-build path — decision

`runs.using: docker` actions with `runs.image: Dockerfile` execute
`docker build` on the **host daemon** (`resolveDockerImage`,
`internal/runner/dockeraction.go`). A Dockerfile's RUN steps are
attacker-controlled code running through the host's BuildKit — a
host-root surface (build-time mounts, privileged build containers,
unrestricted egress, daemon CVE history).

**Decision: gated, not containerized.** `Dockerfile` builds now require
`trusted`/`protected` trust; `pull_request`, `fork` and `deployment` runs
fail the step with a diagnostic naming the trust requirement. Named
`runs.image` registry refs and `uses: docker://image` remain available to
all tiers — they run as hardened sibling containers (no build-time host
execution; the daemon only pulls).

Deferred alternatives, in order of increasing cost: rootless BuildKit or
Kaniko inside the job container for untrusted tiers; a dind sidecar only
for trusted projects. Neither is implemented — do not claim them.

## Sandbox evaluation — gVisor vs Firecracker (doc only)

Not integrated; recorded for the decision they would inform.

| | gVisor (`runsc`) | Firecracker |
| --- | --- | --- |
| Isolation | user-space kernel (Sentry) intercepts syscalls; same container UX | hardware-virtualized microVM per job; strongest boundary |
| Integration cost | `--runtime=runsc` on `docker run` — low; needs `runsc` + shim on every runner host | VM lifecycle orchestration (snapshot/restore, vsock, image staging) — high; effectively a second scheduler |
| Overhead | ~5–60% syscall-heavy workloads; network and memory cheaper than VM | ~125ms boot (snapshot restore), near-native CPU; RAM cost per VM |
| Fit | drop-in upgrade for the sandboxed tier; would harden `pull_request`/`deployment` against kernel exploits | the right answer for `fork` if container escapes become real; pairs naturally with the ephemeral-runner model (one VM per job, destroyed after) |
| Blockers | runsc must be installed on each runner host; some syscalls/filesystems unsupported (e.g. certain `io_uring`, some mounts) — needs a compatibility pass against the 13-repo fleet | no in-repo orchestration exists; KERN's docker-exec step model assumes a long-lived container — VM-per-step or VM-per-job both need design |

Recommendation if revisited: gVisor first for the sandboxed tiers
(cost/benefit), Firecracker only if a demonstrated escape or compliance
requirement justifies the orchestration. Neither changes the trust-tier
matrix above; they would deepen the sandbox column.

## Live verification — 2026-11-08 (dev fleet, Docker Desktop)

Executed against a real runner (`dev-verify`, work root on `$HOME`,
`KERN_JOB_CPUS=2` for the 4-CPU Docker VM) and the local API on :8180,
project `egress-demo` (`/tmp/kern-egress-demo`,
`container: golang:1.26`). Trust tier driven through the first-class
`triggerRun` `trust_level` parameter — same code path the webhook takes
after classification.

### Fork-tier egress — verified

Run `107bbebe-1e10-4d25-b47c-1d2dbe4630dd` (`trust_level=fork`,
`event=push`):

| Probe | Result |
| --- | --- |
| `curl https://github.com` | HTTP 200 — allowed |
| `curl http://github.com` | HTTP 301 — allowed |
| `curl https://example.com` | connect failure through proxy (HTTP 000) — denied |
| `curl http://example.com` | HTTP 403 — denied |
| `curl --noproxy '*' https://example.com` | DNS resolution failure — no route |

`docker network inspect kern-ego-34d95881-…` during the run:
`Internal: true`; job container `kern-job-34d95881-…-1` and proxy
`kern-egro-34d95881-…` attached; proxy additionally on the default bridge
(dual-homed as designed). Job env carried `HTTP(S)_PROXY` →
`http://kern-egress:3128` and `NO_PROXY` for localhost.

Controls on the same workflow/image:

- `trusted` run `e450bb6e-766c-4207-8d8a-252382a23f94`:
  `example.com` HTTPS 200, HTTP 200, direct `--noproxy` REACHED —
  privileged host-network path, as documented.
- `pull_request` run `1f03467c-b2ec-44ad-b912-1d43b534fe80` (same-repo,
  `pr_trust` off): identical full-egress results — matches the documented
  "member branch = GitHub trust posture" decision.

Note: an earlier probe iteration (`eed67694`) reported a false allow —
`curl` exits 0 on HTTP 403 without `-f`. Verdicts above print
`%{http_code}` explicitly.

### Ephemeral / JIT runners — verified

All against the dev control plane; runner rows confirmed via
`GET /api/v1/runners` and `audit_events`.

| Runner | Mode | Evidence |
| --- | --- | --- |
| `ephemeral-a` (`KERN_RUNNER_EPHEMERAL_IDLE=45s`, no jobs) | join-token | registered 00:15:03 → `ephemeral idle timeout` 00:15:49 → `runner deregistered; exiting` 00:15:53; `runner.deregister` audit; row count 0 |
| `ephemeral-b` (`IDLE=60s`, one 35s job) | join-token | job claimed 00:16:56, ended 00:17:31 → deregister 00:18:32 (~61s after last activity) → exit; row deleted |
| `ephemeral-c` (`IDLE=30s`, active-job overlap) | join-token | job claimed 00:19:38, ran to 00:20:12; the 30s idle deadline (~00:20:08) fell **inside** the active window — zero deregister attempts; deregister fired 00:20:43, exit 00:20:51 |
| `jit-live-verify` | JIT (`POST /api/v1/runners` → `KERN_RUNNER_TOKEN`) | `runner.jit` audit 23:21:36 → token-auth `runner ready` 00:21:38 (no re-registration) → idle deregister 00:22:18 → row deleted |

The active-job gate is client-side (`active.Load() != 0` skips the idle
check in `ephemeralLoop`) with the control plane refusing deregistration
while jobs remain — the overlap run demonstrates the observable contract:
an ephemeral runner past its idle deadline with a running job does not
deregister.

## What is NOT claimed

- No microVM or user-space-kernel isolation today — sandboxed jobs share
  the host kernel; container escape is bounded by caps/seccomp defaults,
  not eliminated.
- Egress allowlist covers HTTP/S through the proxy only; non-HTTP
  protocols are denied by topology, not filtered.
- `pull_request` egress is unrestricted (see above).
- Multi-tenant (multi-org) isolation is covered by automated tests
  (`internal/store/tenant_isolation_test.go` and
  `internal/api/tenant_isolation_full_test.go` across every REST route, all MCP
  tools, and MCP resources), not by an external penetration test.
