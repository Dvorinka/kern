package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestLoginAttemptsBucketsResetAndPrune(t *testing.T) {
	s, ctx := testStore(t)
	key := "login-bucket-" + uuid.NewString()

	if n, err := s.LoginAttempts(ctx, key, time.Minute); err != nil || n != 0 {
		t.Fatalf("initial attempts = %d err=%v, want 0", n, err)
	}
	for i := 0; i < 3; i++ {
		if err := s.RecordLoginAttempt(ctx, key, time.Minute); err != nil {
			t.Fatalf("record %d: %v", i, err)
		}
	}
	if n, err := s.LoginAttempts(ctx, key, time.Minute); err != nil || n != 3 {
		t.Fatalf("attempts = %d err=%v, want 3", n, err)
	}
	if err := s.ResetLoginAttempts(ctx, key); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if n, err := s.LoginAttempts(ctx, key, time.Minute); err != nil || n != 0 {
		t.Fatalf("attempts after reset = %d err=%v, want 0", n, err)
	}

	if err := s.RecordLoginAttempt(ctx, key, time.Minute); err != nil {
		t.Fatalf("record current: %v", err)
	}
	old := time.Now().Add(-2 * time.Hour).Truncate(time.Minute)
	if _, err := s.Pool().Exec(ctx, `
		INSERT INTO login_attempts (bucket_key, window_start, attempts)
		VALUES ($1, $2, 5)`, key, old); err != nil {
		t.Fatalf("insert old bucket: %v", err)
	}
	if n, err := s.LoginAttempts(ctx, key, time.Minute); err != nil || n != 1 {
		t.Fatalf("attempts including old bucket = %d err=%v, want 1", n, err)
	}
	n, err := s.PruneLoginAttempts(ctx, time.Hour)
	if err != nil || n < 1 {
		t.Fatalf("prune = %d err=%v, want >=1", n, err)
	}
	var oldLeft int
	if err := s.Pool().QueryRow(ctx, `
		SELECT count(*) FROM login_attempts WHERE bucket_key = $1 AND window_start = $2`, key, old).Scan(&oldLeft); err != nil {
		t.Fatalf("count old: %v", err)
	}
	if oldLeft != 0 {
		t.Fatalf("old bucket survived prune: %d", oldLeft)
	}
}

func seedQuotaProject(t *testing.T, ctx context.Context, s *Store, orgID uuid.UUID, label string) (uuid.UUID, uuid.UUID, uuid.UUID) {
	t.Helper()
	p, err := s.CreateProject(ctx, orgID, "q-"+label, "Quota "+label, "", "q/"+label, "", "main")
	if err != nil {
		t.Fatalf("project %s: %v", label, err)
	}
	wf, err := s.UpsertWorkflow(ctx, p.ID, ".github/workflows/q-"+label+".yml", "Quota")
	if err != nil {
		t.Fatalf("workflow %s: %v", label, err)
	}
	v, err := s.PutWorkflowVersion(ctx, wf.ID, "sha-"+label, "name: Quota", map[string]any{}, true, nil, nil, true)
	if err != nil {
		t.Fatalf("version %s: %v", label, err)
	}
	return p.ID, wf.ID, v.ID
}

func seedQuotaRun(t *testing.T, ctx context.Context, s *Store, pid, wid, vid uuid.UUID) (Run, Job) {
	t.Helper()
	run, err := s.CreateRun(ctx, CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
	}, []JobSeed{{
		Key: "build", JobKey: "build", Name: "Build",
		Needs: []string{}, RunsOn: []string{"ubuntu-latest"}, Image: "ubuntu:24.04", TimeoutSeconds: 3600,
	}})
	if err != nil {
		t.Fatalf("seed run: %v", err)
	}
	jobs, err := s.JobsForRun(ctx, run.ID)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("seed jobs: %v len=%d", err, len(jobs))
	}
	return run, jobs[0]
}

