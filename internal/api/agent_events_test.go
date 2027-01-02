package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/store"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func seedFailedRun(t *testing.T, ctx context.Context, st *store.Store, orgID uuid.UUID, class string, source map[string]any) (store.Project, store.Run) {
	t.Helper()
	slug := "agent-" + uuid.NewString()[:8]
	p, err := st.CreateProject(ctx, orgID, slug, "Agent "+slug, "", "owner/"+slug, "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, err := st.UpsertWorkflow(ctx, p.ID, ".github/workflows/ci.yml", "CI")
	if err != nil {
		t.Fatalf("workflow: %v", err)
	}
	content := "name: CI\non: push\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo hi\n"
	v, err := st.PutWorkflowVersion(ctx, wf.ID, "sha-"+uuid.NewString()[:8], content, map[string]any{}, true, nil, nil, true)
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	run, err := st.CreateRun(ctx, store.CreateRunParams{
		ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: v.ID,
		Event: "pull_request", Ref: "refs/pull/7/head", SHA: "abc123", TrustLevel: "pull_request",
		Source: source,
	}, []store.JobSeed{{
		Key: "build", JobKey: "build", Name: "Build", Needs: []string{},
		RunsOn: []string{"ubuntu-latest"}, Image: "ubuntu:24.04", TimeoutSeconds: 600,
	}})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `
		UPDATE jobs SET status = 'completed', conclusion = 'failure', classification = $2,
		       error = 'compile failed', started_at = now(), completed_at = now()
		WHERE run_id = $1`, run.ID, class); err != nil {
		t.Fatalf("fail job: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `
		UPDATE workflow_runs SET status = 'completed', conclusion = 'failure', completed_at = now()
		WHERE id = $1`, run.ID); err != nil {
		t.Fatalf("fail run: %v", err)
	}
	run, err = st.Run(ctx, run.ID)
	if err != nil {
		t.Fatalf("reload run: %v", err)
	}
	return p, run
}

func TestDispatchActionableFailureEmitsSignedWebhookAndSSE(t *testing.T) {
	st, ctx, _ := openHATestStore(t)
	user, _ := bootstrapHAUser(t, ctx, st, "agent-events", "agent-pass-123456")
	project, run := seedFailedRun(t, ctx, st, user.OrgID, "compile_error",
		map[string]any{"repo_full_name": "owner/repo", "pr_number": 7})

	for k, v := range map[string]string{
		"agent_webhook_url":    "https://agent.example.test/hook",
		"agent_webhook_secret": "topsecret-agent-key",
		"agent_auto_token":     "on",
	} {
		if err := st.PutOrgSetting(ctx, user.OrgID, k, v); err != nil {
			t.Fatalf("put setting %s: %v", k, err)
		}
	}

	srv, _ := newHATestServer(t, st, nil, nil, nil, nil)
	var mu sync.Mutex
	var gotReq *http.Request
	var gotBody []byte
	prevClient := notifyHTTPClient
	notifyHTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotReq = r.Clone(context.Background())
		gotReq.Body = io.NopCloser(bytes.NewReader(b))
		gotBody = b
		mu.Unlock()
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"ok":true}`)),
			Header: make(http.Header)}, nil
	})}
	defer func() { notifyHTTPClient = prevClient }()

	ch, unsub := srv.agentEventHub().subscribe(user.OrgID)
	defer unsub()

	srv.dispatchActionableFailure(ctx, run, "failure")

	var ev agentEvent
	select {
	case ev = <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("no ci.failure.actionable SSE event published")
	}
	if ev.Event != "ci.failure.actionable" {
		t.Fatalf("event = %q", ev.Event)
	}
	mu.Lock()
	req, body := gotReq, append([]byte(nil), gotBody...)
	mu.Unlock()
	if req == nil {
		t.Fatal("agent webhook was not called")
	}
	if req.URL.String() != "https://agent.example.test/hook" {
		t.Fatalf("webhook url = %s", req.URL)
	}
	if got := req.Header.Get("X-Kern-Event"); got != "ci.failure.actionable" {
		t.Fatalf("X-Kern-Event = %q", got)
	}
	mac := hmac.New(sha256.New, []byte("topsecret-agent-key"))
	mac.Write(body)
	wantSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if got := req.Header.Get("X-Kern-Signature"); got != wantSig {
		t.Fatalf("signature = %q, want %q", got, wantSig)
	}
	var ssePayload map[string]any
	if err := json.Unmarshal(ev.Data, &ssePayload); err != nil {
		t.Fatalf("sse payload json: %v", err)
	}
	for _, secretKey := range []string{"agent_token", "agent_token_expires_in_minutes", "agent_token_profile"} {
		if _, leaked := ssePayload[secretKey]; leaked {
			t.Fatalf("SSE payload leaked %s", secretKey)
		}
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("payload json: %v", err)
	}
	if payload["event"] != "ci.failure.actionable" || payload["run_id"] != run.ID.String() {
		t.Fatalf("payload envelope = %v", payload)
	}
	if ssePayload["event"] != payload["event"] || ssePayload["run_id"] != payload["run_id"] {
		t.Fatalf("SSE envelope mismatch: sse=%v webhook=%v", ssePayload, payload)
	}
	verdict, _ := payload["verdict"].(map[string]any)
	if verdict["class"] != "code" || verdict["retryable"] != false {
		t.Fatalf("verdict = %v", verdict)
	}
	if _, ok := payload["bundle"].(map[string]any); !ok {
		t.Fatalf("missing diagnose bundle: %v", payload)
	}
	token, _ := payload["agent_token"].(string)
	if !strings.HasPrefix(token, "kern_") {
		t.Fatalf("agent_token = %q", token)
	}
	if payload["agent_token_expires_in_minutes"] != float64(60) {
		t.Fatalf("token ttl marker = %v", payload["agent_token_expires_in_minutes"])
	}
	u, grant, err := st.UserByAPIToken(ctx, auth.HashToken(token))
	if err != nil {
		t.Fatalf("minted token lookup: %v", err)
	}
	if u.OrgID != user.OrgID || grant.PullRequest != 7 || len(grant.Projects) != 1 || grant.Projects[0] != project.Slug {
		t.Fatalf("minted grant = %+v org=%s", grant, u.OrgID)
	}
	hasWrite := false
	for _, sc := range grant.Scopes {
		if sc == "write" {
			hasWrite = true
		}
	}
	if !hasWrite {
		t.Fatalf("minted token lacks write scope: %v", grant.Scopes)
	}
}

