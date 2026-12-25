package orchestrator

// Release tags are the fleet-utilization regression shape from the v0.22.1
// migration investigation: a push-triggered workflow limited to v* tags and
// GitHub-style self-hosted labels must seed onto KERN without translation.

import (
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/store"
)

const releaseTagWorkflow = `name: Release
on:
  push:
    tags: ["v*"]
jobs:
  binaries:
    runs-on: [self-hosted, linux, x64]
    steps:
      - run: echo release
`

func TestTagPushSeedsSelfHostedReleaseJob(t *testing.T) {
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
	wf, err := s.UpsertWorkflow(ctx, p.ID, ".github/workflows/release.yml", "Release")
	if err != nil {
		t.Fatalf("workflow: %v", err)
	}
	v, err := s.PutWorkflowVersion(ctx, wf.ID, "release-sha", releaseTagWorkflow, map[string]any{}, true, nil, nil, true)
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	run, err := o.StartRun(ctx, store.CreateRunParams{
		ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: v.ID,
		Event: "push", Ref: "refs/tags/v0.22.1", SHA: "771a5a930ab9b68e936004fb2cf5f323550b2847",
		TrustLevel: "trusted",
	})
	if err != nil {
		t.Fatalf("start tag release run: %v", err)
	}
	job := jobByKey(t, ctx, s, run.ID, "binaries")
	want := []string{"self-hosted", "linux", "x64"}
	if !reflect.DeepEqual(job.RunsOn, want) {
		t.Fatalf("runs_on = %v, want %v", job.RunsOn, want)
	}
	if run.Ref != "refs/tags/v0.22.1" || run.Event != "push" {
		t.Fatalf("run ref/event = %q/%q", run.Ref, run.Event)
	}
}
