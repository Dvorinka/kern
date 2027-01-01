package store

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

// CleanupResult reports a bulk artifact/cache/log cleanup preview or result.
type CleanupResult struct {
	DryRun       bool     `json:"dry_run"`
	Entries      int      `json:"entries"`
	Bytes        int64    `json:"bytes"`
	Blobs        int      `json:"blobs"`
	BlobsDeleted int      `json:"blobs_deleted"`
	BlobRefList  []string `json:"-"`
	BlobPrefixes []string `json:"-"`
}

// PruneCountResult reports a bulk row prune preview or result.
type PruneCountResult struct {
	DryRun  bool  `json:"dry_run"`
	Deleted int64 `json:"deleted"`
}

func cleanupScopeArgs(orgID uuid.UUID, projectID *uuid.UUID, olderThan time.Duration) []any {
	var project any
	if projectID != nil {
		project = *projectID
	}
	secs := int64(olderThan.Seconds())
	if secs < 0 {
		secs = 0
	}
	return []any{orgID, project, secs}
}

// PruneArtifacts deletes artifacts owned by the org (optionally one project)
// older than olderThan and returns the blob references to remove.
func (s *Store) PruneArtifacts(ctx context.Context, orgID uuid.UUID, projectID *uuid.UUID, olderThan time.Duration, dryRun bool) (CleanupResult, error) {
	args := cleanupScopeArgs(orgID, projectID, olderThan)
	where := `
		FROM artifacts a
		JOIN workflow_runs r ON r.id = a.run_id
		JOIN projects p ON p.id = r.project_id
		WHERE p.org_id = $1
		  AND ($2::uuid IS NULL OR r.project_id = $2)
		  AND ($3::bigint = 0 OR a.created_at < now() - make_interval(secs => $3))`
	if dryRun {
		var out CleanupResult
		if err := s.pool.QueryRow(ctx, `
			SELECT count(*), COALESCE(sum(a.size_bytes), 0) `+where, args...).
			Scan(&out.Entries, &out.Bytes); err != nil {
			return CleanupResult{}, err
		}
		out.Blobs = out.Entries
		out.DryRun = true
		return out, nil
	}
	out := CleanupResult{}
	const batch = 1000
	for {
		rows, err := s.pool.Query(ctx, `
			WITH doomed AS (
				SELECT a.id
				FROM artifacts a
				JOIN workflow_runs r ON r.id = a.run_id
				JOIN projects p ON p.id = r.project_id
				WHERE p.org_id = $1
				  AND ($2::uuid IS NULL OR r.project_id = $2)
				  AND ($3::bigint = 0 OR a.created_at < now() - make_interval(secs => $3))
				ORDER BY a.created_at, a.id
				LIMIT $4
				FOR UPDATE OF a SKIP LOCKED
			)
			DELETE FROM artifacts a USING doomed d
			WHERE a.id = d.id
			RETURNING a.blob_ref, a.size_bytes`, append(args, batch)...)
		if err != nil {
			return CleanupResult{}, err
		}
		n := 0
		for rows.Next() {
			var ref string
			var size int64
			if err := rows.Scan(&ref, &size); err != nil {
				rows.Close()
				return CleanupResult{}, err
			}
			out.Entries++
			out.Bytes += size
			out.BlobRefList = append(out.BlobRefList, ref)
			n++
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return CleanupResult{}, err
		}
		if n < batch {
			break
		}
	}
	sort.Strings(out.BlobRefList)
	out.Blobs = len(out.BlobRefList)
	return out, nil
}

