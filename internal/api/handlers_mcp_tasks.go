package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/agentdocs"
	"github.com/dvorinka/kern/internal/settings"
	"github.com/dvorinka/kern/internal/store"
)

// mcpCanonicalTools projects the agentdocs catalog into the wire type served
// by tools/list. Descriptions combine the task title and description so an
// agent sees the job, not just a noun.
func mcpCanonicalTools() []mcpTool {
	src := agentdocs.Tools()
	out := make([]mcpTool, 0, len(src))
	for _, t := range src {
		desc := t.Title + ": " + t.Description
		out = append(out, mcpTool{
			Name:        t.Name,
			Description: desc,
			InputSchema: t.InputSchema,
			Annotations: mcpAnn(t.ReadOnly, t.Destructive, t.Idempotent),
		})
	}
	return out
}

func mcpCopyArgs(in map[string]json.RawMessage) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(in)+2)
	for k, v := range in {
		out[k] = v
	}
	return out
}

func mcpSetArg(args map[string]json.RawMessage, key string, value any) {
	raw, _ := json.Marshal(value)
	args[key] = raw
}

func mcpSetActionArg(args map[string]json.RawMessage, action string) {
	if action != "" {
		mcpSetArg(args, "action", action)
	}
}

func mcpDefaultAction(canonical string, hasAction, hasView bool) string {
	switch canonical {
	case "find_projects":
		return "projects"
	case "get_project":
		return "summary"
	case "find_runs":
		return "runs"
	case "get_log":
		return "log"
	case "manage_artifacts":
		if hasAction {
			return "list"
		}
	case "manage_runners":
		return "list"
	case "manage_deployments":
		return "list"
	case "list_webhooks":
		return "webhook_deliveries"
	case "manage_preview":
		return ""
	case "exec_job":
		return "run"
	case "analyze_project":
		return ""
	case "manage_settings", "manage_project", "manage_secrets", "manage_tokens", "manage_org", "manage_invites", "control_run", "list_audit":
		return ""
	}
	if hasView {
		return "summary"
	}
	return ""
}

// mcpNormalizeCall resolves the invoked tool name (canonical or legacy kern_*
// alias) into the canonical tool name, a discriminator action/view, and the
// argument map with legacy shapes translated to canonical ones.
func mcpNormalizeCall(invoked string, raw map[string]json.RawMessage) (string, string, map[string]json.RawMessage, bool, error) {
	tool, legacy, ok := agentdocs.Find(invoked)
	if !ok {
		return "", "", nil, false, fmt.Errorf("unknown tool %s", invoked)
	}
	args := mcpCopyArgs(raw)
	if legacy {
		switch invoked {
		case "kern_get_project":
			if mcpArgStringOr(args, "view") == "" {
				mcpSetArg(args, "view", "summary")
			}
		case "kern_list_projects":
			if mcpArgStringOr(args, "view") == "" {
				mcpSetArg(args, "view", "projects")
			}
		case "kern_sync_project":
			mcpSetActionArg(args, "sync")
		case "kern_list_runs":
			if mcpArgStringOr(args, "view") == "" {
				mcpSetArg(args, "view", "runs")
			}
		case "kern_step_log":
			mcpSetActionArg(args, "log")
		case "kern_list_runners":
			mcpSetActionArg(args, "list")
		case "kern_set_runner_drain":
			draining, _ := mcpArgBool(args, "draining")
			if draining {
				mcpSetActionArg(args, "drain")
			} else {
				mcpSetActionArg(args, "undrain")
			}
		case "kern_rerun_run":
			failed, _ := mcpArgBool(args, "failed")
			if failed {
				mcpSetActionArg(args, "rerun_failed")
			} else {
				mcpSetActionArg(args, "rerun")
			}
		case "kern_cancel_run":
			mcpSetActionArg(args, "cancel")
		case "kern_approve_run":
			mcpSetActionArg(args, "approve")
		case "kern_remediate_job":
			mcpSetActionArg(args, "remediate")
		case "kern_list_secrets":
			mcpSetActionArg(args, "list")
		case "kern_list_artifacts":
			mcpSetActionArg(args, "list")
		case "kern_create_preview":
			mcpSetActionArg(args, "create")
		case "kern_list_previews":
			mcpSetActionArg(args, "list")
		case "kern_revoke_preview":
			mcpSetActionArg(args, "revoke")
		case "kern_approve_deployment":
			mcpSetActionArg(args, "approve")
		case "kern_predict_run":
			mcpSetActionArg(args, "predict")
		case "kern_optimize_project":
			mcpSetActionArg(args, "optimize")
		case "kern_list_flakes":
			mcpSetActionArg(args, "flakes")
		case "kern_exec_job":
			mcpSetActionArg(args, "run")
		case "kern_mint_agent_token":
			mcpSetActionArg(args, "create")
			if len(mcpArgStringSlice(args, "scopes")) == 0 {
				if write, _ := mcpArgBool(args, "write"); write {
					mcpSetArg(args, "scopes", []string{"read", "write"})
				} else {
					mcpSetArg(args, "scopes", []string{"read"})
				}
			}
		case "kern_get_settings":
			mcpSetActionArg(args, "list_runtime")
		case "kern_set_settings":
			mcpSetActionArg(args, "set_runtime")
		case "kern_unset_setting":
			mcpSetActionArg(args, "unset_runtime")
		case "kern_sync_settings_env":
			mcpSetActionArg(args, "sync_env")
		}
	}
	hasAction := false
	hasView := false
	if props, ok := tool.InputSchema["properties"].(map[string]any); ok {
		_, hasAction = props["action"]
		_, hasView = props["view"]
	}
	action := mcpArgStringOr(args, "action")
	if action == "" && hasView {
		action = mcpArgStringOr(args, "view")
	}
	if action == "" {
		action = mcpDefaultAction(tool.Name, hasAction, hasView)
	}
	if action != "" {
		if hasAction && mcpArgStringOr(args, "action") == "" {
			mcpSetArg(args, "action", action)
		}
		if hasView && mcpArgStringOr(args, "view") == "" {
			mcpSetArg(args, "view", action)
		}
	}
	return tool.Name, action, args, legacy, nil
}

