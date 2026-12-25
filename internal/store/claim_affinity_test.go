package store

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func finishWarmJob(t testing.TB, ctx context.Context, s *Store, pid, wid, vid uuid.UUID, runner Runner) Job {
	t.Helper()
	jobs := seedDockerRun(t, ctx, s, CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
	}, false, []string{"self-hosted", "linux"})
	claimed, err := s.ClaimJob(ctx, runner.ID, 30*time.Second)
	if err != nil || claimed == nil {
		t.Fatalf("warm setup claim: claim=%v err=%v", claimed, err)
	}
	ok, err := s.FinishJob(ctx, runner.ID, claimed.Job.ID, "success", "", map[string]string{}, nil, "")
	if err != nil || !ok {
		t.Fatalf("warm setup finish: ok=%v err=%v", ok, err)
	}
	return jobs[0]
}

// At equal load, an eligible peer that ran the same project most recently
// wins the claim so its local cache, mirrors and BuildKit layers stay warm.
func TestClaimWarmAffinityTiebreak(t *testing.T) {
	s, ctx := testStore(t)
	warm := labeledRunner(t, ctx, s, "warm", []string{"self-hosted", "linux"}, "docker")
	cold := labeledRunner(t, ctx, s, "cold", []string{"self-hosted", "linux"}, "docker")

	pid, wid, vid := fixture(t, ctx, s)
	finishWarmJob(t, ctx, s, pid, wid, vid, warm)

	jobs := queueJob(t, ctx, s, pid, wid, vid, "trusted", false)
	if c, err := s.ClaimJob(ctx, cold.ID, 30*time.Second); err != nil || c != nil {
		t.Fatalf("cold runner claimed over equally loaded warm peer: claim=%v err=%v", c, err)
	}
	c, err := s.ClaimJob(ctx, warm.ID, 30*time.Second)
	if err != nil {
		t.Fatalf("warm claim: %v", err)
	}
	if c == nil || c.Job.ID != jobs[0].ID {
		t.Fatalf("warm runner did not get yielded job: %+v", c)
	}
}

// The affinity tiebreak is soft: a busy, draining or paused warm peer must
// never suppress another eligible runner's claim.
func TestClaimWarmAffinityNeverSuppressesWork(t *testing.T) {
	t.Run("busy warm peer", func(t *testing.T) {
		s, ctx := testStore(t)
		warm := labeledRunner(t, ctx, s, "warm", []string{"self-hosted", "linux"}, "docker")
		cold := labeledRunner(t, ctx, s, "cold", []string{"self-hosted", "linux"}, "docker")
		pid, wid, vid := fixture(t, ctx, s)
		finishWarmJob(t, ctx, s, pid, wid, vid, warm)

		// Occupy the warm runner's only slot with another queued job.
		queueJob(t, ctx, s, pid, wid, vid, "trusted", false)
		if c, err := s.ClaimJob(ctx, warm.ID, 30*time.Second); err != nil || c == nil {
			t.Fatalf("occupy warm: claim=%v err=%v", c, err)
		}

		jobs := queueJob(t, ctx, s, pid, wid, vid, "trusted", false)
		c, err := s.ClaimJob(ctx, cold.ID, 30*time.Second)
		if err != nil {
			t.Fatalf("cold claim: %v", err)
		}
		if c == nil || c.Job.ID != jobs[0].ID {
			t.Fatalf("busy warm peer suppressed cold claim: %+v", c)
		}
	})

	t.Run("draining warm peer", func(t *testing.T) {
		s, ctx := testStore(t)
		warm := labeledRunner(t, ctx, s, "warm", []string{"self-hosted", "linux"}, "docker")
		cold := labeledRunner(t, ctx, s, "cold", []string{"self-hosted", "linux"}, "docker")
		pid, wid, vid := fixture(t, ctx, s)
		finishWarmJob(t, ctx, s, pid, wid, vid, warm)

		if _, err := s.pool.Exec(ctx, `UPDATE runners SET draining = true WHERE id = $1`, warm.ID); err != nil {
			t.Fatalf("set draining: %v", err)
		}
		jobs := queueJob(t, ctx, s, pid, wid, vid, "trusted", false)
		c, err := s.ClaimJob(ctx, cold.ID, 30*time.Second)
		if err != nil {
			t.Fatalf("cold claim: %v", err)
		}
		if c == nil || c.Job.ID != jobs[0].ID {
			t.Fatalf("draining warm peer suppressed cold claim: %+v", c)
		}
	})

	t.Run("paused warm peer", func(t *testing.T) {
		s, ctx := testStore(t)
		warm := labeledRunner(t, ctx, s, "warm", []string{"self-hosted", "linux"}, "docker")
		cold := labeledRunner(t, ctx, s, "cold", []string{"self-hosted", "linux"}, "docker")
		pid, wid, vid := fixture(t, ctx, s)
		finishWarmJob(t, ctx, s, pid, wid, vid, warm)

		setRunnerPaused(t, ctx, s, warm, "disk")
		jobs := queueJob(t, ctx, s, pid, wid, vid, "trusted", false)
		c, err := s.ClaimJob(ctx, cold.ID, 30*time.Second)
		if err != nil {
			t.Fatalf("cold claim: %v", err)
		}
		if c == nil || c.Job.ID != jobs[0].ID {
			t.Fatalf("paused warm peer suppressed cold claim: %+v", c)
		}
	})
}