func TestDispatchSuppressesTransientFailures(t *testing.T) {
	st, ctx, _ := openHATestStore(t)
	user, _ := bootstrapHAUser(t, ctx, st, "agent-transient", "agent-pass-123456")
	for _, class := range []string{"network", "oom", "infra"} {
		_, run := seedFailedRun(t, ctx, st, user.OrgID, class, map[string]any{"pr_number": 9})
		for k, v := range map[string]string{
			"agent_webhook_url":    "https://agent.example.test/hook",
			"agent_webhook_secret": "topsecret-agent-key",
			"agent_auto_token":     "on",
		} {
			if err := st.PutOrgSetting(ctx, user.OrgID, k, v); err != nil {
				t.Fatalf("put setting %s: %v", k, err)
			}
		}
		srv, _ := newHATestServer(t, st, nil, nil, nil, nil)
		called := 0
		prevClient := notifyHTTPClient
		notifyHTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			called++
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok")), Header: make(http.Header)}, nil
		})}
		ch, unsub := srv.agentEventHub().subscribe(user.OrgID)
		srv.dispatchActionableFailure(ctx, run, "failure")
		select {
		case ev := <-ch:
			t.Fatalf("classification %s emitted actionable event: %s", class, ev.Data)
		case <-time.After(150 * time.Millisecond):
		}
		if called != 0 {
			t.Fatalf("classification %s sent webhook %d times", class, called)
		}
		unsub()
		notifyHTTPClient = prevClient
	}
}

// sseRecorder is a concurrency-safe ResponseWriter+Flusher for the streaming
// handler test (ResponseRecorder is not safe to read while the handler writes).
type sseRecorder struct {
	mu     sync.Mutex
	header http.Header
	body   bytes.Buffer
	code   int
}

func newSSERecorder() *sseRecorder          { return &sseRecorder{header: make(http.Header)} }
func (r *sseRecorder) Header() http.Header  { return r.header }
func (r *sseRecorder) WriteHeader(code int) { r.mu.Lock(); r.code = code; r.mu.Unlock() }
func (r *sseRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.body.Write(p)
}
func (r *sseRecorder) Flush() {}
func (r *sseRecorder) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.body.String()
}

func TestEventsStreamSSE(t *testing.T) {
	st, ctx, _ := openHATestStore(t)
	user, token := bootstrapHAUser(t, ctx, st, "agent-sse", "agent-pass-123456")
	srv, router := newHATestServer(t, st, nil, nil, nil, nil)

	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/events/stream", nil).WithContext(reqCtx)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := newSSERecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		router.ServeHTTP(rec, req)
	}()
	// Wait until the handler has subscribed.
	deadline := time.Now().Add(2 * time.Second)
	for srv.agentEventHub().subscriberCount(user.OrgID) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("SSE handler did not subscribe")
		}
		time.Sleep(5 * time.Millisecond)
	}
	payload := []byte(`{"event":"ci.failure.actionable","run_id":"abc"}`)
	srv.agentEventHub().publish(user.OrgID, agentEvent{Event: "ci.failure.actionable", Data: payload})
	deadline = time.Now().Add(2 * time.Second)
	for !strings.Contains(rec.String(), "event: ci.failure.actionable") {
		if time.Now().After(deadline) {
			t.Fatalf("SSE body missing event: %q", rec.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("SSE handler did not exit after context cancel")
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q", ct)
	}
	if !strings.Contains(rec.String(), "data: "+string(payload)) {
		t.Fatalf("SSE body = %q", rec.String())
	}
}

func mcpToolCall(t *testing.T, router *gin.Engine, token, name string, args map[string]any) (bool, string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": args},
	})
	w := haRequest(router, http.MethodPost, "/api/v1/mcp", token, body)
	if w.Code != http.StatusOK {
		t.Fatalf("mcp status = %d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("mcp response json: %v body=%s", err, w.Body.String())
	}
	text := ""
	if len(resp.Result.Content) > 0 {
		text = resp.Result.Content[0].Text
	}
	if resp.Error != nil {
		return true, resp.Error.Message
	}
	return resp.Result.IsError, text
}

