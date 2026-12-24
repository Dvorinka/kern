package orchestrator

// Dispatch-inputs tests hit PostgreSQL like the rest of the advance suite:
// KERN_TEST_DATABASE_URL must name a throwaway database containing kern_test.

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/store"
)

const dispatchInputsWf = `name: IT
on: workflow_dispatch
jobs:
  build:
    runs-on: ${{ inputs.runner }}
    steps:
      - run: echo hi
`

func dispatchFixture(t *testing.T, ctx context.Context, s *store.Store) store.CreateRunParams {
	t.Helper()
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatalf("org: %v", err)
	}
	p, err := s.CreateProject(ctx, org.ID, "it-"+uuid.NewString()[:8], "it", "", "it/repo", "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, err := s.UpsertWorkflow(ctx, p.ID, ".github/workflows/it.yml", "IT")
	if err != nil {
		t.Fatalf("workflow: %v", err)
	}
	v, err := s.PutWorkflowVersion(ctx, wf.ID, "deadbeef", dispatchInputsWf, map[string]any{}, true, nil, nil, true)
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	return params(p.ID, wf.ID, v.ID, "refs/heads/main")
}

func TestDispatchInputsResolveRunsOn(t *testing.T) {
	s, ctx := testStore(t)
	var reported []string
	o := newOrch(t, s, &reported)

	p := dispatchFixture(t, ctx, s)
	p.Inputs = map[string]any{"runner": "windows-runner"}
	run, err := o.StartRun(ctx, p)
	if err != nil {
		t.Fatalf("start run: %v", err)
	}
	job := jobByKey(t, ctx, s, run.ID, "build")
	if len(job.RunsOn) != 1 || job.RunsOn[0] != "windows-runner" {
		t.Fatalf("runs_on = %v, want [windows-runner]", job.RunsOn)
	}
	inputs, err := job.InputsMap()
	if err != nil {
		t.Fatalf("inputs map: %v", err)
	}
	if inputs["runner"] != "windows-runner" {
		t.Fatalf("inputs[runner] = %q, want windows-runner", inputs["runner"])
	}
}

// A runs-on expression that resolves to an empty label list produces a job
// no runner can ever claim — the seed must fail instead of queueing it.
func TestZeroLabelJobFailsSeed(t *testing.T) {
	s, ctx := testStore(t)
	var reported []string
	o := newOrch(t, s, &reported)

	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatalf("org: %v", err)
	}
	p, err := s.CreateProject(ctx, org.ID, "it-"+uuid.NewString()[:8], "it", "", "it/repo", "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, err := s.UpsertWorkflow(ctx, p.ID, ".github/workflows/it.yml", "IT")
	if err != nil {
		t.Fatalf("workflow: %v", err)
	}
	v, err := s.PutWorkflowVersion(ctx, wf.ID, "deadbeef", `name: IT
on: push
jobs:
  build:
    runs-on: ${{ matrix.ro }}
    strategy:
      matrix:
        ro: [[], []]
    steps:
      - run: echo hi
`, map[string]any{}, true, nil, nil, true)
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	if _, err := o.StartRun(ctx, params(p.ID, wf.ID, v.ID, "refs/heads/main")); err == nil {
		t.Fatal("start run should fail on a zero-label job")
	} else if !strings.Contains(err.Error(), "runs-on") {
		t.Fatalf("error should name runs-on, got %v", err)
	}
}

func TestDispatchInputsLeaveUnresolvedLiteral(t *testing.T) {
	s, ctx := testStore(t)
	var reported []string
	o := newOrch(t, s, &reported)

	p := dispatchFixture(t, ctx, s)
	run, err := o.StartRun(ctx, p)
	if err != nil {
		t.Fatalf("start run: %v", err)
	}
	job := jobByKey(t, ctx, s, run.ID, "build")
	if len(job.RunsOn) != 1 || job.RunsOn[0] != "${{ inputs.runner }}" {
		t.Fatalf("runs_on = %v, want literal expr", job.RunsOn)
	}
}
