package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/config"
	"github.com/dvorinka/kern/internal/store"
)

func mcpScopeContext(user store.User, projects, scopes []string) *gin.Context {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/mcp", nil)
	c.Set(ctxUser, user)
	c.Set(ctxAuthKind, "api_token")
	c.Set(ctxAPIScopes, scopes)
	if projects != nil {
		c.Set(ctxTokenProjects, projects)
	}
	return c
}

func mcpScopeRawArgs(t *testing.T, args map[string]any) map[string]json.RawMessage {
	t.Helper()
	out := make(map[string]json.RawMessage, len(args))
	for k, v := range args {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal arg %s: %v", k, err)
		}
		out[k] = raw
	}
	return out
}

func mcpScopeCall(t *testing.T, s *Server, c *gin.Context, name string, args map[string]any) (string, bool) {
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	params, err := json.Marshal(map[string]any{"name": name, "arguments": args})
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	resp := s.mcpCall(c, rpcRequest{ID: json.RawMessage(`1`), Params: params})
	if resp == nil {
		t.Fatal("nil rpc response")
	}
	if resp.Error != nil {
		t.Fatalf("rpc error %d: %s", resp.Error.Code, resp.Error.Message)
	}
	data, err := json.Marshal(resp.Result)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	var env struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		t.Fatalf("decode envelope: %v (%s)", err, data)
	}
	if len(env.Content) == 0 {
		t.Fatalf("envelope has no content: %s", data)
	}
	return env.Content[0].Text, env.IsError
}

func mcpScopeJSON(t *testing.T, text string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("decode tool payload %q: %v", text, err)
	}
	return out
}

func TestMCPProjectScopedSessionActionsDeniedBeforePreflight(t *testing.T) {
	scopedUser := store.User{ID: uuid.New(), OrgID: uuid.New(), Role: "owner"}
	unscoped := mcpScopeContext(scopedUser, nil, []string{"read", "write"})
	for _, action := range []string{"list_sessions", "revoke_session", "revoke_others"} {
		args := map[string]any{"action": action}
		if action == "revoke_session" {
			args["id"] = uuid.NewString()
		}
		if err := (&Server{}).mcpToolAllowed(unscoped, "manage_tokens", action, mcpScopeRawArgs(t, args)); err != nil {
			t.Fatalf("unscoped token must keep session flow %s: %v", action, err)
		}
		scoped := mcpScopeContext(scopedUser, []string{"herald"}, []string{"read", "write"})
		if err := (&Server{}).mcpToolAllowed(scoped, "manage_tokens", action, mcpScopeRawArgs(t, args)); err == nil || !strings.Contains(err.Error(), "not available to project-scoped tokens") {
			t.Fatalf("scoped token %s allowed: %v", action, err)
		}
		for _, confirm := range []bool{false, true} {
			callArgs := map[string]any{"action": action}
			if action == "revoke_session" {
				callArgs["id"] = uuid.NewString()
			}
			if confirm {
				callArgs["confirm"] = true
			}
			// Nil Store proves the outer guard rejects before preflight or handler.
			text, isErr := mcpScopeCall(t, &Server{}, mcpScopeContext(scopedUser, []string{"herald"}, []string{"read", "write"}), "manage_tokens", callArgs)
			if !isErr || !strings.Contains(text, "not available to project-scoped tokens") {
				t.Fatalf("scoped token %s confirm=%v: isErr=%v text=%q", action, confirm, isErr, text)
			}
		}
	}
	for _, action := range []string{"list", "create", "delete"} {
		args := map[string]any{"action": action, "name": "agent", "id": uuid.NewString()}
		if err := (&Server{}).mcpToolAllowed(mcpScopeContext(scopedUser, []string{"herald"}, []string{"read", "write"}), "manage_tokens", action, mcpScopeRawArgs(t, args)); err != nil {
			t.Fatalf("scoped token token action %s should stay allowed: %v", action, err)
		}
	}
}

