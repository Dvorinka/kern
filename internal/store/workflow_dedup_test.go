package store

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestWorkflowVersionDedupBodies(t *testing.T) {
	s, ctx := testStore(t)
	pid, wid, _ := fixture(t, ctx, s)
	content := "name: CI\non: push\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo hi\n"
	parsed := map[string]any{"name": "CI", "jobs": []any{}}
	deps := map[string]string{"o/r/.github/workflows/reuse.yml": "name: Reuse"}

	v1, err := s.PutWorkflowVersion(ctx, wid, "sha-1", content, parsed, true, nil, deps, true)
	if err != nil {
		t.Fatalf("put sha-1: %v", err)
	}
	time.Sleep(2 * time.Millisecond)
	v2, err := s.PutWorkflowVersion(ctx, wid, "sha-2", content, parsed, true, nil, deps, true)
	if err != nil {
		t.Fatalf("put sha-2: %v", err)
	}
	if v1.ID == v2.ID {
		t.Fatalf("distinct commit SHAs must keep distinct version rows, got shared id %s", v1.ID)
	}
	if v2.CommitSHA != "sha-2" || v2.Content != content || v2.Trusted != true {
		t.Fatalf("returned version mismatch: %+v", v2)
	}

	var bodyRows int
	var bodyBytes int64
	if err := s.Pool().QueryRow(ctx, `
		SELECT count(*), COALESCE(sum(octet_length(b.content)), 0)
		FROM workflow_version_bodies b
		WHERE b.content_sha256 IN (
			SELECT content_sha256 FROM workflow_versions
			WHERE workflow_id = $1 AND commit_sha IN ('sha-1', 'sha-2')
		)`, wid).
		Scan(&bodyRows, &bodyBytes); err != nil {
		t.Fatalf("count bodies: %v", err)
	}
	if bodyRows != 1 || bodyBytes != int64(len(content)) {
		t.Fatalf("dedup body rows = %d bytes = %d, want 1 row and %d bytes", bodyRows, bodyBytes, len(content))
	}
	var inlineBytes int64
	if err := s.Pool().QueryRow(ctx, `
		SELECT COALESCE(sum(octet_length(content) + COALESCE(pg_column_size(parsed), 0)), 0)
		FROM workflow_versions
		WHERE workflow_id = $1 AND commit_sha IN ('sha-1', 'sha-2')`, wid).Scan(&inlineBytes); err != nil {
		t.Fatalf("inline bytes: %v", err)
	}
	if inlineBytes != 0 {
		t.Fatalf("workflow_versions kept inline YAML/parsed bytes = %d, want 0", inlineBytes)
	}

	loaded, err := s.WorkflowVersion(ctx, v2.ID)
	if err != nil {
		t.Fatalf("load version: %v", err)
	}
	if loaded.Content != content || loaded.CommitSHA != "sha-2" {
		t.Fatalf("loaded version content/commit mismatch: sha=%s content=%q", loaded.CommitSHA, loaded.Content)
	}
	if len(loaded.Parsed) == 0 || len(loaded.Deps) == 0 || loaded.Deps[0] != '{' {
		t.Fatalf("loaded version lost parsed/deps: parsed=%s deps=%s", loaded.Parsed, loaded.Deps)
	}
	_, latest, err := s.LatestWorkflowVersion(ctx, pid, ".github/workflows/it.yml")
	if err != nil || latest.CommitSHA != "sha-2" || latest.Content != content {
		t.Fatalf("latest = %s content=%q err=%v, want sha-2 with body content", latest.CommitSHA, latest.Content, err)
	}

	// Different resolved deps must not share a body even with identical YAML.
	v3, err := s.PutWorkflowVersion(ctx, wid, "sha-3", content, parsed, true, nil,
		map[string]string{"o/r/.github/workflows/reuse.yml": "name: Reuse v2"}, true)
	if err != nil {
		t.Fatalf("put sha-3: %v", err)
	}
	if v3.ID == v2.ID {
		t.Fatalf("distinct commit sha must not reuse row id")
	}
	if err := s.Pool().QueryRow(ctx, `
		SELECT count(*) FROM workflow_version_bodies b
		WHERE b.content_sha256 IN (
			SELECT content_sha256 FROM workflow_versions
			WHERE workflow_id = $1 AND commit_sha IN ('sha-1', 'sha-2', 'sha-3')
		)`, wid).
		Scan(&bodyRows); err != nil {
		t.Fatalf("count bodies after deps change: %v", err)
	}
	if bodyRows != 2 {
		t.Fatalf("body rows after deps change = %d, want 2", bodyRows)
	}

	// Claiming a job on the deduplicated version still carries the YAML body.
	run, err := s.CreateRun(ctx, CreateRunParams{
		ProjectID: pid, WorkflowID: wid, WorkflowVersionID: v2.ID,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
	}, []JobSeed{{Key: "build", JobKey: "build", RunsOn: []string{"ubuntu-latest"}, Needs: []string{}, Image: "ubuntu:24.04", TimeoutSeconds: 3600}})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	jobs, err := s.JobsForRun(ctx, run.ID)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs: %v n=%d", err, len(jobs))
	}
	if err := s.SetJobQueued(ctx, jobs[0].ID); err != nil {
		t.Fatalf("queue job: %v", err)
	}
	if _, err := s.PromoteQueuedRuns(ctx); err != nil {
		t.Fatalf("promote: %v", err)
	}
	r := runner(t, ctx, s, "dedup-runner-"+uuid.NewString()[:6])
	claimed, err := s.ClaimJob(ctx, r.ID, time.Minute)
	if err != nil || claimed == nil {
		t.Fatalf("claim: %v %+v", err, claimed)
	}
	if claimed.WorkflowContent != content {
		t.Fatalf("claimed workflow content = %q, want body content", claimed.WorkflowContent)
	}
}