// mcpLegacyDispatch maps canonical tool+action pairs that have a direct
// pre-existing switch implementation back to that legacy case name.
func mcpLegacyDispatch(canonical, action string, args map[string]json.RawMessage) (string, map[string]json.RawMessage, bool) {
	switch canonical {
	case "doctor":
		return "kern_doctor", args, true
	case "diagnose_run":
		return "kern_diagnose_run", args, true
	case "search_logs":
		return "kern_search_logs", args, true
	case "wait_run":
		return "kern_wait_run", args, true
	case "start_run":
		return "kern_trigger_run", args, true
	case "offload_command":
		return "kern_exec_command", args, true
	case "reproduce_patch":
		return "kern_exec_repro", args, true
	case "analyze_project":
		switch action {
		case "predict":
			return "kern_predict_run", args, true
		case "optimize":
			return "kern_optimize_project", args, true
		case "flakes":
			return "kern_list_flakes", args, true
		}
	case "get_run":
		if include, _ := mcpArgBool(args, "include_tests"); !include {
			return "kern_get_run", args, true
		}
	case "get_project":
		if action == "summary" {
			return "kern_get_project", args, true
		}
	case "find_runs":
		if action == "runs" {
			return "kern_list_runs", args, true
		}
	case "get_log":
		if action == "log" && mcpArgStringOr(args, "step_id") == "" {
			if summary, _ := mcpArgBool(args, "summary"); !summary {
				return "kern_step_log", args, true
			}
		}
	case "manage_preview":
		switch action {
		case "create":
			return "kern_create_preview", args, true
		case "list":
			return "kern_list_previews", args, true
		case "revoke":
			return "kern_revoke_preview", args, true
		}
	case "manage_runners":
		switch action {
		case "list":
			return "kern_list_runners", args, true
		case "drain", "undrain":
			out := mcpCopyArgs(args)
			mcpSetArg(out, "draining", action == "drain")
			return "kern_set_runner_drain", out, true
		}
	case "manage_secrets":
		if action == "list" {
			return "kern_list_secrets", args, true
		}
	case "manage_artifacts":
		if action == "list" {
			return "kern_list_artifacts", args, true
		}
	case "control_run":
		switch action {
		case "cancel":
			return "kern_cancel_run", args, true
		case "approve":
			return "kern_approve_run", args, true
		case "remediate":
			return "kern_remediate_job", args, true
		case "rerun", "rerun_failed":
			out := mcpCopyArgs(args)
			if action == "rerun_failed" {
				mcpSetArg(out, "failed", true)
			}
			return "kern_rerun_run", out, true
		}
	case "exec_job":
		if action == "run" {
			return "kern_exec_job", args, true
		}
	}
	return "", nil, false
}

