package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/config"
	"github.com/dvorinka/kern/internal/github"
	"github.com/dvorinka/kern/internal/store"
)

func TestPRRouteAllowed(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		want         bool
	}{
		{"GET", "/api/v1/runs/:id", true},
		{"POST", "/api/v1/runs/:id/rerun", true},
		{"POST", "/api/v1/runs/:id/cancel", true},
		{"POST", "/api/v1/mcp", true},
		{"GET", "/api/v1/steps/:stepID/logs", true},
		{"POST", "/api/v1/runs/:id/approve", false},
		{"POST", "/api/v1/projects/:project/runs", false},
		{"POST", "/api/v1/projects/:project/invites", false},
		{"GET", "/api/v1/projects/:project/settings", false},
		{"POST", "/api/v1/auth/tokens", false},
		{"GET", "/api/v1/logs/search", false},
		{"GET", "/api/v1/secrets", false},
	} {
		if got := prRouteAllowed(tc.method, tc.path); got != tc.want {
			t.Errorf("%s %s = %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestRunPR(t *testing.T) {
	for raw, want := range map[string]int{
		`{"pr_number":120}`: 120, `{"pr_number":"7"}`: 7, `{}`: 0, ``: 0, `{"pr_number":null}`: 0,
	} {
		if got := runPR(store.Run{Source: json.RawMessage(raw)}); got != want {
			t.Errorf("runPR(%s) = %d, want %d", raw, got, want)
		}
	}
}

func TestValidGitHubLogin(t *testing.T) {
	for login, want := range map[string]bool{
		"vestyxdev": true, "Dvorinka": true, "a-b-1": true,
		"": false, "-lead": false, "trail-": false, "has space": false, "evil/../x": false,
		strings.Repeat("a", 40): false,
	} {
		if got := validGitHubLogin(login); got != want {
			t.Errorf("validGitHubLogin(%q) = %v, want %v", login, got, want)
		}
	}
}

func TestMCPVisibleToolsForPRToken(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Set(ctxTokenProjects, []string{"herald"})
	c.Set(ctxTokenPR, 120)
	for _, tool := range mcpVisibleTools(c) {
		if !mcpPRTools[tool.Name] {
			t.Errorf("PR token is offered %s", tool.Name)
		}
	}
	c.Set(ctxTokenPR, 0)
	for _, tool := range mcpVisibleTools(c) {
		if tool.Name == "kern_exec_job" {
			t.Error("project-scoped token is offered kern_exec_job")
		}
	}
}

// fakeGitHub answers the three device-flow calls. approver is the account
// GET /user reports; the first token poll is still pending.
type fakeGitHub struct {
	mu       sync.Mutex
	approver string
	polls    int
}

func (f *fakeGitHub) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /login/device/code", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("client_id") != "Iv1.test" {
			http.Error(w, "bad client", http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `{"device_code":"dc-1","user_code":"ABCD-1234","verification_uri":"https://github.com/login/device","expires_in":900,"interval":5}`)
	})
	mux.HandleFunc("POST /login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.polls++
		if f.polls == 1 {
			fmt.Fprint(w, `{"error":"authorization_pending"}`)
			return
		}
		fmt.Fprint(w, `{"access_token":"ghu_test","token_type":"bearer"}`)
	})
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghu_test" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		fmt.Fprintf(w, `{"login":%q,"id":4242}`, f.approver)
	})
	return mux
}