func TestWorkflowVersionTrustIsolation(t *testing.T) {
	s, ctx := testStore(t)
	pid, wid, _ := fixture(t, ctx, s)

	// Untrusted PR version at a different sha must not become latest or merge.
	pr, err := s.PutWorkflowVersion(ctx, wid, "pr-sha", "name: PR", map[string]any{"pr": true}, true, nil, nil, false)
	if err != nil {
		t.Fatalf("put pr: %v", err)
	}
	if pr.Trusted {
		t.Fatal("untrusted write became trusted")
	}
	_, latest, err := s.LatestWorkflowVersion(ctx, pid, ".github/workflows/it.yml")
	if err != nil {
		t.Fatalf("latest: %v", err)
	}
	if latest.CommitSHA != "deadbeef" || !latest.Trusted || latest.Content != "name: IT" {
		t.Fatalf("untrusted PR displaced trusted latest: sha=%s trusted=%v content=%q",
			latest.CommitSHA, latest.Trusted, latest.Content)
	}

	// Trusted canonical write becomes latest.
	trusted, err := s.PutWorkflowVersion(ctx, wid, "main-sha", "name: Main", map[string]any{"main": true}, true, nil, nil, true)
	if err != nil {
		t.Fatalf("put trusted: %v", err)
	}
	time.Sleep(2 * time.Millisecond)
	_, latest, err = s.LatestWorkflowVersion(ctx, pid, ".github/workflows/it.yml")
	if err != nil || latest.CommitSHA != "main-sha" || latest.Content != "name: Main" {
		t.Fatalf("trusted latest = %s content=%q err=%v", latest.CommitSHA, latest.Content, err)
	}

	// A later untrusted write for the same commit cannot overwrite content or
	// parsed data of the trusted row; trust stays sticky.
	evil, err := s.PutWorkflowVersion(ctx, wid, "main-sha", "name: Evil", map[string]any{"evil": true}, true, nil, nil, false)
	if err != nil {
		t.Fatalf("put untrusted same sha: %v", err)
	}
	if !evil.Trusted || evil.Content != "name: Main" || evil.ID != trusted.ID {
		t.Fatalf("untrusted same-sha write changed trusted version: trusted=%v content=%q id=%s",
			evil.Trusted, evil.Content, evil.ID)
	}
	loaded, err := s.WorkflowVersion(ctx, trusted.ID)
	if err != nil {
		t.Fatalf("load trusted: %v", err)
	}
	if loaded.Content != "name: Main" || len(loaded.Parsed) == 0 || loaded.CommitSHA != "main-sha" {
		t.Fatalf("trusted version was overwritten: sha=%s content=%q parsed=%s",
			loaded.CommitSHA, loaded.Content, loaded.Parsed)
	}
}