type mcpPolicy struct {
	Scope   string // read | write | admin
	Role    string // "" | admin
	Confirm bool
}

func mcpPolicyFor(tool, action string) mcpPolicy {
	read := mcpPolicy{Scope: "read"}
	write := mcpPolicy{Scope: "write"}
	admin := mcpPolicy{Scope: "admin", Role: "admin"}
	switch tool {
	case "manage_project":
		switch action {
		case "create":
			return admin
		case "resolve_source":
			return read
		case "archive", "unarchive", "delete", "clear":
			p := admin
			p.Confirm = true
			return p
		case "sync", "set_workflow", "upload_source":
			return write
		}
	case "manage_settings":
		switch action {
		case "set", "set_project", "set_runtime", "list_runtime":
			return admin
		case "unset_runtime", "sync_env":
			p := admin
			p.Confirm = true
			return p
		}
		return read
	case "control_run":
		switch action {
		case "approve":
			p := admin
			p.Confirm = true
			return p
		case "cancel":
			p := write
			p.Confirm = true
			return p
		case "clear_cancelled", "clear", "prune", "delete", "cancel_bulk":
			p := write
			p.Confirm = true
			return p
		case "rerun", "rerun_failed", "remediate", "remediate_dismiss":
			return write
		}
	case "manage_preview":
		if action == "list" {
			return read
		}
		p := write
		p.Confirm = action == "revoke"
		return p
	case "manage_runners":
		if action == "list" || action == "map" {
			return read
		}
		p := admin
		p.Confirm = action == "drain" || action == "delete"
		return p
	case "manage_artifacts":
		switch action {
		case "list", "provenance", "cache_list":
			return read
		case "delete", "cache_delete", "prune", "cache_prune":
			p := write
			p.Confirm = true
			return p
		}
	case "manage_system":
		switch action {
		case "queue_summary":
			return read
		case "queue_cleanup":
			p := write
			p.Confirm = true
			return p
		case "diagnostics", "storage":
			return admin
		case "maintenance", "rekey":
			p := admin
			p.Confirm = true
			return p
		}
	case "manage_secrets":
		switch action {
		case "list", "list_vars":
			return read
		case "set", "set_var":
			return admin
		case "delete", "delete_var":
			p := admin
			p.Confirm = true
			return p
		}
	case "manage_tokens":
		switch action {
		case "list", "list_sessions":
			return read
		case "create":
			return write
		case "delete", "revoke_session", "revoke_others":
			p := write
			p.Confirm = true
			return p
		}
	case "manage_org":
		switch action {
		case "list_orgs", "github_status":
			return read
		case "create_org":
			return write
		case "list_members", "create_member", "update_member", "delete_member", "github_disconnect":
			p := admin
			p.Confirm = action == "delete_member" || action == "github_disconnect"
			return p
		}
	case "manage_invites":
		switch action {
		case "list":
			return read
		case "create":
			return write
		case "revoke":
			p := write
			p.Confirm = true
			return p
		}
	case "start_run", "offload_command", "reproduce_patch":
		return write
	case "manage_deployments":
		switch action {
		case "list", "environments":
			return read
		case "env_set":
			return admin
		case "env_delete":
			p := admin
			p.Confirm = true
			return p
		case "approve", "reject", "promote", "rollback":
			p := write
			p.Confirm = true
			return p
		}
	case "exec_job":
		p := admin
		p.Confirm = action == "cancel"
		return p
	case "list_audit":
		return admin
	}
	return read
}

func (s *Server) mcpCheckPolicy(c *gin.Context, user store.User, tool, action string) error {
	p := mcpPolicyFor(tool, action)
	if !scopeAllows(c, p.Scope) {
		return fmt.Errorf("token requires the %s scope", p.Scope)
	}
	if p.Role != "" && roleRank(user.Role) < roleRank(p.Role) {
		return fmt.Errorf("requires the %s role", p.Role)
	}
	return nil
}

func mcpConfirmArg(args map[string]json.RawMessage) bool {
	v, _ := mcpArgBool(args, "confirm")
	return v
}

