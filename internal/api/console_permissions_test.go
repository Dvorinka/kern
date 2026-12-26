package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/store"
)

func consoleRoleRequest(e *isoEnv, method, path string, body any, cookie *http.Cookie, token string) *httptest.ResponseRecorder {
	var reader io.Reader = http.NoBody
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	} else if cookie != nil {
		req.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	return w
}

func consoleRoleActors(t *testing.T, e *isoEnv) (member, admin, owner *http.Cookie, readToken string, memberAdminToken string) {
	t.Helper()
	var userIDs []uuid.UUID
	mk := func(role string) *http.Cookie {
		email := fmt.Sprintf("role-%s-%s@kern.local", role, strings.ReplaceAll(uuid.NewString(), "-", "")[:8])
		hash, err := auth.HashPassword("correct-horse-battery")
		if err != nil {
			t.Fatal(err)
		}
		u, err := e.st.CreateMember(e.ctx, e.a.org.ID, email, "Role "+role, hash, role)
		if err != nil {
			t.Fatalf("create %s: %v", role, err)
		}
		userIDs = append(userIDs, u.ID)
		return e.newSession(u.ID)
	}
	member = mk("member")
	admin = mk("admin")
	owner = e.a.cookie
	t.Cleanup(func() {
		_, _ = e.st.Pool().Exec(e.ctx, `DELETE FROM users WHERE id = ANY($1)`, userIDs)
	})
	readRaw, readHash, err := auth.NewToken(auth.APIPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.CreateAPIToken(e.ctx, e.a.user.ID, "role-read", auth.TokenPrefix(readRaw), readHash,
		[]string{"read"}, nil, nil, nil, 0); err != nil {
		t.Fatal(err)
	}
	readToken = readRaw

	// An admin-scope token still must not bypass the member role check.
	raw, hash, err := auth.NewToken(auth.APIPrefix)
	if err != nil {
		t.Fatal(err)
	}
	memberUser, err := e.st.UserInOrg(e.ctx, userIDs[0], e.a.org.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.CreateAPIToken(e.ctx, memberUser.ID, "member-admin-scope",
		auth.TokenPrefix(raw), hash, []string{"admin"}, nil, nil, nil, 0); err != nil {
		t.Fatal(err)
	}
	memberAdminToken = raw
	return member, admin, owner, readToken, memberAdminToken
}

// Every admin route must reject a read-scope viewer token and a member
// session with 403, while admin and owner sessions pass the gate.
func TestConsoleAdminRouteMatrixByRole(t *testing.T) {
	e := newIsolationEnv(t)
	member, admin, owner, readToken, memberAdminToken := consoleRoleActors(t, e)
	fake := uuid.NewString()
	api := "/api/v1"
	probes := []struct {
		method, path string
		body         any
	}{
		{"POST", api + "/projects", map[string]any{}},
		{"GET", api + "/github-app/manifest", nil},
		{"GET", api + "/github-app/callback", nil},
		{"DELETE", api + "/github-app/" + fake, nil},
		{"POST", api + "/runs/" + fake + "/approve", nil},
		{"POST", api + "/enroll-tokens", map[string]any{}},
		{"POST", api + "/runners", map[string]any{}},
		{"POST", api + "/runners/" + fake + "/drain", map[string]any{}},
		{"POST", api + "/runners/" + fake + "/auto-update", map[string]any{}},
		{"PATCH", api + "/runners/" + fake, map[string]any{}},
		{"PATCH", api + "/runners/" + fake + "/geo", map[string]any{}},
		{"DELETE", api + "/runners/" + fake, nil},
		{"PATCH", api + "/instance/geo", map[string]any{}},
		{"PUT", api + "/projects/no-such-project/environments/staging", map[string]any{}},
		{"DELETE", api + "/projects/no-such-project/environments/staging", nil},
		{"GET", api + "/members", nil},
		{"POST", api + "/members", map[string]any{}},
		{"PATCH", api + "/members/" + fake, map[string]any{}},
		{"DELETE", api + "/members/" + fake, nil},
		{"PUT", api + "/settings", map[string]any{}},
		{"GET", api + "/audit", nil},
		{"GET", api + "/audit/export", nil},
		{"PUT", api + "/projects/no-such-project/settings", map[string]any{}},
		{"POST", api + "/jobs/" + fake + "/exec", map[string]any{}},
		{"GET", api + "/exec/" + fake, nil},
		{"POST", api + "/exec/" + fake + "/stdin", map[string]any{}},
		{"POST", api + "/exec/" + fake + "/resize", map[string]any{}},
		{"DELETE", api + "/exec/" + fake, nil},
		{"PUT", api + "/secrets/console-test", map[string]any{}},
		{"DELETE", api + "/secrets/console-test", nil},
		{"PUT", api + "/vars/console-test", map[string]any{}},
		{"DELETE", api + "/vars/console-test", nil},
	}
	for _, p := range probes {
		for _, actor := range []struct {
			name   string
			cookie *http.Cookie
			token  string
			want   int
		}{
			{"viewer-read-token", nil, readToken, http.StatusForbidden},
			{"member-session", member, "", http.StatusForbidden},
			{"member-admin-scope-token", nil, memberAdminToken, http.StatusForbidden},
		} {
			w := consoleRoleRequest(e, p.method, p.path, p.body, actor.cookie, actor.token)
			if w.Code != actor.want {
				t.Errorf("%s %s as %s = %d %s, want %d", p.method, p.path, actor.name, w.Code, w.Body, actor.want)
			}
		}
		for _, actor := range []struct {
			name   string
			cookie *http.Cookie
		}{{"admin", admin}, {"owner", owner}} {
			w := consoleRoleRequest(e, p.method, p.path, p.body, actor.cookie, "")
			if w.Code == http.StatusUnauthorized || w.Code == http.StatusForbidden {
				// The GitHub App callback rejects an absent manifest flow nonce
				// with its own bad_state error after the admin gate passes.
				if p.path == api+"/github-app/callback" && strings.Contains(w.Body.String(), `"code":"bad_state"`) {
					continue
				}
				t.Errorf("%s %s as %s = %d %s, want admin gate to pass", p.method, p.path, actor.name, w.Code, w.Body)
			}
		}
	}
}

func TestForkPRApprovalRequiresAdminRole(t *testing.T) {
	e := newIsolationEnv(t)
	member, admin, owner, readToken, memberAdminToken := consoleRoleActors(t, e)

	mkHeld := func() store.Run {
		run, err := e.st.CreateRun(e.ctx, store.CreateRunParams{
			ProjectID: e.a.project.ID, WorkflowID: e.a.workflow.ID, WorkflowVersionID: e.a.version.ID,
			Event: "pull_request", Ref: "refs/pull/99/head", SHA: "held-" + uuid.NewString()[:8],
			CommitMessage: "held fork PR", Actor: "outsider", TrustLevel: "fork", HoldForApproval: true,
		}, []store.JobSeed{{
			Key: "h", JobKey: "build", Name: "held build", RunsOn: []string{"ubuntu-latest"},
			Needs: []string{}, Image: "ubuntu:24.04", TimeoutSeconds: 3600,
		}})
		if err != nil {
			t.Fatalf("held run: %v", err)
		}
		return run
	}
	heldA := mkHeld()
	heldB := mkHeld()
	path := "/api/v1/runs/" + heldA.ID.String() + "/approve"
	for _, actor := range []struct {
		name   string
		cookie *http.Cookie
		token  string
	}{
		{"member", member, ""},
		{"viewer-read-token", nil, readToken},
		{"member-admin-scope-token", nil, memberAdminToken},
	} {
		w := consoleRoleRequest(e, http.MethodPost, path, nil, actor.cookie, actor.token)
		if w.Code != http.StatusForbidden {
			t.Fatalf("fork approval as %s = %d %s, want 403", actor.name, w.Code, w.Body)
		}
	}
	if run, _ := e.st.Run(e.ctx, heldA.ID); run.Status != "awaiting_approval" {
		t.Fatalf("denied approval changed run status to %q", run.Status)
	}
	if w := consoleRoleRequest(e, http.MethodPost, path, nil, admin, ""); w.Code != http.StatusOK {
		t.Fatalf("admin fork approval = %d %s", w.Code, w.Body)
	}
	if run, _ := e.st.Run(e.ctx, heldA.ID); run.Status != "queued" {
		t.Fatalf("approved run status = %q, want queued", run.Status)
	}
	if w := consoleRoleRequest(e, http.MethodPost, "/api/v1/runs/"+heldB.ID.String()+"/approve", nil, owner, ""); w.Code != http.StatusOK {
		t.Fatalf("owner fork approval = %d %s", w.Code, w.Body)
	}
}

func TestSecretVisibilityAndLogRedaction(t *testing.T) {
	e := newIsolationEnv(t)
	member, admin, _, _, _ := consoleRoleActors(t, e)
	secretValue := "console-super-secret-" + uuid.NewString()[:8]

	// Admin writes an org secret through the API; members only see its name.
	w := consoleRoleRequest(e, http.MethodPut, "/api/v1/secrets/log-secret",
		map[string]any{"value": secretValue}, admin, "")
	if w.Code != http.StatusNoContent {
		t.Fatalf("put secret = %d %s", w.Code, w.Body)
	}
	w = consoleRoleRequest(e, http.MethodGet, "/api/v1/secrets", nil, member, "")
	if w.Code != http.StatusOK {
		t.Fatalf("member list secrets = %d %s", w.Code, w.Body)
	}
	if !strings.Contains(w.Body.String(), "log-secret") {
		t.Fatalf("secret name missing from list: %s", w.Body)
	}
	if strings.Contains(w.Body.String(), secretValue) {
		t.Fatalf("secret value leaked in list response: %s", w.Body)
	}
	w = consoleRoleRequest(e, http.MethodPut, "/api/v1/secrets/log-secret",
		map[string]any{"value": "member-write"}, member, "")
	if w.Code != http.StatusForbidden {
		t.Fatalf("member secret write = %d, want 403", w.Code)
	}

	// Log chunks are masked server-side, including a secret split across
	// two POSTs; reading the stored log as a member cannot recover it.
	stepNum := e.a.step.Number
	logPath := fmt.Sprintf("/api/v1/runners/jobs/%s/steps/%d/logs", e.a.job.ID, stepNum)
	parts := []string{"before " + secretValue[:10], secretValue[10:] + " after\n"}
	for _, part := range parts {
		req := httptest.NewRequest(http.MethodPost, logPath, strings.NewReader(part))
		req.Header.Set("Authorization", "Bearer "+e.a.runnerToken)
		rec := httptest.NewRecorder()
		e.router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("append log = %d %s", rec.Code, rec.Body)
		}
	}
	w = consoleRoleRequest(e, http.MethodGet, "/api/v1/steps/"+e.a.step.ID.String()+"/logs", nil, member, "")
	if w.Code != http.StatusOK {
		t.Fatalf("read step log = %d %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), secretValue) || strings.Contains(w.Body.String(), secretValue[:10]) {
		t.Fatalf("secret survived log masking: %s", w.Body)
	}
	if !strings.Contains(w.Body.String(), "before *** after") {
		t.Fatalf("masked log missing replacement: %s", w.Body)
	}

	// A fork job receives no repository secrets even when it asks the API.
	forkRunnerTok, forkRunnerHash, err := auth.NewToken(auth.RunnerPrefix)
	if err != nil {
		t.Fatal(err)
	}
	forkRunner, err := e.st.RegisterRunner(e.ctx, store.RegisterRunnerParams{
		OrgID: e.a.org.ID, Name: "fork-runner", Hostname: "fork-runner", OS: "linux", Arch: "amd64",
		Labels: []string{"fork-only"}, TokenHash: forkRunnerHash, Executor: "docker", Concurrency: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	forkRun, err := e.st.CreateRun(e.ctx, store.CreateRunParams{
		ProjectID: e.a.project.ID, WorkflowID: e.a.workflow.ID, WorkflowVersionID: e.a.version.ID,
		Event: "pull_request", Ref: "refs/pull/100/head", SHA: "fork-" + uuid.NewString()[:8],
		CommitMessage: "fork", Actor: "attacker", TrustLevel: "fork",
	}, []store.JobSeed{{
		Key: "f", JobKey: "build", Name: "fork build", RunsOn: []string{"fork-only"},
		Needs: []string{}, Image: "ubuntu:24.04", TimeoutSeconds: 3600,
	}})
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := e.st.JobsForRun(e.ctx, forkRun.ID)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("fork jobs: %v %d", err, len(jobs))
	}
	if err := e.st.SetJobQueued(e.ctx, jobs[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.PromoteQueuedRuns(e.ctx); err != nil {
		t.Fatal(err)
	}
	if claimed, err := e.st.ClaimJob(e.ctx, forkRunner.ID, time.Minute); err != nil || claimed == nil || claimed.Job.ID != jobs[0].ID {
		t.Fatalf("claim fork job: claimed=%v err=%v", claimed, err)
	}
	w = consoleRoleRequest(e, http.MethodGet, "/api/v1/runners/jobs/"+jobs[0].ID.String()+"/secrets", nil, nil, forkRunnerTok)
	if w.Code != http.StatusOK {
		t.Fatalf("fork job secrets = %d %s", w.Code, w.Body)
	}
	var got struct {
		Secrets map[string]string `json:"secrets"`
		Blocked bool              `json:"blocked"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Blocked || len(got.Secrets) != 0 || strings.Contains(w.Body.String(), secretValue) {
		t.Fatalf("fork job secret leak: %s", w.Body)
	}
}
