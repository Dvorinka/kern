package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/dvorinka/kern/internal/store"
)

func TestStepLogsSynthesizedCanceledSkippedOffsets(t *testing.T) {
	ctx, st, s, owner, suffix := newMCPDBTestServer(t)
	proj, err := st.CreateProject(ctx, owner.OrgID, "steplog-"+suffix, "Step Log", "", "", "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, err := st.UpsertWorkflow(ctx, proj.ID, ".github/workflows/ci.yml", "CI")
	if err != nil {
		t.Fatalf("workflow: %v", err)
	}
	ver, err := st.PutWorkflowVersion(ctx, wf.ID, "sha-"+suffix, "on: push", nil, true, nil, nil, true)
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	run, err := st.CreateRun(ctx, store.CreateRunParams{
		ProjectID: proj.ID, WorkflowID: wf.ID, WorkflowVersionID: ver.ID,
		Event: "workflow_dispatch", Ref: "refs/heads/main", SHA: "sha-" + suffix,
	}, []store.JobSeed{{
		Key: "build", JobKey: "build", Name: "build", Needs: []string{}, RunsOn: []string{"linux"},
		Steps: []store.StepSeed{{Key: "s1", Name: "Build"}},
	}})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	jobs, err := st.JobsForRun(ctx, run.ID)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs: %v len=%d", err, len(jobs))
	}
	steps, err := st.StepsForJob(ctx, jobs[0].ID)
	if err != nil || len(steps) != 1 {
		t.Fatalf("steps: %v len=%d", err, len(steps))
	}
	stepID := steps[0].ID

	call := func() (string, int64, int64) {
		t.Helper()
		gin.SetMode(gin.TestMode)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/steps/"+stepID.String()+"/logs", nil)
		c.Params = gin.Params{{Key: "stepID", Value: stepID.String()}}
		c.Set(ctxUser, owner)
		c.Set(ctxAuthKind, "session")
		s.stepLogs(c)
		if w.Code != http.StatusOK {
			t.Fatalf("stepLogs status = %d body=%s", w.Code, w.Body.String())
		}
		var resp struct {
			Text       string `json:"text"`
			NextOffset int64  `json:"next_offset"`
			Size       int64  `json:"size"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v body=%s", err, w.Body.String())
		}
		return resp.Text, resp.NextOffset, resp.Size
	}

	for _, tc := range []struct {
		conclusion string
		jobErr     string
		want       string
	}{
		{"cancelled", "cancelled by operator", "KERN: step cancelled - cancelled by operator\n"},
		{"cancelled", "", "KERN: step cancelled\n"},
		{"skipped", "upstream build failed", "KERN: step skipped - upstream build failed\n"},
	} {
		if _, err := st.Pool().Exec(ctx, `UPDATE steps
			SET status = $2, conclusion = $2, log_ref = '', log_bytes = 0 WHERE id = $1`,
			stepID, tc.conclusion); err != nil {
			t.Fatalf("update step: %v", err)
		}
		if _, err := st.Pool().Exec(ctx, `UPDATE jobs SET error = $2 WHERE id = $1`,
			jobs[0].ID, tc.jobErr); err != nil {
			t.Fatalf("update job: %v", err)
		}
		text, next, size := call()
		if text != tc.want {
			t.Fatalf("%s text = %q, want %q", tc.conclusion, text, tc.want)
		}
		if size != int64(len(tc.want)) || next != size {
			t.Fatalf("%s next_offset=%d size=%d, want both %d (no false truncation)",
				tc.conclusion, next, size, len(tc.want))
		}
	}
}
