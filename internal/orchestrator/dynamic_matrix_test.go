package orchestrator

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/workflows"
)

func dynamicMatrixWorkflow(ifLine string) string {
	return `name: Dynamic Matrix
on: push
jobs:
  changes:
    runs-on: ubuntu-latest
    outputs:
      matrix: ${{ steps.plan.outputs.matrix }}
    steps:
      - id: plan
        run: echo ok
  build:
    needs: changes
` + ifLine + `    runs-on: ${{ matrix.os }}
    strategy:
      fail-fast: false
      matrix: ${{ fromJSON(needs.changes.outputs.matrix) }}
    steps:
      - run: echo ${{ matrix.os }} ${{ matrix.go }}
  summary:
    needs: build
    runs-on: ubuntu-latest
    steps:
      - run: echo done
`
}

func dynamicRunFixture(t *testing.T, ctx context.Context, s *store.Store, o *Orchestrator, content string) store.Run {
	t.Helper()
	pid, wid, _ := fixture(t, ctx, s)
	v, err := s.PutWorkflowVersion(ctx, wid, "dyn-"+uuid.NewString(), content, map[string]any{}, true, nil, nil, true)
	if err != nil {
		t.Fatalf("put dynamic workflow version: %v", err)
	}
	run, err := o.StartRun(ctx, params(pid, wid, v.ID, "refs/heads/main"))
	if err != nil {
		t.Fatalf("start run: %v", err)
	}
	if _, err := s.PromoteQueuedRuns(ctx); err != nil {
		t.Fatalf("promote run: %v", err)
	}
	return run
}