// PruneCacheEntries deletes action-cache rows owned by the org (optionally one
// project) whose last use is older than olderThan, returning blob refs.
func (s *Store) PruneCacheEntries(ctx context.Context, orgID uuid.UUID, projectID *uuid.UUID, olderThan time.Duration, dryRun bool) (CleanupResult, error) {
	args := cleanupScopeArgs(orgID, projectID, olderThan)
	where := `
		FROM cache_entries c
		JOIN projects p ON p.id = c.project_id
		WHERE p.org_id = $1
		  AND ($2::uuid IS NULL OR c.project_id = $2)
		  AND ($3::bigint = 0 OR c.last_used_at < now() - make_interval(secs => $3))`
	if dryRun {
		var out CleanupResult
		if err := s.pool.QueryRow(ctx, `
			SELECT count(*), COALESCE(sum(c.size_bytes), 0) `+where, args...).
			Scan(&out.Entries, &out.Bytes); err != nil {
			return CleanupResult{}, err
		}
		out.Blobs = out.Entries
		out.DryRun = true
		return out, nil
	}
	out := CleanupResult{}
	const batch = 1000
	for {
		rows, err := s.pool.Query(ctx, `
			WITH doomed AS (
				SELECT c.id
				FROM cache_entries c
				JOIN projects p ON p.id = c.project_id
				WHERE p.org_id = $1
				  AND ($2::uuid IS NULL OR c.project_id = $2)
				  AND ($3::bigint = 0 OR c.last_used_at < now() - make_interval(secs => $3))
				ORDER BY c.last_used_at, c.id
				LIMIT $4
				FOR UPDATE OF c SKIP LOCKED
			)
			DELETE FROM cache_entries c USING doomed d
			WHERE c.id = d.id
			RETURNING c.blob_ref, c.size_bytes`, append(args, batch)...)
		if err != nil {
			return CleanupResult{}, err
		}
		n := 0
		for rows.Next() {
			var ref string
			var size int64
			if err := rows.Scan(&ref, &size); err != nil {
				rows.Close()
				return CleanupResult{}, err
			}
			out.Entries++
			out.Bytes += size
			out.BlobRefList = append(out.BlobRefList, ref)
			n++
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return CleanupResult{}, err
		}
		if n < batch {
			break
		}
	}
	sort.Strings(out.BlobRefList)
	out.Blobs = len(out.BlobRefList)
	return out, nil
}

// PruneWorkflowVersionsOrg deletes unreferenced workflow versions older than
// maxAge for the org (optionally one project), keeping the latest trusted
// valid version per workflow and every version a run references.
func (s *Store) PruneWorkflowVersionsOrg(ctx context.Context, orgID uuid.UUID, projectID *uuid.UUID, maxAge time.Duration, dryRun bool) (PruneCountResult, error) {
	if maxAge <= 0 {
		return PruneCountResult{DryRun: dryRun}, nil
	}
	var project any
	if projectID != nil {
		project = *projectID
	}
	secs := int64(maxAge.Seconds())
	args := []any{orgID, project, secs}
	const where = `
		FROM workflow_versions v
		JOIN workflows w ON w.id = v.workflow_id
		JOIN projects p ON p.id = w.project_id
		WHERE p.org_id = $1
		  AND ($2::uuid IS NULL OR p.id = $2)
		  AND v.created_at < now() - make_interval(secs => $3)
		  AND NOT EXISTS (SELECT 1 FROM workflow_runs r WHERE r.workflow_version_id = v.id)
		  AND v.id IS DISTINCT FROM (
			SELECT l.id FROM workflow_versions l
			WHERE l.workflow_id = v.workflow_id AND l.trusted AND l.valid
			ORDER BY l.created_at DESC, l.id DESC
			LIMIT 1
		  )`
	if dryRun {
		var n int64
		if err := s.pool.QueryRow(ctx, `SELECT count(*) `+where, args...).Scan(&n); err != nil {
			return PruneCountResult{}, err
		}
		return PruneCountResult{DryRun: true, Deleted: n}, nil
	}
	var total int64
	const batch = 1000
	for {
		tag, err := s.pool.Exec(ctx, `
			WITH doomed AS (
				SELECT v.id `+where+`
				ORDER BY v.created_at, v.id
				LIMIT $4
				FOR UPDATE OF v SKIP LOCKED
			)
			DELETE FROM workflow_versions v USING doomed d WHERE v.id = d.id`,
			append(args, batch)...)
		if err != nil {
			return PruneCountResult{}, err
		}
		n := tag.RowsAffected()
		total += n
		if n < batch {
			break
		}
	}
	// Bodies are shared content-addressed rows; reclaim orphans after versions
	// disappear so the bloat sweep does not leave dead JSON behind.
	_, _ = s.pool.Exec(ctx, `
		DELETE FROM workflow_version_bodies b
		WHERE NOT EXISTS (SELECT 1 FROM workflow_versions v
			WHERE v.content_sha256 <> '' AND v.content_sha256 = b.content_sha256)`)
	return PruneCountResult{Deleted: total}, nil
}

