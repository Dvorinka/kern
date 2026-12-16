package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/workflows"
)

func TestWorkflowReadinessReleaseShape(t *testing.T) {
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
	p, err := st.CreateProject(ctx, user.OrgID, "rel-"+uuid.NewString()[:8], "Rel", "", "it/repo", "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	content := `name: Release
on:
  push:
    tags: ["v*"]
jobs:
  binaries:
    runs-on: [self-hosted, linux, x64]
    steps:
      - run: echo release
`
	res, err := workflows.Compile(content, workflows.Compiler{})
	if err != nil || !res.Valid {
		t.Fatalf("compile: %v %+v", err, res.Diagnostics)
	}
	wf, err := st.UpsertWorkflow(ctx, p.ID, ".github/workflows/release.yml", "Release")
	if err != nil {
		t.Fatalf("workflow: %v", err)
	}
	if _, err := st.PutWorkflowVersion(ctx, wf.ID, "deadbeef", content, res.Plan, true, res.Diagnostics, nil, true); err != nil {
		t.Fatalf("version: %v", err)
	}
	if err := st.SetWorkflowDisabled(ctx, wf.ID, true); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if _, err := st.RegisterRunner(ctx, store.RegisterRunnerParams{
		OrgID: user.OrgID, Name: "ci-runner-test", OS: "linux", Arch: "amd64",
		Labels: []string{"linux", "x64", "ubuntu-latest", "docker"}, Executor: "docker", Concurrency: 1,
	}); err != nil {
		t.Fatalf("runner: %v", err)
	}

	s := &Server{Store: st, Log: zap.NewNop()}
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/x", nil)
	c.Params = gin.Params{{Key: "project", Value: p.Slug}, {Key: "workflowID", Value: wf.ID.String()}}
	c.Set(ctxUser, user)
	s.workflowReadiness(c)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body %s", w.Code, w.Body.String())
	}
	var out struct {
		Ready        bool `json:"ready"`
		TagTriggered bool `json:"tag_triggered"`
		Blockers     []struct {
			Code string `json:"code"`
		} `json:"blockers"`
		Jobs []struct {
			Key             string `json:"key"`
			MatchingRunners int    `json:"matching_runners"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("json: %v", err)
	}
	if out.Ready || !out.TagTriggered {
		t.Fatalf("ready/tag_triggered = %v/%v", out.Ready, out.TagTriggered)
	}
	if len(out.Blockers) == 0 || out.Blockers[0].Code != "workflow_disabled" {
		t.Fatalf("blockers = %+v, want workflow_disabled first", out.Blockers)
	}
	if len(out.Jobs) != 1 || out.Jobs[0].MatchingRunners != 1 {
		t.Fatalf("jobs = %+v, want one matching runner", out.Jobs)
	}
}
