package store

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func setRunnerMemory(t testing.TB, ctx context.Context, s *Store, r Runner, total, used int64) {
	t.Helper()
	if _, err := s.pool.Exec(ctx,
		`UPDATE runners SET memory_bytes = $2, mem_used_bytes = $3 WHERE id = $1`,
		r.ID, total, used); err != nil {
		t.Fatalf("set runner memory: %v", err)
	}
}

// A boosted OOM retry avoids the failed host and prefers the eligible peer
// with more free RAM (memory_bytes - mem_used_bytes) when the failed host is
// not the only option.
func TestClaimOOMRetryPrefersHigherFreeMemoryPeer(t *testing.T) {
	s, ctx := testStore(t)
	failed := labeledRunner(t, ctx, s, "oom-failed", []string{"self-hosted", "linux"}, "docker")
	small := labeledRunner(t, ctx, s, "oom-small", []string{"self-hosted", "linux"}, "docker")
	big := labeledRunner(t, ctx, s, "oom-big", []string{"self-hosted", "linux"}, "docker")
	setRunnerMemory(t, ctx, s, failed, 8<<30, 4<<30)
	setRunnerMemory(t, ctx, s, small, 4<<30, 2<<30) // 2 GiB free, 50% used
	setRunnerMemory(t, ctx, s, big, 8<<30, 4<<30)   // 4 GiB free, 50% used

	pid, wid, vid := fixture(t, ctx, s)
	jobs := queueJob(t, ctx, s, pid, wid, vid, "trusted", false)

	c, err := s.ClaimJob(ctx, failed.ID, 30*time.Second)
	if err != nil || c == nil {
		t.Fatalf("first claim: claim=%v err=%v", c, err)
	}
	ok, err := s.RequeueJobWithMemBoost(ctx, failed.ID, jobs[0].ID, "transient failure (oom): auto-requeued", OOMRetryMemBoostFactor)
	if err != nil || !ok {
		t.Fatalf("oom requeue: ok=%v err=%v", ok, err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE jobs SET not_before = NULL WHERE id = $1`, jobs[0].ID); err != nil {
		t.Fatalf("clear not_before: %v", err)
	}
	if got := memBoostOf(t, ctx, s, jobs[0].ID); got != OOMRetryMemBoostFactor {
		t.Fatalf("requeued mem_boost_factor = %v, want %v", got, OOMRetryMemBoostFactor)
	}

	// The failed runner yields to eligible peers (OOM anti-affinity).
	if c, err := s.ClaimJob(ctx, failed.ID, 30*time.Second); err != nil || c != nil {
		t.Fatalf("failed runner reclaimed OOM retry: claim=%v err=%v", c, err)
	}
	// Among the two fresh peers, the one with less free RAM yields even
	// though utilization and CPU samples are tied.
	if c, err := s.ClaimJob(ctx, small.ID, 30*time.Second); err != nil || c != nil {
		t.Fatalf("small-RAM peer claimed over higher free-RAM peer: claim=%v err=%v", c, err)
	}
	c, err = s.ClaimJob(ctx, big.ID, 30*time.Second)
	if err != nil {
		t.Fatalf("big-RAM claim: %v", err)
	}
	if c == nil || c.Job.ID != jobs[0].ID || c.Job.MemBoostFactor != OOMRetryMemBoostFactor {
		t.Fatalf("big-RAM peer did not receive boosted retry: %+v", c)
	}
}

func memBoostOf(t testing.TB, ctx context.Context, s *Store, jobID uuid.UUID) float64 {
	t.Helper()
	var f float64
	if err := s.pool.QueryRow(ctx, `SELECT mem_boost_factor FROM jobs WHERE id = $1`, jobID).Scan(&f); err != nil {
		t.Fatalf("read mem_boost_factor: %v", err)
	}
	return f
}

func TestRequeueMemBoostClampsFactor(t *testing.T) {
	s, ctx := testStore(t)
	r := labeledRunner(t, ctx, s, "boost-cap", []string{"self-hosted", "linux"}, "docker")
	pid, wid, vid := fixture(t, ctx, s)

	jobs := queueJob(t, ctx, s, pid, wid, vid, "trusted", false)
	if c, err := s.ClaimJob(ctx, r.ID, 30*time.Second); err != nil || c == nil {
		t.Fatalf("claim: claim=%v err=%v", c, err)
	}
	if ok, err := s.RequeueJobWithMemBoost(ctx, r.ID, jobs[0].ID, "transient failure (oom)", 5); err != nil || !ok {
		t.Fatalf("requeue high boost: ok=%v err=%v", ok, err)
	}
	if got := memBoostOf(t, ctx, s, jobs[0].ID); got != MaxMemBoostFactor {
		t.Fatalf("mem_boost_factor = %v, want clamped %v", got, MaxMemBoostFactor)
	}

	// A non-positive / sub-1 factor leaves the default of 1.
	if _, err := s.pool.Exec(ctx, `UPDATE jobs SET status = 'completed', conclusion = 'failure' WHERE id = $1`, jobs[0].ID); err != nil {
		t.Fatalf("retire job: %v", err)
	}
	jobs2 := queueJob(t, ctx, s, pid, wid, vid, "trusted", false)
	if c, err := s.ClaimJob(ctx, r.ID, 30*time.Second); err != nil || c == nil {
		t.Fatalf("second claim: claim=%v err=%v", c, err)
	}
	if ok, err := s.RequeueJobWithMemBoost(ctx, r.ID, jobs2[0].ID, "transient failure (oom)", 0.5); err != nil || !ok {
		t.Fatalf("requeue low boost: ok=%v err=%v", ok, err)
	}
	if got := memBoostOf(t, ctx, s, jobs2[0].ID); got != 1 {
		t.Fatalf("sub-1 mem_boost_factor = %v, want 1", got)
	}
}

func TestRequeueMemBoostSkipsUntrustedFork(t *testing.T) {
	s, ctx := testStore(t)
	r := labeledRunner(t, ctx, s, "boost-fork", []string{"self-hosted", "linux"}, "docker")
	pid, wid, vid := fixture(t, ctx, s)

	jobs := queueJob(t, ctx, s, pid, wid, vid, "fork", false)
	if c, err := s.ClaimJob(ctx, r.ID, 30*time.Second); err != nil || c == nil {
		t.Fatalf("fork claim: claim=%v err=%v", c, err)
	}
	if ok, err := s.RequeueJobWithMemBoost(ctx, r.ID, jobs[0].ID, "transient failure (oom)", OOMRetryMemBoostFactor); err != nil || !ok {
		t.Fatalf("fork requeue: ok=%v err=%v", ok, err)
	}
	if got := memBoostOf(t, ctx, s, jobs[0].ID); got != 1 {
		t.Fatalf("fork job mem_boost_factor = %v, want 1", got)
	}
}
