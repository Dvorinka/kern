package store

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func firstUserID(t testing.TB, ctx context.Context, s *Store) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := s.Pool().QueryRow(ctx, `SELECT id FROM users ORDER BY created_at LIMIT 1`).Scan(&id); err != nil {
		t.Fatalf("first user: %v", err)
	}
	return id
}

func backdateRun(t testing.TB, ctx context.Context, s *Store, runID uuid.UUID, status, conclusion string, age time.Duration) {
	t.Helper()
	if _, err := s.Pool().Exec(ctx, `
		UPDATE workflow_runs
		SET status = $2, conclusion = $3,
		    started_at = now() - make_interval(secs => $4 + 60),
		    completed_at = now() - make_interval(secs => $4),
		    created_at = now() - make_interval(secs => $4 + 120)
		WHERE id = $1`, runID, status, conclusion, int64(age.Seconds())); err != nil {
		t.Fatalf("backdate run: %v", err)
	}
}

func TestProjectArchiveAndDeleteLifecycle(t *testing.T) {
	s, ctx := testStore(t)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatal(err)
	}
	userID := firstUserID(t, ctx, s)
	slug := "purge-" + uuid.NewString()[:8]
	p, err := s.CreateProject(ctx, org.ID, slug, "Purge", "", "org/purge", "", "main")
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	keepSlug := "keep-" + uuid.NewString()[:8]
	keep, err := s.CreateProject(ctx, org.ID, keepSlug, "Keep", "", "org/keep", "", "main")
	if err != nil {
		t.Fatalf("create keep project: %v", err)
	}

	// Archive round-trip.
	archived, err := s.SetProjectArchived(ctx, org.ID, slug, true)
	if err != nil || !archived.Archived || archived.ArchivedAt == nil {
		t.Fatalf("archive = %+v, err=%v", archived, err)
	}
	if got, err := s.Project(ctx, org.ID, slug); err != nil || !got.Archived {
		t.Fatalf("project after archive = %+v err=%v", got, err)
	}
	if _, err := s.SetProjectArchived(ctx, org.ID, "does-not-exist", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("archive missing project err=%v, want ErrNotFound", err)
	}
	if un, err := s.SetProjectArchived(ctx, org.ID, slug, false); err != nil || un.Archived {
		t.Fatalf("unarchive = %+v err=%v", un, err)
	}

	wf, err := s.UpsertWorkflow(ctx, p.ID, ".github/workflows/ci.yml", "CI")
	if err != nil {
		t.Fatalf("workflow: %v", err)
	}
	content := "name: purge-" + uuid.NewString()
	version, err := s.PutWorkflowVersion(ctx, wf.ID, "deadbeef", content, map[string]any{}, true, nil, nil, true)
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	bundleRef := "sources/" + org.ID.String() + "/" + slug + "/bundle.tar.gz"
	run, err := s.CreateRun(ctx, CreateRunParams{
		ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: version.ID,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
		Source: map[string]any{"bundle_ref": bundleRef, "pr_number": 12},
	}, []JobSeed{{
		Key: "build", JobKey: "build", RunsOn: []string{"ubuntu-latest"},
		Needs: []string{}, Image: "ubuntu:24.04", TimeoutSeconds: 3600,
	}})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	jobs, err := s.JobsForRun(ctx, run.ID)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs = %v err=%v", jobs, err)
	}
	job := jobs[0]
	if err := s.SetJobQueued(ctx, job.ID); err != nil {
		t.Fatalf("queue job: %v", err)
	}
	if _, err := s.PromoteQueuedRuns(ctx); err != nil {
		t.Fatalf("promote runs: %v", err)
	}

	// Every project-owned table has a row to cascade.
	artifactRef := "artifacts/" + run.ID.String() + "/out.tar.gz"
	if _, err := s.CreateArtifactIfQuota(ctx, run.ID, job.ID, "out.tar.gz", artifactRef, 123, "sha", 0, 90); err != nil {
		t.Fatalf("artifact: %v", err)
	}
	cacheRef := "cache/" + p.ID.String() + "/trusted/k-1.tar.gz"
	if _, err := s.SaveCacheEntry(ctx, p.ID, "k", "", "trusted", cacheRef, 456); err != nil {
		t.Fatalf("cache: %v", err)
	}
	if err := s.UpsertSecret(ctx, org.ID, &p.ID, nil, "SECRET_TOKEN", []byte("cipher"), []byte("nonce")); err != nil {
		t.Fatalf("secret: %v", err)
	}
	if err := s.UpsertVar(ctx, p.ID, "VAR_A", "value"); err != nil {
		t.Fatalf("var: %v", err)
	}
	env, err := s.PutEnvironment(ctx, p.ID, "prod", EnvironmentInput{})
	if err != nil {
		t.Fatalf("environment: %v", err)
	}
	if _, err := s.Pool().Exec(ctx, `
		INSERT INTO deployments (project_id, environment_id, ref, sha, status)
		VALUES ($1, $2, 'refs/heads/main', 'deadbeef', 'success')`, p.ID, env.ID); err != nil {
		t.Fatalf("deployment: %v", err)
	}
	if _, err := s.CreateInvite(ctx, AccessInvite{
		OrgID: org.ID, ProjectID: p.ID, CreatedBy: userID, Profile: "contributor",
		GitHubLogin: "someone", SecretHash: "hash-" + uuid.NewString(), TokenTTLSeconds: 3600,
		MaxConcurrentJobs: 1, ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("invite: %v", err)
	}
	if _, err := s.CreatePreview(ctx, org.ID, p.ID, run.ID, job.ID, userID, 8080,
		"preview-hash-"+uuid.NewString(), time.Hour); err != nil {
		t.Fatalf("preview: %v", err)
	}
	if _, err := s.InsertTestResults(ctx, job.ID, []TestResultInput{{Name: "TestA", Status: "pass", DurationMS: 5}}); err != nil {
		t.Fatalf("test result: %v", err)
	}
	if err := s.EnqueueNotify(ctx, org.ID, p.ID, run.ID, "https://example.invalid/hook", []byte(`{}`)); err != nil {
		t.Fatalf("notify: %v", err)
	}
	if _, err := s.Pool().Exec(ctx, `
		INSERT INTO releases (project_id, org_id, tag, name) VALUES ($1, $2, 'v1.0.0', 'Release')`,
		p.ID, org.ID); err != nil {
		t.Fatalf("release: %v", err)
	}
	logRef := "logs/" + run.ID.String() + "/" + job.ID.String() + "/1.log"
	summaryRef := "summaries/" + job.ID.String() + "/1.md"
	if _, err := s.Pool().Exec(ctx, `
		INSERT INTO steps (job_id, number, key, name) VALUES ($1, 1, 'run', 'Run')`, job.ID); err != nil {
		t.Fatalf("step: %v", err)
	}
	if _, err := s.Pool().Exec(ctx, `
		UPDATE steps SET log_ref = $2, log_bytes = 10, summary_ref = $3 WHERE job_id = $1`,
		job.ID, logRef, summaryRef); err != nil {
		t.Fatalf("step refs: %v", err)
	}
	var uploadID int64
	uploadRef := "cache/" + p.ID.String() + "/ghchunk-final.tar.gz"
	if err := s.Pool().QueryRow(ctx, `
		INSERT INTO gh_cache_uploads (job_id, key, version, scope, blob_ref)
		VALUES ($1, 'gh-key', '', 'trusted', $2) RETURNING id`, job.ID, uploadRef).Scan(&uploadID); err != nil {
		t.Fatalf("gh upload: %v", err)
	}
	chunkRef := "gh-incoming/" + uuid.NewString() + "/0"
	if _, err := s.Pool().Exec(ctx, `
		INSERT INTO gh_cache_upload_chunks (upload_id, start, stop, blob_ref)
		VALUES ($1, 0, 3, $2)`, uploadID, chunkRef); err != nil {
		t.Fatalf("gh chunk: %v", err)
	}
	execReq, err := s.CreateExec(ctx, job.ID, "whoami", false, &userID)
	if err != nil {
		t.Fatalf("exec request: %v", err)
	}
	execOutRef := "exec/" + job.ID.String() + "/" + execReq.ID.String() + ".out"

	impact, err := s.ProjectDeleteImpact(ctx, org.ID, slug)
	if err != nil {
		t.Fatalf("impact: %v", err)
	}
	if impact.Runs != 1 || impact.ActiveRuns != 1 || impact.Jobs != 1 || impact.Workflows != 1 ||
		impact.WorkflowVersions != 1 || impact.Secrets != 1 || impact.Vars != 1 ||
		impact.Environments != 1 || impact.Deployments != 1 || impact.Invites != 1 ||
		impact.Artifacts != 1 || impact.ArtifactBytes != 123 || impact.CacheEntries != 1 ||
		impact.CacheBytes != 456 || impact.Previews != 1 || impact.TestResults != 1 ||
		impact.Releases != 1 || impact.NotifyDeliveries != 1 || impact.StepLogs != 1 ||
		impact.StepLogBytes != 10 || impact.SourceBundles != 1 {
		t.Fatalf("impact mismatch: %+v", impact)
	}

	// Dry run preview must not mutate.
	if _, err := s.Pool().Exec(ctx, `UPDATE projects SET archived_at = now() WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}
	result, err := s.DeleteProject(ctx, org.ID, slug)
	if err != nil {
		t.Fatalf("delete project: %v", err)
	}
	if result.ProjectID != p.ID || result.Slug != slug || result.Runs != 1 || result.Jobs != 1 ||
		result.RunsCancelled != 1 || result.JobsCancelled != 1 || result.BlobRefs == 0 {
		t.Fatalf("delete result = %+v", result)
	}
	wantRefs := []string{artifactRef, cacheRef, logRef, summaryRef, bundleRef, uploadRef, chunkRef, execOutRef}
	for _, want := range wantRefs {
		found := false
		for _, ref := range result.BlobRefList {
			if ref == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("blob refs missing %q in %v", want, result.BlobRefList)
		}
	}
	wantPrefixes := []string{
		"cache/" + p.ID.String() + "/",
		"sources/" + org.ID.String() + "/" + slug + "/",
		"logs/" + run.ID.String() + "/",
		"artifacts/" + run.ID.String() + "/",
		"summaries/" + job.ID.String() + "/",
		"exec/" + job.ID.String() + "/",
	}
	for _, want := range wantPrefixes {
		found := false
		for _, prefix := range result.BlobPrefixes {
			if prefix == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("blob prefixes missing %q in %v", want, result.BlobPrefixes)
		}
	}
	for _, table := range []string{
		"workflow_runs", "workflows", "cache_entries", "environments", "deployments",
		"access_invites", "previews", "test_results", "releases", "notify_deliveries",
		"project_vars", "secrets", "artifacts", "steps", "jobs",
	} {
		var n int
		query := "SELECT count(*) FROM " + table + " WHERE project_id = $1"
		if table == "jobs" {
			query = "SELECT count(*) FROM jobs j LEFT JOIN workflow_runs r ON r.id = j.run_id WHERE j.id = $1 OR r.project_id = $2"
			if err := s.Pool().QueryRow(ctx, query, job.ID, p.ID).Scan(&n); err != nil {
				t.Fatalf("count %s: %v", table, err)
			}
		} else if table == "steps" {
			if err := s.Pool().QueryRow(ctx, "SELECT count(*) FROM steps WHERE job_id = $1", job.ID).Scan(&n); err != nil {
				t.Fatalf("count steps: %v", err)
			}
		} else if table == "artifacts" {
			if err := s.Pool().QueryRow(ctx, `
				SELECT count(*) FROM artifacts a LEFT JOIN workflow_runs r ON r.id = a.run_id
				WHERE r.project_id = $1 OR a.id = $2`, p.ID, uuid.Nil).Scan(&n); err != nil {
				t.Fatalf("count artifacts: %v", err)
			}
		} else if table == "secrets" {
			if err := s.Pool().QueryRow(ctx, "SELECT count(*) FROM secrets WHERE project_id = $1", p.ID).Scan(&n); err != nil {
				t.Fatalf("count secrets: %v", err)
			}
		} else if table == "notify_deliveries" {
			if err := s.Pool().QueryRow(ctx, "SELECT count(*) FROM notify_deliveries WHERE project_id = $1", p.ID).Scan(&n); err != nil {
				t.Fatalf("count notify: %v", err)
			}
		} else if err := s.Pool().QueryRow(ctx, query, p.ID).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if n != 0 {
			t.Errorf("table %s still has %d project rows after delete", table, n)
		}
	}
	var bodyCount int
	if err := s.Pool().QueryRow(ctx, `SELECT count(*) FROM workflow_version_bodies WHERE content = $1`, content).
		Scan(&bodyCount); err != nil {
		t.Fatalf("body count: %v", err)
	}
	if bodyCount != 0 {
		t.Errorf("orphaned workflow_version_bodies row survived project delete")
	}
	if _, err := s.Project(ctx, org.ID, slug); !errors.Is(err, ErrNotFound) {
		t.Fatalf("project still visible after delete: %v", err)
	}
	if got, err := s.Project(ctx, org.ID, keepSlug); err != nil || got.ID != keep.ID {
		t.Fatalf("unrelated project affected: %+v err=%v", got, err)
	}

	// Foreign org cannot delete this org's projects (no existence oracle).
	otherOrg, err := s.CreateOrg(ctx, userID, "other-"+uuid.NewString()[:8], "Other")
	if err != nil {
		t.Fatalf("create other org: %v", err)
	}
	foreignSlug := "foreign-" + uuid.NewString()[:8]
	if _, err := s.CreateProject(ctx, otherOrg.ID, foreignSlug, "Foreign", "", "org/foreign", "", "main"); err != nil {
		t.Fatalf("foreign project: %v", err)
	}
	if _, err := s.DeleteProject(ctx, org.ID, foreignSlug); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-org delete err=%v, want ErrNotFound", err)
	}
	if _, err := s.Project(ctx, otherOrg.ID, foreignSlug); err != nil {
		t.Fatalf("foreign project disappeared after denied delete: %v", err)
	}

	// Concurrent deletes serialize on the project row; exactly one wins.
	raceSlug := "race-" + uuid.NewString()[:8]
	if _, err := s.CreateProject(ctx, org.ID, raceSlug, "Race", "", "org/race", "", "main"); err != nil {
		t.Fatalf("race project: %v", err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, derr := s.DeleteProject(ctx, org.ID, raceSlug)
			errs <- derr
		}()
	}
	wg.Wait()
	close(errs)
	okCount, notFoundCount := 0, 0
	for derr := range errs {
		switch {
		case derr == nil:
			okCount++
		case errors.Is(derr, ErrNotFound):
			notFoundCount++
		default:
			t.Errorf("concurrent delete unexpected error: %v", derr)
		}
	}
	if okCount != 1 || notFoundCount != 1 {
		t.Fatalf("concurrent delete results ok=%d notFound=%d, want 1/1", okCount, notFoundCount)
	}
}

func TestRunsPruneClearDeleteAndCancelBulk(t *testing.T) {
	s, ctx := testStore(t)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pid, wid, vid := fixture(t, ctx, s)

	newRun := func(ref string, pr int) (Run, Job) {
		t.Helper()
		source := map[string]any{}
		if pr > 0 {
			source["pr_number"] = pr
		}
		run, err := s.CreateRun(ctx, CreateRunParams{
			ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
			Event: "pull_request", Ref: ref, TrustLevel: "pull_request", Source: source,
		}, []JobSeed{{
			Key: "j-" + uuid.NewString()[:6], JobKey: "build", RunsOn: []string{"ubuntu-latest"},
			Needs: []string{}, Image: "ubuntu:24.04", TimeoutSeconds: 3600,
		}})
		if err != nil {
			t.Fatalf("create run: %v", err)
		}
		jobs, err := s.JobsForRun(ctx, run.ID)
		if err != nil || len(jobs) != 1 {
			t.Fatalf("jobs: %v %v", jobs, err)
		}
		return run, jobs[0]
	}

	failed, failedJob := newRun("refs/pull/7/head", 7)
	backdateRun(t, ctx, s, failed.ID, "completed", "failure", 48*time.Hour)
	success, _ := newRun("refs/pull/8/head", 8)
	backdateRun(t, ctx, s, success.ID, "completed", "success", 48*time.Hour)
	cancelled, cancelledJob := newRun("refs/heads/old", 0)
	backdateRun(t, ctx, s, cancelled.ID, "cancelled", "cancelled", 48*time.Hour)
	active7, active7Job := newRun("refs/pull/7/head", 7)
	active8, active8Job := newRun("refs/pull/8/head", 8)

	// Attach an artifact and step log to the failed run to check cleanup refs.
	artifactRef := "artifacts/" + failed.ID.String() + "/failed.tar.gz"
	if _, err := s.CreateArtifactIfQuota(ctx, failed.ID, failedJob.ID, "failed.tar.gz", artifactRef, 77, "sha", 0, 90); err != nil {
		t.Fatalf("artifact: %v", err)
	}
	logRef := "logs/" + failed.ID.String() + "/" + failedJob.ID.String() + "/1.log"
	if _, err := s.Pool().Exec(ctx, `INSERT INTO steps (job_id, number, key, name) VALUES ($1, 1, 'run', 'Run')`, failedJob.ID); err != nil {
		t.Fatalf("step: %v", err)
	}
	if _, err := s.Pool().Exec(ctx, `UPDATE steps SET log_ref = $2, log_bytes = 20 WHERE job_id = $1`,
		failedJob.ID, logRef); err != nil {
		t.Fatalf("step log: %v", err)
	}

	// Clear dry-run then mutate failed/cancelled runs without deleting rows.
	clearPreview, err := s.ClearRuns(ctx, RunPruneFilter{
		OrgID: org.ID, ProjectID: &pid, Statuses: []string{"failed", "cancelled"}, DryRun: true,
	})
	if err != nil || !clearPreview.DryRun || clearPreview.Cleared != 2 {
		t.Fatalf("clear preview = %+v err=%v", clearPreview, err)
	}
	if got, err := s.Run(ctx, failed.ID); err != nil || got.ClearedAt != nil {
		t.Fatalf("dry-run clear mutated run: %+v err=%v", got, err)
	}
	cleared, err := s.ClearRuns(ctx, RunPruneFilter{
		OrgID: org.ID, ProjectID: &pid, Statuses: []string{"failure", "cancelled"},
	})
	if err != nil || cleared.Cleared != 2 {
		t.Fatalf("clear = %+v err=%v", cleared, err)
	}
	if got, err := s.Run(ctx, failed.ID); err != nil || got.ClearedAt == nil {
		t.Fatalf("failed run not cleared: %+v err=%v", got, err)
	}

	// Prune dry-run then actual; only the failed run (older than age) goes.
	if _, err := s.PruneRuns(ctx, RunPruneFilter{
		OrgID: org.ID, ProjectID: &pid, Statuses: []string{"bogus"}, DryRun: true,
	}); err == nil {
		t.Fatal("invalid prune status accepted")
	}
	prev, err := s.PruneRuns(ctx, RunPruneFilter{
		OrgID: org.ID, ProjectID: &pid, Statuses: []string{"failed"},
		OlderThan: 24 * time.Hour, DryRun: true,
	})
	if err != nil || !prev.DryRun || prev.Runs != 1 || prev.Jobs != 1 || prev.Artifacts != 1 ||
		prev.ArtifactBytes != 77 || prev.StepLogBytes != 20 {
		t.Fatalf("prune preview = %+v err=%v", prev, err)
	}
	if _, err := s.Run(ctx, failed.ID); err != nil {
		t.Fatalf("dry-run prune deleted run: %v", err)
	}
	pruned, err := s.PruneRuns(ctx, RunPruneFilter{
		OrgID: org.ID, ProjectID: &pid, Statuses: []string{"failure"},
		OlderThan: 24 * time.Hour,
	})
	if err != nil || pruned.Runs != 1 || pruned.Jobs != 1 || pruned.Artifacts != 1 {
		t.Fatalf("prune = %+v err=%v", pruned, err)
	}
	hasRef := func(refs []string, want string) bool {
		for _, r := range refs {
			if r == want {
				return true
			}
		}
		return false
	}
	if !hasRef(pruned.BlobRefList, artifactRef) || !hasRef(pruned.BlobRefList, logRef) {
		t.Fatalf("prune blobs = %v, want %s and %s", pruned.BlobRefList, artifactRef, logRef)
	}
	if _, err := s.Run(ctx, failed.ID); err == nil {
		t.Fatal("pruned run still exists")
	}
	var artifacts int
	if err := s.Pool().QueryRow(ctx, `SELECT count(*) FROM artifacts WHERE run_id = $1`, failed.ID).Scan(&artifacts); err != nil || artifacts != 0 {
		t.Fatalf("pruned artifact rows = %d err=%v", artifacts, err)
	}
	if _, err := s.Run(ctx, success.ID); err != nil {
		t.Fatalf("successful run should stay: %v", err)
	}

	// DeleteRun removes a single terminal run and returns blobs.
	if _, err := s.Pool().Exec(ctx, `INSERT INTO steps (job_id, number, key, name) VALUES ($1, 1, 'run', 'Run')`, cancelledJob.ID); err != nil {
		t.Fatalf("cancelled step: %v", err)
	}
	if _, err := s.Pool().Exec(ctx, `UPDATE steps SET log_ref = $2 WHERE job_id = $1`,
		cancelledJob.ID, "logs/cancelled/1.log"); err != nil {
		t.Fatalf("cancelled log: %v", err)
	}
	del, err := s.DeleteRun(ctx, org.ID, cancelled.ID)
	if err != nil || del.Runs != 1 || !hasRef(del.BlobRefList, "logs/cancelled/1.log") {
		t.Fatalf("delete run = %+v err=%v", del, err)
	}
	if _, err := s.Run(ctx, cancelled.ID); err == nil {
		t.Fatal("deleted run still exists")
	}
	if _, err := s.DeleteRun(ctx, org.ID, cancelled.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete run err=%v, want ErrNotFound", err)
	}

	// Bulk cancel active PR runs; another PR stays untouched.
	if _, err := s.CancelRunsBulk(ctx, RunCancelBulkFilter{
		OrgID: org.ID, ProjectID: &pid, PR: "7", Statuses: []string{"bogus"}, DryRun: true,
	}); err == nil {
		t.Fatal("invalid cancel status accepted")
	}
	cancelPrev, err := s.CancelRunsBulk(ctx, RunCancelBulkFilter{
		OrgID: org.ID, ProjectID: &pid, PR: "7", DryRun: true,
	})
	if err != nil || !cancelPrev.DryRun || cancelPrev.Runs != 1 || cancelPrev.Jobs != 1 {
		t.Fatalf("cancel bulk preview = %+v err=%v", cancelPrev, err)
	}
	if got, err := s.Run(ctx, active7.ID); err != nil || got.Status == "cancelled" {
		t.Fatalf("dry-run cancel mutated run: %+v err=%v", got, err)
	}
	cancelRes, err := s.CancelRunsBulk(ctx, RunCancelBulkFilter{
		OrgID: org.ID, ProjectID: &pid, PR: "7",
	})
	if err != nil || cancelRes.Runs != 1 || cancelRes.Jobs != 1 {
		t.Fatalf("cancel bulk = %+v err=%v", cancelRes, err)
	}
	if got, err := s.Run(ctx, active7.ID); err != nil || got.Status != "cancelled" || got.Conclusion != "cancelled" {
		t.Fatalf("bulk-cancelled run = %+v err=%v", got, err)
	}
	if got, err := s.Job(ctx, active7Job.ID); err != nil || got.Status != "cancelled" {
		t.Fatalf("bulk-cancelled job = %+v err=%v", got, err)
	}
	if got, err := s.Run(ctx, active8.ID); err != nil || got.Status == "cancelled" {
		t.Fatalf("unrelated active run was cancelled: %+v err=%v", got, err)
	}
	_ = active8Job
}

func TestPruneCleanupMaintenanceAndDiagnostics(t *testing.T) {
	s, ctx := testStore(t)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatal(err)
	}
	userID := firstUserID(t, ctx, s)
	pid, wid, vid := fixture(t, ctx, s)
	run, err := s.CreateRun(ctx, CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
	}, []JobSeed{{
		Key: "j", JobKey: "build", RunsOn: []string{"ubuntu-latest"},
		Needs: []string{}, Image: "ubuntu:24.04", TimeoutSeconds: 3600,
	}})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	jobs, err := s.JobsForRun(ctx, run.ID)
	if err != nil || len(jobs) == 0 {
		t.Fatalf("jobs: %v", err)
	}
	job := jobs[0]
	backdateRun(t, ctx, s, run.ID, "completed", "failure", 90*24*time.Hour)

	// Artifacts: one old, one fresh.
	oldRef := "artifacts/" + run.ID.String() + "/old.tar.gz"
	freshRef := "artifacts/" + run.ID.String() + "/fresh.tar.gz"
	if _, err := s.CreateArtifactIfQuota(ctx, run.ID, job.ID, "old.tar.gz", oldRef, 100, "sha1", 0, 90); err != nil {
		t.Fatalf("old artifact: %v", err)
	}
	if _, err := s.CreateArtifactIfQuota(ctx, run.ID, job.ID, "fresh.tar.gz", freshRef, 200, "sha2", 0, 90); err != nil {
		t.Fatalf("fresh artifact: %v", err)
	}
	if _, err := s.Pool().Exec(ctx, `UPDATE artifacts SET created_at = now() - interval '60 days' WHERE blob_ref = $1`, oldRef); err != nil {
		t.Fatal(err)
	}
	artPrev, err := s.PruneArtifacts(ctx, org.ID, &pid, 30*24*time.Hour, true)
	if err != nil || !artPrev.DryRun || artPrev.Entries != 1 || artPrev.Bytes != 100 {
		t.Fatalf("artifact prune preview = %+v err=%v", artPrev, err)
	}
	artRes, err := s.PruneArtifacts(ctx, org.ID, &pid, 30*24*time.Hour, false)
	if err != nil || artRes.Entries != 1 || artRes.Bytes != 100 || len(artRes.BlobRefList) != 1 || artRes.BlobRefList[0] != oldRef {
		t.Fatalf("artifact prune = %+v err=%v", artRes, err)
	}

	// Cache entries: one old last-used, one fresh.
	oldCacheRef := "cache/" + pid.String() + "/old.tar.gz"
	freshCacheRef := "cache/" + pid.String() + "/fresh.tar.gz"
	if _, err := s.SaveCacheEntry(ctx, pid, "old-key", "", "trusted", oldCacheRef, 300); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveCacheEntry(ctx, pid, "fresh-key", "", "trusted", freshCacheRef, 400); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool().Exec(ctx, `UPDATE cache_entries SET last_used_at = now() - interval '60 days' WHERE blob_ref = $1`, oldCacheRef); err != nil {
		t.Fatal(err)
	}
	cachePrev, err := s.PruneCacheEntries(ctx, org.ID, &pid, 30*24*time.Hour, true)
	if err != nil || cachePrev.Entries != 1 || cachePrev.Bytes != 300 {
		t.Fatalf("cache prune preview = %+v err=%v", cachePrev, err)
	}
	cacheRes, err := s.PruneCacheEntries(ctx, org.ID, &pid, 30*24*time.Hour, false)
	if err != nil || cacheRes.Entries != 1 || cacheRes.BlobRefList[0] != oldCacheRef {
		t.Fatalf("cache prune = %+v err=%v", cacheRes, err)
	}

	// Workflow versions: old unreferenced removed, referenced/latest kept.
	newVersion := func(sha, content string, trusted bool) WorkflowVersion {
		t.Helper()
		v, err := s.PutWorkflowVersion(ctx, wid, sha, content, map[string]any{}, true, nil, nil, trusted)
		if err != nil {
			t.Fatalf("put version %s: %v", sha, err)
		}
		if _, err := s.Pool().Exec(ctx, `UPDATE workflow_versions SET created_at = now() - interval '90 days' WHERE id = $1`, v.ID); err != nil {
			t.Fatal(err)
		}
		return v
	}
	oldUnreferenced := newVersion("old-unreferenced", "name: old-unreferenced", true)
	// Replace the canonical latest with a fresh version so oldUnreferenced is
	// not the current trusted valid version.
	freshVersion, err := s.PutWorkflowVersion(ctx, wid, "fresh-sha", "name: fresh", map[string]any{}, true, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	vPrev, err := s.PruneWorkflowVersionsOrg(ctx, org.ID, &pid, 30*24*time.Hour, true)
	if err != nil || vPrev.Deleted < 1 {
		t.Fatalf("versions preview = %+v err=%v", vPrev, err)
	}
	vRes, err := s.PruneWorkflowVersionsOrg(ctx, org.ID, &pid, 30*24*time.Hour, false)
	if err != nil || vRes.Deleted < 1 {
		t.Fatalf("versions prune = %+v err=%v", vRes, err)
	}
	if _, err := s.WorkflowVersion(ctx, oldUnreferenced.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old unreferenced version still present: %v", err)
	}
	if _, err := s.WorkflowVersion(ctx, freshVersion.ID); err != nil {
		t.Fatalf("fresh version removed: %v", err)
	}
	// The original fixture version is referenced by the run and must remain.
	var referenced int
	if err := s.Pool().QueryRow(ctx, `SELECT count(*) FROM workflow_versions WHERE id = $1`, vid).Scan(&referenced); err != nil || referenced != 1 {
		t.Fatalf("referenced version count=%d err=%v", referenced, err)
	}

	// Webhook deliveries, notifications, audit, test results, and step blobs.
	oldDelivery := "old-" + uuid.NewString()
	newDelivery := "new-" + uuid.NewString()
	if _, err := s.SaveWebhookDelivery(ctx, "github", oldDelivery, "push", []byte(`{}`), &org.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveWebhookDelivery(ctx, "github", newDelivery, "push", []byte(`{}`), &org.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool().Exec(ctx, `UPDATE webhook_deliveries SET received_at = now() - interval '90 days' WHERE delivery_id = $1`, oldDelivery); err != nil {
		t.Fatal(err)
	}
	whPrev, err := s.PruneWebhookDeliveriesOrg(ctx, org.ID, 30*24*time.Hour, true)
	if err != nil || whPrev.Deleted < 1 {
		t.Fatalf("webhook preview = %+v err=%v", whPrev, err)
	}
	whRes, err := s.PruneWebhookDeliveriesOrg(ctx, org.ID, 30*24*time.Hour, false)
	if err != nil || whRes.Deleted < 1 {
		t.Fatalf("webhook prune = %+v err=%v", whRes, err)
	}
	var oldCount, newCount int
	_ = s.Pool().QueryRow(ctx, `SELECT count(*) FROM webhook_deliveries WHERE delivery_id = $1`, oldDelivery).Scan(&oldCount)
	_ = s.Pool().QueryRow(ctx, `SELECT count(*) FROM webhook_deliveries WHERE delivery_id = $1`, newDelivery).Scan(&newCount)
	if oldCount != 0 || newCount != 1 {
		t.Fatalf("webhook counts old=%d new=%d", oldCount, newCount)
	}

	if err := s.EnqueueNotify(ctx, org.ID, pid, run.ID, "https://example.invalid/hook", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool().Exec(ctx, `UPDATE notify_deliveries SET delivered_at = now() - interval '90 days' WHERE project_id = $1`, pid); err != nil {
		t.Fatal(err)
	}
	notifyRes, err := s.PruneNotifyDeliveriesOrg(ctx, org.ID, 30*24*time.Hour, false)
	if err != nil || notifyRes.Deleted < 1 {
		t.Fatalf("notify prune = %+v err=%v", notifyRes, err)
	}
	s.AuditMeta(ctx, org.ID, &userID, "test.old", "target", map[string]any{})
	if _, err := s.Pool().Exec(ctx, `UPDATE audit_events SET created_at = now() - interval '400 days' WHERE org_id = $1`, org.ID); err != nil {
		t.Fatal(err)
	}
	auditRes, err := s.PruneAuditEventsOrg(ctx, org.ID, 365*24*time.Hour, false)
	if err != nil || auditRes.Deleted == 0 {
		t.Fatalf("audit prune = %+v err=%v", auditRes, err)
	}
	if _, err := s.InsertTestResults(ctx, job.ID, []TestResultInput{{Name: "OldTest", Status: "fail"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool().Exec(ctx, `UPDATE test_results SET created_at = now() - interval '90 days' WHERE project_id = $1`, pid); err != nil {
		t.Fatal(err)
	}
	trRes, err := s.PruneTestResultsOrg(ctx, org.ID, &pid, 30*24*time.Hour, false)
	if err != nil || trRes.Deleted < 1 {
		t.Fatalf("test results prune = %+v err=%v", trRes, err)
	}

	logRef := "logs/" + run.ID.String() + "/" + job.ID.String() + "/1.log"
	summaryRef := "summaries/" + job.ID.String() + "/1.md"
	if _, err := s.Pool().Exec(ctx, `INSERT INTO steps (job_id, number, key, name) VALUES ($1, 1, 'run', 'Run')`, job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool().Exec(ctx, `UPDATE steps SET log_ref = $2, log_bytes = 42, summary_ref = $3 WHERE job_id = $1`,
		job.ID, logRef, summaryRef); err != nil {
		t.Fatal(err)
	}
	blobPrev, err := s.PruneStepBlobsOrg(ctx, org.ID, &pid, 30*24*time.Hour, true)
	if err != nil || blobPrev.Entries != 1 || blobPrev.Bytes != 42 {
		t.Fatalf("step blob preview = %+v err=%v", blobPrev, err)
	}
	blobRes, err := s.PruneStepBlobsOrg(ctx, org.ID, &pid, 30*24*time.Hour, false)
	if err != nil || blobRes.Entries != 1 || len(blobRes.BlobRefList) != 2 {
		t.Fatalf("step blob prune = %+v err=%v", blobRes, err)
	}

	// Maintenance allowlist and dry-run/execute.
	if _, err := s.RunMaintenance(ctx, "vacuum", []string{"projects; DROP TABLE jobs"}, true); err == nil {
		t.Fatal("unsafe maintenance table accepted")
	}
	if _, err := s.RunMaintenance(ctx, "truncate", nil, true); err == nil {
		t.Fatal("unknown maintenance action accepted")
	}
	dry, err := s.RunMaintenance(ctx, "vacuum", []string{"jobs", "artifacts"}, true)
	if err != nil || len(dry) != 2 || dry[0].Executed || strings.Contains(dry[0].Statement, "DROP") {
		t.Fatalf("maintenance dry-run = %+v err=%v", dry, err)
	}
	ran, err := s.RunMaintenance(ctx, "analyze", []string{"jobs"}, false)
	if err != nil || len(ran) != 1 || !ran[0].Executed {
		t.Fatalf("maintenance analyze = %+v err=%v", ran, err)
	}

	// Diagnostics: sizes, row counts, storage sums.
	// Re-seed a fresh artifact and cache entry so storage stats are non-zero.
	if _, err := s.CreateArtifactIfQuota(ctx, run.ID, job.ID, "stat.tar.gz", "artifacts/stat", 500, "sha3", 0, 90); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveCacheEntry(ctx, pid, "stat-key", "", "trusted", "cache/stat", 600); err != nil {
		t.Fatal(err)
	}
	diag, err := s.SystemDiagnostics(ctx, org.ID)
	if err != nil {
		t.Fatalf("diagnostics: %v", err)
	}
	if diag.DatabaseBytes <= 0 || len(diag.Tables) == 0 {
		t.Fatalf("diagnostics missing database/table stats: %+v", diag)
	}
	foundJobs := false
	for _, ts := range diag.Tables {
		if ts.Table == "jobs" {
			foundJobs = true
			if ts.TotalBytes <= 0 {
				t.Errorf("jobs total bytes = %d", ts.TotalBytes)
			}
		}
	}
	if !foundJobs {
		t.Errorf("diagnostics tables missing jobs: %+v", diag.Tables)
	}
	if diag.Storage.WorkflowVersionCount != diag.OrgRowCounts["workflow_versions"] ||
		diag.Storage.WebhookDeliveryCount != diag.OrgRowCounts["webhook_deliveries"] ||
		diag.Storage.RunCount != diag.OrgRowCounts["workflow_runs"] || diag.Storage.JobCount != diag.OrgRowCounts["jobs"] ||
		diag.Storage.ArtifactCount != diag.OrgRowCounts["artifacts"] || diag.Storage.CacheCount != diag.OrgRowCounts["cache_entries"] {
		t.Errorf("storage counts disagree with scoped totals: %+v", diag.Storage)
	}
	if diag.Storage.ArtifactBytes < 500 || diag.Storage.CacheBytes < 600 {
		t.Errorf("storage stats = %+v", diag.Storage)
	}
	if diag.OrgRowCounts["projects"] < 1 || diag.OrgRowCounts["workflow_runs"] < 1 {
		t.Errorf("org row counts = %+v", diag.OrgRowCounts)
	}
}

func TestRunBlobCleanupPreservesSharedSourceBundle(t *testing.T) {
	s, ctx := testStore(t)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pid, wid, vid := fixture(t, ctx, s)
	sharedRef := "sources/" + org.ID.String() + "/" + uuid.NewString() + "/shared.tar.gz"
	mk := func(ref string, pr int) Run {
		t.Helper()
		source := map[string]any{"bundle_ref": ref}
		if pr > 0 {
			source["pr_number"] = pr
		}
		run, err := s.CreateRun(ctx, CreateRunParams{
			ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
			Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted", Source: source,
		}, []JobSeed{{
			Key: "j-" + uuid.NewString()[:6], JobKey: "build", RunsOn: []string{"ubuntu-latest"},
			Needs: []string{}, Image: "ubuntu:24.04", TimeoutSeconds: 3600,
		}})
		if err != nil {
			t.Fatalf("create run: %v", err)
		}
		return run
	}
	runA := mk(sharedRef, 0)
	backdateRun(t, ctx, s, runA.ID, "completed", "failure", 48*time.Hour)
	runB := mk(sharedRef, 0)
	if err := s.UpsertSecret(ctx, org.ID, &pid, nil, "UNUSED", []byte("c"), []byte("n")); err != nil {
		t.Fatal(err)
	}
	pruned, err := s.PruneRuns(ctx, RunPruneFilter{
		OrgID: org.ID, ProjectID: &pid, Statuses: []string{"failure"}, OlderThan: 24 * time.Hour,
	})
	if err != nil || pruned.Runs != 1 {
		t.Fatalf("prune = %+v err=%v", pruned, err)
	}
	for _, ref := range pruned.BlobRefList {
		if ref == sharedRef {
			t.Fatalf("shared source bundle %q was scheduled for deletion while run B still references it", ref)
		}
	}
	if _, err := s.Run(ctx, runB.ID); err != nil {
		t.Fatalf("second run disappeared: %v", err)
	}
	// Deleting the last referencing run releases the shared bundle.
	deleted, err := s.DeleteRun(ctx, org.ID, runB.ID)
	if err != nil {
		t.Fatalf("delete run B: %v", err)
	}
	found := false
	for _, ref := range deleted.BlobRefList {
		if ref == sharedRef {
			found = true
		}
	}
	if !found {
		t.Fatalf("shared source bundle not released after last referencing run deleted: %v", deleted.BlobRefList)
	}
}

func TestQueueSummaryAndOrphanCleanup(t *testing.T) {
	s, ctx := testStore(t)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pid, wid, vid := fixture(t, ctx, s)
	// One online paused runner so the summary explains claim-gate pressure.
	r := runner(t, ctx, s, "paused-runner-"+uuid.NewString()[:6])
	if _, err := s.Pool().Exec(ctx, `UPDATE runners SET claims_paused = 'overload' WHERE id = $1`, r.ID); err != nil {
		t.Fatal(err)
	}

	makeRun := func(hold bool, runsOn []string) (Run, []Job) {
		t.Helper()
		run, err := s.CreateRun(ctx, CreateRunParams{
			ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
			Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
			HoldForApproval: hold,
		}, []JobSeed{{
			Key: "j-" + uuid.NewString()[:6], JobKey: "build", RunsOn: runsOn,
			Needs: []string{}, Image: "ubuntu:24.04", TimeoutSeconds: 3600,
		}})
		if err != nil {
			t.Fatalf("create run: %v", err)
		}
		jobs, err := s.JobsForRun(ctx, run.ID)
		if err != nil || len(jobs) != 1 {
			t.Fatalf("jobs: %v err=%v", jobs, err)
		}
		return run, jobs
	}

	// Queued job on an active run and a waiting_approval run.
	_, queuedJobs := makeRun(false, []string{"ubuntu-latest"})
	if err := s.SetJobQueued(ctx, queuedJobs[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PromoteQueuedRuns(ctx); err != nil {
		t.Fatal(err)
	}
	apprRun, apprJobs := makeRun(true, []string{"ubuntu-latest"})
	_ = apprRun
	if _, err := s.Pool().Exec(ctx, `UPDATE jobs SET status = 'waiting_approval' WHERE id = $1`, apprJobs[0].ID); err != nil {
		t.Fatal(err)
	}
	// An unmatched queued job for a label no runner covers.
	missingRun, missingJobs := makeRun(false, []string{"macos-missing"})
	if err := s.SetJobQueued(ctx, missingJobs[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PromoteQueuedRuns(ctx); err != nil {
		t.Fatal(err)
	}
	_ = missingRun
	// An orphaned queued job whose run is already terminal.
	orphanRun, orphanJobs := makeRun(false, []string{"ubuntu-latest"})
	if err := s.SetJobQueued(ctx, orphanJobs[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PromoteQueuedRuns(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool().Exec(ctx, `
		UPDATE workflow_runs SET status = 'completed', conclusion = 'success', completed_at = now()
		WHERE id = $1`, orphanRun.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool().Exec(ctx, `
		UPDATE jobs SET status = 'queued', queued_at = now() - interval '20 minutes' WHERE id = $1`,
		queuedJobs[0].ID); err != nil {
		t.Fatal(err)
	}

	summary, err := s.QueueSummary(ctx, org.ID, nil)
	if err != nil {
		t.Fatalf("queue summary: %v", err)
	}
	if summary.Totals.QueuedJobs < 3 || summary.Totals.WaitingApprovalJobs != 1 {
		t.Fatalf("totals = %+v", summary.Totals)
	}
	if len(summary.ByProject) == 0 || len(summary.ByWorkflow) == 0 || len(summary.ByStatus) == 0 {
		t.Fatalf("breakdowns missing: %+v", summary)
	}
	if len(summary.Oldest) == 0 || len(summary.Stuck) == 0 {
		t.Fatalf("oldest/stuck missing: %+v", summary)
	}
	if summary.Oldest[0].ID != queuedJobs[0].ID || summary.Oldest[0].AgeSeconds < 19*60 {
		t.Fatalf("oldest job = %+v, want %s aged >= 19m", summary.Oldest[0], queuedJobs[0].ID)
	}
	foundUnmatched := false
	for _, u := range summary.Unmatched {
		if u.ID == missingJobs[0].ID {
			foundUnmatched = true
			if !strings.Contains(u.QueueReason, "runner") && !strings.Contains(u.QueueReason, "paused") {
				t.Errorf("unmatched reason = %q", u.QueueReason)
			}
		}
	}
	if !foundUnmatched {
		t.Fatalf("unmatched jobs = %+v, missing %s", summary.Unmatched, missingJobs[0].ID)
	}
	if summary.Runners.ClaimsPaused != 1 || len(summary.Runners.Paused) != 1 ||
		summary.Runners.Paused[0].ClaimsPaused != "overload" {
		t.Fatalf("runner summary = %+v", summary.Runners)
	}
	// Project filter narrows the summary.
	otherPID, _, _ := fixture(t, ctx, s)
	scoped, err := s.QueueSummary(ctx, org.ID, &pid)
	if err != nil || scoped.Totals.QueuedJobs != summary.Totals.QueuedJobs {
		t.Fatalf("project-scoped summary = %+v err=%v", scoped, err)
	}
	empty, err := s.QueueSummary(ctx, org.ID, &otherPID)
	if err != nil || empty.Totals.QueuedJobs != 0 || len(empty.Oldest) != 0 {
		t.Fatalf("empty summary = %+v err=%v", empty, err)
	}

	// Orphan cleanup preview then actual.
	previewCount, err := s.CleanupOrphanedJobs(ctx, org.ID, true)
	if err != nil || previewCount != 1 {
		t.Fatalf("orphan preview=%d err=%v, want 1", previewCount, err)
	}
	if got, err := s.Job(ctx, orphanJobs[0].ID); err != nil || got.Status != "queued" {
		t.Fatalf("dry-run orphan cleanup mutated job: %+v err=%v", got, err)
	}
	n, err := s.CleanupOrphanedJobs(ctx, org.ID, false)
	if err != nil || n != 1 {
		t.Fatalf("orphan cleanup=%d err=%v", n, err)
	}
	if got, err := s.Job(ctx, orphanJobs[0].ID); err != nil || got.Status != "cancelled" {
		t.Fatalf("orphan job after cleanup = %+v err=%v", got, err)
	}
}
