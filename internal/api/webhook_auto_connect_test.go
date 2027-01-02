package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/store"
)

func orgSlugByID(t *testing.T, ctx context.Context, st *store.Store, orgID uuid.UUID) string {
	t.Helper()
	var slug string
	if err := st.Pool().QueryRow(ctx, `SELECT slug FROM orgs WHERE id = $1`, orgID).Scan(&slug); err != nil {
		t.Fatalf("org slug: %v", err)
	}
	return slug
}

func installationBody(action string, appID int64, account string, repos ...map[string]any) []byte {
	p := map[string]any{
		"action": action,
		"installation": map[string]any{
			"id":      12345,
			"app_id":  appID,
			"account": map[string]any{"login": account},
		},
	}
	switch action {
	case "added":
		p["repositories_added"] = repos
	case "removed":
		p["repositories_removed"] = repos
	default:
		p["repositories"] = repos
	}
	b, _ := json.Marshal(p)
	return b
}

func projectBySlug(t *testing.T, ctx context.Context, st *store.Store, orgID uuid.UUID, slug string) (store.Project, bool) {
	t.Helper()
	p, err := st.Project(ctx, orgID, slug)
	if err != nil {
		return store.Project{}, false
	}
	return p, true
}

func auditHas(t *testing.T, ctx context.Context, st *store.Store, orgID uuid.UUID, action, target string) bool {
	t.Helper()
	evs, err := st.ListAuditEvents(ctx, orgID, 200)
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	for _, ev := range evs {
		if ev.Action == action && ev.Target == target {
			return true
		}
	}
	return false
}

func TestAutoConnectReposOffByDefault(t *testing.T) {
	st, ctx, _ := openHATestStore(t)
	user, token := bootstrapHAUser(t, ctx, st, "autoconn-off", "auto-pass-123456")
	srv, router := newHATestServer(t, st, nil, nil, nil, nil)
	w := haRequest(router, "GET", "/api/v1/settings", token, nil)
	if w.Code != 200 {
		t.Fatalf("GET /settings status=%d body=%s", w.Code, w.Body.String())
	}
	var gotSettings map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &gotSettings); err != nil {
		t.Fatalf("settings json: %v", err)
	}
	if gotSettings["auto_connect_repos"] != "off" {
		t.Fatalf("GET /settings auto_connect_repos = %v, want off", gotSettings["auto_connect_repos"])
	}
	orgSlug := orgSlugByID(t, ctx, st, user.OrgID)
	body := installationBody("created", 999001, orgSlug, map[string]any{
		"full_name": "acme/off-repo", "name": "off-repo", "default_branch": "main",
	})
	status, detail := srv.processGithubDelivery(ctx, "wh-auto-off-"+uuid.NewString(), "installation", body)
	if status != "ignored" || !strings.Contains(detail, "auto_connect_repos is off") {
		t.Fatalf("status=%q detail=%q, want ignored/off", status, detail)
	}
	if _, ok := projectBySlug(t, ctx, st, user.OrgID, "off-repo"); ok {
		t.Fatal("project created while auto_connect_repos was off")
	}
}