func mcpPreviewEnvelope(tool, action string, target map[string]any) map[string]any {
	return map[string]any{
		"preview":               true,
		"requires_confirmation": true,
		"tool":                  tool,
		"action":                action,
		"target":                target,
		"confirm_argument":      "confirm",
		"message":               "No change was made. Re-run the same call with confirm=true to perform this action.",
	}
}

// mcpPreflight resolves and tenant-checks the risky target before returning
// the confirmation preview, so a foreign id never looks like a valid preview.
func (s *Server) mcpPreflight(c *gin.Context, user store.User, tool, action string, args map[string]json.RawMessage) (map[string]any, error) {
	ctx := c.Request.Context()
	switch tool + "/" + action {
	case "control_run/cancel", "control_run/approve", "control_run/delete":
		raw := mcpArgStringOr(args, "run_id")
		id, err := s.mcpResolveRunID(c, raw)
		if err != nil {
			return nil, err
		}
		run, err := s.Store.Run(ctx, id)
		if err != nil || run.OrgID != user.OrgID {
			return nil, fmt.Errorf("run not found")
		}
		return map[string]any{"run_id": run.ID, "run_number": run.RunNumber, "project": run.ProjectSlug, "workflow": run.WorkflowName, "status": run.Status, "conclusion": run.Conclusion}, nil
	case "control_run/prune", "control_run/clear", "control_run/cancel_bulk":
		slug := strings.TrimSpace(mcpArgStringOr(args, "project"))
		var projectID *uuid.UUID
		if slug != "" {
			p, err := s.Store.Project(ctx, user.OrgID, slug)
			if err != nil {
				return nil, fmt.Errorf("project not found")
			}
			projectID = &p.ID
		}
		statuses := splitStatusList(mcpArgStringOr(args, "status"))
		olderSeconds := mcpArgInt(args, "older_than_seconds", 0)
		if _, has := args["older_than_seconds"]; !has && action == "prune" {
			olderSeconds = defaultPruneAgeSeconds
		}
		if olderSeconds < 0 {
			olderSeconds = 0
		}
		older := time.Duration(olderSeconds) * time.Second
		target := map[string]any{
			"project": slug, "status": mcpArgStringOr(args, "status"),
			"older_than_seconds": olderSeconds,
		}
		switch action {
		case "prune":
			res, err := s.Store.PruneRuns(ctx, store.RunPruneFilter{
				OrgID: user.OrgID, ProjectID: projectID, Statuses: statuses, OlderThan: older, DryRun: true,
			})
			if err != nil {
				return nil, err
			}
			target["runs"] = res.Runs
			target["jobs"] = res.Jobs
		case "clear":
			res, err := s.Store.ClearRuns(ctx, store.RunPruneFilter{
				OrgID: user.OrgID, ProjectID: projectID, Statuses: statuses, OlderThan: older, DryRun: true,
			})
			if err != nil {
				return nil, err
			}
			target["cleared"] = res.Cleared
		case "cancel_bulk":
			pr := ""
			if n := mcpArgInt(args, "pr", 0); n > 0 {
				pr = strconv.Itoa(n)
			}
			target["pr"] = pr
			target["ref"] = mcpArgStringOr(args, "ref")
			res, err := s.Store.CancelRunsBulk(ctx, store.RunCancelBulkFilter{
				OrgID: user.OrgID, ProjectID: projectID, PR: pr, Ref: mcpArgStringOr(args, "ref"),
				Statuses: statuses, OlderThan: older, DryRun: true,
			})
			if err != nil {
				return nil, err
			}
			target["runs"] = res.Runs
			target["jobs"] = res.Jobs
		}
		return target, nil
	case "control_run/clear_cancelled":
		t := map[string]any{"scope": "org", "effect": "hide all cancelled runs from default lists"}
		if slug := mcpArgStringOr(args, "project"); slug != "" {
			p, err := s.Store.Project(ctx, user.OrgID, slug)
			if err != nil {
				return nil, fmt.Errorf("project not found")
			}
			t["scope"] = "project"
			t["project"] = p.Slug
		}
		return t, nil
	case "manage_runners/drain", "manage_runners/delete":
		name := mcpArgStringOr(args, "runner")
		runners, err := s.Store.Runners(ctx, user.OrgID)
		if err != nil {
			return nil, err
		}
		for _, r := range runners {
			if r.ID.String() == name || r.Name == name || (len(name) >= 4 && strings.HasPrefix(r.ID.String(), name)) {
				return map[string]any{"runner": r.Name, "id": r.ID, "status": r.Status, "draining": r.Draining}, nil
			}
		}
		return nil, fmt.Errorf("runner %q not found", name)
	case "manage_preview/revoke":
		id, err := uuid.Parse(mcpArgStringOr(args, "preview_id"))
		if err != nil {
			return nil, fmt.Errorf("preview_id must be a UUID")
		}
		pv, err := s.Store.Preview(ctx, id)
		if err != nil || pv.OrgID != user.OrgID {
			return nil, fmt.Errorf("preview not found")
		}
		return map[string]any{"preview_id": pv.ID, "job_id": pv.JobID, "port": pv.Port, "state": pv.State}, nil
	case "manage_artifacts/delete":
		id, err := uuid.Parse(mcpArgStringOr(args, "artifact_id"))
		if err != nil {
			return nil, fmt.Errorf("artifact_id must be a UUID")
		}
		a, err := s.Store.Artifact(ctx, user.OrgID, id)
		if err != nil {
			return nil, fmt.Errorf("artifact not found")
		}
		return map[string]any{"artifact_id": a.ID, "name": a.Name, "size_bytes": a.SizeBytes}, nil
	case "manage_artifacts/cache_delete":
		id, err := uuid.Parse(mcpArgStringOr(args, "cache_id"))
		if err != nil {
			return nil, fmt.Errorf("cache_id must be a UUID")
		}
		e, err := s.Store.CacheEntryByID(ctx, user.OrgID, id)
		if err != nil {
			return nil, fmt.Errorf("cache entry not found")
		}
		return map[string]any{"cache_id": e.ID, "key": e.Key, "scope": e.Scope, "size_bytes": e.SizeBytes}, nil
	case "manage_secrets/delete":
		name := mcpArgStringOr(args, "name")
		if name == "" {
			return nil, fmt.Errorf("name is required")
		}
		projectID, envID, err := s.mcpSecretScopeFor(c, user, args)
		if err != nil {
			return nil, err
		}
		rows, err := s.Store.Secrets(ctx, user.OrgID, projectID, envID)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if r.Name == name {
				return map[string]any{"name": name, "project": mcpArgStringOr(args, "project"), "environment": mcpArgStringOr(args, "environment")}, nil
			}
		}
		return nil, fmt.Errorf("secret not found")
	case "manage_secrets/delete_var":
		p, name := mcpArgStringOr(args, "project"), mcpArgStringOr(args, "name")
		if p == "" || name == "" {
			return nil, fmt.Errorf("project and name are required")
		}
		proj, err := s.Store.Project(ctx, user.OrgID, p)
		if err != nil {
			return nil, fmt.Errorf("project not found")
		}
		rows, err := s.Store.VarsForProject(ctx, proj.ID)
		if err != nil {
			return nil, err
		}
		for _, v := range rows {
			if v.Name == name {
				return map[string]any{"name": name, "project": proj.Slug}, nil
			}
		}
		return nil, fmt.Errorf("variable not found")
	case "manage_tokens/delete":
		id, err := uuid.Parse(mcpArgStringOr(args, "id"))
		if err != nil {
			return nil, fmt.Errorf("id must be a UUID")
		}
		tokens, err := s.Store.ListAPITokens(ctx, user.ID)
		if err != nil {
			return nil, err
		}
		for _, t := range tokens {
			if t.ID == id {
				if own, ok := tokenID(c); ok && grantRestricted(c) && own != id {
					return nil, fmt.Errorf("a scoped token can only revoke itself")
				}
				return map[string]any{"token_id": t.ID, "name": t.Name, "prefix": t.Prefix, "scopes": t.Scopes}, nil
			}
		}
		return nil, fmt.Errorf("token not found")
	case "manage_tokens/revoke_session":
		id, err := uuid.Parse(mcpArgStringOr(args, "id"))
		if err != nil {
			return nil, fmt.Errorf("id must be a UUID")
		}
		sessions, err := s.Store.ListSessions(ctx, user.ID)
		if err != nil {
			return nil, err
		}
		for _, sess := range sessions {
			if sess.ID == id {
				return map[string]any{"session_id": sess.ID, "created_at": sess.CreatedAt, "current": sess.Current}, nil
			}
		}
		return nil, fmt.Errorf("session not found")
	case "manage_tokens/revoke_others":
		sessions, err := s.Store.ListSessions(ctx, user.ID)
		if err != nil {
			return nil, err
		}
		n := 0
		for _, sess := range sessions {
			if !sess.Current {
				n++
			}
		}
		return map[string]any{"revoked_sessions": n, "scope": "all other browser sessions"}, nil
	case "manage_org/delete_member":
		id, err := uuid.Parse(mcpArgStringOr(args, "id"))
		if err != nil {
			return nil, fmt.Errorf("id must be a UUID")
		}
		if id == user.ID {
			return nil, fmt.Errorf("cannot remove your own membership")
		}
		m, err := s.Store.UserInOrg(ctx, id, user.OrgID)
		if err != nil {
			return nil, fmt.Errorf("member not found")
		}
		return map[string]any{"member_id": m.ID, "email": m.Email, "role": m.Role}, nil
	case "manage_org/github_disconnect":
		id, err := uuid.Parse(mcpArgStringOr(args, "id"))
		if err != nil {
			return nil, fmt.Errorf("id must be a UUID")
		}
		apps, err := s.Store.GitHubApps(ctx, user.OrgID)
		if err != nil {
			return nil, err
		}
		for _, a := range apps {
			if a.ID == id {
				return map[string]any{"app_id": a.ID, "slug": a.Slug, "name": a.Name}, nil
			}
		}
		return nil, fmt.Errorf("GitHub App not found")
	case "manage_invites/revoke":
		slug := mcpArgStringOr(args, "project")
		if slug == "" {
			return nil, fmt.Errorf("project is required")
		}
		p, err := s.Store.Project(ctx, user.OrgID, slug)
		if err != nil {
			return nil, fmt.Errorf("project not found")
		}
		id, err := uuid.Parse(mcpArgStringOr(args, "id"))
		if err != nil {
			return nil, fmt.Errorf("id must be a UUID")
		}
		inv, err := s.Store.Invite(ctx, id)
		if err != nil || inv.OrgID != user.OrgID || inv.ProjectID != p.ID {
			return nil, fmt.Errorf("invite not found")
		}
		return map[string]any{"invite_id": inv.ID, "project": inv.ProjectSlug, "profile": inv.Profile, "github_login": inv.GitHubLogin, "state": inv.State(time.Now())}, nil
	case "manage_deployments/env_delete":
		slug, name := mcpArgStringOr(args, "project"), mcpArgStringOr(args, "name")
		if slug == "" || name == "" {
			return nil, fmt.Errorf("project and name are required")
		}
		p, err := s.Store.Project(ctx, user.OrgID, slug)
		if err != nil {
			return nil, fmt.Errorf("project not found")
		}
		env, err := s.Store.Environment(ctx, p.ID, name)
		if err != nil {
			return nil, fmt.Errorf("environment not found")
		}
		return map[string]any{"project": p.Slug, "environment": env.Name, "protected": env.Protected}, nil
	case "manage_deployments/approve", "manage_deployments/reject":
		id, err := uuid.Parse(mcpArgStringOr(args, "job_id"))
		if err != nil {
			return nil, fmt.Errorf("job_id must be a UUID")
		}
		job, err := s.Store.Job(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("job not found")
		}
		runID, _, err := s.Store.JobRunID(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("job not found")
		}
		run, err := s.Store.Run(ctx, runID)
		if err != nil || run.OrgID != user.OrgID {
			return nil, fmt.Errorf("job not found")
		}
		return map[string]any{"job_id": job.ID, "job_name": job.Name, "run_id": run.ID, "project": run.ProjectSlug}, nil
	case "manage_deployments/promote":
		slug := mcpArgStringOr(args, "project")
		if slug == "" {
			return nil, fmt.Errorf("project is required")
		}
		p, err := s.Store.Project(ctx, user.OrgID, slug)
		if err != nil {
			return nil, fmt.Errorf("project not found")
		}
		from, to := mcpArgStringOr(args, "from_env"), firstNonEmpty(mcpArgStringOr(args, "to_env"), mcpArgStringOr(args, "env"))
		if from == "" || to == "" {
			return nil, fmt.Errorf("from_env and to_env are required")
		}
		return map[string]any{"project": p.Slug, "from_env": from, "to_env": to, "sha": mcpArgStringOr(args, "sha")}, nil
	case "manage_deployments/rollback":
		id, err := uuid.Parse(mcpArgStringOr(args, "deployment_id"))
		if err != nil {
			return nil, fmt.Errorf("deployment_id must be a UUID")
		}
		dep, err := s.Store.DeploymentInOrg(ctx, user.OrgID, id)
		if err != nil {
			return nil, fmt.Errorf("deployment not found")
		}
		return map[string]any{"deployment_id": dep.ID, "environment": dep.EnvironmentName, "status": dep.Status, "sha": dep.SHA}, nil
	case "exec_job/cancel":
		id, err := uuid.Parse(mcpArgStringOr(args, "exec_id"))
		if err != nil {
			return nil, fmt.Errorf("exec_id must be a UUID")
		}
		ex, err := s.Store.Exec(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("exec session not found")
		}
		job, err := s.Store.Job(ctx, ex.JobID)
		if err != nil {
			return nil, fmt.Errorf("exec session not found")
		}
		runID, _, err := s.Store.JobRunID(ctx, job.ID)
		if err != nil {
			return nil, fmt.Errorf("exec session not found")
		}
		run, err := s.Store.Run(ctx, runID)
		if err != nil || run.OrgID != user.OrgID {
			return nil, fmt.Errorf("exec session not found")
		}
		return map[string]any{"exec_id": ex.ID, "job_id": ex.JobID, "state": ex.State}, nil
	case "manage_project/archive", "manage_project/unarchive", "manage_project/delete", "manage_project/clear":
		slug := mcpArgStringOr(args, "project")
		if slug == "" {
			return nil, fmt.Errorf("project is required")
		}
		p, err := s.Store.Project(ctx, user.OrgID, slug)
		if err != nil {
			return nil, fmt.Errorf("project not found")
		}
		target := map[string]any{
			"project": p.Slug, "project_id": p.ID, "archived": p.Archived,
			"operation": strings.TrimPrefix(tool+"/"+action, "manage_project/"),
		}
		if action == "delete" || action == "clear" {
			impact, ierr := s.Store.ProjectDeleteImpact(ctx, user.OrgID, p.Slug)
			if ierr != nil {
				return nil, ierr
			}
			target["impact"] = impact
		}
		if action == "clear" {
			target["older_than_seconds"] = mcpArgInt(args, "older_than_seconds", 0)
		}
		return target, nil
	case "manage_artifacts/prune", "manage_artifacts/cache_prune":
		slug := mcpArgStringOr(args, "project")
		var projectID *uuid.UUID
		if slug != "" {
			p, err := s.Store.Project(ctx, user.OrgID, slug)
			if err != nil {
				return nil, fmt.Errorf("project not found")
			}
			projectID = &p.ID
		}
		older := mcpArgInt(args, "older_than_seconds", defaultPruneAgeSeconds)
		if _, ok := args["older_than_seconds"]; !ok {
			older = defaultPruneAgeSeconds
		}
		age := time.Duration(older) * time.Second
		if action == "prune" {
			res, err := s.Store.PruneArtifacts(ctx, user.OrgID, projectID, age, true)
			if err != nil {
				return nil, err
			}
			return map[string]any{"project": slug, "older_than_seconds": older, "artifacts": res.Entries, "bytes": res.Bytes}, nil
		}
		res, err := s.Store.PruneCacheEntries(ctx, user.OrgID, projectID, age, true)
		if err != nil {
			return nil, err
		}
		return map[string]any{"project": slug, "older_than_seconds": older, "entries": res.Entries, "bytes": res.Bytes}, nil
	case "manage_system/queue_cleanup":
		n, err := s.Store.CleanupOrphanedJobs(ctx, user.OrgID, true)
		if err != nil {
			return nil, err
		}
		return map[string]any{"scope": "org", "orphaned_jobs": n, "effect": "cancel queued/waiting jobs whose run is already terminal"}, nil
	case "manage_system/maintenance":
		body := map[string]any{
			"action":  mcpArgStringOr(args, "maintenance_action"),
			"dry_run": true,
		}
		for _, k := range []string{"target", "project", "status"} {
			if v := mcpArgStringOr(args, k); v != "" {
				body[k] = v
			}
		}
		for _, k := range []string{"tables", "older_than_seconds"} {
			if raw, ok := args[k]; ok {
				body[k] = mcpDecodeAny(raw)
			}
		}
		out, err := s.mcpCallHandler(c, s.systemMaintenance, "POST", "/api/v1/system/maintenance", nil, nil, body, nil, nil)
		if err != nil {
			return nil, err
		}
		if m, ok := out.(map[string]any); ok {
			return m, nil
		}
		return map[string]any{"result": out}, nil
	case "manage_settings/unset_runtime":
		key := strings.TrimSpace(mcpArgStringOr(args, "key"))
		if key == "" {
			return nil, fmt.Errorf("key is required")
		}
		spec, ok := settings.Lookup(key)
		if !ok {
			return nil, fmt.Errorf("unknown runtime setting %s", key)
		}
		if spec.BootstrapOnly {
			return nil, fmt.Errorf("%s is bootstrap-only and must be changed in the environment", key)
		}
		return map[string]any{
			"key": key, "env_var": spec.EnvVar, "secret": spec.Secret,
			"hot_reload": spec.HotReload, "reverts_to_default": spec.Default,
		}, nil
	case "manage_system/rekey":
		out, err := s.mcpCallHandler(c, s.systemRekey, "POST", "/api/v1/system/rekey", nil, nil,
			map[string]any{"dry_run": true}, nil, nil)
		if err != nil {
			return nil, err
		}
		if m, ok := out.(map[string]any); ok {
			return m, nil
		}
		return map[string]any{"result": out}, nil
	}
	return map[string]any{"tool": tool, "action": action}, nil
}

