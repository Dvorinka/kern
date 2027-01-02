// kern is the operator CLI for the KERN control plane. It speaks the same
// /api/v1 contract as the web app; every command accepts --json for agents.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/dvorinka/kern/internal/version"
)

const usage = `kern — KERN control plane CLI

Usage: kern <command> [args] [-u|--url URL] [-c|--context NAME] [-p|--project P] [-j|--json]

Setup & Navigation:
  auth login [--url URL] [--web|--no-browser|--with-token|--email E]
                        sign in via browser (default), token, or password; picks/saves server URL
  auth status           show active context, server health, account, and token info
  auth switch [NAME]    switch between saved server contexts
  auth logout [--all]   revoke saved token and clear credentials
  context list|use|current|set-url|rm   manage multiple KERN servers/profiles (alias: ctx)
  open [runs|runners|projects|settings] open active KERN web UI in your browser (alias: web)
  status [--watch]      control-plane dashboard: meta, queue, runner counts
  top [--interval 2s] [--json]   live top view of runners, load, and active jobs (--json: one snapshot)
  doctor                control-plane + fleet health check
  upgrade [--check]     self-update kern from the latest GitHub release
  metrics               print the Prometheus text exposition endpoint
  version               print the CLI version

Auth shortcuts (aliases):
  login | logout | whoami | install
  token list|create|delete       manage API tokens (--projects, --labels)
  invite create|list|revoke|accept  GitHub-verified contributor access to a project or PR
  config list|get|set|unset|path local CLI config (~/.config/kern/config.json)

MCP & agent onboarding:
  mcp serve             stdio MCP bridge to the control plane (profile or KERN_TOKEN)
  mcp install <client>  claude|codex|cursor|opencode|vscode: preview diff, write safely
                        --dry-run prints the config change without writing

Projects:
  projects list|show|create|sync|workflows|readiness|disable|source upload|resolve
  projects delete <slug> [--dry-run] [--yes]     purge project, cascade rows and blobs
  projects archive|unarchive <slug> [--dry-run] [--yes]  block/allow new runs
  projects clear <slug> [--older-than 30d] [--dry-run] [--yes]  prune terminal runs/cache
  init [--slug S] [--name N] [--branch B] [--no-sync]
                        bootstrap a project in KERN for the current git repo
  migrate <owner/name|github-url>        import workflows into a new/existing project

Runs:
  runs list [--status S] [--branch B] [--cause C] [--pr N] [--workflow W] [--limit N]
  runs show <run-id>
  runs trigger [<project>] <workflow> [--ref R] [--trust-level L] [-f k=v]
               [--each-runner] [--runners a,b] [--split N | --split-auto]
               [--watch|-w] [--failed-logs] [--open]
  runs cancel|approve <run-id> [--yes]
  runs rerun <run-id> [--failed | --job K] [--watch] [--failed-logs]
  runs logs <run-id> [--job KEY] [--step N] [--failed] [--follow|-f] [--out DIR]
  runs wait <run-id> [--interval 5s] [--timeout 30m] [--failed-logs]  block until the run concludes
  runs jobs <run-id...>                                jobs for a comma-separated run id list
  runs counts [--project S] [--days N]                 per-day run counts
  runs queued [--limit N]                              queued/waiting jobs in claim order
  runs tests <run-id>                                  ingested test results for a run
  runs clear-cancelled [--project S] --yes             hide cancelled runs from default lists
  runs prune [--project S] [--status failed,cancelled] [--older-than 30d] --dry-run|--yes
  runs clear [--project S] [--status failed,cancelled] [--older-than D] --dry-run|--yes
  runs delete <run-id> [--dry-run] [--yes]             permanently delete one run and blobs
  runs cancel-stale [--project S] [--pr N] [--ref R] [--older-than D] --dry-run|--yes
  runs remediate <job-id> --step N [--dismiss]         approve or dismiss autoheal fix
  steps summary <step-id>                              Markdown step summary
  previews create <job-id> --port N | list <job-id> | revoke <preview-id> --yes
  logs <run-id> [-f]                      alias for runs logs
  diagnose <run-id> [--tail N] [--job K] [-i]  pasteable failure bundle

Queue & diagnostics:
  queue [summary] [--project S] [--json]              queue depth by project/workflow/status
  queue oldest|waiting|stuck|unmatched|runners [--project S]
  queue cleanup [--dry-run] [--yes]                   cancel orphaned queued jobs
  system diagnostics [--json]                         DB/table/blob storage/retention diagnostics
  system maintenance <vacuum|analyze|prune> [--tables a,b] [--target runs|artifacts|cache|step_logs|workflow_versions|webhook_deliveries|notify_deliveries|audit_events|test_results] [--project S] [--status S] [--older-than 30d] [--dry-run] [--yes]

Remote offload:
  exec [<workflow>|--run CMD|-- CMD] [--dir DIR] [--pull DIR] [--exclude GLOB]
                        bundle the working tree, run on the fleet, stream logs
  ssh <job-id|run-id> [--job KEY] [-c CMD] [--tty]
                        live shell into a running job's container
  compose up --run ID [--artifact NAME] [--file FILE] [--dry-run]
                        load run-built image tarballs and run docker compose up locally
  testbox [workflow] [--job KEY] [--env-file F]
                        run a workflow job locally — no push, no server

Settings:
  settings get [--project S] | list | keys [--project S]
  settings set <key> <value> [--project S]
  settings unset <key> [--project S]        reset key to its default
  settings list --scope runtime             instance runtime settings (admin)
  settings set --scope runtime <key> <val>  set one instance setting (admin)
  settings unset --scope runtime <key> --yes
  settings sync --yes | diff | schema       managed env file + typed registry
  org keys:     self_heal, public_ci, auto_update, auto_concurrency,
                runner_autostart, notify_url, notify_secret (stdin/prompt),
                notify_events, notify_format, disk_alert_pct,
                max_transient_retries, toolset, min_runner_version,
                quarantine_dev_runners, agent_webhook_url,
                agent_webhook_secret (stdin/prompt), agent_auto_token,
                auto_connect_repos
  project keys: self_heal, fork_gate, pr_trust, flaky_quarantine,
                auto_concurrency, icon_path, notify_url, artifact_quota_mb,
                max_concurrent_jobs, max_transient_retries, prime_workflow,
                prime_auto, on_pr_close, agent_webhook_url,
                agent_webhook_secret (stdin/prompt)

Runners:
  runners list                        online/offline, drain reason, version, update target
  runners map|control-geo [--auto | --lat LAT --lng LNG --city C --country C]
  runners geo <id|name> [--auto | --lat LAT --lng LNG --city C --country C]
  runners drain|undrain <id|name|--all|--label L|--outdated|--offline> [--dry-run] [--yes] [--force]
                        drain stops new claims; refuses to drain the last eligible runner without --force
  runners self-update|wake <id|name|--all|--outdated|--offline> on|off [--dry-run]
  runners rollout <id|name|--all|--label L|--outdated> [--wait MIN] [--dry-run]
                        sequential drain -> update -> undrain (one runner at a time)
  runners delete <id|name|--all|--label L|--offline> [--dry-run] [--yes]
  runners install [--name N] [--labels a,b] [--ttl MIN]
                        enroll this host and install the systemd user unit
  runners enroll [--name N] [--ttl MIN]   mint a one-time join token

Artifacts / cache / secrets:
  artifacts list [--run ID] | download|delete <id> [--out FILE] | provenance <id>
  attest create --subject-path GLOB [--output FILE] | --subject-checksums FILE
                        sign in-toto/SLSA provenance for a KERN job's files
  attest verify <bundle> --issuer URL     verify a KERN-signed DSSE bundle
  releases list [--project S] [--limit N]
  cache list|delete <id>
  secrets list|set|delete [--project S] <name>
  vars list|set|delete [--project S] <name> [value]   project config vars (vars context)

Environments:
  environments list|set|delete [--project S]
  deployments list|history|approve|reject|promote|rollback [--project S]

Organization, access & observability:
  orgs list|create [--slug S --name N]
  members list|create|update|delete          org membership (admin)
  sessions list|revoke <id>|revoke-others    browser login sessions
  invite list|create|revoke|accept|claim     contributor invites
  audit list|export [--from T --to T] [--out FILE]   audit trail (admin)
  deliveries webhooks|webhook <id>|notifications      webhook and notification deliveries
  notifications list                         attention feed
  github-app status|disconnect <id>          GitHub App connection
  usage [--days N]                           usage and hosted-equivalent cost

Advisory:
  tests flakes [--project P]   flaky tests ranked by same-SHA flips and flip rate
  split --pattern GLOB --shards N [--root DIR]   suggest strategy.split and file buckets
  optimize [dir|file]          audit workflows for speed, caching, and runner fit
  lint [dir ...]               offline compile of .github/workflows — will KERN run it?
  hooks install [--dry-run] [--force]             pre-push hook that runs kern lint
  completion <bash|zsh|fish>  print a shell completion script

Globals: -u/--url (--server), -c/--context, -p/--project, -j/--json.
Env vars: KERN_URL (or KERN_SERVER), KERN_CONTEXT, KERN_TOKEN, KERN_PROJECT.
Tokens come from KERN_TOKEN, the saved profile, browser login, or stdin - never a CLI argument.
`

