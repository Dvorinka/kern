package store

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestScheduledWorkflowsLatestOnly(t *testing.T) {
	s, ctx := testStore(t)
	_, wfID, _ := fixture(t, ctx, s)

	// v1: valid + trusted with a schedule trigger.
	v1, err := s.PutWorkflowVersion(ctx, wfID, "sha-v1", "name: IT\non:\n  schedule:\n    - cron: '*/15 * * * *'",
		map[string]any{"triggers": map[string]any{"schedule": []map[string]any{{"cron": "*/15 * * * *"}}}},
		true, nil, nil, true)
	if err != nil {
		t.Fatalf("put v1: %v", err)
	}

	got, err := s.ScheduledWorkflows(ctx)
	if err != nil {
		t.Fatalf("ScheduledWorkflows v1: %v", err)
	}
	found := false
	for _, sw := range got {
		if sw.WorkflowID == wfID {
			found = true
			if sw.VersionID != v1.ID || len(sw.Schedules) != 1 || sw.Schedules[0] != "*/15 * * * *" {
				t.Fatalf("unexpected scheduled workflow v1: %+v", sw)
			}
		}
	}
	if !found {
		t.Fatalf("expected workflow %s in ScheduledWorkflows after v1", wfID)
	}

	// Ensure strict created_at ordering before writing v2.
	time.Sleep(15 * time.Millisecond)
	if _, err := s.PutWorkflowVersion(ctx, wfID, "sha-v2", "name: IT\non: push",
		map[string]any{"triggers": map[string]any{"push": map[string]any{}}},
		true, nil, nil, true); err != nil {
		t.Fatalf("put v2: %v", err)
	}

	got, err = s.ScheduledWorkflows(ctx)
	if err != nil {
		t.Fatalf("ScheduledWorkflows v2: %v", err)
	}
	for _, sw := range got {
		if sw.WorkflowID == wfID {
			t.Fatalf("stale v1 schedule still returned after v2 removed it: %+v", sw)
		}
	}

	// Untrusted v3 carrying a schedule must remain ignored.
	time.Sleep(15 * time.Millisecond)
	if _, err := s.PutWorkflowVersion(ctx, wfID, "sha-v3", "name: IT\non:\n  schedule:\n    - cron: '*/5 * * * *'",
		map[string]any{"triggers": map[string]any{"schedule": []map[string]any{{"cron": "*/5 * * * *"}}}},
		true, nil, nil, false); err != nil {
		t.Fatalf("put v3: %v", err)
	}
	got, err = s.ScheduledWorkflows(ctx)
	if err != nil {
		t.Fatalf("ScheduledWorkflows v3: %v", err)
	}
	for _, sw := range got {
		if sw.WorkflowID == wfID {
			t.Fatalf("untrusted v3 schedule must not be returned: %+v", sw)
		}
	}
}

func TestRunProjectsAndJobsForRunsInOrg(t *testing.T) {
	s, ctx := testStore(t)
	orgA, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatalf("orgA: %v", err)
	}
	pidA, wfA, vA := fixture(t, ctx, s)
	runA, _ := queueOne(t, ctx, s, pidA, wfA, vA, "trusted")

	_, pidB, wfB, vB := secondOrg(t, ctx, s)
	runB, _ := queueOne(t, ctx, s, pidB, wfB, vB, "trusted")

	projA, err := s.Project(ctx, orgA.ID, pidA.String())
	if err != nil {
		t.Fatalf("project A: %v", err)
	}
	m, err := s.RunProjects(ctx, []uuid.UUID{runA.ID, runB.ID})
	if err != nil {
		t.Fatalf("RunProjects: %v", err)
	}
	if m[runA.ID] != pidA {
		t.Fatalf("RunProjects[runA] = %s, want %s (proj %s)", m[runA.ID], pidA, projA.Slug)
	}
	if m[runB.ID] != pidB {
		t.Fatalf("RunProjects[runB] = %s, want %s", m[runB.ID], pidB)
	}

	jobs, err := s.JobsForRunsInOrg(ctx, orgA.ID, []uuid.UUID{runA.ID, runB.ID})
	if err != nil {
		t.Fatalf("JobsForRunsInOrg: %v", err)
	}
	if len(jobs) != 1 || jobs[0].RunID != runA.ID {
		t.Fatalf("JobsForRunsInOrg leaked cross-tenant jobs: %+v", jobs)
	}
}