func completeJobWithOutputs(t *testing.T, ctx context.Context, s *store.Store, jobID uuid.UUID, conclusion string, outputs map[string]string) {
	t.Helper()
	raw, err := json.Marshal(outputs)
	if err != nil {
		t.Fatal(err)
	}
	tag, err := s.Pool().Exec(ctx, `
		UPDATE jobs SET status = 'completed', conclusion = $2, completed_at = now(), outputs = $3
		WHERE id = $1`, jobID, conclusion, raw)
	if err != nil {
		t.Fatalf("complete job with outputs: %v", err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("complete job with outputs: %d rows", tag.RowsAffected())
	}
}

func jobsForKey(t *testing.T, ctx context.Context, s *store.Store, runID uuid.UUID, jobKey string) []store.Job {
	t.Helper()
	jobs, err := s.JobsForRunNoSteps(ctx, runID)
	if err != nil {
		t.Fatalf("jobs: %v", err)
	}
	var out []store.Job
	for _, j := range jobs {
		if j.JobKey == jobKey {
			out = append(out, j)
		}
	}
	return out
}

func TestAdvanceRunDynamicMatrixExpandsMatrixJobs(t *testing.T) {
	s, ctx := testStore(t)
	var reported []string
	o := newOrch(t, s, &reported)
	o.Compiler = workflows.Compiler{DefaultImage: "ubuntu:24.04"}

	run := dynamicRunFixture(t, ctx, s, o, dynamicMatrixWorkflow(""))
	changes := jobByKey(t, ctx, s, run.ID, "changes")
	buildPlaceholder := jobByKey(t, ctx, s, run.ID, "build")
	if buildPlaceholder.DynamicMatrixExpr == "" || !buildPlaceholder.HasDynamicMatrix() {
		t.Fatalf("build placeholder missing dynamic matrix metadata: %+v", buildPlaceholder)
	}
	if !strings.Contains(buildPlaceholder.DynamicMatrixExpr, "fromJSON(needs.changes.outputs.matrix)") {
		t.Fatalf("dynamic_matrix_expr = %q", buildPlaceholder.DynamicMatrixExpr)
	}

	if err := o.AdvanceRun(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	if got := jobByKey(t, ctx, s, run.ID, "build"); got.Status != "waiting" {
		t.Fatalf("build before changes finish = %s, want waiting", got.Status)
	}

	payload := `[{"os":"ubuntu-latest","go":"1.22"},{"os":"ubuntu-latest","go":"1.23"},{"os":"windows-latest","go":"1.22"}]`
	completeJobWithOutputs(t, ctx, s, changes.ID, "success", map[string]string{"matrix": payload})
	if err := o.AdvanceRun(ctx, run.ID); err != nil {
		t.Fatal(err)
	}

	builds := jobsForKey(t, ctx, s, run.ID, "build")
	if len(builds) != 3 {
		keys := make([]string, len(builds))
		for i, b := range builds {
			keys[i] = b.Key + ":" + b.Status
		}
		t.Fatalf("build jobs = %v, want 3 queued matrix children", keys)
	}
	seen := map[string]bool{}
	for _, b := range builds {
		if b.Key == "build" {
			t.Fatalf("placeholder row was not replaced: %+v", b)
		}
		if b.Status != "queued" {
			t.Fatalf("matrix child %s = %s, want queued", b.Key, b.Status)
		}
		var matrix map[string]any
		if err := json.Unmarshal(b.Matrix, &matrix); err != nil {
			t.Fatalf("child matrix %s: %v", b.Key, err)
		}
		os := matrix["os"]
		seen[os.(string)+"/"+matrix["go"].(string)] = true
		if len(b.RunsOn) != 1 || b.RunsOn[0] != os {
			t.Errorf("child %s runs_on = %v, want [%v]", b.Key, b.RunsOn, os)
		}
	}
	for _, want := range []string{"ubuntu-latest/1.22", "ubuntu-latest/1.23", "windows-latest/1.22"} {
		if !seen[want] {
			t.Errorf("missing expanded matrix member %s; got %v", want, seen)
		}
	}
	if summary := jobByKey(t, ctx, s, run.ID, "summary"); summary.Status != "waiting" {
		t.Fatalf("summary = %s, want waiting for all 3 build children", summary.Status)
	}

	completeJob(t, ctx, s, builds[0].ID, "success")
	completeJob(t, ctx, s, builds[1].ID, "success")
	if err := o.AdvanceRun(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	if summary := jobByKey(t, ctx, s, run.ID, "summary"); summary.Status != "waiting" {
		t.Fatalf("summary after 2/3 matrix children = %s, want waiting", summary.Status)
	}
	completeJob(t, ctx, s, builds[2].ID, "success")
	if err := o.AdvanceRun(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	if summary := jobByKey(t, ctx, s, run.ID, "summary"); summary.Status != "queued" {
		t.Fatalf("summary after all matrix children = %s, want queued", summary.Status)
	}
	completeJob(t, ctx, s, jobByKey(t, ctx, s, run.ID, "summary").ID, "success")
	if err := o.AdvanceRun(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	finished, err := s.Run(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if finished.Status != "completed" || finished.Conclusion != "success" {
		t.Fatalf("run = %s/%s, want completed/success", finished.Status, finished.Conclusion)
	}
}

func TestAdvanceRunDynamicMatrixIfFalseSkipsPlaceholder(t *testing.T) {
	s, ctx := testStore(t)
	var reported []string
	o := newOrch(t, s, &reported)
	o.Compiler = workflows.Compiler{DefaultImage: "ubuntu:24.04"}

	run := dynamicRunFixture(t, ctx, s, o, dynamicMatrixWorkflow("    if: false\n"))
	changes := jobByKey(t, ctx, s, run.ID, "changes")
	completeJobWithOutputs(t, ctx, s, changes.ID, "success", map[string]string{
		"matrix": `[{"os":"ubuntu-latest","go":"1.22"}]`,
	})
	if err := o.AdvanceRun(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	builds := jobsForKey(t, ctx, s, run.ID, "build")
	if len(builds) != 1 {
		t.Fatalf("build jobs = %d, want the single skipped placeholder", len(builds))
	}
	if builds[0].Status != "skipped" || builds[0].Conclusion != "skipped" {
		t.Fatalf("build placeholder = %s/%s, want skipped", builds[0].Status, builds[0].Conclusion)
	}
	if strings.Contains(builds[0].Error, "dynamic matrix") {
		t.Fatalf("if: false should skip before matrix expansion, error = %q", builds[0].Error)
	}
}

func TestAdvanceRunDynamicMatrixAlwaysAfterFailedNeed(t *testing.T) {
	s, ctx := testStore(t)
	var reported []string
	o := newOrch(t, s, &reported)
	o.Compiler = workflows.Compiler{DefaultImage: "ubuntu:24.04"}

	run := dynamicRunFixture(t, ctx, s, o, dynamicMatrixWorkflow("    if: always()\n"))
	changes := jobByKey(t, ctx, s, run.ID, "changes")
	completeJobWithOutputs(t, ctx, s, changes.ID, "failure", map[string]string{
		"matrix": `[{"os":"ubuntu-latest","go":"1.22"},{"os":"ubuntu-latest","go":"1.23"}]`,
	})
	if err := o.AdvanceRun(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	builds := jobsForKey(t, ctx, s, run.ID, "build")
	if len(builds) != 2 {
		t.Fatalf("build jobs = %d, want 2 expanded children after always()", len(builds))
	}
	for _, b := range builds {
		if b.Status != "queued" {
			t.Fatalf("child %s = %s, want queued even when need failed under always()", b.Key, b.Status)
		}
	}
}

func TestAdvanceRunDynamicMatrixInvalidFailsPlaceholder(t *testing.T) {
	cases := map[string]struct {
		outputs string
		wantErr string
	}{
		"invalid json": {outputs: `not-json`, wantErr: "fromJSON"},
		"empty array":  {outputs: `[]`, wantErr: "zero jobs"},
		"over 256 cap": {
			outputs: `{"a":[1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17],"b":[1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17]}`,
			wantErr: "256",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s, ctx := testStore(t)
			var reported []string
			o := newOrch(t, s, &reported)
			o.Compiler = workflows.Compiler{DefaultImage: "ubuntu:24.04"}

			run := dynamicRunFixture(t, ctx, s, o, dynamicMatrixWorkflow(""))
			changes := jobByKey(t, ctx, s, run.ID, "changes")
			completeJobWithOutputs(t, ctx, s, changes.ID, "success", map[string]string{"matrix": tc.outputs})
			if err := o.AdvanceRun(ctx, run.ID); err != nil {
				t.Fatal(err)
			}
			builds := jobsForKey(t, ctx, s, run.ID, "build")
			if len(builds) != 1 {
				t.Fatalf("build jobs = %d, want one failed placeholder", len(builds))
			}
			b := builds[0]
			if b.Status != "completed" || b.Conclusion != "failure" {
				t.Fatalf("build placeholder = %s/%s, want completed/failure", b.Status, b.Conclusion)
			}
			if !strings.Contains(b.Error, "dynamic matrix") || !strings.Contains(b.Error, tc.wantErr) {
				t.Fatalf("placeholder error = %q, want dynamic matrix + %q", b.Error, tc.wantErr)
			}
			if summary := jobByKey(t, ctx, s, run.ID, "summary"); summary.Status != "skipped" {
				t.Fatalf("summary = %s, want skipped after failed dynamic matrix", summary.Status)
			}
			finished, err := s.Run(ctx, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if finished.Status != "completed" || finished.Conclusion != "failure" {
				t.Fatalf("run = %s/%s, want completed/failure", finished.Status, finished.Conclusion)
			}
		})
	}
}