// PruneWebhookDeliveriesOrg removes the org's webhook deliveries older than
// age without touching rows owned by other orgs or unassigned deliveries.
func (s *Store) PruneWebhookDeliveriesOrg(ctx context.Context, orgID uuid.UUID, age time.Duration, dryRun bool) (PruneCountResult, error) {
	secs := int64(age.Seconds())
	if secs < 0 {
		secs = 0
	}
	if dryRun {
		var n int64
		err := s.pool.QueryRow(ctx, `
			SELECT count(*) FROM webhook_deliveries
			WHERE org_id = $1 AND received_at < now() - make_interval(secs => $2)`, orgID, secs).Scan(&n)
		return PruneCountResult{DryRun: true, Deleted: n}, err
	}
	var total int64
	const batch = 1000
	for {
		tag, err := s.pool.Exec(ctx, `
			WITH doomed AS (
				SELECT id FROM webhook_deliveries
				WHERE org_id = $1 AND received_at < now() - make_interval(secs => $2)
				ORDER BY received_at, id
				LIMIT $3
				FOR UPDATE SKIP LOCKED
			)
			DELETE FROM webhook_deliveries d USING doomed WHERE d.id = doomed.id`, orgID, secs, batch)
		if err != nil {
			return PruneCountResult{}, err
		}
		n := tag.RowsAffected()
		total += n
		if n < batch {
			break
		}
	}
	return PruneCountResult{Deleted: total}, nil
}

