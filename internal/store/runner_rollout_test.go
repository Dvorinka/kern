package store

import (
	"context"
	"testing"
	"time"

	"github.com/dvorinka/kern/internal/update"
)

func rolloutRunner(t testing.TB, ctx context.Context, s *Store, name, version, osName, arch string, labels []string) Runner {
	t.Helper()
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatalf("org: %v", err)
	}
	r, err := s.RegisterRunner(ctx, RegisterRunnerParams{
		OrgID: org.ID, Name: name, Hostname: name, OS: osName, Arch: arch,
		Labels: labels, Version: version, TokenHash: "h-" + name, Executor: "docker",
	})
	if err != nil {
		t.Fatalf("runner %s: %v", name, err)
	}
	return r
}

func TestRunnerRolloutOneAtATimePerPoolAndRelease(t *testing.T) {
	s, ctx := testStore(t)
	labels := []string{"self-hosted", "linux", "ubuntu-latest"}
	a := rolloutRunner(t, ctx, s, "roll-a", "v0.30.0", "linux", "amd64", labels)
	b := rolloutRunner(t, ctx, s, "roll-b", "v0.30.0", "linux", "amd64", labels)
	other := rolloutRunner(t, ctx, s, "roll-mac", "v0.30.0", "darwin", "arm64",
		[]string{"self-hosted", "macos"})

	res, err := s.AdvanceRunnerUpdate(ctx, a.ID, "v0.40.0", true, RunnerUpdateTimeout)
	if err != nil {
		t.Fatalf("advance a: %v", err)
	}
	if !res.Offer || res.State != "swapping" {
		t.Fatalf("first pool runner should acquire swap: %+v", res)
	}
	res, err = s.AdvanceRunnerUpdate(ctx, b.ID, "v0.40.0", true, RunnerUpdateTimeout)
	if err != nil {
		t.Fatalf("advance b: %v", err)
	}
	if res.Offer {
		t.Fatalf("second runner in same pool must wait: %+v", res)
	}
	res, err = s.AdvanceRunnerUpdate(ctx, other.ID, "v0.40.0", true, RunnerUpdateTimeout)
	if err != nil {
		t.Fatalf("advance other: %v", err)
	}
	if !res.Offer {
		t.Fatalf("different OS/arch pool should roll in parallel: %+v", res)
	}

	// The first healthy heartbeat reporting the target version clears the
	// holder immediately, releasing the pool lock for the next runner.
	if err := s.Heartbeat(ctx, a.ID, HostMetrics{Version: "v0.40.0"}); err != nil {
		t.Fatalf("matching heartbeat: %v", err)
	}
	got, err := s.Runner(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.UpdateState != "" || got.UpdateTargetVersion != "" || got.Draining {
		t.Fatalf("matching heartbeat did not clear rollout: %+v", got)
	}
	res, err = s.AdvanceRunnerUpdate(ctx, b.ID, "v0.40.0", true, RunnerUpdateTimeout)
	if err != nil {
		t.Fatalf("advance b after release: %v", err)
	}
	if !res.Offer {
		t.Fatalf("pool lock not released after matching heartbeat: %+v", res)
	}
}

func TestRunnerRolloutStartsOnClaimGatePausedRunner(t *testing.T) {
	s, ctx := testStore(t)
	r := rolloutRunner(t, ctx, s, "roll-paused", "v0.30.0", "linux", "amd64",
		[]string{"self-hosted", "linux", "ubuntu-latest"})
	if _, err := s.pool.Exec(ctx, `UPDATE runners SET claims_paused = 'disk' WHERE id = $1`, r.ID); err != nil {
		t.Fatalf("pause runner: %v", err)
	}
	res, err := s.AdvanceRunnerUpdate(ctx, r.ID, "v0.40.0", true, RunnerUpdateTimeout)
	if err != nil {
		t.Fatalf("advance paused runner: %v", err)
	}
	if !res.Offer || res.State != "swapping" {
		t.Fatalf("paused idle runner should be offered the update: %+v", res)
	}
	got, err := s.Runner(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Draining || got.UpdateState != "swapping" || got.UpdateTargetVersion != "v0.40.0" {
		t.Fatalf("paused runner update state = %+v", got)
	}
}

func TestRunnerRolloutDrainsActiveJobsBeforeSwap(t *testing.T) {
	s, ctx := testStore(t)
	r := rolloutRunner(t, ctx, s, "roll-drain", "v0.30.0", "linux", "amd64",
		[]string{"self-hosted", "linux", "ubuntu-latest"})
	pid, wid, vid := fixture(t, ctx, s)
	queueJob(t, ctx, s, pid, wid, vid, "trusted", false)
	claim, err := s.ClaimJob(ctx, r.ID, 30*time.Second)
	if err != nil || claim == nil {
		t.Fatalf("setup claim: claim=%v err=%v", claim, err)
	}

	res, err := s.AdvanceRunnerUpdate(ctx, r.ID, "v0.40.0", true, RunnerUpdateTimeout)
	if err != nil {
		t.Fatalf("advance with active job: %v", err)
	}
	if res.Offer || res.State != "draining" {
		t.Fatalf("must drain active work before offering swap: %+v", res)
	}
	got, _ := s.Runner(ctx, r.ID)
	if !got.Draining || got.UpdateState != "draining" {
		t.Fatalf("runner not draining during rollout: %+v", got)
	}

	if _, err := s.FinishJob(ctx, r.ID, claim.Job.ID, "success", "", map[string]string{}, nil, ""); err != nil {
		t.Fatalf("finish job: %v", err)
	}
	res, err = s.AdvanceRunnerUpdate(ctx, r.ID, "v0.40.0", true, RunnerUpdateTimeout)
	if err != nil {
		t.Fatalf("advance after drain: %v", err)
	}
	if !res.Offer || res.State != "swapping" {
		t.Fatalf("idle drained runner should swap: %+v", res)
	}
}

func TestRunnerRolloutUpdatesOperatorDrainedRunnerAndPreservesDrain(t *testing.T) {
	s, ctx := testStore(t)
	labels := []string{"self-hosted", "linux", "ubuntu-latest"}
	r := rolloutRunner(t, ctx, s, "roll-drained-update", "v0.30.0", "linux", "amd64", labels)
	if err := s.SetRunnerDraining(ctx, r.OrgID, r.ID, true); err != nil {
		t.Fatalf("drain: %v", err)
	}
	got, _ := s.Runner(ctx, r.ID)
	if !got.Draining || got.DrainReason != "manual" {
		t.Fatalf("operator drain not recorded: %+v", got)
	}
	res, err := s.AdvanceRunnerUpdate(ctx, r.ID, "v0.40.0", true, RunnerUpdateTimeout)
	if err != nil {
		t.Fatalf("advance drained runner: %v", err)
	}
	if !res.Offer || res.State != "swapping" {
		t.Fatalf("drained idle runner should still swap: %+v", res)
	}
	got, _ = s.Runner(ctx, r.ID)
	if !got.Draining || got.DrainReason != "manual" || got.UpdateState != "swapping" || got.UpdateTargetVersion != "v0.40.0" {
		t.Fatalf("drain reason not preserved during update: %+v", got)
	}
	if err := s.ReportRunnerUpdate(ctx, r.ID, "applied", "v0.40.0", ""); err != nil {
		t.Fatalf("report applied: %v", err)
	}
	if err := s.Heartbeat(ctx, r.ID, HostMetrics{Version: "v0.40.0"}); err != nil {
		t.Fatalf("heartbeat target version: %v", err)
	}
	got, _ = s.Runner(ctx, r.ID)
	if !got.Draining || got.DrainReason != "manual" || got.Status != "draining" {
		t.Fatalf("operator drain not preserved after update converged: %+v", got)
	}
	if got.UpdateState != "" || got.UpdateTargetVersion != "" {
		t.Fatalf("update state not cleared after convergence: %+v", got)
	}
	if err := s.SetRunnerDraining(ctx, r.OrgID, r.ID, false); err != nil {
		t.Fatalf("undrain: %v", err)
	}
	got, _ = s.Runner(ctx, r.ID)
	if got.Draining || got.DrainReason != "" || got.Status != "online" {
		t.Fatalf("undrain did not clear drain state: %+v", got)
	}
}

func TestSetRunnerAutoUpdateClearsStickyFailureForRetry(t *testing.T) {
	s, ctx := testStore(t)
	r := rolloutRunner(t, ctx, s, "roll-retry", "v0.30.0", "linux", "amd64",
		[]string{"self-hosted", "linux", "ubuntu-latest"})
	if err := s.ReportRunnerUpdate(ctx, r.ID, "failed", "v0.40.0", "pull failed"); err != nil {
		t.Fatalf("report failed: %v", err)
	}
	got, _ := s.Runner(ctx, r.ID)
	if got.UpdateState != "failed" || got.UpdateError == "" {
		t.Fatalf("failure not recorded: %+v", got)
	}
	if err := s.SetRunnerAutoUpdate(ctx, r.OrgID, r.ID, true); err != nil {
		t.Fatalf("re-enable auto-update: %v", err)
	}
	got, _ = s.Runner(ctx, r.ID)
	if got.UpdateState != "" || got.UpdateTargetVersion != "" || got.UpdateError != "" || !got.AutoUpdate {
		t.Fatalf("retry did not clear sticky failure: %+v", got)
	}
	res, err := s.AdvanceRunnerUpdate(ctx, r.ID, "v0.40.0", true, RunnerUpdateTimeout)
	if err != nil || !res.Offer {
		t.Fatalf("retry did not offer update: res=%+v err=%v", res, err)
	}
}

func TestRunnerRolloutTimeoutRollback(t *testing.T) {
	s, ctx := testStore(t)
	labels := []string{"self-hosted", "linux", "ubuntu-latest"}
	a := rolloutRunner(t, ctx, s, "roll-timeout-a", "v0.30.0", "linux", "amd64", labels)
	b := rolloutRunner(t, ctx, s, "roll-timeout-b", "v0.30.0", "linux", "amd64", labels)
	res, err := s.AdvanceRunnerUpdate(ctx, a.ID, "v0.40.0", true, RunnerUpdateTimeout)
	if err != nil || !res.Offer {
		t.Fatalf("acquire: res=%+v err=%v", res, err)
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE runners SET update_started_at = now() - interval '6 minutes' WHERE id = $1`, a.ID); err != nil {
		t.Fatal(err)
	}
	events, err := s.ExpireRunnerUpdateTimeouts(ctx, RunnerUpdateTimeout)
	if err != nil {
		t.Fatalf("expire: %v", err)
	}
	found := false
	for _, ev := range events {
		if ev.ID == a.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("timeout did not return event: %+v", events)
	}
	got, _ := s.Runner(ctx, a.ID)
	if got.UpdateState != "rollback" || got.UpdateError == "" || got.Draining {
		t.Fatalf("timeout runner state = %+v", got)
	}
	res, err = s.AdvanceRunnerUpdate(ctx, b.ID, "v0.40.0", true, RunnerUpdateTimeout)
	if err != nil || !res.Offer {
		t.Fatalf("rollback did not release pool: res=%+v err=%v", res, err)
	}
}

func TestClaimJobMinRunnerVersionQuarantine(t *testing.T) {
	s, ctx := testStore(t)
	labels := []string{"self-hosted", "linux", "ubuntu-latest"}
	old := rolloutRunner(t, ctx, s, "quar-old", "v0.30.0", "linux", "amd64", labels)
	good := rolloutRunner(t, ctx, s, "quar-good", "v0.40.0", "linux", "amd64", labels)
	org, _ := s.FirstOrg(ctx)
	if err := s.PutOrgSetting(ctx, org.ID, "min_runner_version", "v0.40.0"); err != nil {
		t.Fatal(err)
	}
	pid, wid, vid := fixture(t, ctx, s)
	queueJob(t, ctx, s, pid, wid, vid, "trusted", false)

	if c, err := s.ClaimJob(ctx, old.ID, 30*time.Second); err != nil || c != nil {
		t.Fatalf("non-compliant runner claimed while compliant peer covers labels: claim=%v err=%v", c, err)
	}
	claim, err := s.ClaimJob(ctx, good.ID, 30*time.Second)
	if err != nil || claim == nil {
		t.Fatalf("compliant runner did not claim: claim=%v err=%v", claim, err)
	}
	if _, err := s.FinishJob(ctx, good.ID, claim.Job.ID, "success", "", map[string]string{}, nil, ""); err != nil {
		t.Fatal(err)
	}

	// With no compliant peer online the old runner may still work (fallback).
	if err := s.SetRunnerDraining(ctx, org.ID, good.ID, true); err != nil {
		t.Fatal(err)
	}
	jobs := queueJob(t, ctx, s, pid, wid, vid, "trusted", false)
	c, err := s.ClaimJob(ctx, old.ID, 30*time.Second)
	if err != nil {
		t.Fatalf("fallback claim: %v", err)
	}
	if c == nil || c.Job.ID != jobs[0].ID {
		t.Fatalf("old runner did not get fallback claim with zero compliant peers: %+v", c)
	}
}

func TestClaimJobQuarantineDevRunners(t *testing.T) {
	s, ctx := testStore(t)
	labels := []string{"self-hosted", "linux", "ubuntu-latest"}
	dev := rolloutRunner(t, ctx, s, "quar-dev", "dev", "linux", "amd64", labels)
	good := rolloutRunner(t, ctx, s, "quar-dev-good", "v0.40.0", "linux", "amd64", labels)
	org, _ := s.FirstOrg(ctx)
	if err := s.PutOrgSetting(ctx, org.ID, "quarantine_dev_runners", "on"); err != nil {
		t.Fatal(err)
	}
	// Sanity-check the Go compliance helper matches the SQL policy.
	if storeCompliant := RunnerVersionCompliant("dev", "", true); storeCompliant {
		t.Fatal("dev version must not be compliant when quarantine_dev_runners is on")
	}
	if !RunnerVersionCompliant("v0.40.0", "v0.40.0", true) {
		t.Fatal("v0.40.0 must satisfy min_runner_version v0.40.0")
	}
	if !update.Newer("v0.30.0", "v0.40.0") {
		t.Fatal("test fixture versions are not ordered")
	}

	pid, wid, vid := fixture(t, ctx, s)
	queueJob(t, ctx, s, pid, wid, vid, "trusted", false)
	if c, err := s.ClaimJob(ctx, dev.ID, 30*time.Second); err != nil || c != nil {
		t.Fatalf("dev runner claimed while compliant peer covers labels: claim=%v err=%v", c, err)
	}
	claim, err := s.ClaimJob(ctx, good.ID, 30*time.Second)
	if err != nil || claim == nil {
		t.Fatalf("compliant runner did not claim: claim=%v err=%v", claim, err)
	}
	if _, err := s.FinishJob(ctx, good.ID, claim.Job.ID, "success", "", map[string]string{}, nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRunnerDraining(ctx, org.ID, good.ID, true); err != nil {
		t.Fatal(err)
	}
	jobs := queueJob(t, ctx, s, pid, wid, vid, "trusted", false)
	c, err := s.ClaimJob(ctx, dev.ID, 30*time.Second)
	if err != nil {
		t.Fatalf("dev fallback claim: %v", err)
	}
	if c == nil || c.Job.ID != jobs[0].ID {
		t.Fatalf("dev runner did not get fallback claim with zero compliant peers: %+v", c)
	}
}