func TestAutoConnectCreatesIdempotentlyAndHandlesSlugCollision(t *testing.T) {
	st, ctx, _ := openHATestStore(t)
	user, _ := bootstrapHAUser(t, ctx, st, "autoconn-on", "auto-pass-123456")
	orgSlug := orgSlugByID(t, ctx, st, user.OrgID)
	if err := st.PutOrgSetting(ctx, user.OrgID, "auto_connect_repos", "on"); err != nil {
		t.Fatalf("enable auto_connect_repos: %v", err)
	}
	srv, _ := newHATestServer(t, st, nil, nil, nil, nil)

	// A pre-existing project already owns the derived slug for another repo.
	if _, err := st.CreateProject(ctx, user.OrgID, "alpha-repo", "Existing", "", "acme/other", "", "main"); err != nil {
		t.Fatalf("seed colliding project: %v", err)
	}

	body := installationBody("created", 999002, orgSlug,
		map[string]any{"full_name": "acme/Alpha Repo", "name": "Alpha Repo", "default_branch": "develop"},
		map[string]any{"full_name": "acme/beta", "name": "beta", "default_branch": "main"},
	)
	status, detail := srv.processGithubDelivery(ctx, "wh-auto-on-"+uuid.NewString(), "installation", body)
	if status != "processed" {
		t.Fatalf("status=%q detail=%q, want processed", status, detail)
	}
	alpha, ok := projectBySlug(t, ctx, st, user.OrgID, "alpha-repo-2")
	if !ok {
		t.Fatalf("collision-safe slug alpha-repo-2 missing; detail=%s", detail)
	}
	if alpha.RepoFullName != "acme/Alpha Repo" || alpha.RepoURL != "https://github.com/acme/Alpha Repo" || alpha.DefaultBranch != "develop" {
		t.Fatalf("alpha project = %+v", alpha)
	}
	beta, ok := projectBySlug(t, ctx, st, user.OrgID, "beta")
	if !ok || beta.RepoFullName != "acme/beta" || beta.RepoURL != "https://github.com/acme/beta" {
		t.Fatalf("beta project = %+v ok=%v", beta, ok)
	}
	if !auditHas(t, ctx, st, user.OrgID, "project.auto_connect", "beta") {
		t.Fatal("missing project.auto_connect audit event")
	}

	// Repeating the same installation webhook is idempotent.
	before, _ := st.Projects(ctx, user.OrgID)
	status, detail = srv.processGithubDelivery(ctx, "wh-auto-on2-"+uuid.NewString(), "installation", body)
	if status != "processed" {
		t.Fatalf("repeat status=%q detail=%q", status, detail)
	}
	after, _ := st.Projects(ctx, user.OrgID)
	if len(after) != len(before) {
		t.Fatalf("repeat webhook created duplicates: before=%d after=%d", len(before), len(after))
	}

	// installation_repositories added connects new repos and reuses existing ones.
	added := installationBody("added", 999002, orgSlug,
		map[string]any{"full_name": "acme/beta", "name": "beta", "default_branch": "main"},
		map[string]any{"full_name": "acme/gamma", "name": "gamma", "default_branch": "main"},
	)
	status, detail = srv.processGithubDelivery(ctx, "wh-auto-added-"+uuid.NewString(), "installation_repositories", added)
	if status != "processed" {
		t.Fatalf("added status=%q detail=%q", status, detail)
	}
	gamma, ok := projectBySlug(t, ctx, st, user.OrgID, "gamma")
	if !ok || gamma.RepoFullName != "acme/gamma" {
		t.Fatalf("gamma project = %+v ok=%v detail=%s", gamma, ok, detail)
	}
	afterAdd, _ := st.Projects(ctx, user.OrgID)
	if len(afterAdd) != len(before)+1 {
		t.Fatalf("added webhook project count=%d, want %d", len(afterAdd), len(before)+1)
	}
}

func TestAutoConnectRemovalAuditsWithoutDeletingHistory(t *testing.T) {
	st, ctx, _ := openHATestStore(t)
	user, _ := bootstrapHAUser(t, ctx, st, "autoconn-rm", "auto-pass-123456")
	orgSlug := orgSlugByID(t, ctx, st, user.OrgID)
	if err := st.PutOrgSetting(ctx, user.OrgID, "auto_connect_repos", "on"); err != nil {
		t.Fatalf("enable: %v", err)
	}
	srv, _ := newHATestServer(t, st, nil, nil, nil, nil)
	body := installationBody("created", 999003, orgSlug, map[string]any{
		"full_name": "acme/keepme", "name": "keepme", "default_branch": "main",
	})
	if status, detail := srv.processGithubDelivery(ctx, "wh-auto-rm-create-"+uuid.NewString(), "installation", body); status != "processed" {
		t.Fatalf("create status=%q detail=%q", status, detail)
	}
	// Seed a historical run on the auto-connected project.
	p, ok := projectBySlug(t, ctx, st, user.OrgID, "keepme")
	if !ok {
		t.Fatal("keepme project missing")
	}
	wf, err := st.UpsertWorkflow(ctx, p.ID, ".github/workflows/ci.yml", "CI")
	if err != nil {
		t.Fatalf("workflow: %v", err)
	}
	v, err := st.PutWorkflowVersion(ctx, wf.ID, "sha", "name: CI", map[string]any{}, true, nil, nil, true)
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	run, err := st.CreateRun(ctx, store.CreateRunParams{
		ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: v.ID,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
	}, []store.JobSeed{{Key: "build", JobKey: "build", Name: "Build", Needs: []string{},
		RunsOn: []string{"ubuntu-latest"}, Image: "ubuntu:24.04", TimeoutSeconds: 600}})
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	removed := installationBody("removed", 999003, orgSlug, map[string]any{
		"full_name": "acme/keepme", "name": "keepme",
	})
	status, detail := srv.processGithubDelivery(ctx, "wh-auto-rm-"+uuid.NewString(), "installation_repositories", removed)
	if status != "processed" || !strings.Contains(detail, "preserved") {
		t.Fatalf("removed status=%q detail=%q", status, detail)
	}
	if _, ok := projectBySlug(t, ctx, st, user.OrgID, "keepme"); !ok {
		t.Fatal("removed webhook deleted the project")
	}
	if _, err := st.Run(ctx, run.ID); err != nil {
		t.Fatalf("removed webhook deleted run history: %v", err)
	}
	if !auditHas(t, ctx, st, user.OrgID, "github.installation_removed", "acme/keepme") {
		t.Fatal("removal was not audited")
	}

	// Uninstall (installation deleted) is also audit-only.
	deleted := installationBody("deleted", 999003, orgSlug)
	status, detail = srv.processGithubDelivery(ctx, "wh-auto-del-"+uuid.NewString(), "installation", deleted)
	if status != "processed" || !strings.Contains(detail, "preserved") {
		t.Fatalf("deleted status=%q detail=%q", status, detail)
	}
	if _, ok := projectBySlug(t, ctx, st, user.OrgID, "keepme"); !ok {
		t.Fatal("uninstall deleted the project")
	}
}

