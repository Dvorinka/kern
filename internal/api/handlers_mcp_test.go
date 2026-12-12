package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/store"
)

func TestMCPArgHelpers(t *testing.T) {
	params := json.RawMessage(`{"name":"kern_trigger_run","arguments":{"project":"p1","limit":5,"inputs":{"a":1},"flag":true}}`)
	var call struct {
		Arguments map[string]json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &call); err != nil {
		t.Fatalf("unmarshal params: %v", err)
	}
	args := call.Arguments
	if got := mcpArgStringOr(args, "project"); got != "p1" {
		t.Fatalf("string arg = %q", got)
	}
	if got := mcpArgInt(args, "limit", 20); got != 5 {
		t.Fatalf("int arg = %d", got)
	}
	if got := mcpArgInt(args, "missing", 7); got != 7 {
		t.Fatalf("default int = %d", got)
	}
	if b, ok := mcpArgBool(args, "flag"); !ok || !b {
		t.Fatalf("bool arg = %v,%v", b, ok)
	}
	if _, ok := mcpArgBool(args, "project"); ok {
		t.Fatal("string arg must not parse as bool")
	}
	if got := mcpArgStringSlice(args, "missing"); len(got) != 0 {
		t.Fatalf("missing string slice = %v", got)
	}
	raw, ok := mcpArgRaw(args, "inputs")
	if !ok {
		t.Fatal("inputs raw missing")
	}
	var inputs map[string]any
	if err := json.Unmarshal(raw, &inputs); err != nil || inputs["a"] != float64(1) {
		t.Fatalf("inputs raw = %s (%v)", raw, err)
	}
}

func TestMCPArgStringSlice(t *testing.T) {
	args := map[string]json.RawMessage{
		"list":   json.RawMessage(`["linux","x64"]`),
		"single": json.RawMessage(`"android"`),
		"bad":    json.RawMessage(`{"x":1}`),
	}
	if got := mcpArgStringSlice(args, "list"); len(got) != 2 || got[0] != "linux" || got[1] != "x64" {
		t.Fatalf("list = %v", got)
	}
	if got := mcpArgStringSlice(args, "single"); len(got) != 1 || got[0] != "android" {
		t.Fatalf("single = %v", got)
	}
	if got := mcpArgStringSlice(args, "bad"); len(got) != 0 {
		t.Fatalf("bad = %v", got)
	}
}

// TestMCPResolveWorkflow exercises the UUID/path/name/basename resolution the
// trigger tool applies, including ambiguity and cross-project rejection.
func TestMCPResolveWorkflow(t *testing.T) {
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

	user, err := st.Bootstrap(ctx, "it-org", "IT Org", "it@kern.local", "IT", "x")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	suffix := uuid.NewString()[:8]
	p, err := st.CreateProject(ctx, user.OrgID, "mcp-"+suffix, "MCP", "", "mcp/repo", "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	other, err := st.CreateProject(ctx, user.OrgID, "mcp-other-"+suffix, "Other", "", "mcp/other", "", "main")
	if err != nil {
		t.Fatalf("other project: %v", err)
	}
	wfA, err := st.UpsertWorkflow(ctx, p.ID, ".github/workflows/ci.yml", "CI")
	if err != nil {
		t.Fatalf("workflow A: %v", err)
	}
	if _, err := st.UpsertWorkflow(ctx, p.ID, "nested/deep/ci.yml", "CI"); err != nil {
		t.Fatalf("workflow B: %v", err)
	}
	wfC, err := st.UpsertWorkflow(ctx, p.ID, ".github/workflows/release.yml", "Release")
	if err != nil {
		t.Fatalf("workflow C: %v", err)
	}
	foreign, err := st.UpsertWorkflow(ctx, other.ID, ".github/workflows/ci.yml", "Foreign")
	if err != nil {
		t.Fatalf("foreign workflow: %v", err)
	}

	s := &Server{Store: st}

	// UUID resolves directly.
	got, err := s.mcpResolveWorkflow(ctx, p.ID, wfA.ID.String())
	if err != nil || got.ID != wfA.ID {
		t.Fatalf("uuid resolve: %v %v", got.ID, err)
	}
	// Exact path resolves.
	got, err = s.mcpResolveWorkflow(ctx, p.ID, ".github/workflows/release.yml")
	if err != nil || got.ID != wfC.ID {
		t.Fatalf("path resolve: %v %v", got.ID, err)
	}
	// Name is ambiguous across the two "CI" workflows.
	if _, err := s.mcpResolveWorkflow(ctx, p.ID, "CI"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("ambiguous name should fail, got %v", err)
	}
	// Basename ci.yml is ambiguous too.
	if _, err := s.mcpResolveWorkflow(ctx, p.ID, "ci.yml"); err == nil {
		t.Fatal("basename ci.yml should be ambiguous")
	}
	// A foreign project's workflow UUID is rejected.
	if _, err := s.mcpResolveWorkflow(ctx, p.ID, foreign.ID.String()); err == nil {
		t.Fatal("cross-project workflow must not resolve")
	}
	// Unknown names miss cleanly.
	if _, err := s.mcpResolveWorkflow(ctx, p.ID, "nope"); err == nil {
		t.Fatal("unknown workflow should fail")
	}
}

func TestMCPSessionOwnership(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := &Server{}
	userA := uuid.New()
	userB := uuid.New()
	sess := &mcpSession{
		id:      "sess-a",
		userID:  userA,
		created: time.Now(),
		notify:  make(chan []byte, 4),
	}
	s.mcpSessions.Store(sess.id, sess)

	newCtx := func(method, sid string, uid *uuid.UUID) (*gin.Context, *httptest.ResponseRecorder) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(method, "/api/v1/mcp", nil)
		if sid != "" {
			c.Request.Header.Set("Mcp-Session-Id", sid)
		}
		if uid != nil {
			c.Set(ctxUser, store.User{ID: *uid})
		}
		return c, w
	}

	cB, _ := newCtx(http.MethodPost, sess.id, &userB)
	if got, ok := s.mcpSessionFor(cB); ok || got != nil {
		t.Fatalf("expected foreign user lookup to fail, got (%v, %v)", got, ok)
	}

	cAnon, _ := newCtx(http.MethodPost, sess.id, nil)
	if got, ok := s.mcpSessionFor(cAnon); ok || got != nil {
		t.Fatalf("expected unauthenticated lookup to fail, got (%v, %v)", got, ok)
	}

	cA, _ := newCtx(http.MethodPost, sess.id, &userA)
	if got, ok := s.mcpSessionFor(cA); !ok || got != sess {
		t.Fatalf("expected owner lookup to succeed, got (%v, %v)", got, ok)
	}

	cDelB, wDelB := newCtx(http.MethodDelete, sess.id, &userB)
	s.mcpCloseSession(cDelB)
	if wDelB.Code != http.StatusNotFound {
		t.Fatalf("cross-user DELETE status = %d, want %d", wDelB.Code, http.StatusNotFound)
	}
	if _, stillPresent := s.mcpSessions.Load(sess.id); !stillPresent {
		t.Fatal("cross-user DELETE removed owner's session")
	}

	cDelA, wDelA := newCtx(http.MethodDelete, sess.id, &userA)
	s.mcpCloseSession(cDelA)
	if wDelA.Code != http.StatusOK {
		t.Fatalf("owner DELETE status = %d, want %d", wDelA.Code, http.StatusOK)
	}
	if _, stillPresent := s.mcpSessions.Load(sess.id); stillPresent {
		t.Fatal("owner DELETE left session present")
	}
}

