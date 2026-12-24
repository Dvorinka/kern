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
	"github.com/dvorinka/kern/internal/orchestrator"
	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/workflows"
)

type deploymentTestAPI struct {
	st     *store.Store
	srv    *Server
	router *gin.Engine
	ctx    context.Context
	owner  store.User
	write  string
	read   string
}

func newDeploymentTestAPI(t *testing.T) deploymentTestAPI {
	t.Helper()
	st, owner, ctx := openWebhookTestStore(t)
	if err := st.Migrate(ctx, os.Getenv("KERN_TEST_DATABASE_URL")); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	gin.SetMode(gin.TestMode)
	srv := &Server{
		Cfg: &config.Config{
			Env:            "development",
			AllowedOrigins: []string{"http://localhost:5173"},
			SessionSecret:  "test-session-secret-0123456789abcdef",
		},
		Store: st,
		Orch:  orchestrator.New(st, zap.NewNop(), workflows.Compiler{}),
		Log:   zap.NewNop(),
	}
	write := issueDeploymentToken(t, ctx, st, owner.ID, []string{"read", "write"})
	read := issueDeploymentToken(t, ctx, st, owner.ID, []string{"read"})
	return deploymentTestAPI{
		st: st, srv: srv, router: srv.buildRouter(), ctx: ctx, owner: owner,
		write: write, read: read,
	}
}

func issueDeploymentToken(t *testing.T, ctx context.Context, st *store.Store, userID uuid.UUID, scopes []string) string {
	t.Helper()
	tok, hash, err := auth.NewToken(auth.APIPrefix)
	if err != nil {
		t.Fatalf("new token: %v", err)
	}
	if _, err := st.CreateAPIToken(ctx, userID, "deploy-test", auth.TokenPrefix(tok), hash, scopes, nil, nil, nil, 0); err != nil {
		t.Fatalf("create api token: %v", err)
	}
	return tok
}

