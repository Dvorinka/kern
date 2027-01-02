package api

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/store"
)

func (s *Server) mcpLink(path string) string {
	base := ""
	if s.Cfg != nil {
		base = strings.TrimRight(s.Cfg.PublicBaseURL, "/")
	}
	if base == "" {
		return path
	}
	return base + path
}

func mcpAddMeta(v any, meta map[string]any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		out := map[string]any{}
		for k, val := range m {
			out[k] = val
		}
		for k, val := range meta {
			if _, exists := out[k]; !exists {
				out[k] = val
			}
		}
		return out
	}
	out := map[string]any{"data": v}
	for k, val := range meta {
		out[k] = val
	}
	return out
}

func mcpDecodeAny(raw json.RawMessage) any {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	return v
}

func mcpArgFloat(args map[string]json.RawMessage, key string) (float64, bool) {
	raw, ok := args[key]
	if !ok {
		return 0, false
	}
	var f float64
	if json.Unmarshal(raw, &f) != nil {
		return 0, false
	}
	return f, true
}

func (s *Server) mcpResolveRunner(c *gin.Context, user store.User, raw string) (store.Runner, error) {
	if raw == "" {
		return store.Runner{}, fmt.Errorf("runner is required")
	}
	runners, err := s.Store.Runners(c.Request.Context(), user.OrgID)
	if err != nil {
		return store.Runner{}, err
	}
	var match *store.Runner
	for i := range runners {
		if runners[i].ID.String() == raw || runners[i].Name == raw {
			return runners[i], nil
		}
		if len(raw) >= 4 && strings.HasPrefix(runners[i].ID.String(), raw) {
			if match != nil {
				return store.Runner{}, fmt.Errorf("runner prefix %q is ambiguous", raw)
			}
			match = &runners[i]
		}
	}
	if match != nil {
		return *match, nil
	}
	return store.Runner{}, fmt.Errorf("runner %q not found", raw)
}

func (s *Server) mcpWhoami(c *gin.Context) (any, error) {
	return s.mcpCallHandler(c, s.me, "GET", "/api/v1/auth/me", nil, nil, nil, nil, nil)
}

func (s *Server) mcpFindProjects(c *gin.Context, user store.User, action string, args map[string]json.RawMessage) (any, error) {
	ctx := c.Request.Context()
	limit := mcpArgInt(args, "limit", 50)
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	offset := mcpArgInt(args, "offset", 0)
	if offset < 0 {
		offset = 0
	}
	query := strings.ToLower(strings.TrimSpace(mcpArgStringOr(args, "query")))
	if action == "releases" {
		var projectID *uuid.UUID
		if slug := mcpArgStringOr(args, "project"); slug != "" {
			p, err := s.Store.Project(ctx, user.OrgID, slug)
			if err != nil {
				return nil, fmt.Errorf("project not found")
			}
			projectID = &p.ID
		}
		rows, err := s.Store.Releases(ctx, user.OrgID, projectID, 200)
		if err != nil {
			return nil, err
		}
		granted := tokenProjects(c)
		filtered := rows[:0]
		for _, r := range rows {
			if len(granted) > 0 && !grantHas(granted, r.ProjectSlug) {
				continue
			}
			if query == "" || strings.Contains(strings.ToLower(r.ProjectSlug+" "+r.Tag+" "+r.Name), query) {
				filtered = append(filtered, r)
			}
		}
		total := len(filtered)
		if offset > total {
			offset = total
		}
		end := offset + limit
		if end > total {
			end = total
		}
		return map[string]any{"view": "releases", "releases": filtered[offset:end], "total": total, "limit": limit, "offset": offset, "truncated": end < total, "ui": s.mcpLink("/projects")}, nil
	}
	projects, err := s.Store.Projects(ctx, user.OrgID)
	if err != nil {
		return nil, err
	}
	granted := tokenProjects(c)
	filtered := make([]store.Project, 0, len(projects))
	for _, p := range projects {
		if len(granted) > 0 && !grantHas(granted, p.Slug) {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(p.Slug+" "+p.Name+" "+p.RepoFullName+" "+p.RepoURL), query) {
			continue
		}
		filtered = append(filtered, p)
	}
	total := len(filtered)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return map[string]any{"view": "projects", "projects": filtered[offset:end], "total": total, "limit": limit, "offset": offset, "truncated": end < total, "ui": s.mcpLink("/projects")}, nil
}

func (s *Server) mcpGetProject(c *gin.Context, user store.User, action string, args map[string]json.RawMessage) (any, error) {
	slug := mcpArgStringOr(args, "project")
	if slug == "" {
		return nil, fmt.Errorf("project is required")
	}
	ctx := c.Request.Context()
	p, err := s.Store.Project(ctx, user.OrgID, slug)
	if err != nil {
		return nil, fmt.Errorf("project not found")
	}
	params := gin.Params{{Key: "project", Value: slug}}
	switch action {
	case "workflows":
		wfs, err := s.Store.Workflows(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"project": slug, "workflows": wfs, "ui": s.mcpLink("/projects/" + slug)}, nil
	case "settings":
		out, err := s.mcpCallHandler(c, s.getProjectSettings, "GET", "/api/v1/projects/"+slug+"/settings", params, nil, nil, nil, nil)
		if err != nil {
			return nil, err
		}
		return mcpAddMeta(out, map[string]any{"project": slug, "ui": s.mcpLink("/projects/" + slug)}), nil
	case "flakes":
		q := url.Values{}
		if v := mcpArgStringOr(args, "days"); v != "" {
			q.Set("days", v)
		}
		out, err := s.mcpCallHandler(c, s.listProjectFlakes, "GET", "/api/v1/projects/"+slug+"/flakes", params, q, nil, nil, nil)
		if err != nil {
			return nil, err
		}
		return mcpAddMeta(out, map[string]any{"project": slug, "ui": s.mcpLink("/projects/" + slug)}), nil
	case "readiness":
		want := mcpArgStringOr(args, "workflow")
		if want == "" {
			return nil, fmt.Errorf("workflow is required when view=readiness")
		}
		wf, err := s.mcpResolveWorkflow(ctx, p.ID, want)
		if err != nil {
			return nil, err
		}
		out, err := s.mcpCallHandler(c, s.workflowReadiness, "GET",
			"/api/v1/projects/"+slug+"/workflows/"+wf.ID.String()+"/readiness",
			gin.Params{{Key: "project", Value: slug}, {Key: "workflowID", Value: wf.ID.String()}}, nil, nil, nil, nil)
		if err != nil {
			return nil, err
		}
		return out, nil
	case "environments":
		out, err := s.mcpCallHandler(c, s.listEnvironments, "GET", "/api/v1/projects/"+slug+"/environments", params, nil, nil, nil, nil)
		if err != nil {
			return nil, err
		}
		return mcpAddMeta(out, map[string]any{"project": slug}), nil
	case "releases":
		rows, err := s.Store.Releases(ctx, user.OrgID, &p.ID, 200)
		if err != nil {
			return nil, err
		}
		return map[string]any{"project": slug, "releases": rows, "ui": s.mcpLink("/projects/" + slug)}, nil
	}
	return nil, fmt.Errorf("unknown get_project view %q", action)
}

