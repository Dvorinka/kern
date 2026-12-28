package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/blobs"
	"github.com/dvorinka/kern/internal/store"
)

// multiOrgTestAPIEnv mirrors handlers_orgs_test's setup with blob storage wired.
type multiOrgTestAPIEnv struct {
	*multiOrgTestEnv
	blobs blobs.Store
}

func setupAdminAPI(t *testing.T) *multiOrgTestAPIEnv {
	t.Helper()
	base := setupMultiOrgAPI(t)
	fs, err := blobs.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatalf("blobs: %v", err)
	}
	base.srv.Blobs = fs
	return &multiOrgTestAPIEnv{multiOrgTestEnv: base, blobs: fs}
}

func (e *multiOrgTestAPIEnv) seedProject(t *testing.T, slug string) (store.Project, store.Workflow, store.WorkflowVersion) {
	t.Helper()
	p, err := e.st.CreateProject(e.ctx, e.orgA.ID, slug, "API "+slug, "", "api/"+slug, "", "main")
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	wf, err := e.st.UpsertWorkflow(e.ctx, p.ID, ".github/workflows/ci.yml", "CI")
	if err != nil {
		t.Fatalf("workflow: %v", err)
	}
	ver, err := e.st.PutWorkflowVersion(e.ctx, wf.ID, "deadbeef-"+slug, "name: "+slug, map[string]any{}, true, nil, nil, true)
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	return p, wf, ver
}

func (e *multiOrgTestAPIEnv) seedRun(t *testing.T, p store.Project, wf store.Workflow, ver store.WorkflowVersion,
	event, ref string, pr int, source map[string]any) (store.Run, store.Job) {
	t.Helper()
	if source == nil {
		source = map[string]any{}
	}
	if pr > 0 {
		source["pr_number"] = pr
	}
	run, err := e.st.CreateRun(e.ctx, store.CreateRunParams{
		ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: ver.ID,
		Event: event, Ref: ref, TrustLevel: "trusted", Source: source,
	}, []store.JobSeed{{
		Key: "build", JobKey: "build", Name: "build", RunsOn: []string{"ubuntu-latest"},
		Needs: []string{}, Image: "ubuntu:24.04", TimeoutSeconds: 3600,
	}})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	jobs, err := e.st.JobsForRun(e.ctx, run.ID)
	if err != nil || len(jobs) == 0 {
		t.Fatalf("jobs: %v err=%v", jobs, err)
	}
	return run, jobs[0]
}