// mcpInvoke calls handler with a synthesized gin context carrying the
// caller's keys (user, auth kind, scopes, token grants, MCP session).
func (s *Server) mcpInvoke(c *gin.Context, handler gin.HandlerFunc, method, path string, params gin.Params, query url.Values, body any, rawBody []byte, contentType string) (int, []byte, error) {
	var reader io.Reader
	if rawBody != nil {
		reader = bytes.NewReader(rawBody)
	} else if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(data)
		if contentType == "" {
			contentType = "application/json"
		}
	}
	u := path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req := httptest.NewRequest(method, u, reader)
	if c.Request != nil {
		req = req.WithContext(c.Request.Context())
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	nc, _ := gin.CreateTestContext(w)
	nc.Request = req
	nc.Params = params
	nc.Keys = c.Keys
	handler(nc)
	return w.Code, w.Body.Bytes(), nil
}

func mcpParseHTTPResult(status int, data []byte) (any, error) {
	if status >= 400 {
		var e struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil && e.Error.Message != "" {
			if e.Error.Code != "" {
				return nil, fmt.Errorf("%s: %s", e.Error.Code, e.Error.Message)
			}
			return nil, errors.New(e.Error.Message)
		}
		return nil, fmt.Errorf("http %d: %s", status, strings.TrimSpace(string(data)))
	}
	if status == http.StatusNoContent || len(bytes.TrimSpace(data)) == 0 {
		return map[string]any{"ok": true}, nil
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		return string(data), nil
	}
	return out, nil
}

