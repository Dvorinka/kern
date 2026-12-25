package orchestrator

import (
	"testing"

	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/workflows"
)

func jobConcurrencyWorkflow() string {
	return `name: Job Concurrency
on: push
jobs:
  plan:
    runs-on: ubuntu-latest
    outputs:
      env: ${{ steps.out.outputs.env }}
      cancel: ${{ steps.out.outputs.cancel }}
    steps:
      - id: out
        run: echo ok
  build:
    needs: plan
    runs-on: ubuntu-latest
    concurrency:
      group: deploy-${{ github.ref_name }}-${{ needs.plan.outputs.env }}-${{ vars.channel }}-${{ matrix.os }}
      cancel-in-progress: ${{ needs.plan.outputs.cancel == 'true' }}
    strategy:
      max-parallel: 2
      matrix:
        os: [linux, mac]
    steps:
      - run: echo ${{ matrix.os }}
`
}

func TestAdvanceRunResolvesJobConcurrencyAtEnqueue(t *testing.T) {
	s, ctx := testStore(t)
	var reported []string
	o := newOrch(t, s, &reported)
	o.Compiler = workflows.Compiler{DefaultImage: "ubuntu:24.04"}

	pid, wid, _ := fixture(t, ctx, s)
	if err := s.UpsertVar(ctx, pid, "channel", "stable"); err != nil {
		t.Fatalf("upsert var: %v", err)
	}
	v, err := s.PutWorkflowVersion(ctx, wid, "jc-"+uuid.NewString(), jobConcurrencyWorkflow(),
		map[string]any{}, true, nil, nil, true)
	if err != nil {
		t.Fatalf("put version: %v", err)
	}
	run, err := o.StartRun(ctx, params(pid, wid, v.ID, "refs/heads/main"))
	if err != nil {
		t.Fatalf("start run: %v", err)
	}
	if _, err := s.PromoteQueuedRuns(ctx); err != nil {
		t.Fatalf("promote: %v", err)
	}
	if err := o.AdvanceRun(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	plan := jobByKey(t, ctx, s, run.ID, "plan")
	completeJobWithOutputs(t, ctx, s, plan.ID, "success", map[string]string{"env": "prod", "cancel": "true"})
	if err := o.AdvanceRun(ctx, run.ID); err != nil {
		t.Fatal(err)
	}

	builds := jobsForKey(t, ctx, s, run.ID, "build")
	if len(builds) != 2 {
		t.Fatalf("build jobs = %d, want 2 matrix children", len(builds))
	}
	want := map[string]string{
		"build (os: linux)": "deploy-main-prod-stable-linux",
		"build (os: mac)":   "deploy-main-prod-stable-mac",
	}
	for _, b := range builds {
		if b.Status != "queued" {
			t.Fatalf("%s status = %s, want queued", b.Key, b.Status)
		}
		if b.MaxParallel != 2 || b.MatrixGroup != "build" {
			t.Fatalf("%s max_parallel=%d matrix_group=%q, want 2/build", b.Key, b.MaxParallel, b.MatrixGroup)
		}
		if b.ConcurrencyGroup != want[b.Key] {
			t.Fatalf("%s concurrency_group = %q, want %q", b.Key, b.ConcurrencyGroup, want[b.Key])
		}
		if !b.CancelInProgress {
			t.Fatalf("%s cancel_in_progress = false, want true", b.Key)
		}
		if b.ConcurrencyGroupExpr == "" || b.ConcurrencyCancelExpr == "" {
			t.Fatalf("%s raw concurrency templates not preserved: group=%q cancel=%q",
				b.Key, b.ConcurrencyGroupExpr, b.ConcurrencyCancelExpr)
		}
	}
}

func TestAdvanceRunDynamicMatrixChildrenCarryConcurrencyAndMaxParallel(t *testing.T) {
	s, ctx := testStore(t)
	var reported []string
	o := newOrch(t, s, &reported)
	o.Compiler = workflows.Compiler{DefaultImage: "ubuntu:24.04"}

	content := `name: Dynamic Concurrency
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
    runs-on: ubuntu-latest
    concurrency:
      group: dyn-${{ matrix.os }}
      cancel-in-progress: true
    strategy:
      max-parallel: 2
      matrix: ${{ fromJSON(needs.changes.outputs.matrix) }}
    steps:
      - run: echo ${{ matrix.os }}
`
	run := dynamicRunFixture(t, ctx, s, o, content)
	changes := jobByKey(t, ctx, s, run.ID, "changes")
	completeJobWithOutputs(t, ctx, s, changes.ID, "success", map[string]string{
		"matrix": `[{"os":"linux"},{"os":"mac"},{"os":"windows"}]`,
	})
	if err := o.AdvanceRun(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	builds := jobsForKey(t, ctx, s, run.ID, "build")
	if len(builds) != 3 {
		t.Fatalf("build jobs = %d, want 3 dynamic children", len(builds))
	}
	for _, b := range builds {
		if b.Status != "queued" {
			t.Fatalf("%s status = %s, want queued", b.Key, b.Status)
		}
		if b.MaxParallel != 2 || b.MatrixGroup != "build" {
			t.Fatalf("%s max_parallel=%d matrix_group=%q, want 2/build", b.Key, b.MaxParallel, b.MatrixGroup)
		}
		if b.ConcurrencyGroup == "" || b.ConcurrencyGroupExpr == "" {
			t.Fatalf("%s missing dynamic concurrency: group=%q expr=%q",
				b.Key, b.ConcurrencyGroup, b.ConcurrencyGroupExpr)
		}
		if !b.CancelInProgress {
			t.Fatalf("%s cancel_in_progress = false, want true", b.Key)
		}
	}
}