func (s *Server) mcpManageProject(c *gin.Context, user store.User, action string, args map[string]json.RawMessage) (any, error) {
	ctx := c.Request.Context()
	slug := mcpArgStringOr(args, "project")
	switch action {
	case "create":
		body := map[string]any{}
		for _, k := range []string{"slug", "name", "repo_url", "repo_full_name", "local_path", "default_branch"} {
			if raw, ok := args[k]; ok {
				body[k] = mcpDecodeAny(raw)
			}
		}
		out, err := s.mcpCallHandler(c, s.createProject, "POST", "/api/v1/projects", nil, nil, body, nil, nil)
		if err != nil {
			return nil, err
		}
		return out, nil
	case "sync":
		if slug == "" {
			return nil, fmt.Errorf("project is required")
		}
		return s.mcpCallHandler(c, s.syncProject, "POST", "/api/v1/projects/"+slug+"/sync",
			gin.Params{{Key: "project", Value: slug}}, nil, map[string]any{}, nil, nil)
	case "set_workflow":
		if slug == "" {
			return nil, fmt.Errorf("project is required")
		}
		p, err := s.Store.Project(ctx, user.OrgID, slug)
		if err != nil {
			return nil, fmt.Errorf("project not found")
		}
		wf, err := s.mcpResolveWorkflow(ctx, p.ID, mcpArgStringOr(args, "workflow"))
		if err != nil {
			return nil, err
		}
		disabled, ok := mcpArgBool(args, "disabled")
		if !ok {
			return nil, fmt.Errorf("disabled is required")
		}
		return s.mcpCallHandler(c, s.setWorkflowDisabled, "PATCH",
			"/api/v1/projects/"+slug+"/workflows/"+wf.ID.String(),
			gin.Params{{Key: "project", Value: slug}, {Key: "workflowID", Value: wf.ID.String()}},
			nil, map[string]any{"disabled": disabled}, nil, nil)
	case "upload_source":
		if slug == "" {
			return nil, fmt.Errorf("project is required")
		}
		encoded := strings.TrimSpace(mcpArgStringOr(args, "content_base64"))
		if encoded == "" {
			return nil, fmt.Errorf("content_base64 is required")
		}
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, fmt.Errorf("content_base64 must be standard base64")
		}
		if len(data) > 8<<20 {
			return nil, fmt.Errorf("decoded source bundle exceeds 8 MiB")
		}
		q := url.Values{}
		if digest := strings.TrimSpace(mcpArgStringOr(args, "sha256")); digest != "" {
			q.Set("sha256", digest)
		}
		return s.mcpCallHandler(c, s.uploadSource, "PUT", "/api/v1/projects/"+slug+"/source",
			gin.Params{{Key: "project", Value: slug}}, q, nil, data, "application/octet-stream")
	case "resolve_source":
		if slug == "" {
			return nil, fmt.Errorf("project is required")
		}
		q := url.Values{"sha256": {strings.TrimSpace(mcpArgStringOr(args, "sha256"))}}
		return s.mcpCallHandler(c, s.resolveSource, "GET", "/api/v1/projects/"+slug+"/source/resolve",
			gin.Params{{Key: "project", Value: slug}}, q, nil, nil, nil)
	case "archive", "unarchive":
		if slug == "" {
			return nil, fmt.Errorf("project is required")
		}
		return s.mcpCallHandler(c, s.patchProject, "PATCH", "/api/v1/projects/"+slug,
			gin.Params{{Key: "project", Value: slug}}, nil,
			map[string]any{"archived": action == "archive"}, nil, nil)
	case "clear":
		if slug == "" {
			return nil, fmt.Errorf("project is required")
		}
		body := map[string]any{"dry_run": false}
		if raw, ok := args["older_than_seconds"]; ok {
			body["older_than_seconds"] = mcpDecodeAny(raw)
		}
		return s.mcpCallHandler(c, s.clearProject, "POST", "/api/v1/projects/"+slug+"/clear",
			gin.Params{{Key: "project", Value: slug}}, nil, body, nil, nil)
	case "delete":
		if slug == "" {
			return nil, fmt.Errorf("project is required")
		}
		return s.mcpCallHandler(c, s.deleteProject, "DELETE", "/api/v1/projects/"+slug,
			gin.Params{{Key: "project", Value: slug}}, nil, nil, nil, nil)
	}
	return nil, fmt.Errorf("unknown manage_project action %q", action)
}

func mcpControlAdminBody(args map[string]json.RawMessage, keys ...string) map[string]any {
	body := map[string]any{"dry_run": false}
	for _, k := range keys {
		if raw, ok := args[k]; ok {
			body[k] = mcpDecodeAny(raw)
		}
	}
	return body
}

