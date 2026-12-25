package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/config"
	"github.com/dvorinka/kern/internal/github"
	"github.com/dvorinka/kern/internal/orchestrator"
	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/workflows"
)

func openWebhookTestStore(t *testing.T) (*store.Store, store.User, context.Context) {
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
	user, err := st.Bootstrap(ctx, "it-org", "IT Org", "it@kern.local", "IT", "x")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	return st, user, ctx
}

func newWebhookTestServer(st *store.Store, ghURL string) *Server {
	return &Server{
		Cfg:   &config.Config{},
		Store: st,
		Orch:  orchestrator.New(st, zap.NewNop(), workflows.Compiler{}),
		Log:   zap.NewNop(),
		GH:    &github.Resolver{PAT: github.New(ghURL, "tok")},
	}
}

func putWebhookWorkflow(t *testing.T, ctx context.Context, st *store.Store, projectID uuid.UUID, path, content string) (store.Workflow, store.WorkflowVersion) {
	t.Helper()
	res, err := workflows.Compile(content, workflows.Compiler{})
	if err != nil || !res.Valid || res.Plan == nil {
		t.Fatalf("compile %s: %v %+v", path, err, res.Diagnostics)
	}
	wf, err := st.UpsertWorkflow(ctx, projectID, path, res.Name)
	if err != nil {
		t.Fatalf("workflow %s: %v", path, err)
	}
	v, err := st.PutWorkflowVersion(ctx, wf.ID, "head", content, res.Plan, true, res.Diagnostics, res.Deps, true)
	if err != nil {
		t.Fatalf("version %s: %v", path, err)
	}
	return wf, v
}

