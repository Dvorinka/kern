package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// QueueTotals summarizes the live queue and active runs in one org.
type QueueTotals struct {
	QueuedJobs          int `json:"queued_jobs"`
	WaitingJobs         int `json:"waiting_jobs"`
	WaitingApprovalJobs int `json:"waiting_approval_jobs"`
	InProgressJobs      int `json:"in_progress_jobs"`
	QueuedRuns          int `json:"queued_runs"`
	InProgressRuns      int `json:"in_progress_runs"`
	AwaitingApproval    int `json:"awaiting_approval_runs"`
	ActiveRuns          int `json:"active_runs"`
	ProjectsWithQueue   int `json:"projects_with_queue"`
}

// QueueProjectBreakdown is one project's queue depth.
type QueueProjectBreakdown struct {
	ProjectID        uuid.UUID  `json:"project_id"`
	ProjectSlug      string     `json:"project_slug"`
	Queued           int        `json:"queued"`
	Waiting          int        `json:"waiting"`
	WaitingApproval  int        `json:"waiting_approval"`
	InProgress       int        `json:"in_progress"`
	ActiveRuns       int        `json:"active_runs"`
	OldestQueuedAt   *time.Time `json:"oldest_queued_at,omitempty"`
	OldestAgeSeconds int64      `json:"oldest_age_seconds,omitempty"`
}

// QueueWorkflowBreakdown is one workflow's queue depth.
type QueueWorkflowBreakdown struct {
	ProjectSlug      string     `json:"project_slug"`
	WorkflowID       uuid.UUID  `json:"workflow_id"`
	WorkflowName     string     `json:"workflow_name"`
	WorkflowPath     string     `json:"workflow_path"`
	Queued           int        `json:"queued"`
	Waiting          int        `json:"waiting"`
	WaitingApproval  int        `json:"waiting_approval"`
	InProgress       int        `json:"in_progress"`
	ActiveRuns       int        `json:"active_runs"`
	OldestQueuedAt   *time.Time `json:"oldest_queued_at,omitempty"`
	OldestAgeSeconds int64      `json:"oldest_age_seconds,omitempty"`
}

// QueueStatusCount is one job/run status bucket.
type QueueStatusCount struct {
	Kind   string `json:"kind"`
	Status string `json:"status"`
	Count  int    `json:"count"`
}

// QueueJobSummary is one queue row with enough context to act on it.
type QueueJobSummary struct {
	ID             uuid.UUID  `json:"id"`
	RunID          uuid.UUID  `json:"run_id"`
	RunNumber      int        `json:"run_number"`
	RunStatus      string     `json:"run_status"`
	ProjectSlug    string     `json:"project_slug"`
	WorkflowName   string     `json:"workflow_name"`
	WorkflowPath   string     `json:"workflow_path"`
	JobKey         string     `json:"job_key"`
	Name           string     `json:"name"`
	Status         string     `json:"status"`
	Needs          []string   `json:"needs"`
	RunsOn         []string   `json:"runs_on"`
	Priority       int        `json:"priority"`
	QueuedAt       time.Time  `json:"queued_at"`
	AgeSeconds     int64      `json:"age_seconds"`
	LeaseExpiresAt *time.Time `json:"lease_expires_at,omitempty"`
	QueueReason    string     `json:"queue_reason,omitempty"`
	StuckReason    string     `json:"stuck_reason,omitempty"`
	PausedMatches  int        `json:"paused_matches,omitempty"`
}

// QueueRunnerState is one runner whose claim gate is closed or which is
// draining/offline - enough to explain why matching work is not moving.
type QueueRunnerState struct {
	ID           uuid.UUID `json:"id"`
	Name         string    `json:"name"`
	Status       string    `json:"status"`
	Draining     bool      `json:"draining"`
	DrainReason  string    `json:"drain_reason,omitempty"`
	ClaimsPaused string    `json:"claims_paused,omitempty"`
	Concurrency  int       `json:"concurrency"`
}

// QueueRunners summarizes claim capacity for the queue panel.
type QueueRunnersSummary struct {
	Total        int                `json:"total"`
	Online       int                `json:"online"`
	Offline      int                `json:"offline"`
	Draining     int                `json:"draining"`
	ClaimsPaused int                `json:"claims_paused"`
	OnlineSlots  int                `json:"online_slots"`
	Paused       []QueueRunnerState `json:"paused"`
}

