package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/store"
)

func mcpGrantContext(user store.User, projects, labels, scopes []string, cap, pr int, tokenID uuid.UUID) *gin.Context {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/mcp", nil)
	c.Set(ctxUser, user)
	c.Set(ctxAuthKind, "api_token")
	c.Set(ctxAPIScopes, scopes)
	if projects != nil {
		c.Set(ctxTokenProjects, projects)
	}
	if labels != nil {
		c.Set(ctxTokenLabels, labels)
	}
	if cap > 0 {
		c.Set(ctxTokenCap, cap)
	}
	if pr > 0 {
		c.Set(ctxTokenPR, pr)
	}
	if tokenID != uuid.Nil {
		c.Set(ctxTokenID, tokenID)
		c.Set(ctxTokenName, "grant-caller")
		c.Set(ctxTokenPrefix, "kern_call")
	}
	return c
}

func TestMCPGrantRestrictedSurfaceDeniesUnrelatedTools(t *testing.T) {
	user := store.User{ID: uuid.New(), OrgID: uuid.New(), Role: "owner"}
	grants := []struct {
		name             string
		projects, labels []string
		scopes           []string
		cap, pr          int
	}{
		{"label-only", nil, []string{"linux"}, []string{"read", "write", "admin"}, 0, 0},
		{"cap-only", nil, nil, []string{"read", "write", "admin"}, 2, 0},
		{"mixed", []string{"herald"}, []string{"linux"}, []string{"read", "write", "admin"}, 2, 0},
	}
	denied := []struct {
		name string
		args map[string]any
	}{
		{"manage_org", map[string]any{"action": "list_orgs"}},
		{"manage_secrets", map[string]any{"action": "list"}},
		{"kern_list_secrets", map[string]any{"action": "list"}},
		{"manage_runners", map[string]any{"action": "list"}},
		{"kern_list_runners", map[string]any{"action": "list"}},
		{"kern_set_runner_drain", map[string]any{"runner": "m1", "draining": true}},
		{"kern_doctor", map[string]any{"project": "herald"}},
		{"doctor", map[string]any{"project": "herald"}},
		{"exec_job", map[string]any{"action": "run", "job_id": uuid.NewString(), "command": "id"}},
		{"kern_exec_job", map[string]any{"action": "run", "job_id": uuid.NewString(), "command": "id"}},
		{"list_audit", map[string]any{"action": "list"}},
		{"list_webhooks", map[string]any{"view": "webhook_deliveries"}},
		{"get_usage", map[string]any{}},
		{"manage_tokens", map[string]any{"action": "list_sessions"}},
		{"manage_artifacts", map[string]any{"action": "cache_list"}},
		{"manage_deployments", map[string]any{"action": "list"}},
		{"manage_deployments", map[string]any{"action": "rollback", "deployment_id": uuid.NewString()}},
		{"kern_approve_deployment", map[string]any{"job_id": uuid.NewString()}},
		{"control_run", map[string]any{"action": "approve", "run_id": uuid.NewString()}},
		{"kern_approve_run", map[string]any{"run_id": uuid.NewString()}},
		{"manage_project", map[string]any{"action": "create", "slug": "new"}},
		{"manage_settings", map[string]any{"action": "get"}},
		{"manage_settings", map[string]any{"action": "set", "settings": map[string]any{"self_heal": "on"}}},
		{"manage_settings", map[string]any{"action": "list_runtime"}},
		{"manage_settings", map[string]any{"action": "set_runtime", "key": "default_image", "value": "x"}},
		{"manage_settings", map[string]any{"action": "unset_runtime", "key": "default_image"}},
		{"manage_settings", map[string]any{"action": "sync_env"}},
		{"kern_get_settings", map[string]any{}},
		{"kern_set_settings", map[string]any{"key": "default_image", "value": "x"}},
		{"kern_unset_setting", map[string]any{"key": "default_image"}},
		{"kern_sync_settings_env", map[string]any{}},
		{"find_runs", map[string]any{"view": "queued"}},
	}
	for _, g := range grants {
		for _, d := range denied {
			for _, confirm := range []bool{false, true} {
				args := map[string]any{}
				for k, v := range d.args {
					args[k] = v
				}
				if confirm {
					args["confirm"] = true
				}
				c := mcpGrantContext(user, g.projects, g.labels, g.scopes, g.cap, g.pr, uuid.New())
				// Nil Store proves the outer grant guard rejects before any
				// preflight or handler side effect.
				text, isErr := mcpScopeCall(t, &Server{}, c, d.name, args)
				if !isErr || !strings.Contains(text, "not available") {
					t.Fatalf("%s %s confirm=%v: isErr=%v text=%q", g.name, d.name, confirm, isErr, text)
				}
				if strings.Contains(text, "preview") {
					t.Fatalf("%s %s confirm=%v returned a preview envelope: %q", g.name, d.name, confirm, text)
				}
			}
		}
	}
}

