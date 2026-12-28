<p align="center">
  <img src="docs/showcase/hero.png" width="100%" alt="KERN v1.0.0 - Distributed self-hosted CI/CD control plane">
</p>

<p align="center">
  <a href="https://github.com/Dvorinka/kern/releases/latest"><img src="https://img.shields.io/badge/release-v1.0.0-0f131b?style=flat-square" alt="Release v1.0.0"></a>
  <a href="go.mod"><img src="https://img.shields.io/badge/go-1.27-1d4ed8?style=flat-square" alt="Go 1.27"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-364156?style=flat-square" alt="MIT License"></a>
  <a href="openapi.yaml"><img src="https://img.shields.io/badge/OpenAPI-3.1-0f131b?style=flat-square" alt="OpenAPI 3.1"></a>
  <a href="docs/mcp.md"><img src="https://img.shields.io/badge/MCP-HTTP%20%2B%20stdio-1d4ed8?style=flat-square" alt="MCP Streamable HTTP and stdio"></a>
</p>

# KERN

Distributed, self-hosted CI/CD that runs unmodified GitHub Actions workflow YAML
on your own infrastructure. GitHub remains your source-code host; KERN owns the
control plane, scheduler, execution engine, caching, deployments, and console -
no cloud account, no per-minute billing, no third-party console fonts or
location lookups by default, and no repository code leaving your machines.

## Why KERN

| Capability | KERN | GitHub-hosted Runners | Self-hosted GHA Runners |
| --- | --- | --- | --- |
| Existing `.github/workflows/*.yml` | Native static compile + diagnostics | Native | Native |
| Control plane & queue | Self-hosted Go binary + PostgreSQL | Cloud-managed | Cloud-managed |
| Secrets & logs | AES-256-GCM at rest, server/runner masked, FS or S3 | GitHub cloud | GitHub cloud |
| Untrusted fork/PR isolation | Sandboxed container, ro root, no secrets, egress proxy | Ephemeral VM | Shared host risk unless custom infra |
| Fleet management & updates | Machine hub, world map, Ed25519 rolling updates | Managed | Manual per host |
| AI agent integration | Task-shaped MCP over HTTP and stdio, 29 tools, `kern mcp install`, `kern exec`, live previews | Third-party | Third-party |

## Showcase

### Live Fleet Topology
<p align="center">
  <img src="docs/showcase/01-overview-topology.png" width="100%" alt="KERN Overview - wire graph from projects through one hub to machines, with Needs-You triage">
</p>

Work comes in from every project on the left, meets in one hub, and fans out
over live wires to your machines on the right. Broken runs open with their
cause, log and fix in place; queued jobs carry their server-computed queue
reason; the static dock keeps every route one click away. Idle runners park on
Postgres `LISTEN/NOTIFY` (`kern_jobs_ready`) for sub-second claims without tight
polling.

### Job Graph, Timing Trace & Run Diagnostics
<p align="center">
  <img src="docs/showcase/02-run-detail-gantt.png" width="100%" alt="KERN Run Detail - job graph, timing trace with phase segments, last-green comparison, and structured diagnosis">
</p>

Switch between the job graph and the per-job timing trace with phase boundaries
(`checkout`, `image pull`, `services`, `cache`, `exec`). Compare the run against
the last green baseline, jump between recent similar failures, and open a failed
step at its first error line. Logs use windowed rendering so a 100k-line log
stays at a few hundred DOM rows with search over the whole loaded output.

### Global Machine Fleet
<p align="center">
  <img src="docs/showcase/03-fleet-world-map.png" width="100%" alt="KERN Fleet - hub-wired machines with live slots, CPU and memory, and the world map">
</p>

Any Docker host, Linux box, macOS host, or Windows machine enrolls outbound-only
with a single-use token. The Fleet page wires every machine to one hub with its
live slots, CPU and memory; bulk drain/undrain, edit variables, version-skew
warnings, and Ed25519-signed rolling updates work from the same screen. Places
come from opt-in `KERN_GEOIP_URL` or a local MMDB, and the map shows a plain
"Location off" state until you enable it or place a machine yourself.

### Paper & Ink Themes + Mobile
<p align="center">
  <img src="docs/showcase/04-dual-theme-mobile.png" width="100%" alt="KERN Paper and Ink themes with zero-overflow 390px mobile layout">
</p>

A calm, turquoise-on-grey console where color is reserved for state: live,
failed, held, or waiting, while passed work stays grey. Typography is self-hosted
SUSE with Red Hat Mono for machine text and logs, with zero external network
requests. Verified at 1440px desktop and 390px mobile in both light (`Paper`) and
dark (`Ink`) modes, with keyboard focus and reduced motion.