// commandUsage returns focused help for `kern <cmd> --help`; unknown or
// bare commands fall back to the full usage.
func commandUsage(name string) string {
	switch name {
	case "auth", "login", "logout", "install":
		return `kern auth — authenticate with one or more KERN servers

  auth login [URL] [--url URL] [--context NAME] [--days N] [--name LABEL]
             [--web | --no-browser | --with-token | --email E --password-stdin]
             Interactive default: choose or enter server URL, open browser to authorize.
  auth status              show active context, server reachability, account, and token
  auth switch [NAME]       switch active server context
  auth logout [--all]      revoke saved token and clear local credentials
  auth token list|create|delete

Shortcuts: kern login, kern logout, kern whoami, kern token.
`
	case "context", "ctx":
		return `kern context — manage multiple KERN server profiles (alias: ctx)

  context list                       list saved server contexts (* = active)
  context use [NAME]                 switch active context (interactive if omitted)
  context current                    show active context and server URL
  context set-url [NAME] <URL>       change the server URL for a context
  context rm <NAME>                  delete a saved context

Use -c/--context <name> on any command to target a context without switching.
`
	case "open", "web":
		return `kern open — open the active KERN web dashboard in your browser (alias: web)

  open                     open overview dashboard
  open runs [ID]           open runs list or a specific run
  open projects [SLUG]     open projects list or project detail
  open runners             open fleet runners page
  open usage|secrets|cache|artifacts|environments|webhooks|settings
  open --print             print the URL without opening a browser
`
	case "mcp":
		return `kern mcp - MCP server bridge and client installers

  mcp serve [--transport stdio]         run a stdio MCP server on stdin/stdout that
                                        forwards JSON-RPC to /api/v1/mcp with the
                                        active profile's token or KERN_TOKEN
  mcp install <client> [--dry-run]      client: claude | codex | cursor | opencode | vscode
                                        previews the intended KERN entry, writes it atomically,
                                        and preserves existing client config
`
	case "runs", "logs":
		return `kern runs — workflow runs

  runs list [--status S[,S..]] [--limit N] [--offset N] [--project S]
            [--branch B | --ref REF] [--cause|--classification C] [--pr N] [--workflow W]
            (--branch matches push refs/heads/B and PR head branches; --ref matches the full ref)
  runs show <run-id>                  run + job/step detail (short ids work)
  runs wait <run-id> [--interval 5s] [--timeout 30m]
  runs trigger [<project>] <workflow> [--event E] [--ref R] [--sha S] [--trust-level L]
            [-f key=value] [--inputs '{"k":"v"}'] [--each-runner] [--runners a,b]
            [--split N | --split-auto] [--watch|-w] [--failed-logs] [--open]
  runs cancel|approve <run-id> [--yes]
  runs rerun <run-id> [--failed | --job KEY] [--watch] [--failed-logs]
  runs logs <run-id> [--job KEY] [--step N] [--failed] [--follow|-f] [--out DIR]
  runs wait <run-id> [--interval 5s] [--timeout 30m] [--failed-logs]
  runs jobs <run-ids comma-separated>
  runs counts [--project S] [--days N]
  runs queued [--limit N]
  runs tests <run-id>
  runs clear-cancelled [--project S] --yes
  runs prune [--project S] [--status failed,cancelled] [--older-than 30d] --dry-run|--yes
  runs clear [--project S] [--status failed,cancelled] [--older-than D] --dry-run|--yes
  runs delete <run-id> [--dry-run] [--yes]
  runs cancel-stale [--project S] [--pr N] [--ref R] [--older-than D] --dry-run|--yes
  runs remediate <job-id> --step N [--dismiss]   approve or dismiss autoheal fix
  steps summary <step-id>
  previews create|list|revoke ...                live preview URLs
  logs <run-id> [-f]                   alias for runs logs
  diagnose <run-id> [--tail N] [--job K] [-i]
`
	case "queue":
		return `kern queue - queue diagnostics and orphan cleanup

  queue [summary] [--project S] [--json]        totals, per-project/workflow/status tables
  queue oldest|waiting|stuck|unmatched|runners [--project S]
  queue cleanup [--dry-run] [--yes]             cancel queued/waiting jobs of finished runs
`
	case "system":
		return `kern system - database/storage diagnostics and safe maintenance

  system diagnostics [--json]                   DB/table bloat, org rows, storage, retention
  system storage [--json]                       alias for diagnostics
  system maintenance vacuum|analyze|prune [flags] [--dry-run] [--yes]
      --tables a,b                              allowlisted tables for vacuum/analyze
      --target runs|artifacts|cache|step_logs|workflow_versions|webhook_deliveries|notify_deliveries|audit_events|test_results
      --project S --status failed,cancelled --older-than 30d
`
	case "config":
		return `kern config — local CLI config (~/.config/kern/config.json)

  config list
  config get <server|url|token|project|context>
  config set <server|url|token|project|context> <value>
  config unset <server|url|token|project>
  config path
`
	case "settings":
		return `kern settings — org and project automation policy

  settings get [--project S]
  settings list [--project S]
  settings keys [--project S]
  settings set <key> <value> [--project S]
  settings unset <key> [--project S]        reset to the scope default

Runtime (instance-wide) settings need --scope runtime and the admin role:
  settings list|get|keys --scope runtime
  settings set --scope runtime <key> <value> [--dry-run]
  settings unset --scope runtime <key> --yes
  settings sync [--dry-run|--yes]           reconcile the managed env file
  settings diff                             show drifted runtime keys
  settings schema                           print the typed registry

Org keys:     self_heal (off|auto|approve), auto_concurrency (on|off),
              max_transient_retries (0-10), public_ci (on|off), auto_update (on|off),
              runner_autostart (on|off), disk_alert_pct (0-100), toolset (csv),
              notify_url (http(s)|empty), notify_secret (stdin/prompt),
              notify_events (success,failure,cancelled,skipped), notify_format (kern|slack),
              min_runner_version (vX.Y.Z|empty), quarantine_dev_runners (on|off),
              agent_webhook_url (http(s)|empty), agent_webhook_secret (stdin/prompt),
              agent_auto_token (on|off), auto_connect_repos (on|off)
Project keys: self_heal (inherit|off|auto|approve), auto_concurrency (inherit|on|off),
              max_transient_retries (inherit|0-10), fork_gate (off|all|first-time),
              pr_trust (off|trusted), flaky_quarantine (off|on),
              max_concurrent_jobs (N), artifact_quota_mb (N, 0 disables),
              icon_path (repo-relative|empty), notify_url (http(s)|off|empty),
              prime_workflow (path|empty), prime_auto (on|off), on_pr_close (workflow|empty),
              agent_webhook_url (http(s)|off|empty), agent_webhook_secret (stdin/prompt)
`
	case "projects":
		return `kern projects — repositories and workflows

  projects list|show <slug>
  projects create <owner/name|github-url>
  projects sync <slug>                re-read workflows from the repo
  projects workflows <slug>           list discovered workflows
  projects readiness <slug> <wf>      release/tag cutover preflight
  projects disable <slug> <wf> [--enable] --yes   disable/enable a workflow
  projects archive|unarchive <slug> [--dry-run] [--yes]
  projects delete <slug> [--dry-run] [--yes]      permanently purge project + blobs
  projects clear <slug> [--older-than 30d] [--dry-run] [--yes]
  projects source upload <slug> <file> [--sha256 D]   upload a tar.gz source bundle
  projects source resolve <slug> --sha256 D           resolve a content-addressed bundle
  migrate <owner/name|github-url>     import workflows into a project
`
	case "runners":
		return `kern runners — self-hosted runner fleet

  runners list                        online/offline, drain reason, version, update target
  runners map                         fleet map pins and live job arcs
  runners geo <runner> [--auto | --lat L --lng L --city C --country C]
  runners control-geo [--auto | --lat L --lng L --city C --country C]
  runners drain <runner|--all|--label L|--outdated> --yes [--dry-run] [--force]
                        stop claiming new jobs; warns/refuses when the last eligible runner would drain
  runners undrain <runner|--all|--label L|--outdated> [--dry-run]
                        resume claiming new jobs (also clears drain reason)
  runners self-update <runner|--all|--outdated> on|off [--dry-run]
  runners rollout <runner|--all|--label L|--outdated> [--wait MIN] [--dry-run]
                        sequential drain -> update -> undrain
  runners delete <runner|--all|--label L|--offline> --yes [--dry-run]    delete a runner
`
	case "secrets", "vars":
		return `kern ` + name + ` — project configuration

  ` + name + ` list [--project S]
  ` + name + ` set [--project S] <name> [value]   value from stdin when omitted
  ` + name + ` delete [--project S] <name>
`
	case "artifacts", "cache":
		return `kern ` + name + ` — run artifacts / action cache

  artifacts list [--run ID]
  artifacts download <id> [--out FILE]
  artifacts delete <id>
  artifacts provenance <id>          in-toto/SLSA-style metadata attestation
  artifacts prune [--project S] [--older-than 30d] [--dry-run] [--yes]
  cache list
  cache delete <id>
  cache prune [--project S] [--older-than 30d] [--dry-run] [--yes]
`
	case "attest":
		return `kern attest - KERN-signed in-toto/SLSA provenance (job OIDC)

  attest create [--output FILE] --subject-path GLOB [PATH...]
                [--subject-checksums FILE]
                        Inside a KERN job with permissions: {id-token: write};
                        reads ACTIONS_ID_TOKEN_REQUEST_URL/TOKEN and signs a
                        DSSE in-toto Statement v1 bundle via the control plane
  attest verify <bundle> [--issuer URL | --jwks-url URL] [--output FILE]
                        Verify a DSSE bundle against the KERN issuer JWKS
`
	case "releases":
		return `kern releases — releases recorded from GitHub release webhooks

  releases list [--project S] [--limit N]
`
	case "invite", "invites":
		return `kern invite — contributor access bound to a GitHub account

  invite create --project S [--pr N] [--github LOGIN] [--profile viewer|contributor|maintainer]
                [--ttl 72h] [--expires 168h] [--concurrency 1]
                With --pr, --github defaults to the PR author. contributor (default)
                needs --pr and may read, rerun and cancel that PR's runs only.
  invite list --project S
  invite revoke <invite-id> --project S      also deletes the token it issued
  invite accept '<invite URL>' [--context NAME] [--no-wait]
                Approve with the invited GitHub account (device flow); the
                issued token is saved as a CLI context. Works for agents too.
                --no-wait only starts the flow and exits; the pending code is
                saved locally, so an interrupted accept resumes with the same
                code instead of starting a new one.
  invite claim '<invite URL>' [--context NAME]
                Finish a pending flow started by accept --no-wait (or left
                behind by an interrupted accept): polls until the invited
                account approves, then saves the issued token.
`
	case "token":
		return `kern token — API tokens

  token list
  token create --name NAME [--scopes read,write] [--projects SLUG] [--labels LABEL] [--days N] [--concurrency N]
  token delete <id>
`
	case "environments":
		return `kern environments — deployment protection rules

  environments list [--project S]
  environments set <name> [--protected true|false] [--approvals N]
                   [--reviewers a@b,c@d] [--wait MIN]
                   [--branches all|PATTERN,PATTERN] [--project S]
  environments delete <name> [--project S]
`
	case "deployments":
		return `kern deployments — gated job approvals

  deployments list|history [--project S] [--env E]   timeline with health/lineage
  deployments approve|reject <job-id>
  deployments promote <from-env> <to-env> [--sha S] [--run ID] [--health-url URL] [--project S]
  deployments rollback <deployment-id> [--health-url URL]
`
	case "exec":
		return `kern exec — run a workflow or one shell command on the fleet from a local tree

  exec <workflow> [--workflow W] [--workflow-file FILE] [--dir DIR]
                  [--event E] [--ref R] [--sha S] [--pull DIR]
                  [--exclude GLOB]...
  exec --run 'CMD' [options]
  exec [options] -- ./gradlew assembleDebug --stacktrace

Ad-hoc commands need no workflow YAML. kern generates a one-job workflow,
bundles the tree, triggers it, streams logs, and exits with the run conclusion.

Command options:
  --run CMD                        shell command to execute (or use -- CMD...)
  --artifact PATH                  result file/dir/glob to upload; repeat it
  --pull DIR                       download and extract run artifacts into DIR
  --runs-on a,b,c                  runner labels (default self-hosted,linux,x64)
  --input key=value                workflow_dispatch input; repeat it
  --inputs '{"key":"value"}'       inputs as a JSON object
  --serve DIR                      after CMD succeeds, statically serve DIR
  --port N                         static server port (default: random high port)
  --expose N                       expose job TCP port N as a shared preview URL
  --detach                         return after dispatch instead of streaming
  --wait                           stream even for an expose run (which normally detaches)

Workflow selection:
  <workflow> or --workflow W       registered workflow name, id, or path
  --workflow-file FILE             ad-hoc YAML file; need not exist in the repo

Source bundle:
  --dir DIR                        tree to ship (default: current directory)
  --exclude GLOB                   exclude paths; repeat for several rules
  .kernignore                      root file with git pathspec rules; * and ?
                                   cross directories, later rules win, and
                                   !pattern re-includes a path
  Git checkouts ship tracked + untracked nonignored files; other directories
  apply .gitignore as well. Uploads are content-addressed, so an unchanged
  tree is reused without another upload. Before uploading, kern refuses
  bundles over the server-advertised KERN_SOURCE_MAX_BYTES limit and prints
  the largest included paths instead of surfacing a raw edge 413.

Run control:
  --event E                        event name (default: workflow_dispatch)
  --ref R, --sha S                 git ref / commit metadata for the run
  Ctrl-C                           cancels the remote run; use --detach or
                                   runs trigger for fire-and-forget execution

Previews: --serve implies --expose at --port. The control plane must configure
KERN_PREVIEW_URL; wildcard form https://{token}.example.com is best when its
certificate covers that first-label wildcard, because root-relative web assets
then work. Preview URLs are bearer-capability
links, live only while the job runs, and can be revoked from the run
UI/API.

Project inference: inside a clone, the git remote is matched to a KERN project
when neither --project nor config project is set. Exit code follows the run
conclusion. Examples:
  kern exec -- ./gradlew assembleDebug --stacktrace
  kern exec --run 'npm ci && npm run build' --artifact dist --pull dist-local
  kern exec --run 'npm ci && npm run build' --serve dist
  kern exec --run 'npm run dev -- --host 127.0.0.1' --expose 5173
  kern exec ci --dir .
`

	case "ssh":
		return `kern ssh <job-id|run-id> [--job KEY] [-c CMD] [--tty] — live shell into a running job's container

  --tty, -t     allocate a PTY for full-screen programs (vim, top, colors);
                terminal resizes and raw mode are forwarded and restored on exit
  -c CMD        run one command in line mode (no PTY by default)
`
	case "compose":
		return `kern compose up --run <run-id> [--artifact NAME] [--file FILE] [--project-name NAME] [--dry-run] [-- COMPOSE_ARGS...]

  --run, -r ID        run whose image tarball artifact(s) were built remotely
  --artifact, -a N    artifact name/ID/glob to load (default: image tarballs)
  --file, -f FILE     compose file (default docker-compose.yml)
  --dry-run           print the docker load + docker compose plan without running
  -- ARGS...          extra arguments appended to docker compose up (e.g. -d)
`

	case "testbox":
		return `kern testbox [workflow] [--job KEY] [--dir DIR] [--env-file F] [--with-needs] — run a job locally in the docker executor; --with-needs runs the transitive needs: DAG in dependency order first
`
	case "doctor":
		return `kern doctor — check CLI config, auth and control-plane reachability
`
	case "status":
		return `kern status [--watch] — control-plane dashboard
`
	case "hooks":
		return `kern hooks install [--dry-run] [--force] — pre-push hook that runs kern lint
`
	case "lint":
		return `kern lint [dir ...] — offline compile of .github/workflows
`
	case "tests":
		return `kern tests — flaky test intelligence

  tests flakes [--project S] [--days N] [--threshold 0.2]
                        rank flaky tests over the last 14 days
`
	case "split":
		return `kern split --pattern GLOB --shards N [--root DIR]
`
	case "optimize":
		return `kern optimize [dir] — ranked CI/CD suggestions from compiled workflows + live fleet
`
	case "migrate":
		return `kern migrate <owner/name|github-url> [--project S]
`
	case "completion":
		return `kern completion <bash|zsh|fish> — print a shell completion script
`
	case "orgs":
		return `kern orgs - organizations the caller belongs to

  orgs list
  orgs create --slug S --name N
`
	case "members":
		return `kern members - org membership (admin)

  members list
  members create --email E --name N --role member|admin|owner
  members update <member-id> --role ROLE
  members delete <member-id> --yes [--dry-run]
`
	case "sessions":
		return `kern sessions - browser login sessions

  sessions list
  sessions revoke <session-id> --yes
  sessions revoke-others --yes
`
	case "audit":
		return `kern audit - org audit trail (admin)

  audit list [--limit N]
  audit export [--from RFC3339|YYYY-MM-DD] [--to ...] [--out FILE]   JSONL oldest first
`
	case "deliveries":
		return `kern deliveries - webhook and notification deliveries

  deliveries webhooks [--status S] [--event E] [--limit N]
  deliveries webhook <delivery-id>
  deliveries notifications [--limit N]
`
	case "notifications":
		return `kern notifications list - derived attention feed
`
	case "usage":
		return `kern usage [--days N] - usage totals and hosted-equivalent cost
`
	case "github-app":
		return `kern github-app - GitHub App connection

  github-app status
  github-app disconnect <app-id> --yes [--dry-run]
`
	case "previews":
		return `kern previews - shared live-preview URLs

  previews create <job-id> --port N [--json]    capability URL shown once
  previews list <job-id>
  previews revoke <preview-id> --yes [--dry-run]
`
	case "steps":
		return `kern steps - single step views

  steps summary <step-id>             Markdown summary for one step
`
	case "metrics":
		return `kern metrics - raw Prometheus text exposition (auth read)
`

	case "whoami":
		return `kern whoami — print the authenticated user for the active context
`
	case "diagnose":
		return `kern diagnose <run-id> [--tail N] [--job K] [-i|--interactive] — pasteable failure bundle for a run
`
	case "init":
		return `kern init [--slug S] [--name N] [--branch B] [--no-sync] — register and sync the current repo as a KERN project
`
	case "top":
		return `kern top [--interval D] — live runner and active-job dashboard (default interval: 2s)
`
	case "upgrade":
		return `kern upgrade [--check] - download and install the latest kern CLI release from GitHub
  --check   query the active server's /instance/update instead of installing
`
	case "version", "--version", "-v":
		return `kern version — print the kern CLI version (` + "`kern version --json`" + ` for structured output)
`
	}
	return usage
}

