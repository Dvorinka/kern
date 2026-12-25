# Security Policy

KERN executes untrusted workflow code by design. Security reports are treated
with high priority.

## Supported Versions

| Version | Supported |
| --- | --- |
| `1.x` | Yes (security fixes and patches) |
| `< 1.0` | No (upgrade to `v1.0.0` or newer) |

## Reporting a Vulnerability

Do **not** open a public GitHub issue for security vulnerabilities.

Send details privately to **info@tdvorak.dev** including:

- A description of the vulnerability and its impact
- Steps to reproduce or a minimal workflow/API proof of concept
- Affected component, version, and deployment mode (Docker vs host executor)

You can expect an acknowledgement within 72 hours.

## Scope

In scope:

- Container escape from sandboxed (`fork`, `pull_request`, `deployment`) jobs
- Secret or OIDC token exposure in logs, API responses, MCP outputs, or claims
- Cross-tenant (`org_id`) authorization bypass or existence oracle
- Authentication, OIDC SSO, session, or RBAC bypass (including `exec` admin gate)
- Webhook signature verification bypass
- Artifact, cache, or blob storage path traversal
- Supply-chain issues in signed release manifests or runner self-update

By design (not vulnerabilities):

- Trusted-tier (`trusted`, `protected`) Docker jobs mount the host Docker
  socket to support `docker`, `buildx`, and `compose` workflows; isolate
  untrusted code via `fork`/`pull_request` tiers or dedicated hosts.
- Host-executor runners run trusted code directly as OS processes without
  container isolation; `ClaimJob` excludes untrusted trust tiers from host
  executors.

The authoritative isolation model - trust tiers, executor controls, egress
allowlisting, job OIDC issuance, SSO verification, and secret masking - lives
in [docs/security-isolation.md](docs/security-isolation.md). Any gap between
that document and actual code behavior is a reportable bug.