func TestProjectSummariesAndRunnerActiveJobSummaries(t *testing.T) {
	s, ctx := testStore(t)
	orgA, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatalf("orgA: %v", err)
	}
	tag := uuid.NewString()[:8]
	p1, err := s.CreateProject(ctx, orgA.ID, "sum-one-"+tag, "Summary One", "", "o/one", "", "main")
	if err != nil {
		t.Fatalf("create p1: %v", err)
	}
	p2, err := s.CreateProject(ctx, orgA.ID, "sum-two-"+tag, "Summary Two", "", "o/two", "", "main")
	if err != nil {
		t.Fatalf("create p2: %v", err)
	}
	if err := s.PutProjectSetting(ctx, p1.ID, "icon_path", "logo.svg"); err != nil {
		t.Fatalf("PutProjectSetting: %v", err)
	}
	wf1, err := s.UpsertWorkflow(ctx, p1.ID, ".github/workflows/ci.yml", "CI")
	if err != nil {
		t.Fatalf("wf1: %v", err)
	}
	v1, err := s.PutWorkflowVersion(ctx, wf1.ID, "abc1", "name: CI", map[string]any{}, true, nil, nil, true)
	if err != nil {
		t.Fatalf("v1: %v", err)
	}

	// Passing run on main
	rPass, _ := queueOne(t, ctx, s, p1.ID, wf1.ID, v1.ID, "trusted")
	if _, err := s.pool.Exec(ctx, `UPDATE workflow_runs SET status='completed', conclusion='success', completed_at=now() WHERE id=$1`, rPass.ID); err != nil {
		t.Fatalf("mark rPass: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE jobs SET status='completed', conclusion='success', completed_at=now() WHERE run_id=$1`, rPass.ID); err != nil {
		t.Fatalf("mark rPass jobs: %v", err)
	}
	// Failing run on main
	rFail, _ := queueOne(t, ctx, s, p1.ID, wf1.ID, v1.ID, "trusted")
	if _, err := s.pool.Exec(ctx, `UPDATE workflow_runs SET status='completed', conclusion='failure', completed_at=now() WHERE id=$1`, rFail.ID); err != nil {
		t.Fatalf("mark rFail: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE jobs SET status='completed', conclusion='failure', completed_at=now() WHERE run_id=$1`, rFail.ID); err != nil {
		t.Fatalf("mark rFail jobs: %v", err)
	}
	// Active run on main with job assigned to runnerA
	rActive, jActive := queueOne(t, ctx, s, p1.ID, wf1.ID, v1.ID, "trusted")
	runnerA := orgRunner(t, ctx, s, orgA.ID, "ra")
	if _, err := s.pool.Exec(ctx, `UPDATE workflow_runs SET status='in_progress', started_at=now() WHERE id=$1`, rActive.ID); err != nil {
		t.Fatalf("mark rActive: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE jobs SET status='in_progress', runner_id=$2, started_at=now() WHERE id=$1`, jActive.ID, runnerA.ID); err != nil {
		t.Fatalf("mark jActive: %v", err)
	}

	// Foreign org runner with an active job that must NOT leak to orgA.
	orgB, pidB, wfB, vB := secondOrg(t, ctx, s)
	_, jB := queueOne(t, ctx, s, pidB, wfB, vB, "trusted")
	runnerB := orgRunner(t, ctx, s, orgB, "rb")
	if _, err := s.pool.Exec(ctx, `UPDATE jobs SET status='in_progress', runner_id=$2, started_at=now() WHERE id=$1`, jB.ID, runnerB.ID); err != nil {
		t.Fatalf("mark jB: %v", err)
	}

	sums, err := s.ProjectSummaries(ctx, orgA.ID, []Project{p1, p2})
	if err != nil {
		t.Fatalf("ProjectSummaries: %v", err)
	}
	s1 := sums[p1.Slug]
	if s1.TotalRuns != 3 || s1.CompletedRuns != 2 || s1.SuccessRuns != 1 || s1.FailedRuns != 1 || s1.ActiveRuns != 1 || s1.WorkflowCount != 1 {
		t.Fatalf("unexpected p1 summary counts: %+v", s1)
	}
	if s1.IconPath != "logo.svg" {
		t.Fatalf("p1 IconPath = %q, want logo.svg", s1.IconPath)
	}
	if len(s1.RecentRuns) != 3 {
		t.Fatalf("p1 RecentRuns len = %d, want 3", len(s1.RecentRuns))
	}
	if s1.MainRun == nil || len(s1.MainJobs) != 1 {
		t.Fatalf("expected p1 MainRun and MainJobs populated: %+v", s1)
	}
	s2 := sums[p2.Slug]
	if s2.TotalRuns != 0 || s2.WorkflowCount != 0 {
		t.Fatalf("expected empty summary for p2, got %+v", s2)
	}

	activeMap, err := s.RunnerActiveJobSummaries(ctx, orgA.ID, []uuid.UUID{runnerA.ID, runnerB.ID})
	if err != nil {
		t.Fatalf("RunnerActiveJobSummaries: %v", err)
	}
	if len(activeMap[runnerB.ID]) != 0 {
		t.Fatalf("foreign runnerB active jobs leaked into orgA: %+v", activeMap[runnerB.ID])
	}
	gotA := activeMap[runnerA.ID]
	if len(gotA) != 1 || gotA[0].ProjectSlug != p1.Slug || gotA[0].WorkflowName != "CI" || gotA[0].JobKey != "build" || gotA[0].Key != "j1" {
		t.Fatalf("unexpected runnerA active job summary: %+v", gotA)
	}
}
