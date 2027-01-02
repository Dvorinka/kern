package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/dvorinka/kern/internal/telemetry"
)

// JobSeed is a compiled job ready to be persisted.
type JobSeed struct {
	Key             string
	JobKey          string
	Name            string
	Needs           []string
	RunsOn          []string
	Image           string
	Matrix          map[string]any
	Env             map[string]string
	IfCondition     string
	TimeoutSeconds  int
	ContinueOnError bool
	FailFast        bool
	Priority        int
	OutputsSpec     map[string]string
	Inputs          map[string]string
	Services        []ServiceSeed
	Environment     string
	EnvironmentURL  string
	// Permissions is the job's GitHub Actions permissions ceiling (jsonb on
	// the jobs row); the claim path uses it to scope GITHUB_TOKEN.
	Permissions map[string]string
	// SplitN and SplitAuto are consumed before insert. They are not columns.
	SplitN    int
	SplitAuto bool
	// NeedsDocker marks jobs whose steps invoke the docker CLI or docker/*
	// actions; the claim query prefers kern-docker-capable runners for them.
	NeedsDocker bool
	// SecretsMap is the reusable-caller secrets spec: nil delivers the full
	// eligible set, an empty non-nil map delivers none, otherwise
	// called-name -> caller expression resolved at secrets-fetch time.
	SecretsMap map[string]string
	// DynamicMatrixExpr / DynamicMatrixSpec carry a deferred strategy.matrix
	// template on the single placeholder job row (see migrations/0052).
	DynamicMatrixExpr string
	DynamicMatrixSpec json.RawMessage
	// MaxParallel caps in-progress matrix siblings sharing MatrixGroup inside
	// the run (0 = unlimited). ConcurrencyGroup / CancelInProgress are the
	// resolved job-level concurrency values; ConcurrencyGroupExpr /
	// CancelInProgressExpr keep the raw templates for enqueue-time resolution.
	MaxParallel          int
	MatrixGroup          string
	ConcurrencyGroup     string
	CancelInProgress     bool
	ConcurrencyGroupExpr string
	CancelInProgressExpr string
	Boundary             bool
	EstCPUMilli          int
	EstMemBytes          int64
	ResourceClass        string
	CriticalPathSeconds  float64
	Steps                []StepSeed
}

// ServiceSeed is a service container spec persisted with the job.
type ServiceSeed struct {
	Name        string              `json:"name"`
	Image       string              `json:"image"`
	Env         map[string]string   `json:"env,omitempty"`
	Options     []string            `json:"options,omitempty"`
	Ports       []string            `json:"ports,omitempty"`
	Credentials *ServiceCredentials `json:"credentials,omitempty"`
}

// ServiceCredentials carries private-registry auth for a service container pull.
type ServiceCredentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type StepSeed struct {
	Key  string
	Name string
	Spec any
}

type CreateRunParams struct {
	ProjectID         uuid.UUID
	WorkflowID        uuid.UUID
	WorkflowVersionID uuid.UUID
	Event             string
	Ref               string
	SHA               string
	CommitMessage     string
	Actor             string
	TrustLevel        string
	Source            map[string]any
	ConcurrencyGroup  string
	CancelInProgress  bool
	// Inputs carries workflow_dispatch inputs. They merge over each job's
	// plan inputs at seed time (not persisted on the run row — the merged
	// result lives on jobs.inputs).
	Inputs map[string]any
	// HoldForApproval parks the run in awaiting_approval: jobs stay 'waiting'
	// and nothing is promoted until ApproveRunHold releases it.
	HoldForApproval bool
	// EachRunner fans every job seed into one pinned copy per online runner
	// whose labels cover its runs-on — prime/cache-warming runs. RunnerNames,
	// when set, limits the fan-out to those runner names (auto-prime fired by
	// a fresh registration pins just the new runner).
	EachRunner  bool
	RunnerNames []string
	// SplitN / SplitAuto let a manual dispatch override job sharding without
	// editing the workflow YAML: SplitN fans each unsplit job into N shards,
	// SplitAuto sizes from live fleet slots.
	SplitN    int
	SplitAuto bool
	// DispatchTokenID records the API token that started the run so the
	// claim query can enforce the token's max_concurrent_jobs. Zero when
	// the run came from a session, webhook or cron.
	DispatchTokenID uuid.UUID
	// MaxRunsPerHour, when > 0, rejects the insert while the project's org
	// already created that many runs in the last hour (KERN_ORG_MAX_RUNS_PER_HOUR).
	MaxRunsPerHour int
	// Traceparent is the W3C trace context of the request/event that started
	// the run. Empty falls back to the active span in the caller's context.
	Traceparent string
}

// releaseClassRun reports whether a run is release-class: a tag push or a
// release webhook event. Reruns inherit the original event/ref, so a
// retried release stays boosted.
func releaseClassRun(event, ref string) bool {
	return event == "release" || (event == "push" && strings.HasPrefix(ref, "refs/tags/"))
}

// CreateRun persists a run and its compiled jobs atomically. Run numbers are allocated
// per workflow; a unique violation (SQLSTATE 23505 on concurrent insert) is retried.
func (s *Store) CreateRun(ctx context.Context, p CreateRunParams, jobs []JobSeed) (Run, error) {
	var lastErr error
	for attempt := 0; attempt < 5; attempt++ {
		run, err := s.createRunOnce(ctx, p, jobs)
		if err == nil {
			return run, nil
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
			return Run{}, fmt.Errorf("create run: %w", err)
		}
		lastErr = err
	}
	return Run{}, fmt.Errorf("create run: %w", lastErr)
}