// cli carries global options resolved from flags, env and the config file.
type cli struct {
	cfg     configFile
	context string
	server  string
	token   string
	project string
	json    bool
	errOut  io.Writer
}

func (c *cli) errWriter() io.Writer {
	if c != nil && c.errOut != nil {
		return c.errOut
	}
	return os.Stderr
}

func (c *cli) emitError(code int, msg string) {
	if msg == "" {
		return
	}
	if c != nil && c.json {
		_ = json.NewEncoder(c.errWriter()).Encode(map[string]any{
			"error": msg,
			"code":  code,
		})
		return
	}
	fmt.Fprintln(c.errWriter(), "kern:", msg)
}

// extractGlobals pulls global flags out of argv wherever they appear and
// returns the remaining args.
func extractGlobals(args []string, c *cli) []string {
	var rest []string
	takesValue := map[string]func(string){
		"server":  func(v string) { c.server = v },
		"url":     func(v string) { c.server = v },
		"context": func(v string) { c.context = v },
		"project": func(v string) { c.project = v },
	}
	shortValue := map[string]string{
		"-u": "url",
		"-c": "context",
		"-p": "project",
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			// Everything after -- belongs to the subcommand (remote flags,
			// curl payloads, positional args) — never consume it as globals.
			rest = append(rest, args[i:]...)
			break
		}
		if a == "--json" || a == "-j" {
			c.json = true
			continue
		}
		if a == "--token" || strings.HasPrefix(a, "--token=") {
			c.emitError(2, "tokens are never accepted as a CLI argument - set KERN_TOKEN, use `kern auth login`, or pipe the token to `kern auth login --with-token`")
			os.Exit(2)
		}
		if longKey, ok := shortValue[a]; ok {
			// Keep -c untouched for `kern ssh -c CMD`!
			if a == "-c" && len(rest) > 0 && rest[0] == "ssh" {
				rest = append(rest, a)
				continue
			}
			if i+1 >= len(args) {
				c.emitError(2, fmt.Sprintf("%s requires a value", a))
				os.Exit(2)
			}
			i++
			takesValue[longKey](args[i])
			continue
		}
		key, val, hasVal := strings.Cut(strings.TrimPrefix(a, "--"), "=")
		if !strings.HasPrefix(a, "--") {
			rest = append(rest, a)
			continue
		}
		set, ok := takesValue[key]
		if !ok {
			rest = append(rest, a)
			continue
		}
		if hasVal {
			set(val)
			continue
		}
		if i+1 >= len(args) {
			c.emitError(2, fmt.Sprintf("--%s requires a value", key))
			os.Exit(2)
		}
		i++
		set(args[i])
	}
	return rest
}