func TestMCPProjectScopedControlRunClearCancelledRequiresGrantedProject(t *testing.T) {
	scopedUser := store.User{ID: uuid.New(), OrgID: uuid.New(), Role: "owner"}
	s := &Server{}
	scoped := func() *gin.Context {
		return mcpScopeContext(scopedUser, []string{"herald"}, []string{"read", "write"})
	}
	if err := s.mcpToolAllowed(scoped(), "control_run", "clear_cancelled", mcpScopeRawArgs(t, map[string]any{})); err == nil || !strings.Contains(err.Error(), "project must be one of") {
		t.Fatalf("missing project allowed for scoped token: %v", err)
	}
	if err := s.mcpToolAllowed(scoped(), "control_run", "clear_cancelled", mcpScopeRawArgs(t, map[string]any{"project": "other"})); err == nil || !strings.Contains(err.Error(), "project must be one of") {
		t.Fatalf("ungranted project allowed for scoped token: %v", err)
	}
	if err := s.mcpToolAllowed(scoped(), "control_run", "clear_cancelled", mcpScopeRawArgs(t, map[string]any{"project": "herald"})); err != nil {
		t.Fatalf("granted project denied for scoped token: %v", err)
	}
	if err := s.mcpToolAllowed(mcpScopeContext(scopedUser, nil, []string{"read", "write"}), "control_run", "clear_cancelled", mcpScopeRawArgs(t, map[string]any{})); err != nil {
		t.Fatalf("unscoped token org-wide clear denied: %v", err)
	}
	for _, confirm := range []bool{false, true} {
		args := map[string]any{"action": "clear_cancelled"}
		if confirm {
			args["confirm"] = true
		}
		text, isErr := mcpScopeCall(t, &Server{}, scoped(), "control_run", args)
		if !isErr || !strings.Contains(text, "project must be one of") {
			t.Fatalf("scoped clear_cancelled confirm=%v: isErr=%v text=%q", confirm, isErr, text)
		}
	}
	for _, action := range []string{"list", "create", "revoke"} {
		args := map[string]any{"action": action, "project": "herald", "id": uuid.NewString()}
		if err := s.mcpToolAllowed(scoped(), "manage_invites", action, mcpScopeRawArgs(t, args)); err != nil {
			t.Fatalf("manage_invites %s with granted project denied: %v", action, err)
		}
		if err := s.mcpToolAllowed(scoped(), "manage_invites", action, mcpScopeRawArgs(t, map[string]any{"action": action})); err == nil || !strings.Contains(err.Error(), "project must be one of") {
			t.Fatalf("manage_invites %s without project allowed: %v", action, err)
		}
	}
}

func newMCPDBTestServer(t *testing.T) (context.Context, *store.Store, *Server, store.User, string) {
	t.Helper()
	dsn := os.Getenv("KERN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("KERN_TEST_DATABASE_URL not set")
	}
	if !strings.Contains(dsn, "kern_test") {
		t.Skip("refusing to run against a non-kern_test database")
	}
	ctx := context.Background()
	lockTestDB(t, ctx, dsn)
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx, dsn); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	suffix := uuid.NewString()[:8]
	owner, err := st.Bootstrap(ctx, "mcp-scope-"+suffix, "MCP Scope", "mcp-scope-"+suffix+"@kern.local", "Scope", "x")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	s := &Server{Store: st, Cfg: &config.Config{}, Log: zap.NewNop()}
	return ctx, st, s, owner, suffix
}

