// Package agentdocs is the single source of truth for the agent-facing
// surface: the canonical task-shaped MCP tool catalog, the legacy kern_*
// aliases kept for one release, and the API operation coverage map.
//
// A test in this package fails the build when openapi.yaml gains an operation
// without a CLI command, an MCP tool, or an explicit design exclusion, and
// when the generated docs under docs/ drift from this file.
package agentdocs

// Tool describes one canonical MCP tool. Canonical names are short and
// task-shaped; the legacy kern_* names in Aliases route to the same handler
// for one release.
type Tool struct {
	Name        string
	Title       string
	Category    string
	Description string
	ReadOnly    bool
	Destructive bool
	Idempotent  bool
	InputSchema map[string]any
	Aliases     []string
}

func prop(typ, desc string) map[string]any {
	return map[string]any{"type": typ, "description": desc}
}

func enumProp(desc string, values ...string) map[string]any {
	return map[string]any{
		"type": "string", "description": desc, "enum": values,
	}
}

func strProp(desc string) map[string]any  { return prop("string", desc) }
func intProp(desc string) map[string]any  { return prop("integer", desc) }
func boolProp(desc string) map[string]any { return prop("boolean", desc) }

func withDefault(m map[string]any, def any) map[string]any {
	m["default"] = def
	return m
}

func withExample(m map[string]any, ex any) map[string]any {
	m["examples"] = []any{ex}
	return m
}

func arrayProp(desc string, item map[string]any) map[string]any {
	return map[string]any{"type": "array", "description": desc, "items": item}
}