// QueueSummary is the operator queue diagnostic snapshot.
type QueueSummary struct {
	GeneratedAt     time.Time                `json:"generated_at"`
	Totals          QueueTotals              `json:"totals"`
	ByProject       []QueueProjectBreakdown  `json:"by_project"`
	ByWorkflow      []QueueWorkflowBreakdown `json:"by_workflow"`
	ByStatus        []QueueStatusCount       `json:"by_status"`
	Oldest          []QueueJobSummary        `json:"oldest"`
	Waiting         []QueueJobSummary        `json:"waiting"`
	Stuck           []QueueJobSummary        `json:"stuck"`
	Unmatched       []QueueJobSummary        `json:"unmatched"`
	Runners         QueueRunnersSummary      `json:"runners"`
	UnmatchedQueued int                      `json:"unmatched_queued_jobs"`
}

func nullableProject(projectID *uuid.UUID) any {
	if projectID == nil {
		return nil
	}
	return *projectID
}

func scanQueueJobs(rows pgx.Rows, includeStuckReason bool) ([]QueueJobSummary, error) {
	defer rows.Close()
	out := []QueueJobSummary{}
	for rows.Next() {
		var q QueueJobSummary
		var stuck string
		if includeStuckReason {
			if err := rows.Scan(&q.ID, &q.RunID, &q.RunNumber, &q.RunStatus, &q.ProjectSlug,
				&q.WorkflowName, &q.WorkflowPath, &q.JobKey, &q.Name, &q.Status,
				&q.Needs, &q.RunsOn, &q.Priority, &q.QueuedAt, &q.AgeSeconds,
				&q.LeaseExpiresAt, &stuck); err != nil {
				return nil, err
			}
			q.StuckReason = stuck
		} else {
			if err := rows.Scan(&q.ID, &q.RunID, &q.RunNumber, &q.RunStatus, &q.ProjectSlug,
				&q.WorkflowName, &q.WorkflowPath, &q.JobKey, &q.Name, &q.Status,
				&q.Needs, &q.RunsOn, &q.Priority, &q.QueuedAt, &q.AgeSeconds,
				&q.LeaseExpiresAt); err != nil {
				return nil, err
			}
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

const queueJobSelect = `
	SELECT j.id, j.run_id, r.run_number, r.status, p.slug, w.name, w.path,
	       j.job_key, j.name, j.status, j.needs, j.runs_on, j.priority, j.queued_at,
	       EXTRACT(EPOCH FROM now() - j.queued_at)::bigint, j.lease_expires_at`

const queueJobFrom = `
	FROM jobs j
	JOIN workflow_runs r ON r.id = j.run_id
	JOIN projects p ON p.id = r.project_id
	JOIN workflows w ON w.id = r.workflow_id`

// QueueSummary reports queue depth by project/workflow/status plus oldest,
// waiting and stuck jobs, all scoped to one org (and optional project).
func (s *Store) QueueSummary(ctx context.Context, orgID uuid.UUID, projectID *uuid.UUID) (QueueSummary, error) {
	summary := QueueSummary{
		GeneratedAt: time.Now().UTC(),
		ByProject:   []QueueProjectBreakdown{},
		ByWorkflow:  []QueueWorkflowBreakdown{},
		ByStatus:    []QueueStatusCount{},
		Oldest:      []QueueJobSummary{},
		Waiting:     []QueueJobSummary{},
		Stuck:       []QueueJobSummary{},
		Unmatched:   []QueueJobSummary{},
		Runners: QueueRunnersSummary{
			Paused: []QueueRunnerState{},
		},
	}
	proj := nullableProject(projectID)

	if err := s.pool.QueryRow(ctx, `
		SELECT
			count(*) FILTER (WHERE j.status = 'queued'),
			count(*) FILTER (WHERE j.status = 'waiting'),
			count(*) FILTER (WHERE j.status = 'waiting_approval'),
			count(*) FILTER (WHERE j.status = 'in_progress'),
			count(DISTINCT p.id) FILTER (WHERE j.status IN ('queued', 'waiting', 'waiting_approval', 'in_progress'))
		`+queueJobFrom+`
		WHERE p.org_id = $1 AND ($2::uuid IS NULL OR p.id = $2)`, orgID, proj).
		Scan(&summary.Totals.QueuedJobs, &summary.Totals.WaitingJobs,
			&summary.Totals.WaitingApprovalJobs, &summary.Totals.InProgressJobs,
			&summary.Totals.ProjectsWithQueue); err != nil {
		return QueueSummary{}, fmt.Errorf("queue totals: %w", err)
	}
	if err := s.pool.QueryRow(ctx, `
		SELECT
			count(*) FILTER (WHERE r.status = 'queued'),
			count(*) FILTER (WHERE r.status = 'in_progress'),
			count(*) FILTER (WHERE r.status = 'awaiting_approval'),
			count(*) FILTER (WHERE r.status IN ('queued', 'in_progress', 'awaiting_approval'))
		FROM workflow_runs r
		JOIN projects p ON p.id = r.project_id
		WHERE p.org_id = $1 AND ($2::uuid IS NULL OR p.id = $2)`, orgID, proj).
		Scan(&summary.Totals.QueuedRuns, &summary.Totals.InProgressRuns,
			&summary.Totals.AwaitingApproval, &summary.Totals.ActiveRuns); err != nil {
		return QueueSummary{}, fmt.Errorf("queue active runs: %w", err)
	}

	projRows, err := s.pool.Query(ctx, `
		SELECT p.id, p.slug,
		       count(j.id) FILTER (WHERE j.status = 'queued'),
		       count(j.id) FILTER (WHERE j.status = 'waiting'),
		       count(j.id) FILTER (WHERE j.status = 'waiting_approval'),
		       count(j.id) FILTER (WHERE j.status = 'in_progress'),
		       count(DISTINCT r.id) FILTER (WHERE r.status IN ('queued', 'in_progress', 'awaiting_approval')),
		       min(j.queued_at) FILTER (WHERE j.status IN ('queued', 'waiting', 'waiting_approval')),
		       COALESCE(EXTRACT(EPOCH FROM now() - min(j.queued_at)
		                FILTER (WHERE j.status IN ('queued', 'waiting', 'waiting_approval')))::bigint, 0)
		FROM projects p
		LEFT JOIN workflow_runs r ON r.project_id = p.id
		LEFT JOIN jobs j ON j.run_id = r.id
		WHERE p.org_id = $1 AND ($2::uuid IS NULL OR p.id = $2)
		GROUP BY p.id, p.slug
		HAVING count(j.id) FILTER (WHERE j.status IN ('queued', 'waiting', 'waiting_approval', 'in_progress')) > 0
		    OR count(DISTINCT r.id) FILTER (WHERE r.status IN ('queued', 'in_progress', 'awaiting_approval')) > 0
		ORDER BY count(j.id) FILTER (WHERE j.status IN ('queued', 'waiting', 'waiting_approval')) DESC, p.slug`, orgID, proj)
	if err != nil {
		return QueueSummary{}, fmt.Errorf("queue by project: %w", err)
	}
	for projRows.Next() {
		var row QueueProjectBreakdown
		if err := projRows.Scan(&row.ProjectID, &row.ProjectSlug, &row.Queued,
			&row.Waiting, &row.WaitingApproval, &row.InProgress, &row.ActiveRuns,
			&row.OldestQueuedAt, &row.OldestAgeSeconds); err != nil {
			projRows.Close()
			return QueueSummary{}, err
		}
		summary.ByProject = append(summary.ByProject, row)
	}
	projRows.Close()
	if err := projRows.Err(); err != nil {
		return QueueSummary{}, err
	}

	wfRows, err := s.pool.Query(ctx, `
		SELECT p.slug, w.id, w.name, w.path,
		       count(j.id) FILTER (WHERE j.status = 'queued'),
		       count(j.id) FILTER (WHERE j.status = 'waiting'),
		       count(j.id) FILTER (WHERE j.status = 'waiting_approval'),
		       count(j.id) FILTER (WHERE j.status = 'in_progress'),
		       count(DISTINCT r.id) FILTER (WHERE r.status IN ('queued', 'in_progress', 'awaiting_approval')),
		       min(j.queued_at) FILTER (WHERE j.status IN ('queued', 'waiting', 'waiting_approval')),
		       COALESCE(EXTRACT(EPOCH FROM now() - min(j.queued_at)
		                FILTER (WHERE j.status IN ('queued', 'waiting', 'waiting_approval')))::bigint, 0)
		FROM workflow_runs r
		JOIN projects p ON p.id = r.project_id
		JOIN workflows w ON w.id = r.workflow_id
		LEFT JOIN jobs j ON j.run_id = r.id
		WHERE p.org_id = $1 AND ($2::uuid IS NULL OR p.id = $2)
		GROUP BY p.slug, w.id, w.name, w.path
		HAVING count(j.id) FILTER (WHERE j.status IN ('queued', 'waiting', 'waiting_approval', 'in_progress')) > 0
		    OR count(DISTINCT r.id) FILTER (WHERE r.status IN ('queued', 'in_progress', 'awaiting_approval')) > 0
		ORDER BY count(j.id) FILTER (WHERE j.status IN ('queued', 'waiting', 'waiting_approval')) DESC,
		         p.slug, w.path`, orgID, proj)
	if err != nil {
		return QueueSummary{}, fmt.Errorf("queue by workflow: %w", err)
	}
	for wfRows.Next() {
		var row QueueWorkflowBreakdown
		if err := wfRows.Scan(&row.ProjectSlug, &row.WorkflowID, &row.WorkflowName,
			&row.WorkflowPath, &row.Queued, &row.Waiting, &row.WaitingApproval,
			&row.InProgress, &row.ActiveRuns, &row.OldestQueuedAt,
			&row.OldestAgeSeconds); err != nil {
			wfRows.Close()
			return QueueSummary{}, err
		}
		summary.ByWorkflow = append(summary.ByWorkflow, row)
	}
	wfRows.Close()
	if err := wfRows.Err(); err != nil {
		return QueueSummary{}, err
	}

	stRows, err := s.pool.Query(ctx, `
		SELECT 'job', j.status, count(*) `+queueJobFrom+`
		WHERE p.org_id = $1 AND ($2::uuid IS NULL OR p.id = $2)
		  AND j.status IN ('queued', 'waiting', 'waiting_approval', 'in_progress')
		GROUP BY j.status
		UNION ALL
		SELECT 'run', r.status, count(*)
		FROM workflow_runs r JOIN projects p ON p.id = r.project_id
		WHERE p.org_id = $1 AND ($2::uuid IS NULL OR p.id = $2)
		  AND r.status IN ('queued', 'in_progress', 'awaiting_approval')
		GROUP BY r.status
		ORDER BY 1, 2`, orgID, proj)
	if err != nil {
		return QueueSummary{}, fmt.Errorf("queue by status: %w", err)
	}
	for stRows.Next() {
		var row QueueStatusCount
		if err := stRows.Scan(&row.Kind, &row.Status, &row.Count); err != nil {
			stRows.Close()
			return QueueSummary{}, err
		}
		summary.ByStatus = append(summary.ByStatus, row)
	}
	stRows.Close()
	if err := stRows.Err(); err != nil {
		return QueueSummary{}, err
	}

	oldestRows, err := s.pool.Query(ctx, queueJobSelect+queueJobFrom+`
		WHERE p.org_id = $1 AND ($2::uuid IS NULL OR p.id = $2)
		  AND j.status IN ('queued', 'waiting', 'waiting_approval')
		ORDER BY j.queued_at ASC, j.id
		LIMIT 20`, orgID, proj)
	if err != nil {
		return QueueSummary{}, fmt.Errorf("queue oldest: %w", err)
	}
	oldest, err := scanQueueJobs(oldestRows, false)
	if err != nil {
		return QueueSummary{}, err
	}
	summary.Oldest = oldest

	waitingRows, err := s.pool.Query(ctx, queueJobSelect+queueJobFrom+`
		WHERE p.org_id = $1 AND ($2::uuid IS NULL OR p.id = $2)
		  AND j.status IN ('waiting', 'waiting_approval')
		ORDER BY j.queued_at ASC, j.id
		LIMIT 100`, orgID, proj)
	if err != nil {
		return QueueSummary{}, fmt.Errorf("queue waiting: %w", err)
	}
	waiting, err := scanQueueJobs(waitingRows, false)
	if err != nil {
		return QueueSummary{}, err
	}
	summary.Waiting = waiting

	stuckRows, err := s.pool.Query(ctx, queueJobSelect+`, CASE
			WHEN j.status = 'in_progress' THEN 'lease_expired'
			WHEN j.status = 'waiting' THEN 'waiting_long'
			ELSE 'queued_long'
		END`+queueJobFrom+`
		WHERE p.org_id = $1 AND ($2::uuid IS NULL OR p.id = $2)
		  AND (
			(j.status IN ('queued', 'waiting') AND j.queued_at < now() - interval '15 minutes')
			OR (j.status = 'in_progress' AND j.lease_expires_at IS NOT NULL AND j.lease_expires_at < now())
		  )
		ORDER BY j.queued_at ASC, j.id
		LIMIT 100`, orgID, proj)
	if err != nil {
		return QueueSummary{}, fmt.Errorf("queue stuck: %w", err)
	}
	stuck, err := scanQueueJobs(stuckRows, true)
	if err != nil {
		return QueueSummary{}, err
	}
	summary.Stuck = stuck
	reasons, err := s.QueueReasons(ctx, orgID)
	if err != nil {
		return QueueSummary{}, fmt.Errorf("queue reasons: %w", err)
	}
	for _, list := range []*[]QueueJobSummary{&summary.Oldest, &summary.Waiting, &summary.Stuck} {
		for i := range *list {
			if reason, ok := reasons[(*list)[i].ID]; ok {
				(*list)[i].QueueReason = reason
			} else if (*list)[i].Status == "waiting" {
				(*list)[i].QueueReason = "waiting for upstream job(s)"
			}
		}
	}
	if err := s.pool.QueryRow(ctx, `
		SELECT count(*),
		       count(*) FILTER (WHERE status = 'online'),
		       count(*) FILTER (WHERE status = 'offline'),
		       count(*) FILTER (WHERE draining),
		       count(*) FILTER (WHERE claims_paused <> ''),
		       COALESCE(sum(concurrency) FILTER (WHERE status = 'online' AND NOT draining), 0)
		FROM runners WHERE org_id = $1`, orgID).Scan(
		&summary.Runners.Total, &summary.Runners.Online, &summary.Runners.Offline,
		&summary.Runners.Draining, &summary.Runners.ClaimsPaused,
		&summary.Runners.OnlineSlots); err != nil {
		return QueueSummary{}, fmt.Errorf("queue runners: %w", err)
	}
	pausedRows, err := s.pool.Query(ctx, `
		SELECT id, name, status, draining, drain_reason, claims_paused, concurrency
		FROM runners
		WHERE org_id = $1 AND (claims_paused <> '' OR draining OR status <> 'online')
		ORDER BY claims_paused DESC, name`, orgID)
	if err != nil {
		return QueueSummary{}, fmt.Errorf("queue paused runners: %w", err)
	}
	for pausedRows.Next() {
		var r QueueRunnerState
		if err := pausedRows.Scan(&r.ID, &r.Name, &r.Status, &r.Draining, &r.DrainReason,
			&r.ClaimsPaused, &r.Concurrency); err != nil {
			pausedRows.Close()
			return QueueSummary{}, err
		}
		summary.Runners.Paused = append(summary.Runners.Paused, r)
	}
	pausedRows.Close()
	if err := pausedRows.Err(); err != nil {
		return QueueSummary{}, err
	}

	unmatchedRows, err := s.pool.Query(ctx, queueJobSelect+`, CASE
			WHEN (SELECT count(*) FROM runners rn
			      WHERE rn.org_id = p.org_id AND rn.status = 'online' AND NOT rn.draining
			        AND j.runs_on <@ (rn.labels || ARRAY['self-hosted', 'kern', rn.name])
			        AND (rn.executor <> 'host' OR r.trust_level NOT IN ('fork', 'pull_request'))
			        AND rn.claims_paused <> '') > 0
			THEN 'paused_claim_gate'
			ELSE 'no_online_runner'
		END,
		(SELECT count(*) FROM runners rn
		 WHERE rn.org_id = p.org_id AND rn.status = 'online' AND NOT rn.draining
		   AND j.runs_on <@ (rn.labels || ARRAY['self-hosted', 'kern', rn.name])
		   AND (rn.executor <> 'host' OR r.trust_level NOT IN ('fork', 'pull_request'))
		   AND rn.claims_paused <> ''),
		       (SELECT count(*) FROM runners rn
		         WHERE rn.org_id = p.org_id AND rn.status = 'online' AND NOT rn.draining
		           AND j.runs_on <@ (rn.labels || ARRAY['self-hosted', 'kern', rn.name])
		           AND rn.executor = 'host'
		           AND r.trust_level IN ('fork', 'pull_request'))`+queueJobFrom+`
		WHERE p.org_id = $1 AND ($2::uuid IS NULL OR p.id = $2)
		  AND j.status = 'queued'
		  AND r.status IN ('queued', 'in_progress')
		  AND NOT EXISTS (
			SELECT 1 FROM runners rn
			WHERE rn.org_id = p.org_id
			  AND rn.status = 'online' AND NOT rn.draining
			  AND j.runs_on <@ (rn.labels || ARRAY['self-hosted', 'kern', rn.name])
			  AND (rn.executor <> 'host' OR r.trust_level NOT IN ('fork', 'pull_request'))
			  AND rn.claims_paused = ''
		  )
		ORDER BY j.queued_at ASC, j.id
		LIMIT 100`, orgID, proj)
	if err != nil {
		return QueueSummary{}, fmt.Errorf("queue unmatched: %w", err)
	}
	for unmatchedRows.Next() {
		var q QueueJobSummary
		var reason string
		var hostBlocked int
		if err := unmatchedRows.Scan(&q.ID, &q.RunID, &q.RunNumber, &q.RunStatus,
			&q.ProjectSlug, &q.WorkflowName, &q.WorkflowPath, &q.JobKey, &q.Name,
			&q.Status, &q.Needs, &q.RunsOn, &q.Priority, &q.QueuedAt, &q.AgeSeconds,
			&q.LeaseExpiresAt, &reason, &q.PausedMatches, &hostBlocked); err != nil {
			unmatchedRows.Close()
			return QueueSummary{}, err
		}
		if r, ok := reasons[q.ID]; ok {
			q.QueueReason = r
		} else if reason == "paused_claim_gate" {
			q.QueueReason = "matching runner(s) paused by claim gate (disk/memory/overload)"
		} else if hostBlocked > 0 {
			q.QueueReason = "matching runners use host executor which cannot run untrusted pull_request/fork jobs (enable pr_trust or add a docker runner)"
		} else {
			q.QueueReason = "no online eligible runner matches runs-on labels (check draining/offline runners with `kern runners list`)"
		}
		q.StuckReason = reason
		summary.Unmatched = append(summary.Unmatched, q)
	}
	unmatchedRows.Close()
	if err := unmatchedRows.Err(); err != nil {
		return QueueSummary{}, err
	}
	summary.UnmatchedQueued = len(summary.Unmatched)
	return summary, nil
}

// CleanupOrphanedJobs cancels queued/waiting jobs in the org whose run is
// already terminal. DryRun reports the count without mutating.
func (s *Store) CleanupOrphanedJobs(ctx context.Context, orgID uuid.UUID, dryRun bool) (int64, error) {
	if dryRun {
		var n int64
		err := s.pool.QueryRow(ctx, `
			SELECT count(*)
			FROM jobs j
			JOIN workflow_runs r ON r.id = j.run_id
			JOIN projects p ON p.id = r.project_id
			WHERE p.org_id = $1
			  AND j.status IN ('queued', 'waiting', 'waiting_approval')
			  AND r.status IN ('completed', 'cancelled')`, orgID).Scan(&n)
		return n, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `
		UPDATE jobs j SET status = 'cancelled', conclusion = 'cancelled',
			completed_at = now(), error = 'run already finished'
		FROM workflow_runs r, projects p
		WHERE j.run_id = r.id AND p.id = r.project_id
		  AND p.org_id = $1
		  AND j.status IN ('queued', 'waiting', 'waiting_approval')
		  AND r.status IN ('completed', 'cancelled')
		RETURNING j.id`, orgID)
	if err != nil {
		return 0, err
	}
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE steps SET status = 'cancelled', conclusion = 'cancelled', completed_at = now()
		WHERE job_id = ANY($1) AND status <> 'completed'`, ids); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE deployments SET status = 'failure', completed_at = now()
		WHERE job_id = ANY($1) AND status IN ('queued', 'in_progress')`, ids); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return int64(len(ids)), nil
}

// TableStat is one table's physical size and bloat/activity snapshot.
type TableStat struct {
	Table           string     `json:"table"`
	TotalBytes      int64      `json:"total_bytes"`
	TableBytes      int64      `json:"table_bytes"`
	IndexBytes      int64      `json:"index_bytes"`
	LiveTuples      int64      `json:"live_tuples"`
	DeadTuples      int64      `json:"dead_tuples"`
	SeqScans        int64      `json:"seq_scans"`
	SeqTupRead      int64      `json:"seq_tup_read"`
	LastVacuum      *time.Time `json:"last_vacuum,omitempty"`
	LastAutovacuum  *time.Time `json:"last_autovacuum,omitempty"`
	LastAnalyze     *time.Time `json:"last_analyze,omitempty"`
	LastAutoanalyze *time.Time `json:"last_autoanalyze,omitempty"`
}

// StorageStats summarizes org-owned storage usage for diagnostics.
type StorageStats struct {
	ArtifactCount        int64 `json:"artifact_count"`
	ArtifactBytes        int64 `json:"artifact_bytes"`
	CacheCount           int64 `json:"cache_count"`
	CacheBytes           int64 `json:"cache_bytes"`
	StepLogCount         int64 `json:"step_log_count"`
	StepLogBytes         int64 `json:"step_log_bytes"`
	RunCount             int64 `json:"run_count"`
	JobCount             int64 `json:"job_count"`
	WorkflowVersionCount int64 `json:"workflow_version_count"`
	WebhookDeliveryCount int64 `json:"webhook_delivery_count"`
}

// SystemDiagnostics is the admin-only DB/table/storage diagnostic bundle.
type SystemDiagnostics struct {
	GeneratedAt   time.Time        `json:"generated_at"`
	DatabaseBytes int64            `json:"database_bytes"`
	Tables        []TableStat      `json:"tables"`
	OrgRowCounts  map[string]int64 `json:"org_row_counts"`
	Storage       StorageStats     `json:"storage"`
}

// SystemDiagnostics reports database size, allowlisted table sizes and bloat
// indicators, org-owned row counts, and storage usage. Table physical sizes
// are database infrastructure metadata; row counts and storage sums are
// strictly scoped to the caller's org.
func (s *Store) SystemDiagnostics(ctx context.Context, orgID uuid.UUID) (SystemDiagnostics, error) {
	out := SystemDiagnostics{
		GeneratedAt:  time.Now().UTC(),
		Tables:       []TableStat{},
		OrgRowCounts: map[string]int64{},
	}
	if err := s.pool.QueryRow(ctx, `SELECT pg_database_size(current_database())::bigint`).
		Scan(&out.DatabaseBytes); err != nil {
		return SystemDiagnostics{}, fmt.Errorf("database size: %w", err)
	}
	rows, err := s.pool.Query(ctx, `
		SELECT c.relname,
		       pg_total_relation_size(c.oid)::bigint,
		       pg_table_size(c.oid)::bigint,
		       pg_indexes_size(c.oid)::bigint,
		       COALESCE(st.n_live_tup, 0)::bigint,
		       COALESCE(st.n_dead_tup, 0)::bigint,
		       COALESCE(st.seq_scan, 0)::bigint,
		       COALESCE(st.seq_tup_read, 0)::bigint,
		       st.last_vacuum, st.last_autovacuum, st.last_analyze, st.last_autoanalyze
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_stat_user_tables st ON st.relid = c.oid
		WHERE c.relkind = 'r'
		  AND c.relname = ANY($1)
		  AND n.nspname = ANY(current_schemas(false))
		ORDER BY pg_total_relation_size(c.oid) DESC, c.relname`, MaintenanceNames())
	if err != nil {
		return SystemDiagnostics{}, fmt.Errorf("table stats: %w", err)
	}
	for rows.Next() {
		var st TableStat
		if err := rows.Scan(&st.Table, &st.TotalBytes, &st.TableBytes, &st.IndexBytes,
			&st.LiveTuples, &st.DeadTuples, &st.SeqScans, &st.SeqTupRead,
			&st.LastVacuum, &st.LastAutovacuum, &st.LastAnalyze, &st.LastAutoanalyze); err != nil {
			rows.Close()
			return SystemDiagnostics{}, err
		}
		out.Tables = append(out.Tables, st)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return SystemDiagnostics{}, err
	}

	var projects, workflows, versions, runs, jobs, steps, artifacts, cacheEntries,
		testResults, releases, deployments, environments, secrets, vars, invites,
		auditEvents, webhooks, notifications, previews, runners int64
	if err := s.pool.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM projects WHERE org_id = $1),
			(SELECT count(*) FROM workflows w JOIN projects p ON p.id = w.project_id WHERE p.org_id = $1),
			(SELECT count(*) FROM workflow_versions v JOIN workflows w ON w.id = v.workflow_id
			  JOIN projects p ON p.id = w.project_id WHERE p.org_id = $1),
			(SELECT count(*) FROM workflow_runs r JOIN projects p ON p.id = r.project_id WHERE p.org_id = $1),
			(SELECT count(*) FROM jobs j JOIN workflow_runs r ON r.id = j.run_id
			  JOIN projects p ON p.id = r.project_id WHERE p.org_id = $1),
			(SELECT count(*) FROM steps st JOIN jobs j ON j.id = st.job_id
			  JOIN workflow_runs r ON r.id = j.run_id JOIN projects p ON p.id = r.project_id
			  WHERE p.org_id = $1),
			(SELECT count(*) FROM artifacts a JOIN workflow_runs r ON r.id = a.run_id
			  JOIN projects p ON p.id = r.project_id WHERE p.org_id = $1),
			(SELECT count(*) FROM cache_entries c JOIN projects p ON p.id = c.project_id WHERE p.org_id = $1),
			(SELECT count(*) FROM test_results t JOIN projects p ON p.id = t.project_id WHERE p.org_id = $1),
			(SELECT count(*) FROM releases x JOIN projects p ON p.id = x.project_id WHERE p.org_id = $1),
			(SELECT count(*) FROM deployments d JOIN projects p ON p.id = d.project_id WHERE p.org_id = $1),
			(SELECT count(*) FROM environments e JOIN projects p ON p.id = e.project_id WHERE p.org_id = $1),
			(SELECT count(*) FROM secrets WHERE org_id = $1),
			(SELECT count(*) FROM project_vars v JOIN projects p ON p.id = v.project_id WHERE p.org_id = $1),
			(SELECT count(*) FROM access_invites WHERE org_id = $1),
			(SELECT count(*) FROM audit_events WHERE org_id = $1),
			(SELECT count(*) FROM webhook_deliveries WHERE org_id = $1),
			(SELECT count(*) FROM notify_deliveries WHERE org_id = $1),
			(SELECT count(*) FROM previews WHERE org_id = $1),
			(SELECT count(*) FROM runners WHERE org_id = $1)`, orgID).Scan(
		&projects, &workflows, &versions, &runs, &jobs, &steps, &artifacts,
		&cacheEntries, &testResults, &releases, &deployments, &environments,
		&secrets, &vars, &invites, &auditEvents, &webhooks, &notifications,
		&previews, &runners); err != nil {
		return SystemDiagnostics{}, fmt.Errorf("org row counts: %w", err)
	}
	out.OrgRowCounts = map[string]int64{
		"projects": projects, "workflows": workflows, "workflow_versions": versions,
		"workflow_runs": runs, "jobs": jobs, "steps": steps, "artifacts": artifacts,
		"cache_entries": cacheEntries, "test_results": testResults, "releases": releases,
		"deployments": deployments, "environments": environments, "secrets": secrets,
		"project_vars": vars, "access_invites": invites, "audit_events": auditEvents,
		"webhook_deliveries": webhooks, "notify_deliveries": notifications,
		"previews": previews, "runners": runners,
	}
	out.Storage.ArtifactCount, out.Storage.CacheCount = artifacts, cacheEntries
	out.Storage.RunCount, out.Storage.JobCount = runs, jobs
	out.Storage.WorkflowVersionCount, out.Storage.WebhookDeliveryCount = versions, webhooks
	if err := s.pool.QueryRow(ctx, `
		SELECT
			COALESCE((SELECT sum(a.size_bytes) FROM artifacts a
			  JOIN workflow_runs r ON r.id = a.run_id
			  JOIN projects p ON p.id = r.project_id WHERE p.org_id = $1), 0),
			COALESCE((SELECT sum(c.size_bytes) FROM cache_entries c
			  JOIN projects p ON p.id = c.project_id WHERE p.org_id = $1), 0),
			(SELECT count(*) FROM steps st JOIN jobs j ON j.id = st.job_id
			  JOIN workflow_runs r ON r.id = j.run_id JOIN projects p ON p.id = r.project_id
			  WHERE p.org_id = $1 AND st.log_ref <> ''),
			COALESCE((SELECT sum(st.log_bytes) FROM steps st
			  JOIN jobs j ON j.id = st.job_id
			  JOIN workflow_runs r ON r.id = j.run_id
			  JOIN projects p ON p.id = r.project_id WHERE p.org_id = $1), 0)`, orgID).Scan(
		&out.Storage.ArtifactBytes, &out.Storage.CacheBytes,
		&out.Storage.StepLogCount, &out.Storage.StepLogBytes); err != nil {
		return SystemDiagnostics{}, fmt.Errorf("storage stats: %w", err)
	}
	return out, nil
}