func TestMCPPRGrantLimitsApplyWithoutProjectList(t *testing.T) {
	user := store.User{ID: uuid.New(), OrgID: uuid.New(), Role: "owner"}
	c := mcpGrantContext(user, nil, nil, []string{"read", "write", "admin"}, 0, 120, uuid.New())
	for _, d := range []struct {
		name string
		args map[string]any
	}{
		{"manage_tokens", map[string]any{"action": "list_sessions"}},
		{"manage_secrets", map[string]any{"action": "list"}},
		{"manage_runners", map[string]any{"action": "list"}},
		{"manage_project", map[string]any{"action": "sync", "project": "herald"}},
		{"manage_invites", map[string]any{"action": "list", "project": "herald"}},
		{"control_run", map[string]any{"action": "approve", "run_id": uuid.NewString()}},
	} {
		text, isErr := mcpScopeCall(t, &Server{}, c, d.name, d.args)
		if !isErr || !strings.Contains(text, "limited to pull request #120") {
			t.Fatalf("PR token %s: isErr=%v text=%q", d.name, isErr, text)
		}
	}
	// PR tools remain allowed by the surface guard; object checks apply later.
	allowed := mcpGrantContext(user, nil, nil, []string{"read", "write"}, 0, 120, uuid.New())
	if err := (&Server{}).mcpToolAllowed(allowed, "get_project", "summary", map[string]json.RawMessage{
		"project": json.RawMessage(`"herald"`),
	}); err != nil {
		t.Fatalf("PR project read denied: %v", err)
	}
	if err := (&Server{}).mcpToolAllowed(allowed, "manage_tokens", "list_sessions", map[string]json.RawMessage{}); err == nil {
		t.Fatal("PR-only token reached session management")
	}
}

