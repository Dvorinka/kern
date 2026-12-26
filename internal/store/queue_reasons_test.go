package store

import (
	"strings"
	"testing"
)

func TestQueueReasonsPausedAndLabels(t *testing.T) {
	s, ctx := testStore(t)
	org, _ := s.FirstOrg(ctx)
	pid, wid, vid := fixture(t, ctx, s)
	params := CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
	}
	r := labeledRunner(t, ctx, s, "r-paused", []string{"ubuntu-latest"}, "docker")
	if _, err := s.pool.Exec(ctx, `UPDATE runners SET claims_paused = 'disk' WHERE id = $1`, r.ID); err != nil {
		t.Fatal(err)
	}
	pausedJob := seedDockerRun(t, ctx, s, params, false, []string{"ubuntu-latest"})[0]
	noLabel := seedDockerRun(t, ctx, s, params, false, []string{"windows-latest"})[0]

	reasons, err := s.QueueReasons(ctx, org.ID)
	if err != nil {
		t.Fatalf("QueueReasons: %v", err)
	}
	if got := reasons[pausedJob.ID]; !strings.Contains(got, "disk") {
		t.Fatalf("paused job reason = %q, want disk gate detail", got)
	}
	if got := reasons[noLabel.ID]; !strings.Contains(got, "no online runner") {
		t.Fatalf("unmatched job reason = %q, want label mismatch", got)
	}
}

func TestQueueReasonsDepthAndConcurrency(t *testing.T) {
	s, ctx := testStore(t)
	org, _ := s.FirstOrg(ctx)
	pid, wid, vid := fixture(t, ctx, s)
	params := CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
	}
	r := labeledRunner(t, ctx, s, "r-open", []string{"ubuntu-latest"}, "docker")

	first := seedDockerRun(t, ctx, s, params, false, []string{"ubuntu-latest"})[0]
	second := seedDockerRun(t, ctx, s, params, false, []string{"ubuntu-latest"})[0]
	if _, err := s.pool.Exec(ctx, `
		UPDATE jobs SET queued_at = now() - interval '2 minutes' WHERE id = $1`, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE jobs SET queued_at = now() - interval '1 minute' WHERE id = $1`, second.ID); err != nil {
		t.Fatal(err)
	}
	reasons, err := s.QueueReasons(ctx, org.ID)
	if err != nil {
		t.Fatalf("QueueReasons depth: %v", err)
	}
	if got := reasons[second.ID]; !strings.Contains(got, "behind 1 queued job") {
		t.Fatalf("second job reason = %q, want behind 1 queued job", got)
	}

	// Job-level concurrency group: the older job is running, so the newer one
	// names the busy group rather than a generic queue depth.
	if _, err := s.pool.Exec(ctx, `
		UPDATE jobs SET concurrency_group = 'deploy-prod',
			status = 'in_progress', runner_id = $1, started_at = now() WHERE id = $2`,
		r.ID, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE jobs SET concurrency_group = 'deploy-prod', queued_at = now() WHERE id = $1`,
		second.ID); err != nil {
		t.Fatal(err)
	}
	reasons, err = s.QueueReasons(ctx, org.ID)
	if err != nil {
		t.Fatalf("QueueReasons group: %v", err)
	}
	if got := reasons[second.ID]; !strings.Contains(got, "concurrency group deploy-prod is busy") {
		t.Fatalf("grouped job reason = %q", got)
	}

	// Project cap takes over once the group is cleared.
	if _, err := s.pool.Exec(ctx, `
		UPDATE jobs SET concurrency_group = '' WHERE id IN ($1, $2)`, first.ID, second.ID); err != nil {
		t.Fatal(err)
	}
	setProjectConcurrencyCap(t, ctx, s, pid, "1")
	reasons, err = s.QueueReasons(ctx, org.ID)
	if err != nil {
		t.Fatalf("QueueReasons cap: %v", err)
	}
	if got := reasons[second.ID]; !strings.Contains(got, "project concurrency cap") {
		t.Fatalf("capped job reason = %q", got)
	}
}
