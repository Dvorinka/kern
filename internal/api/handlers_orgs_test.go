package api

import (
	"bytes"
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

	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/config"
	"github.com/dvorinka/kern/internal/store"
)

type multiOrgTestEnv struct {
	t      *testing.T
	st     *store.Store
	cfg    *config.Config
	srv    *Server
	router *gin.Engine
	ctx    context.Context
	user   store.User
	orgA   store.Org
	projA  store.Project
}

func setupMultiOrgAPI(t *testing.T) *multiOrgTestEnv {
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
	user, err := st.Bootstrap(ctx, "mo-"+suffix, "MO Org",
		"mo-"+suffix+"@kern.local", "MO", "x")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	// Load the full Org row for the freshly bootstrapped org.
	var orgA store.Org
	if err := st.Pool().QueryRow(ctx,
		`SELECT id, slug, name, created_at FROM orgs WHERE id = $1`, user.OrgID).
		Scan(&orgA.ID, &orgA.Slug, &orgA.Name, &orgA.CreatedAt); err != nil {
		t.Fatalf("load org: %v", err)
	}
	projA, err := st.CreateProject(ctx, orgA.ID, "a-"+suffix, "A Project", "", "a/proj", "", "main")
	if err != nil {
		t.Fatalf("project A: %v", err)
	}
	cfg := &config.Config{
		Env:            "development",
		SessionSecret:  "test-session-secret-0123456789abcdef",
		SessionTTL:     time.Hour,
		AllowOrgCreate: true,
	}
	gin.SetMode(gin.TestMode)
	srv := &Server{Cfg: cfg, Store: st, Log: zap.NewNop(), limiter: newLoginLimiter(8, time.Minute)}
	return &multiOrgTestEnv{
		t: t, st: st, cfg: cfg, srv: srv, router: srv.buildRouter(),
		ctx: ctx, user: user, orgA: orgA, projA: projA,
	}
}

func (e *multiOrgTestEnv) sessionCookie(userID uuid.UUID) *http.Cookie {
	e.t.Helper()
	raw, hash, err := auth.NewToken("")
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.CreateSession(e.ctx, userID, hash, time.Now().Add(time.Hour)); err != nil {
		e.t.Fatalf("create session: %v", err)
	}
	return &http.Cookie{Name: auth.SessionCookie, Value: raw}
}

func (e *multiOrgTestEnv) request(method, path string, body any, cookie *http.Cookie, bearer string) *httptest.ResponseRecorder {
	e.t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			e.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	return w
}

func decodeJSON(t *testing.T, w *httptest.ResponseRecorder, out any) {
	t.Helper()
	if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
		t.Fatalf("decode response %s: %v", w.Body.String(), err)
	}
}

