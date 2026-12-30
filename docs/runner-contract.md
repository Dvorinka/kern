# Runner contract — job/service networking and port conventions

What a workflow can rely on. Everything here is verified behaviour, not
intention.

## Job networking

| Trust tier | Job container network | Meaning |
| --- | --- | --- |
| trusted / protected (same-repo pushes, PRs, dispatches) | per-job bridge `kern-svc-<job>` (default) or `--network host` with `KERN_RUNNER_HOST_NET=1` | Default bridge mode gives each privileged docker job its own bridge network with `--add-host=host.docker.internal:host-gateway` and `/var/run/docker.sock` still mounted. `localhost` in a step is the job container's loopback; port-declaring services share that netns (`--network container:<job>`), so `localhost:<port>` works and concurrent jobs on one runner can all declare `:5432` without colliding. The daemon host is reachable as `host.docker.internal`; a step's `docker run -p` publishes on the daemon host and is reached through that name. Legacy `KERN_RUNNER_HOST_NET=1` restores `--network host` (see below). |
| pull_request (untrusted, same-repo PRs) | default docker bridge | No daemon socket, no host loopback, no `host.docker.internal`. Read-only `GITHUB_TOKEN`; secrets withheld. |
| fork (untrusted fork PRs) | `--network kern-ego-<job>` | Internal-only bridge plus an allowlist egress proxy. No daemon socket, no inbound reach, read-only token, no secrets. |

`pull_request` runs against a fork gate / `pull_request_target` semantics
as documented in `docs/compatibility.md`.

## Privileged job networking modes

Both modes apply to docker-executor `trusted`/`protected` runs only. Fork
and `pull_request` jobs never mount the docker socket, never get
`host.docker.internal`, and never use host networking.

### Bridge mode (default, `KERN_RUNNER_HOST_NET=0`)

- Each privileged docker job runs on its own `kern-svc-<job>` bridge network
  with `--add-host=host.docker.internal:host-gateway`; the docker socket stays
  mounted for `docker`/`buildx`/`compose` steps.
- `localhost:<port>` inside a step is the job container's own netns.
  Services with `ports:` join that netns with `--network container:<job>`, so
  every concurrent slot can declare the same host service port (for example
  `5432:5432`) without touching the runner host loopback or serializing.
- Services without `ports:` join the same per-job bridge with
  `--network-alias <name>`, reachable as `<servicename>:<containerport>`.
- Host-side `host:container` remaps run a loopback forwarder container inside
  the job netns; no `docker run -p` mapping is created on the host.
- `hostPortLocks` is not used: services never publish on the host loopback.

### Legacy host-net mode (`KERN_RUNNER_HOST_NET=1`)

- Privileged docker jobs run with `--network host`, sharing the runner host's
  netns exactly like the old VM-runner model. `localhost` in a step is the
  host's loopback; `docker run -p` inside steps publishes where the job can
  reach it.
- Port-declaring services publish real `-p 127.0.0.1:<host>:<container>`
  mappings on the host loopback; host:container remaps are applied directly by
  that publish. Services without `ports:` share the job/host netns.
- `hostPortLocks` serializes jobs requesting the same host-published port on
  the same runner: a second job waits instead of failing at bind time.
- Use this opt-out only for legacy workflows that need true host networking.

Host executors (`KERN_RUNNER_EXECUTOR=host`) have no job container; their
services publish on host loopback and still take `hostPortLocks`. The job
container itself cannot be `docker network connect`ed into a user network on
legacy host-net jobs - the container ID is in `$KERN_JOB_CONTAINER_ID` (name in
`$KERN_JOB_CONTAINER`) for `docker inspect`/`exec` calls.

## Services (`jobs.<id>.services`)

Two access models, same as GitHub's:

- **No `ports:`** — the service runs on a per-job bridge
  (`kern-svc-<job>`) where its service name is a DNS alias. Reach it as
  `servicename:containerport` (the container-job model).