func doDeploymentJSON(t *testing.T, router *gin.Engine, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func seedDeploymentRecord(t *testing.T, ctx context.Context, st *store.Store, orgID uuid.UUID, p store.Project, wf store.Workflow, ver store.WorkflowVersion, envName, ref, sha, status string, at time.Time) store.Deployment {
	t.Helper()
	run, err := st.CreateRun(ctx, store.CreateRunParams{
		ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: ver.ID,
		Event: "push", Ref: ref, SHA: sha, TrustLevel: "trusted",
	}, []store.JobSeed{{
		Key: "deploy", JobKey: "deploy", Name: "deploy",
		Needs: []string{}, RunsOn: []string{"ubuntu-latest"},
		Image: "ubuntu:24.04", TimeoutSeconds: 3600, Environment: envName,
	}})
	if err != nil {
		t.Fatalf("create seed run: %v", err)
	}
	jobs, err := st.JobsForRun(ctx, run.ID)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("seed jobs: %v n=%d", err, len(jobs))
	}
	env, err := st.EnsureEnvironment(ctx, p.ID, envName)
	if err != nil {
		t.Fatalf("ensure env: %v", err)
	}
	dep, err := st.CreateDeployment(ctx, p.ID, env.ID, run.ID, jobs[0].ID, ref, sha, "", nil)
	if err != nil {
		t.Fatalf("create deployment: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `
		UPDATE deployments
		SET status = $2, created_at = $3,
		    completed_at = CASE WHEN $2 = 'success' THEN $3::timestamptz ELSE NULL END
		WHERE id = $1`, dep.ID, status, at); err != nil {
		t.Fatalf("set deployment state: %v", err)
	}
	out, err := st.DeploymentInOrg(ctx, orgID, dep.ID)
	if err != nil {
		t.Fatalf("reload deployment: %v", err)
	}
	return out
}

func deploymentWorkflow(t *testing.T, ctx context.Context, st *store.Store, projectID uuid.UUID, path, jobs string) (store.Workflow, store.WorkflowVersion) {
	t.Helper()
	return putWebhookWorkflow(t, ctx, st, projectID, path, `name: Deploy
on: push
jobs:
`+jobs)
}

func advanceDeploymentRun(t *testing.T, ctx context.Context, s *Server, runID uuid.UUID) {
	t.Helper()
	if _, err := s.Store.PromoteQueuedRuns(ctx); err != nil {
		t.Fatalf("promote queued runs: %v", err)
	}
	if err := s.Orch.AdvanceRun(ctx, runID); err != nil {
		t.Fatalf("advance run: %v", err)
	}
	if err := s.Orch.AdvanceRun(ctx, runID); err != nil {
		t.Fatalf("advance run (second): %v", err)
	}
}

func jobForEnvironment(t *testing.T, ctx context.Context, st *store.Store, runID uuid.UUID, envName string) store.Job {
	t.Helper()
	jobs, err := st.JobsForRun(ctx, runID)
	if err != nil {
		t.Fatalf("jobs for run: %v", err)
	}
	for _, j := range jobs {
		if j.Environment == envName {
			return j
		}
	}
	t.Fatalf("no job for environment %q in run %s (jobs: %+v)", envName, runID, jobs)
	return store.Job{}
}

func decodeRun(t *testing.T, w *httptest.ResponseRecorder) store.Run {
	t.Helper()
	var out struct {
		Run store.Run `json:"run"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode run response %q: %v", w.Body.String(), err)
	}
	if out.Run.ID == uuid.Nil {
		t.Fatalf("response missing run: %s", w.Body.String())
	}
	return out.Run
}

func TestDeploymentRollbackTargetsLastGreenAndRespectsProtection(t *testing.T) {
	api := newDeploymentTestAPI(t)
	ctx := api.ctx
	suffix := uuid.NewString()[:8]
	p, err := api.st.CreateProject(ctx, api.owner.OrgID, "roll-"+suffix, "Rollback", "", "acme/roll-"+suffix, "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, ver := deploymentWorkflow(t, ctx, api.st, p.ID, ".github/workflows/deploy.yml", `  deploy:
    runs-on: ubuntu-latest
    environment: prod
    steps:
      - run: echo deploy
`)
	if _, err := api.st.PutEnvironment(ctx, p.ID, "prod", store.EnvironmentInput{
		Protected: true, RequiredApprovals: 1, BranchPolicy: "all",
	}); err != nil {
		t.Fatalf("protect env: %v", err)
	}
	now := time.Now()
	green := seedDeploymentRecord(t, ctx, api.st, api.owner.OrgID, p, wf, ver, "prod", "refs/heads/main", "sha-green", "success", now.Add(-3*time.Hour))
	_ = seedDeploymentRecord(t, ctx, api.st, api.owner.OrgID, p, wf, ver, "prod", "refs/heads/main", "sha-failed", "failure", now.Add(-2*time.Hour))
	current := seedDeploymentRecord(t, ctx, api.st, api.owner.OrgID, p, wf, ver, "prod", "refs/heads/main", "sha-current", "success", now.Add(-time.Hour))

	// Read-only token is refused; unauthenticated is refused.
	ro := doDeploymentJSON(t, api.router, http.MethodPost, "/api/v1/deployments/"+current.ID.String()+"/rollback", api.read, map[string]any{})
	if ro.Code != http.StatusForbidden || !strings.Contains(ro.Body.String(), "insufficient_scope") {
		t.Fatalf("read token rollback = %d %s, want 403 insufficient_scope", ro.Code, ro.Body.String())
	}
	unauth := doDeploymentJSON(t, api.router, http.MethodPost, "/api/v1/deployments/"+current.ID.String()+"/rollback", "", map[string]any{})
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated rollback = %d, want 401", unauth.Code)
	}

	w := doDeploymentJSON(t, api.router, http.MethodPost, "/api/v1/deployments/"+current.ID.String()+"/rollback", api.write, map[string]any{
		"health_url": "https://status.example/health",
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("rollback = %d %s", w.Code, w.Body.String())
	}
	run := decodeRun(t, w)
	if run.SHA != green.SHA || run.Ref != green.Ref {
		t.Fatalf("rollback run sha/ref = %s/%s, want %s/%s", run.SHA, run.Ref, green.SHA, green.Ref)
	}
	var src map[string]any
	if err := json.Unmarshal(run.Source, &src); err != nil {
		t.Fatalf("run source: %v", err)
	}
	if src["rollback_of"] != current.ID.String() || src["deployment_target_env"] != "prod" {
		t.Fatalf("rollback source = %v", src)
	}
	// The replaced successful deployment is retired.
	retired, err := api.st.DeploymentInOrg(ctx, api.owner.OrgID, current.ID)
	if err != nil || retired.Status != "rolled_back" {
		t.Fatalf("current deployment after rollback = %+v err=%v, want rolled_back", retired, err)
	}

	// New deployment is gated by the protected environment's approval rule.
	advanceDeploymentRun(t, ctx, api.srv, run.ID)
	job := jobForEnvironment(t, ctx, api.st, run.ID, "prod")
	if job.Status != "waiting_approval" {
		t.Fatalf("rollback job status = %q, want waiting_approval", job.Status)
	}
	dep, err := api.st.DeploymentForJob(ctx, job.ID)
	if err != nil {
		t.Fatalf("deployment for rollback job: %v", err)
	}
	if dep.Status != "queued" || dep.RollbackOf == nil || *dep.RollbackOf != current.ID {
		t.Fatalf("rollback deployment = %+v, want queued rollback_of=%s", dep, current.ID)
	}
	if dep.HealthURL != "https://status.example/health" || dep.SHA != green.SHA {
		t.Fatalf("rollback deployment health/sha = %q/%q", dep.HealthURL, dep.SHA)
	}
	if dep.PreviousDeploymentID == nil || *dep.PreviousDeploymentID != current.ID {
		t.Fatalf("previous_deployment_id = %v, want %s", dep.PreviousDeploymentID, current.ID)
	}

	// Audit row records the rollback.
	var auditTarget string
	var metaRaw []byte
	if err := api.st.Pool().QueryRow(ctx, `
		SELECT target, metadata FROM audit_events
		WHERE org_id = $1 AND action = 'deployment.rollback' AND metadata->>'run_id' = $2
		ORDER BY created_at DESC LIMIT 1`, api.owner.OrgID, run.ID.String()).Scan(&auditTarget, &metaRaw); err != nil {
		t.Fatalf("rollback audit: %v", err)
	}
	if auditTarget != p.Slug+"/prod" {
		t.Fatalf("audit target = %q", auditTarget)
	}
	var meta map[string]any
	_ = json.Unmarshal(metaRaw, &meta)
	if meta["target_deployment_id"] != green.ID.String() || meta["deployment_id"] != current.ID.String() {
		t.Fatalf("audit metadata = %v", meta)
	}

	// Foreign org cannot see or roll back the deployment.
	otherSuffix := uuid.NewString()[:8]
	foreign, err := api.st.Bootstrap(ctx, "roll-other-"+otherSuffix, "Other", "roll-other-"+otherSuffix+"@kern.local", "Other", "x")
	if err != nil {
		t.Fatalf("foreign bootstrap: %v", err)
	}
	foreignTok := issueDeploymentToken(t, ctx, api.st, foreign.ID, []string{"read", "write", "admin"})
	fw := doDeploymentJSON(t, api.router, http.MethodPost, "/api/v1/deployments/"+current.ID.String()+"/rollback", foreignTok, map[string]any{})
	if fw.Code != http.StatusNotFound {
		t.Fatalf("foreign org rollback = %d %s, want 404", fw.Code, fw.Body.String())
	}
}

func TestDeploymentRollbackRespectsBranchPolicy(t *testing.T) {
	api := newDeploymentTestAPI(t)
	ctx := api.ctx
	suffix := uuid.NewString()[:8]
	p, err := api.st.CreateProject(ctx, api.owner.OrgID, "roll-branch-"+suffix, "Rollback Branch", "", "acme/roll-branch-"+suffix, "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, ver := deploymentWorkflow(t, ctx, api.st, p.ID, ".github/workflows/deploy.yml", `  deploy:
    runs-on: ubuntu-latest
    environment: locked
    steps:
      - run: echo deploy
`)
	if _, err := api.st.PutEnvironment(ctx, p.ID, "locked", store.EnvironmentInput{
		Protected: true, RequiredApprovals: 1, BranchPolicy: "selected", BranchPatterns: []string{"main"},
	}); err != nil {
		t.Fatalf("protect env: %v", err)
	}
	now := time.Now()
	// Last green was on a branch not allowed to deploy to locked.
	_ = seedDeploymentRecord(t, ctx, api.st, api.owner.OrgID, p, wf, ver, "locked", "refs/heads/feature/x", "sha-feature", "success", now.Add(-2*time.Hour))
	current := seedDeploymentRecord(t, ctx, api.st, api.owner.OrgID, p, wf, ver, "locked", "refs/heads/main", "sha-main", "failure", now.Add(-time.Hour))

	w := doDeploymentJSON(t, api.router, http.MethodPost, "/api/v1/deployments/"+current.ID.String()+"/rollback", api.write, map[string]any{})
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "branch_not_allowed") {
		t.Fatalf("branch-policy rollback = %d %s, want 422 branch_not_allowed", w.Code, w.Body.String())
	}
}

func TestDeploymentRollbackNoGreen(t *testing.T) {
	api := newDeploymentTestAPI(t)
	ctx := api.ctx
	suffix := uuid.NewString()[:8]
	p, err := api.st.CreateProject(ctx, api.owner.OrgID, "roll-none-"+suffix, "Rollback None", "", "acme/roll-none-"+suffix, "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, ver := deploymentWorkflow(t, ctx, api.st, p.ID, ".github/workflows/deploy.yml", `  deploy:
    runs-on: ubuntu-latest
    environment: staging
    steps:
      - run: echo deploy
`)
	current := seedDeploymentRecord(t, ctx, api.st, api.owner.OrgID, p, wf, ver, "staging", "refs/heads/main", "sha-first", "failure", time.Now())
	w := doDeploymentJSON(t, api.router, http.MethodPost, "/api/v1/deployments/"+current.ID.String()+"/rollback", api.write, map[string]any{})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "no_green_deployment") {
		t.Fatalf("no-green rollback = %d %s, want 409 no_green_deployment", w.Code, w.Body.String())
	}
}

func TestDeploymentPromotionRespectsApprovalsAndAudits(t *testing.T) {
	api := newDeploymentTestAPI(t)
	ctx := api.ctx
	suffix := uuid.NewString()[:8]
	p, err := api.st.CreateProject(ctx, api.owner.OrgID, "promo-"+suffix, "Promotion", "", "acme/promo-"+suffix, "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, ver := deploymentWorkflow(t, ctx, api.st, p.ID, ".github/workflows/deploy.yml", `  stage:
    runs-on: ubuntu-latest
    environment: staging
    steps:
      - run: echo stage
  deploy:
    runs-on: ubuntu-latest
    environment: prod
    steps:
      - run: echo prod
`)
	if _, err := api.st.PutEnvironment(ctx, p.ID, "prod", store.EnvironmentInput{
		Protected: true, RequiredApprovals: 1, BranchPolicy: "all",
	}); err != nil {
		t.Fatalf("protect prod: %v", err)
	}
	now := time.Now()
	older := seedDeploymentRecord(t, ctx, api.st, api.owner.OrgID, p, wf, ver, "staging", "refs/heads/main", "sha-old", "success", now.Add(-3*time.Hour))
	latest := seedDeploymentRecord(t, ctx, api.st, api.owner.OrgID, p, wf, ver, "staging", "refs/heads/main", "sha-new", "success", now.Add(-time.Hour))

	// SHA selection chooses the older green deployment; sha mismatch rejects.
	mismatch := doDeploymentJSON(t, api.router, http.MethodPost, "/api/v1/projects/"+p.Slug+"/environments/prod/promote", api.write, map[string]any{
		"from_env": "staging", "run_id": latest.RunID.String(), "sha": older.SHA,
	})
	if mismatch.Code != http.StatusConflict || !strings.Contains(mismatch.Body.String(), "source_sha_mismatch") {
		t.Fatalf("sha mismatch promote = %d %s, want 409 source_sha_mismatch", mismatch.Code, mismatch.Body.String())
	}
	// SSRF guard applies to promotion health URLs too.
	badHealth := doDeploymentJSON(t, api.router, http.MethodPost, "/api/v1/projects/"+p.Slug+"/environments/prod/promote", api.write, map[string]any{
		"from_env": "staging", "health_url": "http://169.254.169.254/latest/meta-data",
	})
	if badHealth.Code != http.StatusBadRequest || !strings.Contains(badHealth.Body.String(), "invalid_health_url") {
		t.Fatalf("private health promote = %d %s, want 400 invalid_health_url", badHealth.Code, badHealth.Body.String())
	}

	w := doDeploymentJSON(t, api.router, http.MethodPost, "/api/v1/projects/"+p.Slug+"/environments/prod/promote", api.write, map[string]any{
		"from_env": "staging", "sha": older.SHA,
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("promote = %d %s", w.Code, w.Body.String())
	}
	run := decodeRun(t, w)
	if run.SHA != older.SHA || run.Ref != older.Ref {
		t.Fatalf("promotion run sha/ref = %s/%s, want %s/%s", run.SHA, run.Ref, older.SHA, older.Ref)
	}
	var src map[string]any
	if err := json.Unmarshal(run.Source, &src); err != nil {
		t.Fatalf("promotion source: %v", err)
	}
	if src["promoted_from_env"] != "staging" || src["deployment_target_env"] != "prod" {
		t.Fatalf("promotion source = %v", src)
	}

	advanceDeploymentRun(t, ctx, api.srv, run.ID)
	job := jobForEnvironment(t, ctx, api.st, run.ID, "prod")
	if job.Status != "waiting_approval" {
		t.Fatalf("promotion prod job = %q, want waiting_approval", job.Status)
	}
	dep, err := api.st.DeploymentForJob(ctx, job.ID)
	if err != nil {
		t.Fatalf("promotion deployment: %v", err)
	}
	if dep.Status != "queued" || dep.PromotedFromEnv != "staging" || dep.SHA != older.SHA {
		t.Fatalf("promotion deployment = %+v, want queued promoted_from_env=staging sha=%s", dep, older.SHA)
	}

	// Latest green is selected when no sha/run id is given.
	w2 := doDeploymentJSON(t, api.router, http.MethodPost, "/api/v1/projects/"+p.Slug+"/environments/prod/promote", api.write, map[string]any{
		"from_env": "staging",
	})
	if w2.Code != http.StatusCreated {
		t.Fatalf("promote latest = %d %s", w2.Code, w2.Body.String())
	}
	if run2 := decodeRun(t, w2); run2.SHA != latest.SHA {
		t.Fatalf("promote latest sha = %s, want %s", run2.SHA, latest.SHA)
	}

	// Run-id selection rejects a non-green source deployment.
	_ = seedDeploymentRecord(t, ctx, api.st, api.owner.OrgID, p, wf, ver, "staging", "refs/heads/main", "sha-bad", "failure", now.Add(-30*time.Minute))
	var failedRunID uuid.UUID
	if err := api.st.Pool().QueryRow(ctx, `
		SELECT run_id FROM deployments
		WHERE project_id = $1 AND sha = 'sha-bad' ORDER BY created_at DESC LIMIT 1`, p.ID).Scan(&failedRunID); err != nil {
		t.Fatalf("failed run id: %v", err)
	}
	ng := doDeploymentJSON(t, api.router, http.MethodPost, "/api/v1/projects/"+p.Slug+"/environments/prod/promote", api.write, map[string]any{
		"from_env": "staging", "run_id": failedRunID.String(),
	})
	if ng.Code != http.StatusConflict || !strings.Contains(ng.Body.String(), "source_not_green") {
		t.Fatalf("non-green promote = %d %s, want 409 source_not_green", ng.Code, ng.Body.String())
	}

	// Audit records both promotions.
	var promotions int
	if err := api.st.Pool().QueryRow(ctx, `
		SELECT count(*) FROM audit_events
		WHERE org_id = $1 AND action = 'deployment.promote' AND target = $2`,
		api.owner.OrgID, p.Slug+"/prod").Scan(&promotions); err != nil {
		t.Fatalf("promotion audit count: %v", err)
	}
	if promotions < 2 {
		t.Fatalf("promotion audit rows = %d, want >= 2", promotions)
	}

	// Read-only token and foreign org are refused.
	ro := doDeploymentJSON(t, api.router, http.MethodPost, "/api/v1/projects/"+p.Slug+"/environments/prod/promote", api.read, map[string]any{"from_env": "staging"})
	if ro.Code != http.StatusForbidden {
		t.Fatalf("read token promote = %d %s, want 403", ro.Code, ro.Body.String())
	}
	foreignSuffix := uuid.NewString()[:8]
	foreign, err := api.st.Bootstrap(ctx, "promo-other-"+foreignSuffix, "Other", "promo-other-"+foreignSuffix+"@kern.local", "Other", "x")
	if err != nil {
		t.Fatalf("foreign bootstrap: %v", err)
	}
	foreignTok := issueDeploymentToken(t, ctx, api.st, foreign.ID, []string{"write"})
	fw := doDeploymentJSON(t, api.router, http.MethodPost, "/api/v1/projects/"+p.Slug+"/environments/prod/promote", foreignTok, map[string]any{"from_env": "staging"})
	if fw.Code != http.StatusNotFound {
		t.Fatalf("foreign project promote = %d %s, want 404", fw.Code, fw.Body.String())
	}
}

func TestDeploymentPromoteBranchPolicyAndValidation(t *testing.T) {
	api := newDeploymentTestAPI(t)
	ctx := api.ctx
	suffix := uuid.NewString()[:8]
	p, err := api.st.CreateProject(ctx, api.owner.OrgID, "promo-branch-"+suffix, "Promotion Branch", "", "acme/promo-branch-"+suffix, "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, ver := deploymentWorkflow(t, ctx, api.st, p.ID, ".github/workflows/deploy.yml", `  deploy:
    runs-on: ubuntu-latest
    environment: prod
    steps:
      - run: echo prod
`)
	if _, err := api.st.PutEnvironment(ctx, p.ID, "prod", store.EnvironmentInput{
		Protected: true, RequiredApprovals: 1, BranchPolicy: "selected", BranchPatterns: []string{"main"},
	}); err != nil {
		t.Fatalf("protect prod: %v", err)
	}
	_ = seedDeploymentRecord(t, ctx, api.st, api.owner.OrgID, p, wf, ver, "staging", "refs/heads/feature/x", "sha-feature", "success", time.Now())

	cases := []struct {
		name string
		path string
		body map[string]any
		code int
		want string
	}{
		{"missing from_env", "/api/v1/projects/" + p.Slug + "/environments/prod/promote", map[string]any{}, http.StatusBadRequest, "invalid_from_env"},
		{"same env", "/api/v1/projects/" + p.Slug + "/environments/prod/promote", map[string]any{"from_env": "prod"}, http.StatusBadRequest, "same_environment"},
		{"unknown target", "/api/v1/projects/" + p.Slug + "/environments/missing/promote", map[string]any{"from_env": "staging"}, http.StatusNotFound, "not_found"},
		{"unknown source", "/api/v1/projects/" + p.Slug + "/environments/prod/promote", map[string]any{"from_env": "missing"}, http.StatusNotFound, "not_found"},
		{"branch policy", "/api/v1/projects/" + p.Slug + "/environments/prod/promote", map[string]any{"from_env": "staging"}, http.StatusUnprocessableEntity, "branch_not_allowed"},
	}
	for _, tc := range cases {
		w := doDeploymentJSON(t, api.router, http.MethodPost, tc.path, api.write, tc.body)
		if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%s: status=%d body=%s, want %d %s", tc.name, w.Code, w.Body.String(), tc.code, tc.want)
		}
	}
}
