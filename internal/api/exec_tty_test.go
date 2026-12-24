package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/store"
)

func TestExecTTYCreateResizeAndTrustGate(t *testing.T) {
	st, ctx, _ := openHATestStore(t)
	user, token := bootstrapHAUser(t, ctx, st, "exec-tty", "exec-pass-123456")
	srv, router := newHATestServer(t, st, nil, nil, nil, nil)
	_ = srv

	slug := "exec-tty-" + uuid.NewString()[:8]
	p, err := st.CreateProject(ctx, user.OrgID, slug, "Exec TTY", "", "acme/"+slug, "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, err := st.UpsertWorkflow(ctx, p.ID, ".github/workflows/ci.yml", "CI")
	if err != nil {
		t.Fatalf("workflow: %v", err)
	}
	v, err := st.PutWorkflowVersion(ctx, wf.ID, "sha", "name: CI", map[string]any{}, true, nil, nil, true)
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	runner, err := st.RegisterRunner(ctx, store.RegisterRunnerParams{
		OrgID: user.OrgID, Name: "tty-runner-" + uuid.NewString()[:6], Hostname: "tty",
		OS: "linux", Arch: "amd64", Labels: []string{"ubuntu-latest"}, TokenHash: "h-tty-" + uuid.NewString(), Executor: "docker",
	})
	if err != nil {
		t.Fatalf("runner: %v", err)
	}
	newRun := func(trust string) store.Job {
		t.Helper()
		run, err := st.CreateRun(ctx, store.CreateRunParams{
			ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: v.ID,
			Event: "push", Ref: "refs/heads/main", SHA: "abc", TrustLevel: trust,
		}, []store.JobSeed{{
			Key: "build", JobKey: "build", Name: "Build", Needs: []string{},
			RunsOn: []string{"ubuntu-latest"}, Image: "ubuntu:24.04", TimeoutSeconds: 600,
		}})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		jobs, err := st.JobsForRun(ctx, run.ID)
		if err != nil || len(jobs) != 1 {
			t.Fatalf("jobs: %v", err)
		}
		if _, err := st.Pool().Exec(ctx, `
			UPDATE jobs SET status = 'in_progress', runner_id = $2, started_at = now() WHERE id = $1`,
			jobs[0].ID, runner.ID); err != nil {
			t.Fatalf("mark running: %v", err)
		}
		return jobs[0]
	}

	// Line mode remains the default when tty is omitted.
	job := newRun("trusted")
	w := haRequest(router, http.MethodPost, "/api/v1/jobs/"+job.ID.String()+"/exec", token,
		[]byte(`{"command":"echo hi"}`))
	if w.Code != http.StatusCreated {
		t.Fatalf("line-mode create status = %d body=%s", w.Code, w.Body.String())
	}
	if got := decodeExecFlag(t, w.Body.Bytes(), "tty"); got {
		t.Fatal("line-mode exec unexpectedly tty=true")
	}

	// tty=true carries the flag and supports resize.
	w = haRequest(router, http.MethodPost, "/api/v1/jobs/"+job.ID.String()+"/exec", token,
		[]byte(`{"interactive":true,"tty":true}`))
	if w.Code != http.StatusCreated {
		t.Fatalf("tty create status = %d body=%s", w.Code, w.Body.String())
	}
	execID := decodeExecString(t, w.Body.Bytes(), "id")
	if !decodeExecFlag(t, w.Body.Bytes(), "tty") {
		t.Fatal("tty create did not persist tty=true")
	}
	w = haRequest(router, http.MethodPost, "/api/v1/exec/"+execID+"/resize", token, []byte(`{"cols":132,"rows":44}`))
	if w.Code != http.StatusOK {
		t.Fatalf("resize status = %d body=%s", w.Code, w.Body.String())
	}
	w = haRequest(router, http.MethodGet, "/api/v1/exec/"+execID, token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("get exec status = %d body=%s", w.Code, w.Body.String())
	}
	if cols := decodeExecInt(t, w.Body.Bytes(), "tty_cols"); cols != 132 {
		t.Fatalf("tty_cols = %d, want 132", cols)
	}
	if rows := decodeExecInt(t, w.Body.Bytes(), "tty_rows"); rows != 44 {
		t.Fatalf("tty_rows = %d, want 44", rows)
	}
	w = haRequest(router, http.MethodPost, "/api/v1/exec/"+execID+"/resize", token, []byte(`{"cols":0,"rows":44}`))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid resize status = %d, want 400", w.Code)
	}
	// Finished sessions cannot be resized.
	_ = st.CancelExec(ctx, uuid.MustParse(execID))
	w = haRequest(router, http.MethodPost, "/api/v1/exec/"+execID+"/resize", token, []byte(`{"cols":100,"rows":30}`))
	if w.Code != http.StatusConflict {
		t.Fatalf("finished resize status = %d, want 409 body=%s", w.Code, w.Body.String())
	}

	// Untrusted (fork/pull_request) and deployment runs stay refused.
	for _, trust := range []string{"fork", "pull_request", "deployment"} {
		j := newRun(trust)
		w = haRequest(router, http.MethodPost, "/api/v1/jobs/"+j.ID.String()+"/exec", token,
			[]byte(`{"interactive":true,"tty":true}`))
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s exec status = %d, want 403 body=%s", trust, w.Code, w.Body.String())
		}
	}
}
