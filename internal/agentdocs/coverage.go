package agentdocs

// Coverage is the decision record for every API operation in openapi.yaml.
// Each row names the CLI command, the canonical MCP tool, or an explicit
// "excluded:" reason. TestCoverageDecisionsComplete fails when an operation is
// missing (or a stale row names an operation no longer in openapi.yaml).
type Coverage struct {
	CLI  string
	MCP  string
	Note string
}

// CLI-only rows explain why MCP is not offered; excluded rows start with
// "excluded:".
func cliOnly(command, why string) Coverage { return Coverage{CLI: command, Note: why} }
func excluded(reason string) Coverage      { return Coverage{Note: "excluded: " + reason} }
func both(cli, mcp string) Coverage        { return Coverage{CLI: cli, MCP: mcp} }
func mcpOnly(mcp, note string) Coverage    { return Coverage{MCP: mcp, Note: note} }

var coverage = map[string]Coverage{
	// Instance, health, discovery
	"GET /meta":                             both("kern status", "doctor"),
	"GET /healthz":                          both("kern doctor", "doctor"),
	"GET /readyz":                           both("kern doctor", "doctor"),
	"GET /.well-known/openid-configuration": excluded("job OIDC issuer discovery document for cloud workloads; configured on the API host"),
	"GET /.well-known/jwks.json":            excluded("job OIDC issuer JWKS document for cloud workloads; configured on the API host"),
	"GET /overview":                         both("kern status", "doctor"),
	"GET /usage":                            both("kern usage", "get_usage"),
	"GET /notifications":                    both("kern notifications list", "list_webhooks"),
	"GET /notifications/deliveries":         both("kern deliveries notifications", "list_webhooks"),
	"GET /metrics":                          cliOnly("kern metrics", "Prometheus text scrape endpoint; MCP uses doctor for the health bundle"),
	"GET /events/stream":                    excluded("browser-only SSE event stream"),
	"GET /instance/update":                  cliOnly("kern upgrade --check", "local CLI version check; upgrade replaces the local binary"),
	"GET /instance/map":                     both("kern runners map", "manage_runners"),
	"PATCH /instance/geo":                   both("kern runners control-geo", "manage_runners"),

	// Authentication, sessions and tokens
	"POST /auth/login":                  {CLI: "kern auth login", Note: "excluded: login/session plumbing (browser device login; not an MCP tool)"},
	"GET /auth/oidc/login":              excluded("OIDC SSO browser redirect login plumbing"),
	"GET /auth/oidc/callback":           excluded("OIDC SSO browser redirect login plumbing"),
	"POST /auth/token":                  {CLI: "kern auth login --email EMAIL --password-stdin", Note: "excluded: login/session plumbing (CLI email/password credential exchange for scripts; reads the password from stdin, never argv; not an MCP tool)"},
	"POST /auth/cli/start":              {CLI: "kern auth login", Note: "excluded: login/session plumbing (CLI browser device authorization; not an MCP tool)"},
	"POST /auth/cli/poll":               {CLI: "kern auth login", Note: "excluded: login/session plumbing (CLI browser device authorization poll; not an MCP tool)"},
	"GET /auth/cli/lookup":              excluded("browser CLI authorization approval page lookup (login plumbing)"),
	"POST /auth/cli/approve":            excluded("browser CLI authorization approval (login plumbing)"),
	"POST /auth/logout":                 {CLI: "kern auth logout", Note: "excluded: session plumbing (CLI logout revokes the local credential/profile; not an MCP tool)"},
	"GET /auth/me":                      both("kern auth status", "whoami"),
	"PUT /auth/me/prefs":                excluded("console appearance preference storage synced by the browser shell"),
	"POST /auth/switch-org":             excluded("browser session org switching; API tokens are scoped to one organization"),
	"GET /orgs":                         both("kern orgs list", "manage_org"),
	"POST /orgs":                        both("kern orgs create", "manage_org"),
	"GET /auth/tokens":                  {CLI: "kern token list", MCP: "manage_tokens", Note: "a grant-restricted API token lists only itself"},
	"POST /auth/tokens":                 {CLI: "kern token create", MCP: "manage_tokens", Note: "child scopes, projects, labels and concurrency cap cannot exceed the caller's grant; PR-scoped tokens cannot mint"},
	"DELETE /auth/tokens/{id}":          {CLI: "kern token delete", MCP: "manage_tokens", Note: "a grant-restricted API token can revoke only itself"},
	"GET /auth/sessions":                {CLI: "kern sessions list", MCP: "manage_tokens", Note: "browser user sessions; restricted API tokens cannot list sessions"},
	"DELETE /auth/sessions/{id}":        {CLI: "kern sessions revoke", MCP: "manage_tokens", Note: "browser user sessions; restricted API tokens cannot revoke sessions"},
	"POST /auth/sessions/revoke-others": {CLI: "kern sessions revoke-others", MCP: "manage_tokens", Note: "browser user sessions; restricted API tokens cannot manage sessions"},

	// Projects
	"GET /projects":                                            both("kern projects list", "find_projects"),
	"POST /projects":                                           both("kern projects create", "manage_project"),
	"GET /projects/{project}":                                  both("kern projects show", "get_project"),
	"POST /projects/{project}/sync":                            both("kern projects sync", "manage_project"),
	"PUT /projects/{project}/source":                           both("kern projects source upload", "manage_project"),
	"GET /projects/{project}/source/resolve":                   both("kern projects source resolve", "manage_project"),
	"PATCH /projects/{project}":                                both("kern projects archive", "manage_project"),
	"DELETE /projects/{project}":                               both("kern projects delete", "manage_project"),
	"GET /projects/{project}/delete-impact":                    both("kern projects delete --dry-run", "manage_project"),
	"POST /projects/{project}/clear":                           both("kern projects clear", "manage_project"),
	"GET /projects/{project}/icon":                             excluded("binary project icon asset served to the console"),
	"GET /projects/{project}/icons":                            excluded("project icon candidate assets served to the console"),
	"GET /projects/{project}/workflows":                        both("kern projects workflows", "get_project"),
	"GET /projects/{project}/workflows/{workflowID}/readiness": both("kern projects readiness", "get_project"),
	"POST /projects/{project}/workflows/{workflowID}/runs":     both("kern runs trigger", "start_run"),
	"POST /projects/{project}/runs":                            both("kern runs trigger --workflow-path", "start_run"),
	"PATCH /projects/{project}/workflows/{workflowID}":         both("kern projects disable", "manage_project"),
	"GET /projects/{project}/environments":                     both("kern environments list", "manage_deployments"),
	"PUT /projects/{project}/environments/{name}":              both("kern environments set", "manage_deployments"),
	"DELETE /projects/{project}/environments/{name}":           both("kern environments delete", "manage_deployments"),
	"POST /projects/{project}/environments/{name}/promote":     both("kern deployments promote", "manage_deployments"),
	"GET /projects/{project}/settings":                         both("kern settings get --project", "get_project"),
	"PUT /projects/{project}/settings":                         both("kern settings set --project", "manage_settings"),
	"GET /projects/{project}/invites":                          both("kern invite list", "manage_invites"),
	"POST /projects/{project}/invites":                         both("kern invite create", "manage_invites"),
	"DELETE /projects/{project}/invites/{id}":                  both("kern invite revoke", "manage_invites"),
	"POST /invites/{id}/start":                                 {CLI: "kern invite accept", Note: "excluded: GitHub device-flow authorization (interactive human approval)"},
	"POST /invites/{id}/claim":                                 {CLI: "kern invite claim", Note: "excluded: GitHub device-flow authorization claim (interactive human approval)"},
	"GET /invite/{id}":                                         excluded("browser invite claim page"),
	"GET /projects/{project}/releases":                         both("kern releases list --project", "find_projects"),
	"GET /projects/{project}/flakes":                           both("kern tests flakes", "analyze_project"),

	// Runs, jobs, steps and logs
	"GET /runs":                         both("kern runs list", "find_runs"),
	"GET /runs/jobs":                    both("kern runs jobs", "find_runs"),
	"GET /runs/day-counts":              both("kern runs counts", "find_runs"),
	"GET /jobs":                         both("kern runs queued", "find_runs"),
	"GET /runs/{id}":                    both("kern runs show", "get_run"),
	"GET /runs/{id}/diagnose":           both("kern diagnose", "diagnose_run"),
	"GET /runs/{id}/tests":              both("kern runs tests", "get_run"),
	"GET /runs/{id}/stream":             excluded("browser-only SSE run stream"),
	"POST /runs/{id}/cancel":            both("kern runs cancel", "control_run"),
	"POST /runs/{id}/approve":           both("kern runs approve", "control_run"),
	"POST /runs/{id}/rerun":             both("kern runs rerun", "control_run"),
	"POST /runs/clear-cancelled":        both("kern runs clear-cancelled", "control_run"),
	"POST /runs/prune":                  both("kern runs prune", "control_run"),
	"POST /runs/clear":                  both("kern runs clear", "control_run"),
	"POST /runs/cancel-bulk":            both("kern runs cancel-stale", "control_run"),
	"DELETE /runs/{id}":                 both("kern runs delete", "control_run"),
	"GET /queue/summary":                both("kern queue summary", "manage_system"),
	"POST /queue/cleanup":               both("kern queue cleanup", "manage_system"),
	"GET /steps/{stepID}/logs":          both("kern runs logs", "get_log"),
	"GET /steps/{stepID}/summary":       both("kern steps summary", "get_log"),
	"GET /steps/{stepID}/logs/stream":   excluded("browser-only SSE step-log stream (CLI follows via paged logs)"),
	"GET /logs/search":                  both("kern runs logs --search", "search_logs"),
	"GET /public/runs/{id}":             excluded("unauthenticated public run page for browser/CI links"),
	"POST /jobs/{id}/remediate":         both("kern runs remediate", "control_run"),
	"POST /jobs/{id}/remediate-dismiss": both("kern runs remediate --dismiss", "control_run"),
	"POST /jobs/{id}/previews":          both("kern previews create", "manage_preview"),
	"GET /jobs/{id}/previews":           both("kern previews list", "manage_preview"),
	"DELETE /previews/{id}":             both("kern previews revoke", "manage_preview"),

	// Runners and fleet
	"GET /runners":                   both("kern runners list", "manage_runners"),
	"POST /runners":                  cliOnly("kern runners jit", "one-time JIT runner credential issuance stays in the CLI"),
	"POST /enroll-tokens":            cliOnly("kern runners enroll", "one-time runner enrollment credential issuance stays in the CLI"),
	"POST /runners/{id}/drain":       both("kern runners drain", "manage_runners"),
	"PATCH /runners/{id}/geo":        both("kern runners geo", "manage_runners"),
	"PATCH /runners/{id}":            both("kern runners env", "manage_runners"),
	"DELETE /runners/{id}":           both("kern runners delete", "manage_runners"),
	"POST /runners/{id}/auto-update": both("kern runners self-update", "manage_runners"),

	// Secrets, vars, artifacts, cache, releases
	"GET /secrets":                   both("kern secrets list", "manage_secrets"),
	"PUT /secrets/{name}":            both("kern secrets set", "manage_secrets"),
	"DELETE /secrets/{name}":         both("kern secrets delete", "manage_secrets"),
	"GET /vars":                      both("kern vars list", "manage_secrets"),
	"PUT /vars/{name}":               both("kern vars set", "manage_secrets"),
	"DELETE /vars/{name}":            both("kern vars delete", "manage_secrets"),
	"GET /artifacts":                 both("kern artifacts list", "manage_artifacts"),
	"POST /artifacts/prune":          both("kern artifacts prune", "manage_artifacts"),
	"GET /artifacts/{id}/download":   cliOnly("kern artifacts download", "binary artifact download stream stays in the CLI/HTTP download route"),
	"DELETE /artifacts/{id}":         both("kern artifacts delete", "manage_artifacts"),
	"GET /artifacts/{id}/provenance": both("kern artifacts provenance", "manage_artifacts"),
	"GET /cache":                     both("kern cache list", "manage_artifacts"),
	"POST /cache/prune":              both("kern cache prune", "manage_artifacts"),
	"DELETE /cache/{id}":             both("kern cache delete", "manage_artifacts"),
	"GET /releases":                  both("kern releases list", "find_projects"),
	"GET /system/diagnostics":        both("kern system diagnostics", "manage_system"),
	"POST /system/maintenance":       both("kern system maintenance", "manage_system"),
	"POST /system/rekey":             both("kern system rekey", "manage_system"),

	// Webhooks, deployments, environments, settings, audit, members
	"GET /webhooks/deliveries":        both("kern deliveries webhooks", "list_webhooks"),
	"GET /webhooks/deliveries/{id}":   both("kern deliveries webhook", "list_webhooks"),
	"POST /webhooks/github":           excluded("webhook receiver (signed GitHub event ingress)"),
	"GET /deployments":                both("kern deployments list", "manage_deployments"),
	"POST /deployments/{id}/rollback": both("kern deployments rollback", "manage_deployments"),
	"POST /jobs/{id}/approve":         both("kern deployments approve", "manage_deployments"),
	"POST /jobs/{id}/reject":          both("kern deployments reject", "manage_deployments"),
	"GET /members":                    both("kern members list", "manage_org"),
	"POST /members":                   both("kern members create", "manage_org"),
	"PATCH /members/{id}":             both("kern members update", "manage_org"),
	"DELETE /members/{id}":            both("kern members delete", "manage_org"),
	"GET /settings":                   both("kern settings get", "manage_settings"),
	"GET /settings/schema":            both("kern settings schema", "manage_settings"),
	"GET /settings/runtime":           both("kern settings list --scope runtime", "manage_settings"),
	"PATCH /settings/runtime":         both("kern settings set --scope runtime", "manage_settings"),
	"DELETE /settings/runtime/{key}":  both("kern settings unset --scope runtime", "manage_settings"),
	"POST /settings/runtime/sync":     both("kern settings sync", "manage_settings"),
	"PUT /settings":                   both("kern settings set", "manage_settings"),
	"GET /audit":                      both("kern audit list", "list_audit"),
	"GET /audit/export":               both("kern audit export", "list_audit"),
	"GET /github-app/manifest":        excluded("browser GitHub App manifest installer flow"),
	"GET /github-app/callback":        excluded("browser GitHub App manifest OAuth callback"),
	"GET /github-app/status":          both("kern github-app status", "manage_org"),
	"DELETE /github-app/{id}":         both("kern github-app disconnect", "manage_org"),

	// MCP transport endpoints: the server itself covers them.
	"POST /mcp":   {CLI: "kern mcp serve", MCP: "(MCP server transport)", Note: "MCP protocol endpoint; its tools cover the operations above"},
	"GET /mcp":    {CLI: "kern mcp serve", MCP: "(MCP server transport)", Note: "streamable-HTTP MCP notification stream"},
	"DELETE /mcp": {CLI: "kern mcp serve", MCP: "(MCP server transport)", Note: "streamable-HTTP MCP session close"},

	// Job exec subsystem
	"POST /jobs/{id}/exec":   both("kern ssh", "exec_job"),
	"GET /exec/{id}":         both("kern ssh", "exec_job"),
	"DELETE /exec/{id}":      both("kern ssh", "exec_job"),
	"POST /exec/{id}/stdin":  {CLI: "kern ssh", Note: "excluded: interactive exec stdin stream (CLI ssh)"},
	"POST /exec/{id}/resize": {CLI: "kern ssh", Note: "excluded: interactive exec terminal resize (CLI ssh)"},

	// Geo helper
	"GET /geo/reverse": excluded("console map reverse-geocoding helper"),
}