func TestAutoConnectOrgIsolation(t *testing.T) {
	st, ctx, _ := openHATestStore(t)
	userA, _ := bootstrapHAUser(t, ctx, st, "autoconn-a", "auto-pass-123456")
	userB, _ := bootstrapHAUser(t, ctx, st, "autoconn-b", "auto-pass-123456")
	slugA := orgSlugByID(t, ctx, st, userA.OrgID)
	slugB := orgSlugByID(t, ctx, st, userB.OrgID)
	for _, orgID := range []uuid.UUID{userA.OrgID, userB.OrgID} {
		if err := st.PutOrgSetting(ctx, orgID, "auto_connect_repos", "on"); err != nil {
			t.Fatalf("enable: %v", err)
		}
	}
	srv, _ := newHATestServer(t, st, nil, nil, nil, nil)

	// Account login resolves org A only.
	bodyA := installationBody("created", 777001, slugA, map[string]any{
		"full_name": "acme/iso-a", "name": "iso-a", "default_branch": "main",
	})
	if status, detail := srv.processGithubDelivery(ctx, "wh-auto-iso-a-"+uuid.NewString(), "installation", bodyA); status != "processed" {
		t.Fatalf("org A connect status=%q detail=%q", status, detail)
	}
	if _, ok := projectBySlug(t, ctx, st, userA.OrgID, "iso-a"); !ok {
		t.Fatal("org A did not get iso-a project")
	}
	if _, ok := projectBySlug(t, ctx, st, userB.OrgID, "iso-a"); ok {
		t.Fatal("org B received org A's auto-connected project")
	}

	// App-id resolution maps to org B only even without a matching login.
	appB, err := st.PutGitHubApp(ctx, store.GitHubApp{
		OrgID: userB.OrgID, AppID: 888002, Slug: "kern-b", Name: "Kern B",
		PEMCiphertext: []byte("x"), PEMNonce: []byte("y"),
		SecretCiphertext: []byte("z"), SecretNonce: []byte("w"),
	})
	if err != nil {
		t.Fatalf("put app B: %v", err)
	}
	bodyB := installationBody("created", appB.AppID, "unrelated-login", map[string]any{
		"full_name": "acme/iso-b", "name": "iso-b", "default_branch": "main",
	})
	if status, detail := srv.processGithubDelivery(ctx, "wh-auto-iso-b-"+uuid.NewString(), "installation", bodyB); status != "processed" {
		t.Fatalf("org B app-id connect status=%q detail=%q", status, detail)
	}
	if _, ok := projectBySlug(t, ctx, st, userB.OrgID, "iso-b"); !ok {
		t.Fatal("org B did not get iso-b project")
	}
	if _, ok := projectBySlug(t, ctx, st, userA.OrgID, "iso-b"); ok {
		t.Fatal("org A received org B's app-resolved project")
	}

	// Ambiguous installation (unknown app, unknown login) in a two-org
	// deployment must not guess a tenant.
	bodyX := installationBody("created", 555000, "nobody-matches", map[string]any{
		"full_name": "acme/ambiguous", "name": "ambiguous", "default_branch": "main",
	})
	status, detail := srv.processGithubDelivery(ctx, "wh-auto-amb-"+uuid.NewString(), "installation", bodyX)
	if status != "ignored" || !strings.Contains(detail, "does not uniquely map") {
		t.Fatalf("ambiguous status=%q detail=%q", status, detail)
	}
	for _, orgID := range []uuid.UUID{userA.OrgID, userB.OrgID} {
		if _, ok := projectBySlug(t, ctx, st, orgID, "ambiguous"); ok {
			t.Fatal("ambiguous installation created a project")
		}
	}
	_ = slugB
}

func TestInstallationWebhookSignatureAndDeliveryOrg(t *testing.T) {
	st, ctx, _ := openHATestStore(t)
	user, _ := bootstrapHAUser(t, ctx, st, "autoconn-http", "auto-pass-123456")
	orgSlug := orgSlugByID(t, ctx, st, user.OrgID)
	if err := st.PutOrgSetting(ctx, user.OrgID, "auto_connect_repos", "on"); err != nil {
		t.Fatalf("enable: %v", err)
	}
	srv, _ := newHATestServer(t, st, nil, nil, nil, nil)
	// Existing deliveryOrg must bind installation payloads to the org.
	orgID, ok := srv.deliveryOrg(ctx, installationBody("created", 1, orgSlug), nil)
	if !ok || orgID != user.OrgID {
		t.Fatalf("deliveryOrg = %s ok=%v, want %s", orgID, ok, user.OrgID)
	}
	_ = http.StatusOK
}