func TestOrgsListCreateAndSwitch(t *testing.T) {
	e := setupMultiOrgAPI(t)
	cookie := e.sessionCookie(e.user.ID)
	otherSession := e.sessionCookie(e.user.ID)

	// GET /orgs starts with the bootstrap org active.
	w := e.request(http.MethodGet, "/api/v1/orgs", nil, cookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("list orgs = %d %s", w.Code, w.Body)
	}
	var listed struct {
		Orgs []store.UserOrg `json:"orgs"`
	}
	decodeJSON(t, w, &listed)
	if len(listed.Orgs) != 1 || listed.Orgs[0].ID != e.orgA.ID || !listed.Orgs[0].Active || listed.Orgs[0].Role != "owner" {
		t.Fatalf("initial orgs = %+v", listed.Orgs)
	}

	// Owner creates a second org. Creation does not switch the session.
	slugB := "org-b-" + uuid.NewString()[:8]
	w = e.request(http.MethodPost, "/api/v1/orgs", map[string]any{"name": "Org B", "slug": slugB}, cookie, "")
	if w.Code != http.StatusCreated {
		t.Fatalf("create org = %d %s", w.Code, w.Body)
	}
	var created struct {
		Org store.UserOrg `json:"org"`
	}
	decodeJSON(t, w, &created)
	if created.Org.ID == uuid.Nil || created.Org.Slug != slugB || created.Org.Role != "owner" || created.Org.Active {
		t.Fatalf("created org = %+v", created.Org)
	}
	orgB := created.Org
	var auditCreate int
	if err := e.st.Pool().QueryRow(e.ctx,
		`SELECT COUNT(*) FROM audit_events WHERE org_id = $1 AND action = 'org.create' AND actor_user_id = $2`,
		orgB.ID, e.user.ID).Scan(&auditCreate); err != nil || auditCreate != 1 {
		t.Fatalf("org.create audit count=%d err=%v", auditCreate, err)
	}

	// Duplicate slug conflicts; invalid slug rejects.
	if w = e.request(http.MethodPost, "/api/v1/orgs", map[string]any{"name": "Dup", "slug": slugB}, cookie, ""); w.Code != http.StatusConflict {
		t.Fatalf("duplicate slug = %d %s, want 409", w.Code, w.Body)
	}
	if w = e.request(http.MethodPost, "/api/v1/orgs", map[string]any{"name": "Bad", "slug": "Bad Slug!"}, cookie, ""); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid slug = %d %s, want 400", w.Code, w.Body)
	}
	if w = e.request(http.MethodPost, "/api/v1/orgs", map[string]any{"name": ""}, cookie, ""); w.Code != http.StatusBadRequest {
		t.Fatalf("empty name = %d %s, want 400", w.Code, w.Body)
	}

	// Switching verifies membership and updates only this session's active org.
	w = e.request(http.MethodPost, "/api/v1/auth/switch-org", map[string]any{"org_id": orgB.ID}, cookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("switch org = %d %s", w.Code, w.Body)
	}
	var switched struct {
		User store.User    `json:"user"`
		Org  store.UserOrg `json:"org"`
	}
	decodeJSON(t, w, &switched)
	if switched.User.OrgID != orgB.ID || switched.User.Role != "owner" || !switched.Org.Active {
		t.Fatalf("switch response = %+v", switched)
	}
	// The other session stays on org A.
	var me struct {
		User store.User `json:"user"`
	}
	w = e.request(http.MethodGet, "/api/v1/auth/me", nil, otherSession, "")
	if w.Code != http.StatusOK {
		t.Fatalf("me other session = %d %s", w.Code, w.Body)
	}
	decodeJSON(t, w, &me)
	if me.User.OrgID != e.orgA.ID {
		t.Fatalf("other session org = %s, want %s", me.User.OrgID, e.orgA.ID)
	}

	// The switched session now sees org B's empty project list, not org A's.
	w = e.request(http.MethodGet, "/api/v1/projects", nil, cookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("projects after switch = %d %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), e.projA.Slug) {
		t.Fatalf("switched session leaked old org project: %s", w.Body)
	}
	w = e.request(http.MethodGet, "/api/v1/orgs", nil, cookie, "")
	decodeJSON(t, w, &listed)
	active := map[uuid.UUID]bool{}
	for _, o := range listed.Orgs {
		active[o.ID] = o.Active
	}
	if len(listed.Orgs) != 2 || active[e.orgA.ID] || !active[orgB.ID] {
		t.Fatalf("orgs after switch = %+v", listed.Orgs)
	}

	// Switch back by slug restores org A and its project.
	w = e.request(http.MethodPost, "/api/v1/auth/switch-org", map[string]any{"slug": e.orgA.Slug}, cookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("switch back = %d %s", w.Code, w.Body)
	}
	w = e.request(http.MethodGet, "/api/v1/projects", nil, cookie, "")
	if !strings.Contains(w.Body.String(), e.projA.Slug) {
		t.Fatalf("project A missing after switching back: %s", w.Body)
	}
	var auditSwitch int
	if err := e.st.Pool().QueryRow(e.ctx,
		`SELECT COUNT(*) FROM audit_events WHERE action = 'org.switch' AND actor_user_id = $1`,
		e.user.ID).Scan(&auditSwitch); err != nil || auditSwitch != 2 {
		t.Fatalf("org.switch audit count=%d err=%v, want 2", auditSwitch, err)
	}

	// A non-member org returns 404 and does not change the session.
	otherOwner, err := e.st.CreateMember(e.ctx, e.orgA.ID, "owner-"+uuid.NewString()[:8]+"@kern.local", "Other", "x", "owner")
	if err != nil {
		t.Fatalf("other owner: %v", err)
	}
	member, err := e.st.CreateMember(e.ctx, e.orgA.ID, "member-"+uuid.NewString()[:8]+"@kern.local", "Member", "x", "member")
	if err != nil {
		t.Fatalf("member: %v", err)
	}
	orgC, err := e.st.CreateOrg(e.ctx, otherOwner.ID, "org-c-"+uuid.NewString()[:8], "Org C")
	if err != nil {
		t.Fatalf("org C: %v", err)
	}
	w = e.request(http.MethodPost, "/api/v1/auth/switch-org", map[string]any{"org_id": orgC.ID}, cookie, "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("foreign org switch = %d %s, want 404", w.Code, w.Body)
	}
	w = e.request(http.MethodGet, "/api/v1/auth/me", nil, cookie, "")
	decodeJSON(t, w, &me)
	if me.User.OrgID != e.orgA.ID {
		t.Fatalf("foreign switch mutated session org = %s", me.User.OrgID)
	}
	if w = e.request(http.MethodPost, "/api/v1/auth/switch-org", map[string]any{"org_id": "not-a-uuid"}, cookie, ""); w.Code != http.StatusBadRequest {
		t.Fatalf("bad org id = %d, want 400", w.Code)
	}

	// Non-owner members cannot create orgs but can list memberships.
	memberCookie := e.sessionCookie(member.ID)
	if w = e.request(http.MethodPost, "/api/v1/orgs", map[string]any{"name": "Nope"}, memberCookie, ""); w.Code != http.StatusForbidden {
		t.Fatalf("member create org = %d %s, want 403", w.Code, w.Body)
	}
	if w = e.request(http.MethodGet, "/api/v1/orgs", nil, memberCookie, ""); w.Code != http.StatusOK {
		t.Fatalf("member list orgs = %d %s", w.Code, w.Body)
	}

	// API tokens have no browser session to switch.
	tok, err := issueOrgToken(e.t, e.ctx, e.st, e.user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if w = e.request(http.MethodPost, "/api/v1/auth/switch-org", map[string]any{"org_id": orgB.ID}, nil, tok); w.Code != http.StatusBadRequest {
		t.Fatalf("token switch-org = %d %s, want 400", w.Code, w.Body)
	}

	// Unauthenticated requests are rejected.
	if w = e.request(http.MethodGet, "/api/v1/orgs", nil, nil, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous list orgs = %d, want 401", w.Code)
	}

	// KERN_ALLOW_ORG_CREATE=false refuses creation and reports it in /meta.
	e.cfg.AllowOrgCreate = false
	if w = e.request(http.MethodPost, "/api/v1/orgs", map[string]any{"name": "Blocked"}, cookie, ""); w.Code != http.StatusForbidden {
		t.Fatalf("disabled create org = %d %s, want 403", w.Code, w.Body)
	}
	w = e.request(http.MethodGet, "/api/v1/meta", nil, nil, "")
	if strings.Contains(w.Body.String(), `"allow_org_create":true`) {
		t.Fatalf("meta still advertises org creation: %s", w.Body)
	}
}

func issueOrgToken(t *testing.T, ctx context.Context, st *store.Store, userID uuid.UUID) (string, error) {
	t.Helper()
	tok, hash, err := auth.NewToken(auth.APIPrefix)
	if err != nil {
		return "", err
	}
	_, err = st.CreateAPIToken(ctx, userID, "org-test", auth.TokenPrefix(tok), hash,
		[]string{"read", "write", "admin"}, nil, nil, nil, 0)
	return tok, err
}
