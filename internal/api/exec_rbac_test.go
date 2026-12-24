package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/config"
	"github.com/dvorinka/kern/internal/github"
	"github.com/dvorinka/kern/internal/store"
)

func TestExecRBAC(t *testing.T) {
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
	suffix := uuid.NewString()[:8]
	p, err := st.CreateProject(ctx, owner.OrgID, "exec-rbac-"+suffix, "Exec RBAC", "", "acme/repo", "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, err := st.UpsertWorkflow(ctx, p.ID, ".github/workflows/exec.yml", "Exec")
	if err != nil {
		t.Fatalf("workflow: %v", err)
	}
	v, err := st.PutWorkflowVersion(ctx, wf.ID, "exec-rbac-"+suffix, "name: Exec", map[string]any{}, true, nil, nil, true)
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	run, err := st.CreateRun(ctx, store.CreateRunParams{
		ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: v.ID,
		Event: "push", Ref: "refs/heads/main", SHA: "abc123", TrustLevel: "trusted",
	}, []store.JobSeed{{
		Key: "build", JobKey: "build", RunsOn: []string{"ubuntu-latest"},
		Needs: []string{}, Image: "ubuntu:24.04", TimeoutSeconds: 3600,
	}})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	jobs, err := st.JobsForRun(ctx, run.ID)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs: %v n=%d", err, len(jobs))
	}
	ex, err := st.CreateExec(ctx, jobs[0].ID, "echo hi", false, &owner.ID)
	if err != nil {
		t.Fatalf("create exec: %v", err)
	}
	member, err := st.CreateMember(ctx, owner.OrgID, "exec-member-"+suffix+"@example.test", "Member", "x", "member")
	if err != nil {
		t.Fatalf("member: %v", err)
	}
	adminUser, err := st.CreateMember(ctx, owner.OrgID, "exec-admin-"+suffix+"@example.test", "Admin", "x", "admin")
	if err != nil {
		t.Fatalf("admin: %v", err)
	}
	var otherOrg uuid.UUID
	if err := st.Pool().QueryRow(ctx, `
		INSERT INTO orgs (slug, name) VALUES ($1, $2) RETURNING id`,
		"exec-rbac-other-"+suffix, "Other Org").Scan(&otherOrg); err != nil {
		t.Fatalf("other org: %v", err)
	}
	otherAdmin, err := st.CreateMember(ctx, otherOrg, "exec-other-admin-"+suffix+"@example.test", "Other Admin", "x", "admin")
	if err != nil {
		t.Fatalf("other admin: %v", err)
	}
	t.Cleanup(func() {
		_, _ = st.Pool().Exec(context.Background(), `DELETE FROM orgs WHERE id = $1`, otherOrg)
		_, _ = st.Pool().Exec(context.Background(), `DELETE FROM users WHERE id IN ($1, $2, $3)`,
			member.ID, adminUser.ID, otherAdmin.ID)
		_, _ = st.Pool().Exec(context.Background(), `DELETE FROM projects WHERE id = $1`, p.ID)
	})
	tokenFor := func(userID uuid.UUID, scopes []string) string {
		t.Helper()
		tok, hash, err := auth.NewToken(auth.APIPrefix)
		if err != nil {
			t.Fatalf("new token: %v", err)
		}
		if _, err := st.CreateAPIToken(ctx, userID, "exec-rbac", auth.TokenPrefix(tok), hash, scopes, nil, nil, nil, 0); err != nil {
			t.Fatalf("create api token: %v", err)
		}
		return tok
	}
	memberRoleToken := tokenFor(member.ID, []string{"admin"})
	readScopeToken := tokenFor(adminUser.ID, []string{"read"})
	adminToken := tokenFor(adminUser.ID, []string{"read", "write", "admin"})
	foreignAdminToken := tokenFor(otherAdmin.ID, []string{"admin"})

	s := &Server{
		Cfg: &config.Config{
			Env:            "development",
			AllowedOrigins: []string{"http://localhost:5173"},
			SessionSecret:  "test-session-secret-0123456789abcdef",
		},
		Store: st,
		Log:   zap.NewNop(),
		GH:    &github.Resolver{},
	}
	r := s.buildRouter()
	call := func(token string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/exec/"+ex.ID.String(), nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	if w := call(memberRoleToken); w.Code != http.StatusForbidden {
		t.Fatalf("member role with admin scope = %d body=%s, want 403", w.Code, w.Body.String())
	}
	if w := call(readScopeToken); w.Code != http.StatusForbidden {
		t.Fatalf("admin role with read scope = %d body=%s, want 403", w.Code, w.Body.String())
	}
	if w := call(foreignAdminToken); w.Code != http.StatusNotFound {
		t.Fatalf("foreign org admin = %d body=%s, want 404", w.Code, w.Body.String())
	}
	if w := call(adminToken); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), ex.ID.String()) {
		t.Fatalf("admin admin-scope = %d body=%s, want 200 with exec", w.Code, w.Body.String())
	}
}