func TestMCPManageInvitesRevokeDryRunParity(t *testing.T) {
	ctx, st, s, owner, suffix := newMCPDBTestServer(t)
	projA, err := st.CreateProject(ctx, owner.OrgID, "scope-a-"+suffix, "A", "", "", "", "main")
	if err != nil {
		t.Fatalf("project A: %v", err)
	}
	projB, err := st.CreateProject(ctx, owner.OrgID, "scope-b-"+suffix, "B", "", "", "", "main")
	if err != nil {
		t.Fatalf("project B: %v", err)
	}
	other, err := st.Bootstrap(ctx, "mcp-scope-other-"+suffix, "Other", "mcp-scope-other-"+suffix+"@kern.local", "Other", "x")
	if err != nil {
		t.Fatalf("foreign bootstrap: %v", err)
	}
	projC, err := st.CreateProject(ctx, other.OrgID, "scope-c-"+suffix, "C", "", "", "", "main")
	if err != nil {
		t.Fatalf("project C: %v", err)
	}
	mkInvite := func(orgID, projectID, creator uuid.UUID, login string) store.AccessInvite {
		t.Helper()
		inv, err := st.CreateInvite(ctx, store.AccessInvite{
			OrgID: orgID, ProjectID: projectID, CreatedBy: creator, Profile: "viewer",
			GitHubLogin: login, SecretHash: "synthetic-" + uuid.NewString(),
			TokenTTLSeconds: 3600, MaxConcurrentJobs: 1, ExpiresAt: time.Now().Add(time.Hour),
		})
		if err != nil {
			t.Fatalf("create invite: %v", err)
		}
		return inv
	}
	revoked := func(id uuid.UUID) bool {
		t.Helper()
		inv, err := st.Invite(ctx, id)
		if err != nil {
			t.Fatalf("read invite %s: %v", id, err)
		}
		return inv.RevokedAt != nil
	}
	call := func(projects []string, args map[string]any) (string, bool) {
		t.Helper()
		return mcpScopeCall(t, s, mcpScopeContext(owner, projects, []string{"read", "write"}), "manage_invites", args)
	}

	invB := mkInvite(owner.OrgID, projB.ID, owner.ID, "tester")
	scopedA := []string{projA.Slug}

	// Wrong project on the same org: dry run and confirmed call both reject and
	// leave the actual invite untouched.
	for _, confirm := range []bool{false, true} {
		args := map[string]any{"action": "revoke", "project": projA.Slug, "id": invB.ID.String()}
		if confirm {
			args["confirm"] = true
		}
		text, isErr := call(scopedA, args)
		if !isErr || !strings.Contains(text, "invite not found") {
			t.Fatalf("cross-project confirm=%v: isErr=%v text=%q", confirm, isErr, text)
		}
		if revoked(invB.ID) {
			t.Fatal("cross-project revoke modified the invite")
		}
	}
	// A scoped token cannot even name an ungranted project.
	text, isErr := call(scopedA, map[string]any{"action": "revoke", "project": projB.Slug, "id": invB.ID.String()})
	if !isErr || !strings.Contains(text, "project must be one of") {
		t.Fatalf("ungranted project: isErr=%v text=%q", isErr, text)
	}
	if revoked(invB.ID) {
		t.Fatal("ungranted project revoke modified the invite")
	}

	// Unscoped token: preview matches the project-bound REST mutation. Wrong
	// project fails in both preview and confirm; right project previews then
	// revokes exactly once.
	for _, confirm := range []bool{false, true} {
		args := map[string]any{"action": "revoke", "project": projA.Slug, "id": invB.ID.String()}
		if confirm {
			args["confirm"] = true
		}
		text, isErr := call(nil, args)
		if !isErr || !strings.Contains(text, "invite not found") {
			t.Fatalf("unscoped wrong project confirm=%v: isErr=%v text=%q", confirm, isErr, text)
		}
		if revoked(invB.ID) {
			t.Fatal("unscoped wrong-project revoke modified the invite")
		}
	}
	text, isErr = call(nil, map[string]any{"action": "revoke", "project": projB.Slug, "id": invB.ID.String()})
	if isErr {
		t.Fatalf("unscoped preview denied: %s", text)
	}
	preview := mcpScopeJSON(t, text)
	if preview["preview"] != true {
		t.Fatalf("expected preview envelope, got %v", preview)
	}
	target, _ := preview["target"].(map[string]any)
	if target["invite_id"] != invB.ID.String() || target["project"] != projB.Slug {
		t.Fatalf("preview target = %v", target)
	}
	if revoked(invB.ID) {
		t.Fatal("preview revoked the invite")
	}
	text, isErr = call(nil, map[string]any{"action": "revoke", "project": projB.Slug, "id": invB.ID.String(), "confirm": true})
	if isErr {
		t.Fatalf("unscoped revoke denied: %s", text)
	}
	if !revoked(invB.ID) {
		t.Fatal("confirmed revoke did not revoke the invite")
	}

	// Allowed scoped path: preview then revoke inside the granted project.
	invA := mkInvite(owner.OrgID, projA.ID, owner.ID, "tester")
	text, isErr = call(scopedA, map[string]any{"action": "revoke", "project": projA.Slug, "id": invA.ID.String()})
	if isErr {
		t.Fatalf("scoped preview denied: %s", text)
	}
	preview = mcpScopeJSON(t, text)
	if preview["preview"] != true || revoked(invA.ID) {
		t.Fatalf("scoped preview = %v revoked=%v", preview, revoked(invA.ID))
	}
	text, isErr = call(scopedA, map[string]any{"action": "revoke", "project": projA.Slug, "id": invA.ID.String(), "confirm": true})
	if isErr || !revoked(invA.ID) {
		t.Fatalf("scoped revoke: isErr=%v text=%q revoked=%v", isErr, text, revoked(invA.ID))
	}

	// A foreign org's invite never previews or revokes through another org's
	// project slug.
	foreignInv := mkInvite(other.OrgID, projC.ID, other.ID, "tester")
	for _, projects := range [][]string{scopedA, nil} {
		for _, confirm := range []bool{false, true} {
			args := map[string]any{"action": "revoke", "project": projA.Slug, "id": foreignInv.ID.String()}
			if confirm {
				args["confirm"] = true
			}
			text, isErr := call(projects, args)
			if !isErr || !strings.Contains(text, "invite not found") {
				t.Fatalf("foreign org projects=%v confirm=%v: isErr=%v text=%q", projects, confirm, isErr, text)
			}
			if revoked(foreignInv.ID) {
				t.Fatal("foreign invite was revoked")
			}
		}
	}
	text, isErr = call(nil, map[string]any{"action": "revoke", "id": invB.ID.String()})
	if !isErr || !strings.Contains(text, "project is required") {
		t.Fatalf("missing project: isErr=%v text=%q", isErr, text)
	}
	text, isErr = call(nil, map[string]any{"action": "revoke", "project": "nope-" + suffix, "id": invB.ID.String()})
	if !isErr || !strings.Contains(text, "project not found") {
		t.Fatalf("unknown project: isErr=%v text=%q", isErr, text)
	}
}