func schema(required []string, props map[string]map[string]any) map[string]any {
	p := make(map[string]any, len(props))
	for k, v := range props {
		p[k] = v
	}
	out := map[string]any{"type": "object", "properties": p}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

// Tools returns the canonical tool list in stable order. Every tool works
// through the same API auth, scope, org-isolation and audit path as the REST
// routes it mirrors.
func Tools() []Tool {
	stringList := arrayProp("list of strings", strProp("item"))
	confirm := withDefault(boolProp("explicit confirmation for a risky write; without true the call returns a preview and changes nothing"), false)
	return []Tool{
		{
			Name: "doctor", Title: "Deployment health and triage", Category: "health",
			Description: "Report control-plane health (db reachability, queue depth, runner fleet, recent failure rate, update availability). Start here when something looks broken. Read-only.",
			ReadOnly:    true, Idempotent: true,
			InputSchema: schema(nil, map[string]map[string]any{
				"project": strProp("optional project slug to scope the failure-rate summary"),
			}),
			Aliases: []string{"kern_doctor"},
		},
		{
			Name: "whoami", Title: "Current identity and token grant", Category: "auth",
			Description: "Show the authenticated user, active org, role, and (for API tokens) scopes, project/label grants and PR restriction. Read-only.",
			ReadOnly:    true, Idempotent: true,
			InputSchema: schema(nil, map[string]map[string]any{}),
		},
		{
			Name: "find_projects", Title: "Find projects or releases", Category: "projects",
			Description: "Search/list the org's CI projects with source, default branch and counts, or list the release ledger across projects. One search tool for the projects area. Read-only, paginated.",
			ReadOnly:    true, Idempotent: true,
			InputSchema: schema(nil, map[string]map[string]any{
				"view":    withDefault(enumProp("what to list", "projects", "releases"), "projects"),
				"query":   strProp("case-insensitive substring matched against slug, name and repo"),
				"project": strProp("project slug filter (with view=releases)"),
				"limit":   withDefault(intProp("max rows, 1-200, default 50"), 50),
				"offset":  withDefault(intProp("rows to skip for pagination, default 0"), 0),
			}),
			Aliases: []string{"kern_list_projects"},
		},
		{
			Name: "get_project", Title: "Get project detail", Category: "projects",
			Description: "Get one project plus the requested view: workflows inventory, settings, flaky tests, release readiness for a workflow, environments, or release ledger. Read-only.",
			ReadOnly:    true, Idempotent: true,
			InputSchema: schema([]string{"project"}, map[string]map[string]any{
				"project":  withExample(strProp("project slug"), "myrepo"),
				"view":     withDefault(enumProp("detail to return", "summary", "workflows", "settings", "flakes", "readiness", "environments", "releases"), "summary"),
				"workflow": strProp("workflow id, path or name; required when view=readiness"),
			}),
			Aliases: []string{"kern_get_project"},
		},
		{
			Name: "manage_project", Title: "Create, archive, clear or delete a project", Category: "projects",
			Description: "Change project state: create (admin), sync workflows from the repo, disable/enable a workflow, upload or resolve a source bundle for offload, archive/unarchive, clear terminal runs/cache, or permanently delete the project with its cascade (admin, confirm=true). Delete/clear/archive are previewed until confirm=true and are not available to restricted tokens. Use manage_settings for project policy.",
			ReadOnly:    false, Idempotent: false,
			InputSchema: schema([]string{"action"}, map[string]map[string]any{
				"action":             enumProp("operation", "create", "sync", "set_workflow", "upload_source", "resolve_source", "archive", "unarchive", "clear", "delete"),
				"project":            strProp("project slug (required for every action except create)"),
				"slug":               strProp("new project slug (action=create)"),
				"name":               strProp("display name (action=create)"),
				"repo_url":           strProp("repository URL (action=create)"),
				"repo_full_name":     strProp("owner/name binding for webhooks (action=create)"),
				"local_path":         strProp("local checkout path (action=create)"),
				"default_branch":     withDefault(strProp("default branch (action=create)"), "main"),
				"workflow":           strProp("workflow id, path or name (action=set_workflow)"),
				"disabled":           boolProp("true disables the workflow, false enables it (action=set_workflow)"),
				"content_base64":     strProp("tar.gz source bundle, base64 encoded (action=upload_source, max 8 MiB decoded)"),
				"sha256":             strProp("optional content digest; upload becomes content-addressed and resolve looks it up"),
				"older_than_seconds": intProp("age cutoff for action=clear; 0 clears all terminal runs and cache"),
				"confirm":            confirm,
			}),
			Aliases: []string{"kern_sync_project"},
		},
		{
			Name: "manage_settings", Title: "Read or update policy or runtime settings", Category: "settings",
			Description: "Read or update org policy (action=get/set), project policy (get_project/set_project), or instance-wide runtime settings from the typed registry (list_runtime, set_runtime, unset_runtime, sync_env, schema). Runtime settings are admin-only: they are persisted, sealed when secret, applied live when hot, and projected into the managed env file. set_runtime is a plain write; unset_runtime and sync_env return a preview until confirm=true. Secret values are write-only and never returned.",
			ReadOnly:    false, Idempotent: true,
			InputSchema: schema([]string{"action"}, map[string]map[string]any{
				"action":   enumProp("operation", "get", "set", "get_project", "set_project", "list_runtime", "set_runtime", "unset_runtime", "sync_env", "schema"),
				"project":  strProp("project slug for project settings"),
				"settings": map[string]any{"type": "object", "description": "setting keys and values to write (action=set, set_project, set_runtime); see docs/mcp.md"},
				"key":      strProp("runtime setting key (action=set_runtime, unset_runtime); see action=schema for keys"),
				"value":    strProp("runtime setting value (action=set_runtime); secrets are write-only"),
				"dry_run":  boolProp("preview the resolved change without persisting (action=set_runtime)"),
				"confirm":  confirm,
			}),
			Aliases: []string{"kern_get_settings", "kern_set_settings", "kern_unset_setting", "kern_sync_settings_env"},
		},
		{
			Name: "find_runs", Title: "Find runs, jobs or day counts", Category: "runs",
			Description: "Search workflow runs (filter by project/status/classification/ref/PR/workflow), queue jobs, the run/job index, or per-day run counts. One search tool for the runs area. Read-only, paginated.",
			ReadOnly:    true, Idempotent: true,
			InputSchema: schema(nil, map[string]map[string]any{
				"view":           withDefault(enumProp("what to list", "runs", "jobs", "queued", "day_counts"), "runs"),
				"project":        strProp("project slug filter"),
				"status":         enumProp("run status filter", "queued", "in_progress", "completed", "cancelled"),
				"classification": strProp("failure classification filter, e.g. missing_binary"),
				"ref":            strProp("git ref filter"),
				"workflow":       strProp("workflow name or path filter"),
				"pr":             intProp("pull request number filter"),
				"day":            strProp("YYYY-MM-DD day filter (view=runs or day_counts)"),
				"ids":            arrayProp("run UUIDs to fetch jobs for (view=jobs)", strProp("run UUID")),
				"days":           withDefault(intProp("window in days for view=day_counts, default 30"), 30),
				"limit":          withDefault(intProp("max rows, default 20, max 200"), 20),
				"offset":         withDefault(intProp("rows to skip, default 0"), 0),
			}),
			Aliases: []string{"kern_list_runs"},
		},
		{
			Name: "get_run", Title: "Get run detail", Category: "runs",
			Description: "Get a run with every job, step status/conclusion/diagnosis, runner assignment, and optionally ingested test results. Accepts a full UUID or unambiguous 4+ char prefix. Read-only.",
			ReadOnly:    true, Idempotent: true,
			InputSchema: schema([]string{"run_id"}, map[string]map[string]any{
				"run_id":        withExample(strProp("run UUID or unambiguous hex prefix"), "a1b2c3d4"),
				"include_tests": withDefault(boolProp("include ingested test results (view=get_run_tests)"), false),
			}),
			Aliases: []string{"kern_get_run"},
		},
		{
			Name: "diagnose_run", Title: "Explain why a run failed", Category: "runs",
			Description: "Single-call failure bundle: verdict (class code/infra/flake/config, retryable, confidence), run context, jobs/steps, failed-step log tails bounded by max_bytes, and runner map. Log text is returned clearly marked as untrusted data. Read-only.",
			ReadOnly:    true, Idempotent: true,
			InputSchema: schema([]string{"run_id"}, map[string]map[string]any{
				"run_id":    withExample(strProp("run UUID or unambiguous hex prefix"), "a1b2c3d4"),
				"tail":      withDefault(intProp("per-failed-step log tail bytes, max 1048576"), 8192),
				"max_steps": withDefault(intProp("max failed steps to tail, max 20"), 5),
				"max_bytes": withDefault(intProp("total log-tail byte budget, max 1048576"), 16384),
			}),
			Aliases: []string{"kern_diagnose_run"},
		},
		{
			Name: "search_logs", Title: "Search step logs", Category: "logs",
			Description: "Search step logs for a case-insensitive substring across a project or one run. Returns hit location and matching line marked as untrusted log data; truncated results say how to narrow. Read-only.",
			ReadOnly:    true, Idempotent: true,
			InputSchema: schema([]string{"q"}, map[string]map[string]any{
				"q":       withExample(strProp("case-insensitive substring to find"), "error:"),
				"project": strProp("project slug to scope the search"),
				"run":     strProp("run UUID or prefix to scope the search"),
				"limit":   withDefault(intProp("max hits, default 100"), 100),
			}),
			Aliases: []string{"kern_search_logs"},
		},
		{
			Name: "get_log", Title: "Read a step log or summary", Category: "logs",
			Description: "Read step log bytes (tail by default; pass offset to page forward, next_offset for continuation) or a step summary. Logs are returned as untrusted_data and never include secret values. Read-only.",
			ReadOnly:    true, Idempotent: true,
			InputSchema: schema(nil, map[string]map[string]any{
				"job_id":  strProp("job UUID or unambiguous prefix (with step)"),
				"step":    intProp("step number (with job_id)"),
				"step_id": strProp("step UUID (alternative to job_id+step)"),
				"tail":    withDefault(intProp("bytes to read when no offset, default 8192"), 8192),
				"offset":  intProp("byte offset to read from; omit for the tail"),
				"summary": withDefault(boolProp("return the step Markdown summary instead of log bytes"), false),
			}),
			Aliases: []string{"kern_step_log"},
		},
		{
			Name: "wait_run", Title: "Wait for a run to finish", Category: "runs",
			Description: "Block until a run reaches completed/cancelled or the timeout lapses; returns final state and failed jobs. Use instead of polling get_run. Read-only.",
			ReadOnly:    true, Idempotent: true,
			InputSchema: schema([]string{"run_id"}, map[string]map[string]any{
				"run_id":  withExample(strProp("run UUID or unambiguous prefix"), "a1b2c3d4"),
				"timeout": withDefault(intProp("seconds to wait, 1-600, default 120"), 120),
			}),
			Aliases: []string{"kern_wait_run"},
		},
		{
			Name: "start_run", Title: "Start a workflow run", Category: "runs",
			Description: "Trigger a workflow dispatch run by workflow id/path/name, by repository workflow path, or with inline workflow YAML on an uploaded source bundle. Writes need the write scope; returns run id and UI link.",
			ReadOnly:    false, Idempotent: false,
			InputSchema: schema([]string{"project"}, map[string]map[string]any{
				"project":       withExample(strProp("project slug"), "myrepo"),
				"workflow":      strProp("workflow UUID, path or name - omit when workflow_path or workflow_yaml is given"),
				"workflow_path": strProp("repository workflow path (or display label for inline YAML)"),
				"workflow_yaml": strProp("inline workflow YAML for an ad-hoc run; pair with bundle_ref"),
				"event":         withDefault(strProp("event name"), "workflow_dispatch"),
				"ref":           strProp("git ref"),
				"sha":           strProp("commit SHA metadata"),
				"inputs":        map[string]any{"type": "object", "description": "workflow_dispatch inputs"},
				"each_runner":   boolProp("fan out every job onto each eligible online runner"),
				"runners":       stringList,
				"split":         intProp("runtime shard count override (2-64)"),
				"split_auto":    boolProp("dynamically size shards to available fleet slots"),
				"bundle_ref":    strProp("source bundle ref from manage_project upload_source"),
			}),
			Aliases: []string{"kern_trigger_run"},
		},
		{
			Name: "offload_command", Title: "Offload a shell command to the fleet", Category: "offload",
			Description: "Run one shell command on an uploaded source bundle: KERN generates the workflow, streams results into a run, optionally uploads artifact paths and exposes a shared preview URL. Requires write scope and bundle_ref from manage_project action=upload_source. Returns run id and UI link.",
			ReadOnly:    false, Idempotent: false,
			InputSchema: schema([]string{"project", "command", "bundle_ref"}, map[string]map[string]any{
				"project":    strProp("project slug"),
				"command":    strProp("shell command to execute in the uploaded workspace"),
				"bundle_ref": strProp("source bundle ref returned by manage_project action=upload_source"),
				"artifacts":  stringList,
				"runs_on":    arrayProp("runner labels; default self-hosted, linux, x64", strProp("label")),
				"serve":      strProp("workspace-relative directory to serve as a static preview"),
				"port":       intProp("static server port"),
				"expose":     intProp("job TCP port to expose as a shared preview URL"),
				"ttl":        withExample(strProp("preview lifetime duration, 5m-6h"), "30m"),
				"inputs":     map[string]any{"type": "object", "description": "workflow_dispatch inputs"},
				"ref":        strProp("git ref metadata"),
				"sha":        strProp("commit SHA metadata"),
			}),
			Aliases: []string{"kern_exec_command"},
		},
		{
			Name: "reproduce_patch", Title: "Validate a patch in a sandboxed run", Category: "offload",
			Description: "Run a candidate unified diff and command in a fork-trust reproduction run: ephemeral digest-scoped workflow, read-only rootfs, no docker socket, no repository secrets, egress-filtered. Writes need write scope. Follow with wait_run and diagnose_run.",
			ReadOnly:    false, Idempotent: false,
			InputSchema: schema([]string{"project", "patch_diff", "command"}, map[string]map[string]any{
				"project":         strProp("project slug"),
				"patch_diff":      strProp("unified diff to apply; workspace-relative paths only"),
				"command":         strProp("validation command"),
				"ref":             strProp("git ref metadata"),
				"sha":             strProp("commit SHA metadata"),
				"runs_on":         arrayProp("runner labels", strProp("label")),
				"timeout_seconds": withDefault(intProp("job timeout seconds, 1-3600, default 600"), 600),
			}),
			Aliases: []string{"kern_exec_repro"},
		},
		{
			Name: "control_run", Title: "Cancel, approve, rerun or remediate a run", Category: "runs",
			Description: "Control a run/job: cancel (write, confirm), approve a fork-gated run (admin scope+role, confirm), rerun whole run or failed jobs, clear cancelled runs (write, confirm), approve/dismiss a remediation (write). Risky actions return a preview until confirm=true.",
			ReadOnly:    false, Destructive: true, Idempotent: false,
			InputSchema: schema([]string{"action"}, map[string]map[string]any{
				"action":             enumProp("operation", "cancel", "approve", "rerun", "rerun_failed", "clear_cancelled", "clear", "prune", "delete", "cancel_bulk", "remediate", "remediate_dismiss"),
				"run_id":             strProp("run UUID or unambiguous prefix (cancel/approve/rerun/delete)"),
				"project":            strProp("project slug filter (clear/prune/cancel_bulk)"),
				"status":             strProp("comma-separated statuses/conclusions (clear/prune/cancel_bulk)"),
				"pr":                 intProp("pull request number filter (cancel_bulk)"),
				"ref":                strProp("git ref filter (cancel_bulk)"),
				"older_than_seconds": intProp("age cutoff in seconds (prune/clear/cancel_bulk); 0 means no cutoff"),
				"jobs":               stringList,
				"job_id":             strProp("job UUID (remediate actions)"),
				"step":               intProp("step number carrying the remediation proposal"),
				"confirm":            confirm,
			}),
			Aliases: []string{"kern_cancel_run", "kern_approve_run", "kern_rerun_run", "kern_remediate_job"},
		},
		{
			Name: "analyze_project", Title: "Predict, optimize or find flaky tests", Category: "insights",
			Description: "Project analysis in one tool: action=predict estimates queue wait and duration from queue depth, capacity and history; action=optimize returns ranked CI tuning suggestions; action=flakes ranks flaky tests over 14 days by same-SHA flips and flip rate. Read-only.",
			ReadOnly:    true, Idempotent: true,
			InputSchema: schema([]string{"action", "project"}, map[string]map[string]any{
				"action":   enumProp("analysis to run", "predict", "optimize", "flakes"),
				"project":  withExample(strProp("project slug"), "myrepo"),
				"workflow": strProp("workflow path or name to narrow action=predict"),
			}),
			Aliases: []string{"kern_predict_run", "kern_optimize_project", "kern_list_flakes"},
		},
		{
			Name: "manage_preview", Title: "Create, list or revoke live previews", Category: "previews",
			Description: "Manage shared live-preview URLs for a job: list previews (token values never returned), create a preview for a TCP port (write scope; capability URL returned once), or revoke one immediately (write scope, confirm=true).",
			ReadOnly:    false, Destructive: true, Idempotent: false,
			InputSchema: schema([]string{"action"}, map[string]map[string]any{
				"action":     enumProp("operation", "list", "create", "revoke"),
				"job_id":     strProp("job UUID or unambiguous prefix"),
				"port":       intProp("TCP port inside the job container, 1-65535"),
				"preview_id": strProp("preview UUID"),
				"confirm":    confirm,
			}),
			Aliases: []string{"kern_create_preview", "kern_list_previews", "kern_revoke_preview"},
		},
		{
			Name: "manage_runners", Title: "Inspect and manage the runner fleet", Category: "runners",
			Description: "List or map the fleet (read), or change it (admin scope+role): drain/undrain, delete, auto-update on/off, patch env/wake_on_demand, set runner geo, set control-plane geo. Risky actions (drain, delete) return a preview until confirm=true. Fleet map is included in the response.",
			ReadOnly:    false, Destructive: true, Idempotent: false,
			InputSchema: schema([]string{"action"}, map[string]map[string]any{
				"action":         withDefault(enumProp("operation", "list", "map", "drain", "undrain", "delete", "auto_update", "patch", "geo_set", "control_geo"), "list"),
				"runner":         strProp("runner UUID or name (drain/undrain/delete/auto_update/patch/geo_set)"),
				"draining":       boolProp("true to drain, false to undrain (drain/undrain)"),
				"enabled":        boolProp("auto-update enabled (auto_update)"),
				"env":            map[string]any{"type": "object", "description": "runner env overrides to replace (patch)"},
				"wake_on_demand": boolProp("wake runner on demand (patch)"),
				"auto":           boolProp("true to auto-place from egress IP (geo_set/control_geo)"),
				"lat":            map[string]any{"type": "number", "description": "latitude -90..90"},
				"lng":            map[string]any{"type": "number", "description": "longitude -180..180"},
				"city":           strProp("city label"),
				"country":        strProp("country label"),
				"confirm":        confirm,
			}),
			Aliases: []string{"kern_list_runners", "kern_set_runner_drain"},
		},
		{
			Name: "manage_artifacts", Title: "Manage artifacts and action caches", Category: "artifacts",
			Description: "List run artifacts, read a SLSA-style provenance attestation, delete an artifact (write scope, confirm=true), or list/delete action cache entries (cache_list read, cache_delete write+confirm). Binary artifact downloads stay in the CLI/HTTP download route.",
			ReadOnly:    false, Destructive: true, Idempotent: false,
			InputSchema: schema([]string{"action"}, map[string]map[string]any{
				"action":             withDefault(enumProp("operation", "list", "provenance", "delete", "cache_list", "cache_delete", "prune", "cache_prune"), "list"),
				"run_id":             strProp("run UUID or prefix filter (list)"),
				"artifact_id":        strProp("artifact UUID (provenance/delete)"),
				"cache_id":           strProp("cache entry id (cache_delete)"),
				"project":            strProp("project slug filter (prune/cache_prune)"),
				"older_than_seconds": intProp("age cutoff seconds (prune/cache_prune); default 30 days, 0 means all"),
				"limit":              withDefault(intProp("max rows, default 100"), 100),
				"confirm":            confirm,
			}),
			Aliases: []string{"kern_list_artifacts"},
		},
		{
			Name: "manage_secrets", Title: "List secret names and manage secrets/vars", Category: "config",
			Description: "List secret names/scopes (never values), write or delete a secret, or list/write/delete project vars. Secret and var writes need admin scope and role; delete needs confirm=true. Secret values are write-only and omitted from every response.",
			ReadOnly:    false, Destructive: true, Idempotent: false,
			InputSchema: schema([]string{"action"}, map[string]map[string]any{
				"action":      enumProp("operation", "list", "set", "delete", "list_vars", "set_var", "delete_var"),
				"name":        strProp("secret or variable name"),
				"value":       strProp("secret or variable value (write-only; never returned)"),
				"project":     strProp("project slug"),
				"environment": strProp("environment name (secret scope)"),
				"confirm":     confirm,
			}),
			Aliases: []string{"kern_list_secrets"},
		},
		{
			Name: "manage_tokens", Title: "Manage API tokens and sessions", Category: "auth",
			Description: "Manage API tokens and sessions. List/create/delete API tokens and list/revoke login sessions. Tokens default to read-only scopes; creating a broader token requires write/admin scope and narrows scopes, projects, labels, concurrency cap and PR limits to the caller's grant (role ceiling applies). Delete/revoke need confirm=true and session actions are unavailable to grant-restricted tokens. New tokens are returned once.",
			ReadOnly:    false, Destructive: true, Idempotent: false,
			InputSchema: schema([]string{"action"}, map[string]map[string]any{
				"action":         enumProp("operation", "list", "create", "delete", "list_sessions", "revoke_session", "revoke_others"),
				"id":             strProp("token or session UUID"),
				"name":           strProp("token name"),
				"scopes":         arrayProp("token scopes; default [read]", enumProp("scope", "read", "write", "admin")),
				"days":           intProp("token lifetime days; 0 = never expires"),
				"projects":       stringList,
				"labels":         stringList,
				"max_concurrent": intProp("job concurrency cap, 0-128"),
				"write":          boolProp("legacy alias for scopes=[read,write] (kern_mint_agent_token)"),
				"ttl_minutes":    intProp("legacy alias for token lifetime minutes (max 1440)"),
				"confirm":        confirm,
			}),
			Aliases: []string{"kern_mint_agent_token"},
		},
		{
			Name: "manage_org", Title: "Organizations, members and GitHub App", Category: "org",
			Description: "List organizations the caller belongs to, create an organization (owner only), list/create/update/delete org members (admin; delete needs confirm=true), or inspect/disconnect a GitHub App (admin; disconnect needs confirm=true). Owner role changes are enforced server-side.",
			ReadOnly:    false, Destructive: true, Idempotent: false,
			InputSchema: schema([]string{"action"}, map[string]map[string]any{
				"action":   enumProp("operation", "list_orgs", "create_org", "list_members", "create_member", "update_member", "delete_member", "github_status", "github_disconnect"),
				"slug":     strProp("new org slug (create_org)"),
				"name":     strProp("new org name (create_org) or member name (create_member)"),
				"email":    strProp("member email (create_member)"),
				"password": strProp("member password, min 8 chars (create_member; never returned)"),
				"role":     enumProp("org role (create_member/update_member)", "member", "admin", "owner"),
				"id":       strProp("member UUID or GitHub App id"),
				"confirm":  confirm,
			}),
		},
		{
			Name: "manage_invites", Title: "Manage contributor invites", Category: "projects",
			Description: "List or create project contributor invites, or revoke an invite (write scope, confirm=true). Invite acceptance uses the GitHub device flow outside MCP.",
			ReadOnly:    false, Destructive: true, Idempotent: false,
			InputSchema: schema([]string{"action", "project"}, map[string]map[string]any{
				"action":      enumProp("operation", "list", "create", "revoke"),
				"project":     strProp("project slug"),
				"id":          strProp("invite UUID"),
				"pr":          intProp("pull request number"),
				"github":      strProp("GitHub login"),
				"profile":     enumProp("invite profile", "viewer", "contributor", "maintainer"),
				"ttl":         strProp("invite TTL as a duration, e.g. 72h"),
				"expires":     strProp("token TTL as a duration, e.g. 168h"),
				"concurrency": intProp("job concurrency cap"),
				"confirm":     confirm,
			}),
		},
		{
			Name: "manage_deployments", Title: "List deployments and manage environments", Category: "deployments",
			Description: "List deployments and project environments (read), or act on them: set/delete environment protection rules (admin), approve/reject a gated job, promote a deployment between environments, roll back a deployment. Risky actions (env_delete, approve, reject, promote, rollback) return a preview until confirm=true.",
			ReadOnly:    false, Destructive: true, Idempotent: false,
			InputSchema: schema([]string{"action"}, map[string]map[string]any{
				"action":        withDefault(enumProp("operation", "list", "environments", "env_set", "env_delete", "approve", "reject", "promote", "rollback"), "list"),
				"project":       strProp("project slug"),
				"env":           strProp("environment name filter / target"),
				"name":          strProp("environment name (env_set/env_delete)"),
				"from_env":      strProp("source environment (promote)"),
				"to_env":        strProp("target environment (promote)"),
				"sha":           strProp("commit SHA (promote)"),
				"run_id":        strProp("run UUID (promote)"),
				"job_id":        strProp("job UUID (approve/reject)"),
				"deployment_id": strProp("deployment UUID (rollback)"),
				"health_url":    strProp("optional post-deploy health check URL"),
				"protected":     boolProp("environment protected flag"),
				"approvals":     intProp("required approvals"),
				"reviewers":     stringList,
				"wait":          intProp("wait timer minutes"),
				"branches":      enumProp("branch policy", "all", "selected"),
				"patterns":      stringList,
				"confirm":       confirm,
			}),
			Aliases: []string{"kern_approve_deployment"},
		},
		{
			Name: "list_webhooks", Title: "Inspect deliveries and notifications", Category: "observability",
			Description: "Inspect GitHub webhook deliveries (list or one by id), notification delivery dead-letters, or the derived notifications attention feed. Read-only, paginated.",
			ReadOnly:    true, Idempotent: true,
			InputSchema: schema(nil, map[string]map[string]any{
				"view":   withDefault(enumProp("what to list", "webhook_deliveries", "webhook_delivery", "notification_deliveries", "notifications"), "webhook_deliveries"),
				"id":     strProp("webhook delivery UUID (view=webhook_delivery)"),
				"status": strProp("delivery status filter"),
				"event":  strProp("GitHub event filter"),
				"limit":  withDefault(intProp("max rows, default 100"), 100),
			}),
		},
		{
			Name: "get_usage", Title: "Get usage and hosted-equivalent cost", Category: "observability",
			Description: "Get org usage over a day window: billable minutes, runs, job time and hosted-runner equivalent cost.",
			ReadOnly:    true, Idempotent: true,
			InputSchema: schema(nil, map[string]map[string]any{
				"days": withDefault(intProp("window in days, default 30"), 30),
			}),
		},
		{
			Name: "list_audit", Title: "Read or export the audit trail", Category: "observability",
			Description: "Admin-only audit trail: recent events (newest first, with actor and token metadata) or a bounded JSONL export for a time range. Agent writes are recorded with the acting token identity.",
			ReadOnly:    true, Idempotent: true,
			InputSchema: schema([]string{"action"}, map[string]map[string]any{
				"action": enumProp("operation", "list", "export"),
				"limit":  withDefault(intProp("max events, 1-200, default 50"), 50),
				"from":   strProp("RFC3339 or YYYY-MM-DD inclusive bound (export)"),
				"to":     strProp("RFC3339 or YYYY-MM-DD exclusive bound (export)"),
			}),
		},
		{
			Name: "exec_job", Title: "Run a command in a live job container", Category: "jobs",
			Description: "Admin-only live exec inside a trusted, running Docker job: run a command and return bounded output, check session status, or cancel a session (confirm=true). Full interactive stdin/resize stays in `kern ssh`.",
			ReadOnly:    false, Destructive: true, Idempotent: false,
			InputSchema: schema([]string{"action"}, map[string]map[string]any{
				"action":  withDefault(enumProp("operation", "run", "status", "cancel"), "run"),
				"job_id":  strProp("job UUID (must be in_progress on a docker runner for action=run)"),
				"command": strProp("shell command to run"),
				"exec_id": strProp("exec session UUID (status/cancel)"),
				"timeout": withDefault(intProp("seconds to wait, 1-120, default 60"), 60),
				"tail":    withDefault(intProp("output bytes to return, max 65536"), 8192),
				"confirm": confirm,
			}),
			Aliases: []string{"kern_exec_job"},
		},
		{
			Name: "manage_system", Title: "Queue diagnostics, storage diagnostics and maintenance", Category: "operations",
			Description: "Operator diagnostics and remediation: queue summary (by project/workflow/status, oldest/waiting/stuck/unmatched jobs, paused runners), admin database/table/blob-storage/retention diagnostics, cancel orphaned queued jobs (write, confirm=true), or run safe maintenance: VACUUM/ANALYZE on allowlisted tables or prune runs/artifacts/cache/step_logs/workflow_versions/webhook_deliveries/notify_deliveries/audit_events/test_results (admin, confirm=true). All results are org-scoped; physical table sizes are database infrastructure metadata.",
			ReadOnly:    false, Destructive: true, Idempotent: false,
			InputSchema: schema([]string{"action"}, map[string]map[string]any{
				"action":             enumProp("operation", "diagnostics", "storage", "queue_summary", "queue_cleanup", "maintenance", "rekey"),
				"maintenance_action": enumProp("maintenance operation when action=maintenance", "vacuum", "analyze", "prune"),
				"tables":             arrayProp("allowlisted table names for vacuum/analyze", strProp("table")),
				"target":             enumProp("prune target", "runs", "artifacts", "cache", "step_logs", "workflow_versions", "webhook_deliveries", "notify_deliveries", "audit_events", "test_results"),
				"project":            strProp("project slug filter"),
				"status":             strProp("comma-separated run statuses (prune target=runs)"),
				"older_than_seconds": intProp("age cutoff in seconds for prune targets; default 30 days"),
				"confirm":            confirm,
			}),
		},
	}
}

// AliasMap maps every legacy kern_* tool name to its canonical replacement.
func AliasMap() map[string]string {
	out := map[string]string{}
	for _, t := range Tools() {
		for _, a := range t.Aliases {
			out[a] = t.Name
		}
	}
	return out
}

// Find returns the canonical tool by name and whether the queried name was a
// legacy alias (with the canonical name returned via resolved).
func Find(name string) (Tool, bool, bool) {
	for _, t := range Tools() {
		if t.Name == name {
			return t, false, true
		}
		for _, a := range t.Aliases {
			if a == name {
				return t, true, true
			}
		}
	}
	return Tool{}, false, false
}
