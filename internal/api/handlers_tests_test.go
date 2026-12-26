package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/config"
	"github.com/dvorinka/kern/internal/store"
)

func testHandlerCall(method, target, body string, setup func(*gin.Context), h gin.HandlerFunc) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, target, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	setup(c)
	h(c)
	return w
}

func TestTestResultRoutesAuthAndFlakes(t *testing.T) {
	st, ctx, _ := openClaimTestStore(t)
	owner, err := st.Bootstrap(ctx, "it-org", "IT Org", "it@kern.local", "IT", "x")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	suffix := uuid.NewString()[:8]
	p, err := st.CreateProject(ctx, owner.OrgID, "tests-"+suffix, "Tests", "", "acme/tests", "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, err := st.UpsertWorkflow(ctx, p.ID, ".github/workflows/ci.yml", "CI")
	if err != nil {
		t.Fatalf("workflow: %v", err)
	}
	wfv, err := st.PutWorkflowVersion(ctx, wf.ID, "sha-"+suffix, "name: CI", nil, true, nil, nil, true)
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	label := "tests-" + suffix
	seedRun := func(sha string) (store.Run, store.Job) {
		run, err := st.CreateRun(ctx, store.CreateRunParams{
			ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: wfv.ID,
			Event: "push", Ref: "refs/heads/main", SHA: sha, TrustLevel: "trusted",
		}, []store.JobSeed{{
			Key: "test", JobKey: "test", Name: "test", RunsOn: []string{label},
			Needs: []string{}, Image: "ubuntu:24.04", TimeoutSeconds: 3600,
		}})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		jobs, err := st.JobsForRun(ctx, run.ID)
		if err != nil || len(jobs) != 1 {
			t.Fatalf("jobs: %v len=%d", err, len(jobs))
		}
		if err := st.SetJobQueued(ctx, jobs[0].ID); err != nil {
			t.Fatalf("queue: %v", err)
		}
		if _, err := st.PromoteQueuedRuns(ctx); err != nil {
			t.Fatalf("promote: %v", err)
		}
		return run, jobs[0]
	}
	claim := func(name string, jobID uuid.UUID) (store.Runner, *store.ClaimedJob) {
		r, err := st.RegisterRunner(ctx, store.RegisterRunnerParams{
			OrgID: owner.OrgID, Name: name, Hostname: name, OS: "linux", Arch: "amd64",
			Labels: []string{label}, TokenHash: "h-" + name + suffix,
		})
		if err != nil {
			t.Fatalf("runner %s: %v", name, err)
		}
		claimed, err := st.ClaimJob(ctx, r.ID, 30*time.Second)
		if err != nil || claimed == nil {
			t.Fatalf("claim %s: %v %v", name, claimed, err)
		}
		if claimed.Job.ID != jobID {
			t.Fatalf("claimed job %s, want %s", claimed.Job.ID, jobID)
		}
		return r, claimed
	}
	_, job1 := seedRun("same-sha-" + suffix)
	runner1, _ := claim("tests-r1-"+suffix, job1.ID)
	run2, job2 := seedRun("same-sha-" + suffix)
	runner2, _ := claim("tests-r2-"+suffix, job2.ID)

	gin.SetMode(gin.TestMode)
	s := &Server{Store: st, Cfg: &config.Config{}, Log: zap.NewNop()}

	ingest := func(r store.Runner, jobID uuid.UUID, body string) *httptest.ResponseRecorder {
		return testHandlerCall(http.MethodPost, "/", body, func(c *gin.Context) {
			c.Set(ctxRunner, r)
			c.Params = gin.Params{{Key: "jobID", Value: jobID.String()}}
		}, s.ingestJobTests)
	}
	if w := ingest(runner1, job1.ID, `{"tests":[{"name":"pkg/a::TestFlaky","status":"fail","message":"boom"},{"name":"pkg/a::TestStable","status":"pass"}]}`); w.Code != http.StatusOK {
		t.Fatalf("ingest run1 = %d %s", w.Code, w.Body.String())
	}
	if w := ingest(runner2, job2.ID, `{"tests":[{"name":"pkg/a::TestFlaky","status":"pass"},{"name":"pkg/a::TestStable","status":"pass"}]}`); w.Code != http.StatusOK {
		t.Fatalf("ingest run2 = %d %s", w.Code, w.Body.String())
	}
	// A different runner cannot ingest into another runner's job.
	other, err := st.RegisterRunner(ctx, store.RegisterRunnerParams{
		OrgID: owner.OrgID, Name: "tests-other-" + suffix, Hostname: "other", OS: "linux",
		Arch: "amd64", Labels: []string{label}, TokenHash: "h-other-" + suffix,
	})
	if err != nil {
		t.Fatalf("other runner: %v", err)
	}
	if w := ingest(other, job1.ID, `{"tests":[{"name":"x","status":"pass"}]}`); w.Code != http.StatusNotFound {
		t.Fatalf("foreign runner ingest = %d %s, want 404", w.Code, w.Body.String())
	}
	if w := ingest(runner1, job1.ID, `{"tests":[{"name":"x","status":"bogus"}]}`); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid status ingest = %d %s, want 400", w.Code, w.Body.String())
	}

	// Project flakes endpoint.
	w := testHandlerCall(http.MethodGet, "/", "", func(c *gin.Context) {
		c.Set(ctxUser, owner)
		c.Params = gin.Params{{Key: "project", Value: p.Slug}}
	}, s.listProjectFlakes)
	if w.Code != http.StatusOK {
		t.Fatalf("flakes = %d %s", w.Code, w.Body.String())
	}
	var flakesResp struct {
		Flakes []store.Flake `json:"flakes"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &flakesResp); err != nil {
		t.Fatalf("flakes json: %v", err)
	}
	if len(flakesResp.Flakes) != 1 || flakesResp.Flakes[0].TestName != "pkg/a::TestFlaky" || flakesResp.Flakes[0].SameSHAFlips != 1 {
		t.Fatalf("flakes = %+v", flakesResp.Flakes)
	}

	// Run tests endpoint marks the flaky test and counts pass/fail.
	w = testHandlerCall(http.MethodGet, "/", "", func(c *gin.Context) {
		c.Set(ctxUser, owner)
		c.Params = gin.Params{{Key: "id", Value: run2.ID.String()}}
	}, s.listRunTests)
	if w.Code != http.StatusOK {
		t.Fatalf("run tests = %d %s", w.Code, w.Body.String())
	}
	var testsResp struct {
		Tests   []store.TestResult `json:"tests"`
		Summary map[string]int     `json:"summary"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &testsResp); err != nil {
		t.Fatalf("run tests json: %v", err)
	}
	if len(testsResp.Tests) != 2 || testsResp.Summary["passed"] != 2 || testsResp.Summary["flaky"] != 1 {
		t.Fatalf("run tests = %+v summary=%+v", testsResp.Tests, testsResp.Summary)
	}
	foundFlaky := false
	for _, tr := range testsResp.Tests {
		if tr.TestName == "pkg/a::TestFlaky" && tr.Flaky {
			foundFlaky = true
		}
	}
	if !foundFlaky {
		t.Fatalf("run tests did not mark flaky test: %+v", testsResp.Tests)
	}

	// Cross-org read is a 404.
	otherUser, err := st.Bootstrap(ctx, "org-other-"+suffix, "Other", "other-"+suffix+"@kern.local", "O", "x")
	if err != nil {
		t.Fatalf("other org: %v", err)
	}
	w = testHandlerCall(http.MethodGet, "/", "", func(c *gin.Context) {
		c.Set(ctxUser, otherUser)
		c.Params = gin.Params{{Key: "id", Value: run2.ID.String()}}
	}, s.listRunTests)
	if w.Code != http.StatusNotFound {
		t.Fatalf("cross-org run tests = %d %s, want 404", w.Code, w.Body.String())
	}
}