### Complete Control Plane
<p align="center">
  <img src="docs/showcase/05-control-plane-surfaces.png" width="100%" alt="KERN Sign-in with OIDC SSO, protected environments, usage analytics, and settings">
</p>

All 16 console routes ship in the same Go binary: generic OIDC SSO with local
break-glass login, multi-org switching, protected environments with promotion
and rollback lineage, usage analytics, artifacts with SLSA metadata provenance,
caches, webhook deliveries, and contributor invites.

## Architecture

<p align="center">
  <img src="docs/brand/architecture.svg" width="100%" alt="KERN v1.0.0 Architecture Diagram">
</p>

| Path | Responsibility |
| --- | --- |
| `cmd/api` | Control plane: HTTP API, auth/OIDC, static compiler, scheduler, orchestrator, webhooks, MCP |
| `cmd/runner` | Outbound-only runner agent: Docker and host executors, egress proxy, GC, self-update |
| `cmd/kern` | Operator CLI: auth, projects (lifecycle delete/archive/clear), runs, logs, `diagnose`, `exec`, `ssh`, `optimize`, `invite`, `doctor`, `queue`, `system` diagnostics/maintenance, `mcp serve`, `mcp install` |
| `cmd/migrate` | Standalone goose schema migrator (also runs automatically on `cmd/api` boot) |
| `internal/` | Core Go packages - see [docs/architecture.md](docs/architecture.md) |
| `apps/web` | React 19 + Vite + Tailwind v4 Fan console powered by generated OpenAPI 3.1 types |
| `migrations/` | Forward-only versioned PostgreSQL schema (`goose`) |
| `deployments/` | Single-node and 2-replica HA Docker Compose, Dockerfiles, updater, scaler, and backup scripts |

## Quickstart

### 1. Deploy with Docker Compose

```sh
git clone https://github.com/Dvorinka/kern.git
cd kern
cp .env.example .env
# Set strong KERN_SECRET_KEY, KERN_SESSION_SECRET, and bootstrap credentials in .env
docker compose -f deployments/docker-compose.yml up -d
```

For a 2-replica control plane behind a reverse proxy with shared PostgreSQL and
MinIO, see `deployments/docker-compose.ha.yml` and [docs/deploy.md](docs/deploy.md).

### 2. Install the `kern` CLI

```sh
# Linux / macOS
curl -fsSL https://raw.githubusercontent.com/Dvorinka/kern/master/install.sh | sh

# Homebrew
brew install dvorinka/tap/kern
```

```powershell
# Windows (PowerShell)
irm https://raw.githubusercontent.com/Dvorinka/kern/master/install.ps1 | iex
```

Set `KERN_VERSION` to pin a release or `KERN_INSTALL_DIR` to pick the target
directory. Use `kern upgrade` to update an existing installation in place.

### 3. Connect an AI agent over MCP

```sh
# Create a read-only scoped token in the console Connect page (/connect),
# or from the CLI:
kern token create --name agent --scopes read

# Install the stdio bridge into your client config (diff preview first):
kern mcp install claude --dry-run
kern mcp install claude          # also: codex, cursor, opencode, vscode

# Or point a streamable-HTTP MCP client at:
#   https://your-kern-host/api/v1/mcp  with Authorization: Bearer <token>
kern mcp serve                   # stdio server on stdin/stdout
```

The Connect page (`/connect`) creates scoped tokens, copies the right config
snippet for each client, and shows when each token last connected. The full
tool catalog, resources, prompts and safety contract are in [docs/mcp.md](docs/mcp.md);
the CLI reference is in [docs/cli.md](docs/cli.md), and every API operation's
CLI/MCP coverage decision is checked in CI and published in
[docs/coverage.md](docs/coverage.md).

### 4. Local Development

