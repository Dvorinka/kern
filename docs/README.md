# KERN Documentation

Authoritative guides for deploying, operating, securing, and contributing to
KERN `v1.0.0`.

## Getting Started

| Guide | Purpose |
| --- | --- |
| [../README.md](../README.md) | Overview, complete visual showcase, architecture diagram, and quickstart |
| [showcase/](showcase/) | Retina showcase artboards and brand architecture graphic |
| [connect.md](connect.md) | Bind a GitHub repository to a KERN fleet and match `runs-on` labels |
| [deploy.md](deploy.md) | Production deployment checklist, GitHub App setup, TLS, HA, and auto-update |
| [dependencies.md](dependencies.md) | Required and optional external dependencies, outage behavior, and air-gap checklist |
| [airgap.md](airgap.md) | Air-gapped and sealed-network installation checklist |
| [release-migration.md](release-migration.md) | Move tag-triggered release pipelines from GitHub runners to KERN |

## Workflows and Compatibility

| Guide | Purpose |
| --- | --- |
| [compatibility.md](compatibility.md) | Honest GitHub Actions YAML compatibility matrix and diagnostics |
| [runner-contract.md](runner-contract.md) | Job/service networking, bridge/host modes, port and cache guarantees |
| [android-device-lane.md](android-device-lane.md) | Serialized Android emulator verification workflow guide |
| [porting.md](porting.md) | Porting survey notes and repository onboarding checklist |

## Operations and Fleet

| Guide | Purpose |
| --- | --- |
| [runbook.md](runbook.md) | Symptom -> check -> fix troubleshooting guide |
| [autoscaling.md](autoscaling.md) | Fleet scaling options, on-demand VM scaler, and wake controls |
| [backups.md](backups.md) | Backup strategy, `deployments/backup.sh`, and restore drill records |
| [retention.md](retention.md) | Log, webhook, audit, cache, artifact, and workflow-version retention knobs |
| [kpi-baseline.md](kpi-baseline.md) | Measured queue wait, claim latency, scheduler, and storage KPI baselines |

## Security and Enterprise

| Guide | Purpose |
| --- | --- |
| [security-isolation.md](security-isolation.md) | Trust tiers, container hardening, egress proxy, job OIDC, and masking |
| [sso-oidc.md](sso-oidc.md) | Generic OpenID Connect SSO setup, role mapping, JIT, and break-glass login |
| [contributor-access.md](contributor-access.md) | GitHub device-flow invites for scoped PR or project access |
| [production.md](production.md) | Production and enterprise readiness ledger |

## CLI, Remote Execution, and AI Agents

| Guide | Purpose |
| --- | --- |
| [cli.md](cli.md) | Generated `kern` CLI reference: profiles, JSON output, exit codes, confirmations, command coverage |
| [mcp.md](mcp.md) | Generated MCP reference: 29 task-shaped tools, schemas, aliases, transports, safety contract |
| [coverage.md](coverage.md) | Generated API coverage map: every operation mapped to CLI, MCP tool, or design exclusion |
| [../llms.txt](../llms.txt) | Plain-text index for AI agents |
| [remote-exec.md](remote-exec.md) | `kern exec` remote workspace offload, artifacts, and live previews |
| [live-exec.md](live-exec.md) | `kern ssh` admin-only live shell into running job containers |
| [../skills/kern-ops/SKILL.md](../skills/kern-ops/SKILL.md) | Agent skill for runner lifecycle, rollout, and triage |
| [../skills/kern-offload/SKILL.md](../skills/kern-offload/SKILL.md) | Agent skill for offloading heavy builds and previews to a KERN fleet |

## Architecture and Project Ledgers

| Guide | Purpose |
| --- | --- |
| [architecture.md](architecture.md) | Process topology, scheduler, storage, previews, auth, and ADRs |
| [audits/2026-11-21-platform-audit.md](audits/2026-11-21-platform-audit.md) | Historical platform audit and resolution ledger |
| [../AGENTS.md](../AGENTS.md) | Engineering invariants and verification gates for contributors and agents |
| [../ROADMAP.md](../ROADMAP.md) | Complete execution roadmap and phase ledger through `v1.0.0` |
| [../plan.md](../plan.md) | Implemented architecture, milestone status, and release gate |
| [../CHANGELOG.md](../CHANGELOG.md) | Release history |
| [../CONTRIBUTING.md](../CONTRIBUTING.md) | Local setup, verification gates, and PR checklist |
| [../SECURITY.md](../SECURITY.md) | Supported versions and private vulnerability reporting |
| [../CODE_OF_CONDUCT.md](../CODE_OF_CONDUCT.md) | Contributor Covenant v2.1 |
