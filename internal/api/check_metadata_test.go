package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/blobs"
	"github.com/dvorinka/kern/internal/config"
	"github.com/dvorinka/kern/internal/github"
	"github.com/dvorinka/kern/internal/store"
)

// GitHub check metadata for a failed job must carry the last failed step, its
// diagnosis, the masked log excerpt and a direct authenticated KERN log URL —
// while the check output stays free of raw secret markers beyond the masked
// upload. This exercises the real postJobCheck path against a fake GitHub API.
func TestPostJobCheckFailureMetadataIncludesStepAndLogURL(t *testing.T) {
	st, ctx, _ := openClaimTestStore(t)
	owner, err := st.Bootstrap(ctx, "check-meta-org-"+uuid.NewString()[:8], "Check Meta", "check-meta@kern.local", "CM", "x")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	suffix := uuid.NewString()[:8]
	proj, err := st.CreateProject(ctx, owner.OrgID, "check-meta-"+suffix, "Check Meta", "", "acme/parcelot", "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, err := st.UpsertWorkflow(ctx, proj.ID, ".github/workflows/ci.yml", "CI")
	if err != nil {
		t.Fatalf("workflow: %v", err)
	}
	ver, err := st.PutWorkflowVersion(ctx, wf.ID, "sha-"+suffix, "name: CI", nil, true, nil, nil, true)
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	run, err := st.CreateRun(ctx, store.CreateRunParams{
		ProjectID: proj.ID, WorkflowID: wf.ID, WorkflowVersionID: ver.ID,
		Event: "pull_request", Ref: "refs/pull/95/head", SHA: "abcdef1234567890",
		TrustLevel: "pull_request", Source: map[string]any{"repo_full_name": "acme/parcelot"},
	}, []store.JobSeed{{
		Key: "build", JobKey: "build", Name: "build", Needs: []string{}, RunsOn: []string{"ubuntu-latest"},
		Image: "ubuntu:24.04", Steps: []store.StepSeed{
			{Key: "s1", Name: "compile"},
			{Key: "s2", Name: "runtime-verify"},
		},
	}})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	run, err = st.Run(ctx, run.ID)
	if err != nil {
		t.Fatalf("reload run: %v", err)
	}
	jobs, err := st.JobsForRun(ctx, run.ID)
	if err != nil || len(jobs) != 1 || len(jobs[0].Steps) != 2 {
		t.Fatalf("jobs: %v %+v", err, jobs)
	}
	job := jobs[0]
	step := job.Steps[1]

	bs, err := blobs.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatalf("blobs: %v", err)
	}
	logText := "runtime-verify: installing bubblewrap\nsudo: The \"no new privileges\" flag is set, which prevents sudo from running as root.\n"
	logKey := blobs.LogKey(run.ID.String(), job.ID.String(), step.Number)
	if _, err := bs.Append(logKey, []byte(logText)); err != nil {
		t.Fatalf("append log: %v", err)
	}
	if err := st.AppendStepLog(ctx, job.ID, step.Number, logKey, len(logText)); err != nil {
		t.Fatalf("append step log: %v", err)
	}
	exit := 1
	diag := json.RawMessage(`{"kind":"privilege_required","summary":"Step requires privileged runtime capabilities","suggestion":"enable project setting pr_trust=trusted","detail":"internal leak marker"}`)
	if err := st.FinishStep(ctx, job.ID, step.Number, "failure", &exit, diag, json.RawMessage("[]")); err != nil {
		t.Fatalf("finish step: %v", err)
	}
	// Refresh stored steps so LogRef/diagnosis are present.
	jobs, err = st.JobsForRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("reload jobs: %v", err)
	}
	job = jobs[0]
	job.Conclusion = "failure"
	job.Status = "completed"

	var mu sync.Mutex
	var posted map[string]any
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/check-runs"):
			_, _ = w.Write([]byte(`{"check_runs":[]}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/check-runs"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			posted = body
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id": 42}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer ghSrv.Close()

	s := &Server{
		Cfg:   &config.Config{PublicBaseURL: "https://kern.example"},
		Store: st,
		Blobs: bs,
		Log:   zap.NewNop(),
		GH:    &github.Resolver{PAT: github.New(ghSrv.URL, "tok")},
	}
	s.postJobCheck(ctx, run, job, "completed")

	mu.Lock()
	body := posted
	mu.Unlock()
	if body == nil {
		t.Fatal("fake GitHub API received no check-run POST")
	}
	out, _ := body["output"].(map[string]any)
	summary, _ := out["summary"].(string)
	text, _ := out["text"].(string)
	title, _ := out["title"].(string)
	details, _ := body["details_url"].(string)
	external, _ := body["external_id"].(string)
	wantLink := "https://kern.example/runs/" + run.ID.String() + "?job=build&step=2"
	if !strings.Contains(summary, "**Failed step:**") || !strings.Contains(summary, "runtime-verify") ||
		!strings.Contains(summary, "privilege_required") || !strings.Contains(summary, wantLink) {
		t.Fatalf("check summary missing failed-step context:\n%s", summary)
	}
	if strings.Contains(summary, "internal leak marker") {
		t.Fatalf("check summary leaked diagnosis detail:\n%s", summary)
	}
	if !strings.Contains(text, "no new privileges") || !strings.Contains(text, "Logs: "+wantLink) {
		t.Fatalf("check text missing masked excerpt or direct log link:\n%s", text)
	}
	if !strings.Contains(title, "runtime-verify") {
		t.Fatalf("check title = %q, want failed step name", title)
	}
	if details != "https://kern.example/runs/"+run.ID.String() {
		t.Fatalf("details_url = %q", details)
	}
	if external != run.ID.String()+"/build" {
		t.Fatalf("external_id = %q", external)
	}
}