// runnerProtocolExcluded lists the runner/agent protocol endpoints that are
// deliberately not human/agent-control CLI or MCP operations.
var runnerProtocolExcluded = map[string]string{
	"POST /runners/register":                                                   "runner/agent protocol: registration",
	"GET /update/plan":                                                         "runner/agent protocol: update plan",
	"POST /update/status":                                                      "runner/agent protocol: update status",
	"POST /runners/heartbeat":                                                  "runner/agent protocol: heartbeat",
	"POST /runners/update-status":                                              "runner/agent protocol: update status",
	"POST /runners/claim":                                                      "runner/agent protocol: job claim long-poll",
	"POST /runners/jobs/{jobID}/heartbeat":                                     "runner/agent protocol: lease heartbeat",
	"GET /runners/jobs/{jobID}/cancel-check":                                   "runner/agent protocol: cancel check",
	"GET /runners/jobs/{jobID}/oidc-token":                                     "runner/agent protocol: job OIDC token issuance",
	"POST /runners/jobs/{jobID}/attestations":                                  "runner/agent protocol: job signed provenance issuance",
	"GET /runners/jobs/{jobID}/previews/{previewID}/tunnel":                    "runner/agent protocol: preview tunnel",
	"GET /runners/jobs/{jobID}/secrets":                                        "runner/agent protocol: secret delivery",
	"GET /runners/jobs/{jobID}/source":                                         "runner/agent protocol: source bundle delivery",
	"POST /runners/jobs/{jobID}/steps/{n}/start":                               "runner/agent protocol: step start",
	"POST /runners/jobs/{jobID}/steps/{n}/logs":                                "runner/agent protocol: step log upload",
	"POST /runners/jobs/{jobID}/steps/{n}/finish":                              "runner/agent protocol: step finish",
	"PUT /runners/jobs/{jobID}/steps/{n}/summary":                              "runner/agent protocol: step summary upload",
	"POST /runners/jobs/{jobID}/finish":                                        "runner/agent protocol: job finish",
	"POST /runners/jobs/{jobID}/tests":                                         "runner/agent protocol: test result ingest",
	"GET /runners/jobs/{jobID}/artifacts":                                      "runner/agent protocol: artifact list",
	"PUT /runners/jobs/{jobID}/artifacts/{name}":                               "runner/agent protocol: artifact upload",
	"GET /runners/jobs/{jobID}/artifacts/{name}":                               "runner/agent protocol: artifact download",
	"GET /runners/jobs/{jobID}/cache/restore":                                  "runner/agent protocol: cache restore",
	"PUT /runners/jobs/{jobID}/cache/{key}":                                    "runner/agent protocol: cache save",
	"POST /runners/jobs/{jobID}/cache/{key}/prepare":                           "runner/agent protocol: presigned cache upload prepare",
	"POST /runners/jobs/{jobID}/cache/{key}/commit":                            "runner/agent protocol: presigned cache upload commit",
	"POST /runners/exec/{execID}/start":                                        "runner/agent protocol: exec session start",
	"POST /runners/exec/{execID}/output":                                       "runner/agent protocol: exec session output",
	"GET /runners/exec/{execID}/stdin":                                         "runner/agent protocol: exec session stdin feed",
	"POST /runners/exec/{execID}/finish":                                       "runner/agent protocol: exec session finish",
	"GET /runners/jobs/{jobID}/ghcache/_apis/artifactcache/cache":              "runner/agent protocol: GitHub cache-service v1 lookup",
	"GET /runners/jobs/{jobID}/ghcache/_apis/artifactcache/caches":             "runner/agent protocol: GitHub cache-service v1 list",
	"POST /runners/jobs/{jobID}/ghcache/_apis/artifactcache/caches":            "runner/agent protocol: GitHub cache-service v1 reserve",
	"PATCH /runners/jobs/{jobID}/ghcache/_apis/artifactcache/caches/{cacheID}": "runner/agent protocol: GitHub cache-service v1 upload",
	"POST /runners/jobs/{jobID}/ghcache/_apis/artifactcache/caches/{cacheID}":  "runner/agent protocol: GitHub cache-service v1 commit",
	"GET /cache-dl/{token}":                                                    "runner/agent protocol: HMAC-signed cache archive download",
	"HEAD /runners/jobs/{jobID}/cas/{namespace}/{digest}":                      "runner/agent protocol: built-in CAS existence probe",
	"GET /runners/jobs/{jobID}/cas/{namespace}/{digest}":                       "runner/agent protocol: built-in CAS download",
	"PUT /runners/jobs/{jobID}/cas/{namespace}/{digest}":                       "runner/agent protocol: built-in CAS upload",
}

func init() {
	for op, reason := range runnerProtocolExcluded {
		coverage[op] = excluded(reason)
	}
}

// CoverageMap returns all operation decisions (including exclusions).
func CoverageMap() map[string]Coverage {
	out := make(map[string]Coverage, len(coverage))
	for k, v := range coverage {
		out[k] = v
	}
	return out
}