// Org-wide run rate limits are serialized on the org row so concurrent
// triggers cannot overshoot the hourly cap, and another org is unaffected.
func TestOrgRunQuotaConcurrentAndIsolated(t *testing.T) {
	s, ctx := testStore(t)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatalf("first org: %v", err)
	}
	const racers = 4
	const limit = 2
	types := make([]struct{ pid, wid, vid uuid.UUID }, racers)
	for i := range types {
		types[i].pid, types[i].wid, types[i].vid = seedQuotaProject(t, ctx, s, org.ID, fmt.Sprintf("%s-%d", uuid.NewString()[:8], i))
	}

	var wg sync.WaitGroup
	errs := make([]error, racers)
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = s.CreateRun(ctx, CreateRunParams{
				ProjectID: types[i].pid, WorkflowID: types[i].wid, WorkflowVersionID: types[i].vid,
				Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted", MaxRunsPerHour: limit,
			}, nil)
		}(i)
	}
	wg.Wait()
	ok, quota := 0, 0
	for i, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrOrgRunQuota):
			quota++
		default:
			t.Fatalf("racer %d unexpected error: %v", i, err)
		}
	}
	if ok != limit || quota != racers-limit {
		t.Fatalf("org run quota race: %d succeeded, %d rejected, want %d/%d", ok, quota, limit, racers-limit)
	}

	other, err := s.Bootstrap(ctx, "q-other-"+uuid.NewString()[:8], "Other Org",
		"q-other-"+uuid.NewString()[:8]+"@example.test", "Owner", "x")
	if err != nil {
		t.Fatalf("other org: %v", err)
	}
	pid, wid, vid := seedQuotaProject(t, ctx, s, other.OrgID, "other-"+uuid.NewString()[:8])
	if _, err := s.CreateRun(ctx, CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted", MaxRunsPerHour: limit,
	}, nil); err != nil {
		t.Fatalf("another org must have its own run quota: %v", err)
	}
}

// Org-wide artifact byte caps serialize across projects of the same org and
// reject the overflow with ErrOrgBlobQuota.
func TestOrgBlobQuotaConcurrentAcrossProjects(t *testing.T) {
	s, ctx := testStore(t)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatalf("first org: %v", err)
	}
	const racers = 4
	const quota = int64(2 << 20)
	const size = int64(1 << 20)
	type target struct {
		run Run
		job Job
	}
	targets := make([]target, racers)
	for i := range targets {
		pid, wid, vid := seedQuotaProject(t, ctx, s, org.ID, fmt.Sprintf("%s-%d", uuid.NewString()[:8], i))
		targets[i].run, targets[i].job = seedQuotaRun(t, ctx, s, pid, wid, vid)
	}

	var wg sync.WaitGroup
	errs := make([]error, racers)
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = s.CreateArtifactIfQuotas(ctx, targets[i].run.ID, targets[i].job.ID,
				fmt.Sprintf("a%d", i), fmt.Sprintf("blob/%d", i), size, "sha", 0, quota, 0)
		}(i)
	}
	wg.Wait()
	ok, orgQuota := 0, 0
	for i, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrOrgBlobQuota):
			orgQuota++
		default:
			t.Fatalf("racer %d unexpected error: %v", i, err)
		}
	}
	if ok != 2 || orgQuota != racers-2 {
		t.Fatalf("org blob quota race: %d succeeded, %d rejected, want 2/%d", ok, orgQuota, racers-2)
	}
	_, bytes, _, _, err := s.ArtifactStats(ctx, org.ID, nil)
	if err != nil {
		t.Fatalf("artifact stats: %v", err)
	}
	if bytes > quota {
		t.Fatalf("org artifact bytes %d exceed quota %d", bytes, quota)
	}
}

// Same-name overwrite subtracts the replaced artifact from the org total.
func TestOrgBlobQuotaOverwrite(t *testing.T) {
	s, ctx := testStore(t)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatalf("first org: %v", err)
	}
	pid, wid, vid := seedQuotaProject(t, ctx, s, org.ID, "overwrite-"+uuid.NewString()[:8])
	run, job := seedQuotaRun(t, ctx, s, pid, wid, vid)
	const quota = int64(2 << 20)
	const size = int64(1 << 20)
	if _, err := s.CreateArtifactIfQuotas(ctx, run.ID, job.ID, "a", "b1", size, "s", 0, quota, 0); err != nil {
		t.Fatalf("first: %v", err)
	}
	if _, err := s.CreateArtifactIfQuotas(ctx, run.ID, job.ID, "b", "b2", size, "s", 0, quota, 0); err != nil {
		t.Fatalf("second: %v", err)
	}
	// Replacing "a" with the same size must fit (org total stays at quota).
	if _, err := s.CreateArtifactIfQuotas(ctx, run.ID, job.ID, "a", "b3", size, "s", 0, quota, 0); err != nil {
		t.Fatalf("overwrite should fit: %v", err)
	}
	if _, err := s.CreateArtifactIfQuotas(ctx, run.ID, job.ID, "c", "b4", 1, "s", 0, quota, 0); !errors.Is(err, ErrOrgBlobQuota) {
		t.Fatalf("expected org blob quota rejection, got %v", err)
	}
}
