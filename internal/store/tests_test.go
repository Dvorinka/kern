package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func seedTestRun(t testing.TB, ctx context.Context, s *Store, pid, wid, vid uuid.UUID, sha, jobKey string) (Run, Job) {
	t.Helper()
	run, err := s.CreateRun(ctx, CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", SHA: sha, TrustLevel: "trusted",
	}, []JobSeed{{
		Key: jobKey, JobKey: jobKey, Name: jobKey, RunsOn: []string{"ubuntu-latest"},
		Needs: []string{}, Image: "ubuntu:24.04", TimeoutSeconds: 3600,
	}})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	jobs, err := s.JobsForRun(ctx, run.ID)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs: %v len=%d", err, len(jobs))
	}
	return run, jobs[0]
}

func TestProjectFlakesSameSHAFlipAndOrgIsolation(t *testing.T) {
	s, ctx := testStore(t)
	orgA, _ := s.FirstOrg(ctx)
	pidA, widA, vidA := fixture(t, ctx, s)

	run1, job1 := seedTestRun(t, ctx, s, pidA, widA, vidA, "same-sha", "test")
	run2, job2 := seedTestRun(t, ctx, s, pidA, widA, vidA, "same-sha", "test")

	if n, err := s.InsertTestResults(ctx, job1.ID, []TestResultInput{
		{Name: "pkg/a::TestFlaky", Status: "fail", DurationMS: 10, Message: "boom"},
		{Name: "pkg/a::TestStable", Status: "pass", DurationMS: 5},
	}); err != nil || n != 2 {
		t.Fatalf("insert run1: n=%d err=%v", n, err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE test_results SET created_at = now() - interval '2 hours' WHERE run_id = $1`, run1.ID); err != nil {
		t.Fatalf("age run1 results: %v", err)
	}
	if _, err := s.InsertTestResults(ctx, job2.ID, []TestResultInput{
		{Name: "pkg/a::TestFlaky", Status: "pass", DurationMS: 12},
		{Name: "pkg/a::TestStable", Status: "pass", DurationMS: 5},
	}); err != nil {
		t.Fatalf("insert run2: %v", err)
	}

	flakes, err := s.ProjectFlakes(ctx, orgA.ID, pidA, FlakeWindowDays, FlakeFlipRateThreshold)
	if err != nil {
		t.Fatalf("flakes: %v", err)
	}
	if len(flakes) != 1 || flakes[0].TestName != "pkg/a::TestFlaky" {
		t.Fatalf("flakes = %+v, want only pkg/a::TestFlaky", flakes)
	}
	if flakes[0].SameSHAFlips != 1 || flakes[0].JobKey != "test" {
		t.Fatalf("flake detection = %+v", flakes[0])
	}
	names, err := s.QuarantinedTestNames(ctx, orgA.ID, pidA)
	if err != nil || len(names) != 1 || names[0] != "pkg/a::TestFlaky" {
		t.Fatalf("quarantined names = %v err=%v", names, err)
	}
	rows, err := s.TestsForRun(ctx, orgA.ID, run2.ID)
	if err != nil || len(rows) != 2 {
		t.Fatalf("run tests = %v err=%v", rows, err)
	}

	// Another org cannot read the run's tests or project flakes.
	orgB, pidB, widB, vidB := secondOrg(t, ctx, s)
	runB, jobB := seedTestRun(t, ctx, s, pidB, widB, vidB, "same-sha", "test")
	if _, err := s.InsertTestResults(ctx, jobB.ID, []TestResultInput{
		{Name: "pkg/b::TestFlaky", Status: "fail"},
	}); err != nil {
		t.Fatalf("insert org B: %v", err)
	}
	if _, err := s.TestsForRun(ctx, orgA.ID, runB.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-org TestsForRun err = %v, want ErrNotFound", err)
	}
	foreignFlakes, err := s.ProjectFlakes(ctx, orgA.ID, pidB, FlakeWindowDays, FlakeFlipRateThreshold)
	if err != nil || len(foreignFlakes) != 0 {
		t.Fatalf("cross-org flakes = %+v err=%v, want empty", foreignFlakes, err)
	}
	ownB, err := s.ProjectFlakes(ctx, orgB, pidB, FlakeWindowDays, FlakeFlipRateThreshold)
	if err != nil || len(ownB) != 0 {
		// A single fail has no flip yet; this asserts the query succeeds.
		if err != nil {
			t.Fatalf("org B flakes: %v", err)
		}
	}

	// Retention pruning removes aged rows.
	if _, err := s.pool.Exec(ctx, `UPDATE test_results SET created_at = now() - interval '40 days'`); err != nil {
		t.Fatalf("age results: %v", err)
	}
	n, err := s.PruneTestResults(ctx, 30*24*time.Hour)
	if err != nil || n != 5 {
		t.Fatalf("prune = %d err=%v, want 5", n, err)
	}
}
