package orchestrator

import (
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/workflows"
)

func TestTickLowFreqThrottle(t *testing.T) {
	s, ctx := testStore(t)
	pid, wid, vid := fixture(t, ctx, s)
	o := New(s, zap.NewNop(), workflows.Compiler{DefaultImage: "ubuntu:24.04"})
	t.Cleanup(func() {
		o.leaderMu.Lock()
		if o.leader != nil {
			o.leader.Release()
			o.leader = nil
		}
		o.leaderMu.Unlock()
	})

	seedOrphan := func() string {
		t.Helper()
		run, err := s.CreateRun(ctx, store.CreateRunParams{
			ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
			Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
		}, []store.JobSeed{{
			Key: "build", JobKey: "build", Name: "Build", Needs: []string{},
			RunsOn: []string{"ubuntu-latest"}, Image: "ubuntu:24.04", TimeoutSeconds: 600,
		}})
		if err != nil {
			t.Fatalf("create run: %v", err)
		}
		jobs, err := s.JobsForRun(ctx, run.ID)
		if err != nil || len(jobs) != 1 {
			t.Fatalf("jobs: %v len=%d", err, len(jobs))
		}
		if _, err := s.Pool().Exec(ctx, `UPDATE jobs SET status = 'queued' WHERE id = $1`, jobs[0].ID); err != nil {
			t.Fatalf("queue job: %v", err)
		}
		if _, err := s.Pool().Exec(ctx, `
			UPDATE workflow_runs SET status = 'completed', conclusion = 'failure', completed_at = now()
			WHERE id = $1`, run.ID); err != nil {
			t.Fatalf("complete run: %v", err)
		}
		return jobs[0].ID.String()
	}

	jobStatus := func(id string) string {
		t.Helper()
		var st string
		if err := s.Pool().QueryRow(ctx, `SELECT status FROM jobs WHERE id = $1`, id).Scan(&st); err != nil {
			t.Fatalf("job status: %v", err)
		}
		return st
	}

	first := seedOrphan()
	// First tick runs low-frequency scans immediately.
	o.Tick(ctx)
	if got := jobStatus(first); got != "cancelled" {
		t.Fatalf("first orphan status = %q, want cancelled", got)
	}

	second := seedOrphan()
	// Immediate second tick throttles low-frequency scans within 10s.
	o.Tick(ctx)
	if got := jobStatus(second); got != "queued" {
		t.Fatalf("second orphan status = %q, want queued (throttled)", got)
	}

	// Once schedulerLowFreqInterval elapses, the next tick cancels it.
	o.lastLowFreqCheck = time.Now().Add(-(schedulerLowFreqInterval + time.Second))
	o.Tick(ctx)
	if got := jobStatus(second); got != "cancelled" {
		t.Fatalf("second orphan after interval = %q, want cancelled", got)
	}
}