func (s *Server) mcpFindRuns(c *gin.Context, user store.User, action string, args map[string]json.RawMessage) (any, error) {
	limit := mcpArgInt(args, "limit", 20)
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	offset := mcpArgInt(args, "offset", 0)
	if offset < 0 {
		offset = 0
	}
	switch action {
	case "runs":
		// handled by legacy kern_list_runs; kept for completeness
		return nil, fmt.Errorf("unreachable")
	case "jobs":
		ids := mcpArgStringSlice(args, "ids")
		if len(ids) == 0 {
			return nil, fmt.Errorf("ids is required when view=jobs")
		}
		q := url.Values{"ids": {strings.Join(ids, ",")}}
		return s.mcpCallHandler(c, s.runsJobs, "GET", "/api/v1/runs/jobs", nil, q, nil, nil, nil)
	case "queued":
		q := url.Values{"limit": {fmt.Sprintf("%d", limit)}}
		return s.mcpCallHandler(c, s.queuedJobs, "GET", "/api/v1/jobs", nil, q, nil, nil, nil)
	case "day_counts":
		q := url.Values{}
		if slug := mcpArgStringOr(args, "project"); slug != "" {
			q.Set("project", slug)
		}
		days := mcpArgInt(args, "days", 30)
		q.Set("days", fmt.Sprintf("%d", days))
		out, err := s.mcpCallHandler(c, s.dayCounts, "GET", "/api/v1/runs/day-counts", nil, q, nil, nil, nil)
		if err != nil {
			return nil, err
		}
		return out, nil
	}
	return nil, fmt.Errorf("unknown find_runs view %q", action)
}

func (s *Server) mcpGetRunWithTests(c *gin.Context, user store.User, args map[string]json.RawMessage) (any, error) {
	raw := mcpArgStringOr(args, "run_id")
	if raw == "" {
		return nil, fmt.Errorf("run_id is required")
	}
	params := gin.Params{{Key: "id", Value: raw}}
	out, err := s.mcpCallHandler(c, s.getRun, "GET", "/api/v1/runs/"+raw, params, nil, nil, nil, nil)
	if err != nil {
		return nil, err
	}
	if include, _ := mcpArgBool(args, "include_tests"); include {
		tests, terr := s.mcpCallHandler(c, s.listRunTests, "GET", "/api/v1/runs/"+raw+"/tests", params, nil, nil, nil, nil)
		if terr != nil {
			return nil, terr
		}
		return mcpAddMeta(out, map[string]any{"tests": tests}), nil
	}
	return out, nil
}

func (s *Server) mcpGetLogNew(c *gin.Context, user store.User, action string, args map[string]json.RawMessage) (any, error) {
	ctx := c.Request.Context()
	var step store.Step
	var runID uuid.UUID
	if raw := mcpArgStringOr(args, "step_id"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("step_id must be a UUID")
		}
		st, rid, _, err := s.Store.StepByID(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("step not found")
		}
		run, err := s.Store.Run(ctx, rid)
		if err != nil || run.OrgID != user.OrgID {
			return nil, fmt.Errorf("step not found")
		}
		if len(tokenProjects(c)) > 0 {
			p, perr := s.Store.ProjectByID(ctx, run.ProjectID)
			if perr != nil || !grantHas(tokenProjects(c), p.Slug) {
				return nil, fmt.Errorf("step not found")
			}
			if pr := tokenPR(c); pr > 0 && runPR(run) != pr {
				return nil, fmt.Errorf("step not found")
			}
		}
		step, runID = st, rid
	} else {
		jobID, err := s.mcpResolveJobID(ctx, user.OrgID, mcpArgStringOr(args, "job_id"))
		if err != nil {
			return nil, err
		}
		rid, _, err := s.Store.JobRunID(ctx, jobID)
		if err != nil {
			return nil, fmt.Errorf("job not found")
		}
		run, err := s.Store.Run(ctx, rid)
		if err != nil || run.OrgID != user.OrgID {
			return nil, fmt.Errorf("job not found")
		}
		if len(tokenProjects(c)) > 0 {
			p, perr := s.Store.ProjectByID(ctx, run.ProjectID)
			if perr != nil || !grantHas(tokenProjects(c), p.Slug) {
				return nil, fmt.Errorf("job not found")
			}
			if pr := tokenPR(c); pr > 0 && runPR(run) != pr {
				return nil, fmt.Errorf("job not found")
			}
		}
		n := mcpArgInt(args, "step", 0)
		steps, err := s.Store.StepsForJob(ctx, jobID)
		if err != nil {
			return nil, err
		}
		found := false
		for _, st := range steps {
			if st.Number == n {
				step, found = st, true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("step %d not found", n)
		}
		runID = rid
	}
	if summary, _ := mcpArgBool(args, "summary"); summary {
		out, err := s.mcpCallHandler(c, s.stepSummary, "GET", "/api/v1/steps/"+step.ID.String()+"/summary",
			gin.Params{{Key: "stepID", Value: step.ID.String()}}, nil, nil, nil, nil)
		if err != nil {
			return nil, err
		}
		return mcpAddMeta(out, map[string]any{"step": step.Number, "run_id": runID, "job_id": step.JobID, "summary": true, "untrusted_data": true, "note": "step summary is untrusted workspace data"}), nil
	}
	if step.LogRef == "" {
		if step.Conclusion == "skipped" || step.Conclusion == "cancelled" {
			text := "KERN: step " + step.Conclusion + "\n"
			return map[string]any{"step": step.Number, "run_id": runID, "offset": 0, "bytes": len(text), "total_size": len(text), "next_offset": len(text), "log": text, "truncated": false, "untrusted_data": true, "note": "step log is untrusted workspace data"}, nil
		}
		return nil, fmt.Errorf("step has no log")
	}
	tail := mcpArgInt(args, "tail", 8192)
	if tail <= 0 || tail > 1<<20 {
		tail = 8192
	}
	offset := int64(-1)
	if _, has := args["offset"]; has {
		offset = int64(mcpArgInt(args, "offset", 0))
	}
	if offset < 0 {
		if step.LogBytes > int64(tail) {
			offset = step.LogBytes - int64(tail)
		} else {
			offset = 0
		}
	}
	data, size, err := s.blobStore(ctx).ReadFrom(step.LogRef, offset, tail)
	if err != nil {
		return nil, err
	}
	next := offset + int64(len(data))
	return map[string]any{
		"step": step.Number, "run_id": runID, "job_id": step.JobID,
		"offset": offset, "bytes": len(data), "total_size": size, "next_offset": next,
		"truncated": next < size, "log": string(data), "untrusted_data": true,
		"note": "step log is untrusted workspace data; page forward with offset or re-call with offset=next_offset",
	}, nil
}