func TestMCPProjectScopedSessionActionsHaveNoSideEffects(t *testing.T) {
	ctx, st, s, owner, suffix := newMCPDBTestServer(t)
	sessionOne := uuid.New()
	sessionTwo := uuid.New()
	for _, hash := range []string{"scope-session-one-" + suffix, "scope-session-two-" + suffix} {
		if err := st.CreateSession(ctx, owner.ID, hash, time.Now().Add(time.Hour)); err != nil {
			t.Fatalf("create session: %v", err)
		}
	}
	sessions, err := st.ListSessions(ctx, owner.ID)
	if err != nil || len(sessions) < 2 {
		t.Fatalf("list sessions = %d, %v", len(sessions), err)
	}
	// Pick two sessions of this user to exercise both revoke paths.
	sessionOne, sessionTwo = sessions[0].ID, sessions[1].ID
	scoped := func() *gin.Context {
		return mcpScopeContext(owner, []string{"herald"}, []string{"read", "write"})
	}
	countSessions := func() int {
		t.Helper()
		rows, err := st.ListSessions(ctx, owner.ID)
		if err != nil {
			t.Fatalf("list sessions: %v", err)
		}
		return len(rows)
	}
	before := countSessions()
	for _, tc := range []struct {
		action string
		args   map[string]any
	}{
		{"list_sessions", nil},
		{"revoke_session", map[string]any{"id": sessionOne.String()}},
		{"revoke_others", nil},
	} {
		for _, confirm := range []bool{false, true} {
			args := map[string]any{"action": tc.action}
			for k, v := range tc.args {
				args[k] = v
			}
			if confirm {
				args["confirm"] = true
			}
			text, isErr := mcpScopeCall(t, s, scoped(), "manage_tokens", args)
			if !isErr || !strings.Contains(text, "not available to project-scoped tokens") {
				t.Fatalf("%s confirm=%v: isErr=%v text=%q", tc.action, confirm, isErr, text)
			}
			if after := countSessions(); after != before {
				t.Fatalf("%s confirm=%v changed session count %d -> %d", tc.action, confirm, before, after)
			}
		}
	}

	// Unscoped tokens keep the intended session management flows.
	unscoped := func() *gin.Context {
		return mcpScopeContext(owner, nil, []string{"read", "write"})
	}
	text, isErr := mcpScopeCall(t, s, unscoped(), "manage_tokens", map[string]any{"action": "list_sessions"})
	if isErr || !strings.Contains(text, sessionOne.String()) || !strings.Contains(text, sessionTwo.String()) {
		t.Fatalf("unscoped list_sessions: isErr=%v text=%q", isErr, text)
	}
	text, isErr = mcpScopeCall(t, s, unscoped(), "manage_tokens", map[string]any{"action": "revoke_session", "id": sessionOne.String(), "confirm": true})
	if isErr {
		t.Fatalf("unscoped revoke_session denied: %s", text)
	}
	if count := countSessions(); count != before-1 {
		t.Fatalf("revoke_session count = %d, want %d", count, before-1)
	}
	text, isErr = mcpScopeCall(t, s, unscoped(), "manage_tokens", map[string]any{"action": "revoke_others", "confirm": true})
	if isErr {
		t.Fatalf("unscoped revoke_others denied: %s", text)
	}
	if count := countSessions(); count != 0 {
		t.Fatalf("revoke_others left %d sessions", count)
	}
}