func TestMCPRestrictedDiscoveryAndResources(t *testing.T) {
	user := store.User{ID: uuid.New(), OrgID: uuid.New(), Role: "owner"}
	labelOnly := mcpGrantContext(user, nil, []string{"linux"}, []string{"read", "write", "admin"}, 0, 0, uuid.New())
	prOnly := mcpGrantContext(user, nil, nil, []string{"read"}, 0, 77, uuid.New())
	hidden := []string{"exec_job", "manage_runners", "manage_secrets", "manage_org", "list_webhooks", "get_usage", "list_audit", "doctor"}
	allowed := []string{"whoami", "find_projects", "get_project", "find_runs", "get_run", "control_run", "manage_artifacts", "manage_tokens", "manage_invites", "manage_deployments"}
	for _, c := range []*gin.Context{labelOnly, mcpGrantContext(user, nil, nil, []string{"read", "write"}, 1, 0, uuid.New())} {
		visible := map[string]bool{}
		for _, tool := range mcpVisibleTools(c) {
			visible[tool.Name] = true
		}
		for _, name := range hidden {
			if visible[name] {
				t.Errorf("restricted token is offered %s", name)
			}
		}
		for _, name := range allowed {
			if !visible[name] {
				t.Errorf("restricted token is missing allowed tool %s", name)
			}
		}
		resp := (&Server{}).mcpHandle(c, rpcRequest{JSONRPC: "2.0", ID: json.RawMessage(`1`), Method: "tools/list"})
		result, ok := resp.Result.(map[string]any)
		if !ok {
			t.Fatalf("tools/list result type %T", resp.Result)
		}
		tools, ok := result["tools"].([]mcpTool)
		if !ok || len(tools) == 0 {
			t.Fatalf("tools/list result = %#v", result)
		}
		for _, tool := range tools {
			for _, name := range hidden {
				if tool.Name == name {
					t.Errorf("tools/list exposed %s to restricted token", name)
				}
			}
		}
		res := (&Server{}).mcpResources(c, rpcRequest{ID: json.RawMessage(`1`)})
		body, _ := json.Marshal(res.Result)
		if strings.Contains(string(body), "fleet/status") {
			t.Fatalf("restricted resource list exposed fleet status: %s", body)
		}
		tpl := (&Server{}).mcpResourceTemplates(c, rpcRequest{ID: json.RawMessage(`1`)})
		tplBody, _ := json.Marshal(tpl.Result)
		if strings.Contains(string(tplBody), "audit/export") {
			t.Fatalf("restricted templates exposed audit export: %s", tplBody)
		}
	}
	// PR tokens get only their PR tools and no resources/templates.
	visible := map[string]bool{}
	for _, tool := range mcpVisibleTools(prOnly) {
		visible[tool.Name] = true
		if !mcpPRToolListed(tool.Name) {
			t.Errorf("PR token offered %s", tool.Name)
		}
	}
	if len(visible) == 0 || !visible["get_run"] || visible["manage_tokens"] || visible["start_run"] {
		t.Fatalf("PR visible tools = %v", visible)
	}
	if res := (&Server{}).mcpResources(prOnly, rpcRequest{ID: json.RawMessage(`1`)}); !strings.Contains(mustJSONString(res.Result), `"resources":[]`) {
		t.Fatalf("PR resources = %s", mustJSONString(res.Result))
	}
	if tpl := (&Server{}).mcpResourceTemplates(prOnly, rpcRequest{ID: json.RawMessage(`1`)}); !strings.Contains(mustJSONString(tpl.Result), `"resourceTemplates":[]`) {
		t.Fatalf("PR templates = %s", mustJSONString(tpl.Result))
	}
	// Resources denied before any store access on restricted/PR grants.
	for _, tc := range []struct {
		name    string
		c       *gin.Context
		uri     string
		wantErr string
	}{
		{"fleet label-only", labelOnly, "kern://fleet/status", "fleet status is not available"},
		{"audit label-only", labelOnly, "kern://audit/export", "audit export is not available"},
		{"pr resources", prOnly, "kern://projects/herald/workflows", "resources are not available"},
	} {
		resp := (&Server{}).mcpResourceRead(tc.c, rpcRequest{ID: json.RawMessage(`1`), Params: json.RawMessage(`{"uri":"` + tc.uri + `"}`)})
		if resp.Error == nil || !strings.Contains(resp.Error.Message, tc.wantErr) {
			t.Fatalf("%s: resp=%#v", tc.name, resp.Error)
		}
	}
}

