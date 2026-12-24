package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/workflows"
)

const reusableCalledWorkflow = `on:
  workflow_call:
    inputs:
      env:
        required: true
jobs:
  work:
    runs-on: ubuntu-latest
    steps:
      - run: echo ${{ inputs.env }}
`

func startCompiledRun(t *testing.T, ctx context.Context, s *store.Store, o *Orchestrator, content string, p store.CreateRunParams) store.Run {
	t.Helper()
	pid, wid, _ := fixture(t, ctx, s)
	cc := o.Compiler
	cc.Resolve = func(ref string) (string, error) {
		if ref == "./.github/workflows/called.yml" {
			return reusableCalledWorkflow, nil
		}
		return "", errors.New("unknown reusable workflow " + ref)
	}
	res, err := workflows.Compile(content, cc)
	if err != nil || !res.Valid || res.Plan == nil {
		t.Fatalf("compile workflow: err=%v valid=%v diags=%+v", err, res.Valid, res.Diagnostics)
	}
	v, err := s.PutWorkflowVersion(ctx, wid, "reusable-"+uuid.NewString(), content,
		res.Plan, true, res.Diagnostics, res.Deps, true)
	if err != nil {
		t.Fatalf("put workflow version: %v", err)
	}
	p.ProjectID, p.WorkflowID, p.WorkflowVersionID = pid, wid, v.ID
	if p.Event == "" {
		p.Event = "push"
	}
	if p.Ref == "" {
		p.Ref = "refs/heads/main"
	}
	if p.SHA == "" {
		p.SHA = "abc"
	}
	if p.TrustLevel == "" {
		p.TrustLevel = "trusted"
	}
	run, err := o.StartRun(ctx, p)
	if err != nil {
		t.Fatalf("start run: %v", err)
	}
	if _, err := s.PromoteQueuedRuns(ctx); err != nil {
		t.Fatalf("promote run: %v", err)
	}
	return run
}

func TestReusableCallerFailureAndCancelPropagate(t *testing.T) {
	for _, conclusion := range []string{"failure", "cancelled"} {
		t.Run(conclusion, func(t *testing.T) {
			s, ctx := testStore(t)
			var reported []string
			o := newOrch(t, s, &reported)
			o.Compiler = workflows.Compiler{DefaultImage: "ubuntu:24.04"}

			run := startCompiledRun(t, ctx, s, o, `name: Reusable
on: push
jobs:
  call:
    uses: ./.github/workflows/called.yml
    with:
      env: prod
  after:
    needs: call
    if: always() && needs.call.result == '`+conclusion+`'
    runs-on: ubuntu-latest
    steps:
      - run: echo ${{ needs.call.result }}
`, store.CreateRunParams{})

			if err := o.AdvanceRun(ctx, run.ID); err != nil {
				t.Fatal(err)
			}
			callee := jobByKey(t, ctx, s, run.ID, "call/work")
			completeJob(t, ctx, s, callee.ID, conclusion)
			if err := o.AdvanceRun(ctx, run.ID); err != nil {
				t.Fatal(err)
			}
			boundary := jobByKey(t, ctx, s, run.ID, "call")
			if conclusion == "failure" && (boundary.Status != "completed" || boundary.Conclusion != "failure") {
				t.Fatalf("boundary = %s/%s, want completed/failure", boundary.Status, boundary.Conclusion)
			}
			if conclusion == "cancelled" && (boundary.Status != "cancelled" || boundary.Conclusion != "cancelled") {
				t.Fatalf("boundary = %s/%s, want cancelled/cancelled", boundary.Status, boundary.Conclusion)
			}
			after := jobByKey(t, ctx, s, run.ID, "after")
			if after.Status != "queued" {
				t.Fatalf("after status = %s, want queued (needs.call.result=%s)", after.Status, conclusion)
			}
		})
	}
}