- **With `ports:`** — the service shares the job container's netns, and
  its name also maps to `127.0.0.1` in the job's `/etc/hosts` (the
  VM-runner model). `localhost:<port>` works.
  - On default bridge-mode privileged jobs and unprivileged docker jobs that
    netns is the job container's per-job/bridge netns, so concurrent jobs do
    not collide on host ports.
  - On legacy host-net privileged jobs (`KERN_RUNNER_HOST_NET=1`) and host
    executors the netns is the host loopback; the service publishes a real
    `-p 127.0.0.1:<host>:<container>` mapping and `hostPortLocks` serialize
    conflicting host ports.
  - `host:container` remaps are honoured. On bridge jobs a loopback
    forwarder container (`kern-svc-<job>-<svc>-fwd-<hostport>`, built
    from the kern-egress image) binds the host port inside the shared
    netns and splices to the container port. On legacy host-net jobs and
    host executors the mapping is applied directly as a real `-p` publish.
  - TCP only: `/udp` remaps warn and are skipped.
  - On legacy host-net jobs and host executors the published ports are
    serialized per runner via an in-process lock - a second job wanting the
    same port waits, it does not fail.

### Ephemeral service storage

For a disposable PostgreSQL database on a Linux Docker runner, set the
service options in the workflow.

```yaml
services:
  db:
    image: postgres:17
    env:
      POSTGRES_PASSWORD: ${{ secrets.TEST_DATABASE_PASSWORD }}
    options: >-
      --tmpfs /var/lib/postgresql/data:size=512m
      --shm-size 128m
      --health-cmd "pg_isready -U postgres"
```

Each service can request one absolute, clean, non-root container path.
The runner enforces `rw,nosuid,nodev,noexec` and defaults to 256 MiB.
The tmpfs limit is 1 GiB and the shared memory limit is 256 MiB. Use a
positive integer in bytes or a k, m or g suffix. Invalid storage options
fail compilation. Host mounts and arbitrary Docker arguments are excluded.
Both limits apply per service. Budget RAM for concurrent databases
separately from the job container. Container removal discards the data and
removes anonymous service volumes, including on startup retry.

To opt in across existing workflows, set `KERN_POSTGRES_TMPFS=1` on the
runner process or use `kern runners env NAME set KERN_POSTGRES_TMPFS=1`.
This mounts a 1 GiB tmpfs at `/var/lib/postgresql/data` for official
`postgres:13` through `postgres:17` images, including versioned variants.
An explicit tmpfs or custom `PGDATA` takes precedence. Other repositories,
unversioned tags and newer layouts require an explicit path. Remove the
override with `kern runners env NAME unset KERN_POSTGRES_TMPFS`.

### Health

`options:` accepts Docker health flags
(`--health-cmd/--health-interval/--health-timeout/--health-retries/--health-start-period`).
Other unsupported options warn and are dropped. Steps wait for every service to
report `healthy`, bounded at 2 minutes — so `pg_isready`-style options are
honoured and manual probe loops are unnecessary. When no Docker
`HEALTHCHECK` exists and the service declares `ports:`, the runner also
polls active TCP connections to every declared published port (IPv4/IPv6
loopback for host executors/legacy host-net, or the job container's bridge
addresses for netns-shared services) and only declares readiness once all
accept connections; the wait and dials respect context cancellation.

A service that goes `unhealthy` or exits during startup retains its
container state until cleanup and records masked `State.Health.Log`,
`State.OOMKilled`, `State.ExitCode`, and the last 30 lines of container
logs in the first step's log and structured diagnosis (`service_oom` for
OOM/exit 137, `service_crashed` otherwise, marked retryable when the exit
is a transient non-zero startup crash). A transient startup crash before
step 1 gets one bounded recreate-and-retry; persistent crashes fail with
the verdict and never recreate indefinitely. Service logs and captured
details pass through the runner secret masker and server-side stored-secret
masker.

`credentials:` authenticates the service image pull via a throwaway
`docker --config` login, deleted after pull. `volumes:` warns and is
ignored (host bind mounts would expose the runner filesystem to
untrusted runs).

## Kern-reserved host ports

Ports the control plane claims on its host netns — workflows should not
publish these on hosts that also run jobs:

| Port | Consumer |
| --- | --- |
| `8080` | control-plane api (compose `ports:`) |
| `55432` | control-plane postgres, operator access only (`psql -h 127.0.0.1 -p 55432`). The api reaches postgres internally; `:5432` is deliberately left free so job services can have it |

Everything else on the host's loopback/interface space is fair game for
`ports:` publishes on legacy host-net jobs (`KERN_RUNNER_HOST_NET=1`) and
host-executor services; orchestrated conflicts between kern-managed jobs are
serialized by the runner's port lock, and non-kern containers squatting a port
are an operator concern. Default bridge-mode privileged jobs and unprivileged
bridge jobs keep their services inside per-job netns and never publish there.

