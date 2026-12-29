# Porting repositories onto KERN

This guide explains how to move an existing GitHub Actions repository onto a
KERN project and what to check before enabling it for production workloads.
See [docs/compatibility.md](compatibility.md) for the full workflow feature
matrix and [ROADMAP.md](../ROADMAP.md) for any tracked gap.

## 1. Bind the repository

1. Install the KERN GitHub App on the repository (or organization) and create
   a project bound to the repository. The default branch and commit SHA are
   synced automatically; local development can also point a project at a local
   checkout.
2. Run `kern lint` against `.github/workflows/*.yml`. KERN compiles every
   workflow into a static plan and reports errors and warnings with exact
   paths. Fix hard errors before dispatching.
3. Dispatch a test run (`kern runs trigger` or push a commit) and inspect
   `kern diagnose <run-id>` for structured step diagnostics.

## 2. Runner labels and capacity

- Map workflow `runs-on` labels to your runner fleet labels. Docker runners
  execute jobs in ephemeral containers; host runners execute trusted jobs as
  native processes and are useful for macOS/Windows or hardware-specific work.
- Versioned labels such as `ubuntu-24.04`, `windows-2022`, or `macos-14`
  require matching runner labels or a matching job image. Enroll runners with
  `KERN_RUNNER_LABELS` (and `KERN_DEFAULT_IMAGE` / `KERN_ARM64_IMAGE` for
  image defaults) to match custom labels.
- Set runner concurrency (`KERN_RUNNER_CONCURRENCY`), disk/memory gates, and
  pull policy according to host capacity. See [docs/deploy.md](deploy.md) and
  [docs/runner-contract.md](runner-contract.md).

## 3. Actions, shells, and containers

- Composite, JavaScript (`node*`), and Docker (`docker://` / `Dockerfile`)
  actions are supported. Remote actions are fetched read-only by the runner
  and cached by commit SHA.
- Supported shells: `bash`, `sh`, `pwsh`/`powershell` when available,
  `python`/`python3`, and Windows `cmd`. Missing interpreters fail with a
  clear diagnostic instead of falling back silently.
- Job containers honor `image` and `env`; service containers honor `image`,
  `env`, `ports`, `credentials`, and health options. Unsupported options
  (`volumes`, job-container `credentials`, etc.) are reported as diagnostics.
- For jobs that build or push containers, a trusted/protected Docker runner
  provides `/var/run/docker.sock`; untrusted `pull_request`/`fork` jobs stay
  sandboxed without a socket by design.

## 4. Secrets, variables, and trust tiers

- Recreate repository secrets as KERN project/org/environment secrets.
  `${{ secrets.* }}` resolves in `env`, `if`, `run`, and `with`; values are
  masked in logs and sent only to eligible trust tiers.
- Recreate non-secret configuration as `vars` (`kern vars set` or the console
  Variables card); `vars` are plaintext and available to all tiers.
- Project `pr_trust=trusted` promotes same-repo pull requests to the trusted
  tier when needed (for example Docker-in-job lanes); genuine external forks
  remain sandboxed. Use `fork_gate` (`off`, `all`, `first-time`) if you want
  approval holds for fork pull requests. Workflows that need root, package
  installation, systemd, podman or the Docker socket can declare
  `runs-on: [self-hosted, kern-privileged]` (or `KERN_JOB_PRIVILEGED=1`); on a
  sandboxed tier that fails preflight with a `privilege_required` diagnosis
  instead of an opaque sudo error. Job env also carries `KERN_TRUST_LEVEL`,
  `KERN_JOB_PRIVILEGED` and `KERN_JOB_CAPABILITIES`.
- `permissions:` narrows the per-run GitHub token for trusted tiers; fork and
  `pull_request` runs receive a forced read-only token and no repository
  secrets.

## 5. Events and dispatch defaults

- Supported triggers include `push`, `pull_request`, `pull_request_target`,
  `merge_group`, `workflow_dispatch`, `repository_dispatch`, `release`,
  `workflow_run`, and scheduled cron expressions. Ensure the GitHub App is
  subscribed to the events your workflows use.
- `workflow_dispatch` inputs can be passed as JSON or flags. Omitted inputs
  fall back to declared `on.workflow_dispatch.inputs.<name>.default` values;
  required inputs missing from a dispatch are rejected with a client error.
- `release` runs execute the workflow at the tagged commit and honor
  `types:`/`branches` filters; `repository_dispatch` requires declared
  `types:` event names.

## 6. Caching, artifacts, and test reports

- `actions/cache` accepts workspace-relative and `~/`/`$HOME`-relative paths
  under the job's isolated HOME; traversal outside allowed job roots is
  rejected. Per-entry and per-project caps are documented in
  [docs/compatibility.md](compatibility.md).
- Artifacts upload with SHA-256 metadata and in-toto/SLSA-style provenance
  metadata (`GET /artifacts/{id}/provenance`); releases are recorded from
  release webhooks and exposed in the console and `kern releases`.
- JUnit XML, `go test -json`, and Playwright JSON reports are ingested
  automatically on job completion. Flaky test history is available at
  `GET /projects/{project}/flakes`, `kern tests flakes`, and the Run detail
  `Tests` tab. Enable project `flaky_quarantine=on` only if you want
  `KERN_QUARANTINED_TESTS` exported to trusted/CI jobs.

## 7. Deployments

- Define protected environments with approvals, wait timers, and branch
  policies. JOB environments create deployment lineage and GitHub Deployments
  API entries.
- Use `deployments/examples/` templates for Docker Compose, SSH, webhook, and
  Kubernetes (`kubectl apply`) deployments; execution always happens on
  runners, never in `cmd/api`.
- Promote (`POST /projects/{project}/environments/{name}/promote`) and roll
  back (`POST /deployments/{id}/rollback`) from the console or `kern
  deployments`; optional post-deploy HTTP health checks are SSRF-guarded unless
  `KERN_DEPLOY_ALLOW_PRIVATE=true`.

## 8. Post-port checklist

- `kern lint` reports zero hard errors.
- A manual dispatch succeeds on the target runner labels.
- Required secrets/vars exist in the right scope, and fork PR policy matches
  your security posture.
- Cache paths stay inside the workspace or job HOME; artifacts and test
  reports appear in the console.
- Deployment environments enforce approvals and branch policy; health checks
  and rollback targets are configured.
- Configure backups (`deployments/backup.sh`), retention knobs, OIDC/SSO if
  needed, and monitor `/api/v1/metrics` plus `/api/v1/mcp` integration.