// PruneNotifyDeliveriesOrg removes terminal notification deliveries older
// than age for the org.
func (s *Store) PruneNotifyDeliveriesOrg(ctx context.Context, orgID uuid.UUID, age time.Duration, dryRun bool) (PruneCountResult, error) {
	if age <= 0 {
		return PruneCountResult{DryRun: dryRun}, nil
	}
	secs := int64(age.Seconds())
	if dryRun {
		var n int64
		err := s.pool.QueryRow(ctx, `
			SELECT count(*) FROM notify_deliveries
			WHERE org_id = $1 AND delivered_at IS NOT NULL
			  AND delivered_at < now() - make_interval(secs => $2)`, orgID, secs).Scan(&n)
		return PruneCountResult{DryRun: true, Deleted: n}, err
	}
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM notify_deliveries
		WHERE org_id = $1 AND delivered_at IS NOT NULL
		  AND delivered_at < now() - make_interval(secs => $2)`, orgID, secs)
	if err != nil {
		return PruneCountResult{}, err
	}
	return PruneCountResult{Deleted: tag.RowsAffected()}, nil
}

// PruneAuditEventsOrg removes the org's audit rows older than age.
func (s *Store) PruneAuditEventsOrg(ctx context.Context, orgID uuid.UUID, age time.Duration, dryRun bool) (PruneCountResult, error) {
	if age <= 0 {
		return PruneCountResult{DryRun: dryRun}, nil
	}
	secs := int64(age.Seconds())
	if dryRun {
		var n int64
		err := s.pool.QueryRow(ctx, `
			SELECT count(*) FROM audit_events
			WHERE org_id = $1 AND created_at < now() - make_interval(secs => $2)`, orgID, secs).Scan(&n)
		return PruneCountResult{DryRun: true, Deleted: n}, err
	}
	var total int64
	const batch = 1000
	for {
		tag, err := s.pool.Exec(ctx, `
			WITH doomed AS (
				SELECT id FROM audit_events
				WHERE org_id = $1 AND created_at < now() - make_interval(secs => $2)
				ORDER BY created_at, id
				LIMIT $3
				FOR UPDATE SKIP LOCKED
			)
			DELETE FROM audit_events a USING doomed WHERE a.id = doomed.id`, orgID, secs, batch)
		if err != nil {
			return PruneCountResult{}, err
		}
		n := tag.RowsAffected()
		total += n
		if n < batch {
			break
		}
	}
	return PruneCountResult{Deleted: total}, nil
}

// PruneTestResultsOrg removes test-result rows older than age in the org
// (optionally one project).
func (s *Store) PruneTestResultsOrg(ctx context.Context, orgID uuid.UUID, projectID *uuid.UUID, age time.Duration, dryRun bool) (PruneCountResult, error) {
	if age <= 0 {
		return PruneCountResult{DryRun: dryRun}, nil
	}
	args := cleanupScopeArgs(orgID, projectID, age)
	const where = `
		FROM test_results t
		JOIN projects p ON p.id = t.project_id
		WHERE p.org_id = $1
		  AND ($2::uuid IS NULL OR t.project_id = $2)
		  AND t.created_at < now() - make_interval(secs => $3)`
	if dryRun {
		var n int64
		if err := s.pool.QueryRow(ctx, `SELECT count(*) `+where, args...).Scan(&n); err != nil {
			return PruneCountResult{}, err
		}
		return PruneCountResult{DryRun: true, Deleted: n}, nil
	}
	var total int64
	const batch = 1000
	for {
		tag, err := s.pool.Exec(ctx, `
			WITH doomed AS (
				SELECT t.id `+where+`
				ORDER BY t.created_at, t.id
				LIMIT $4
				FOR UPDATE OF t SKIP LOCKED
			)
			DELETE FROM test_results t USING doomed d WHERE t.id = d.id`,
			append(args, batch)...)
		if err != nil {
			return PruneCountResult{}, err
		}
		n := tag.RowsAffected()
		total += n
		if n < batch {
			break
		}
	}
	return PruneCountResult{Deleted: total}, nil
}

// TrimOldStepSpecs clears compiled steps.spec payloads on terminal runs older
// than olderThan in bounded batches so historical step rows stay compact while
// preserving status, timing, exit codes, and log references.
func (s *Store) TrimOldStepSpecs(ctx context.Context, olderThan time.Duration, batchLimit int) (int64, error) {
	if olderThan <= 0 {
		return 0, nil
	}
	if batchLimit <= 0 {
		batchLimit = 500
	}
	const maxBatches = 20
	var total int64
	secs := int64(olderThan.Seconds())
	for range maxBatches {
		tag, err := s.pool.Exec(ctx, `
			WITH target AS (
				SELECT s.id FROM steps s
				JOIN jobs j ON j.id = s.job_id
				JOIN workflow_runs r ON r.id = j.run_id
				WHERE s.spec <> '{}'::jsonb
				  AND r.status IN ('completed', 'cancelled')
				  AND r.completed_at IS NOT NULL
				  AND r.completed_at < now() - make_interval(secs => $1)
				ORDER BY s.id
				LIMIT $2
				FOR UPDATE OF s SKIP LOCKED
			)
			UPDATE steps s
			SET spec = '{}'::jsonb
			FROM target
			WHERE s.id = target.id`,
			secs, batchLimit)
		if err != nil {
			return total, err
		}
		n := tag.RowsAffected()
		total += n
		if n < int64(batchLimit) {
			break
		}
	}
	return total, nil
}

// PruneStepBlobsOrg clears step log/summary references on runs completed
// before olderThan in the org/project and returns the blobs to remove.
func (s *Store) PruneStepBlobsOrg(ctx context.Context, orgID uuid.UUID, projectID *uuid.UUID, olderThan time.Duration, dryRun bool) (CleanupResult, error) {
	if olderThan <= 0 {
		return CleanupResult{DryRun: dryRun}, nil
	}
	args := cleanupScopeArgs(orgID, projectID, olderThan)
	const where = `
		FROM steps st
		JOIN jobs j ON j.id = st.job_id
		JOIN workflow_runs r ON r.id = j.run_id
		JOIN projects p ON p.id = r.project_id
		WHERE p.org_id = $1
		  AND ($2::uuid IS NULL OR r.project_id = $2)
		  AND r.completed_at IS NOT NULL
		  AND r.completed_at < now() - make_interval(secs => $3)
		  AND (st.log_ref <> '' OR st.summary_ref <> '')`
	if dryRun {
		var out CleanupResult
		if err := s.pool.QueryRow(ctx, `
			SELECT count(*), COALESCE(sum(st.log_bytes), 0) `+where, args...).
			Scan(&out.Entries, &out.Bytes); err != nil {
			return CleanupResult{}, err
		}
		out.Blobs = out.Entries
		out.DryRun = true
		return out, nil
	}
	out := CleanupResult{}
	const batch = 1000
	for {
		rows, err := s.pool.Query(ctx, `
			WITH doomed AS (
				SELECT st.id, st.log_ref, st.summary_ref, st.log_bytes `+where+`
				ORDER BY st.id
				LIMIT $4
				FOR UPDATE OF st SKIP LOCKED
			), upd AS (
				UPDATE steps st SET log_ref = '', log_bytes = 0, summary_ref = ''
				FROM doomed d WHERE st.id = d.id
				RETURNING st.id
			)
			SELECT d.log_ref, d.summary_ref, d.log_bytes
			FROM doomed d JOIN upd u ON u.id = d.id`, append(args, batch)...)
		if err != nil {
			return CleanupResult{}, err
		}
		n := 0
		for rows.Next() {
			var logRef, summaryRef string
			var logBytes int64
			if err := rows.Scan(&logRef, &summaryRef, &logBytes); err != nil {
				rows.Close()
				return CleanupResult{}, err
			}
			if logRef != "" {
				out.BlobRefList = append(out.BlobRefList, logRef)
			}
			if summaryRef != "" {
				out.BlobRefList = append(out.BlobRefList, summaryRef)
			}
			out.Entries++
			out.Bytes += logBytes
			n++
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return CleanupResult{}, err
		}
		if n < batch {
			break
		}
	}
	out.Blobs = len(out.BlobRefList)
	return out, nil
}

// MaintenanceTables is the allowlist of tables safe to VACUUM/ANALYZE through
// the operator maintenance endpoint. Identifiers are never built from raw
// client input.
var maintenanceTables = []string{
	"access_invites", "artifacts", "audit_events", "cache_entries", "deployments",
	"exec_requests", "gh_cache_upload_chunks", "gh_cache_uploads", "job_leases", "jobs",
	"notify_deliveries", "previews", "projects", "runner_project_affinity", "runners",
	"steps", "test_results", "webhook_deliveries", "workflow_runs",
	"workflow_version_bodies", "workflow_versions", "workflows",
}

// MaintenanceNames returns the sorted allowlist for docs/tests.
func MaintenanceNames() []string {
	out := append([]string(nil), maintenanceTables...)
	sort.Strings(out)
	return out
}

// MaintenanceStatement is one allowlisted table maintenance action.
type MaintenanceStatement struct {
	Table     string `json:"table"`
	Statement string `json:"statement"`
	Executed  bool   `json:"executed"`
}

func resolveMaintenanceTables(tables []string) ([]string, error) {
	if len(tables) == 0 {
		return MaintenanceNames(), nil
	}
	allowed := map[string]bool{}
	for _, t := range maintenanceTables {
		allowed[t] = true
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(tables))
	for _, raw := range tables {
		t := strings.ToLower(strings.TrimSpace(raw))
		if t == "" {
			continue
		}
		if !allowed[t] {
			return nil, fmt.Errorf("table %q is not in the maintenance allowlist", raw)
		}
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no maintenance tables selected")
	}
	sort.Strings(out)
	return out, nil
}

// RunMaintenance runs VACUUM (ANALYZE) or ANALYZE on allowlisted tables.
// dryRun returns the planned statements without executing them.
func (s *Store) RunMaintenance(ctx context.Context, action string, tables []string, dryRun bool) ([]MaintenanceStatement, error) {
	action = strings.ToLower(strings.TrimSpace(action))
	var prefix string
	switch action {
	case "vacuum":
		prefix = "VACUUM (ANALYZE) "
	case "analyze":
		prefix = "ANALYZE "
	default:
		return nil, fmt.Errorf("unknown maintenance action %q (want vacuum or analyze)", action)
	}
	have, err := resolveMaintenanceTables(tables)
	if err != nil {
		return nil, err
	}
	out := make([]MaintenanceStatement, 0, len(have))
	for _, t := range have {
		stmt := prefix + `"` + t + `"`
		item := MaintenanceStatement{Table: t, Statement: stmt}
		if !dryRun {
			if _, err := s.pool.Exec(ctx, stmt); err != nil {
				return out, fmt.Errorf("%s %s: %w", action, t, err)
			}
			item.Executed = true
		}
		out = append(out, item)
	}
	return out, nil
}