func TestMCPExecReproSandboxAndPatchValidation(t *testing.T) {
	st, ctx, _ := openHATestStore(t)
	user, token := bootstrapHAUser(t, ctx, st, "agent-repro", "agent-pass-123456")
	slug := "repro-" + uuid.NewString()[:8]
	p, err := st.CreateProject(ctx, user.OrgID, slug, "Repro", "", "owner/"+slug, "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	srv, router := newHATestServer(t, st, nil, nil, nil, nil)

	patch := "diff --git a/hello.txt b/hello.txt\n--- a/hello.txt\n+++ b/hello.txt\n@@ -1 +1 @@\n-old\n+new\n"
	isErr, text := mcpToolCall(t, router, token, "kern_exec_repro", map[string]any{
		"project": slug, "patch_diff": patch, "command": "go test ./...",
		"runs_on": []string{"self-hosted", "linux"}, "timeout_seconds": 120, "sha": "abc123",
	})
	if isErr {
		t.Fatalf("kern_exec_repro failed: %s", text)
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatalf("result json: %v (%s)", err, text)
	}
	runID, err := uuid.Parse(result["run_id"].(string))
	if err != nil {
		t.Fatalf("run_id: %v", err)
	}
	run, err := st.Run(ctx, runID)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if run.TrustLevel != "fork" {
		t.Fatalf("run trust level = %q, want fork", run.TrustLevel)
	}
	if result["trust_level"] != "fork" {
		t.Fatalf("result trust_level = %v", result["trust_level"])
	}
	jobs, err := st.JobsForRun(ctx, runID)
	if err != nil || len(jobs) == 0 {
		t.Fatalf("jobs: %v len=%d", err, len(jobs))
	}
	_ = srv

	// The workflow is digest-scoped under the hidden .kern/exec/ namespace and
	// never becomes a visible project workflow.
	wfs, err := st.Workflows(ctx, p.ID)
	if err != nil {
		t.Fatalf("workflows: %v", err)
	}
	hidden := 0
	for _, wf := range wfs {
		if strings.HasPrefix(wf.Path, ".github/workflows/") {
			t.Fatalf("kern_exec_repro inserted a repository workflow row: %s", wf.Path)
		}
		if strings.HasPrefix(wf.Path, ".kern/exec/") {
			hidden++
		}
	}
	if hidden != 1 {
		t.Fatalf("hidden digest workflow rows = %d, want 1 (paths=%v)", hidden, wfs)
	}
	// Repeating the same patch/command reuses the digest-scoped row.
	isErr, _ = mcpToolCall(t, router, token, "kern_exec_repro", map[string]any{
		"project": slug, "patch_diff": patch, "command": "go test ./...",
		"runs_on": []string{"self-hosted", "linux"}, "timeout_seconds": 120, "sha": "abc123",
	})
	if isErr {
		t.Fatal("second kern_exec_repro failed")
	}
	wfs, _ = st.Workflows(ctx, p.ID)
	hidden = 0
	for _, wf := range wfs {
		if strings.HasPrefix(wf.Path, ".kern/exec/") {
			hidden++
		}
	}
	if hidden != 1 {
		t.Fatalf("digest-scoped workflow duplicated: %d rows", hidden)
	}

	// Escaping patches are refused before any run is created.
	for _, bad := range []string{
		"diff --git a/../evil b/../evil\n--- a/../evil\n+++ b/../evil\n@@ -1 +1 @@\n-a\n+b\n",
		"--- /etc/passwd\n+++ /etc/passwd\n@@ -1 +1 @@\n-a\n+b\n",
		"diff --git a/.git/config b/.git/config\n--- a/.git/config\n+++ b/.git/config\n@@ -1 +1 @@\n-a\n+b\n",
	} {
		isErr, msg := mcpToolCall(t, router, token, "kern_exec_repro", map[string]any{
			"project": slug, "patch_diff": bad, "command": "true", "sha": "abc123",
		})
		if !isErr {
			t.Fatalf("escaping patch accepted: %q", bad)
		}
		if !strings.Contains(msg, "patch") {
			t.Fatalf("escaping patch refusal message = %q", msg)
		}
	}
	wfs, _ = st.Workflows(ctx, p.ID)
	if len(wfs) != 1 {
		t.Fatalf("refused patch created workflow rows: %d", len(wfs))
	}
}
