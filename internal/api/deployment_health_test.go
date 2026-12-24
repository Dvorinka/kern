package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/store"
)

func TestValidateDeploymentHealthURL(t *testing.T) {
	valid := []string{
		"",
		"https://status.example/health",
		"http://status.example:8080/readyz",
	}
	for _, raw := range valid {
		if _, err := validateDeploymentHealthURL(raw, false); err != nil {
			t.Errorf("valid URL %q rejected: %v", raw, err)
		}
	}
	blocked := []string{
		"ftp://status.example/health",
		"https://user:pass@status.example/health",
		"http://localhost:8080/health",
		"http://foo.localhost/health",
		"http://127.0.0.1/health",
		"http://169.254.169.254/latest/meta-data",
		"http://[::1]/health",
		"http://[fd00::1]/health",
		"http://metadata.google.internal/computeMetadata/v1/",
		"http://metadata/",
	}
	for _, raw := range blocked {
		if got, err := validateDeploymentHealthURL(raw, false); err == nil {
			t.Errorf("unsafe URL %q accepted as %q without allowPrivate", raw, got)
		}
	}
	// allowPrivate opts into private targets but still rejects scheme/credential abuse.
	if _, err := validateDeploymentHealthURL("http://127.0.0.1:8080/health", true); err != nil {
		t.Errorf("allowPrivate rejected loopback: %v", err)
	}
	if _, err := validateDeploymentHealthURL("https://user:pass@127.0.0.1/health", true); err == nil {
		t.Error("allowPrivate accepted credentials in URL")
	}
	if _, err := validateDeploymentHealthURL(strings.Repeat("a", 2050), true); err == nil {
		t.Error("oversized health_url accepted")
	}
	if _, _, _, err := normalizeDeploymentHealth("https://status.example", -1, 200, false); err == nil {
		t.Error("negative timeout accepted")
	}
	u, timeout, expected, err := normalizeDeploymentHealth("https://status.example", 0, 0, false)
	if err != nil || u == "" || timeout != defaultDeploymentHealthTimeoutSeconds || expected != http.StatusOK {
		t.Fatalf("defaults = %q %d %d err=%v", u, timeout, expected, err)
	}
	if _, _, _, err := normalizeDeploymentHealth("https://status.example", 1, 99, false); err == nil {
		t.Error("invalid expected status accepted")
	}
}

func TestCheckDeploymentHealthSSRFAndAllowPrivate(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ctx := context.Background()
	healthy, status, detail := CheckDeploymentHealth(ctx, srv.URL, 2*time.Second, http.StatusOK, false)
	if healthy || status != "unhealthy" || hits.Load() != 0 {
		t.Fatalf("loopback check without allowPrivate = %t %q %q hits=%d, want blocked", healthy, status, detail, hits.Load())
	}
	healthy, status, detail = CheckDeploymentHealth(ctx, srv.URL, 2*time.Second, http.StatusOK, true)
	if !healthy || status != "healthy" || hits.Load() != 1 {
		t.Fatalf("loopback check with allowPrivate = %t %q %q hits=%d", healthy, status, detail, hits.Load())
	}
	healthy, status, _ = CheckDeploymentHealth(ctx, srv.URL, 2*time.Second, http.StatusNoContent, true)
	if healthy || status != "unhealthy" {
		t.Fatalf("status mismatch check = %t %q, want unhealthy", healthy, status)
	}
}

