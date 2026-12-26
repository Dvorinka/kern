package store

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func seedComparisonRun(t *testing.T, ctx context.Context, s *Store, p CreateRunParams, conclusion string, createdAt time.Time) (Run, Job, Step) {
	t.Helper()
	run, err := s.CreateRun(ctx, CreateRunParams{
		ProjectID: p.ProjectID, WorkflowID: p.WorkflowID, WorkflowVersionID: p.WorkflowVersionID,
		Event: p.Event, Ref: p.Ref, SHA: uuid.NewString()[:8], TrustLevel: "trusted",
	}, []JobSeed{{
		Key: "build", JobKey: "build", Name: "build", RunsOn: []string{"ubuntu-latest"},
		Needs: []string{}, Image: "ubuntu:24.04", TimeoutSeconds: 3600,
		Steps: []StepSeed{{Key: "test", Name: "Test"}},
	}})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	jobs, err := s.JobsForRun(ctx, run.ID)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs: %v %d", err, len(jobs))
	}
	steps, err := s.StepsForJob(ctx, jobs[0].ID)
	if err != nil || len(steps) != 1 {
		t.Fatalf("steps: %v %d", err, len(steps))
	}
	job := jobs[0]
	step := steps[0]
	if _, err := s.pool.Exec(ctx, `
		UPDATE workflow_runs SET status='completed', conclusion=$2,
		       started_at = $3::timestamptz, completed_at = $3::timestamptz + interval '10 seconds',
		       created_at = $3::timestamptz
		WHERE id = $1`, run.ID, conclusion, createdAt); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE jobs SET status='completed', conclusion=$2, classification=$3,
		       started_at = $4::timestamptz, completed_at = $4::timestamptz + interval '9 seconds'
		WHERE id = $1`, job.ID, conclusion,
		map[bool]string{true: "compile_error", false: ""}[conclusion == "failure"], createdAt); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE steps SET status='completed', conclusion=$2
		WHERE id = $1`, step.ID, conclusion); err != nil {
		t.Fatal(err)
	}
	run, _ = s.Run(ctx, run.ID)
	return run, job, step
}

func TestPreviousGreenRunAndSimilarFailures(t *testing.T) {
	s, ctx := testStore(t)
	org, _ := s.FirstOrg(ctx)
	pid, wid, vid := fixture(t, ctx, s)
	params := CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
	}
	// Seed relative to now so SimilarFailures' 30-day window does not rot.
	base := time.Now().UTC().Add(-5 * 24 * time.Hour)
	green1, _, _ := seedComparisonRun(t, ctx, s, params, "success", base)
	green2, _, _ := seedComparisonRun(t, ctx, s, params, "success", base.Add(24*time.Hour))
	fail, _, _ := seedComparisonRun(t, ctx, s, params, "failure", base.Add(48*time.Hour))
	current, _, _ := seedComparisonRun(t, ctx, s, params, "failure", base.Add(72*time.Hour))

	prev, err := s.PreviousGreenRun(ctx, org.ID, pid, wid, "refs/heads/main", current.CreatedAt)
	if err != nil {
		t.Fatalf("PreviousGreenRun: %v", err)
	}
	if prev.ID != green2.ID {
		t.Fatalf("previous green = %s, want %s (older %s)", prev.ID, green2.ID, green1.ID)
	}
	// A different ref/branch has no baseline.
	if _, err := s.PreviousGreenRun(ctx, org.ID, pid, wid, "refs/heads/other", current.CreatedAt); err == nil {
		t.Fatal("different ref returned a baseline")
	}
	// A different project workflow does not inherit another project's green run.
	pid2, wid2, vid2 := fixture(t, ctx, s)
	if _, err := s.PreviousGreenRun(ctx, org.ID, pid2, wid2, "refs/heads/main", time.Now()); err == nil {
		t.Fatal("different project returned a baseline")
	}
	_ = vid2

	similar, err := s.SimilarFailures(ctx, org.ID, pid, current.ID, "compile_error", "Test", 5)
	if err != nil {
		t.Fatalf("SimilarFailures: %v", err)
	}
	if len(similar) != 1 || similar[0].RunID != fail.ID || similar[0].FailureStep != "Test" {
		t.Fatalf("similar failures = %+v, want run %s", similar, fail.ID)
	}
	// Excluding a run never returns itself; the other failure in the same
	// project is still returned.
	similar, err = s.SimilarFailures(ctx, org.ID, pid, fail.ID, "compile_error", "Test", 5)
	if err != nil || len(similar) != 1 || similar[0].RunID != current.ID {
		t.Fatalf("self excluded similar = %+v err=%v, want run %s", similar, err, current.ID)
	}
}
