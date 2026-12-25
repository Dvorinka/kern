package store

import (
	"context"
	"testing"
	"time"
)

func TestJobsReadyNotifications(t *testing.T) {
	s, ctx := testStore(t)
	pid, wid, vid := fixture(t, ctx, s)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatalf("org: %v", err)
	}
	conn, err := s.Pool().Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire listen conn: %v", err)
	}
	t.Cleanup(conn.Release)
	if _, err := conn.Exec(ctx, "LISTEN "+JobsReadyChannel); err != nil {
		t.Fatalf("listen: %v", err)
	}
	expect := func(what string) {
		t.Helper()
		wctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		for {
			n, err := conn.Conn().WaitForNotification(wctx)
			if err != nil {
				t.Fatalf("wait notification for %s: %v", what, err)
			}
			if n.Payload == org.ID.String() {
				return
			}
		}
	}

	run, err := s.CreateRun(ctx, CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
	}, []JobSeed{
		{Key: "a", JobKey: "a", RunsOn: []string{"ubuntu-latest"}, Needs: []string{}, Image: "ubuntu:24.04", TimeoutSeconds: 3600,
			Steps: []StepSeed{{Key: "main", Name: "main", Spec: map[string]any{"run": "echo a"}}}},
		{Key: "b", JobKey: "b", RunsOn: []string{"ubuntu-latest"}, Needs: []string{}, Image: "ubuntu:24.04", TimeoutSeconds: 3600,
			Steps: []StepSeed{{Key: "main", Name: "main", Spec: map[string]any{"run": "echo b"}}}},
	})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	jobs, err := s.JobsForRun(ctx, run.ID)
	if err != nil || len(jobs) != 2 {
		t.Fatalf("jobs: %v n=%d", err, len(jobs))
	}
	jobA, jobB := jobs[0], jobs[1]
	if err := s.SetJobQueued(ctx, jobA.ID); err != nil {
		t.Fatalf("set job A queued: %v", err)
	}
	expect("SetJobQueued A")
	if err := s.SetJobQueued(ctx, jobB.ID); err != nil {
		t.Fatalf("set job B queued: %v", err)
	}
	expect("SetJobQueued B")
	if n, _, err := s.PromoteQueuedRunsDetail(ctx); err != nil || n != 1 {
		t.Fatalf("promote: n=%d err=%v", n, err)
	}
	expect("PromoteQueuedRunsDetail")

	r := runner(t, ctx, s, "notify-runner")
	claimed, err := s.ClaimJob(ctx, r.ID, time.Minute)
	if err != nil || claimed == nil {
		t.Fatalf("claim: %v %+v", err, claimed)
	}
	if _, err := s.FinishJob(ctx, r.ID, claimed.Job.ID, "success", "", map[string]string{}, nil, ""); err != nil {
		t.Fatalf("finish: %v", err)
	}
	expect("FinishJob")

	if _, err := s.Pool().Exec(ctx, `UPDATE runners SET claims_paused = 'disk pressure' WHERE id = $1`, r.ID); err != nil {
		t.Fatalf("set paused: %v", err)
	}
	if err := s.Heartbeat(ctx, r.ID, HostMetrics{ClaimsPaused: ""}); err != nil {
		t.Fatalf("heartbeat clear paused: %v", err)
	}
	expect("Heartbeat clear claims_paused")
	if err := s.Heartbeat(ctx, r.ID, HostMetrics{ClaimsPaused: ""}); err != nil {
		t.Fatalf("heartbeat still clear: %v", err)
	}
	if err := s.SetRunnerDraining(ctx, org.ID, r.ID, true); err != nil {
		t.Fatalf("drain: %v", err)
	}
	if err := s.SetRunnerDraining(ctx, org.ID, r.ID, false); err != nil {
		t.Fatalf("undrain: %v", err)
	}
	expect("SetRunnerDraining false")

	if _, err := s.Pool().Exec(ctx, `
		UPDATE steps SET diagnosis = jsonb_build_object('remediation',
			jsonb_build_object('fix', jsonb_build_array('echo fixed')))
		WHERE job_id = $1 AND number = 1`, jobB.ID); err != nil {
		t.Fatalf("seed remediation diagnosis: %v", err)
	}
	fix, err := s.ApproveRemediation(ctx, org.ID, jobB.ID, 1)
	if err != nil || len(fix) != 1 || fix[0] != "echo fixed" {
		t.Fatalf("approve remediation: fix=%v err=%v", fix, err)
	}
	expect("ApproveRemediation")

	claimedB, err := s.ClaimJob(ctx, r.ID, time.Minute)
	if err != nil || claimedB == nil || claimedB.Job.ID != jobB.ID {
		t.Fatalf("claim B: %v %+v", err, claimedB)
	}
	ok, err := s.RequeueJob(ctx, r.ID, jobB.ID, "transient failure: retry")
	if err != nil || !ok {
		t.Fatalf("requeue: ok=%v err=%v", ok, err)
	}
	orgs, err := s.DueRetryOrgs(ctx, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatalf("due retry (future not_before): %v", err)
	}
	if len(orgs) != 0 {
		t.Fatalf("future not_before must not be due yet: %v", orgs)
	}
	if _, err := s.Pool().Exec(ctx, `UPDATE jobs SET not_before = now() - interval '1 second' WHERE id = $1`, jobB.ID); err != nil {
		t.Fatalf("make retry due: %v", err)
	}
	orgs, err = s.DueRetryOrgs(ctx, time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatalf("due retry orgs: %v", err)
	}
	if len(orgs) != 1 || orgs[0] != org.ID {
		t.Fatalf("due retry orgs = %v, want [%s]", orgs, org.ID)
	}
	orgs, err = s.DueRetryOrgs(ctx, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatalf("due retry orgs future since: %v", err)
	}
	if len(orgs) != 0 {
		t.Fatalf("since after not_before must filter out: %v", orgs)
	}
}