func TestWebhookPullRequestPathFilters(t *testing.T) {
	st, user, ctx := openWebhookTestStore(t)
	suffix := uuid.NewString()[:8]
	repo := "acme/wh-" + suffix
	p, err := st.CreateProject(ctx, user.OrgID, "wh-"+suffix, "Webhook", "", repo, "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	putWebhookWorkflow(t, ctx, st, p.ID, ".github/workflows/pr.yml", `name: PR Paths
on:
  pull_request:
    paths:
      - 'src/**'
      - '!src/gen/**'
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - run: echo pr
`)
	putWebhookWorkflow(t, ctx, st, p.ID, ".github/workflows/pr-target.yml", `name: PR Target Paths
on:
  pull_request_target:
    paths:
      - 'src/**'
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - run: echo target
`)

	filesCalls := 0
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/files") {
			filesCalls++
			if !strings.HasSuffix(r.URL.Path, "/pulls/12/files") {
				t.Errorf("files path = %s", r.URL.Path)
			}
			if r.URL.Query().Get("per_page") != "100" {
				t.Errorf("per_page = %q", r.URL.Query().Get("per_page"))
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"filename": "README.md"},
				{"filename": "src/app.go"},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer ghSrv.Close()

	body, _ := json.Marshal(map[string]any{
		"action": "opened", "number": 12,
		"pull_request": map[string]any{
			"title": "Add app", "author_association": "MEMBER",
			"head": map[string]any{"sha": "headsha12", "ref": "feature/x",
				"repo": map[string]any{"full_name": repo, "clone_url": "https://github.com/" + repo + ".git", "fork": false}},
			"base": map[string]any{"ref": "main", "sha": "basesha12"},
		},
		"sender":     map[string]any{"login": "dev"},
		"repository": map[string]any{"full_name": repo, "clone_url": "https://github.com/" + repo + ".git", "default_branch": "main"},
	})
	s := newWebhookTestServer(st, ghSrv.URL)
	status, detail := s.processGithubDelivery(ctx, "wh-pr-"+suffix, "pull_request", body)
	if status != "processed" || !strings.Contains(detail, "started:") {
		t.Fatalf("status=%s detail=%s", status, detail)
	}
	if filesCalls != 1 {
		t.Fatalf("PR files fetched %d times, want once per delivery", filesCalls)
	}
	runs, total, err := st.Runs(ctx, store.RunFilter{ProjectID: &p.ID, Limit: 20})
	if err != nil {
		t.Fatalf("runs: %v", err)
	}
	if total != 2 {
		t.Fatalf("runs = %d, want 2 (%+v)", total, runs)
	}
	byEvent := map[string]store.Run{}
	for _, r := range runs {
		byEvent[r.Event] = r
	}
	prRun, ok := byEvent["pull_request"]
	if !ok || prRun.Ref != "refs/pull/12/head" || prRun.SHA != "headsha12" || prRun.TrustLevel != "pull_request" {
		t.Fatalf("pull_request run = %+v", prRun)
	}
	targetRun, ok := byEvent["pull_request_target"]
	if !ok || targetRun.Ref != "refs/heads/main" || targetRun.SHA != "basesha12" || targetRun.TrustLevel != "trusted" {
		t.Fatalf("pull_request_target run = %+v", targetRun)
	}
}

func TestWebhookPullRequestPathLookupErrorSkips(t *testing.T) {
	st, user, ctx := openWebhookTestStore(t)
	suffix := uuid.NewString()[:8]
	repo := "acme/wh-err-" + suffix
	p, err := st.CreateProject(ctx, user.OrgID, "whe-"+suffix, "Webhook Err", "", repo, "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	putWebhookWorkflow(t, ctx, st, p.ID, ".github/workflows/pr.yml", `name: PR Paths
on:
  pull_request:
    paths: ['src/**']
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - run: echo pr
`)
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/files") {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		http.NotFound(w, r)
	}))
	defer ghSrv.Close()

	body, _ := json.Marshal(map[string]any{
		"action": "opened", "number": 13,
		"pull_request": map[string]any{
			"title": "Add app", "author_association": "MEMBER",
			"head": map[string]any{"sha": "headsha13", "ref": "feature/y",
				"repo": map[string]any{"full_name": repo, "clone_url": "https://github.com/" + repo + ".git", "fork": false}},
			"base": map[string]any{"ref": "main", "sha": "basesha13"},
		},
		"sender":     map[string]any{"login": "dev"},
		"repository": map[string]any{"full_name": repo, "clone_url": "https://github.com/" + repo + ".git", "default_branch": "main"},
	})
	s := newWebhookTestServer(st, ghSrv.URL)
	status, detail := s.processGithubDelivery(ctx, "wh-pr-err-"+suffix, "pull_request", body)
	if status != "processed" || !strings.Contains(detail, "pull request diff unavailable") {
		t.Fatalf("status=%s detail=%s", status, detail)
	}
	_, total, err := st.Runs(ctx, store.RunFilter{ProjectID: &p.ID, Limit: 20})
	if err != nil {
		t.Fatalf("runs: %v", err)
	}
	if total != 0 {
		t.Fatalf("API error must skip instead of blind-firing, got %d runs", total)
	}
}

func TestWebhookMergeGroupChecksRequestedAndDestroyed(t *testing.T) {
	st, user, ctx := openWebhookTestStore(t)
	suffix := uuid.NewString()[:8]
	repo := "acme/mq-" + suffix
	p, err := st.CreateProject(ctx, user.OrgID, "mq-"+suffix, "Merge Queue", "", repo, "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	_, v := putWebhookWorkflow(t, ctx, st, p.ID, ".github/workflows/mq.yml", `name: Merge Queue
on:
  merge_group:
    types: [checks_requested]
    branches: [main]
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - run: echo queued
`)
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer ghSrv.Close()
	s := newWebhookTestServer(st, ghSrv.URL)

	headRef := "refs/heads/gh-readonly-queue/main/pr-7-abc"
	baseRepo := map[string]any{"full_name": repo, "clone_url": "https://github.com/" + repo + ".git", "default_branch": "main"}
	checksBody, _ := json.Marshal(map[string]any{
		"action": "checks_requested",
		"merge_group": map[string]any{
			"head_sha": "mgsha123", "head_ref": headRef,
			"base_sha": "basesha456", "base_ref": "refs/heads/main",
			"head_commit": map[string]any{"message": "Merge pull request #7"},
		},
		"sender":     map[string]any{"login": "octo"},
		"repository": baseRepo,
	})
	status, detail := s.processGithubDelivery(ctx, "wh-mq-checks-"+suffix, "merge_group", checksBody)
	if status != "processed" || !strings.Contains(detail, "started:") {
		t.Fatalf("checks_requested status=%s detail=%s", status, detail)
	}
	runs, _, err := st.Runs(ctx, store.RunFilter{ProjectID: &p.ID, Limit: 20})
	if err != nil {
		t.Fatalf("runs: %v", err)
	}
	if len(runs) != 1 {
		t.Fatalf("runs = %d, want 1", len(runs))
	}
	mqRun := runs[0]
	if mqRun.Event != "merge_group" || mqRun.Ref != headRef || mqRun.SHA != "mgsha123" ||
		mqRun.TrustLevel != "trusted" || mqRun.CommitMessage != "Merge pull request #7" {
		t.Fatalf("merge_group run = %+v", mqRun)
	}
	var src map[string]any
	_ = json.Unmarshal(mqRun.Source, &src)
	if src["base_sha"] != "basesha456" || src["base_ref"] != "refs/heads/main" || src["action"] != "checks_requested" {
		t.Fatalf("merge_group source = %#v", src)
	}

	// Two more active runs: one matches the destroyed head_ref only, one is
	// unrelated and must stay queued.
	mkRun := func(ref, sha string) store.Run {
		r, err := st.CreateRun(ctx, store.CreateRunParams{
			ProjectID: p.ID, WorkflowID: mqRun.WorkflowID, WorkflowVersionID: v.ID,
			Event: "merge_group", Ref: ref, SHA: sha, TrustLevel: "trusted",
			Source: map[string]any{"repo_full_name": repo},
		}, nil)
		if err != nil {
			t.Fatalf("create run: %v", err)
		}
		return r
	}
	refOnly := mkRun(headRef, "othersha")
	unrelated := mkRun("refs/heads/unrelated", "deadbeef")

	destroyedBody, _ := json.Marshal(map[string]any{
		"action": "destroyed",
		"merge_group": map[string]any{
			"head_sha": "mgsha123", "head_ref": headRef,
		},
		"repository": baseRepo,
	})
	status, detail = s.processGithubDelivery(ctx, "wh-mq-destroyed-"+suffix, "merge_group", destroyedBody)
	if status != "processed" || !strings.Contains(detail, "cancelled") {
		t.Fatalf("destroyed status=%s detail=%s", status, detail)
	}
	for name, id := range map[string]uuid.UUID{"checks": mqRun.ID, "ref": refOnly.ID} {
		got, err := st.Run(ctx, id)
		if err != nil {
			t.Fatalf("run %s: %v", name, err)
		}
		if got.Status != "cancelled" || got.Conclusion != "cancelled" {
			t.Fatalf("%s run = %s/%s, want cancelled/cancelled", name, got.Status, got.Conclusion)
		}
	}
	if got, err := st.Run(ctx, unrelated.ID); err != nil || got.Status != "queued" {
		t.Fatalf("unrelated run = %+v err=%v, want queued", got, err)
	}
}
