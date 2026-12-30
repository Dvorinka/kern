package store

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// SetProjectArchived flips a project's archived flag. Archived projects keep
// their history and settings, but StartRun refuses new work until unarchived.
func (s *Store) SetProjectArchived(ctx context.Context, orgID uuid.UUID, ref string, archived bool) (Project, error) {
	p, err := s.Project(ctx, orgID, ref)
	if err != nil {
		return Project{}, err
	}
	var out Project
	err = s.pool.QueryRow(ctx, `
		UPDATE projects
		SET archived_at = CASE WHEN $1 THEN COALESCE(archived_at, now()) ELSE NULL END,
		    updated_at = now()
		WHERE id = $2 AND org_id = $3
		RETURNING `+projectColumns, archived, p.ID, orgID).
		Scan(&out.ID, &out.OrgID, &out.Slug, &out.Name, &out.Provider, &out.RepoFullName,
			&out.RepoURL, &out.DefaultBranch, &out.LocalPath, &out.CreatedAt, &out.UpdatedAt, &out.ArchivedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Project{}, ErrNotFound
	}
	out.Archived = out.ArchivedAt != nil
	return out, err
}

// ProjectDeleteImpact is the dry-run summary of everything a hard project
// delete cancels or removes.
type ProjectDeleteImpact struct {
	ProjectID        uuid.UUID `json:"project_id"`
	Slug             string    `json:"slug"`
	Name             string    `json:"name"`
	Archived         bool      `json:"archived"`
	Runs             int       `json:"runs"`
	ActiveRuns       int       `json:"active_runs"`
	Jobs             int       `json:"jobs"`
	Workflows        int       `json:"workflows"`
	WorkflowVersions int       `json:"workflow_versions"`
	Secrets          int       `json:"secrets"`
	Vars             int       `json:"vars"`
	Environments     int       `json:"environments"`
	Deployments      int       `json:"deployments"`
	Invites          int       `json:"invites"`
	Artifacts        int       `json:"artifacts"`
	ArtifactBytes    int64     `json:"artifact_bytes"`
	CacheEntries     int       `json:"cache_entries"`
	CacheBytes       int64     `json:"cache_bytes"`
	Previews         int       `json:"previews"`
	TestResults      int       `json:"test_results"`
	Releases         int       `json:"releases"`
	NotifyDeliveries int       `json:"notify_deliveries"`
	StepLogs         int       `json:"step_logs"`
	StepLogBytes     int64     `json:"step_log_bytes"`
	SourceBundles    int       `json:"source_bundles"`
	BlobRefs         int       `json:"blob_refs"`
}

// ProjectDeleteResult reports the actual deletion plus the internal blob keys
// the API must drop after the database transaction commits.
type ProjectDeleteResult struct {
	ProjectDeleteImpact
	RunsCancelled int      `json:"runs_cancelled"`
	JobsCancelled int      `json:"jobs_cancelled"`
	BlobsDeleted  int      `json:"blobs_deleted"`
	BlobErrors    int      `json:"blob_errors"`
	BlobRefList   []string `json:"-"`
	BlobPrefixes  []string `json:"-"`
}