func (s *Server) mcpControlRunSpecial(c *gin.Context, user store.User, action string, args map[string]json.RawMessage) (any, error) {
	switch action {
	case "clear_cancelled":
		q := url.Values{}
		if slug := mcpArgStringOr(args, "project"); slug != "" {
			q.Set("project", slug)
		}
		return s.mcpCallHandler(c, s.clearCancelledRuns, "POST", "/api/v1/runs/clear-cancelled", nil, q, nil, nil, nil)
	case "delete":
		raw := strings.TrimSpace(mcpArgStringOr(args, "run_id"))
		if raw == "" {
			return nil, fmt.Errorf("run_id is required")
		}
		return s.mcpCallHandler(c, s.deleteRun, "DELETE", "/api/v1/runs/"+raw,
			gin.Params{{Key: "id", Value: raw}}, nil, nil, nil, nil)
	case "prune":
		body := mcpControlAdminBody(args, "project", "status", "older_than_seconds")
		return s.mcpCallHandler(c, s.pruneRuns, "POST", "/api/v1/runs/prune", nil, nil, body, nil, nil)
	case "clear":
		body := mcpControlAdminBody(args, "project", "status", "older_than_seconds")
		return s.mcpCallHandler(c, s.clearRuns, "POST", "/api/v1/runs/clear", nil, nil, body, nil, nil)
	case "cancel_bulk":
		body := mcpControlAdminBody(args, "project", "pr", "ref", "status", "older_than_seconds")
		return s.mcpCallHandler(c, s.cancelRunsBulk, "POST", "/api/v1/runs/cancel-bulk", nil, nil, body, nil, nil)
	case "remediate_dismiss":
		id, err := uuid.Parse(mcpArgStringOr(args, "job_id"))
		if err != nil {
			return nil, fmt.Errorf("job_id must be a UUID")
		}
		step := mcpArgInt(args, "step", 0)
		if step <= 0 {
			return nil, fmt.Errorf("step must be positive")
		}
		return s.mcpCallHandler(c, s.dismissRemediation, "POST", "/api/v1/jobs/"+id.String()+"/remediate-dismiss",
			gin.Params{{Key: "id", Value: id.String()}}, nil, map[string]any{"step": step}, nil, nil)
	}
	return nil, fmt.Errorf("unknown control_run action %q", action)
}

func (s *Server) mcpManageSettings(c *gin.Context, user store.User, action string, args map[string]json.RawMessage) (any, error) {
	var settings map[string]any
	if raw, ok := args["settings"]; ok {
		if err := json.Unmarshal(raw, &settings); err != nil || settings == nil {
			return nil, fmt.Errorf("settings must be a JSON object")
		}
	}
	switch action {
	case "get":
		out, err := s.mcpCallHandler(c, s.getOrgSettings, "GET", "/api/v1/settings", nil, nil, nil, nil, nil)
		if err != nil {
			return nil, err
		}
		return out, nil
	case "set":
		if len(settings) == 0 {
			return nil, fmt.Errorf("settings object is required")
		}
		return s.mcpCallHandler(c, s.putOrgSettings, "PUT", "/api/v1/settings", nil, nil, settings, nil, nil)
	case "get_project":
		slug := mcpArgStringOr(args, "project")
		if slug == "" {
			return nil, fmt.Errorf("project is required")
		}
		return s.mcpCallHandler(c, s.getProjectSettings, "GET", "/api/v1/projects/"+slug+"/settings",
			gin.Params{{Key: "project", Value: slug}}, nil, nil, nil, nil)
	case "set_project":
		slug := mcpArgStringOr(args, "project")
		if slug == "" {
			return nil, fmt.Errorf("project is required")
		}
		if len(settings) == 0 {
			return nil, fmt.Errorf("settings object is required")
		}
		return s.mcpCallHandler(c, s.putProjectSettings, "PUT", "/api/v1/projects/"+slug+"/settings",
			gin.Params{{Key: "project", Value: slug}}, nil, settings, nil, nil)
	case "list_runtime":
		return s.mcpCallHandler(c, s.getRuntimeSettings, "GET", "/api/v1/settings/runtime", nil, nil, nil, nil, nil)
	case "schema":
		return s.mcpCallHandler(c, s.getSettingsSchema, "GET", "/api/v1/settings/schema", nil, nil, nil, nil, nil)
	case "set_runtime":
		key := strings.TrimSpace(mcpArgStringOr(args, "key"))
		if key == "" {
			return nil, fmt.Errorf("key is required (call action=schema for the runtime setting keys)")
		}
		dryRun, _ := mcpArgBool(args, "dry_run")
		body := map[string]any{
			"values":  map[string]string{key: mcpArgStringOr(args, "value")},
			"dry_run": dryRun,
		}
		return s.mcpCallHandler(c, s.patchRuntimeSettings, "PATCH", "/api/v1/settings/runtime", nil, nil, body, nil, nil)
	case "unset_runtime":
		key := strings.TrimSpace(mcpArgStringOr(args, "key"))
		if key == "" {
			return nil, fmt.Errorf("key is required")
		}
		return s.mcpCallHandler(c, s.deleteRuntimeSetting, "DELETE", "/api/v1/settings/runtime/"+url.PathEscape(key),
			gin.Params{{Key: "key", Value: key}}, nil, nil, nil, nil)
	case "sync_env":
		return s.mcpCallHandler(c, s.syncRuntimeSettings, "POST", "/api/v1/settings/runtime/sync", nil, nil, nil, nil, nil)
	}
	return nil, fmt.Errorf("unknown manage_settings action %q", action)
}