Requires Go 1.27+, Docker, PostgreSQL 16+, Node.js 24+/pnpm, and
[`just`](https://github.com/casey/just).

```sh
docker run -d --name kern-pg -p 5432:5432 \
  -e POSTGRES_USER=kern -e POSTGRES_PASSWORD=kern -e POSTGRES_DB=kern \
  postgres:16-alpine

just dev                                       # http://localhost:8080 (admin@kern.local / kern-admin-password)
just runner                                    # enrolls and starts claiming jobs
cd apps/web && pnpm install && pnpm dev        # http://localhost:5173
cd apps/web && pnpm demo                       # sample-data console with no API, on :5199
```

## Key Capabilities

- **Workflow engine:** Static YAML compilation, `needs` DAGs, static and dynamic
  `fromJSON` matrices, `strategy.max-parallel`, `strategy.split`, job-level
  `concurrency`, reusable workflows with caller matrix/concurrency, service
  containers with TCP readiness probes, `merge_group` triggers, PR
  `paths`/`paths-ignore` filters, cron schedules, and explicit diagnostics.
- **Action runtimes:** `run` steps, local and remote composite actions,
  hash-verified `node*` JavaScript actions, `docker://` and Dockerfile actions,
  lifecycle hooks, and native checkout, cache, and artifact actions.
- **Performance & storage:** Postgres `LISTEN/NOTIFY` claim wakeups, bare mirror
  checkouts, persistent tool and BuildKit caches, cache-aware runner placement,
  optional warm standby pool, filesystem and S3/MinIO blob drivers, streaming S3
  log parts, HA `ghcache` uploads, and zstd archives.
- **Security & enterprise:** Strict `org_id` tenant isolation (`404` on foreign
  IDs), `trusted`/`protected`/`deployment`/`pull_request`/`fork` tiers,
  fork-tier HTTP/S egress allowlist, AES-256-GCM secrets with chunked log
  masking, job OIDC token issuer (`id-token: write`), generic OIDC SSO with PKCE
  S256 and JWKS rotation, multi-org switching, distributed login rate limits,
  native TLS, and optional org quotas.
- **Deployments & reliability:** Protected environments (approvals, reviewers,
  wait timers, branch policies), GitHub Deployments sync, promotion and
  rollback lineage, post-deploy health checks, release ledger, SLSA-style
  artifact metadata provenance, flaky test ingestion/quarantine, OOM diagnostics
  with memory-boost retries, and Ed25519-signed rolling runner updates.
- **CLI & agentic tooling:** `kern exec` remote offload, `kern ssh` admin live
  shell, shared live previews, `kern diagnose`, `kern optimize --profile`,
  GitHub device-flow contributor invites, and a task-shaped MCP server over
  streamable HTTP (`/api/v1/mcp`) and stdio (`kern mcp serve`) with 30 canonical
  tools, legacy `kern_*` aliases, previews for risky writes and token-attributed
  audit rows. `kern mcp install <client>` writes Claude Code, Codex, Cursor,
  OpenCode and VS Code configs safely.

The full honest GitHub Actions feature matrix lives in
[docs/compatibility.md](docs/compatibility.md).

## Documentation

Browse the full index at [docs/README.md](docs/README.md). High-traffic guides:

- [docs/deploy.md](docs/deploy.md) - production checklist, GitHub App, TLS, HA, auto-update
- [docs/cli.md](docs/cli.md) - generated CLI reference, profiles, exit codes, confirmations
- [docs/mcp.md](docs/mcp.md) - generated MCP tool catalog, transports, safety contract
- [docs/coverage.md](docs/coverage.md) - generated API operation coverage map
- [llms.txt](llms.txt) - agent-oriented documentation index
- [docs/connect.md](docs/connect.md) - bind repositories and configure `runs-on` labels
- [docs/compatibility.md](docs/compatibility.md) - GitHub Actions compatibility matrix
- [docs/security-isolation.md](docs/security-isolation.md) - trust tiers, sandboxing, egress, OIDC, masking
- [docs/sso-oidc.md](docs/sso-oidc.md) - generic OpenID Connect SSO setup
- [docs/architecture.md](docs/architecture.md) - processes, request flow, scheduler, storage, ADRs
- [docs/remote-exec.md](docs/remote-exec.md) - `kern exec` remote offload and live previews
- [docs/runbook.md](docs/runbook.md) - operational troubleshooting runbook
- [docs/backups.md](docs/backups.md) - backup script and restore drill records

## Agent Skills

Install the bundled skills using the [skills CLI](https://skills.sh):

```sh
npx skills add Dvorinka/kern@kern-ops
npx skills add Dvorinka/kern@kern-offload
```

- [skills/kern-ops](skills/kern-ops/SKILL.md) - runner lifecycle, rolling updates, and triage
- [skills/kern-offload](skills/kern-offload/SKILL.md) - offload builds and live previews to a KERN fleet

## Contributing, Security & License

- **Contributing:** See [CONTRIBUTING.md](CONTRIBUTING.md) and [AGENTS.md](AGENTS.md).
- **Code of Conduct:** See [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md).
- **Security:** Report vulnerabilities privately per [SECURITY.md](SECURITY.md).
- **License:** MIT - see [LICENSE](LICENSE).