func main() {
	c := &cli{cfg: loadConfig()}
	args := extractGlobals(os.Args[1:], c)
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Print(usage)
		return
	}
	code := dispatch(c, args)
	os.Exit(code)
}

// dispatch routes the command name to its handler. Handlers return an exit code.
func dispatch(c *cli, args []string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	name, rest := args[0], args[1:]
	// `kern <cmd> ... --help` prints the command's usage instead of dying in
	// flag parsing with "unknown flag" — the discoverability papercut from
	// #179. Checked before dispatch so every subcommand inherits it.
	for _, a := range rest {
		if a == "--" {
			break
		}
		if a == "--help" || a == "-h" {
			fmt.Print(commandUsage(name))
			return 0
		}
	}
	var err error
	switch name {
	case "mcp":
		mctx, mstop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer mstop()
		err = c.cmdMCP(mctx, rest)
	case "version", "--version", "-v":
		c.orJSON(map[string]any{"version": version.Version}, func() {
			fmt.Println("kern " + version.Version)
		})
	case "install":
		ictx, istop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer istop()
		err = c.cmdInstall(ictx, rest)
	case "auth":
		actx, astop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer astop()
		err = c.cmdAuth(actx, rest)
	case "context", "ctx":
		err = c.cmdContext(rest)
	case "open", "web":
		err = c.cmdOpen(rest)
	case "status":
		// --watch refreshes until Ctrl-C; give status its own signal context
		// instead of the default request budget.
		sctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		err = c.cmdStatus(sctx, rest)
	case "login":
		lctx, lstop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer lstop()
		err = c.cmdLogin(lctx, rest)
	case "logout":
		err = c.cmdLogout(ctx, rest)
	case "whoami":
		err = c.cmdWhoami(ctx)
	case "invite", "invites":
		err = c.cmdInvite(ctx, rest)
	case "token":
		err = c.cmdToken(ctx, rest)
	case "config":
		err = c.cmdConfig(rest)
	case "projects":
		pctx, pstop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer pstop()
		err = c.cmdProjects(pctx, rest)
	case "runs", "logs":
		// wait/logs -f can run for the full --timeout/--follow budget.
		rctx, rstop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer rstop()
		if name == "logs" {
			err = c.cmdRuns(rctx, append([]string{"logs"}, rest...))
		} else {
			err = c.cmdRuns(rctx, rest)
		}
	case "queue":
		err = c.cmdQueue(ctx, rest)
	case "system":
		sctx, sstop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer sstop()
		err = c.cmdSystem(sctx, rest)
	case "diagnose":
		err = c.cmdDiagnose(ctx, rest)
	case "doctor":
		err = c.cmdDoctor(ctx, rest)
	case "migrate":
		err = c.cmdMigrate(ctx, rest)
	case "runners":
		err = c.cmdRunners(ctx, rest)
	case "artifacts":
		// downloads can be large; outlive the default request budget.
		actx, astop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer astop()
		err = c.cmdArtifacts(actx, rest)
	case "attest":
		err = c.cmdAttest(ctx, rest)
	case "cache":
		err = c.cmdCache(ctx, rest)
	case "secrets":
		err = c.cmdSecrets(ctx, rest)
	case "vars":
		err = c.cmdVars(ctx, rest)
	case "environments":
		err = c.cmdEnvironments(ctx, rest)
	case "deployments":
		err = c.cmdDeployments(ctx, rest)
	case "releases":
		err = c.cmdReleases(ctx, rest)
	case "settings":
		err = c.cmdSettings(ctx, rest)
	case "exec":
		// Runs can take far longer than the default request budget; give exec
		// its own context bounded only by Ctrl-C. SIGTERM too: agent tool
		// timeouts and `timeout(1)` send it, and ignoring it orphaned the
		// remote run on the fleet.
		ectx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		err = c.cmdExec(ectx, rest)
	case "ssh":
		// Same long-session budget as exec — a shell into a live job can
		// outlast any request timeout.
		sctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		err = c.cmdSSH(sctx, rest)
	case "compose":
		// compose up can run in the foreground indefinitely; same Ctrl-C budget.
		cctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		err = c.cmdCompose(cctx, rest)
	case "testbox":
		// Local job execution needs no auth; same Ctrl-C budget as exec.
		tctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		err = c.cmdTestbox(tctx, rest)
	case "tests":
		err = c.cmdTests(ctx, rest)
	case "split":
		err = c.cmdSplit(rest)
	case "optimize":
		err = c.cmdOptimize(rest)
	case "lint":
		err = c.cmdLint(rest)
	case "hooks":
		err = c.cmdHooks(rest)
	case "completion":
		err = c.cmdCompletion(rest)
	case "orgs":
		err = c.cmdOrgs(ctx, rest)
	case "members":
		err = c.cmdMembers(ctx, rest)
	case "sessions":
		err = c.cmdSessions(ctx, rest)
	case "audit":
		aictx, aistop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer aistop()
		err = c.cmdAudit(aictx, rest)
	case "deliveries":
		err = c.cmdDeliveries(ctx, rest)
	case "notifications":
		err = c.cmdNotifications(ctx, rest)
	case "usage":
		err = c.cmdUsage(ctx, rest)
	case "github-app":
		err = c.cmdGithubApp(ctx, rest)
	case "previews":
		err = c.cmdPreviews(ctx, rest)
	case "steps":
		err = c.cmdSteps(ctx, rest)
	case "metrics":
		err = c.cmdMetrics(ctx, rest)
	case "init":
		err = c.cmdInit(ctx, rest)
	case "top":
		err = c.cmdTop(ctx, rest)
	case "upgrade":
		uctx, ustop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer ustop()
		err = c.cmdUpgrade(uctx, rest)
	default:
		if hint := suggestCommand(name, topLevelCommands); hint != "" {
			err = fmt.Errorf("unknown command %q — did you mean %q? (see `kern help`)", name, hint)
		} else {
			err = fmt.Errorf("unknown command %q — see `kern help`", name)
		}
	}
	if err != nil {
		var ec exitCodeError
		code := 1
		msg := err.Error()
		if errors.As(err, &ec) {
			code = ec.code
			msg = ec.msg
		}
		c.emitError(code, msg)
		return code
	}
	return 0
}

// exitCodeError carries a process exit code up to dispatch so deferred cleanup
// runs instead of being bypassed by os.Exit.
type exitCodeError struct {
	code int
	msg  string
}

func (e exitCodeError) Error() string { return e.msg }

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "kern: "+format+"\n", args...)
	os.Exit(2)
}