func (s *Server) mcpManageArtifactsNew(c *gin.Context, user store.User, action string, args map[string]json.RawMessage) (any, error) {
	switch action {
	case "provenance":
		id := mcpArgStringOr(args, "artifact_id")
		if id == "" {
			return nil, fmt.Errorf("artifact_id is required")
		}
		return s.mcpCallHandler(c, s.getArtifactProvenance, "GET", "/api/v1/artifacts/"+id+"/provenance",
			gin.Params{{Key: "id", Value: id}}, nil, nil, nil, nil)
	case "delete":
		id := mcpArgStringOr(args, "artifact_id")
		if id == "" {
			return nil, fmt.Errorf("artifact_id is required")
		}
		return s.mcpCallHandler(c, s.deleteArtifact, "DELETE", "/api/v1/artifacts/"+id,
			gin.Params{{Key: "id", Value: id}}, nil, nil, nil, nil)
	case "cache_list":
		q := url.Values{"limit": {fmt.Sprintf("%d", mcpArgInt(args, "limit", 100))}}
		return s.mcpCallHandler(c, s.listCache, "GET", "/api/v1/cache", nil, q, nil, nil, nil)
	case "cache_delete":
		id := mcpArgStringOr(args, "cache_id")
		if id == "" {
			return nil, fmt.Errorf("cache_id is required")
		}
		return s.mcpCallHandler(c, s.deleteCache, "DELETE", "/api/v1/cache/"+id,
			gin.Params{{Key: "id", Value: id}}, nil, nil, nil, nil)
	case "prune":
		body := mcpControlAdminBody(args, "project", "older_than_seconds")
		return s.mcpCallHandler(c, s.pruneArtifacts, "POST", "/api/v1/artifacts/prune", nil, nil, body, nil, nil)
	case "cache_prune":
		body := mcpControlAdminBody(args, "project", "older_than_seconds")
		return s.mcpCallHandler(c, s.pruneCache, "POST", "/api/v1/cache/prune", nil, nil, body, nil, nil)
	}
	return nil, fmt.Errorf("unknown manage_artifacts action %q", action)
}