func projectDeleteImpact(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, p Project) (ProjectDeleteImpact, error) {
	impact := ProjectDeleteImpact{
		ProjectID: p.ID, Slug: p.Slug, Name: p.Name, Archived: p.Archived,
	}
	err := q.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM workflow_runs WHERE project_id = $1),
			(SELECT count(*) FROM workflow_runs WHERE project_id = $1
			   AND status IN ('queued', 'in_progress', 'awaiting_approval')),
			(SELECT count(*) FROM jobs j JOIN workflow_runs r ON r.id = j.run_id
			   WHERE r.project_id = $1),
			(SELECT count(*) FROM workflows WHERE project_id = $1),
			(SELECT count(*) FROM workflow_versions v JOIN workflows w ON w.id = v.workflow_id
			   WHERE w.project_id = $1),
			(SELECT count(*) FROM secrets WHERE project_id = $1),
			(SELECT count(*) FROM project_vars WHERE project_id = $1),
			(SELECT count(*) FROM environments WHERE project_id = $1),
			(SELECT count(*) FROM deployments WHERE project_id = $1),
			(SELECT count(*) FROM access_invites WHERE project_id = $1),
			(SELECT count(*) FROM artifacts a JOIN workflow_runs r ON r.id = a.run_id
			   WHERE r.project_id = $1),
			(SELECT COALESCE(sum(a.size_bytes), 0) FROM artifacts a
			   JOIN workflow_runs r ON r.id = a.run_id WHERE r.project_id = $1),
			(SELECT count(*) FROM cache_entries WHERE project_id = $1),
			(SELECT COALESCE(sum(size_bytes), 0) FROM cache_entries WHERE project_id = $1),
			(SELECT count(*) FROM previews WHERE project_id = $1),
			(SELECT count(*) FROM test_results WHERE project_id = $1),
			(SELECT count(*) FROM releases WHERE project_id = $1),
			(SELECT count(*) FROM notify_deliveries WHERE project_id = $1),
			(SELECT count(*) FROM steps s
			   JOIN jobs j ON j.id = s.job_id
			   JOIN workflow_runs r ON r.id = j.run_id
			   WHERE r.project_id = $1 AND (s.log_ref <> '' OR s.summary_ref <> '')),
			(SELECT COALESCE(sum(s.log_bytes), 0) FROM steps s
			   JOIN jobs j ON j.id = s.job_id
			   JOIN workflow_runs r ON r.id = j.run_id
			   WHERE r.project_id = $1),
			(SELECT count(DISTINCT source->>'bundle_ref') FROM workflow_runs
			   WHERE project_id = $1 AND source ? 'bundle_ref' AND source->>'bundle_ref' <> '')
	`, p.ID).Scan(
		&impact.Runs, &impact.ActiveRuns, &impact.Jobs, &impact.Workflows,
		&impact.WorkflowVersions, &impact.Secrets, &impact.Vars, &impact.Environments,
		&impact.Deployments, &impact.Invites, &impact.Artifacts, &impact.ArtifactBytes,
		&impact.CacheEntries, &impact.CacheBytes, &impact.Previews, &impact.TestResults,
		&impact.Releases, &impact.NotifyDeliveries, &impact.StepLogs, &impact.StepLogBytes,
		&impact.SourceBundles)
	return impact, err
}

// ProjectDeleteImpact reports what DELETE /projects/:project would remove.
func (s *Store) ProjectDeleteImpact(ctx context.Context, orgID uuid.UUID, ref string) (ProjectDeleteImpact, error) {
	p, err := s.Project(ctx, orgID, ref)
	if err != nil {
		return ProjectDeleteImpact{}, err
	}
	return projectDeleteImpact(ctx, s.pool, p)
}

type blobCollector struct {
	refs     map[string]struct{}
	prefixes map[string]struct{}
}

func newBlobCollector() *blobCollector {
	return &blobCollector{refs: map[string]struct{}{}, prefixes: map[string]struct{}{}}
}

func (b *blobCollector) addRef(ref string) {
	ref = strings.TrimSpace(ref)
	if ref != "" {
		b.refs[ref] = struct{}{}
	}
}

func (b *blobCollector) addPrefix(prefix string) {
	if prefix != "" {
		b.prefixes[prefix] = struct{}{}
	}
}

func (b *blobCollector) lists() ([]string, []string) {
	refs := make([]string, 0, len(b.refs))
	for r := range b.refs {
		refs = append(refs, r)
	}
	prefixes := make([]string, 0, len(b.prefixes))
	for p := range b.prefixes {
		prefixes = append(prefixes, p)
	}
	sort.Strings(refs)
	sort.Strings(prefixes)
	return refs, prefixes
}

func (b *blobCollector) listsPrefixes() []string {
	prefixes := make([]string, 0, len(b.prefixes))
	for p := range b.prefixes {
		prefixes = append(prefixes, p)
	}
	sort.Strings(prefixes)
	return prefixes
}

func collectRowsRefs(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, b *blobCollector, sql string, args ...any) error {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return err
		}
		b.addRef(ref)
	}
	return rows.Err()
}

// keepUnreferencedBlobs filters candidate keys down to objects no surviving
// row references any more. Content-addressed source bundles can be shared by
// other runs (and legacy bundles across projects), so deleting a run/project
// must not drop a blob another row still owns.
func keepUnreferencedBlobs(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, refs []string) ([]string, error) {
	if len(refs) == 0 {
		return refs, nil
	}
	rows, err := q.Query(ctx, `
		SELECT r FROM unnest($1::text[]) AS r
		WHERE r <> ''
		  AND NOT EXISTS (SELECT 1 FROM artifacts WHERE blob_ref = r)
		  AND NOT EXISTS (SELECT 1 FROM cache_entries WHERE blob_ref = r)
		  AND NOT EXISTS (SELECT 1 FROM steps WHERE log_ref = r OR summary_ref = r)
		  AND NOT EXISTS (SELECT 1 FROM workflow_runs WHERE source->>'bundle_ref' = r)
		  AND NOT EXISTS (SELECT 1 FROM gh_cache_uploads WHERE blob_ref = r)
		  AND NOT EXISTS (SELECT 1 FROM gh_cache_upload_chunks WHERE blob_ref = r)`, refs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	kept := make([]string, 0, len(refs))
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, err
		}
		kept = append(kept, ref)
	}
	return kept, rows.Err()
}

// collectProjectBlobs gathers every blob reference and blob-prefix the
// project owns before its rows cascade away.
func collectProjectBlobs(ctx context.Context, tx pgx.Tx, p Project) (*blobCollector, error) {
	b := newBlobCollector()
	b.addPrefix(fmt.Sprintf("sources/%s/%s/", p.OrgID, p.Slug))
	b.addPrefix(fmt.Sprintf("cache/%s/", p.ID))
	queries := []struct {
		sql  string
		args []any
	}{
		{`SELECT a.blob_ref FROM artifacts a JOIN workflow_runs r ON r.id = a.run_id
		  WHERE r.project_id = $1`, []any{p.ID}},
		{`SELECT s.log_ref FROM steps s JOIN jobs j ON j.id = s.job_id
		  JOIN workflow_runs r ON r.id = j.run_id
		  WHERE r.project_id = $1 AND s.log_ref <> ''`, []any{p.ID}},
		{`SELECT s.summary_ref FROM steps s JOIN jobs j ON j.id = s.job_id
		  JOIN workflow_runs r ON r.id = j.run_id
		  WHERE r.project_id = $1 AND s.summary_ref <> ''`, []any{p.ID}},
		{`SELECT blob_ref FROM cache_entries WHERE project_id = $1`, []any{p.ID}},
		{`SELECT DISTINCT source->>'bundle_ref' FROM workflow_runs
		  WHERE project_id = $1 AND source ? 'bundle_ref'`, []any{p.ID}},
		{`SELECT u.blob_ref FROM gh_cache_uploads u
		  WHERE u.job_id IN (SELECT j.id FROM jobs j JOIN workflow_runs r ON r.id = j.run_id WHERE r.project_id = $1)`, []any{p.ID}},
		{`SELECT c.blob_ref FROM gh_cache_upload_chunks c
		  WHERE c.upload_id IN (SELECT u.id FROM gh_cache_uploads u
		    WHERE u.job_id IN (SELECT j.id FROM jobs j JOIN workflow_runs r ON r.id = j.run_id WHERE r.project_id = $1))`, []any{p.ID}},
	}
	for _, item := range queries {
		if err := collectRowsRefs(ctx, tx, b, item.sql, item.args...); err != nil {
			return nil, err
		}
	}
	// Prefixes let the cleanup sweep catch orphaned logs/artifacts/exec/summary
	// objects whose row reference was already cleared.
	rows, err := tx.Query(ctx, `SELECT id FROM workflow_runs WHERE project_id = $1`, p.ID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		b.addPrefix("logs/" + id.String() + "/")
		b.addPrefix("artifacts/" + id.String() + "/")
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	jobRows, err := tx.Query(ctx, `
		SELECT j.id FROM jobs j JOIN workflow_runs r ON r.id = j.run_id
		WHERE r.project_id = $1`, p.ID)
	if err != nil {
		return nil, err
	}
	for jobRows.Next() {
		var id uuid.UUID
		if err := jobRows.Scan(&id); err != nil {
			jobRows.Close()
			return nil, err
		}
		b.addPrefix("summaries/" + id.String() + "/")
		b.addPrefix("exec/" + id.String() + "/")
	}
	jobRows.Close()
	if err := jobRows.Err(); err != nil {
		return nil, err
	}
	execRows, err := tx.Query(ctx, `
		SELECT e.job_id, e.id FROM exec_requests e
		JOIN jobs j ON j.id = e.job_id
		JOIN workflow_runs r ON r.id = j.run_id
		WHERE r.project_id = $1`, p.ID)
	if err != nil {
		return nil, err
	}
	for execRows.Next() {
		var jobID, execID uuid.UUID
		if err := execRows.Scan(&jobID, &execID); err != nil {
			execRows.Close()
			return nil, err
		}
		b.addRef(fmt.Sprintf("exec/%s/%s.out", jobID, execID))
		b.addRef(fmt.Sprintf("exec/%s/%s.stdin", jobID, execID))
	}
	execRows.Close()
	if err := execRows.Err(); err != nil {
		return nil, err
	}
	uploadRows, err := tx.Query(ctx, `
		SELECT DISTINCT u.id FROM gh_cache_uploads u
		WHERE u.job_id IN (SELECT j.id FROM jobs j JOIN workflow_runs r ON r.id = j.run_id WHERE r.project_id = $1)`, p.ID)
	if err != nil {
		return nil, err
	}
	for uploadRows.Next() {
		var id int64
		if err := uploadRows.Scan(&id); err != nil {
			uploadRows.Close()
			return nil, err
		}
		b.addPrefix(fmt.Sprintf("gh-incoming/%d/", id))
	}
	uploadRows.Close()
	if err := uploadRows.Err(); err != nil {
		return nil, err
	}
	return b, nil
}

// DeleteProject hard-deletes one project in the caller's org. Active runs and
// jobs are cancelled before removal, every project-owned row cascades, and
// the blob references needed for post-commit object cleanup are returned.
// A concurrent delete serializes on the project row; the loser gets ErrNotFound.
func (s *Store) DeleteProject(ctx context.Context, orgID uuid.UUID, ref string) (ProjectDeleteResult, error) {
	p, err := s.Project(ctx, orgID, ref)
	if err != nil {
		return ProjectDeleteResult{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ProjectDeleteResult{}, err
	}
	defer tx.Rollback(ctx)
	if err := tx.QueryRow(ctx, `SELECT id FROM projects WHERE id = $1 AND org_id = $2 FOR UPDATE`, p.ID, orgID).Scan(&p.ID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ProjectDeleteResult{}, ErrNotFound
		}
		return ProjectDeleteResult{}, err
	}
	impact, err := projectDeleteImpact(ctx, tx, p)
	if err != nil {
		return ProjectDeleteResult{}, err
	}
	result := ProjectDeleteResult{ProjectDeleteImpact: impact}
	b, err := collectProjectBlobs(ctx, tx, p)
	if err != nil {
		return ProjectDeleteResult{}, err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE workflow_runs
		SET status = 'cancelled', conclusion = 'cancelled', completed_at = now(),
		    cancel_in_progress = false
		WHERE project_id = $1 AND status IN ('queued', 'in_progress', 'awaiting_approval')`, p.ID)
	if err != nil {
		return ProjectDeleteResult{}, err
	}
	result.RunsCancelled = int(tag.RowsAffected())
	tag, err = tx.Exec(ctx, `
		UPDATE jobs j
		SET status = 'cancelled', conclusion = 'cancelled', completed_at = now(),
		    runner_id = NULL, lease_expires_at = NULL, error = 'project deleted'
		FROM workflow_runs r
		WHERE j.run_id = r.id AND r.project_id = $1
		  AND j.status IN ('queued', 'waiting', 'waiting_approval', 'in_progress')`, p.ID)
	if err != nil {
		return ProjectDeleteResult{}, err
	}
	result.JobsCancelled = int(tag.RowsAffected())
	if _, err := tx.Exec(ctx, `
		UPDATE job_leases SET released_at = now()
		WHERE released_at IS NULL
		  AND job_id IN (SELECT j.id FROM jobs j JOIN workflow_runs r ON r.id = j.run_id WHERE r.project_id = $1)`, p.ID); err != nil {
		return ProjectDeleteResult{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE steps s SET status = 'cancelled', conclusion = 'cancelled', completed_at = now()
		FROM jobs j JOIN workflow_runs r ON r.id = j.run_id
		WHERE s.job_id = j.id AND r.project_id = $1 AND s.status IN ('queued', 'running')`, p.ID); err != nil {
		return ProjectDeleteResult{}, err
	}
	// gh_cache_uploads has no project FK; remove its reservations explicitly
	// before the jobs/runs cascade away. Chunk rows cascade with the session.
	if _, err := tx.Exec(ctx, `
		DELETE FROM gh_cache_uploads
		WHERE job_id IN (SELECT j.id FROM jobs j JOIN workflow_runs r ON r.id = j.run_id WHERE r.project_id = $1)`, p.ID); err != nil {
		return ProjectDeleteResult{}, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM workflow_runs WHERE project_id = $1`, p.ID); err != nil {
		return ProjectDeleteResult{}, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM projects WHERE id = $1 AND org_id = $2`, p.ID, orgID); err != nil {
		return ProjectDeleteResult{}, err
	}
	// workflow_version_bodies are shared by content digest and have no FK;
	// reclaim bodies whose last referencing version just went away.
	if _, err := tx.Exec(ctx, `
		DELETE FROM workflow_version_bodies b
		WHERE NOT EXISTS (SELECT 1 FROM workflow_versions v
			WHERE v.content_sha256 <> '' AND v.content_sha256 = b.content_sha256)`); err != nil {
		return ProjectDeleteResult{}, err
	}
	refs, prefixes := b.lists()
	refs, err = keepUnreferencedBlobs(ctx, tx, refs)
	if err != nil {
		return ProjectDeleteResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ProjectDeleteResult{}, err
	}
	result.BlobRefList, result.BlobPrefixes = refs, prefixes
	result.BlobRefs = len(result.BlobRefList)
	return result, nil
}