// TestContributorInviteEndToEnd walks the whole contributor path against a
// real database: invite -> device flow with the wrong and the right GitHub
// account -> PR-scoped token that sees and reruns only its PR.
func TestContributorInviteEndToEnd(t *testing.T) {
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
	owner, err := st.Bootstrap(ctx, "it-org", "IT Org", "it@kern.local", "IT", "x")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	slug := "inv-" + uuid.NewString()[:8]
	p, err := st.CreateProject(ctx, owner.OrgID, slug, "Invites", "", "", "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, err := st.UpsertWorkflow(ctx, p.ID, ".github/workflows/ci.yml", "CI")
	if err != nil {
		t.Fatalf("workflow: %v", err)
	}
	wfv, err := st.PutWorkflowVersion(ctx, wf.ID, "deadbeef", "on: pull_request", nil, true, nil, nil, true)
	if err != nil {
		t.Fatalf("workflow version: %v", err)
	}
	mkRun := func(pr int) store.Run {
		run, err := st.CreateRun(ctx, store.CreateRunParams{
			ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: wfv.ID,
			Event: "pull_request", Ref: fmt.Sprintf("refs/pull/%d/head", pr), SHA: "deadbeef",
			Source: map[string]any{"pr_number": pr},
		}, []store.JobSeed{{Key: "test", JobKey: "test", Name: "test", Needs: []string{}, RunsOn: []string{"linux"}}})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		return run
	}
	mine, other := mkRun(120), mkRun(121)
	// PR 120's run failed, and a maintainer had rerun it from the dashboard.
	for _, q := range []string{
		`UPDATE workflow_runs SET status = 'completed', conclusion = 'failure', actor = 'maintainer@example.com' WHERE id = $1`,
		`UPDATE jobs SET status = 'completed', conclusion = 'failure' WHERE run_id = $1`,
	} {
		if _, err := st.Pool().Exec(ctx, q, mine.ID); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	ownerTok, ownerHash, _ := auth.NewToken(auth.APIPrefix)
	if _, err := st.CreateAPIToken(ctx, owner.ID, "it-admin", auth.TokenPrefix(ownerTok), ownerHash,
		[]string{"read", "write", "admin"}, nil, nil, nil, 0); err != nil {
		t.Fatalf("owner token: %v", err)
	}

	gh := &fakeGitHub{approver: "mallory"}
	ghSrv := httptest.NewServer(gh.handler())
	t.Cleanup(ghSrv.Close)
	s := &Server{
		Cfg:        &config.Config{PublicBaseURL: "https://kern.example", SessionSecret: "test-session-secret-0123456789abcdef"},
		Store:      st,
		Log:        zap.NewNop(),
		GH:         &github.Resolver{},
		inviteFlow: &github.DeviceFlow{ClientID: "Iv1.test", WebURL: ghSrv.URL, APIURL: ghSrv.URL},
	}
	gin.SetMode(gin.TestMode)
	r := s.buildRouter()

	call := func(method, path, token, body string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}

	// A project with no GitHub repo cannot infer the PR author: no login,
	// no invite. Link-only invites are never issued.
	if code, out := call("POST", "/api/v1/projects/"+slug+"/invites", ownerTok, `{"pull_request":120}`); code != 400 {
		t.Fatalf("login-less invite: %d %v", code, out)
	}
	code, out := call("POST", "/api/v1/projects/"+slug+"/invites", ownerTok, `{"pull_request":120,"github_login":"@VestyxDev"}`)
	if code != 201 {
		t.Fatalf("create invite: %d %v", code, out)
	}
	link, _ := out["url"].(string)
	inviteID, secret, ok := strings.Cut(strings.TrimPrefix(link, "https://kern.example/invite/"), "#")
	if !ok || secret == "" {
		t.Fatalf("invite url %q has no fragment secret", link)
	}
	start := "/api/v1/invites/" + inviteID + "/start"
	claim := "/api/v1/invites/" + inviteID + "/claim"

	if code, _ := call("POST", start, "", `{"secret":"kinv_wrong"}`); code != 404 {
		t.Fatalf("wrong secret start = %d, want 404", code)
	}
	if code, out := call("POST", start, "", `{"secret":"`+secret+`"}`); code != 200 || out["user_code"] != "ABCD-1234" {
		t.Fatalf("start: %d %v", code, out)
	}
	claimBody := `{"secret":"` + secret + `","device_code":"dc-1"}`
	if code, out := call("POST", claim, "", claimBody); code != 202 {
		t.Fatalf("pending claim: %d %v", code, out)
	}
	// Someone else who saw the link approves with their own account.
	if code, out := call("POST", claim, "", claimBody); code != 403 || !strings.Contains(fmt.Sprint(out), "github_account_mismatch") {
		t.Fatalf("mismatched account: %d %v", code, out)
	}
	gh.mu.Lock()
	gh.approver = "vestyxdev" // GitHub logins compare case-insensitively
	gh.mu.Unlock()
	code, out = call("POST", claim, "", claimBody)
	if code != 201 {
		t.Fatalf("claim: %d %v", code, out)
	}
	tok, _ := out["token"].(string)
	record, _ := out["record"].(map[string]any)
	tokID, _ := record["id"].(string)
	if !strings.HasPrefix(tok, auth.APIPrefix) {
		t.Fatalf("claim returned no token: %v", out)
	}
	if code, _ := call("POST", claim, "", claimBody); code != 404 {
		t.Fatalf("second claim = %d, want 404 (single use)", code)
	}

	// The token sees its PR and nothing else.
	expect := func(method, path, body string, want int) {
		t.Helper()
		if code, out := call(method, path, tok, body); code != want {
			t.Fatalf("%s %s = %d %v, want %d", method, path, code, out, want)
		}
	}
	expect("GET", "/api/v1/runs/"+mine.ID.String(), "", 200)
	expect("GET", "/api/v1/runs/"+other.ID.String(), "", 404)
	expect("GET", "/api/v1/runs?project="+slug, "", 403)
	expect("GET", "/api/v1/runs?project="+slug+"&pr=121", "", 403)
	expect("GET", "/api/v1/runs?project="+slug+"&pr=120", "", 200)
	expect("POST", "/api/v1/runs/"+other.ID.String()+"/cancel", "", 404)
	expect("GET", "/api/v1/secrets", "", 403)
	expect("GET", "/api/v1/logs/search?project="+slug+"&q=x", "", 403)
	expect("POST", "/api/v1/auth/tokens", `{"name":"child"}`, 403)
	expect("POST", "/api/v1/projects/"+slug+"/invites", `{"pull_request":120,"github_login":"x"}`, 403)
	expect("POST", "/api/v1/jobs/"+uuid.NewString()+"/exec", `{"command":"id"}`, 403)

	_, me := call("GET", "/api/v1/auth/me", tok, "")
	grant, _ := me["grant"].(map[string]any)
	if grant["pull_request"] != float64(120) || grant["github_login"] != "VestyxDev" {
		t.Fatalf("auth/me grant = %v", grant)
	}
	// The token is owned by the inviter, but the contributor must not learn
	// the inviter's (or any maintainer's) email.
	if u, _ := me["user"].(map[string]any); u["email"] != "" || u["name"] != "@VestyxDev" {
		t.Fatalf("auth/me leaks the inviter: %v", u)
	}
	if _, got := call("GET", "/api/v1/runs/"+mine.ID.String(), tok, ""); strings.Contains(fmt.Sprint(got), "maintainer@example.com") {
		t.Fatalf("run actor email leaked to invite token: %v", got["run"])
	}

	// rerun --failed is in place; it must still count against the invite's
	// concurrency cap and be attributed to the contributor.
	expect("POST", "/api/v1/runs/"+mine.ID.String()+"/rerun", `{"failed":true}`, 200)
	var dispatch *uuid.UUID
	if err := st.Pool().QueryRow(ctx, `SELECT dispatch_token_id FROM workflow_runs WHERE id = $1`, mine.ID).Scan(&dispatch); err != nil {
		t.Fatal(err)
	}
	if dispatch == nil || dispatch.String() != tokID {
		t.Fatalf("rerun dispatch_token_id = %v, want invite token %s", dispatch, tokID)
	}
	var auditLogin string
	if err := st.Pool().QueryRow(ctx, `SELECT metadata->>'github_login' FROM audit_events
		WHERE action = 'run.rerun_jobs' AND target = $1 ORDER BY created_at DESC LIMIT 1`, mine.ID.String()).Scan(&auditLogin); err != nil || auditLogin != "VestyxDev" {
		t.Fatalf("rerun audit github_login = %q, %v", auditLogin, err)
	}

	mcp := func(body string) string {
		t.Helper()
		_, out := call("POST", "/api/v1/mcp", tok, body)
		b, _ := json.Marshal(out)
		return string(b)
	}
	if got := mcp(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); strings.Contains(got, "kern_trigger_run") || !strings.Contains(got, "kern_rerun_run") {
		t.Fatalf("tools/list for PR token: %s", got)
	}
	for _, m := range []string{"resources/list", "resources/templates/list"} {
		if got := mcp(`{"jsonrpc":"2.0","id":1,"method":"` + m + `"}`); strings.Contains(got, "kern://") {
			t.Fatalf("%s for PR token advertises resources it cannot read: %s", m, got)
		}
	}
	if got := mcp(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"kern_get_run","arguments":{"run_id":"` + other.ID.String() + `"}}}`); !strings.Contains(got, `"isError":true`) {
		t.Fatalf("MCP read of another PR's run was allowed: %s", got)
	}
	if got := mcp(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"kern_trigger_run","arguments":{"project":"` + slug + `","workflow":"ci"}}}`); !strings.Contains(got, "not available to a token limited to pull request #120") {
		t.Fatalf("MCP trigger was allowed: %s", got)
	}

	// Revoking the invite deletes the token it issued.
	if code, out := call("DELETE", "/api/v1/projects/"+slug+"/invites/"+inviteID, ownerTok, ""); code != 200 {
		t.Fatalf("revoke: %d %v", code, out)
	}
	expect("GET", "/api/v1/runs/"+mine.ID.String(), "", 401)
}