func mustJSONString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestMCPLabelAndCapOnlyAllowedRunWorkDB(t *testing.T) {
	ctx, st, s, owner, suffix := newMCPDBTestServer(t)
	proj, err := st.CreateProject(ctx, owner.OrgID, "grant-a-"+suffix, "Grant A", "", "", "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, err := st.UpsertWorkflow(ctx, proj.ID, ".github/workflows/ci.yml", "CI")
	if err != nil {
		t.Fatalf("workflow: %v", err)
	}
	ver, err := st.PutWorkflowVersion(ctx, wf.ID, "sha-"+suffix, "on: push", nil, true, nil, nil, true)
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	mkRun := func(tag string) store.Run {
		t.Helper()
		run, err := st.CreateRun(ctx, store.CreateRunParams{
			ProjectID: proj.ID, WorkflowID: wf.ID, WorkflowVersionID: ver.ID,
			Event: "workflow_dispatch", Ref: "refs/heads/main", SHA: "sha-" + suffix,
		}, []store.JobSeed{{Key: "test", JobKey: "test", Name: "test", Needs: []string{}, RunsOn: []string{"linux"}}})
		if err != nil {
			t.Fatalf("run %s: %v", tag, err)
		}
		return run
	}
	runLabel, runCap, runMixed := mkRun("label"), mkRun("cap"), mkRun("mixed")
	grants := []struct {
		name     string
		labels   []string
		cap      int
		projects []string
		run      store.Run
	}{
		{"label-only", []string{"linux"}, 0, nil, runLabel},
		{"cap-only", nil, 2, nil, runCap},
		{"mixed", []string{"linux"}, 2, []string{proj.Slug}, runMixed},
	}
	for _, g := range grants {
		newCtx := func() *gin.Context {
			return mcpGrantContext(owner, g.projects, g.labels, []string{"read", "write", "admin"}, g.cap, 0, uuid.New())
		}
		for _, tc := range []struct {
			tool string
			args map[string]any
			want string
		}{
			{"find_projects", map[string]any{"view": "projects"}, proj.Slug},
			{"kern_list_projects", map[string]any{"view": "projects"}, proj.Slug},
			{"get_project", map[string]any{"project": proj.Slug, "view": "summary"}, proj.Slug},
			{"kern_get_project", map[string]any{"project": proj.Slug, "view": "workflows"}, "ci.yml"},
			{"find_runs", map[string]any{"view": "runs", "project": proj.Slug}, g.run.ID.String()},
			{"kern_list_runs", map[string]any{"view": "runs", "project": proj.Slug}, g.run.ID.String()},
			{"get_run", map[string]any{"run_id": g.run.ID.String()}, g.run.ID.String()},
			{"manage_artifacts", map[string]any{"action": "list", "run_id": g.run.ID.String()}, ""},
			{"manage_invites", map[string]any{"action": "list", "project": proj.Slug}, "invites"},
		} {
			text, isErr := mcpScopeCall(t, s, newCtx(), tc.tool, tc.args)
			if isErr {
				t.Fatalf("%s %s denied: %s", g.name, tc.tool, text)
			}
			if tc.want != "" && !strings.Contains(text, tc.want) {
				t.Fatalf("%s %s result missing %q: %s", g.name, tc.tool, tc.want, text)
			}
		}
		// Preview does not mutate; confirmation performs the allowed write.
		text, isErr := mcpScopeCall(t, s, newCtx(), "control_run", map[string]any{"action": "cancel", "run_id": g.run.ID.String()})
		if isErr {
			t.Fatalf("%s cancel preview denied: %s", g.name, text)
		}
		if preview := mcpScopeJSON(t, text); preview["preview"] != true {
			t.Fatalf("%s expected preview, got %v", g.name, preview)
		}
		if cur, err := st.Run(ctx, g.run.ID); err != nil || cur.Status == "cancelled" {
			t.Fatalf("%s preview mutated run: status=%q err=%v", g.name, cur.Status, err)
		}
		text, isErr = mcpScopeCall(t, s, newCtx(), "control_run", map[string]any{"action": "cancel", "run_id": g.run.ID.String(), "confirm": true})
		if isErr {
			t.Fatalf("%s cancel denied: %s", g.name, text)
		}
		if cur, err := st.Run(ctx, g.run.ID); err != nil || cur.Status != "cancelled" {
			t.Fatalf("%s confirmed cancel did not cancel run: status=%q err=%v", g.name, cur.Status, err)
		}
		// Allowed project resource, denied audit resource even with admin scope.
		resp := s.mcpResourceRead(newCtx(), rpcRequest{ID: json.RawMessage(`1`), Params: json.RawMessage(`{"uri":"kern://projects/` + proj.Slug + `/workflows"}`)})
		if resp.Error != nil || !strings.Contains(mustJSONString(resp.Result), "ci.yml") {
			t.Fatalf("%s project workflows resource failed: err=%v result=%s", g.name, resp.Error, mustJSONString(resp.Result))
		}
		denied := s.mcpResourceRead(newCtx(), rpcRequest{ID: json.RawMessage(`1`), Params: json.RawMessage(`{"uri":"kern://audit/export"}`)})
		if denied.Error == nil || !strings.Contains(denied.Error.Message, "not available to restricted") {
			t.Fatalf("%s audit resource not denied: %#v", g.name, denied.Error)
		}
	}
}

func TestMCPTokenMintNarrowingSharedDB(t *testing.T) {
	ctx, st, s, owner, suffix := newMCPDBTestServer(t)
	projA, err := st.CreateProject(ctx, owner.OrgID, "mint-a-"+suffix, "A", "", "", "", "main")
	if err != nil {
		t.Fatalf("project A: %v", err)
	}
	projB, err := st.CreateProject(ctx, owner.OrgID, "mint-b-"+suffix, "B", "", "", "", "main")
	if err != nil {
		t.Fatalf("project B: %v", err)
	}
	callerID := uuid.New()
	newCaller := func() *gin.Context {
		return mcpGrantContext(owner, []string{projA.Slug}, []string{"linux"}, []string{"read", "write"}, 2, 0, callerID)
	}
	findToken := func(id uuid.UUID) store.APIToken {
		t.Helper()
		tokens, err := st.ListAPITokens(ctx, owner.ID)
		if err != nil {
			t.Fatalf("list tokens: %v", err)
		}
		for _, tok := range tokens {
			if tok.ID == id {
				return tok
			}
		}
		t.Fatalf("minted token %s not found", id)
		return store.APIToken{}
	}

	// TTL-based canonical create: narrowed successfully and capped at 2.
	text, isErr := mcpScopeCall(t, s, newCaller(), "manage_tokens", map[string]any{
		"action": "create", "name": "child-ttl", "scopes": []string{"read", "write"},
		"ttl_minutes": 30, "projects": []string{projA.Slug}, "labels": []string{"linux"}, "max_concurrent": 2,
	})
	if isErr {
		t.Fatalf("TTL child create denied: %s", text)
	}
	res := mcpScopeJSON(t, text)
	if res["token"] == "" || res["max_concurrent"] != float64(2) {
		t.Fatalf("TTL child response = %v", res)
	}
	childID, _ := uuid.Parse(strings.TrimSpace(res["id"].(string)))
	child := findToken(childID)
	if child.MaxConcurrentJobs != 2 || len(child.Projects) != 1 || child.Projects[0] != projA.Slug {
		t.Fatalf("TTL child record = %+v", child)
	}
	if child.ExpiresAt == nil {
		t.Fatal("TTL child has no expiry")
	}
	if d := time.Until(*child.ExpiresAt); d < 29*time.Minute || d > 31*time.Minute {
		t.Fatalf("TTL child expiry = %v, want ~30m", d)
	}
	var auditMeta string
	if err := st.Pool().QueryRow(ctx, `SELECT metadata::text FROM audit_events
		WHERE org_id = $1 AND action = 'token.create' AND target = 'child-ttl'
		ORDER BY created_at DESC LIMIT 1`, owner.OrgID).Scan(&auditMeta); err != nil {
		t.Fatalf("token.create audit: %v", err)
	}
	if !strings.Contains(auditMeta, `"token_id": "`+callerID.String()+`"`) ||
		!strings.Contains(auditMeta, `"agent": true`) {
		t.Fatalf("token.create audit missing token identity/agent: %s", auditMeta)
	}

	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"unlimited cap", map[string]any{"action": "create", "name": "bad", "ttl_minutes": 30, "projects": []string{projA.Slug}, "labels": []string{"linux"}}, "capped token cannot mint"},
		{"higher cap", map[string]any{"action": "create", "name": "bad", "ttl_minutes": 30, "projects": []string{projA.Slug}, "labels": []string{"linux"}, "max_concurrent": 3}, "capped token cannot mint"},
		{"wider project", map[string]any{"action": "create", "name": "bad", "ttl_minutes": 30, "projects": []string{projB.Slug}, "max_concurrent": 2}, "outside this token's grant"},
		{"wider labels", map[string]any{"action": "create", "name": "bad", "ttl_minutes": 30, "projects": []string{projA.Slug}, "labels": []string{"macos"}, "max_concurrent": 2}, "outside this token's grant"},
		{"broader scope", map[string]any{"action": "create", "name": "bad", "scopes": []string{"read", "write", "admin"}, "ttl_minutes": 30, "projects": []string{projA.Slug}, "labels": []string{"linux"}, "max_concurrent": 2}, "broader scope"},
		{"unrestricted projects", map[string]any{"action": "create", "name": "bad", "ttl_minutes": 30, "max_concurrent": 2}, "cannot mint an unrestricted"},
	} {
		text, isErr := mcpScopeCall(t, s, newCaller(), "manage_tokens", tc.args)
		if !isErr || !strings.Contains(text, tc.want) {
			t.Fatalf("TTL negative %s: isErr=%v text=%q want %q", tc.name, isErr, text, tc.want)
		}
	}

	// Legacy alias without ttl_minutes goes through the shared REST create
	// handler and must narrow identically.
	text, isErr = mcpScopeCall(t, s, newCaller(), "kern_mint_agent_token", map[string]any{
		"name": "legacy-child", "write": true, "projects": []string{projA.Slug},
		"labels": []string{"linux"}, "max_concurrent": 2,
	})
	if isErr {
		t.Fatalf("legacy child create denied: %s", text)
	}
	legacyRes := mcpScopeJSON(t, text)
	tokenStr, _ := legacyRes["token"].(string)
	if !strings.HasPrefix(tokenStr, auth.APIPrefix) {
		t.Fatalf("legacy child response = %v", legacyRes)
	}
	recMap, _ := legacyRes["record"].(map[string]any)
	if recMap["max_concurrent_jobs"] != float64(2) {
		t.Fatalf("legacy child record = %v", recMap)
	}
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"legacy unlimited", map[string]any{"name": "bad", "write": true, "projects": []string{projA.Slug}, "labels": []string{"linux"}}, "capped token cannot mint"},
		{"legacy higher", map[string]any{"name": "bad", "write": true, "projects": []string{projA.Slug}, "labels": []string{"linux"}, "max_concurrent": 3}, "capped token cannot mint"},
		{"legacy wider project", map[string]any{"name": "bad", "write": true, "projects": []string{projB.Slug}, "max_concurrent": 2}, "outside this token's grant"},
	} {
		text, isErr := mcpScopeCall(t, s, newCaller(), "kern_mint_agent_token", tc.args)
		if !isErr || !strings.Contains(text, tc.want) {
			t.Fatalf("legacy negative %s: isErr=%v text=%q want %q", tc.name, isErr, text, tc.want)
		}
	}
	// Legacy alias with ttl_minutes uses the agent mint path and its expiry.
	text, isErr = mcpScopeCall(t, s, newCaller(), "kern_mint_agent_token", map[string]any{
		"name": "legacy-ttl", "write": false, "ttl_minutes": 15,
		"projects": []string{projA.Slug}, "labels": []string{"linux"}, "max_concurrent": 1,
	})
	if isErr {
		t.Fatalf("legacy TTL create denied: %s", text)
	}
	ttlRes := mcpScopeJSON(t, text)
	ttlID, _ := uuid.Parse(strings.TrimSpace(ttlRes["id"].(string)))
	ttlTok := findToken(ttlID)
	if ttlTok.MaxConcurrentJobs != 1 || ttlTok.ExpiresAt == nil {
		t.Fatalf("legacy TTL token = %+v", ttlTok)
	}
	if d := time.Until(*ttlTok.ExpiresAt); d < 14*time.Minute || d > 16*time.Minute {
		t.Fatalf("legacy TTL expiry = %v, want ~15m", d)
	}

	// PR-limited callers cannot mint at all, including through the shared rule.
	prCtx := mcpGrantContext(owner, []string{projA.Slug}, nil, []string{"read", "write"}, 0, 12, uuid.New())
	if err := narrowTokenMint(prCtx, owner, []string{"read"}, []string{projA.Slug}, nil, 0); err == nil || !strings.Contains(err.Error(), "pull request") {
		t.Fatalf("PR narrowTokenMint error = %v", err)
	}
	text, isErr = mcpScopeCall(t, s, prCtx, "manage_tokens", map[string]any{"action": "create", "name": "pr-child", "ttl_minutes": 15})
	if !isErr || !strings.Contains(text, "limited to pull request") {
		t.Fatalf("PR MCP mint: isErr=%v text=%q", isErr, text)
	}
}