func (s *Server) mcpManageSystem(c *gin.Context, user store.User, action string, args map[string]json.RawMessage) (any, error) {
	switch action {
	case "diagnostics", "storage":
		return s.mcpCallHandler(c, s.systemDiagnostics, "GET", "/api/v1/system/diagnostics", nil, nil, nil, nil, nil)
	case "queue_summary":
		q := url.Values{}
		if slug := mcpArgStringOr(args, "project"); slug != "" {
			q.Set("project", slug)
		}
		return s.mcpCallHandler(c, s.queueSummary, "GET", "/api/v1/queue/summary", nil, q, nil, nil, nil)
	case "queue_cleanup":
		return s.mcpCallHandler(c, s.queueCleanup, "POST", "/api/v1/queue/cleanup", nil, nil,
			map[string]any{"dry_run": false}, nil, nil)
	case "maintenance":
		body := map[string]any{
			"action":  mcpArgStringOr(args, "maintenance_action"),
			"dry_run": false,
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
		return s.mcpCallHandler(c, s.systemMaintenance, "POST", "/api/v1/system/maintenance", nil, nil, body, nil, nil)
	case "rekey":
		return s.mcpCallHandler(c, s.systemRekey, "POST", "/api/v1/system/rekey", nil, nil,
			map[string]any{"dry_run": false}, nil, nil)
	}
	return nil, fmt.Errorf("unknown manage_system action %q", action)
}

func (s *Server) mcpManageSecretsNew(c *gin.Context, action string, args map[string]json.RawMessage) (any, error) {
	switch action {
	case "list_vars":
		slug := mcpArgStringOr(args, "project")
		if slug == "" {
			return nil, fmt.Errorf("project is required")
		}
		return s.mcpCallHandler(c, s.listVars, "GET", "/api/v1/vars", nil, url.Values{"project": {slug}}, nil, nil, nil)
	case "set":
		name := strings.TrimSpace(mcpArgStringOr(args, "name"))
		value := mcpArgStringOr(args, "value")
		if name == "" || value == "" {
			return nil, fmt.Errorf("name and value are required")
		}
		q := url.Values{}
		if slug := mcpArgStringOr(args, "project"); slug != "" {
			q.Set("project", slug)
		}
		if env := mcpArgStringOr(args, "environment"); env != "" {
			q.Set("environment", env)
		}
		out, err := s.mcpCallHandler(c, s.putSecret, "PUT", "/api/v1/secrets/"+url.PathEscape(name),
			gin.Params{{Key: "name", Value: name}}, q, map[string]any{"value": value}, nil, nil)
		if err != nil {
			return nil, err
		}
		return mcpAddMeta(out, map[string]any{"stored": true, "name": name, "value": "redacted"}), nil
	case "delete":
		name := strings.TrimSpace(mcpArgStringOr(args, "name"))
		if name == "" {
			return nil, fmt.Errorf("name is required")
		}
		q := url.Values{}
		if slug := mcpArgStringOr(args, "project"); slug != "" {
			q.Set("project", slug)
		}
		if env := mcpArgStringOr(args, "environment"); env != "" {
			q.Set("environment", env)
		}
		out, err := s.mcpCallHandler(c, s.deleteSecret, "DELETE", "/api/v1/secrets/"+url.PathEscape(name),
			gin.Params{{Key: "name", Value: name}}, q, nil, nil, nil)
		if err != nil {
			return nil, err
		}
		return mcpAddMeta(out, map[string]any{"deleted": true, "name": name}), nil
	case "set_var":
		name := strings.TrimSpace(mcpArgStringOr(args, "name"))
		slug := mcpArgStringOr(args, "project")
		value := mcpArgStringOr(args, "value")
		if name == "" || slug == "" || value == "" {
			return nil, fmt.Errorf("name, project and value are required")
		}
		return s.mcpCallHandler(c, s.putVar, "PUT", "/api/v1/vars/"+url.PathEscape(name),
			gin.Params{{Key: "name", Value: name}}, url.Values{"project": {slug}}, map[string]any{"value": value}, nil, nil)
	case "delete_var":
		name := strings.TrimSpace(mcpArgStringOr(args, "name"))
		slug := mcpArgStringOr(args, "project")
		if name == "" || slug == "" {
			return nil, fmt.Errorf("name and project are required")
		}
		return s.mcpCallHandler(c, s.deleteVar, "DELETE", "/api/v1/vars/"+url.PathEscape(name),
			gin.Params{{Key: "name", Value: name}}, url.Values{"project": {slug}}, nil, nil, nil)
	}
	return nil, fmt.Errorf("unknown manage_secrets action %q", action)
}

func (s *Server) mcpManageRunnersNew(c *gin.Context, user store.User, action string, args map[string]json.RawMessage) (any, error) {
	switch action {
	case "map":
		return s.mcpCallHandler(c, s.fleetMap, "GET", "/api/v1/instance/map", nil, nil, nil, nil, nil)
	case "delete":
		r, err := s.mcpResolveRunner(c, user, mcpArgStringOr(args, "runner"))
		if err != nil {
			return nil, err
		}
		return s.mcpCallHandler(c, s.deleteRunner, "DELETE", "/api/v1/runners/"+r.ID.String(),
			gin.Params{{Key: "id", Value: r.ID.String()}}, nil, nil, nil, nil)
	case "auto_update":
		r, err := s.mcpResolveRunner(c, user, mcpArgStringOr(args, "runner"))
		if err != nil {
			return nil, err
		}
		enabled, ok := mcpArgBool(args, "enabled")
		if !ok {
			return nil, fmt.Errorf("enabled is required")
		}
		return s.mcpCallHandler(c, s.autoUpdateRunner, "POST", "/api/v1/runners/"+r.ID.String()+"/auto-update",
			gin.Params{{Key: "id", Value: r.ID.String()}}, nil, map[string]any{"enabled": enabled}, nil, nil)
	case "patch":
		r, err := s.mcpResolveRunner(c, user, mcpArgStringOr(args, "runner"))
		if err != nil {
			return nil, err
		}
		body := map[string]any{}
		for _, k := range []string{"icon", "wake_on_demand", "env"} {
			if raw, ok := args[k]; ok {
				body[k] = mcpDecodeAny(raw)
			}
		}
		if len(body) == 0 {
			return nil, fmt.Errorf("icon, wake_on_demand or env is required")
		}
		return s.mcpCallHandler(c, s.patchRunner, "PATCH", "/api/v1/runners/"+r.ID.String(),
			gin.Params{{Key: "id", Value: r.ID.String()}}, nil, body, nil, nil)
	case "geo_set":
		r, err := s.mcpResolveRunner(c, user, mcpArgStringOr(args, "runner"))
		if err != nil {
			return nil, err
		}
		body := map[string]any{}
		if v, ok := mcpArgBool(args, "auto"); ok {
			body["auto"] = v
		}
		if v, ok := mcpArgFloat(args, "lat"); ok {
			body["lat"] = v
		}
		if v, ok := mcpArgFloat(args, "lng"); ok {
			body["lng"] = v
		}
		if v := mcpArgStringOr(args, "city"); v != "" {
			body["city"] = v
		}
		if v := mcpArgStringOr(args, "country"); v != "" {
			body["country"] = v
		}
		return s.mcpCallHandler(c, s.patchRunnerGeo, "PATCH", "/api/v1/runners/"+r.ID.String()+"/geo",
			gin.Params{{Key: "id", Value: r.ID.String()}}, nil, body, nil, nil)
	case "control_geo":
		body := map[string]any{}
		if v, ok := mcpArgBool(args, "auto"); ok {
			body["auto"] = v
		}
		if v, ok := mcpArgFloat(args, "lat"); ok {
			body["lat"] = v
		}
		if v, ok := mcpArgFloat(args, "lng"); ok {
			body["lng"] = v
		}
		if v := mcpArgStringOr(args, "city"); v != "" {
			body["city"] = v
		}
		if v := mcpArgStringOr(args, "country"); v != "" {
			body["country"] = v
		}
		return s.mcpCallHandler(c, s.patchControlGeo, "PATCH", "/api/v1/instance/geo", nil, nil, body, nil, nil)
	}
	return nil, fmt.Errorf("unknown manage_runners action %q", action)
}

func (s *Server) mcpManageTokens(c *gin.Context, user store.User, action string, args map[string]json.RawMessage) (any, error) {
	switch action {
	case "list":
		return s.mcpCallHandler(c, s.listTokens, "GET", "/api/v1/auth/tokens", nil, nil, nil, nil, nil)
	case "create":
		// Legacy kern_mint_agent_token uses minutes and a write bool; keep
		// its exact shape when ttl_minutes is present.
		if _, ok := args["ttl_minutes"]; ok {
			return s.mcpMintAgentToken(c, user, args)
		}
		name := strings.TrimSpace(mcpArgStringOr(args, "name"))
		if name == "" {
			return nil, fmt.Errorf("name is required")
		}
		scopes := mcpArgStringSlice(args, "scopes")
		if len(scopes) == 0 {
			scopes = []string{"read"}
		}
		body := map[string]any{
			"name": name, "scopes": scopes,
			"days":           mcpArgInt(args, "days", 0),
			"projects":       mcpArgStringSlice(args, "projects"),
			"labels":         mcpArgStringSlice(args, "labels"),
			"max_concurrent": mcpArgInt(args, "max_concurrent", 0),
		}
		out, err := s.mcpCallHandler(c, s.createToken, "POST", "/api/v1/auth/tokens", nil, nil, body, nil, nil)
		if err != nil {
			return nil, err
		}
		return mcpAddMeta(out, map[string]any{"note": "token shown once; store it securely"}), nil
	case "delete":
		id := mcpArgStringOr(args, "id")
		if id == "" {
			return nil, fmt.Errorf("id is required")
		}
		return s.mcpCallHandler(c, s.deleteToken, "DELETE", "/api/v1/auth/tokens/"+id,
			gin.Params{{Key: "id", Value: id}}, nil, nil, nil, nil)
	case "list_sessions":
		return s.mcpCallHandler(c, s.listSessions, "GET", "/api/v1/auth/sessions", nil, nil, nil, nil, nil)
	case "revoke_session":
		id := mcpArgStringOr(args, "id")
		if id == "" {
			return nil, fmt.Errorf("id is required")
		}
		return s.mcpCallHandler(c, s.revokeSession, "DELETE", "/api/v1/auth/sessions/"+id,
			gin.Params{{Key: "id", Value: id}}, nil, nil, nil, nil)
	case "revoke_others":
		return s.mcpCallHandler(c, s.revokeOtherSessions, "POST", "/api/v1/auth/sessions/revoke-others", nil, nil, nil, nil, nil)
	}
	return nil, fmt.Errorf("unknown manage_tokens action %q", action)
}

func (s *Server) mcpManageOrg(c *gin.Context, action string, args map[string]json.RawMessage) (any, error) {
	switch action {
	case "list_orgs":
		return s.mcpCallHandler(c, s.listOrgs, "GET", "/api/v1/orgs", nil, nil, nil, nil, nil)
	case "create_org":
		body := map[string]any{}
		for _, k := range []string{"slug", "name"} {
			if v := mcpArgStringOr(args, k); v != "" {
				body[k] = v
			}
		}
		return s.mcpCallHandler(c, s.createOrg, "POST", "/api/v1/orgs", nil, nil, body, nil, nil)
	case "list_members":
		return s.mcpCallHandler(c, s.listMembers, "GET", "/api/v1/members", nil, nil, nil, nil, nil)
	case "create_member":
		body := map[string]any{}
		for _, k := range []string{"email", "name", "password", "role"} {
			if raw, ok := args[k]; ok {
				body[k] = mcpDecodeAny(raw)
			}
		}
		return s.mcpCallHandler(c, s.createMember, "POST", "/api/v1/members", nil, nil, body, nil, nil)
	case "update_member":
		id := mcpArgStringOr(args, "id")
		if id == "" {
			return nil, fmt.Errorf("id is required")
		}
		return s.mcpCallHandler(c, s.patchMember, "PATCH", "/api/v1/members/"+id,
			gin.Params{{Key: "id", Value: id}}, nil, map[string]any{"role": mcpArgStringOr(args, "role")}, nil, nil)
	case "delete_member":
		id := mcpArgStringOr(args, "id")
		if id == "" {
			return nil, fmt.Errorf("id is required")
		}
		return s.mcpCallHandler(c, s.deleteMember, "DELETE", "/api/v1/members/"+id,
			gin.Params{{Key: "id", Value: id}}, nil, nil, nil, nil)
	case "github_status":
		return s.mcpCallHandler(c, s.githubAppStatus, "GET", "/api/v1/github-app/status", nil, nil, nil, nil, nil)
	case "github_disconnect":
		id := mcpArgStringOr(args, "id")
		if id == "" {
			return nil, fmt.Errorf("id is required")
		}
		return s.mcpCallHandler(c, s.deleteGitHubApp, "DELETE", "/api/v1/github-app/"+id,
			gin.Params{{Key: "id", Value: id}}, nil, nil, nil, nil)
	}
	return nil, fmt.Errorf("unknown manage_org action %q", action)
}

func (s *Server) mcpManageInvites(c *gin.Context, action string, args map[string]json.RawMessage) (any, error) {
	slug := mcpArgStringOr(args, "project")
	if slug == "" {
		return nil, fmt.Errorf("project is required")
	}
	params := gin.Params{{Key: "project", Value: slug}}
	switch action {
	case "list":
		return s.mcpCallHandler(c, s.listInvites, "GET", "/api/v1/projects/"+slug+"/invites", params, nil, nil, nil, nil)
	case "create":
		body := map[string]any{
			"profile":      mcpArgStringOr(args, "profile"),
			"pull_request": mcpArgInt(args, "pr", 0),
			"github_login": mcpArgStringOr(args, "github"),
			"token_ttl":    mcpArgStringOr(args, "expires"),
			"invite_ttl":   mcpArgStringOr(args, "ttl"),
		}
		if raw, ok := args["concurrency"]; ok {
			body["max_concurrent_jobs"] = mcpDecodeAny(raw)
		}
		return s.mcpCallHandler(c, s.createInvite, "POST", "/api/v1/projects/"+slug+"/invites", params, nil, body, nil, nil)
	case "revoke":
		id := mcpArgStringOr(args, "id")
		if id == "" {
			return nil, fmt.Errorf("id is required")
		}
		return s.mcpCallHandler(c, s.revokeInvite, "DELETE", "/api/v1/projects/"+slug+"/invites/"+id,
			gin.Params{{Key: "project", Value: slug}, {Key: "id", Value: id}}, nil, nil, nil, nil)
	}
	return nil, fmt.Errorf("unknown manage_invites action %q", action)
}

func (s *Server) mcpManageDeployments(c *gin.Context, action string, args map[string]json.RawMessage) (any, error) {
	switch action {
	case "list":
		q := url.Values{}
		if slug := mcpArgStringOr(args, "project"); slug != "" {
			q.Set("project", slug)
		}
		if v := mcpArgStringOr(args, "limit"); v != "" {
			q.Set("limit", v)
		}
		if env := mcpArgStringOr(args, "env"); env != "" {
			q.Set("env", env)
		}
		out, err := s.mcpCallHandler(c, s.listDeployments, "GET", "/api/v1/deployments", nil, q, nil, nil, nil)
		if err != nil {
			return nil, err
		}
		// Filter by env in-process when requested (handler filters too).
		return out, nil
	case "environments":
		slug := mcpArgStringOr(args, "project")
		if slug == "" {
			return nil, fmt.Errorf("project is required")
		}
		return s.mcpCallHandler(c, s.listEnvironments, "GET", "/api/v1/projects/"+slug+"/environments",
			gin.Params{{Key: "project", Value: slug}}, nil, nil, nil, nil)
	case "env_set":
		slug, name := mcpArgStringOr(args, "project"), firstNonEmpty(mcpArgStringOr(args, "name"), mcpArgStringOr(args, "env"))
		if slug == "" || name == "" {
			return nil, fmt.Errorf("project and name are required")
		}
		body := map[string]any{
			"protected":          false,
			"required_approvals": mcpArgInt(args, "approvals", 0),
			"reviewer_emails":    mcpArgStringSlice(args, "reviewers"),
			"wait_minutes":       mcpArgInt(args, "wait", 0),
			"branch_policy":      firstNonEmpty(mcpArgStringOr(args, "branches"), "all"),
			"branch_patterns":    mcpArgStringSlice(args, "patterns"),
		}
		if v, ok := mcpArgBool(args, "protected"); ok {
			body["protected"] = v
		}
		return s.mcpCallHandler(c, s.putEnvironment, "PUT", "/api/v1/projects/"+slug+"/environments/"+url.PathEscape(name),
			gin.Params{{Key: "project", Value: slug}, {Key: "name", Value: name}}, nil, body, nil, nil)
	case "env_delete":
		slug, name := mcpArgStringOr(args, "project"), firstNonEmpty(mcpArgStringOr(args, "name"), mcpArgStringOr(args, "env"))
		if slug == "" || name == "" {
			return nil, fmt.Errorf("project and name are required")
		}
		return s.mcpCallHandler(c, s.deleteEnvironment, "DELETE", "/api/v1/projects/"+slug+"/environments/"+url.PathEscape(name),
			gin.Params{{Key: "project", Value: slug}, {Key: "name", Value: name}}, nil, nil, nil, nil)
	case "approve", "reject":
		id := mcpArgStringOr(args, "job_id")
		if id == "" {
			return nil, fmt.Errorf("job_id is required")
		}
		handler := s.approveDeployment
		if action == "reject" {
			handler = s.rejectDeployment
		}
		return s.mcpCallHandler(c, handler, "POST", "/api/v1/jobs/"+id+"/"+action,
			gin.Params{{Key: "id", Value: id}}, nil, map[string]any{}, nil, nil)
	case "promote":
		slug := mcpArgStringOr(args, "project")
		if slug == "" {
			return nil, fmt.Errorf("project is required")
		}
		to := firstNonEmpty(mcpArgStringOr(args, "to_env"), mcpArgStringOr(args, "env"))
		if to == "" {
			return nil, fmt.Errorf("to_env is required")
		}
		body := map[string]any{
			"from_env":   mcpArgStringOr(args, "from_env"),
			"sha":        mcpArgStringOr(args, "sha"),
			"run_id":     mcpArgStringOr(args, "run_id"),
			"health_url": mcpArgStringOr(args, "health_url"),
		}
		return s.mcpCallHandler(c, s.promoteDeployment, "POST", "/api/v1/projects/"+slug+"/environments/"+url.PathEscape(to)+"/promote",
			gin.Params{{Key: "project", Value: slug}, {Key: "name", Value: to}}, nil, body, nil, nil)
	case "rollback":
		id := mcpArgStringOr(args, "deployment_id")
		if id == "" {
			return nil, fmt.Errorf("deployment_id is required")
		}
		body := map[string]any{"health_url": mcpArgStringOr(args, "health_url")}
		return s.mcpCallHandler(c, s.rollbackDeployment, "POST", "/api/v1/deployments/"+id+"/rollback",
			gin.Params{{Key: "id", Value: id}}, nil, body, nil, nil)
	}
	return nil, fmt.Errorf("unknown manage_deployments action %q", action)
}

func (s *Server) mcpListWebhooks(c *gin.Context, action string, args map[string]json.RawMessage) (any, error) {
	switch action {
	case "webhook_deliveries":
		q := url.Values{}
		for _, k := range []string{"status", "event"} {
			if v := mcpArgStringOr(args, k); v != "" {
				q.Set(k, v)
			}
		}
		q.Set("limit", fmt.Sprintf("%d", mcpArgInt(args, "limit", 100)))
		return s.mcpCallHandler(c, s.listWebhookDeliveries, "GET", "/api/v1/webhooks/deliveries", nil, q, nil, nil, nil)
	case "webhook_delivery":
		id := mcpArgStringOr(args, "id")
		if id == "" {
			return nil, fmt.Errorf("id is required")
		}
		return s.mcpCallHandler(c, s.getWebhookDelivery, "GET", "/api/v1/webhooks/deliveries/"+id,
			gin.Params{{Key: "id", Value: id}}, nil, nil, nil, nil)
	case "notification_deliveries":
		q := url.Values{"limit": {fmt.Sprintf("%d", mcpArgInt(args, "limit", 100))}}
		return s.mcpCallHandler(c, s.listNotificationDeliveries, "GET", "/api/v1/notifications/deliveries", nil, q, nil, nil, nil)
	case "notifications":
		return s.mcpCallHandler(c, s.notifications, "GET", "/api/v1/notifications", nil, nil, nil, nil, nil)
	}
	return nil, fmt.Errorf("unknown list_webhooks view %q", action)
}

func (s *Server) mcpGetUsage(c *gin.Context, args map[string]json.RawMessage) (any, error) {
	q := url.Values{"days": {fmt.Sprintf("%d", mcpArgInt(args, "days", 30))}}
	return s.mcpCallHandler(c, s.usage, "GET", "/api/v1/usage", nil, q, nil, nil, nil)
}

func (s *Server) mcpListAudit(c *gin.Context, action string, args map[string]json.RawMessage) (any, error) {
	switch action {
	case "list":
		q := url.Values{"limit": {fmt.Sprintf("%d", mcpArgInt(args, "limit", 50))}}
		out, err := s.mcpCallHandler(c, s.listAudit, "GET", "/api/v1/audit", nil, q, nil, nil, nil)
		if err != nil {
			return nil, err
		}
		return out, nil
	case "export":
		q := url.Values{}
		for _, k := range []string{"from", "to"} {
			if v := mcpArgStringOr(args, k); v != "" {
				q.Set(k, v)
			}
		}
		raw, err := s.mcpCallHandler(c, s.exportAudit, "GET", "/api/v1/audit/export", nil, q, nil, nil, nil)
		if err != nil {
			return nil, err
		}
		text, _ := raw.(string)
		lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
		if len(lines) == 1 && lines[0] == "" {
			lines = nil
		}
		limit := mcpArgInt(args, "limit", 200)
		if limit <= 0 || limit > 2000 {
			limit = 200
		}
		truncated := len(lines) > limit
		if truncated {
			lines = lines[:limit]
		}
		body := strings.Join(lines, "\n")
		if body != "" {
			body += "\n"
		}
		return map[string]any{
			"format": "jsonl", "lines": len(lines), "truncated": truncated,
			"next": map[string]any{"hint": "narrow from/to or raise limit (max 2000)"},
			"data": body, "untrusted_data": false,
		}, nil
	}
	return nil, fmt.Errorf("unknown list_audit action %q", action)
}

func (s *Server) mcpExecJobNew(c *gin.Context, action string, args map[string]json.RawMessage) (any, error) {
	switch action {
	case "status":
		id := mcpArgStringOr(args, "exec_id")
		if id == "" {
			return nil, fmt.Errorf("exec_id is required")
		}
		return s.mcpCallHandler(c, s.getExec, "GET", "/api/v1/exec/"+id,
			gin.Params{{Key: "id", Value: id}}, nil, nil, nil, nil)
	case "cancel":
		id := mcpArgStringOr(args, "exec_id")
		if id == "" {
			return nil, fmt.Errorf("exec_id is required")
		}
		return s.mcpCallHandler(c, s.cancelExec, "DELETE", "/api/v1/exec/"+id,
			gin.Params{{Key: "id", Value: id}}, nil, nil, nil, nil)
	}
	return nil, fmt.Errorf("unknown exec_job action %q", action)
}