func TestAdminProjectLifecycleQueueAndCleanupAPI(t *testing.T) {
	e := setupAdminAPI(t)
	adminCookie := e.sessionCookie(e.user.ID)
	member, err := e.st.CreateMember(e.ctx, e.orgA.ID, "member-"+uuid.NewString()[:8]+"@kern.local", "Member", "x", "member")
	if err != nil {
		t.Fatalf("create member: %v", err)
	}
	memberCookie := e.sessionCookie(member.ID)

	// ---- Project archive/delete with blobs and admin authorization ----
	slug := "purge-api-" + uuid.NewString()[:8]
	p, wf, ver := e.seedProject(t, slug)
	bundleRef := fmt.Sprintf("sources/%s/%s/bundle.tar.gz", e.orgA.ID, slug)
	run, job := e.seedRun(t, p, wf, ver, "push", "refs/heads/main", 0, map[string]any{"bundle_ref": bundleRef})
	if err := e.st.SetJobQueued(e.ctx, job.ID); err != nil {
		t.Fatalf("queue: %v", err)
	}
	if _, err := e.st.PromoteQueuedRuns(e.ctx); err != nil {
		t.Fatalf("promote: %v", err)
	}
	if _, err := e.st.Pool().Exec(e.ctx, `INSERT INTO steps (job_id, number, key, name) VALUES ($1, 1, 'run', 'Run')`, job.ID); err != nil {
		t.Fatal(err)
	}
	logRef := fmt.Sprintf("logs/%s/%s/1.log", run.ID, job.ID)
	if _, err := e.st.Pool().Exec(e.ctx, `UPDATE steps SET log_ref=$2, log_bytes=12 WHERE job_id=$1`, job.ID, logRef); err != nil {
		t.Fatal(err)
	}
	artifactRef := fmt.Sprintf("artifacts/%s/out.tar.gz", run.ID)
	if _, err := e.st.CreateArtifactIfQuota(e.ctx, run.ID, job.ID, "out.tar.gz", artifactRef, 50, "sha", 0, 90); err != nil {
		t.Fatal(err)
	}
	cacheRef := fmt.Sprintf("cache/%s/trusted/k.tar.gz", p.ID)
	if _, err := e.st.SaveCacheEntry(e.ctx, p.ID, "k", "", "trusted", cacheRef, 60); err != nil {
		t.Fatal(err)
	}
	orphanCache := fmt.Sprintf("cache/%s/orphan.bin", p.ID)
	orphanSource := fmt.Sprintf("sources/%s/%s/orphan.bin", e.orgA.ID, slug)
	for _, key := range []string{artifactRef, cacheRef, logRef, bundleRef, orphanCache, orphanSource} {
		if _, _, err := e.blobs.Put(key, strings.NewReader("payload")); err != nil {
			t.Fatalf("put blob %s: %v", key, err)
		}
	}

	// Member cannot archive/delete or preview; admin can.
	if w := e.request(http.MethodGet, "/api/v1/projects/"+slug+"/delete-impact", nil, memberCookie, ""); w.Code != http.StatusForbidden {
		t.Fatalf("member delete-impact = %d %s, want 403", w.Code, w.Body)
	}
	if w := e.request(http.MethodDelete, "/api/v1/projects/"+slug, nil, memberCookie, ""); w.Code != http.StatusForbidden {
		t.Fatalf("member delete = %d %s, want 403", w.Code, w.Body)
	}
	if w := e.request(http.MethodPatch, "/api/v1/projects/"+slug, map[string]any{"archived": true}, memberCookie, ""); w.Code != http.StatusForbidden {
		t.Fatalf("member archive = %d %s, want 403", w.Code, w.Body)
	}
	if w := e.request(http.MethodPatch, "/api/v1/projects/"+slug, map[string]any{}, adminCookie, ""); w.Code != http.StatusBadRequest {
		t.Fatalf("archive missing flag = %d %s, want 400", w.Code, w.Body)
	}
	w := e.request(http.MethodPatch, "/api/v1/projects/"+slug, map[string]any{"archived": true}, adminCookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("archive = %d %s", w.Code, w.Body)
	}
	var archResp struct {
		Project store.Project `json:"project"`
	}
	decodeJSON(t, w, &archResp)
	if !archResp.Project.Archived || archResp.Project.ArchivedAt == nil {
		t.Fatalf("archive response = %+v", archResp.Project)
	}
	// Archived project refuses direct manual trigger via either trigger route.
	w = e.request(http.MethodPost, "/api/v1/projects/"+slug+"/workflows/"+wf.ID.String()+"/runs",
		map[string]any{"event": "workflow_dispatch"}, adminCookie, "")
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "project_archived") {
		t.Fatalf("trigger archived = %d %s, want 409 project_archived", w.Code, w.Body)
	}
	if w = e.request(http.MethodPatch, "/api/v1/projects/"+slug, map[string]any{"archived": false}, adminCookie, ""); w.Code != http.StatusOK {
		t.Fatalf("unarchive = %d %s", w.Code, w.Body)
	}

	w = e.request(http.MethodGet, "/api/v1/projects/"+slug+"/delete-impact", nil, adminCookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("delete-impact = %d %s", w.Code, w.Body)
	}
	var impact store.ProjectDeleteImpact
	decodeJSON(t, w, &impact)
	if impact.Runs != 1 || impact.Jobs != 1 || impact.Artifacts != 1 || impact.CacheEntries != 1 || impact.Secrets != 0 {
		t.Fatalf("delete impact = %+v", impact)
	}
	if w = e.request(http.MethodDelete, "/api/v1/projects/"+slug, nil, adminCookie, ""); w.Code != http.StatusOK {
		t.Fatalf("delete project = %d %s", w.Code, w.Body)
	}
	var del store.ProjectDeleteResult
	decodeJSON(t, w, &del)
	if del.Slug != slug || del.Runs != 1 || del.RunsCancelled != 1 || del.JobsCancelled != 1 || del.BlobsDeleted < 6 {
		t.Fatalf("delete result = %+v", del)
	}
	for _, key := range []string{artifactRef, cacheRef, logRef, bundleRef, orphanCache, orphanSource} {
		if rc, _, err := e.blobs.Open(key); err != nil || rc != nil {
			t.Errorf("blob %s survived delete (rc=%v err=%v)", key, rc, err)
		}
	}
	if _, err := e.st.Project(e.ctx, e.orgA.ID, slug); err == nil {
		t.Fatal("project still exists after DELETE")
	}
	if w = e.request(http.MethodDelete, "/api/v1/projects/"+slug, nil, adminCookie, ""); w.Code != http.StatusNotFound {
		t.Fatalf("second delete = %d %s, want 404", w.Code, w.Body)
	}
	var auditCount int
	if err := e.st.Pool().QueryRow(e.ctx, `
		SELECT count(*) FROM audit_events WHERE org_id = $1 AND action = 'project.delete' AND target = $2`,
		e.orgA.ID, slug).Scan(&auditCount); err != nil || auditCount != 1 {
		t.Fatalf("project.delete audit = %d err=%v", auditCount, err)
	}

	// ---- Clear project (dry-run then actual) ----
	clearSlug := "clear-api-" + uuid.NewString()[:8]
	cp, cwf, cver := e.seedProject(t, clearSlug)
	crun, cjob := e.seedRun(t, cp, cwf, cver, "push", "refs/heads/main", 0, nil)
	if _, err := e.st.Pool().Exec(e.ctx, `
		UPDATE workflow_runs SET status='completed', conclusion='failure', completed_at=now()-interval '40 days' WHERE id=$1`, crun.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.CreateArtifactIfQuota(e.ctx, crun.ID, cjob.ID, "old.tar.gz",
		fmt.Sprintf("artifacts/%s/old.tar.gz", crun.ID), 10, "sha", 0, 90); err != nil {
		t.Fatal(err)
	}
	w = e.request(http.MethodPost, "/api/v1/projects/"+clearSlug+"/clear",
		map[string]any{"older_than_seconds": 86400, "dry_run": true}, adminCookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("clear preview = %d %s", w.Code, w.Body)
	}
	var clearPrev struct {
		DryRun bool                 `json:"dry_run"`
		Runs   store.RunPruneResult `json:"runs"`
	}
	decodeJSON(t, w, &clearPrev)
	if !clearPrev.DryRun || clearPrev.Runs.Runs != 1 || clearPrev.Runs.Jobs != 1 {
		t.Fatalf("clear preview = %+v", clearPrev)
	}
	if _, err := e.st.Run(e.ctx, crun.ID); err != nil {
		t.Fatalf("dry-run clear deleted run: %v", err)
	}
	w = e.request(http.MethodPost, "/api/v1/projects/"+clearSlug+"/clear",
		map[string]any{"older_than_seconds": 86400}, adminCookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("clear = %d %s", w.Code, w.Body)
	}
	if _, err := e.st.Run(e.ctx, crun.ID); err == nil {
		t.Fatal("clear did not delete terminal run")
	}

	// ---- Runs clear/prune/delete/cancel-bulk ----
	runSlug := "runs-api-" + uuid.NewString()[:8]
	rp, rwf, rver := e.seedProject(t, runSlug)
	failedRun, failedJob := e.seedRun(t, rp, rwf, rver, "push", "refs/heads/main", 0, nil)
	if _, err := e.st.Pool().Exec(e.ctx, `UPDATE workflow_runs SET status='completed', conclusion='failure', completed_at=now()-interval '40 days' WHERE id=$1`, failedRun.ID); err != nil {
		t.Fatal(err)
	}
	cancelRun, cancelJob := e.seedRun(t, rp, rwf, rver, "push", "refs/heads/old", 0, nil)
	if _, err := e.st.Pool().Exec(e.ctx, `UPDATE workflow_runs SET status='cancelled', conclusion='cancelled', completed_at=now()-interval '40 days' WHERE id=$1`, cancelRun.ID); err != nil {
		t.Fatal(err)
	}
	active7, _ := e.seedRun(t, rp, rwf, rver, "pull_request", "refs/pull/7/head", 7, nil)
	active8, active8Job := e.seedRun(t, rp, rwf, rver, "pull_request", "refs/pull/8/head", 8, nil)
	if _, err := e.st.Pool().Exec(e.ctx, `UPDATE jobs SET status='queued' WHERE run_id=$1`, active8.ID); err != nil {
		t.Fatal(err)
	}
	_ = failedJob
	_ = cancelJob
	// Clear dry-run and actual on cancelled runs only.
	w = e.request(http.MethodPost, "/api/v1/runs/clear",
		map[string]any{"project": runSlug, "status": "cancelled", "dry_run": true}, adminCookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("runs clear preview = %d %s", w.Code, w.Body)
	}
	var clearRunsResp struct {
		DryRun  bool `json:"dry_run"`
		Cleared int  `json:"cleared"`
	}
	decodeJSON(t, w, &clearRunsResp)
	if !clearRunsResp.DryRun || clearRunsResp.Cleared != 1 {
		t.Fatalf("runs clear preview = %+v", clearRunsResp)
	}
	// Prune preview and actual failed run.
	w = e.request(http.MethodPost, "/api/v1/runs/prune",
		map[string]any{"project": runSlug, "status": "failed", "older_than_seconds": 86400, "dry_run": true}, adminCookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("runs prune preview = %d %s", w.Code, w.Body)
	}
	var pruneResp store.RunPruneResult
	decodeJSON(t, w, &pruneResp)
	if !pruneResp.DryRun || pruneResp.Runs != 1 || pruneResp.Jobs != 1 {
		t.Fatalf("runs prune preview = %+v", pruneResp)
	}
	w = e.request(http.MethodPost, "/api/v1/runs/prune",
		map[string]any{"project": runSlug, "status": "failed", "older_than_seconds": 86400}, adminCookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("runs prune = %d %s", w.Code, w.Body)
	}
	if _, err := e.st.Run(e.ctx, failedRun.ID); err == nil {
		t.Fatal("runs prune did not delete failed run")
	}
	// Delete a single run.
	w = e.request(http.MethodDelete, "/api/v1/runs/"+cancelRun.ID.String(), nil, adminCookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("run delete = %d %s", w.Code, w.Body)
	}
	var delRun store.RunPruneResult
	decodeJSON(t, w, &delRun)
	if delRun.Runs != 1 || delRun.Jobs != 1 {
		t.Fatalf("delete run = %+v", delRun)
	}
	if w = e.request(http.MethodDelete, "/api/v1/runs/"+cancelRun.ID.String(), nil, adminCookie, ""); w.Code != http.StatusNotFound {
		t.Fatalf("second run delete = %d %s, want 404", w.Code, w.Body)
	}
	// Bulk cancel stale PR 7; PR 8 stays active.
	_ = cancelRun
	w = e.request(http.MethodPost, "/api/v1/runs/cancel-bulk",
		map[string]any{"project": runSlug, "pr": 7, "dry_run": true}, adminCookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("cancel-bulk preview = %d %s", w.Code, w.Body)
	}
	var cancelResp struct {
		DryRun bool `json:"dry_run"`
		Runs   int  `json:"runs"`
		Jobs   int  `json:"jobs"`
	}
	decodeJSON(t, w, &cancelResp)
	if !cancelResp.DryRun || cancelResp.Runs != 1 {
		t.Fatalf("cancel-bulk preview = %+v", cancelResp)
	}
	w = e.request(http.MethodPost, "/api/v1/runs/cancel-bulk",
		map[string]any{"project": runSlug, "pr": 7}, adminCookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("cancel-bulk = %d %s", w.Code, w.Body)
	}
	if got, err := e.st.Run(e.ctx, active7.ID); err != nil || got.Status != "cancelled" {
		t.Fatalf("active PR7 run = %+v err=%v", got, err)
	}
	if got, err := e.st.Run(e.ctx, active8.ID); err != nil || got.Status == "cancelled" {
		t.Fatalf("active PR8 run was cancelled: %+v err=%v", got, err)
	}
	_ = active8Job

	// ---- Artifacts/cache filtered lists and bulk prune ----
	artRun, artJob := e.seedRun(t, rp, rwf, rver, "push", "refs/heads/art", 0, nil)
	if _, err := e.st.CreateArtifactIfQuota(e.ctx, artRun.ID, artJob.ID, "old-out.bin", "artifacts/old.bin", 100, "s1", 0, 90); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.CreateArtifactIfQuota(e.ctx, artRun.ID, artJob.ID, "fresh-out.bin", "artifacts/fresh.bin", 500, "s2", 0, 90); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.Pool().Exec(e.ctx, `UPDATE artifacts SET created_at=now()-interval '40 days' WHERE blob_ref='artifacts/old.bin'`); err != nil {
		t.Fatal(err)
	}
	w = e.request(http.MethodGet, "/api/v1/artifacts?project="+runSlug+"&name=out&min_size=200&limit=1&offset=0", nil, adminCookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("artifacts filtered = %d %s", w.Code, w.Body)
	}
	var artList struct {
		Artifacts []store.Artifact `json:"artifacts"`
		Total     int              `json:"total"`
		Limit     int              `json:"limit"`
	}
	decodeJSON(t, w, &artList)
	if artList.Total != 1 || len(artList.Artifacts) != 1 || artList.Artifacts[0].Name != "fresh-out.bin" || artList.Limit != 1 {
		t.Fatalf("artifact filtered list = %+v", artList)
	}
	w = e.request(http.MethodPost, "/api/v1/artifacts/prune",
		map[string]any{"project": runSlug, "older_than_seconds": 86400, "dry_run": true}, adminCookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("artifact prune preview = %d %s", w.Code, w.Body)
	}
	var clean store.CleanupResult
	decodeJSON(t, w, &clean)
	if !clean.DryRun || clean.Entries != 1 || clean.Bytes != 100 {
		t.Fatalf("artifact prune preview = %+v", clean)
	}
	w = e.request(http.MethodPost, "/api/v1/artifacts/prune",
		map[string]any{"project": runSlug, "older_than_seconds": 86400}, adminCookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("artifact prune = %d %s", w.Code, w.Body)
	}
	var oldCount int
	_ = e.st.Pool().QueryRow(e.ctx, `SELECT count(*) FROM artifacts WHERE blob_ref='artifacts/old.bin'`).Scan(&oldCount)
	if oldCount != 0 {
		t.Fatal("artifact prune did not delete old artifact")
	}

	if _, err := e.st.SaveCacheEntry(e.ctx, rp.ID, "old-key-"+runSlug, "", "trusted", "cache/old-api.tar.gz", 200); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.SaveCacheEntry(e.ctx, rp.ID, "fresh-key-"+runSlug, "", "trusted", "cache/fresh-api.tar.gz", 400); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.Pool().Exec(e.ctx, `UPDATE cache_entries SET last_used_at=now()-interval '40 days' WHERE key LIKE 'old-key-%'`); err != nil {
		t.Fatal(err)
	}
	w = e.request(http.MethodGet, "/api/v1/cache?project="+runSlug+"&key=key-"+runSlug+"&min_size=300", nil, adminCookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("cache filtered = %d %s", w.Code, w.Body)
	}
	var cacheList struct {
		Entries []store.CacheEntry `json:"entries"`
		Total   int                `json:"total"`
	}
	decodeJSON(t, w, &cacheList)
	if cacheList.Total != 1 || len(cacheList.Entries) != 1 || cacheList.Entries[0].Key != "fresh-key-"+runSlug {
		t.Fatalf("cache filtered list = %+v", cacheList)
	}
	w = e.request(http.MethodPost, "/api/v1/cache/prune",
		map[string]any{"project": runSlug, "older_than_seconds": 86400}, adminCookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("cache prune = %d %s", w.Code, w.Body)
	}

	// ---- Queue summary and orphan cleanup ----
	r := store.RegisterRunnerParams{
		OrgID: e.orgA.ID, Name: "paused-" + uuid.NewString()[:6], Hostname: "paused",
		OS: "linux", Arch: "amd64", Labels: []string{"ubuntu-latest"}, TokenHash: "h-" + uuid.NewString(),
	}
	runnerRow, err := e.st.RegisterRunner(e.ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.Pool().Exec(e.ctx, `UPDATE runners SET claims_paused='overload' WHERE id=$1`, runnerRow.ID); err != nil {
		t.Fatal(err)
	}
	queueRun, queueJob := e.seedRun(t, rp, rwf, rver, "push", "refs/heads/q", 0, nil)
	if err := e.st.SetJobQueued(e.ctx, queueJob.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.PromoteQueuedRuns(e.ctx); err != nil {
		t.Fatal(err)
	}
	w = e.request(http.MethodGet, "/api/v1/queue/summary?project="+runSlug, nil, adminCookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("queue summary = %d %s", w.Code, w.Body)
	}
	var qsum store.QueueSummary
	decodeJSON(t, w, &qsum)
	if qsum.Totals.QueuedJobs < 1 || qsum.Totals.ActiveRuns < 1 || len(qsum.ByProject) == 0 || len(qsum.Unmatched) == 0 {
		t.Fatalf("queue summary = %+v", qsum)
	}
	if qsum.Runners.ClaimsPaused < 1 {
		t.Fatalf("queue runner summary = %+v", qsum.Runners)
	}
	// Queue summary honors project filter and rejects no one with read scope.
	if w = e.request(http.MethodGet, "/api/v1/queue/summary", nil, memberCookie, ""); w.Code != http.StatusOK {
		t.Fatalf("member queue summary = %d %s", w.Code, w.Body)
	}
	// Orphan cleanup: mark queue run terminal, then cleanup dry-run + actual.
	if _, err := e.st.Pool().Exec(e.ctx, `UPDATE workflow_runs SET status='completed', conclusion='success', completed_at=now() WHERE id=$1`, queueRun.ID); err != nil {
		t.Fatal(err)
	}
	w = e.request(http.MethodPost, "/api/v1/queue/cleanup", map[string]any{"dry_run": true}, adminCookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("queue cleanup preview = %d %s", w.Code, w.Body)
	}
	var cleanupResp struct {
		DryRun        bool  `json:"dry_run"`
		CancelledJobs int64 `json:"cancelled_jobs"`
	}
	decodeJSON(t, w, &cleanupResp)
	if !cleanupResp.DryRun || cleanupResp.CancelledJobs < 1 {
		t.Fatalf("queue cleanup preview = %+v", cleanupResp)
	}
	w = e.request(http.MethodPost, "/api/v1/queue/cleanup", map[string]any{}, adminCookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("queue cleanup = %d %s", w.Code, w.Body)
	}
	if got, err := e.st.Job(e.ctx, queueJob.ID); err != nil || got.Status != "cancelled" {
		t.Fatalf("orphan job after cleanup = %+v err=%v", got, err)
	}

	// ---- System diagnostics and maintenance ----
	if w = e.request(http.MethodGet, "/api/v1/system/diagnostics", nil, memberCookie, ""); w.Code != http.StatusForbidden {
		t.Fatalf("member diagnostics = %d %s, want 403", w.Code, w.Body)
	}
	w = e.request(http.MethodGet, "/api/v1/system/diagnostics", nil, adminCookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("diagnostics = %d %s", w.Code, w.Body)
	}
	var diag map[string]any
	decodeJSON(t, w, &diag)
	if _, ok := diag["database_bytes"]; !ok {
		t.Fatalf("diagnostics missing database_bytes: %v", diag)
	}
	if tables, ok := diag["tables"].([]any); !ok || len(tables) == 0 {
		t.Fatalf("diagnostics missing tables: %v", diag["tables"])
	}
	if _, ok := diag["queue"]; !ok {
		t.Fatalf("diagnostics missing queue summary: %v", diag)
	}
	if _, ok := diag["queue_wait_p95_seconds"]; !ok {
		t.Fatalf("diagnostics missing queue p95: %v", diag)
	}
	if w = e.request(http.MethodPost, "/api/v1/system/maintenance",
		map[string]any{"action": "vacuum", "tables": []string{"jobs", "artifacts"}, "dry_run": true}, adminCookie, ""); w.Code != http.StatusOK {
		t.Fatalf("maintenance vacuum dry-run = %d %s", w.Code, w.Body)
	}
	w = e.request(http.MethodPost, "/api/v1/system/maintenance",
		map[string]any{"action": "analyze", "tables": []string{"jobs"}}, adminCookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("maintenance analyze = %d %s", w.Code, w.Body)
	}
	w = e.request(http.MethodPost, "/api/v1/system/maintenance",
		map[string]any{"action": "vacuum", "tables": []string{"jobs; DROP TABLE jobs"}, "dry_run": true}, adminCookie, "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unsafe maintenance table = %d %s, want 400", w.Code, w.Body)
	}
	w = e.request(http.MethodPost, "/api/v1/system/maintenance",
		map[string]any{"action": "prune", "target": "webhook_deliveries", "older_than_seconds": 86400, "dry_run": true}, adminCookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("maintenance prune preview = %d %s", w.Code, w.Body)
	}
	if w = e.request(http.MethodPost, "/api/v1/system/maintenance",
		map[string]any{"action": "prune", "target": "webhook_deliveries", "older_than_seconds": 86400}, adminCookie, ""); w.Code != http.StatusOK {
		t.Fatalf("maintenance prune = %d %s", w.Code, w.Body)
	}

	// MCP parity: manage_system queue summary and manage_project delete
	// preview/confirm through the same shared handlers.
	mcpSlug := "mcp-delete-" + uuid.NewString()[:8]
	_, _, _ = e.seedProject(t, mcpSlug)
	mcpCtx := func() *gin.Context {
		return mcpGrantContext(e.user, nil, nil, []string{"read", "write", "admin"}, 0, 0, uuid.Nil)
	}
	if text, isErr := mcpScopeCall(t, e.srv, mcpCtx(), "manage_system", map[string]any{"action": "queue_summary"}); isErr || !strings.Contains(text, `"totals"`) {
		t.Fatalf("MCP manage_system queue_summary = err=%v %s", isErr, text)
	}
	text, isErr := mcpScopeCall(t, e.srv, mcpCtx(), "manage_project", map[string]any{"action": "delete", "project": mcpSlug})
	if isErr || !strings.Contains(text, `"preview":true`) {
		t.Fatalf("MCP project delete preview = err=%v %s", isErr, text)
	}
	if _, err := e.st.Project(e.ctx, e.orgA.ID, mcpSlug); err != nil {
		t.Fatalf("preview deleted project: %v", err)
	}
	text, isErr = mcpScopeCall(t, e.srv, mcpCtx(), "manage_project", map[string]any{"action": "delete", "project": mcpSlug, "confirm": true})
	if isErr || !strings.Contains(text, `"slug":"`+mcpSlug+`"`) {
		t.Fatalf("MCP project delete confirm = err=%v %s", isErr, text)
	}
	if _, err := e.st.Project(e.ctx, e.orgA.ID, mcpSlug); err == nil {
		t.Fatal("MCP confirmed delete left project behind")
	}
	if text, isErr = mcpScopeCall(t, e.srv, mcpCtx(), "manage_system", map[string]any{
		"action": "maintenance", "maintenance_action": "prune", "target": "artifacts",
		"older_than_seconds": 86400,
	}); isErr || !strings.Contains(text, `"preview":true`) {
		t.Fatalf("MCP maintenance preview = err=%v %s", isErr, text)
	}

	// New endpoints deny grant-restricted tokens.
	scopedToken, scopedHash, err := auth.NewToken(auth.APIPrefix)
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	if _, err := e.st.CreateAPIToken(e.ctx, e.user.ID, "scoped-"+uuid.NewString()[:6],
		auth.TokenPrefix(scopedToken), scopedHash, []string{"read", "write", "admin"}, nil, []string{"some-other"}, nil, 0); err != nil {
		t.Fatalf("create scoped token: %v", err)
	}
	if w = e.request(http.MethodDelete, "/api/v1/projects/"+runSlug, nil, nil, scopedToken); w.Code != http.StatusForbidden {
		t.Fatalf("scoped token project delete = %d %s, want 403", w.Code, w.Body)
	}
	if w = e.request(http.MethodGet, "/api/v1/queue/summary", nil, nil, scopedToken); w.Code != http.StatusForbidden {
		t.Fatalf("scoped token queue summary = %d %s, want 403", w.Code, w.Body)
	}
}