func (s *Store) createRunOnce(ctx context.Context, p CreateRunParams, jobs []JobSeed) (Run, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Run{}, err
	}
	defer tx.Rollback(ctx)

	source, err := json.Marshal(p.Source)
	if err != nil {
		return Run{}, err
	}
	if p.TrustLevel == "" {
		p.TrustLevel = "trusted"
	}
	if p.Traceparent == "" {
		p.Traceparent = telemetry.TraceparentFromContext(ctx)
	}
	if p.MaxRunsPerHour > 0 {
		var orgID uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT org_id FROM projects WHERE id = $1`, p.ProjectID).Scan(&orgID); err != nil {
			return Run{}, err
		}
		// Serialize org-wide run creation so concurrent triggers cannot both
		// pass the hourly check and overshoot KERN_ORG_MAX_RUNS_PER_HOUR.
		if _, err := tx.Exec(ctx, `SELECT id FROM orgs WHERE id = $1 FOR UPDATE`, orgID); err != nil {
			return Run{}, err
		}
		var n int
		if err := tx.QueryRow(ctx, `
			SELECT count(*)
			FROM workflow_runs r JOIN projects p ON p.id = r.project_id
			WHERE p.org_id = $1 AND r.created_at > now() - interval '1 hour'`, orgID).Scan(&n); err != nil {
			return Run{}, err
		}
		if n >= p.MaxRunsPerHour {
			return Run{}, ErrOrgRunQuota
		}
	}

	var id uuid.UUID
	status := "queued"
	if p.HoldForApproval {
		status = "awaiting_approval"
	}
	// Release-class runs outrank routine CI: a rare, atomic tag/release run
	// never waits FIFO behind lint lanes — including other projects' lanes
	// on a shared fleet. An explicit workflow priority: always wins over
	// the boost, and reruns stay boosted since they keep the original
	// event/ref. (#334)
	boost := 0
	if releaseClassRun(p.Event, p.Ref) {
		boost = 10
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO workflow_runs
			(project_id, workflow_id, workflow_version_id, run_number, event, ref, sha,
			 commit_message, actor, trust_level, source, concurrency_group, cancel_in_progress, status,
			 dispatch_token_id, traceparent)
		VALUES ($1, $2, $3,
		        (SELECT COALESCE(MAX(run_number), 0) + 1 FROM workflow_runs WHERE workflow_id = $2),
		        $4, $5, $6, $7, $8, $9, $10, $11, $12, $13,
		        NULLIF($14, '00000000-0000-0000-0000-000000000000'::uuid), $15)
		RETURNING id`,
		p.ProjectID, p.WorkflowID, p.WorkflowVersionID, p.Event, p.Ref, p.SHA,
		p.CommitMessage, p.Actor, p.TrustLevel, source, p.ConcurrencyGroup, p.CancelInProgress,
		status, p.DispatchTokenID, p.Traceparent).Scan(&id)
	if err != nil {
		return Run{}, err
	}

	// Longest-pole ordering (#372): estimate each job from the workflow's
	// step medians so the claim query can run slow lanes first within an
	// equal priority band. A read error just leaves estimates at zero —
	// ordering falls back to pure FIFO, as before.
	medians, _ := s.StepMedians(ctx, p.WorkflowID)

	for _, j := range jobs {
		if _, err := insertJobSeedTx(ctx, tx, id, j, boost, medians); err != nil {
			return Run{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Run{}, err
	}
	return s.Run(ctx, id)
}

// insertJobSeedTx persists one job and its compiled steps inside tx.
func insertJobSeedTx(ctx context.Context, tx pgx.Tx, runID uuid.UUID, j JobSeed, boost int, medians map[string]map[string]float64) (uuid.UUID, error) {
	matrix, err := json.Marshal(j.Matrix)
	if err != nil {
		return uuid.Nil, err
	}
	env, err := json.Marshal(j.Env)
	if err != nil {
		return uuid.Nil, err
	}
	outputsSpec, err := json.Marshal(j.OutputsSpec)
	if err != nil {
		return uuid.Nil, err
	}
	inputs, err := json.Marshal(j.Inputs)
	if err != nil {
		return uuid.Nil, err
	}
	services, err := json.Marshal(j.Services)
	if err != nil {
		return uuid.Nil, err
	}
	permissions, err := json.Marshal(j.Permissions)
	if err != nil {
		return uuid.Nil, err
	}
	secretsMap, err := json.Marshal(j.SecretsMap)
	if err != nil {
		return uuid.Nil, err
	}
	dynSpec := j.DynamicMatrixSpec
	if len(dynSpec) == 0 {
		dynSpec = json.RawMessage("{}")
	}
	if j.TimeoutSeconds <= 0 {
		j.TimeoutSeconds = 3600
	}
	if j.Priority == 0 {
		j.Priority = boost
	}
	if j.MatrixGroup == "" {
		j.MatrixGroup = j.JobKey
	}
	var est float64
	for _, st := range j.Steps {
		est += medians[j.JobKey][st.Name]
	}
	var jobID uuid.UUID
	err = tx.QueryRow(ctx, `
		INSERT INTO jobs
			(run_id, job_key, key, name, status, needs, runs_on, image, matrix, env,
			 if_condition, timeout_seconds, continue_on_error, fail_fast, priority, outputs_spec,
			 environment, environment_url, inputs, services, permissions, needs_docker, secrets_map,
			 est_seconds, dynamic_matrix_expr, dynamic_matrix_spec,
			 max_parallel, matrix_group, concurrency_group, cancel_in_progress,
			 concurrency_group_expr, concurrency_cancel_expr, boundary,
			 est_cpu_milli, est_mem_bytes, resource_class, critical_path_seconds)
		VALUES ($1, $2, $3, $4, 'waiting', $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29, $30, $31, $32, $33, $34, $35, $36)
		RETURNING id`,
		runID, j.JobKey, j.Key, j.Name, j.Needs, j.RunsOn, j.Image, matrix, env,
		j.IfCondition, j.TimeoutSeconds, j.ContinueOnError, j.FailFast, j.Priority, outputsSpec,
		j.Environment, j.EnvironmentURL, inputs, services, permissions, j.NeedsDocker, secretsMap,
		est, j.DynamicMatrixExpr, dynSpec,
		j.MaxParallel, j.MatrixGroup, j.ConcurrencyGroup, j.CancelInProgress,
		j.ConcurrencyGroupExpr, j.CancelInProgressExpr, j.Boundary,
		j.EstCPUMilli, j.EstMemBytes, j.ResourceClass, j.CriticalPathSeconds).Scan(&jobID)
	if err != nil {
		return uuid.Nil, fmt.Errorf("insert job %s: %w", j.Key, err)
	}
	for i, st := range j.Steps {
		spec, err := json.Marshal(st.Spec)
		if err != nil {
			return uuid.Nil, err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO steps (job_id, number, key, name, spec) VALUES ($1, $2, $3, $4, $5)`,
			jobID, i+1, st.Key, st.Name, spec); err != nil {
			return uuid.Nil, fmt.Errorf("insert step %s: %w", st.Key, err)
		}
	}
	return jobID, nil
}

const runSelectCols = `
	r.id, r.project_id, r.workflow_id, r.workflow_version_id, r.run_number, r.event,
	r.ref, r.sha, r.commit_message, r.actor, r.status, r.conclusion, r.trust_level,
	r.source, r.concurrency_group, r.started_at, r.completed_at, r.created_at, r.cleared_at,
	w.name, w.path, p.slug, p.name, p.org_id,
	COALESCE((SELECT j.classification FROM jobs j
	 WHERE j.run_id = r.id AND j.classification <> ''
	 ORDER BY j.queued_at, j.key LIMIT 1), '')`

const runSelect = `
	SELECT ` + runSelectCols + `
	FROM workflow_runs r
	JOIN workflows w ON w.id = r.workflow_id
	JOIN projects p ON p.id = r.project_id`

func scanRun(row pgx.Row) (Run, error) {
	var r Run
	err := row.Scan(&r.ID, &r.ProjectID, &r.WorkflowID, &r.WorkflowVersionID, &r.RunNumber,
		&r.Event, &r.Ref, &r.SHA, &r.CommitMessage, &r.Actor, &r.Status, &r.Conclusion,
		&r.TrustLevel, &r.Source, &r.ConcurrencyGroup, &r.StartedAt, &r.CompletedAt, &r.CreatedAt,
		&r.ClearedAt, &r.WorkflowName, &r.WorkflowPath, &r.ProjectSlug, &r.ProjectName,
		&r.OrgID, &r.Classification)
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, ErrNotFound
	}
	return r, err
}

func (s *Store) Run(ctx context.Context, id uuid.UUID) (Run, error) {
	return scanRun(s.pool.QueryRow(ctx, runSelect+` WHERE r.id = $1`, id))
}

// RunPrefix resolves an unambiguous run-id prefix — the short ids the CLI
// and UI print. Returns up to 8 candidates newest-first so callers can
// detect ambiguity; callers must treat len != 1 as unresolved. orgID
// scopes the candidates to one tenant; uuid.Nil resolves across orgs (the
// unauthenticated public-run route relies on that).
func (s *Store) RunPrefix(ctx context.Context, orgID uuid.UUID, prefix string) ([]Run, error) {
	clean := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(prefix)), "-", "")
	rows, err := s.pool.Query(ctx, runSelect+`
		WHERE replace(r.id::text, '-', '') LIKE $1 || '%'
		  AND ($2::uuid IS NULL OR p.org_id = $2)
		ORDER BY r.created_at DESC LIMIT 8`, clean, nullableUUID(orgID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Run{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RunsForSHA returns the newest run per workflow for a repo commit — the
// set a check-suite rerequest asks to run again. repo is the
// source.repo_full_name the run recorded at trigger time.
func (s *Store) RunsForSHA(ctx context.Context, repo, sha string) ([]Run, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT ON (r.workflow_id) `+runSelectCols+`
		FROM workflow_runs r
		JOIN workflows w ON w.id = r.workflow_id
		JOIN projects p ON p.id = r.project_id
		WHERE r.sha = $1 AND r.source->>'repo_full_name' = $2
		ORDER BY r.workflow_id, r.created_at DESC`, sha, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Run{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ActiveRunsForMergeGroup lists active runs in repo whose head sha or ref
// matches a destroyed merge group. repo is source.repo_full_name.
func (s *Store) ActiveRunsForMergeGroup(ctx context.Context, repo, sha, ref string) ([]Run, error) {
	rows, err := s.pool.Query(ctx, runSelect+`
		WHERE r.status IN ('awaiting_approval', 'queued', 'in_progress')
		  AND r.source->>'repo_full_name' = $1
		  AND (($2 <> '' AND r.sha = $2) OR ($3 <> '' AND r.ref = $3))
		ORDER BY r.created_at`, repo, sha, ref)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Run{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type RunFilter struct {
	ProjectID *uuid.UUID
	// OrgID scopes the list to one tenant; uuid.Nil lists across orgs
	// (internal callers only — user-facing paths always set it).
	OrgID uuid.UUID
	// Status accepts a comma-separated list (e.g. "queued,in_progress").
	Status         string
	Conclusion     string
	IncludeCleared bool
	// Ref matches the run ref exactly or as refs/heads/<ref>, and matches
	// source.head_ref for PR runs — `--branch main` matches push runs on main
	// and PRs with head branch main; `--ref refs/pull/3/head` matches exactly.
	Ref string
	// PR matches source.pr_number (webhook and manual PR dispatches).
	PR string
	// Workflow matches the workflow name or path (.github/workflows/ci.yml).
	Workflow string
	// Classification matches runs whose first classified job carries this
	// failure class (disk_full, oom, network, hang, ...).
	Classification string
	// Since/Until bound created_at — the chart's day drill-down.
	Since, Until time.Time
	Limit        int
	Offset       int
}

func (s *Store) Runs(ctx context.Context, f RunFilter) ([]Run, int, error) {
	limit, offset := page(f.Limit, f.Offset)
	ref := strings.TrimPrefix(f.Ref, "refs/heads/")
	var statuses []string
	for _, st := range strings.Split(f.Status, ",") {
		if st = strings.TrimSpace(st); st != "" {
			statuses = append(statuses, st)
		}
	}
	rows, err := s.pool.Query(ctx, runSelect+`
		WHERE ($1::uuid IS NULL OR r.project_id = $1)
		  AND ($2::text[] IS NULL OR r.status = ANY($2) OR r.conclusion = ANY($2))
		  AND ($3 = '' OR r.conclusion = $3)
		  AND ($4::bool OR r.cleared_at IS NULL)
		  AND ($7 = '' OR r.ref = $7 OR r.ref = 'refs/heads/' || $7 OR r.source->>'head_ref' = $7)
		  AND ($8 = '' OR r.source->>'pr_number' = $8)
		  AND ($9 = '' OR w.name = $9 OR w.path = $9 OR w.path LIKE '%/' || $9)
		  AND ($10::timestamptz IS NULL OR r.created_at >= $10)
		  AND ($11::timestamptz IS NULL OR r.created_at < $11)
		  AND ($12 = '' OR EXISTS (
		    SELECT 1 FROM jobs jc WHERE jc.run_id = r.id AND jc.classification = $12))
		  AND ($13::uuid IS NULL OR p.org_id = $13)
		ORDER BY r.created_at DESC
		LIMIT $5 OFFSET $6`, f.ProjectID, statuses, f.Conclusion, f.IncludeCleared, limit, offset,
		ref, f.PR, f.Workflow, nilTime(f.Since), nilTime(f.Until), f.Classification,
		nullableUUID(f.OrgID))
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Run{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, r)
	}
	var total int
	if err := s.pool.QueryRow(ctx, `
		SELECT count(*) FROM workflow_runs r
		JOIN workflows w ON w.id = r.workflow_id
		WHERE ($1::uuid IS NULL OR r.project_id = $1)
		  AND ($2::text[] IS NULL OR r.status = ANY($2) OR r.conclusion = ANY($2))
		  AND ($3 = '' OR r.conclusion = $3)
		  AND ($4::bool OR r.cleared_at IS NULL)
		  AND ($5 = '' OR r.ref = $5 OR r.ref = 'refs/heads/' || $5 OR r.source->>'head_ref' = $5)
		  AND ($6 = '' OR r.source->>'pr_number' = $6)
		  AND ($7 = '' OR w.name = $7 OR w.path = $7 OR w.path LIKE '%/' || $7)
		  AND ($8::timestamptz IS NULL OR r.created_at >= $8)
		  AND ($9::timestamptz IS NULL OR r.created_at < $9)
		  AND ($10 = '' OR EXISTS (
		    SELECT 1 FROM jobs jc WHERE jc.run_id = r.id AND jc.classification = $10))
		  AND ($11::uuid IS NULL OR EXISTS (
		    SELECT 1 FROM projects po WHERE po.id = r.project_id AND po.org_id = $11))`,
		f.ProjectID, statuses, f.Conclusion, f.IncludeCleared,
		ref, f.PR, f.Workflow, nilTime(f.Since), nilTime(f.Until), f.Classification, nullableUUID(f.OrgID)).Scan(&total); err != nil {
		return nil, 0, err
	}
	return out, total, rows.Err()
}

// nilTime returns nil for the zero time so optional filters stay
// parameterizable — postgres compares $N::timestamptz IS NULL first.
func nilTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// RunCounts returns per-tab totals for the runs list, ignoring status and
// conclusion filters but honouring project scope and the cleared flag.
// success/completed/median_seconds let the UI compute health stats over the
// whole history instead of the page it happened to load.
func (s *Store) RunCounts(ctx context.Context, orgID uuid.UUID, projectID *uuid.UUID, includeCleared bool) (map[string]int, error) {
	var all, running, failed, cancelled, completed, success, median int
	err := s.pool.QueryRow(ctx, `
		SELECT count(*),
		       count(*) FILTER (WHERE r.status IN ('awaiting_approval', 'queued', 'in_progress')),
		       count(*) FILTER (WHERE r.conclusion = 'failure'),
		       count(*) FILTER (WHERE r.status = 'cancelled' OR r.conclusion = 'cancelled'),
		       count(*) FILTER (WHERE r.status = 'completed'),
		       count(*) FILTER (WHERE r.conclusion = 'success'),
		       COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM r.completed_at - r.started_at))
		                FILTER (WHERE r.status = 'completed' AND r.started_at IS NOT NULL AND r.completed_at IS NOT NULL), 0)::int
		FROM workflow_runs r
		JOIN projects p ON p.id = r.project_id
		WHERE p.org_id = $1
		  AND ($2::uuid IS NULL OR r.project_id = $2)
		  AND ($3::bool OR r.cleared_at IS NULL)`,
		orgID, projectID, includeCleared).Scan(&all, &running, &failed, &cancelled, &completed, &success, &median)
	if err != nil {
		return nil, err
	}
	return map[string]int{"all": all, "running": running, "failed": failed, "cancelled": cancelled,
		"completed": completed, "success": success, "median_seconds": median}, nil
}

// ClearRun marks a single cancelled run cleared. Returns false when the run
// is not a clearable cancelled run.
func (s *Store) ClearRun(ctx context.Context, runID uuid.UUID) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE workflow_runs SET cleared_at = now()
		WHERE id = $1 AND status = 'cancelled' AND cleared_at IS NULL`, runID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// ClearCancelledRuns clears every cancelled run in the org (optionally scoped
// to one project) and returns how many were cleared.
func (s *Store) ClearCancelledRuns(ctx context.Context, orgID uuid.UUID, projectID *uuid.UUID) (int64, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE workflow_runs r SET cleared_at = now()
		FROM projects p
		WHERE p.id = r.project_id AND p.org_id = $1
		  AND r.status = 'cancelled' AND r.cleared_at IS NULL
		  AND ($2::uuid IS NULL OR r.project_id = $2)`, orgID, projectID)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (s *Store) JobsForRun(ctx context.Context, runID uuid.UUID) ([]Job, error) {
	return s.jobsForRun(ctx, runID, true)
}

// JobsForRunNoSteps is JobsForRun without the per-job step queries. Scheduler
// paths (AdvanceRun, claim payload needs-context) read only job state, and
// Tick calls them once per active run — the steps join was pure overhead.
func (s *Store) JobsForRunNoSteps(ctx context.Context, runID uuid.UUID) ([]Job, error) {
	return s.jobsForRun(ctx, runID, false)
}

// RunProjects maps run ids to their project ids — grant checks on batch
// run-scoped routes use it to verify every id in one query.
func (s *Store) RunProjects(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]uuid.UUID, error) {
	out := map[uuid.UUID]uuid.UUID{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT id, project_id FROM workflow_runs WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, pid uuid.UUID
		if err := rows.Scan(&id, &pid); err != nil {
			return nil, err
		}
		out[id] = pid
	}
	return out, rows.Err()
}

// JobsForRunsInOrg loads jobs for many runs in one query, scoped to one org.
func (s *Store) JobsForRunsInOrg(ctx context.Context, orgID uuid.UUID, runIDs []uuid.UUID) ([]Job, error) {
	if len(runIDs) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT j.id, j.run_id, j.job_key, j.key, j.name, j.status, j.conclusion, j.needs, j.runs_on, j.image, j.matrix, j.env,
		       j.if_condition, j.timeout_seconds, j.continue_on_error, j.fail_fast, j.priority, j.attempt, j.runner_id,
		       j.queued_at, j.started_at, j.completed_at, j.lease_expires_at, j.error, j.outputs, j.outputs_spec,
		       j.environment, j.environment_url, j.inputs, j.services, j.permissions, j.metrics, j.classification,
		       j.runner_name, j.runner_version, j.config_warnings,
		       j.dynamic_matrix_expr, j.dynamic_matrix_spec,
		       j.max_parallel, j.matrix_group, j.concurrency_group, j.cancel_in_progress,
		       j.concurrency_group_expr, j.concurrency_cancel_expr, j.boundary, j.mem_boost_factor
		FROM jobs j
		JOIN workflow_runs r ON r.id = j.run_id
		JOIN projects p ON p.id = r.project_id
		WHERE j.run_id = ANY($1) AND p.org_id = $2
		ORDER BY j.run_id, j.queued_at, j.key`, runIDs, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// JobsForRuns loads jobs for many runs in one query — the web list views
// fetch per-run job state for every visible row.
func (s *Store) JobsForRuns(ctx context.Context, runIDs []uuid.UUID) ([]Job, error) {
	if len(runIDs) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, run_id, job_key, key, name, status, conclusion, needs, runs_on, image, matrix, env,
		       if_condition, timeout_seconds, continue_on_error, fail_fast, priority, attempt, runner_id,
		       queued_at, started_at, completed_at, lease_expires_at, error, outputs, outputs_spec,
		       environment, environment_url, inputs, services, permissions, metrics, classification,
		       runner_name, runner_version, config_warnings,
		       dynamic_matrix_expr, dynamic_matrix_spec,
		       max_parallel, matrix_group, concurrency_group, cancel_in_progress,
		       concurrency_group_expr, concurrency_cancel_expr, boundary, mem_boost_factor
		FROM jobs WHERE run_id = ANY($1) ORDER BY run_id, queued_at, key`, runIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (s *Store) jobsForRun(ctx context.Context, runID uuid.UUID, withSteps bool) ([]Job, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, run_id, job_key, key, name, status, conclusion, needs, runs_on, image, matrix, env,
		       if_condition, timeout_seconds, continue_on_error, fail_fast, priority, attempt, runner_id,
		       queued_at, started_at, completed_at, lease_expires_at, error, outputs, outputs_spec,
		       environment, environment_url, inputs, services, permissions, metrics, classification,
		       runner_name, runner_version, config_warnings,
		       dynamic_matrix_expr, dynamic_matrix_spec,
		       max_parallel, matrix_group, concurrency_group, cancel_in_progress,
		       concurrency_group_expr, concurrency_cancel_expr, boundary, mem_boost_factor
		FROM jobs WHERE run_id = $1 ORDER BY queued_at, key`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !withSteps {
		return out, nil
	}
	ids := make([]uuid.UUID, len(out))
	for i := range out {
		ids[i] = out[i].ID
	}
	steps, err := s.StepsForJobs(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Steps = steps[out[i].ID]
	}
	return out, nil
}

func (s *Store) StepsForJob(ctx context.Context, jobID uuid.UUID) ([]Step, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, job_id, number, key, name, status, conclusion, exit_code, started_at,
		       completed_at, spec, log_ref, log_bytes, diagnosis, annotations, summary_ref
		FROM steps WHERE job_id = $1 ORDER BY number`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Step{}
	for rows.Next() {
		var st Step
		if err := rows.Scan(&st.ID, &st.JobID, &st.Number, &st.Key, &st.Name, &st.Status,
			&st.Conclusion, &st.ExitCode, &st.StartedAt, &st.CompletedAt, &st.Spec, &st.LogRef,
			&st.LogBytes, &st.Diagnosis, &st.Annotations, &st.SummaryRef); err != nil {
			return nil, err
		}
		st.HasSummary = st.SummaryRef != ""
		out = append(out, st)
	}
	return out, rows.Err()
}

// StepsForJobs loads steps for many jobs in one query — the JobsForRun and
// MCP get_run callers fan out per job otherwise (#374).
func (s *Store) StepsForJobs(ctx context.Context, jobIDs []uuid.UUID) (map[uuid.UUID][]Step, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, job_id, number, key, name, status, conclusion, exit_code, started_at,
		       completed_at, spec, log_ref, log_bytes, diagnosis, annotations, summary_ref
		FROM steps WHERE job_id = ANY($1) ORDER BY job_id, number`, jobIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[uuid.UUID][]Step, len(jobIDs))
	for rows.Next() {
		var st Step
		if err := rows.Scan(&st.ID, &st.JobID, &st.Number, &st.Key, &st.Name, &st.Status,
			&st.Conclusion, &st.ExitCode, &st.StartedAt, &st.CompletedAt, &st.Spec, &st.LogRef,
			&st.LogBytes, &st.Diagnosis, &st.Annotations, &st.SummaryRef); err != nil {
			return nil, err
		}
		st.HasSummary = st.SummaryRef != ""
		out[st.JobID] = append(out[st.JobID], st)
	}
	return out, rows.Err()
}

func scanJob(row pgx.Row) (Job, error) {
	var j Job
	err := row.Scan(&j.ID, &j.RunID, &j.JobKey, &j.Key, &j.Name, &j.Status, &j.Conclusion, &j.Needs,
		&j.RunsOn, &j.Image, &j.Matrix, &j.Env, &j.IfCondition, &j.TimeoutSeconds,
		&j.ContinueOnError, &j.FailFast, &j.Priority, &j.Attempt, &j.RunnerID, &j.QueuedAt,
		&j.StartedAt, &j.CompletedAt, &j.LeaseExpiresAt, &j.Error, &j.Outputs, &j.OutputsSpec,
		&j.Environment, &j.EnvironmentURL, &j.Inputs, &j.Services, &j.Permissions, &j.Metrics,
		&j.Classification, &j.RunnerName, &j.RunnerVersion, &j.ConfigWarnings,
		&j.DynamicMatrixExpr, &j.DynamicMatrixSpec,
		&j.MaxParallel, &j.MatrixGroup, &j.ConcurrencyGroup, &j.CancelInProgress,
		&j.ConcurrencyGroupExpr, &j.ConcurrencyCancelExpr, &j.Boundary, &j.MemBoostFactor)
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	return j, err
}

func (s *Store) Job(ctx context.Context, id uuid.UUID) (Job, error) {
	j, err := scanJob(s.pool.QueryRow(ctx, `
		SELECT j.id, j.run_id, j.job_key, j.key, j.name, j.status, j.conclusion, j.needs, j.runs_on,
		       j.image, j.matrix, j.env, j.if_condition, j.timeout_seconds, j.continue_on_error,
		       j.fail_fast, j.priority, j.attempt, j.runner_id, j.queued_at, j.started_at, j.completed_at,
		       j.lease_expires_at, j.error, j.outputs, j.outputs_spec, j.environment, j.environment_url,
		       j.inputs, j.services, j.permissions, j.metrics, j.classification,
		       j.runner_name, j.runner_version, j.config_warnings,
		       j.dynamic_matrix_expr, j.dynamic_matrix_spec,
		       j.max_parallel, j.matrix_group, j.concurrency_group, j.cancel_in_progress,
		       j.concurrency_group_expr, j.concurrency_cancel_expr, j.boundary, j.mem_boost_factor
		FROM jobs j WHERE j.id = $1`, id))
	if err != nil {
		return Job{}, err
	}
	j.Steps, err = s.StepsForJob(ctx, j.ID)
	return j, err
}

// StepMedians returns historical median wall-clock seconds per step name,
// keyed job_key -> step name -> seconds, over the workflow's recent
// completed steps. Powers the live ETA shown on checks and run JSON (#335).
// A step name absent from the inner map simply has no history yet.
func (s *Store) StepMedians(ctx context.Context, workflowID uuid.UUID) (map[string]map[string]float64, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT j.job_key, st.name,
		       percentile_cont(0.5) WITHIN GROUP
		         (ORDER BY extract(epoch FROM st.completed_at - st.started_at))
		FROM steps st
		JOIN jobs j ON j.id = st.job_id
		JOIN workflow_runs r ON r.id = j.run_id
		WHERE r.workflow_id = $1
		  AND st.status = 'completed' AND st.started_at IS NOT NULL
		  AND st.completed_at > st.started_at
		  AND st.completed_at > now() - interval '90 days'
		GROUP BY j.job_key, st.name`, workflowID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]float64{}
	for rows.Next() {
		var jk, name string
		var med float64
		if err := rows.Scan(&jk, &name, &med); err != nil {
			return nil, err
		}
		if out[jk] == nil {
			out[jk] = map[string]float64{}
		}
		out[jk][name] = med
	}
	return out, rows.Err()
}

// JobResourceProfile captures historical 30-day peak CPU/memory and median
// wall-clock duration for one job_key inside a workflow.
type JobResourceProfile struct {
	CPUMilli       int
	MemBytes       int64
	MedianDuration float64
}

// JobResourceProfiles returns P90 peak CPU (millicores), P90 peak memory
// (bytes), and median duration per job_key over the last 30 days.
func (s *Store) JobResourceProfiles(ctx context.Context, workflowID uuid.UUID) (map[string]JobResourceProfile, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT j.job_key,
		       COALESCE(round((percentile_cont(0.9) WITHIN GROUP (ORDER BY (j.metrics->>'cpu_pct_peak')::double precision)) * 10)::int, 0),
		       COALESCE(round(percentile_cont(0.9) WITHIN GROUP (ORDER BY (j.metrics->>'mem_bytes_peak')::double precision))::bigint, 0),
		       COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM j.completed_at - j.started_at)), 0)
		FROM jobs j
		JOIN workflow_runs r ON r.id = j.run_id
		WHERE r.workflow_id = $1
		  AND j.status = 'completed'
		  AND j.started_at IS NOT NULL AND j.completed_at > j.started_at
		  AND j.completed_at > now() - interval '30 days'
		  AND j.metrics ? 'cpu_pct_peak' AND j.metrics ? 'mem_bytes_peak'
		GROUP BY j.job_key`, workflowID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]JobResourceProfile{}
	for rows.Next() {
		var jk string
		var p JobResourceProfile
		if err := rows.Scan(&jk, &p.CPUMilli, &p.MemBytes, &p.MedianDuration); err != nil {
			return nil, err
		}
		out[jk] = p
	}
	return out, rows.Err()
}

// CancelRun marks a run and its non-terminal jobs cancelled.
func (s *Store) CancelRun(ctx context.Context, runID uuid.UUID) (Run, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Run{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		UPDATE workflow_runs SET status = 'cancelled', conclusion = 'cancelled', completed_at = now()
		WHERE id = $1 AND status NOT IN ('completed', 'cancelled')`, runID); err != nil {
		return Run{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE jobs SET status = 'cancelled', conclusion = 'cancelled', completed_at = now()
		WHERE run_id = $1 AND status IN ('queued', 'waiting', 'waiting_approval', 'in_progress')`, runID); err != nil {
		return Run{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE deployments SET status = 'failure', completed_at = now()
		WHERE run_id = $1 AND status IN ('queued', 'in_progress')`, runID); err != nil {
		return Run{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE steps SET status = 'cancelled', conclusion = 'cancelled', completed_at = now()
		WHERE status IN ('queued', 'running')
		  AND job_id IN (SELECT id FROM jobs WHERE run_id = $1)`, runID); err != nil {
		return Run{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE job_leases SET released_at = now() WHERE released_at IS NULL
		  AND job_id IN (SELECT id FROM jobs WHERE run_id = $1)`, runID); err != nil {
		return Run{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Run{}, err
	}
	return s.Run(ctx, runID)
}

// rerunJob is the minimal job shape in-place rerun selection needs.
type rerunJob struct {
	ID         uuid.UUID
	JobKey     string
	Key        string
	Needs      []string
	Conclusion string
}

// rerunSeed picks the jobs an in-place rerun resets. keys non-empty selects
// those jobs (matched on the unique key, then the shared job_key so a matrix
// id selects the whole group); empty selects every job that did not succeed.
// All transitive dependents join regardless of conclusion — a rerun can
// change a job's outputs, so downstream results are stale by definition.
func rerunSeed(jobs []rerunJob, keys []string) map[uuid.UUID]bool {
	want := make(map[string]bool, len(keys))
	for _, k := range keys {
		want[k] = true
	}
	seed := map[uuid.UUID]bool{}
	seedKeys := map[string]bool{}
	for _, j := range jobs {
		var hit bool
		if len(keys) == 0 {
			hit = j.Conclusion == "failure" || j.Conclusion == "cancelled"
		} else {
			hit = want[j.Key] || want[j.JobKey]
		}
		if hit {
			seed[j.ID] = true
			seedKeys[j.JobKey] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for _, j := range jobs {
			if seed[j.ID] {
				continue
			}
			for _, n := range j.Needs {
				if seedKeys[n] {
					seed[j.ID] = true
					seedKeys[j.JobKey] = true
					changed = true
					break
				}
			}
		}
	}
	return seed
}

// RerunJobs resets selected jobs of a finished run back to 'waiting' so the
// orchestrator re-evaluates needs/if/environments exactly like a fresh run,
// and flips the run back to 'in_progress'. keys empty means "everything that
// did not succeed" (gh rerun --failed); otherwise the named job keys plus
// their dependents (gh rerun --job). Returns the number of jobs reset.
// dispatchToken, when set, becomes the run's dispatch token so the rerun
// counts against that token's max_concurrent_jobs like a fresh dispatch.
func (s *Store) RerunJobs(ctx context.Context, runID uuid.UUID, keys []string, dispatchToken uuid.UUID) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `
		UPDATE workflow_runs SET
			status = CASE WHEN concurrency_group <> '' THEN 'queued' ELSE 'in_progress' END,
			conclusion = '',
			completed_at = NULL,
			started_at = CASE WHEN concurrency_group <> '' THEN NULL ELSE COALESCE(started_at, now()) END,
			dispatch_token_id = COALESCE($2, dispatch_token_id)
		WHERE id = $1 AND status IN ('completed', 'cancelled')`, runID, nullUUID(dispatchToken))
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() == 0 {
		return 0, fmt.Errorf("run %s is not finished", runID)
	}

	rows, err := tx.Query(ctx, `
		SELECT id, job_key, key, needs, conclusion FROM jobs WHERE run_id = $1`, runID)
	if err != nil {
		return 0, err
	}
	var jobs []rerunJob
	for rows.Next() {
		var j rerunJob
		if err := rows.Scan(&j.ID, &j.JobKey, &j.Key, &j.Needs, &j.Conclusion); err != nil {
			rows.Close()
			return 0, err
		}
		jobs = append(jobs, j)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	seed := rerunSeed(jobs, keys)
	if len(seed) == 0 {
		return 0, fmt.Errorf("no jobs to rerun")
	}
	ids := make([]uuid.UUID, 0, len(seed))
	for id := range seed {
		ids = append(ids, id)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE jobs SET status = 'waiting', conclusion = '', error = '',
			classification = '', metrics = '{}'::jsonb,
			runner_id = NULL, lease_expires_at = NULL, started_at = NULL,
			completed_at = NULL, attempt = 0, outputs = '{}'::jsonb
		WHERE id = ANY($1)`, ids); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE steps SET status = 'queued', conclusion = '', exit_code = NULL,
			started_at = NULL, completed_at = NULL, log_ref = '', log_bytes = 0,
			diagnosis = NULL, annotations = '[]'::jsonb, summary_ref = ''
		WHERE job_id = ANY($1)`, ids); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE job_leases SET released_at = now()
		WHERE released_at IS NULL AND job_id = ANY($1)`, ids); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(ids), nil
}

// PromoteQueuedRuns moves serialized runs (concurrency groups) forward when the
// group is free. See PromoteQueuedRunsDetail for full concurrency semantics.
func (s *Store) PromoteQueuedRuns(ctx context.Context) (int, error) {
	n, _, err := s.PromoteQueuedRunsDetail(ctx)
	return n, err
}

// PromoteQueuedRunsDetail atomically enforces GitHub Actions concurrency-group
// rules and promotes eligible queued runs:
//   - Any queued run superseded by a newer queued run in the same group is
//     cancelled (pending-queue depth cap of 1, even when cancel-in-progress=false).
//   - An in-progress run is cancelled when a newer queued run in the same group
//     declares cancel-in-progress=true (n.cancel_in_progress, not o.cancel_in_progress).
//   - Cancelled runs also cancel their jobs, steps, open deployments, and leases,
//     and return their IDs so the orchestrator posts terminal statuses/notifications.
func (s *Store) PromoteQueuedRunsDetail(ctx context.Context) (int, []uuid.UUID, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback(ctx)

	dead, err := tx.Query(ctx, `
		UPDATE workflow_runs SET status = 'cancelled', conclusion = 'cancelled', completed_at = now()
		WHERE id IN (
			SELECT o.id FROM workflow_runs o
			JOIN workflow_runs n ON n.project_id = o.project_id
				AND n.concurrency_group = o.concurrency_group
				AND o.concurrency_group <> ''
				AND n.status = 'queued'
				AND (n.created_at, n.id) > (o.created_at, o.id)
			WHERE o.status = 'queued'
			   OR (o.status = 'in_progress' AND n.cancel_in_progress))
		RETURNING id`)
	if err != nil {
		return 0, nil, err
	}
	var deadIDs []uuid.UUID
	for dead.Next() {
		var id uuid.UUID
		if err := dead.Scan(&id); err != nil {
			dead.Close()
			return 0, nil, err
		}
		deadIDs = append(deadIDs, id)
	}
	dead.Close()
	if err := dead.Err(); err != nil {
		return 0, nil, err
	}
	if len(deadIDs) > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE jobs SET status = 'cancelled', conclusion = 'cancelled', completed_at = now(),
				runner_id = NULL, lease_expires_at = NULL
			WHERE run_id = ANY($1) AND status IN ('queued', 'waiting', 'waiting_approval', 'in_progress')`, deadIDs); err != nil {
			return 0, nil, err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE steps SET status = 'cancelled', conclusion = 'cancelled', completed_at = now()
			WHERE job_id IN (SELECT id FROM jobs WHERE run_id = ANY($1))
			  AND status IN ('queued', 'running')`, deadIDs); err != nil {
			return 0, nil, err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE deployments SET status = 'failure', completed_at = now()
			WHERE run_id = ANY($1) AND status IN ('queued', 'in_progress')`, deadIDs); err != nil {
			return 0, nil, err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE job_leases SET released_at = now() WHERE released_at IS NULL
			  AND job_id IN (SELECT id FROM jobs WHERE run_id = ANY($1))`, deadIDs); err != nil {
			return 0, nil, err
		}
	}
	rows, err := tx.Query(ctx, `
		WITH promoted AS (
			UPDATE workflow_runs r SET status = 'in_progress', started_at = now()
			WHERE r.status = 'queued'
			  AND NOT EXISTS (
				SELECT 1 FROM workflow_runs o
				WHERE o.project_id = r.project_id
				  AND o.concurrency_group = r.concurrency_group
				  AND o.concurrency_group <> ''
				  AND o.id <> r.id
				  AND o.status IN ('queued', 'in_progress')
				  AND (o.created_at, o.id) < (r.created_at, r.id)
			  )
			RETURNING r.project_id
		)
		SELECT p.org_id
		FROM promoted
		JOIN projects p ON p.id = promoted.project_id`)
	if err != nil {
		return 0, nil, err
	}
	promoted := 0
	readyOrgs := map[uuid.UUID]struct{}{}
	for rows.Next() {
		var orgID uuid.UUID
		if err := rows.Scan(&orgID); err != nil {
			rows.Close()
			return 0, nil, err
		}
		promoted++
		readyOrgs[orgID] = struct{}{}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, nil, err
	}
	for orgID := range readyOrgs {
		notifyJobsReady(ctx, tx, orgID)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, nil, err
	}
	return promoted, deadIDs, nil
}

// ApproveRunHold releases a run parked in awaiting_approval back to queued;
// PromoteQueuedRuns then schedules it like any other run.
func (s *Store) ApproveRunHold(ctx context.Context, runID uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE workflow_runs SET status = 'queued'
		WHERE id = $1 AND status = 'awaiting_approval'`, runID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("run %s is not awaiting approval", runID)
	}
	return nil
}

// ActiveRuns returns the count of runs that have not reached a terminal status.
func (s *Store) ActiveRuns(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM workflow_runs WHERE status IN ('awaiting_approval','queued','in_progress')`).Scan(&n)
	return n, err
}

// FinishRunIfDone transitions an in_progress run to completed once no open jobs
// remain. Returns transitioned=true strictly on the call that won the UPDATE,
// preventing duplicate status posts and notifications under concurrent AdvanceRun.
func (s *Store) FinishRunIfDone(ctx context.Context, runID uuid.UUID) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	var pending int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM jobs WHERE run_id = $1 AND status IN ('queued','waiting','waiting_approval','in_progress')`,
		runID).Scan(&pending); err != nil {
		return false, err
	}
	if pending > 0 {
		return false, nil
	}
	// Conclusion: failure wins, then cancelled, then success. Skipped-only runs
	// are reported skipped. A failed continue-on-error job keeps its stored
	// conclusion (the UI shows it failed) but, per GitHub semantics, must not
	// fail the run.
	tag, err := tx.Exec(ctx, `
		UPDATE workflow_runs SET
			status = 'completed',
			conclusion = CASE
				WHEN EXISTS (SELECT 1 FROM jobs WHERE run_id = $1
					AND conclusion = 'failure' AND NOT continue_on_error) THEN 'failure'
				WHEN EXISTS (SELECT 1 FROM jobs WHERE run_id = $1 AND conclusion = 'cancelled') THEN 'cancelled'
				WHEN NOT EXISTS (SELECT 1 FROM jobs WHERE run_id = $1
					AND (conclusion = 'success' OR (conclusion = 'failure' AND continue_on_error))) THEN 'skipped'
				ELSE 'success'
			END,
			completed_at = now()
		WHERE id = $1 AND status = 'in_progress'`, runID)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	// A completed run can never consume an approved remediation — withdraw
	// outstanding proposals so they stop asking for a decision that cannot
	// be acted on.
	if _, err := tx.Exec(ctx, `
		UPDATE steps s SET diagnosis = jsonb_set(s.diagnosis, '{remediation,dismissed}', 'true')
		FROM jobs j
		WHERE s.job_id = j.id AND j.run_id = $1
		  AND s.diagnosis->'remediation' IS NOT NULL
		  AND coalesce(s.diagnosis->'remediation'->>'approved', 'false') = 'false'
		  AND coalesce(s.diagnosis->'remediation'->>'applied', 'false') = 'false'
		  AND coalesce(s.diagnosis->'remediation'->>'dismissed', 'false') = 'false'`, runID); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// NextRunNumber is exposed for tests and run planning.
func (s *Store) NextRunNumber(ctx context.Context, workflowID uuid.UUID) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx,
		`SELECT COALESCE(MAX(run_number), 0) + 1 FROM workflow_runs WHERE workflow_id = $1`,
		workflowID).Scan(&n)
	return n, err
}

