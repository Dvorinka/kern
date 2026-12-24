package store

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func queueMatrixRun(t *testing.T, ctx context.Context, s *Store, n int, maxParallel int) (Run, []Job) {
	t.Helper()
	pid, wid, vid := fixture(t, ctx, s)
	seeds := make([]JobSeed, n)
	for i := range seeds {
		seeds[i] = JobSeed{
			Key: fmt.Sprintf("build (%d)", i), JobKey: "build", Name: fmt.Sprintf("Build %d", i),
			Needs: []string{}, RunsOn: []string{"ubuntu-latest"}, Image: "ubuntu:24.04",
			TimeoutSeconds: 3600, MaxParallel: maxParallel, MatrixGroup: "build",
			Steps: []StepSeed{{Key: "run", Name: "Run", Spec: map[string]any{"run": "echo hi"}}},
		}
	}
	run, err := s.CreateRun(ctx, CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
	}, seeds)
	if err != nil {
		t.Fatalf("create matrix run: %v", err)
	}
	if _, err := s.PromoteQueuedRuns(ctx); err != nil {
		t.Fatalf("promote matrix run: %v", err)
	}
	jobs, err := s.JobsForRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("matrix jobs: %v", err)
	}
	for _, j := range jobs {
		if err := s.SetJobQueued(ctx, j.ID); err != nil {
			t.Fatalf("queue %s: %v", j.Key, err)
		}
	}
	return run, jobs
}

func inProgressCount(t *testing.T, ctx context.Context, s *Store, runID uuid.UUID) int {
	t.Helper()
	var n int
	if err := s.Pool().QueryRow(ctx, `
		SELECT count(*) FROM jobs WHERE run_id = $1 AND status = 'in_progress'`, runID).Scan(&n); err != nil {
		t.Fatalf("count in-progress: %v", err)
	}
	return n
}

// A 5-way matrix with max-parallel: 2 never has more than two in-progress
// siblings, including under concurrent claims.
func TestClaimJobEnforcesMaxParallel(t *testing.T) {
	s, ctx := testStore(t)
	r := labeledRunner(t, ctx, s, "matrix-runner", []string{"ubuntu-latest"}, "docker")
	run, _ := queueMatrixRun(t, ctx, s, 5, 2)

	// Parallel burst: a serialized group returns nil for losers instead of
	// overshooting the cap.
	type claimResult struct {
		jobID uuid.UUID
		err   error
	}
	var wg sync.WaitGroup
	results := make(chan claimResult, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := s.ClaimJob(ctx, r.ID, 30*time.Second)
			if c == nil {
				results <- claimResult{err: err}
				return
			}
			results <- claimResult{jobID: c.Job.ID, err: err}
		}()
	}
	wg.Wait()
	close(results)
	var claimed []uuid.UUID
	for res := range results {
		if res.err != nil {
			t.Fatalf("parallel claim: %v", res.err)
		}
		if res.jobID != uuid.Nil {
			claimed = append(claimed, res.jobID)
		}
		if n := inProgressCount(t, ctx, s, run.ID); n > 2 {
			t.Fatalf("max-parallel=2 exceeded under parallel claims: %d in progress", n)
		}
	}

	// Fill up to the cap sequentially, then drain one slot at a time.
	for len(claimed) < 2 {
		c, err := s.ClaimJob(ctx, r.ID, 30*time.Second)
		if err != nil {
			t.Fatalf("fill claim: %v", err)
		}
		if c == nil {
			t.Fatalf("only %d claimed under max-parallel=2, want 2", len(claimed))
		}
		claimed = append(claimed, c.Job.ID)
		if n := inProgressCount(t, ctx, s, run.ID); n > 2 {
			t.Fatalf("max-parallel=2 exceeded: %d in progress", n)
		}
	}

	for i := 0; i < 3; i++ {
		if c, err := s.ClaimJob(ctx, r.ID, 30*time.Second); err != nil || c != nil {
			t.Fatalf("claim at cap = %+v err=%v, want nil", c, err)
		}
	}
	totalClaimed := len(claimed)
	for totalClaimed < 5 {
		if _, err := s.FinishJob(ctx, r.ID, claimed[0], "success", "", map[string]string{}, nil, ""); err != nil {
			t.Fatalf("finish job: %v", err)
		}
		claimed = claimed[1:]
		c, err := s.ClaimJob(ctx, r.ID, 30*time.Second)
		if err != nil || c == nil {
			t.Fatalf("claim after slot freed: claim=%v err=%v", c, err)
		}
		claimed = append(claimed, c.Job.ID)
		totalClaimed++
		if n := inProgressCount(t, ctx, s, run.ID); n > 2 {
			t.Fatalf("max-parallel=2 exceeded after reclaim: %d in progress", n)
		}
	}
	if totalClaimed != 5 {
		t.Fatalf("total claimed = %d, want 5", totalClaimed)
	}
	if n := inProgressCount(t, ctx, s, run.ID); n != 2 {
		t.Fatalf("in progress = %d, want 2 active at cap", n)
	}
}

