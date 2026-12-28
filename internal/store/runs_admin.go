package store

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// RunPruneResult reports what a run deletion/prune selected or removed.
type RunPruneResult struct {
	DryRun        bool     `json:"dry_run"`
	Runs          int      `json:"runs"`
	Jobs          int      `json:"jobs"`
	Artifacts     int      `json:"artifacts"`
	ArtifactBytes int64    `json:"artifact_bytes"`
	StepLogs      int      `json:"step_logs"`
	StepLogBytes  int64    `json:"step_log_bytes"`
	SourceBundles int      `json:"source_bundles"`
	Blobs         int      `json:"blobs"`
	BlobsDeleted  int      `json:"blobs_deleted"`
	BlobRefList   []string `json:"-"`
	BlobPrefixes  []string `json:"-"`
}

// RunPruneFilter selects terminal runs to delete or hide. Statuses match a
// run status or conclusion ("failed" is accepted as an alias for "failure");
// an empty list defaults to cancelled/failure runs.
type RunPruneFilter struct {
	OrgID     uuid.UUID
	ProjectID *uuid.UUID
	Statuses  []string
	OlderThan time.Duration
	DryRun    bool
}

var validRunPruneStatuses = map[string]bool{
	"completed": true, "cancelled": true, "failure": true, "success": true, "skipped": true,
}

