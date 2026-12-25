package api

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/config"
	"github.com/dvorinka/kern/internal/github"
	"github.com/dvorinka/kern/internal/orchestrator"
	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/workflows"
)

// A blocked GitHub check post must never delay downstream job dispatch: the
// DAG advances first, then the check upsert runs inside its own timeout.
func TestAdvanceRunBeforeGitHubCheck(t *testing.T) {
	st, ctx, _ := openClaimTestStore(t)
	owner, err := st.Bootstrap(ctx, "it-org", "IT Org", "it@kern.local", "IT", "x")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	suffix := uuid.NewString()[:8]
	p, err := st.CreateProject(ctx, owner.OrgID, "finish-"+suffix, "Finish", "", "", "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, err := st.UpsertWorkflow(ctx, p.ID, ".github/workflows/finish.yml", "Finish")
	if err != nil {
		t.Fatalf("workflow: %v", err)
	}
	v, err := st.PutWorkflowVersion(ctx, wf.ID, "sha-"+suffix, "name: Finish", nil, true, nil, nil, true)
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	label := "finish-" + suffix
	run, err := st.CreateRun(ctx, store.CreateRunParams{
		ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: v.ID,
		Event: "push", Ref: "refs/heads/main", SHA: "cafebabe", TrustLevel: "trusted",
		Source: map[string]any{"repo_full_name": "owner/repo"},
	}, []store.JobSeed{
		{Key: "a", JobKey: "a", Name: "a", Needs: []string{}, RunsOn: []string{label}, Image: "ubuntu:24.04", TimeoutSeconds: 3600},
		{Key: "b", JobKey: "b", Name: "b", Needs: []string{"a"}, RunsOn: []string{label}, Image: "ubuntu:24.04", TimeoutSeconds: 3600},
	})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	if _, err := st.PromoteQueuedRuns(ctx); err != nil {
		t.Fatalf("promote: %v", err)
	}
	o := orchestrator.New(st, zap.NewNop(), workflows.Compiler{})
	if err := o.AdvanceRun(ctx, run.ID); err != nil {
		t.Fatalf("advance: %v", err)
	}
	runner, err := st.RegisterRunner(ctx, store.RegisterRunnerParams{
		OrgID: owner.OrgID, Name: "finish-runner-" + suffix, Hostname: "finish-runner",
		OS: "linux", Arch: "amd64", Labels: []string{label}, TokenHash: "h-" + suffix,
	})
	if err != nil {
		t.Fatalf("runner: %v", err)
	}
	claimed, err := st.ClaimJob(ctx, runner.ID, time.Minute)
	if err != nil || claimed == nil {
		t.Fatalf("claim: %v %+v", err, claimed)
	}
	if _, err := st.FinishJob(ctx, runner.ID, claimed.Job.ID, "success", "", map[string]string{}, nil, ""); err != nil {
		t.Fatalf("finish job: %v", err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(entered) })
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":1}`))
	}))
	defer ghSrv.Close()
	s := &Server{
		Cfg: &config.Config{}, Store: st, Orch: o, Log: zap.NewNop(),
		GH: &github.Resolver{PAT: github.New(ghSrv.URL, "tok")},
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.advanceRunAfterJobFinish(ctx, claimed.Job)
	}()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("GitHub check was never attempted")
	}
	jobs, err := st.JobsForRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("jobs: %v", err)
	}
	var downstream store.Job
	for _, j := range jobs {
		if j.Key == "b" {
			downstream = j
		}
	}
	if downstream.Status != "queued" {
		close(release)
		t.Fatalf("downstream status while GitHub check blocked = %q, want queued", downstream.Status)
	}
	close(release)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("advanceRunAfterJobFinish did not return after GitHub check unblocked")
	}
}
