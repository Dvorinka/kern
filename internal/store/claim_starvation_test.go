package store

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

// The starvation guard is a maximum 180s wait before FIFO precedence: just
// under 180s longest-pole ordering still wins, past 180s the short job claims
// ahead. The 600s points show the earlier contract would have kept the long
// job ahead at 599s; higher priority and eligibility gates remain first.
func TestClaimStarvationBoundary180And600(t *testing.T) {
	s, ctx := testStore(t)
	r := labeledRunner(t, ctx, s, "ci-boundary", []string{"ubuntu-latest"}, "docker")
	pid, wid, vid := fixture(t, ctx, s)
	params := CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
	}
	seed := func(estSeconds float64, age time.Duration, priority int) uuid.UUID {
		t.Helper()
		j := seedDockerRun(t, ctx, s, params, false, []string{"ubuntu-latest"})[0]
		if _, err := s.pool.Exec(ctx,
			`UPDATE jobs SET est_seconds = $2, queued_at = now() - make_interval(secs => $3), priority = $4 WHERE id = $1`,
			j.ID, estSeconds, age.Seconds(), priority); err != nil {
			t.Fatalf("age job: %v", err)
		}
		return j.ID
	}
	claim := func(label string) uuid.UUID {
		t.Helper()
		c, err := s.ClaimJob(ctx, r.ID, 30*time.Second)
		if err != nil || c == nil {
			t.Fatalf("%s claim: %v %v", label, c, err)
		}
		if _, err := s.pool.Exec(ctx, `UPDATE jobs SET status = 'completed' WHERE id = $1`, c.Job.ID); err != nil {
			t.Fatalf("%s complete: %v", label, err)
		}
		return c.Job.ID
	}
	for _, tc := range []struct {
		name     string
		shortAge time.Duration
		longAge  time.Duration
		wantLong bool
	}{
		{"179s under threshold", 179 * time.Second, 10 * time.Second, true},
		{"181s over threshold", 181 * time.Second, 10 * time.Second, false},
		{"599s under old 600s contract still starved at 180s", 599 * time.Second, 10 * time.Second, false},
		{"601s over old 600s contract", 601 * time.Second, 10 * time.Second, false},
	} {
		shortJob := seed(40, tc.shortAge, 0)
		longJob := seed(900, tc.longAge, 0)
		got := claim(tc.name)
		want := shortJob
		if tc.wantLong {
			want = longJob
		}
		if got != want {
			t.Fatalf("%s: claimed %v, want %v (short=%v long=%v)", tc.name, got, want, shortJob, longJob)
		}
	}
	// Higher priority still outranks FIFO precedence.
	starvedLow := seed(40, 20*time.Minute, 0)
	freshHigh := seed(900, 10*time.Second, 5)
	if got := claim("priority before starvation"); got != freshHigh {
		t.Fatalf("priority: claimed %v, want high-priority %v (starved %v)", got, freshHigh, starvedLow)
	}
	// Clean up the remaining job so later assertions see an empty queue.
	_ = claim("drain")
}

// Longest-pole first holds among fresh jobs, but a short job that has
// waited past claimStarveAfterSeconds claims ahead of a fresher long one.
func TestClaimStarvationGuard(t *testing.T) {
	s, ctx := testStore(t)
	r := labeledRunner(t, ctx, s, "ci", []string{"ubuntu-latest"}, "docker")
	pid, wid, vid := fixture(t, ctx, s)
	params := CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
	}
	seed := func(estSeconds float64, age time.Duration) uuid.UUID {
		t.Helper()
		j := seedDockerRun(t, ctx, s, params, false, []string{"ubuntu-latest"})[0]
		if _, err := s.pool.Exec(ctx,
			`UPDATE jobs SET est_seconds = $2, queued_at = now() - make_interval(secs => $3) WHERE id = $1`,
			j.ID, estSeconds, age.Seconds()); err != nil {
			t.Fatalf("age job: %v", err)
		}
		return j.ID
	}
	claim := func() uuid.UUID {
		t.Helper()
		c, err := s.ClaimJob(ctx, r.ID, 30*time.Second)
		if err != nil || c == nil {
			t.Fatalf("claim: %v %v", c, err)
		}
		if _, err := s.pool.Exec(ctx, `UPDATE jobs SET status = 'completed' WHERE id = $1`, c.Job.ID); err != nil {
			t.Fatalf("complete: %v", err)
		}
		return c.Job.ID
	}

	// Both fresh: the longer estimate claims first (#372 unchanged).
	shortFresh := seed(40, time.Minute)
	longFresh := seed(900, 30*time.Second)
	if got := claim(); got != longFresh {
		t.Fatalf("fresh jobs: claimed %v, want long-pole %v (short %v)", got, longFresh, shortFresh)
	}
	if got := claim(); got != shortFresh {
		t.Fatalf("claimed %v, want remaining short job %v", got, shortFresh)
	}

	// Short job starved past the guard beats a fresh long one.
	starved := seed(40, 20*time.Minute)
	longFresh2 := seed(900, 10*time.Second)
	if got := claim(); got != starved {
		t.Fatalf("claimed %v, want starved short job %v (long %v)", got, starved, longFresh2)
	}
}

func TestClaimPrioritizesDAGUnblockingJob(t *testing.T) {
	s, ctx := testStore(t)
	r := labeledRunner(t, ctx, s, "ci-dag", []string{"ubuntu-latest"}, "docker")
	pid, wid, vid := fixture(t, ctx, s)
	params := CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
	}

	// Long leaf job queued first.
	leaf := seedDockerRun(t, ctx, s, params, false, []string{"ubuntu-latest"})[0]
	if _, err := s.pool.Exec(ctx, `UPDATE jobs SET est_seconds = 900 WHERE id = $1`, leaf.ID); err != nil {
		t.Fatalf("set leaf est: %v", err)
	}

	// Shorter job that unblocks a waiting downstream dependent.
	run, err := s.CreateRun(ctx, params, []JobSeed{
		{Key: "setup", JobKey: "setup", Name: "setup", Needs: []string{}, RunsOn: []string{"ubuntu-latest"}, Image: "ubuntu:24.04",
			Steps: []StepSeed{{Key: "s1", Name: "run"}}},
		{Key: "down", JobKey: "down", Name: "down", Needs: []string{"setup"}, RunsOn: []string{"ubuntu-latest"}, Image: "ubuntu:24.04",
			Steps: []StepSeed{{Key: "s1", Name: "run"}}},
	})
	if err != nil {
		t.Fatalf("create dag run: %v", err)
	}
	jobs, err := s.JobsForRunNoSteps(ctx, run.ID)
	if err != nil || len(jobs) != 2 {
		t.Fatalf("jobs: %v len=%d", err, len(jobs))
	}
	var blocker uuid.UUID
	for _, j := range jobs {
		if j.JobKey == "setup" {
			blocker = j.ID
		}
	}
	if err := s.SetJobQueued(ctx, blocker); err != nil {
		t.Fatalf("queue blocker: %v", err)
	}
	if _, err := s.PromoteQueuedRuns(ctx); err != nil {
		t.Fatalf("promote dag run: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE jobs SET est_seconds = 30 WHERE id = $1`, blocker); err != nil {
		t.Fatalf("set blocker est: %v", err)
	}

	c, err := s.ClaimJob(ctx, r.ID, 30*time.Second)
	if err != nil || c == nil {
		t.Fatalf("claim: %v %v", c, err)
	}
	if c.Job.ID != blocker {
		t.Fatalf("claimed %v, want DAG-unblocking job %v ahead of leaf %v", c.Job.ID, blocker, leaf.ID)
	}
}