func normalizeRunPruneStatuses(in []string) ([]string, error) {
	if len(in) == 0 {
		return []string{"cancelled", "failure"}, nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		s := strings.ToLower(strings.TrimSpace(raw))
		switch s {
		case "", ",":
			continue
		case "failed", "fail":
			s = "failure"
		case "canceled":
			s = "cancelled"
		}
		if !validRunPruneStatuses[s] {
			return nil, fmt.Errorf("invalid run status %q (allowed: completed, cancelled, failure/failed, success, skipped)", raw)
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return []string{"cancelled", "failure"}, nil
	}
	return out, nil
}

func runPruneArgs(f RunPruneFilter, statuses []string) []any {
	var projectID any
	if f.ProjectID != nil {
		projectID = *f.ProjectID
	}
	secs := int64(f.OlderThan.Seconds())
	if secs < 0 {
		secs = 0
	}
	return []any{f.OrgID, projectID, statuses, secs}
}

const runPruneWhere = `
	JOIN projects p ON p.id = r.project_id
	WHERE p.org_id = $1
	  AND ($2::uuid IS NULL OR r.project_id = $2)
	  AND r.status IN ('completed', 'cancelled')
	  AND (r.status = ANY($3) OR r.conclusion = ANY($3))
	  AND ($4::bigint = 0 OR COALESCE(r.completed_at, r.created_at) < now() - make_interval(secs => $4))`

func (s *Store) runPruneCounts(ctx context.Context, args []any) (RunPruneResult, error) {
	var out RunPruneResult
	err := s.pool.QueryRow(ctx, `
		WITH matching AS (
			SELECT r.id FROM workflow_runs r `+runPruneWhere+`
		)
		SELECT
			(SELECT count(*) FROM matching),
			(SELECT count(*) FROM jobs j WHERE j.run_id IN (SELECT id FROM matching)),
			(SELECT count(*) FROM artifacts a WHERE a.run_id IN (SELECT id FROM matching)),
			COALESCE((SELECT sum(a.size_bytes) FROM artifacts a WHERE a.run_id IN (SELECT id FROM matching)), 0),
			(SELECT count(*) FROM steps st JOIN jobs j ON j.id = st.job_id
			  WHERE j.run_id IN (SELECT id FROM matching) AND (st.log_ref <> '' OR st.summary_ref <> '')),
			COALESCE((SELECT sum(st.log_bytes) FROM steps st JOIN jobs j ON j.id = st.job_id
			  WHERE j.run_id IN (SELECT id FROM matching)), 0),
			(SELECT count(DISTINCT r.source->>'bundle_ref') FROM workflow_runs r
			  WHERE r.id IN (SELECT id FROM matching)
			    AND r.source ? 'bundle_ref' AND r.source->>'bundle_ref' <> '')
	`, args...).Scan(&out.Runs, &out.Jobs, &out.Artifacts, &out.ArtifactBytes,
		&out.StepLogs, &out.StepLogBytes, &out.SourceBundles)
	out.Blobs = out.Artifacts + out.StepLogs + out.SourceBundles
	return out, err
}

// collectRunsBlobs gathers references and prefixes for the given run ids.
func collectRunsBlobs(ctx context.Context, tx pgx.Tx, runIDs []uuid.UUID) (*blobCollector, error) {
	b := newBlobCollector()
	if len(runIDs) == 0 {
		return b, nil
	}
	queries := []string{
		`SELECT a.blob_ref FROM artifacts a WHERE a.run_id = ANY($1)`,
		`SELECT st.log_ref FROM steps st JOIN jobs j ON j.id = st.job_id
		  WHERE j.run_id = ANY($1) AND st.log_ref <> ''`,
		`SELECT st.summary_ref FROM steps st JOIN jobs j ON j.id = st.job_id
		  WHERE j.run_id = ANY($1) AND st.summary_ref <> ''`,
		`SELECT source->>'bundle_ref' FROM workflow_runs
		  WHERE id = ANY($1) AND source ? 'bundle_ref'`,
		`SELECT u.blob_ref FROM gh_cache_uploads u
		  WHERE u.job_id IN (SELECT j.id FROM jobs j WHERE j.run_id = ANY($1))`,
		`SELECT c.blob_ref FROM gh_cache_upload_chunks c
		  WHERE c.upload_id IN (SELECT u.id FROM gh_cache_uploads u
		    WHERE u.job_id IN (SELECT j.id FROM jobs j WHERE j.run_id = ANY($1)))`,
	}
	for _, sql := range queries {
		if err := collectRowsRefs(ctx, tx, b, sql, runIDs); err != nil {
			return nil, err
		}
	}
	for _, id := range runIDs {
		b.addPrefix("logs/" + id.String() + "/")
		b.addPrefix("artifacts/" + id.String() + "/")
	}
	rows, err := tx.Query(ctx, `SELECT j.id FROM jobs j WHERE j.run_id = ANY($1)`, runIDs)
	if err != nil {
		return nil, err
	}
	var jobIDs []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		jobIDs = append(jobIDs, id)
		b.addPrefix("summaries/" + id.String() + "/")
		b.addPrefix("exec/" + id.String() + "/")
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(jobIDs) > 0 {
		ex, err := tx.Query(ctx, `SELECT job_id, id FROM exec_requests WHERE job_id = ANY($1)`, jobIDs)
		if err != nil {
			return nil, err
		}
		for ex.Next() {
			var jobID, execID uuid.UUID
			if err := ex.Scan(&jobID, &execID); err != nil {
				ex.Close()
				return nil, err
			}
			b.addRef(fmt.Sprintf("exec/%s/%s.out", jobID, execID))
			b.addRef(fmt.Sprintf("exec/%s/%s.stdin", jobID, execID))
		}
		ex.Close()
		if err := ex.Err(); err != nil {
			return nil, err
		}
		ups, err := tx.Query(ctx, `SELECT DISTINCT id FROM gh_cache_uploads WHERE job_id = ANY($1)`, jobIDs)
		if err != nil {
			return nil, err
		}
		for ups.Next() {
			var id int64
			if err := ups.Scan(&id); err != nil {
				ups.Close()
				return nil, err
			}
			b.addPrefix(fmt.Sprintf("gh-incoming/%d/", id))
		}
		ups.Close()
		if err := ups.Err(); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// PruneRuns deletes terminal runs matching the filter in bounded batches.
// DryRun reports the same counts without deleting anything.
func (s *Store) PruneRuns(ctx context.Context, f RunPruneFilter) (RunPruneResult, error) {
	statuses, err := normalizeRunPruneStatuses(f.Statuses)
	if err != nil {
		return RunPruneResult{}, err
	}
	args := runPruneArgs(f, statuses)
	if f.DryRun {
		out, err := s.runPruneCounts(ctx, args)
		if err != nil {
			return RunPruneResult{}, err
		}
		out.DryRun = true
		return out, nil
	}
	out := RunPruneResult{DryRun: false}
	agg := newBlobCollector()
	const batch = 500
	for {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return RunPruneResult{}, err
		}
		rows, err := tx.Query(ctx, `
			SELECT r.id FROM workflow_runs r `+runPruneWhere+`
			ORDER BY COALESCE(r.completed_at, r.created_at), r.id
			LIMIT $5
			FOR UPDATE OF r SKIP LOCKED`, append(args, batch)...)
		if err != nil {
			tx.Rollback(ctx)
			return RunPruneResult{}, err
		}
		var ids []uuid.UUID
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				tx.Rollback(ctx)
				return RunPruneResult{}, err
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			tx.Rollback(ctx)
			return RunPruneResult{}, err
		}
		if len(ids) == 0 {
			_ = tx.Commit(ctx)
			break
		}
		b, err := collectRunsBlobs(ctx, tx, ids)
		if err != nil {
			tx.Rollback(ctx)
			return RunPruneResult{}, err
		}
		var jobs, artifacts, stepLogs, sourceBundles int
		var artifactBytes, stepLogBytes int64
		if err := tx.QueryRow(ctx, `
			SELECT
				(SELECT count(*) FROM jobs WHERE run_id = ANY($1)),
				(SELECT count(*) FROM artifacts WHERE run_id = ANY($1)),
				COALESCE((SELECT sum(size_bytes) FROM artifacts WHERE run_id = ANY($1)), 0),
				(SELECT count(*) FROM steps st JOIN jobs j ON j.id = st.job_id
				  WHERE j.run_id = ANY($1) AND (st.log_ref <> '' OR st.summary_ref <> '')),
				COALESCE((SELECT sum(st.log_bytes) FROM steps st JOIN jobs j ON j.id = st.job_id
				  WHERE j.run_id = ANY($1)), 0),
				(SELECT count(DISTINCT source->>'bundle_ref') FROM workflow_runs
				  WHERE id = ANY($1) AND source ? 'bundle_ref' AND source->>'bundle_ref' <> '')
		`, ids).Scan(&jobs, &artifacts, &artifactBytes, &stepLogs, &stepLogBytes, &sourceBundles); err != nil {
			tx.Rollback(ctx)
			return RunPruneResult{}, err
		}
		if _, err := tx.Exec(ctx, `
			DELETE FROM gh_cache_uploads
			WHERE job_id IN (SELECT id FROM jobs WHERE run_id = ANY($1))`, ids); err != nil {
			tx.Rollback(ctx)
			return RunPruneResult{}, err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM workflow_runs WHERE id = ANY($1)`, ids); err != nil {
			tx.Rollback(ctx)
			return RunPruneResult{}, err
		}
		refs, prefixes := b.lists()
		refs, err = keepUnreferencedBlobs(ctx, tx, refs)
		if err != nil {
			tx.Rollback(ctx)
			return RunPruneResult{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return RunPruneResult{}, err
		}
		// Drop the batch-local collector; the final reference filter runs after
		// every batch so a bundle shared by two soon-to-be-deleted runs is
		// released only once.
		for _, ref := range refs {
			agg.refs[ref] = struct{}{}
		}
		for _, prefix := range prefixes {
			agg.prefixes[prefix] = struct{}{}
		}
		out.Runs += len(ids)
		out.Jobs += jobs
		out.Artifacts += artifacts
		out.ArtifactBytes += artifactBytes
		out.StepLogs += stepLogs
		out.StepLogBytes += stepLogBytes
		out.SourceBundles += sourceBundles
		if len(ids) < batch {
			break
		}
	}
	allRefs, _ := agg.lists()
	// Re-check against surviving rows: a shared content-addressed bundle must
	// survive while another run still references it.
	filtered, ferr := keepUnreferencedBlobs(ctx, s.pool, allRefs)
	if ferr != nil {
		filtered = nil // safe fallback: leave blobs for the retention sweep
	}
	out.BlobRefList = filtered
	out.BlobPrefixes = agg.listsPrefixes()
	out.Blobs = len(out.BlobRefList)
	return out, nil
}

// DeleteRun removes one run owned by the org and returns the blob references
// and prefixes the API should drop after commit.
func (s *Store) DeleteRun(ctx context.Context, orgID, runID uuid.UUID) (RunPruneResult, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return RunPruneResult{}, err
	}
	defer tx.Rollback(ctx)
	var id uuid.UUID
	if err := tx.QueryRow(ctx, `
		SELECT r.id FROM workflow_runs r JOIN projects p ON p.id = r.project_id
		WHERE r.id = $1 AND p.org_id = $2 FOR UPDATE OF r`, runID, orgID).Scan(&id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return RunPruneResult{}, ErrNotFound
		}
		return RunPruneResult{}, err
	}
	b, err := collectRunsBlobs(ctx, tx, []uuid.UUID{id})
	if err != nil {
		return RunPruneResult{}, err
	}
	var out RunPruneResult
	if err := tx.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM jobs WHERE run_id = $1),
			(SELECT count(*) FROM artifacts WHERE run_id = $1),
			COALESCE((SELECT sum(size_bytes) FROM artifacts WHERE run_id = $1), 0),
			(SELECT count(*) FROM steps st JOIN jobs j ON j.id = st.job_id
			  WHERE j.run_id = $1 AND (st.log_ref <> '' OR st.summary_ref <> '')),
			COALESCE((SELECT sum(st.log_bytes) FROM steps st JOIN jobs j ON j.id = st.job_id
			  WHERE j.run_id = $1), 0),
			(SELECT count(DISTINCT source->>'bundle_ref') FROM workflow_runs
			  WHERE id = $1 AND source ? 'bundle_ref' AND source->>'bundle_ref' <> '')
	`, id).Scan(&out.Jobs, &out.Artifacts, &out.ArtifactBytes, &out.StepLogs, &out.StepLogBytes, &out.SourceBundles); err != nil {
		return RunPruneResult{}, err
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM gh_cache_uploads
		WHERE job_id IN (SELECT id FROM jobs WHERE run_id = $1)`, id); err != nil {
		return RunPruneResult{}, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM workflow_runs WHERE id = $1`, id); err != nil {
		return RunPruneResult{}, err
	}
	refs, prefixes := b.lists()
	refs, err = keepUnreferencedBlobs(ctx, tx, refs)
	if err != nil {
		return RunPruneResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return RunPruneResult{}, err
	}
	out.Runs = 1
	out.BlobRefList, out.BlobPrefixes = refs, prefixes
	out.Blobs = len(out.BlobRefList)
	return out, nil
}

// RunClearResult reports how many terminal runs a hide/clear matched.
type RunClearResult struct {
	DryRun  bool `json:"dry_run"`
	Cleared int  `json:"cleared"`
}

// ClearRuns hides terminal runs matching the filter from default lists
// without deleting their rows or blobs.
func (s *Store) ClearRuns(ctx context.Context, f RunPruneFilter) (RunClearResult, error) {
	statuses, err := normalizeRunPruneStatuses(f.Statuses)
	if err != nil {
		return RunClearResult{}, err
	}
	args := runPruneArgs(f, statuses)
	if f.DryRun {
		var n int
		err := s.pool.QueryRow(ctx, `
			SELECT count(*) FROM workflow_runs r `+runPruneWhere+`
			  AND r.cleared_at IS NULL`, args...).Scan(&n)
		return RunClearResult{DryRun: true, Cleared: n}, err
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE workflow_runs r
		SET cleared_at = now()
		FROM projects p
		WHERE p.id = r.project_id
		  AND p.org_id = $1
		  AND ($2::uuid IS NULL OR r.project_id = $2)
		  AND r.status IN ('completed', 'cancelled')
		  AND (r.status = ANY($3) OR r.conclusion = ANY($3))
		  AND ($4::bigint = 0 OR COALESCE(r.completed_at, r.created_at) < now() - make_interval(secs => $4))
		  AND r.cleared_at IS NULL`, args...)
	if err != nil {
		return RunClearResult{}, err
	}
	return RunClearResult{Cleared: int(tag.RowsAffected())}, nil
}

// RunCancelBulkFilter selects active runs to cancel in bulk (for example
// stale merged-PR runs for a project, PR number or ref).
type RunCancelBulkFilter struct {
	OrgID     uuid.UUID
	ProjectID *uuid.UUID
	PR        string
	Ref       string
	Statuses  []string
	OlderThan time.Duration
	DryRun    bool
}

// RunCancelBulkResult reports how many active runs/jobs a bulk cancel matched.
type RunCancelBulkResult struct {
	DryRun bool `json:"dry_run"`
	Runs   int  `json:"runs"`
	Jobs   int  `json:"jobs"`
}

func normalizeActiveRunStatuses(in []string) ([]string, error) {
	if len(in) == 0 {
		return []string{"queued", "in_progress", "awaiting_approval"}, nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		s := strings.ToLower(strings.TrimSpace(raw))
		switch s {
		case "queued", "in_progress", "awaiting_approval", "waiting_approval":
			if s == "waiting_approval" {
				s = "awaiting_approval"
			}
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		default:
			return nil, fmt.Errorf("invalid active run status %q (allowed: queued, in_progress, awaiting_approval)", raw)
		}
	}
	if len(out) == 0 {
		return []string{"queued", "in_progress", "awaiting_approval"}, nil
	}
	return out, nil
}

func bulkCancelArgs(f RunCancelBulkFilter, statuses []string) []any {
	var project any
	if f.ProjectID != nil {
		project = *f.ProjectID
	}
	secs := int64(f.OlderThan.Seconds())
	if secs < 0 {
		secs = 0
	}
	ref := strings.TrimSpace(f.Ref)
	refMatch := ref
	if ref != "" && !strings.HasPrefix(ref, "refs/") {
		refMatch = "refs/heads/" + ref
	}
	return []any{f.OrgID, project, strings.TrimSpace(f.PR), ref, refMatch, statuses, secs}
}

const bulkCancelWhere = `
	FROM workflow_runs r
	JOIN projects p ON p.id = r.project_id
	WHERE p.org_id = $1
	  AND ($2::uuid IS NULL OR r.project_id = $2)
	  AND ($3 = '' OR r.source->>'pr_number' = $3)
	  AND ($4 = '' OR r.ref = $4 OR r.ref = $5)
	  AND r.status = ANY($6)
	  AND ($7::bigint = 0 OR r.created_at < now() - make_interval(secs => $7))`

// CancelRunsBulk cancels active runs matching the filter (project/PR/ref/age)
// and their queued/waiting jobs. DryRun reports the match without mutating.
func (s *Store) CancelRunsBulk(ctx context.Context, f RunCancelBulkFilter) (RunCancelBulkResult, error) {
	statuses, err := normalizeActiveRunStatuses(f.Statuses)
	if err != nil {
		return RunCancelBulkResult{}, err
	}
	args := bulkCancelArgs(f, statuses)
	if f.DryRun {
		var out RunCancelBulkResult
		out.DryRun = true
		err := s.pool.QueryRow(ctx, `
			WITH matching AS (SELECT r.id `+bulkCancelWhere+`)
			SELECT (SELECT count(*) FROM matching),
			       (SELECT count(*) FROM jobs j WHERE j.run_id IN (SELECT id FROM matching)
			          AND j.status IN ('queued', 'waiting', 'waiting_approval', 'in_progress'))`, args...).
			Scan(&out.Runs, &out.Jobs)
		return out, err
	}
	out := RunCancelBulkResult{}
	const batch = 500
	for {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return RunCancelBulkResult{}, err
		}
		rows, err := tx.Query(ctx, `
			SELECT r.id `+bulkCancelWhere+`
			ORDER BY r.created_at, r.id
			LIMIT $8
			FOR UPDATE OF r SKIP LOCKED`, append(args, batch)...)
		if err != nil {
			tx.Rollback(ctx)
			return RunCancelBulkResult{}, err
		}
		var ids []uuid.UUID
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				tx.Rollback(ctx)
				return RunCancelBulkResult{}, err
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			tx.Rollback(ctx)
			return RunCancelBulkResult{}, err
		}
		if len(ids) == 0 {
			_ = tx.Commit(ctx)
			break
		}
		tag, err := tx.Exec(ctx, `
			UPDATE workflow_runs
			SET status = 'cancelled', conclusion = 'cancelled', completed_at = now(),
			    cancel_in_progress = false, cleared_at = NULL
			WHERE id = ANY($1) AND status NOT IN ('completed', 'cancelled')`, ids)
		if err != nil {
			tx.Rollback(ctx)
			return RunCancelBulkResult{}, err
		}
		out.Runs += int(tag.RowsAffected())
		jt, err := tx.Exec(ctx, `
			UPDATE jobs SET status = 'cancelled', conclusion = 'cancelled', completed_at = now(),
			    runner_id = NULL, lease_expires_at = NULL
			WHERE run_id = ANY($1) AND status IN ('queued', 'waiting', 'waiting_approval', 'in_progress')`, ids)
		if err != nil {
			tx.Rollback(ctx)
			return RunCancelBulkResult{}, err
		}
		out.Jobs += int(jt.RowsAffected())
		if _, err := tx.Exec(ctx, `
			UPDATE deployments SET status = 'failure', completed_at = now()
			WHERE run_id = ANY($1) AND status IN ('queued', 'in_progress')`, ids); err != nil {
			tx.Rollback(ctx)
			return RunCancelBulkResult{}, err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE steps SET status = 'cancelled', conclusion = 'cancelled', completed_at = now()
			WHERE status IN ('queued', 'running')
			  AND job_id IN (SELECT id FROM jobs WHERE run_id = ANY($1))`, ids); err != nil {
			tx.Rollback(ctx)
			return RunCancelBulkResult{}, err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE job_leases SET released_at = now()
			WHERE released_at IS NULL
			  AND job_id IN (SELECT id FROM jobs WHERE run_id = ANY($1))`, ids); err != nil {
			tx.Rollback(ctx)
			return RunCancelBulkResult{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return RunCancelBulkResult{}, err
		}
		if len(ids) < batch {
			break
		}
	}
	return out, nil
}

// sortStatuses keeps deterministic output for callers reporting filters.
func sortStatuses(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}