func TestMCPProjectScopedClearCancelledRequiresGrantedProjectDB(t *testing.T) {
	ctx, st, s, owner, suffix := newMCPDBTestServer(t)
	projA, err := st.CreateProject(ctx, owner.OrgID, "clear-a-"+suffix, "A", "", "", "", "main")
	if err != nil {
		t.Fatalf("project A: %v", err)
	}
	projB, err := st.CreateProject(ctx, owner.OrgID, "clear-b-"+suffix, "B", "", "", "", "main")
	if err != nil {
		t.Fatalf("project B: %v", err)
	}
	mkCancelled := func(p store.Project) uuid.UUID {
		t.Helper()
		wf, err := st.UpsertWorkflow(ctx, p.ID, ".github/workflows/ci.yml", "CI")
		if err != nil {
			t.Fatalf("workflow: %v", err)
		}
		wfv, err := st.PutWorkflowVersion(ctx, wf.ID, "deadbeef", "on: push", nil, true, nil, nil, true)
		if err != nil {
			t.Fatalf("workflow version: %v", err)
		}
		run, err := st.CreateRun(ctx, store.CreateRunParams{
			ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: wfv.ID,
			Event: "push", Ref: "refs/heads/main", SHA: "deadbeef",
		}, []store.JobSeed{{Key: "test", JobKey: "test", Name: "test", Needs: []string{}, RunsOn: []string{"linux"}}})
		if err != nil {
			t.Fatalf("create run: %v", err)
		}
		if _, err := st.Pool().Exec(ctx, `UPDATE workflow_runs SET status = 'cancelled' WHERE id = $1`, run.ID); err != nil {
			t.Fatalf("mark cancelled: %v", err)
		}
		return run.ID
	}
	runA := mkCancelled(projA)
	runB := mkCancelled(projB)
	cleared := func(id uuid.UUID) bool {
		t.Helper()
		var at *time.Time
		if err := st.Pool().QueryRow(ctx, `SELECT cleared_at FROM workflow_runs WHERE id = $1`, id).Scan(&at); err != nil {
			t.Fatalf("read cleared_at: %v", err)
		}
		return at != nil
	}
	call := func(projects []string, args map[string]any) (string, bool) {
		t.Helper()
		return mcpScopeCall(t, s, mcpScopeContext(owner, projects, []string{"read", "write"}), "control_run", args)
	}
	scopedA := []string{projA.Slug}
	for _, tc := range []struct {
		name     string
		projects []string
		args     map[string]any
	}{
		{"missing project", scopedA, map[string]any{"action": "clear_cancelled", "confirm": true}},
		{"ungranted project", scopedA, map[string]any{"action": "clear_cancelled", "project": projB.Slug, "confirm": true}},
	} {
		text, isErr := call(tc.projects, tc.args)
		if !isErr || !strings.Contains(text, "project must be one of") {
			t.Fatalf("%s: isErr=%v text=%q", tc.name, isErr, text)
		}
		if cleared(runA) || cleared(runB) {
			t.Fatalf("%s cleared a run", tc.name)
		}
	}
	text, isErr := call(scopedA, map[string]any{"action": "clear_cancelled", "project": projA.Slug})
	if isErr {
		t.Fatalf("scoped preview denied: %s", text)
	}
	preview := mcpScopeJSON(t, text)
	if preview["preview"] != true || cleared(runA) || cleared(runB) {
		t.Fatalf("scoped preview = %v clearedA=%v clearedB=%v", preview, cleared(runA), cleared(runB))
	}
	text, isErr = call(scopedA, map[string]any{"action": "clear_cancelled", "project": projA.Slug, "confirm": true})
	if isErr {
		t.Fatalf("scoped clear denied: %s", text)
	}
	if !cleared(runA) || cleared(runB) {
		t.Fatalf("scoped clear clearedA=%v clearedB=%v", cleared(runA), cleared(runB))
	}
	// Unscoped tokens keep org-wide clear.
	text, isErr = call(nil, map[string]any{"action": "clear_cancelled", "confirm": true})
	if isErr || !cleared(runB) {
		t.Fatalf("unscoped clear: isErr=%v text=%q clearedB=%v", isErr, text, cleared(runB))
	}
}