func queueConcurrencyRun(t *testing.T, ctx context.Context, s *Store, pid, wid, vid uuid.UUID, jobKey, group string, cancel bool, offset time.Duration) (Run, Job) {
	t.Helper()
	run, err := s.CreateRun(ctx, CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
	}, []JobSeed{{
		Key: jobKey, JobKey: jobKey, Name: jobKey, Needs: []string{},
		RunsOn: []string{"ubuntu-latest"}, Image: "ubuntu:24.04", TimeoutSeconds: 3600,
		ConcurrencyGroup: group, CancelInProgress: cancel,
		Steps: []StepSeed{{Key: "run", Name: "Run", Spec: map[string]any{"run": "echo hi"}}},
	}})
	if err != nil {
		t.Fatalf("create concurrency run %s: %v", jobKey, err)
	}
	jobs := func() []Job {
		js, err := s.JobsForRun(ctx, run.ID)
		if err != nil || len(js) != 1 {
			t.Fatalf("concurrency jobs %s: %v n=%d", jobKey, err, len(js))
		}
		return js
	}()
	job := jobs[0]
	if _, err := s.PromoteQueuedRuns(ctx); err != nil {
		t.Fatalf("promote concurrency run %s: %v", jobKey, err)
	}
	if err := s.SetJobQueued(ctx, job.ID); err != nil {
		t.Fatalf("queue concurrency job %s: %v", jobKey, err)
	}
	if offset != 0 {
		if _, err := s.Pool().Exec(ctx, `
			UPDATE jobs SET queued_at = now() + make_interval(secs => $2) WHERE id = $1`,
			job.ID, offset.Seconds()); err != nil {
			t.Fatalf("offset queued_at: %v", err)
		}
	}
	j, err := s.Job(ctx, job.ID)
	if err != nil {
		t.Fatalf("reload concurrency job %s: %v", jobKey, err)
	}
	return run, j
}