func (s *Server) mcpCallHandler(c *gin.Context, handler gin.HandlerFunc, method, path string, params gin.Params, query url.Values, body any, rawBody []byte, contentType ...any) (any, error) {
	ct := ""
	if len(contentType) > 0 {
		if v, ok := contentType[0].(string); ok {
			ct = v
		}
	}
	status, data, err := s.mcpInvoke(c, handler, method, path, params, query, body, rawBody, ct)
	if err != nil {
		return nil, err
	}
	return mcpParseHTTPResult(status, data)
}

func (s *Server) mcpSecretScopeFor(c *gin.Context, user store.User, args map[string]json.RawMessage) (*uuid.UUID, *uuid.UUID, error) {
	ctx := c.Request.Context()
	var projectID, envID *uuid.UUID
	if slug := mcpArgStringOr(args, "project"); slug != "" {
		p, err := s.Store.Project(ctx, user.OrgID, slug)
		if err != nil {
			return nil, nil, fmt.Errorf("project not found")
		}
		projectID = &p.ID
	}
	if envName := mcpArgStringOr(args, "environment"); envName != "" {
		if projectID == nil {
			return nil, nil, fmt.Errorf("environment scope requires project")
		}
		env, err := s.Store.Environment(ctx, *projectID, envName)
		if err != nil {
			return nil, nil, fmt.Errorf("environment not found")
		}
		envID = &env.ID
	}
	return projectID, envID, nil
}
