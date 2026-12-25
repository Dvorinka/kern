package orchestrator

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/workflows"
	"go.uber.org/zap"
)

const scheduleWorkflow = `name: Schedule
on:
  schedule:
    - cron: '* * * * *'
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - run: echo hi
`

// A blocking PostStatus/PostJobStatus hook must never hold Tick,
// MintScheduledRuns, ReapExpiredLeases, or AdvanceRun open past their
// contexts: GitHub status posting is dispatched asynchronously.
func TestTickPhasesNonBlockingStatusHooks(t *testing.T) {
	s, ctx := testStore(t)
	pid, wid, vid := fixture(t, ctx, s)

	o := New(s, zap.NewNop(), workflows.Compiler{})
	release := make(chan struct{})
	var hookCalls atomic.Int32
	hook := func(ctx context.Context) {
		hookCalls.Add(1)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	o.PostStatus = func(hctx context.Context, _ store.Run, _ string) { hook(hctx) }
	o.PostJobStatus = func(hctx context.Context, _ store.Run, _ store.Job, _ string) { hook(hctx) }
	t.Cleanup(func() {
		close(release)
		waitStatusDone(t, o)
		o.leaderMu.Lock()
		if o.leader != nil {
			o.leader.Release()
			o.leader = nil
		}
		o.leaderMu.Unlock()
	})

	// Two queued runs in one concurrency group: Tick cancels the older one
	// and reports it through the blocking PostStatus hook.
	superseded, err := s.CreateRun(ctx, store.CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", SHA: "abc", TrustLevel: "trusted",
		ConcurrencyGroup: "tick-block-test",
	}, fillSeeds([]store.JobSeed{{Key: "build", JobKey: "build"}}))
	if err != nil {
		t.Fatalf("superseded run: %v", err)
	}
	if _, err := s.CreateRun(ctx, store.CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", SHA: "def", TrustLevel: "trusted",
		ConcurrencyGroup: "tick-block-test",
	}, fillSeeds([]store.JobSeed{{Key: "build", JobKey: "build"}})); err != nil {
		t.Fatalf("newer run: %v", err)
	}
	// An in-progress job with an expired lease: Tick's ReapExpiredLeases
	// requeues it after the cancellation report was dispatched.
	leaseRun := startRun(t, ctx, s, params(pid, wid, vid, "refs/heads/lease"), fillSeeds([]store.JobSeed{
		{Key: "lease", JobKey: "lease"},
	}))
	leaseJob := jobByKey(t, ctx, s, leaseRun.ID, "lease")
	if _, err := s.Pool().Exec(ctx, `
		UPDATE jobs SET status = 'in_progress', attempt = 0,
			started_at = now() - interval '10 minutes',
			lease_expires_at = now() - interval '1 minute'
		WHERE id = $1`, leaseJob.ID); err != nil {
		t.Fatalf("expire lease: %v", err)
	}

	tickCtx, tickCancel := context.WithTimeout(ctx, 700*time.Millisecond)
	defer tickCancel()
	tickStart := time.Now()
	o.Tick(tickCtx)
	if err := tickCtx.Err(); err != nil {
		t.Fatalf("Tick hit its context deadline under blocking PostStatus hook: %v", err)
	}
	if elapsed := time.Since(tickStart); elapsed > 600*time.Millisecond {
		t.Fatalf("Tick took %v under blocking PostStatus hook", elapsed)
	}
	cancelled, err := s.Run(ctx, superseded.ID)
	if err != nil {
		t.Fatalf("superseded run: %v", err)
	}
	if cancelled.Status != "cancelled" {
		t.Fatalf("superseded run status = %s, want cancelled", cancelled.Status)
	}
	reaped := jobByKey(t, ctx, s, leaseRun.ID, "lease")
	if reaped.Status != "queued" {
		t.Fatalf("expired lease job status = %s, want queued after Tick reap", reaped.Status)
	}

	// ReapExpiredLeases itself completes promptly under the same conditions.
	reapCtx, reapCancel := context.WithTimeout(ctx, 300*time.Millisecond)
	if _, err := s.ReapExpiredLeases(reapCtx, 3); err != nil {
		reapCancel()
		t.Fatalf("ReapExpiredLeases: %v", err)
	}
	if err := reapCtx.Err(); err != nil {
		reapCancel()
		t.Fatalf("ReapExpiredLeases hit context deadline: %v", err)
	}
	reapCancel()

	// MintScheduledRuns creates a due scheduled run; StartRun's pending
	// report goes to the blocked hook asynchronously.
	schedWf, err := s.UpsertWorkflow(ctx, pid, ".github/workflows/schedule.yml", "Schedule")
	if err != nil {
		t.Fatalf("schedule workflow: %v", err)
	}
	schedParsed := map[string]any{
		"triggers": map[string]any{
			"schedule": []map[string]any{{"cron": "* * * * *"}},
		},
	}
	if _, err := s.PutWorkflowVersion(ctx, schedWf.ID, "schedsha", scheduleWorkflow,
		schedParsed, true, nil, nil, true); err != nil {
		t.Fatalf("schedule version: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Minute).Add(30 * time.Second)
	o.lastScheduleCheck = time.Time{}
	cronCtx, cronCancel := context.WithTimeout(ctx, 400*time.Millisecond)
	defer cronCancel()
	cronStart := time.Now()
	o.MintScheduledRuns(cronCtx, now)
	if err := cronCtx.Err(); err != nil {
		t.Fatalf("MintScheduledRuns hit context deadline: %v", err)
	}
	if elapsed := time.Since(cronStart); elapsed > 350*time.Millisecond {
		t.Fatalf("MintScheduledRuns took %v under blocking PostStatus hook", elapsed)
	}
	var minted int
	if err := s.Pool().QueryRow(ctx, `
		SELECT count(*) FROM workflow_runs WHERE event = 'schedule' AND project_id = $1`, pid).Scan(&minted); err != nil {
		t.Fatalf("count scheduled runs: %v", err)
	}
	if minted != 1 {
		t.Fatalf("scheduled runs minted = %d, want 1", minted)
	}

	// AdvanceRun finishes a run and reports its terminal status through the
	// blocked hook, but returns immediately.
	finishRun := startRun(t, ctx, s, params(pid, wid, vid, "refs/heads/finish"), fillSeeds([]store.JobSeed{
		{Key: "finish", JobKey: "finish"},
	}))
	completeJob(t, ctx, s, jobByKey(t, ctx, s, finishRun.ID, "finish").ID, "success")
	advCtx, advCancel := context.WithTimeout(ctx, 400*time.Millisecond)
	defer advCancel()
	advStart := time.Now()
	if err := o.AdvanceRun(advCtx, finishRun.ID); err != nil {
		t.Fatalf("AdvanceRun: %v", err)
	}
	if err := advCtx.Err(); err != nil {
		t.Fatalf("AdvanceRun hit context deadline: %v", err)
	}
	if elapsed := time.Since(advStart); elapsed > 350*time.Millisecond {
		t.Fatalf("AdvanceRun took %v under blocking PostStatus hook", elapsed)
	}
	finished, err := s.Run(ctx, finishRun.ID)
	if err != nil {
		t.Fatalf("finished run: %v", err)
	}
	if finished.Status != "completed" || finished.Conclusion != "success" {
		t.Fatalf("finished run = %s/%s, want completed/success", finished.Status, finished.Conclusion)
	}
	if hookCalls.Load() == 0 {
		t.Fatal("status hooks were never invoked")
	}
}

func TestTriggerTickCoalesces(t *testing.T) {
	o := New(nil, zap.NewNop(), workflows.Compiler{})
	wake := o.WakeTick()
	o.TriggerTick()
	o.TriggerTick()
	o.TriggerTick()
	select {
	case <-wake:
	default:
		t.Fatal("expected WakeTick signal after TriggerTick")
	}
	select {
	case <-wake:
		t.Fatal("expected TriggerTick calls to coalesce into one signal")
	default:
	}
}
