package store

import (
	"fmt"
	"testing"

	"github.com/google/uuid"
)

// ActiveRunIDs is the scheduler's per-tick work list: only runs that can make
// progress (a waiting job to gate/queue, or all jobs terminal so the run can
// finalize) belong in it. Runs with only queued/in_progress or approval-held
// jobs stay out so a backlog cannot amplify every 2s tick into N AdvanceRuns.
func TestActiveRunIDsOnlyAdvanceableRuns(t *testing.T) {
	s, ctx := testStore(t)
	pid, wid, vid := fixture(t, ctx, s)

	mk := func(runStatus string, jobStatuses ...string) uuid.UUID {
		t.Helper()
		seeds := make([]JobSeed, len(jobStatuses))
		for i := range jobStatuses {
			seeds[i] = JobSeed{
				Key: fmt.Sprintf("j%d", i), JobKey: fmt.Sprintf("j%d", i),
				RunsOn: []string{"ubuntu-latest"}, Needs: []string{},
				Image: "ubuntu:24.04", TimeoutSeconds: 3600,
			}
		}
		run, err := s.CreateRun(ctx, CreateRunParams{
			ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
			Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
		}, seeds)
		if err != nil {
			t.Fatalf("create run: %v", err)
		}
		if _, err := s.pool.Exec(ctx, `UPDATE workflow_runs SET status = $2 WHERE id = $1`, run.ID, runStatus); err != nil {
			t.Fatalf("set run status: %v", err)
		}
		jobs, err := s.JobsForRun(ctx, run.ID)
		if err != nil || len(jobs) != len(jobStatuses) {
			t.Fatalf("jobs: %v n=%d", err, len(jobs))
		}
		for i, status := range jobStatuses {
			if _, err := s.pool.Exec(ctx, `UPDATE jobs SET status = $2 WHERE id = $1`, jobs[i].ID, status); err != nil {
				t.Fatalf("set job status: %v", err)
			}
		}
		return run.ID
	}

	waiting := mk("in_progress", "waiting")
	mixed := mk("in_progress", "waiting", "queued")
	queued := mk("in_progress", "queued")
	running := mk("in_progress", "in_progress")
	allDone := mk("in_progress", "completed")
	approvalHeld := mk("in_progress", "waiting_approval")
	notStarted := mk("awaiting_approval", "waiting")

	got, err := s.ActiveRunIDs(ctx, 100)
	if err != nil {
		t.Fatalf("active runs: %v", err)
	}
	set := map[uuid.UUID]bool{}
	for _, id := range got {
		set[id] = true
	}
	for name, id := range map[string]uuid.UUID{"waiting": waiting, "mixed": mixed, "allDone": allDone} {
		if !set[id] {
			t.Errorf("%s run missing from ActiveRunIDs: %s", name, id)
		}
	}
	for name, id := range map[string]uuid.UUID{
		"queued": queued, "running": running, "approvalHeld": approvalHeld, "notStarted": notStarted,
	} {
		if set[id] {
			t.Errorf("%s run must not be in ActiveRunIDs: %s", name, id)
		}
	}
}