## Claim ordering

`jobs.<id>.priority` (integer, default `0`, KERN extension) — the
runner claim query orders by `priority DESC, queued_at`, so a queued job
with a higher number is claimed before lower-priority jobs. Use it to
keep short urgent work (e.g. this repo's dogfood CI) ahead of long
builds on a shared fleet. GitHub ignores the key.

## Per-job resources

`jobs.<id>.resources` (KERN extension) sets the job container's cgroup
limits without spelling env vars:

```yaml
jobs:
  build:
    resources:
      memory: 8g   # KERN_JOB_MEMORY — docker --memory
      cpus: 4      # KERN_JOB_CPUS — docker --cpus
      disk: 30g    # KERN_JOB_DISK — work-root budget; breach = disk_quota abort
```

An explicit `KERN_JOB_*` value in `env:` wins over the block. Limits only
apply on trusted tiers (trusted/protected runs); a fork pull_request job
declaring `resources:` keeps the runner defaults. GitHub ignores the key.

An automatic `oom` retry records `mem_boost_factor` (1.5x, capped at 2x and
at the runner's reported memory ceiling) on the job row, keeps the last-host
anti-affinity, and `ClaimJob` prefers eligible peers with more free RAM
(`memory_bytes - mem_used_bytes`). The runner clamps the boosted `--memory`
to `KERN_RUNNER_MEM_LIMIT_BYTES` (or host total RAM when unset), ignores the
factor for untrusted `fork`/`pull_request` runs, and skips the warm pool for
boosted jobs. After any non-zero Docker step exit the runner also checks
`docker inspect .State.OOMKilled` and the container cgroup's `oom_kill`
counter so a swallowed SIGKILL still yields an `oom` diagnosis. A loopback
`ERR_CONNECTION_REFUSED`/`ECONNREFUSED` (`localhost`, `127.0.0.1`, `::1`)
is diagnosed as `local_connection_refused` (app server did not start, not
retryable); only external network failures stay transient `network`.

With no `KERN_JOB_DISK` on the job or runner, the disk budget defaults to
half the free space on the work-root filesystem at job start — a runaway
job dies on `disk_quota` instead of pushing the host to mid-write ENOSPC
(#333). The sampler polls every 30s, tightening to 5s once usage passes
70% of the budget. BuildKit reclaim under disk pressure keeps the most
recent cache up to `KERN_BUILDX_KEEP` (default 20 GiB) rather than wiping
the cache cold.

## Job container hardening (untrusted tiers)

uid 1000, `--cap-drop ALL`, `no-new-privileges`, `--read-only`, `/tmp` and
`/run` as small noexec tmpfs. No docker socket - `runs.image: Dockerfile`
builds and sock mounts are trusted-tier features. Steps run under
`bash -eo pipefail`.

## Capabilities, standard env and privileged requests

Runner capability labels:

- `kern-privileged` - docker executor can run trusted/protected jobs with the
  privileged profile (root, writable rootfs, docker socket).
- `kern-sandboxed` - docker executor can run pull_request, deployment and fork
  jobs in the hardened profile. Host executors advertise neither label.
- `kern-systemd` - Linux host executor on a systemd host (PID 1 plus
  `systemd-run`); can run trusted jobs that use `systemd-run --user --scope`,
  `systemctl --user`, or `loginctl enable-linger`.

Every job environment carries:

| Variable | Value |
| --- | --- |
| `USER`, `LOGNAME` | `root` in privileged containers, `runner` in sandboxed containers; host steps inherit the runner process identity with a `user.Current` fallback for bare systemd units |
| `HOME`, `SHELL`, `RUNNER_ENVIRONMENT` | `/github/home`, selected shell (`/bin/bash` or `/bin/sh`), `self-hosted` |
| `KERN_TRUST_LEVEL` | run trust tier (`trusted`, `protected`, `deployment`, `pull_request`, `fork`) |
| `KERN_JOB_PRIVILEGED` | `true` for trusted/protected, `false` otherwise |
| `KERN_JOB_SYSTEMD` | `true` only on a systemd-capable host executor, `false` in Docker job containers and non-systemd hosts |
| `KERN_JOB_CAPABILITIES` | comma-separated actual profile, e.g. `sandboxed,uid-1000,no-new-privileges,read-only-rootfs,container` or `privileged,root,sudo,container,docker-socket,writable-rootfs`; fork adds `egress-restricted`; a systemd host executor adds `host-executor,host-user,systemd` |

Requesting privileged runtime:

```yaml
jobs:
  runtime-verify:
    runs-on: [self-hosted, kern-privileged]
    env:
      KERN_JOB_PRIVILEGED: "1"   # optional explicit assertion
```

`trusted` and `protected` runs already have the privileged profile. A
`pull_request`, `fork` or `deployment` run that makes the request fails before
image pull or container start with a `privilege_required` diagnosis (also
written to the first step log) explaining the trust tier and the remedy.
Same-repo `pull_request` runs can be promoted only by project setting
`pr_trust=trusted`; fork PRs can never be promoted. The request value is
consumed by the runner: steps always see the actual `KERN_JOB_PRIVILEGED`
(`true`/`false`) and `KERN_JOB_CAPABILITIES` values, because workflow env
cannot override the reserved capability keys.

Sandboxed containers mount a read-only `/kern/sandbox-bin/sudo` shim ahead of
the image's sudo on `PATH`. It exits 1 with an actionable message naming the
hardening flags and the trust remedies. Direct image-sudo failures (`no new
privileges`) are classified as `privilege_required` too. Container hardening
flags are unchanged.

## Systemd-capable privileged host runner profile

Docker job containers never have systemd as PID 1, so workflows that call
`systemd-run --user --scope`, `systemctl --user`, or `loginctl enable-linger`
must run on a Linux host executor installed directly on a systemd host. Use a
dedicated non-root user with passwordless sudo, Docker group membership, a
user D-Bus session, and linger enabled.

Host prerequisites:

- Ubuntu 26.04 is the reference host (matching GitHub Actions
  `ubuntu-latest` and Podman 5.7). On Ubuntu 24.04, Podman 4.9's `podman
  unshare` wrapper can report exit 0 for an OOM-killed child, failing probes
  that assert a non-zero exit from the memory limit (such as Parcelot's
  `runtime-verify`); use Podman 5.7+ for that workload.
- systemd as PID 1 with an active `user@<uid>.service` and linger enabled.
- Packages for runtime-sandbox verification: `sudo bubblewrap slirp4netns
  nftables podman uidmap dbus-user-session docker.io docker-compose-v2
  build-essential git curl ca-certificates` (`build-essential` supplies the C
  compiler required by `go test -race`).
- `/dev/net/tun` available to the runner user; rootless `slirp4netns` opens it
  when the host is an unprivileged LXC. On Proxmox, pass the device through
  (`pct set <ctid> --dev0 /dev/net/tun`) and restart the container.
- Subordinate UID/GID ranges in `/etc/subuid` and `/etc/subgid` that fall
  inside the container's mapped UID range (for an unprivileged LXC, a range
  such as `kern-systemd:2000:60000` rather than the default `100000:65536`),
  otherwise rootless Podman fails writing `uid_map`.

Use a dedicated non-root user:

```sh
useradd -m -s /bin/bash kern-systemd
passwd -d kern-systemd
usermod -aG docker kern-systemd
printf 'kern-systemd ALL=(ALL) NOPASSWD:ALL\n' >/etc/sudoers.d/kern-systemd
chmod 440 /etc/sudoers.d/kern-systemd
loginctl enable-linger kern-systemd
mkdir -p /opt/kern/work-systemd && chown kern-systemd:kern-systemd /opt/kern/work-systemd

# enroll/register once, then run as kern-systemd with dedicated labels only
KERN_CONTROL_URL=https://kern.example.com \
KERN_RUNNER_TOKEN=kernr_... \
KERN_RUNNER_EXECUTOR=host \
KERN_RUNNER_LABELS_ONLY=1 \
KERN_RUNNER_LABELS=kern-systemd \
KERN_RUNNER_CONCURRENCY=1 \
KERN_WORK_ROOT=/opt/kern/work-systemd \
  kern-runner
```

For Linux toolset self-healing, create a directory owned by the runner
user, add it to the unit's `PATH` and set `KERN_TOOL_BIN` to that absolute
directory. The default destination is `/usr/local/bin`. An unwritable
destination stops the install before downloading.

Install `kern-runner` (or a systemd unit with `User=kern-systemd` and the same
Environment= lines). `KERN_RUNNER_LABELS_ONLY=1` suppresses automatic
`ubuntu-latest`/`linux`/`x64`/`docker` labels so this dedicated pool never
steals ordinary jobs; it advertises `self-hosted`, `kern`, `kern-systemd`, any
`KERN_RUNNER_LABELS`, and its runner name. Point workflows at it with
`runs-on: [self-hosted, kern-systemd]` (or a project var fallback like
`runs-on: ${{ vars.PARCELOT_RUNTIME_RUNNER || 'ubuntu-latest' }}`).

Preflight: a job whose shell steps contain `systemd-run`,
`loginctl enable-linger`, or user-scope `systemctl` fails before checkout/image
start on any non-systemd executor with a `systemd_unavailable` diagnosis
naming this profile. Runtime systemd errors are also classified as
`systemd_unavailable`. Use a systemd host runner instead of installing
packages into a Docker job container only to fail at `systemd-run`.

For workflows shared with GitHub Actions, select the runner with a project
variable fallback, for example
`runs-on: ${{ vars.PARCELOT_RUNTIME_RUNNER || 'ubuntu-latest' }}`: set the
project variable to `kern-systemd` in KERN (resolved at run seed time) and
leave the GitHub repository variable unset so GitHub Actions uses
`ubuntu-latest`. This pool claims only `trusted`/`protected` runs (host
executors never claim `pull_request`/`fork`), so runtime verification should
be triggered by tag push, schedule, or trusted manual dispatch.

## Failure metadata for GitHub checks

Check-run `output.summary` names the last failed `<job>/<step>` with exit code,
masked diagnosis kind/summary/suggestion and a direct session-authenticated
`<public-url>/runs/<run-id>?job=<job>&step=<n>` log link; `output.text` carries
the masked log tail excerpt and the same link. Prepare/preflight failures
without a failed step include the masked job error. Commit status descriptions
name the last failed job/step within GitHub's 140-character cap. Full logs
remain on the authenticated `GET /api/v1/steps/:id/logs` route and
`kern runs logs`.

## Cache-aware placement and warm standby pool

`ClaimJob` uses each runner's most recent completed job per project as a soft
placement tiebreak. `FinishJob` upserts `(runner_id, project_id, last_job_at)`
into `runner_project_affinity`; among eligible peers at the same free-slot
ratio, within the CPU margin and with no memory-headroom winner, the peer
that ran the same project most recently wins the claim so its local
`_cache/_repos` mirrors and BuildKit layers stay warm. A busy, draining or
paused warm peer never suppresses another runner's claim.

`KERN_RUNNER_WARM_POOL=N` (default `0`, off) keeps up to `N` idle containers
of `KERN_DEFAULT_IMAGE` pre-created with `sleep infinity` for `trusted` and
`protected` docker jobs. On borrow, the per-slot `/github/cmd`, workspace and
work-root files are reset in place and the container joins the job's bridge
network. Pre-warmed containers are single-use: cleanup destroys the container
after job completion and it is never returned to the pool or reused across
jobs. `fork` and `pull_request` runs never borrow a warm container. Jobs with
services, per-job `KERN_JOB_MEMORY`/`KERN_JOB_CPUS` overrides,
`KERN_RUNNER_HOST_NET=1`, host execution or a non-matching image fall back to
a fresh container. Runner shutdown removes every idle warm container and its
slot work directory.

## Image pulls and metadata cache

`KERN_RUNNER_PULL_POLICY` controls job and service image pulls:

| Policy | Behaviour |
| --- | --- |
| `always` | Always run `docker pull` before use. |
| `if-not-present` | Pull only when no local copy exists. |
| `smart` (default) | Digest-pinned (`@sha256:`) refs and semver tags (`v1.2.3`, `1.2.3-alpine`) are treated as immutable and pulled only when missing; mutable tags pull when missing or when the runner's last pull is at least 15 minutes old. |

Image metadata is resolved by image ID (`docker image inspect`), so a
repushed tag invalidates it automatically. PATH, the uid-1000 home and bash
presence are memoized in memory and in a bounded JSON cache file under the
runner work root; only one throwaway `docker run --rm` probe runs
per new image ID instead of one per unprivileged job. Services still log in
with throwaway `--config` credential directories and pull/start/health-wait
in bounded parallel phases, reporting failures in service declaration order.
Remote action refs are cached for 10 minutes before `git ls-remote` is
re-run, and job-setup pre-hook fetches run with bounded concurrency 4 before
pre hooks fire in declaration order.
