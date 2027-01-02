package store

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestCASCRUDLRUEvictionAndSharedBlobRefs(t *testing.T) {
	s, ctx := testStore(t)
	pid, wid, vid := fixture(t, ctx, s)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatal(err)
	}

	sharedRef := "cas/artifacts/aa/bb/shared-digest"
	e1, err := s.UpsertCASEntry(ctx, org.ID, pid, "build", "1111111111111111", sharedRef, 100, time.Hour)
	if err != nil {
		t.Fatalf("upsert e1: %v", err)
	}
	e2, err := s.UpsertCASEntry(ctx, org.ID, pid, "build", "2222222222222222", "cas/build/cc/dd/unique2", 120, time.Hour)
	if err != nil {
		t.Fatalf("upsert e2: %v", err)
	}
	e3, err := s.UpsertCASEntry(ctx, org.ID, pid, "build", "3333333333333333", "cas/build/ee/ff/unique3", 130, time.Hour)
	if err != nil {
		t.Fatalf("upsert e3: %v", err)
	}

	got, err := s.LookupCASEntry(ctx, org.ID, pid, "build", "1111111111111111")
	if err != nil || got.ID != e1.ID || got.BlobRef != sharedRef {
		t.Fatalf("lookup e1 = (%+v, %v)", got, err)
	}
	// Wrong org cannot see the entry.
	if _, err := s.LookupCASEntry(ctx, uuid.New(), pid, "build", "1111111111111111"); err != ErrNotFound {
		t.Fatalf("cross-org lookup err = %v, want ErrNotFound", err)
	}

	// Deterministic LRU timestamps: e2 oldest, e3 middle, e1 newest.
	if _, err := s.pool.Exec(ctx, `UPDATE cas_entries SET last_used_at = now() - interval '3 hours' WHERE id = $1`, e2.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE cas_entries SET last_used_at = now() - interval '2 hours' WHERE id = $1`, e3.ID); err != nil {
		t.Fatal(err)
	}
	s.TouchCASEntry(ctx, e1.ID)

	count, totalBytes, err := s.ProjectCASStats(ctx, org.ID, pid)
	if err != nil || count != 3 || totalBytes != 350 {
		t.Fatalf("stats = (%d, %d, %v), want (3, 350, nil)", count, totalBytes, err)
	}

	// Evicting to 240 bytes drops oldest (e2, 120B), keeping e1 (100B) + e3 (130B) = 230B.
	evicted, err := s.DeleteProjectCASOverflow(ctx, pid, 240)
	if err != nil {
		t.Fatalf("evict overflow: %v", err)
	}
	if len(evicted) != 1 || evicted[0] != "cas/build/cc/dd/unique2" {
		t.Fatalf("evicted = %v, want [cas/build/cc/dd/unique2]", evicted)
	}

	// Expire e1 explicitly while an artifact still shares sharedRef.
	run, jobs := seedRun(t, ctx, s, CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
	}, 1)
	if _, err := s.CreateArtifactIfQuotas(ctx, run.ID, jobs[0].ID, "dup.tar.zst", sharedRef, 100, "sha-shared", 0, 0, 30); err != nil {
		t.Fatalf("create shared artifact: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE cas_entries SET expires_at = now() - interval '1 minute' WHERE id = $1`, e1.ID); err != nil {
		t.Fatal(err)
	}
	expired, err := s.PruneExpiredCAS(ctx)
	if err != nil || len(expired) != 1 || expired[0] != sharedRef {
		t.Fatalf("PruneExpiredCAS = (%v, %v), want [%s]", expired, err, sharedRef)
	}
	// Shared blob must remain protected while the artifact row references it.
	inUse, err := s.BlobRefInUse(ctx, sharedRef)
	if err != nil || !inUse {
		t.Fatalf("BlobRefInUse(shared while artifact exists) = (%v, %v), want (true, nil)", inUse, err)
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM artifacts WHERE blob_ref = $1`, sharedRef); err != nil {
		t.Fatal(err)
	}
	inUse, err = s.BlobRefInUse(ctx, sharedRef)
	if err != nil || inUse {
		t.Fatalf("BlobRefInUse(after artifact delete) = (%v, %v), want (false, nil)", inUse, err)
	}
}

func TestExpireUnmatchedJobsHostTrustBoundary(t *testing.T) {
	s, ctx := testStore(t)
	pid, wid, vid := fixture(t, ctx, s)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterRunner(ctx, RegisterRunnerParams{
		OrgID: org.ID, Name: "win-host", Hostname: "win-host", OS: "windows", Arch: "amd64",
		Labels: []string{"windows", "x64"}, Executor: "host", TokenHash: "h-win-host",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterRunner(ctx, RegisterRunnerParams{
		OrgID: org.ID, Name: "lin-docker", Hostname: "lin-docker", OS: "linux", Arch: "amd64",
		Labels: []string{"ubuntu-latest"}, Executor: "docker", TokenHash: "h-lin-docker",
	}); err != nil {
		t.Fatal(err)
	}

	makeJob := func(trust string, labels []string) Job {
		t.Helper()
		run, err := s.CreateRun(ctx, CreateRunParams{
			ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
			Event: "pull_request", Ref: "refs/heads/feat", TrustLevel: trust,
		}, []JobSeed{{
			Key: "j", JobKey: "j", RunsOn: labels, Needs: []string{}, Image: "ubuntu:24.04", TimeoutSeconds: 600,
		}})
		if err != nil {
			t.Fatal(err)
		}
		jobs, err := s.JobsForRun(ctx, run.ID)
		if err != nil || len(jobs) != 1 {
			t.Fatalf("jobs: %v len=%d", err, len(jobs))
		}
		if err := s.SetJobQueued(ctx, jobs[0].ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PromoteQueuedRuns(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(ctx, `UPDATE jobs SET queued_at = now() - interval '3 hours' WHERE id = $1`, jobs[0].ID); err != nil {
			t.Fatal(err)
		}
		return jobs[0]
	}

	blocked := makeJob("pull_request", []string{"self-hosted", "windows", "x64"})
	matched := makeJob("pull_request", []string{"ubuntu-latest"})

	runIDs, err := s.ExpireUnmatchedJobs(ctx, time.Hour)
	if err != nil {
		t.Fatalf("ExpireUnmatchedJobs: %v", err)
	}
	if len(runIDs) != 1 || runIDs[0] != blocked.RunID {
		t.Fatalf("expired runIDs = %v, want [%s]", runIDs, blocked.RunID)
	}
	gotBlocked, err := s.Job(ctx, blocked.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotBlocked.Status != "completed" || gotBlocked.Conclusion != "failure" || gotBlocked.Classification != "unmatched_runner" {
		t.Fatalf("blocked job = (%s, %s, %s)", gotBlocked.Status, gotBlocked.Conclusion, gotBlocked.Classification)
	}
	gotMatched, err := s.Job(ctx, matched.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotMatched.Status != "queued" {
		t.Fatalf("matched docker job should stay queued, got %s", gotMatched.Status)
	}
}

func TestJobResourceProfilesAndTestDurationMedians(t *testing.T) {
	s, ctx := testStore(t)
	pid, wid, vid := fixture(t, ctx, s)
	_, jobs := seedRun(t, ctx, s, CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", SHA: "abc", TrustLevel: "trusted",
	}, 2)

	for i, durSec := range []int{60, 120} {
		cpu := 100.0 + float64(i)*100.0
		mem := int64(512<<20) + int64(i)*(512<<20)
		if _, err := s.pool.Exec(ctx, `
			UPDATE jobs
			SET status = 'completed',
			    started_at = now() - make_interval(secs => $2 + 10),
			    completed_at = now() - interval '10 seconds',
			    metrics = jsonb_build_object('cpu_pct_peak', $3::double precision, 'mem_bytes_peak', $4::bigint)
			WHERE id = $1`, jobs[i].ID, durSec, cpu, mem); err != nil {
			t.Fatal(err)
		}
	}
	profiles, err := s.JobResourceProfiles(ctx, wid)
	if err != nil {
		t.Fatalf("JobResourceProfiles: %v", err)
	}
	p, ok := profiles["build"]
	if !ok || p.CPUMilli < 1800 || p.MemBytes < 900<<20 || p.MedianDuration < 80 || p.MedianDuration > 100 {
		t.Fatalf("unexpected profile for build: %+v", p)
	}

	if _, err := s.InsertTestResults(ctx, jobs[0].ID, []TestResultInput{
		{Name: "pkg/a::TestOne", Status: "pass", DurationMS: 1000},
		{Name: "pkg/b::TestTwo", Status: "pass", DurationMS: 400},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertTestResults(ctx, jobs[1].ID, []TestResultInput{
		{Name: "pkg/a::TestOne", Status: "pass", DurationMS: 3000},
	}); err != nil {
		t.Fatal(err)
	}
	meds, err := s.TestDurationMedians(ctx, pid)
	if err != nil {
		t.Fatalf("TestDurationMedians: %v", err)
	}
	if meds["pkg/a::TestOne"] != 2000 || meds["pkg/b::TestTwo"] != 400 {
		t.Fatalf("TestDurationMedians = %+v", meds)
	}
}