func TestMCPFlakesToolIsReadOnly(t *testing.T) {
	found := false
	for _, tool := range mcpTools() {
		if tool.Name != "analyze_project" {
			continue
		}
		found = true
		if tool.Annotations["readOnlyHint"] != true {
			t.Fatalf("analyze_project annotations = %v", tool.Annotations)
		}
	}
	if !found {
		t.Fatal("analyze_project tool missing")
	}
	// The legacy alias remains accepted.
	if canonical, _, _, legacy, err := mcpNormalizeCall("kern_list_flakes", nil); err != nil || canonical != "analyze_project" || !legacy {
		t.Fatalf("kern_list_flakes alias = %q legacy=%v err=%v", canonical, legacy, err)
	}
}

func TestProjectSettingsFlakyQuarantineValidation(t *testing.T) {
	st, ctx, _ := openClaimTestStore(t)
	owner, err := st.Bootstrap(ctx, "it-org", "IT Org", "it@kern.local", "IT", "x")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	suffix := uuid.NewString()[:8]
	p, err := st.CreateProject(ctx, owner.OrgID, "quar-"+suffix, "Quarantine", "", "acme/quar", "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	s := &Server{Store: st, Cfg: &config.Config{}, Log: zap.NewNop()}
	put := func(body string) *httptest.ResponseRecorder {
		return testHandlerCall(http.MethodPut, "/", body, func(c *gin.Context) {
			c.Set(ctxUser, owner)
			c.Params = gin.Params{{Key: "project", Value: p.Slug}}
		}, s.putProjectSettings)
	}
	if w := put(`{"flaky_quarantine":"bogus"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid setting = %d %s", w.Code, w.Body.String())
	}
	if w := put(`{"flaky_quarantine":"on"}`); w.Code != http.StatusOK {
		t.Fatalf("enable setting = %d %s", w.Code, w.Body.String())
	}
	w := testHandlerCall(http.MethodGet, "/", "", func(c *gin.Context) {
		c.Set(ctxUser, owner)
		c.Params = gin.Params{{Key: "project", Value: p.Slug}}
	}, s.getProjectSettings)
	if !strings.Contains(w.Body.String(), `"flaky_quarantine":"on"`) {
		t.Fatalf("get settings = %s", w.Body.String())
	}
	if w := put(`{"flaky_quarantine":"off"}`); w.Code != http.StatusOK {
		t.Fatalf("disable setting = %d %s", w.Code, w.Body.String())
	}
	raw, err := st.ProjectSettings(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "flaky_quarantine") {
		t.Fatalf("off should clear the opt-in key: %s", raw)
	}
}