// jobs.<id>.concurrency serializes in-progress jobs per (project, group) and
// keeps queue depth at one.
func TestClaimJobSerializesJobConcurrencyGroup(t *testing.T) {
	s, ctx := testStore(t)
	r := labeledRunner(t, ctx, s, "conc-runner", []string{"ubuntu-latest"}, "docker")
	pid, wid, vid := fixture(t, ctx, s)

	_, jobA := queueConcurrencyRun(t, ctx, s, pid, wid, vid, "deploy-a", "deploy-prod", false, 0)
	c, err := s.ClaimJob(ctx, r.ID, 30*time.Second)
	if err != nil || c == nil || c.Job.ID != jobA.ID {
		t.Fatalf("first claim = %+v err=%v, want %s", c, err, jobA.ID)
	}

	// A second job in the same group queues but cannot claim while A runs.
	_, jobB := queueConcurrencyRun(t, ctx, s, pid, wid, vid, "deploy-b", "deploy-prod", false, 0)
	if c, err := s.ClaimJob(ctx, r.ID, 30*time.Second); err != nil || c != nil {
		t.Fatalf("claim while group busy = %+v err=%v, want nil", c, err)
	}
	if _, err := s.FinishJob(ctx, r.ID, jobA.ID, "success", "", map[string]string{}, nil, ""); err != nil {
		t.Fatalf("finish A: %v", err)
	}
	c, err = s.ClaimJob(ctx, r.ID, 30*time.Second)
	if err != nil || c == nil || c.Job.ID != jobB.ID {
		t.Fatalf("claim after A finished = %+v err=%v, want %s", c, err, jobB.ID)
	}
	if _, err := s.FinishJob(ctx, r.ID, jobB.ID, "success", "", map[string]string{}, nil, ""); err != nil {
		t.Fatalf("finish B: %v", err)
	}

	// Two queued jobs in one group collapse to the newest (queue depth 1).
	_, oldQ := queueConcurrencyRun(t, ctx, s, pid, wid, vid, "deploy-old", "deploy-prod", false, -2*time.Second)
	_, newQ := queueConcurrencyRun(t, ctx, s, pid, wid, vid, "deploy-new", "deploy-prod", false, 0)
	c, err = s.ClaimJob(ctx, r.ID, 30*time.Second)
	if err != nil || c == nil || c.Job.ID != newQ.ID {
		t.Fatalf("queue-depth claim = %+v err=%v, want %s", c, err, newQ.ID)
	}
	oldJob, err := s.Job(ctx, oldQ.ID)
	if err != nil {
		t.Fatalf("reload old queued job: %v", err)
	}
	if oldJob.Status != "cancelled" || oldJob.Conclusion != "cancelled" {
		t.Fatalf("superseded queued job = %s/%s, want cancelled/cancelled", oldJob.Status, oldJob.Conclusion)
	}
}

// cancel-in-progress: true cancels the older in-progress job and its steps when
// a newer job enters the same group, then claims the newer job.
func TestClaimJobJobConcurrencyCancelsInProgress(t *testing.T) {
	s, ctx := testStore(t)
	r := labeledRunner(t, ctx, s, "cancel-runner", []string{"ubuntu-latest"}, "docker")
	pid, wid, vid := fixture(t, ctx, s)

	_, oldJob := queueConcurrencyRun(t, ctx, s, pid, wid, vid, "deploy-old", "deploy-prod", false, -2*time.Second)
	c, err := s.ClaimJob(ctx, r.ID, 30*time.Second)
	if err != nil || c == nil || c.Job.ID != oldJob.ID {
		t.Fatalf("initial claim = %+v err=%v, want %s", c, err, oldJob.ID)
	}

	_, newJob := queueConcurrencyRun(t, ctx, s, pid, wid, vid, "deploy-new", "deploy-prod", true, 0)
	c, err = s.ClaimJob(ctx, r.ID, 30*time.Second)
	if err != nil || c == nil || c.Job.ID != newJob.ID {
		t.Fatalf("cancel-in-progress claim = %+v err=%v, want %s", c, err, newJob.ID)
	}

	old, err := s.Job(ctx, oldJob.ID)
	if err != nil {
		t.Fatalf("reload old job: %v", err)
	}
	if old.Status != "cancelled" || old.Conclusion != "cancelled" || old.RunnerID != nil || old.LeaseExpiresAt != nil {
		t.Fatalf("old job after cancel-in-progress = %s/%s runner=%v lease=%v", old.Status, old.Conclusion, old.RunnerID, old.LeaseExpiresAt)
	}
	if old.Error == "" {
		t.Fatal("old job cancellation error is empty")
	}
	steps, err := s.StepsForJob(ctx, oldJob.ID)
	if err != nil {
		t.Fatalf("old job steps: %v", err)
	}
	for _, st := range steps {
		if st.Status != "cancelled" || st.Conclusion != "cancelled" {
			t.Fatalf("old job step %s = %s/%s, want cancelled", st.Key, st.Status, st.Conclusion)
		}
	}
	var released int
	if err := s.Pool().QueryRow(ctx, `
		SELECT count(*) FROM job_leases
		WHERE job_id = $1 AND released_at IS NOT NULL`, oldJob.ID).Scan(&released); err != nil {
		t.Fatalf("lease check: %v", err)
	}
	if released != 1 {
		t.Fatalf("released leases for cancelled job = %d, want 1", released)
	}
}
