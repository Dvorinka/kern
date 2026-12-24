package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/store"
)

type capturedDeploymentStatus struct {
	State          string `json:"state"`
	LogURL         string `json:"log_url"`
	Description    string `json:"description"`
	EnvironmentURL string `json:"environment_url"`
}

func TestGitHubDeploymentSyncLifecycle(t *testing.T) {
	st, user, ctx := openWebhookTestStore(t)
	suffix := uuid.NewString()[:8]
	repo := "acme/deploy-" + suffix
	p, err := st.CreateProject(ctx, user.OrgID, "dep-"+suffix, "Deploy", "", repo, "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, ver := putWebhookWorkflow(t, ctx, st, p.ID, ".github/workflows/deploy.yml", `name: Deploy
on:
  push:
jobs:
  deploy:
    runs-on: ubuntu-latest
    environment:
      name: staging
      url: https://staging.example
    steps:
      - run: echo deploy
`)
	run, err := st.CreateRun(ctx, store.CreateRunParams{
		ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: ver.ID,
		Event: "push", Ref: "refs/heads/main", SHA: "abcdef1234567890",
		TrustLevel: "trusted", Source: map[string]any{"repo_full_name": repo},
	}, []store.JobSeed{{
		Key: "deploy", JobKey: "deploy", Name: "deploy",
		Needs: []string{}, RunsOn: []string{"ubuntu-latest"}, Image: "ubuntu:24.04",
		TimeoutSeconds: 3600, Environment: "staging", EnvironmentURL: "https://staging.example",
	}})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	jobs, err := st.JobsForRun(ctx, run.ID)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs = %v err=%v", jobs, err)
	}
	job := jobs[0]
	env, err := st.EnsureEnvironment(ctx, p.ID, "staging")
	if err != nil {
		t.Fatal(err)
	}
	dep, err := st.CreateDeployment(ctx, p.ID, env.ID, run.ID, job.ID, run.Ref, run.SHA, job.EnvironmentURL, nil)
	if err != nil {
		t.Fatalf("create deployment: %v", err)
	}

	var mu sync.Mutex
	var createBodies []map[string]any
	var statuses []capturedDeploymentStatus
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/"+repo+"/deployments":
			b, _ := io.ReadAll(r.Body)
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			createBodies = append(createBodies, m)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 501})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/"+repo+"/deployments/501/statuses":
			b, _ := io.ReadAll(r.Body)
			var st capturedDeploymentStatus
			_ = json.Unmarshal(b, &st)
			statuses = append(statuses, st)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "state": st.State})
		default:
			t.Errorf("unexpected github call %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer ghSrv.Close()

	s := newWebhookTestServer(st, ghSrv.URL)
	s.Cfg.PublicBaseURL = "https://kern.example"
	s.Cfg.PreviewBaseURL = "https://previews.example.com"

	setState := func(jobStatus, depStatus string) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, `UPDATE jobs SET status = $2 WHERE id = $1`, job.ID, jobStatus); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Pool().Exec(ctx, `UPDATE deployments SET status = $2 WHERE id = $1`, dep.ID, depStatus); err != nil {
			t.Fatal(err)
		}
	}

	// waiting_approval -> pending status, creates the GitHub Deployment once.
	setState("waiting_approval", "queued")
	s.syncDeploymentToGitHub(ctx, job.ID)
	// queued -> queued status.
	setState("queued", "queued")
	s.syncDeploymentToGitHub(ctx, job.ID)
	// in_progress -> in_progress status with environment.url.
	setState("in_progress", "in_progress")
	s.syncDeploymentToGitHub(ctx, job.ID)

	loaded, err := st.DeploymentForJob(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.GitHubDeploymentID == nil || *loaded.GitHubDeploymentID != 501 {
		t.Fatalf("github_deployment_id = %v, want 501", loaded.GitHubDeploymentID)
	}
	if len(createBodies) != 1 {
		t.Fatalf("create calls = %d, want 1", len(createBodies))
	}
	if createBodies[0]["environment"] != "staging" || createBodies[0]["ref"] != "refs/heads/main" {
		t.Fatalf("create body = %v", createBodies[0])
	}

	// Active preview URL overrides environment_url on the next sync.
	pv, previewURL, err := s.createPreviewForJob(ctx, user, job.ID, 4173)
	if err != nil {
		t.Fatalf("create preview: %v", err)
	}
	if pv.ID == uuid.Nil || !strings.HasPrefix(previewURL, "https://previews.example.com/p/") {
		t.Fatalf("preview = %+v url=%q", pv, previewURL)
	}
	s.syncDeploymentToGitHub(ctx, job.ID)

	// Terminal success uses the preview URL and links log_url to KERN.
	if _, err := st.Pool().Exec(ctx, `UPDATE jobs SET status = 'completed', conclusion = 'success' WHERE id = $1`, job.ID); err != nil {
		t.Fatal(err)
	}
	setState("completed", "success")
	if _, err := st.Pool().Exec(ctx, `UPDATE deployments SET completed_at = now() WHERE id = $1`, dep.ID); err != nil {
		t.Fatal(err)
	}
	s.syncDeploymentToGitHub(ctx, job.ID)

	mu.Lock()
	defer mu.Unlock()
	if len(createBodies) != 1 {
		t.Fatalf("deployment recreated: %d create calls", len(createBodies))
	}
	wantStates := []string{"pending", "queued", "in_progress", "in_progress", "success"}
	if len(statuses) != len(wantStates) {
		t.Fatalf("statuses = %+v, want %d", statuses, len(wantStates))
	}
	for i, want := range wantStates {
		if statuses[i].State != want {
			t.Fatalf("status[%d] = %+v, want %s", i, statuses[i], want)
		}
	}
	if statuses[0].EnvironmentURL != "https://staging.example" {
		t.Fatalf("waiting status env = %q", statuses[0].EnvironmentURL)
	}
	if statuses[3].EnvironmentURL != previewURL || statuses[4].EnvironmentURL != previewURL {
		t.Fatalf("preview env_url = %q / %q, want %q", statuses[3].EnvironmentURL, statuses[4].EnvironmentURL, previewURL)
	}
	wantLog := "https://kern.example/runs/" + run.ID.String()
	if statuses[4].LogURL != wantLog {
		t.Fatalf("log_url = %q, want %q", statuses[4].LogURL, wantLog)
	}
}

func TestGitHubDeploymentSyncDegradesOn403(t *testing.T) {
	st, user, ctx := openWebhookTestStore(t)
	suffix := uuid.NewString()[:8]
	repo := "acme/dep403-" + suffix
	p, err := st.CreateProject(ctx, user.OrgID, "d403-"+suffix, "Deploy403", "", repo, "", "main")
	if err != nil {
		t.Fatal(err)
	}
	wf, ver := putWebhookWorkflow(t, ctx, st, p.ID, ".github/workflows/deploy.yml", `name: Deploy
on: push
jobs:
  deploy:
    runs-on: ubuntu-latest
    environment: prod
    steps:
      - run: echo hi
`)
	run, err := st.CreateRun(ctx, store.CreateRunParams{
		ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: ver.ID,
		Event: "push", Ref: "refs/heads/main", SHA: "abc123",
		TrustLevel: "trusted", Source: map[string]any{"repo_full_name": repo},
	}, []store.JobSeed{{
		Key: "deploy", JobKey: "deploy", Needs: []string{}, RunsOn: []string{"ubuntu-latest"},
		Image: "ubuntu:24.04", TimeoutSeconds: 3600, Environment: "prod",
	}})
	if err != nil {
		t.Fatal(err)
	}
	jobs, _ := st.JobsForRun(ctx, run.ID)
	job := jobs[0]
	env, _ := st.EnsureEnvironment(ctx, p.ID, "prod")
	dep, err := st.CreateDeployment(ctx, p.ID, env.ID, run.ID, job.ID, run.Ref, run.SHA, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
	}))
	defer ghSrv.Close()
	s := newWebhookTestServer(st, ghSrv.URL)
	s.Cfg.PublicBaseURL = "https://kern.example"

	s.syncDeploymentToGitHub(ctx, job.ID)
	if calls != 1 {
		t.Fatalf("403 should not retry; calls = %d", calls)
	}
	got, err := st.DeploymentForJob(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.GitHubDeploymentID != nil {
		t.Fatalf("github_deployment_id set on 403: %v", *got.GitHubDeploymentID)
	}
	if got.Status != dep.Status {
		t.Fatalf("deployment mutated on 403: %s -> %s", dep.Status, got.Status)
	}
}

func TestPRClosedWebhookTearsDownPreviewEnvironment(t *testing.T) {
	st, user, ctx := openWebhookTestStore(t)
	suffix := uuid.NewString()[:8]
	repo := "acme/prclose-" + suffix
	p, err := st.CreateProject(ctx, user.OrgID, "prc-"+suffix, "PR Close", "", repo, "", "main")
	if err != nil {
		t.Fatal(err)
	}
	wf, ver := putWebhookWorkflow(t, ctx, st, p.ID, ".github/workflows/pr.yml", `name: PR
on: pull_request
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - run: echo build
`)
	putWebhookWorkflow(t, ctx, st, p.ID, ".github/workflows/teardown.yml", `name: PR Teardown
on: workflow_dispatch
jobs:
  cleanup:
    runs-on: ubuntu-latest
    steps:
      - run: echo cleanup
`)
	if err := st.PutProjectSetting(ctx, p.ID, "on_pr_close", ".github/workflows/teardown.yml"); err != nil {
		t.Fatal(err)
	}

	// PR 55 run: active deployment + preview.
	prRun, err := st.CreateRun(ctx, store.CreateRunParams{
		ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: ver.ID,
		Event: "pull_request", Ref: "refs/pull/55/head", SHA: "head55",
		TrustLevel: "pull_request",
		Source:     map[string]any{"repo_full_name": repo, "pr_number": 55, "head_ref": "feature/x"},
	}, []store.JobSeed{{
		Key: "build", JobKey: "build", Needs: []string{}, RunsOn: []string{"ubuntu-latest"},
		Image: "ubuntu:24.04", TimeoutSeconds: 3600, Environment: "preview-pr-55",
	}})
	if err != nil {
		t.Fatal(err)
	}
	prJobs, _ := st.JobsForRun(ctx, prRun.ID)
	env, _ := st.EnsureEnvironment(ctx, p.ID, "preview-pr-55")
	if _, err := st.CreateDeployment(ctx, p.ID, env.ID, prRun.ID, prJobs[0].ID, prRun.Ref, prRun.SHA, "", nil); err != nil {
		t.Fatal(err)
	}
	prPreview, err := st.CreatePreview(ctx, user.OrgID, p.ID, prRun.ID, prJobs[0].ID, user.ID, 4173, "hash-55-"+suffix, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	// PR 99 is unrelated and must stay live.
	otherRun, err := st.CreateRun(ctx, store.CreateRunParams{
		ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: ver.ID,
		Event: "pull_request", Ref: "refs/pull/99/head", SHA: "head99",
		TrustLevel: "pull_request",
		Source:     map[string]any{"repo_full_name": repo, "pr_number": 99},
	}, []store.JobSeed{{
		Key: "build", JobKey: "build", Needs: []string{}, RunsOn: []string{"ubuntu-latest"},
		Image: "ubuntu:24.04", TimeoutSeconds: 3600,
	}})
	if err != nil {
		t.Fatal(err)
	}
	otherJobs, _ := st.JobsForRun(ctx, otherRun.ID)
	otherPreview, err := st.CreatePreview(ctx, user.OrgID, p.ID, otherRun.ID, otherJobs[0].ID, user.ID, 4173, "hash-99-"+suffix, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/repos/"+repo+"/commits/") {
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": "mainsha123"})
			return
		}
		http.NotFound(w, r)
	}))
	defer ghSrv.Close()
	s := newWebhookTestServer(st, ghSrv.URL)

	body, _ := json.Marshal(map[string]any{
		"action": "closed", "number": 55,
		"pull_request": map[string]any{
			"title": "PR 55", "author_association": "MEMBER",
			"head": map[string]any{"sha": "head55", "ref": "feature/x",
				"repo": map[string]any{"full_name": repo, "clone_url": "https://github.com/" + repo + ".git", "fork": false}},
			"base": map[string]any{"ref": "main", "sha": "base55"},
		},
		"sender":     map[string]any{"login": "dev"},
		"repository": map[string]any{"full_name": repo, "clone_url": "https://github.com/" + repo + ".git", "default_branch": "main"},
	})
	status, detail := s.processGithubDelivery(ctx, "wh-close-"+suffix, "pull_request", body)
	if status != "processed" {
		t.Fatalf("status = %s detail = %s", status, detail)
	}
	if !strings.Contains(detail, "expired 1 previews") || !strings.Contains(detail, "dispatched PR Teardown") {
		t.Fatalf("detail = %s", detail)
	}

	gotPreview, err := st.Preview(ctx, prPreview.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotPreview.State != "ended" {
		t.Fatalf("PR preview state = %q, want ended", gotPreview.State)
	}
	storedOther, err := st.Preview(ctx, otherPreview.ID)
	if err != nil {
		t.Fatal(err)
	}
	if storedOther.State != "pending" {
		t.Fatalf("unrelated preview state = %q, want pending", storedOther.State)
	}
	dep, err := st.DeploymentForJob(ctx, prJobs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if dep.Status != "failure" || dep.CompletedAt == nil {
		t.Fatalf("closed PR deployment = %+v", dep)
	}

	runs, _, err := st.Runs(ctx, store.RunFilter{ProjectID: &p.ID, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	foundTeardown := false
	for _, r := range runs {
		if r.ID == prRun.ID || r.ID == otherRun.ID {
			continue
		}
		var src map[string]any
		_ = json.Unmarshal(r.Source, &src)
		if src["teardown"] == true && src["action"] == "closed" && r.Event == "pull_request" {
			if src["pr_number"] != float64(55) {
				t.Fatalf("teardown pr_number = %v, want 55", src["pr_number"])
			}
			if r.TrustLevel != "trusted" || r.SHA != "mainsha123" {
				t.Fatalf("teardown run = %+v", r)
			}
			foundTeardown = true
		}
	}
	if !foundTeardown {
		t.Fatalf("no teardown run started from on_pr_close; runs=%+v", runs)
	}
}