func TestPruneWorkflowVersions(t *testing.T) {
	s, ctx := testStore(t)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatalf("org: %v", err)
	}
	p, err := s.CreateProject(ctx, org.ID, "prune-"+uuid.NewString()[:8], "Prune", "", "prune/repo", "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, err := s.UpsertWorkflow(ctx, p.ID, ".github/workflows/prune.yml", "Prune")
	if err != nil {
		t.Fatalf("workflow: %v", err)
	}
	put := func(sha, content string, trusted bool) WorkflowVersion {
		t.Helper()
		v, err := s.PutWorkflowVersion(ctx, wf.ID, sha, content, map[string]any{}, true, nil, nil, trusted)
		if err != nil {
			t.Fatalf("put %s: %v", sha, err)
		}
		return v
	}
	vLatest := put("latest", "name: Latest", true)
	vOldTrusted := put("old-trusted", "name: Old Trusted", true)
	vRunRef := put("run-ref", "name: Run Ref", true)
	vUntrusted := put("pr-old", "name: PR Old", false)
	vDup := put("dup-old", "name: Latest", true)

	base := time.Now().Add(-100 * 24 * time.Hour)
	setCreated := func(id uuid.UUID, offset time.Duration) {
		t.Helper()
		if _, err := s.Pool().Exec(ctx, `UPDATE workflow_versions SET created_at = $2 WHERE id = $1`, id, base.Add(offset)); err != nil {
			t.Fatalf("set created_at: %v", err)
		}
	}
	setCreated(vOldTrusted.ID, 2*time.Minute)
	setCreated(vUntrusted.ID, 1*time.Minute)
	setCreated(vDup.ID, 3*time.Minute)
	setCreated(vRunRef.ID, 5*time.Minute)
	setCreated(vLatest.ID, 10*time.Minute)

	if _, err := s.CreateRun(ctx, CreateRunParams{
		ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: vRunRef.ID,
		Event: "push", Ref: "refs/heads/main", SHA: "run-sha", TrustLevel: "trusted",
	}, []JobSeed{{Key: "build", JobKey: "build", RunsOn: []string{"ubuntu-latest"}, Needs: []string{}, Image: "ubuntu:24.04", TimeoutSeconds: 3600}}); err != nil {
		t.Fatalf("run referencing version: %v", err)
	}

	if n, err := s.PruneWorkflowVersions(ctx, 0); err != nil || n != 0 {
		t.Fatalf("disabled prune = %d err=%v, want 0 nil", n, err)
	}
	n, err := s.PruneWorkflowVersions(ctx, 90*24*time.Hour)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if n != 3 {
		t.Fatalf("pruned rows = %d, want 3", n)
	}
	for _, keep := range []uuid.UUID{vLatest.ID, vRunRef.ID} {
		if _, err := s.WorkflowVersion(ctx, keep); err != nil {
			t.Fatalf("kept version %s was pruned: %v", keep, err)
		}
	}
	for _, gone := range []uuid.UUID{vOldTrusted.ID, vUntrusted.ID, vDup.ID} {
		if _, err := s.WorkflowVersion(ctx, gone); err != ErrNotFound {
			t.Fatalf("version %s still present (err=%v), want ErrNotFound", gone, err)
		}
	}
	latest, err := s.WorkflowVersion(ctx, vLatest.ID)
	if err != nil || latest.Content != "name: Latest" || !latest.Trusted {
		t.Fatalf("latest version body/trust mismatch: content=%q trusted=%v err=%v", latest.Content, latest.Trusted, err)
	}
	ref, err := s.WorkflowVersion(ctx, vRunRef.ID)
	if err != nil || ref.Content != "name: Run Ref" {
		t.Fatalf("run-referenced version mismatch: content=%q err=%v", ref.Content, err)
	}
	var remaining int
	if err := s.Pool().QueryRow(ctx, `SELECT count(*) FROM workflow_versions WHERE workflow_id = $1`, wf.ID).Scan(&remaining); err != nil {
		t.Fatalf("count remaining: %v", err)
	}
	if remaining != 2 {
		t.Fatalf("remaining versions = %d, want 2", remaining)
	}
}