// DayCount is one day×project bucket of run history for the overview
// chart — computed in postgres so history does not depend on how many
// runs the list endpoint happened to return.
type DayCount struct {
	Day       string `json:"day"`
	Project   string `json:"project"`
	Total     int    `json:"total"`
	Failed    int    `json:"failed"`
	Cancelled int    `json:"cancelled"`
	Live      int    `json:"live"`
}

// RunDayCounts aggregates runs per day per project over the last `days`
// days. Cleared runs stay counted — they are history, just hidden.
func (s *Store) RunDayCounts(ctx context.Context, orgID uuid.UUID, projectID *uuid.UUID, days int) ([]DayCount, error) {
	if days <= 0 || days > 400 {
		days = 30
	}
	rows, err := s.pool.Query(ctx, `
		SELECT (r.created_at AT TIME ZONE 'UTC')::date::text, p.slug,
		       count(*),
		       count(*) FILTER (WHERE r.conclusion = 'failure'),
		       count(*) FILTER (WHERE r.conclusion = 'cancelled' OR r.status = 'cancelled'),
		       count(*) FILTER (WHERE r.status IN ('queued', 'in_progress', 'awaiting_approval'))
		FROM workflow_runs r JOIN projects p ON p.id = r.project_id
		WHERE p.org_id = $1
		  AND ($2::uuid IS NULL OR r.project_id = $2)
		  AND r.created_at >= now() - make_interval(days => $3)
		GROUP BY 1, 2
		ORDER BY 1`, orgID, projectID, days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DayCount
	for rows.Next() {
		var d DayCount
		if err := rows.Scan(&d.Day, &d.Project, &d.Total, &d.Failed, &d.Cancelled, &d.Live); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// QueuedJob is one parked job with just enough run context for the queue
// panels — the UI used to derive this by fanning out run-detail reads.
type QueuedJob struct {
	ID          uuid.UUID `json:"id"`
	RunID       uuid.UUID `json:"run_id"`
	RunNumber   int       `json:"run_number"`
	ProjectSlug string    `json:"project_slug"`
	JobKey      string    `json:"job_key"`
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	Needs       []string  `json:"needs"`
	RunsOn      []string  `json:"runs_on"`
	Priority    int       `json:"priority"`
	QueuedAt    time.Time `json:"queued_at"`
	// QueueReason is advisory, computed at read time for queued jobs.
	QueueReason string `json:"queue_reason,omitempty"`
}

// QueuedJobs returns jobs waiting for a runner, oldest first — the order
// claims would serve them modulo labels and priority.
func (s *Store) QueuedJobs(ctx context.Context, orgID uuid.UUID, limit int) ([]QueuedJob, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT j.id, j.run_id, r.run_number, p.slug, j.job_key, j.name, j.status,
		       j.needs, j.runs_on, j.priority, j.queued_at
		FROM jobs j
		JOIN workflow_runs r ON r.id = j.run_id
		JOIN projects p ON p.id = r.project_id
		WHERE p.org_id = $2 AND j.status IN ('queued', 'waiting', 'waiting_approval')
		ORDER BY j.priority DESC, j.queued_at
		LIMIT $1`, limit, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []QueuedJob
	for rows.Next() {
		var q QueuedJob
		if err := rows.Scan(&q.ID, &q.RunID, &q.RunNumber, &q.ProjectSlug, &q.JobKey, &q.Name,
			&q.Status, &q.Needs, &q.RunsOn, &q.Priority, &q.QueuedAt); err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

// nullUUID maps uuid.Nil to SQL NULL.
func nullUUID(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}