func TestStartRunReusableCallerMatrixAndConcurrency(t *testing.T) {
	s, ctx := testStore(t)
	var reported []string
	o := newOrch(t, s, &reported)
	o.Compiler = workflows.Compiler{DefaultImage: "ubuntu:24.04"}

	run := startCompiledRun(t, ctx, s, o, `name: Reusable Matrix
on: push
jobs:
  call:
    strategy:
      matrix:
        env: [dev, prod]
    uses: ./.github/workflows/called.yml
    with:
      env: ${{ matrix.env }}
    concurrency:
      group: deploy-${{ matrix.env }}
      cancel-in-progress: true
  after:
    needs: call
    runs-on: ubuntu-latest
    steps:
      - run: echo ${{ needs.call.result }}
`, store.CreateRunParams{})

	jobs, err := s.JobsForRunNoSteps(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var boundaries, called int
	for _, j := range jobs {
		switch {
		case j.JobKey == "call" && j.Boundary:
			boundaries++
			if j.ConcurrencyGroupExpr == "" {
				t.Fatalf("boundary %s missing concurrency", j.Key)
			}
		case j.JobKey == "call_0_work" || j.JobKey == "call_1_work":
			called++
			if j.ConcurrencyGroup == "" && j.ConcurrencyGroupExpr == "" {
				// concurrency_group is resolved by AdvanceRun; the raw template is persisted.
				t.Fatalf("called job %s missing concurrency template: %+v", j.Key, j)
			}
		}
	}
	if boundaries != 2 || called != 2 {
		t.Fatalf("boundary jobs=%d called jobs=%d, want 2/2", boundaries, called)
	}
	if err := o.AdvanceRun(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	jobs, err = s.JobsForRunNoSteps(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	groups := map[string]bool{}
	for _, j := range jobs {
		if strings.HasPrefix(j.JobKey, "call_") && strings.HasSuffix(j.JobKey, "_work") {
			if j.Status != "queued" {
				t.Fatalf("%s status = %s, want queued", j.Key, j.Status)
			}
			groups[j.ConcurrencyGroup] = true
		}
	}
	if !groups["deploy-dev"] || !groups["deploy-prod"] {
		t.Fatalf("resolved caller matrix concurrency groups = %v", groups)
	}
}

func TestStartRunDispatchInputDefaultsAndRequired(t *testing.T) {
	s, ctx := testStore(t)
	var reported []string
	o := newOrch(t, s, &reported)
	o.Compiler = workflows.Compiler{DefaultImage: "ubuntu:24.04"}

	content := `name: Dispatch
on:
  workflow_dispatch:
    inputs:
      env:
        default: staging
      target:
        required: true
jobs:
  build:
    runs-on: ${{ inputs.env }}
    steps:
      - run: echo ${{ inputs.target }}
`
	run := startCompiledRun(t, ctx, s, o, content, store.CreateRunParams{
		Event:  "workflow_dispatch",
		Inputs: map[string]any{"target": "prod"},
	})
	job := jobByKey(t, ctx, s, run.ID, "build")
	if len(job.RunsOn) != 1 || job.RunsOn[0] != "staging" {
		t.Fatalf("runs_on = %v, want default input staging", job.RunsOn)
	}
	inputs, err := job.InputsMap()
	if err != nil {
		t.Fatal(err)
	}
	if inputs["env"] != "staging" || inputs["target"] != "prod" {
		t.Fatalf("job inputs = %#v, want env=staging target=prod", inputs)
	}

	// Reuse the same compiled fixture shape with the required input omitted.
	pid, wid, _ := fixture(t, ctx, s)
	cc := o.Compiler
	res, err := workflows.Compile(content, cc)
	if err != nil || !res.Valid {
		t.Fatalf("compile dispatch workflow: %v %+v", err, res.Diagnostics)
	}
	v, err := s.PutWorkflowVersion(ctx, wid, "dispatch-required-"+uuid.NewString(), content,
		res.Plan, true, res.Diagnostics, res.Deps, true)
	if err != nil {
		t.Fatal(err)
	}
	_, err = o.StartRun(ctx, store.CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: v.ID,
		Event: "workflow_dispatch", Ref: "refs/heads/main", SHA: "abc", TrustLevel: "trusted",
	})
	var inputErr *workflows.DispatchInputError
	if !errors.As(err, &inputErr) || len(inputErr.Inputs) != 1 || inputErr.Inputs[0] != "target" {
		t.Fatalf("missing required input error = %v, want DispatchInputError for target", err)
	}
}