type failingReader struct{ err error }

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }
func (f failingReader) Close() error             { return nil }

func TestMCPBodyReadErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := &Server{}

	t.Run("oversized body returns 413", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		big := bytes.Repeat([]byte("a"), (4<<20)+64)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/mcp", bytes.NewReader(big))
		s.mcp(c)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want %d", w.Code, http.StatusRequestEntityTooLarge)
		}
	})

	t.Run("read failure returns 400", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/mcp", failingReader{err: errors.New("boom")})
		s.mcp(c)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d", w.Code, http.StatusBadRequest)
		}
		if !strings.Contains(w.Body.String(), "failed to read request body") {
			t.Fatalf("unexpected body: %s", w.Body.String())
		}
	})
}

// kern_exec_job mirrors the admin-only REST exec route. Regression coverage
// for the MCP bypass: a read token or non-admin member must be refused before
// the shared exec-session code is reached.
func TestMCPExecJobRequiresAdminScopeAndRole(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name   string
		kind   string
		role   string
		scopes []string
		want   string
	}{
		{"read token", "api_token", "owner", []string{"read"}, "token requires the admin scope"},
		{"write token", "api_token", "admin", []string{"read", "write"}, "token requires the admin scope"},
		{"member session", "session", "member", nil, "requires the admin role"},
		{"member admin token", "api_token", "member", []string{"admin"}, "requires the admin role"},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/mcp", nil)
		c.Set(ctxUser, store.User{Role: tc.role})
		c.Set(ctxAuthKind, tc.kind)
		c.Set(ctxAPIScopes, tc.scopes)
		params := json.RawMessage(`{"name":"kern_exec_job","arguments":{"job_id":"` + uuid.NewString() + `","command":"id"}}`)
		resp := (&Server{}).mcpCall(c, rpcRequest{ID: json.RawMessage(`1`), Params: params})
		if resp == nil {
			t.Fatalf("%s: no response", tc.name)
		}
		data, err := json.Marshal(resp.Result)
		if err != nil {
			t.Fatalf("%s: marshal result: %v", tc.name, err)
		}
		if !strings.Contains(string(data), tc.want) {
			t.Fatalf("%s: result %s does not contain %q", tc.name, data, tc.want)
		}
	}
}

func TestMCPExecJobDeniedToProjectScopedTokens(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/mcp", nil)
	c.Set(ctxUser, store.User{Role: "owner"})
	c.Set(ctxAuthKind, "api_token")
	c.Set(ctxAPIScopes, []string{"admin"})
	c.Set(ctxTokenProjects, []string{"herald"})
	params := json.RawMessage(`{"name":"kern_exec_job","arguments":{"job_id":"` + uuid.NewString() + `","command":"id"}}`)
	resp := (&Server{}).mcpCall(c, rpcRequest{ID: json.RawMessage(`1`), Params: params})
	data, err := json.Marshal(resp.Result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "not available to project-scoped tokens") {
		t.Fatalf("project-scoped exec was not denied: %s", data)
	}
}