func TestDeploymentHealthSchedulingPersistsSuccessAndSkipsFailure(t *testing.T) {
	api := newDeploymentTestAPI(t)
	api.srv.Cfg.DeployAllowPrivate = true
	ctx := api.ctx
	suffix := uuid.NewString()[:8]
	p, err := api.st.CreateProject(ctx, api.owner.OrgID, "health-"+suffix, "Health", "", "acme/health-"+suffix, "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, ver := deploymentWorkflow(t, ctx, api.st, p.ID, ".github/workflows/deploy.yml", `  deploy:
    runs-on: ubuntu-latest
    environment: prod
    steps:
      - run: echo deploy
`)
	var hits atomic.Int32
	var statusCode atomic.Int32
	statusCode.Store(http.StatusOK)
	healthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(int(statusCode.Load()))
	}))
	defer healthSrv.Close()

	makeDeployment := func(sha, envName, depStatus string, opts store.DeploymentOptions) (store.Deployment, store.Job) {
		t.Helper()
		run, err := api.st.CreateRun(ctx, store.CreateRunParams{
			ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: ver.ID,
			Event: "push", Ref: "refs/heads/main", SHA: sha, TrustLevel: "trusted",
		}, []store.JobSeed{{
			Key: "deploy", JobKey: "deploy", Name: "deploy",
			Needs: []string{}, RunsOn: []string{"ubuntu-latest"},
			Image: "ubuntu:24.04", TimeoutSeconds: 3600, Environment: envName,
		}})
		if err != nil {
			t.Fatalf("create run: %v", err)
		}
		jobs, err := api.st.JobsForRun(ctx, run.ID)
		if err != nil || len(jobs) != 1 {
			t.Fatalf("jobs: %v n=%d", err, len(jobs))
		}
		env, err := api.st.EnsureEnvironment(ctx, p.ID, envName)
		if err != nil {
			t.Fatalf("env: %v", err)
		}
		dep, err := api.st.CreateDeploymentWithMeta(ctx, p.ID, env.ID, run.ID, jobs[0].ID,
			"refs/heads/main", sha, "", nil, opts)
		if err != nil {
			t.Fatalf("deployment: %v", err)
		}
		if _, err := api.st.Pool().Exec(ctx,
			`UPDATE deployments SET status = $2, completed_at = now() WHERE id = $1`, dep.ID, depStatus); err != nil {
			t.Fatalf("set deployment status: %v", err)
		}
		return dep, jobs[0]
	}

	greenDep, greenJob := makeDeployment("sha-health", "prod", "success", store.DeploymentOptions{
		HealthURL: healthSrv.URL, HealthTimeoutSeconds: 2, HealthExpectedStatus: http.StatusOK,
	})
	api.srv.scheduleDeploymentHealthCheck(ctx, greenJob.ID)
	deadline := time.Now().Add(4 * time.Second)
	var loaded store.Deployment
	for time.Now().Before(deadline) {
		loaded, err = api.st.DeploymentForJob(ctx, greenJob.ID)
		if err == nil && loaded.HealthStatus == "healthy" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if loaded.HealthStatus != "healthy" || loaded.HealthCheckedAt == nil || loaded.HealthDetail != "HTTP 200" {
		t.Fatalf("health result = %+v, want healthy HTTP 200 (hits=%d)", loaded, hits.Load())
	}
	if loaded.ID != greenDep.ID || loaded.HealthURL != healthSrv.URL || loaded.HealthTimeoutSeconds != 2 {
		t.Fatalf("health deployment fields = %+v", loaded)
	}
	// Re-running the check is idempotent: terminal health is not re-dialed.
	before := hits.Load()
	api.srv.checkDeploymentHealthForJob(ctx, greenJob.ID)
	if hits.Load() != before {
		t.Fatalf("second health check dialed again: hits %d -> %d", before, hits.Load())
	}

	// Unhealthy status is also persisted (expected status mismatch).
	statusCode.Store(http.StatusServiceUnavailable)
	unhDep, unhJob := makeDeployment("sha-unhealthy", "staging", "success", store.DeploymentOptions{
		HealthURL: healthSrv.URL, HealthTimeoutSeconds: 2, HealthExpectedStatus: http.StatusOK,
	})
	api.srv.checkDeploymentHealthForJob(ctx, unhJob.ID)
	loadedUnh, err := api.st.DeploymentForJob(ctx, unhJob.ID)
	if err != nil || loadedUnh.ID != unhDep.ID || loadedUnh.HealthStatus != "unhealthy" ||
		!strings.Contains(loadedUnh.HealthDetail, "expected HTTP 200") {
		t.Fatalf("unhealthy result = %+v err=%v", loadedUnh, err)
	}

	// Failed deployment jobs are never health-checked.
	beforeFail := hits.Load()
	_, failJob := makeDeployment("sha-fail", "staging", "failure", store.DeploymentOptions{
		HealthURL: healthSrv.URL, HealthTimeoutSeconds: 2, HealthExpectedStatus: http.StatusOK,
	})
	api.srv.checkDeploymentHealthForJob(ctx, failJob.ID)
	failed, err := api.st.DeploymentForJob(ctx, failJob.ID)
	if err != nil || failed.HealthStatus != "" || hits.Load() != beforeFail {
		t.Fatalf("failed deployment health = %+v hits=%d, want unchecked", failed, hits.Load())
	}

	// No health_url means no check even on success.
	_, noURLJob := makeDeployment("sha-nourl", "staging", "success", store.DeploymentOptions{})
	api.srv.checkDeploymentHealthForJob(ctx, noURLJob.ID)
	noURL, err := api.st.DeploymentForJob(ctx, noURLJob.ID)
	if err != nil || noURL.HealthStatus != "" || hits.Load() != beforeFail {
		t.Fatalf("no-url deployment health = %+v hits=%d", noURL, hits.Load())
	}
	if ok, err := api.st.BeginDeploymentHealthCheck(ctx, noURL.ID); err != nil || ok {
		t.Fatalf("BeginDeploymentHealthCheck no-url = %t %v, want false", ok, err)
	}
	if err := api.st.SetDeploymentHealth(ctx, noURL.ID, "bogus", ""); err == nil {
		t.Fatal("SetDeploymentHealth accepted invalid status")
	}
}