func TestMCPWritePolicyClassificationAndReproAuditDB(t *testing.T) {
	for _, tool := range []string{"start_run", "offload_command", "reproduce_patch"} {
		p := mcpPolicyFor(tool, "")
		if p.Scope != "write" || p.Confirm || p.Role != "" {
			t.Fatalf("%s policy = %+v, want write without confirm/role", tool, p)
		}
	}
	st, ctx, _ := openHATestStore(t)
	user, token := bootstrapHAUser(t, ctx, st, "agent-repro-audit", "agent-pass-123456")
	slug := "repro-audit-" + uuid.NewString()[:8]
	if _, err := st.CreateProject(ctx, user.OrgID, slug, "Repro audit", "", "owner/"+slug, "", "main"); err != nil {
		t.Fatalf("project: %v", err)
	}
	_, router := newHATestServer(t, st, nil, nil, nil, nil)
	var tokRec struct {
		ID     uuid.UUID
		Name   string
		Prefix string
	}
	if err := st.Pool().QueryRow(ctx, `SELECT id, name, prefix FROM api_tokens
		WHERE user_id = $1 ORDER BY created_at DESC LIMIT 1`, user.ID).Scan(&tokRec.ID, &tokRec.Name, &tokRec.Prefix); err != nil {
		t.Fatalf("caller token record: %v", err)
	}
	countAction := func(action string) int {
		t.Helper()
		var n int
		if err := st.Pool().QueryRow(ctx, `SELECT count(*) FROM audit_events
			WHERE org_id = $1 AND action = $2`, user.OrgID, action).Scan(&n); err != nil {
			t.Fatalf("count audit %s: %v", action, err)
		}
		return n
	}
	marker := "SYNTHETIC_PATCH_SECRET_MARKER"
	patch := "diff --git a/hello.txt b/hello.txt\n--- a/hello.txt\n+++ b/hello.txt\n@@ -1 +1 @@\n-old\n+" + marker + "\n"
	beforeRepro, beforeMCP := countAction("run.repro"), countAction("mcp.reproduce_patch")
	isErr, text := mcpToolCall(t, router, token, "kern_exec_repro", map[string]any{
		"project": slug, "patch_diff": patch, "command": "true", "sha": "abc123",
	})
	if isErr {
		t.Fatalf("reproduce_patch failed: %s", text)
	}
	if got := countAction("run.repro"); got != beforeRepro+1 {
		t.Fatalf("run.repro audit rows = %d, want %d (no duplicate)", got, beforeRepro+1)
	}
	if got := countAction("mcp.reproduce_patch"); got != beforeMCP+1 {
		t.Fatalf("mcp.reproduce_patch audit rows = %d, want %d", got, beforeMCP+1)
	}
	rows, err := st.Pool().Query(ctx, `SELECT action, target, metadata::text FROM audit_events
		WHERE org_id = $1 AND action IN ('run.repro','mcp.reproduce_patch')
		ORDER BY created_at DESC LIMIT 2`, user.OrgID)
	if err != nil {
		t.Fatalf("read audit rows: %v", err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var action, target, meta string
		if err := rows.Scan(&action, &target, &meta); err != nil {
			t.Fatal(err)
		}
		seen++
		if !strings.Contains(meta, tokRec.ID.String()) || !strings.Contains(meta, tokRec.Name) || !strings.Contains(meta, tokRec.Prefix) {
			t.Fatalf("%s audit missing token id/name/prefix: %s", action, meta)
		}
		if strings.Contains(meta, marker) {
			t.Fatalf("%s audit leaked patch content: %s", action, meta)
		}
		if strings.Contains(meta, "command") || strings.Contains(meta, "patch_diff") {
			t.Fatalf("%s audit unexpectedly carries command/patch: %s", action, meta)
		}
	}
	if seen != 2 || rows.Err() != nil {
		t.Fatalf("audit rows seen=%d err=%v", seen, rows.Err())
	}

	// Failed repro call and risky preview must not log successful write rows.
	if isErr, _ := mcpToolCall(t, router, token, "kern_exec_repro", map[string]any{
		"project": slug, "patch_diff": "not a diff", "command": "true",
	}); !isErr {
		t.Fatal("invalid patch unexpectedly succeeded")
	}
	var runID string
	if err := st.Pool().QueryRow(ctx, `SELECT id::text FROM workflow_runs
		WHERE project_id = (SELECT id FROM projects WHERE slug = $1) ORDER BY created_at DESC LIMIT 1`, slug).Scan(&runID); err != nil {
		t.Fatalf("seed run id: %v", err)
	}
	isErr, preview := mcpToolCall(t, router, token, "control_run", map[string]any{
		"action": "cancel", "run_id": runID, "confirm": false,
	})
	if isErr || !strings.Contains(preview, `"preview": true`) && !strings.Contains(preview, `"preview":true`) {
		t.Fatalf("preview call: isErr=%v text=%s", isErr, preview)
	}
	if got := countAction("run.repro"); got != beforeRepro+1 {
		t.Fatalf("failed repro added audit rows: %d", got)
	}
	if got := countAction("mcp.reproduce_patch"); got != beforeMCP+1 {
		t.Fatalf("failed repro added mcp audit rows: %d", got)
	}
	if got := countAction("mcp.control_run"); got != 0 {
		t.Fatalf("preview logged successful mcp.control_run audit: %d", got)
	}
	// Read-scope refusal fails before the write audit.
	var roRec struct {
		ID     uuid.UUID
		Name   string
		Prefix string
	}
	roRaw, roHash, err := auth.NewToken(auth.APIPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Pool().QueryRow(ctx, `INSERT INTO api_tokens
		(user_id, name, prefix, token_hash, scopes, projects, labels, max_concurrent_jobs)
		VALUES ($1, 'read-only-repro', $2, $3, ARRAY['read'], '{}', '{}', 0)
		RETURNING id, name, prefix`, user.ID, auth.TokenPrefix(roRaw), roHash).Scan(&roRec.ID, &roRec.Name, &roRec.Prefix); err != nil {
		t.Fatalf("insert read-only token: %v", err)
	}
	if isErr, text := mcpToolCall(t, router, roRaw, "start_run", map[string]any{"project": slug}); !isErr || !strings.Contains(text, "write scope") {
		t.Fatalf("read-only start_run: isErr=%v text=%q", isErr, text)
	}
	if got := countAction("mcp.start_run"); got != 0 {
		t.Fatalf("read-only refusal logged mcp.start_run: %d", got)
	}
}
