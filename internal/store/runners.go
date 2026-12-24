package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (s *Store) FirstOrg(ctx context.Context) (Org, error) {
	var o Org
	err := s.pool.QueryRow(ctx, `SELECT id, slug, name, created_at FROM orgs ORDER BY created_at LIMIT 1`).
		Scan(&o.ID, &o.Slug, &o.Name, &o.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Org{}, ErrNotFound
	}
	return o, err
}

type RegisterRunnerParams struct {
	OrgID       uuid.UUID
	Name        string
	Hostname    string
	OS          string
	Arch        string
	CPUs        int
	MemoryBytes int64
	DiskBytes   int64
	Labels      []string
	Version     string
	TokenHash   string
	Ephemeral   bool
	// Executor is "docker" or "host"; empty stores as 'docker'.
	Executor string
	// Concurrency is the runner's worker-slot count; values < 1 store 1.
	Concurrency int
}

func (s *Store) RegisterRunner(ctx context.Context, p RegisterRunnerParams) (Runner, error) {
	return scanRunner(s.pool.QueryRow(ctx, `
		INSERT INTO runners (org_id, name, hostname, os, arch, cpus, memory_bytes, disk_bytes,
		                     labels, version, status, ephemeral, token_hash, last_heartbeat_at,
		                     executor, concurrency)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'online', $11, $12, now(),
		        COALESCE(NULLIF($13, ''), 'docker'), GREATEST($14, 1))
		ON CONFLICT (org_id, name) DO UPDATE SET
			hostname = EXCLUDED.hostname, os = EXCLUDED.os, arch = EXCLUDED.arch,
			cpus = EXCLUDED.cpus, memory_bytes = EXCLUDED.memory_bytes,
			disk_bytes = EXCLUDED.disk_bytes, labels = EXCLUDED.labels,
			version = EXCLUDED.version, status = 'online',
			ephemeral = EXCLUDED.ephemeral,
			token_hash = EXCLUDED.token_hash, last_heartbeat_at = now(),
			executor = EXCLUDED.executor, concurrency = EXCLUDED.concurrency
		RETURNING `+runnerCols,
		p.OrgID, p.Name, p.Hostname, p.OS, p.Arch, p.CPUs, p.MemoryBytes, p.DiskBytes,
		p.Labels, p.Version, p.Ephemeral, p.TokenHash, p.Executor, p.Concurrency))
}

// InsertRunner creates a runner row without the (org, name) upsert used by
// registration. The JIT endpoint uses it so a name collision fails instead of
// silently rotating an existing runner's credential.
func (s *Store) InsertRunner(ctx context.Context, p RegisterRunnerParams) (Runner, error) {
	return scanRunner(s.pool.QueryRow(ctx, `
		INSERT INTO runners (org_id, name, hostname, os, arch, cpus, memory_bytes, disk_bytes,
		                     labels, version, status, ephemeral, token_hash, last_heartbeat_at,
		                     executor, concurrency)
		-- 'pending': an unbooted JIT runner cannot claim (fleet requires
		-- status='online') and must not absorb yield either. The first
		-- heartbeat flips it online (#372).
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'pending', $11, $12, now(),
		        COALESCE(NULLIF($13, ''), 'docker'), GREATEST($14, 1))
		RETURNING `+runnerCols,
		p.OrgID, p.Name, p.Hostname, p.OS, p.Arch, p.CPUs, p.MemoryBytes, p.DiskBytes,
		p.Labels, p.Version, p.Ephemeral, p.TokenHash, p.Executor, p.Concurrency))
}

// runnerCols is the full runners column list; keep scan order in lockstep.
const runnerCols = `id, org_id, name, hostname, os, arch, cpus, memory_bytes, disk_bytes, labels,
	version, status, draining, ephemeral, last_heartbeat_at, cpu_percent,
	mem_used_bytes, disk_free_bytes, metrics_at, geo_lat, geo_lng, geo_city,
	geo_country, geo_source, geo_ip, geo_updated_at, executor, created_at, icon, auto_update,
	wake_on_demand, env, disk_alerted, claims_paused, missing_tools, concurrency`

func scanRunner(row pgx.Row) (Runner, error) {
	var r Runner
	err := row.Scan(&r.ID, &r.OrgID, &r.Name, &r.Hostname, &r.OS, &r.Arch, &r.CPUs,
		&r.MemoryBytes, &r.DiskBytes, &r.Labels, &r.Version, &r.Status, &r.Draining,
		&r.Ephemeral, &r.LastHeartbeatAt, &r.CPUPercent, &r.MemUsedBytes,
		&r.DiskFreeBytes, &r.MetricsAt, &r.GeoLat, &r.GeoLng, &r.GeoCity,
		&r.GeoCountry, &r.GeoSource, &r.GeoIP, &r.GeoUpdatedAt, &r.Executor, &r.CreatedAt,
		&r.Icon, &r.AutoUpdate, &r.WakeOnDemand, &r.Env, &r.DiskAlerted, &r.ClaimsPaused,
		&r.MissingTools, &r.Concurrency)
	return r, err
}

func (s *Store) RunnerByToken(ctx context.Context, tokenHash string) (Runner, error) {
	r, err := scanRunner(s.pool.QueryRow(ctx, `SELECT `+runnerCols+` FROM runners WHERE token_hash = $1`, tokenHash))
	if errors.Is(err, pgx.ErrNoRows) {
		return Runner{}, ErrNotFound
	}
	return r, err
}

// Runner fetches one runner by id.
func (s *Store) Runner(ctx context.Context, id uuid.UUID) (Runner, error) {
	r, err := scanRunner(s.pool.QueryRow(ctx, `SELECT `+runnerCols+` FROM runners WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Runner{}, ErrNotFound
	}
	return r, err
}

// FleetSlots sums free worker slots of online, non-draining runners whose
// labels can run runsOn — concurrency minus in-progress jobs per runner
// (#372). Zero matching runners returns 0.
func (s *Store) FleetSlots(ctx context.Context, orgID uuid.UUID, runsOn []string) (int, error) {
	if runsOn == nil {
		runsOn = []string{}
	}
	var n int
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(GREATEST(
			r.concurrency - COALESCE((
				SELECT count(*) FROM jobs j
				WHERE j.runner_id = r.id AND j.status = 'in_progress'), 0),
			0)), 0)::int
		FROM runners r
		WHERE r.org_id = $1
		  AND r.status = 'online'
		  AND NOT r.draining
		  AND r.claims_paused = ''
		  AND $2::text[] <@ (r.labels || ARRAY['self-hosted', 'kern']::text[])`,
		orgID, runsOn).Scan(&n)
	return n, err
}

// RunnerEgress24h totals the fork-tier proxy traffic each runner proxied in
// the last 24 hours, summed from jobs.metrics. Trusted jobs have no proxy —
// this measures untrusted egress only.
func (s *Store) RunnerEgress24h(ctx context.Context, orgID uuid.UUID) (map[uuid.UUID]int64, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT j.runner_id, COALESCE(SUM((j.metrics->>'egress_bytes')::bigint), 0)
		FROM jobs j
		JOIN workflow_runs r ON r.id = j.run_id
		JOIN projects p ON p.id = r.project_id
		WHERE p.org_id = $1 AND j.runner_id IS NOT NULL
		  AND j.completed_at > now() - interval '24 hours'
		  AND j.metrics ? 'egress_bytes'
		GROUP BY j.runner_id`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]int64{}
	for rows.Next() {
		var id uuid.UUID
		var n int64
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

func (s *Store) Runners(ctx context.Context, orgID uuid.UUID) ([]Runner, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+runnerCols+` FROM runners WHERE org_id = $1 ORDER BY created_at DESC`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Runner{}
	for rows.Next() {
		r, err := scanRunner(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetRunnerEnv replaces the operator-managed env override map delivered to
// the runner on heartbeat and merged into unrestricted jobs' base env.
func (s *Store) SetRunnerEnv(ctx context.Context, orgID, id uuid.UUID, env map[string]string) error {
	if env == nil {
		env = map[string]string{}
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `UPDATE runners SET env = $3 WHERE org_id = $1 AND id = $2`, orgID, id, raw)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetRunnerWakeOnDemand flips whether an external scaler may power this
// runner's host on demand. It is advisory state for out-of-band scalers —
// nothing in the API starts or stops hosts.
func (s *Store) SetRunnerWakeOnDemand(ctx context.Context, orgID, id uuid.UUID, on bool) error {
	tag, err := s.pool.Exec(ctx, `UPDATE runners SET wake_on_demand = $3 WHERE org_id = $1 AND id = $2`, orgID, id, on)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetRunnerAutoUpdate flips the server-side self-update opt-in.
func (s *Store) SetRunnerAutoUpdate(ctx context.Context, orgID, id uuid.UUID, on bool) error {
	tag, err := s.pool.Exec(ctx, `UPDATE runners SET auto_update = $3 WHERE org_id = $1 AND id = $2`, orgID, id, on)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetRunnerDiskAlerted latches the disk-pressure alert state used by the
// heartbeat evaluator to emit one audit event per episode.
func (s *Store) SetRunnerDiskAlerted(ctx context.Context, id uuid.UUID, alerted bool) error {
	_, err := s.pool.Exec(ctx, `UPDATE runners SET disk_alerted = $2 WHERE id = $1`, id, alerted)
	return err
}

func (s *Store) SetRunnerDraining(ctx context.Context, orgID, id uuid.UUID, draining bool) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE runners SET draining = $3,
			status = CASE WHEN $3 THEN 'draining' ELSE 'online' END
		WHERE org_id = $1 AND id = $2`, orgID, id, draining)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if !draining {
		notifyJobsReady(ctx, s.pool, orgID)
	}
	return nil
}

// SetRunnerIcon writes the operator-chosen runner glyph; "" restores the
// default marker.
func (s *Store) SetRunnerIcon(ctx context.Context, orgID, id uuid.UUID, icon string) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE runners SET icon = $3 WHERE org_id = $1 AND id = $2`, orgID, id, icon)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteRunner(ctx context.Context, orgID, id uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM runners WHERE org_id = $1 AND id = $2`, orgID, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetRunnerGeoManual applies an operator-placed location. It wins over
// auto-detection until the operator asks for auto again.
func (s *Store) SetRunnerGeoManual(ctx context.Context, orgID, id uuid.UUID, lat, lng float64, city, country string) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE runners SET geo_lat = $3, geo_lng = $4, geo_city = $5, geo_country = $6,
			geo_source = 'manual', geo_updated_at = now()
		WHERE org_id = $1 AND id = $2`, orgID, id, lat, lng, city, country)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetRunnerGeoAuto writes an egress-IP lookup result. The WHERE clause keeps a
// concurrent manual override from being clobbered by a lookup already in flight.
func (s *Store) SetRunnerGeoAuto(ctx context.Context, id uuid.UUID, ip string, lat, lng float64, city, country string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE runners SET geo_lat = $2, geo_lng = $3, geo_city = $4, geo_country = $5,
			geo_ip = $6, geo_source = 'auto', geo_updated_at = now()
		WHERE id = $1 AND geo_source <> 'manual'`, id, lat, lng, city, country, ip)
	return err
}

// MarkRunnerGeoAuto flips a manually placed runner back to auto mode; the next
// heartbeat (or an explicit re-resolve) rewrites the coordinates.
func (s *Store) MarkRunnerGeoAuto(ctx context.Context, orgID, id uuid.UUID) (string, error) {
	var ip string
	err := s.pool.QueryRow(ctx, `
		UPDATE runners SET geo_source = 'auto', geo_updated_at = now()
		WHERE org_id = $1 AND id = $2 RETURNING geo_ip`, orgID, id).Scan(&ip)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return ip, err
}

// LiveJob is an in-flight job tied to the runner executing it — the fleet map
// draws one arc per live job from the control plane to that runner.
type LiveJob struct {
	RunnerID uuid.UUID `json:"runner_id"`
	Key      string    `json:"key"`
	Name     string    `json:"name"`
}

// InFlightJobs lists running jobs with their leased runner for one org.
func (s *Store) InFlightJobs(ctx context.Context, orgID uuid.UUID) ([]LiveJob, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT j.runner_id, j.job_key, j.name
		FROM jobs j
		JOIN workflow_runs r ON r.id = j.run_id
		JOIN projects p ON p.id = r.project_id
		WHERE p.org_id = $1 AND j.status = 'in_progress' AND j.runner_id IS NOT NULL`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LiveJob{}
	for rows.Next() {
		var j LiveJob
		if err := rows.Scan(&j.RunnerID, &j.Key, &j.Name); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// ActiveJobSummary describes an in-progress job currently leased to a runner.
type ActiveJobSummary struct {
	ID           uuid.UUID  `json:"id"`
	RunID        uuid.UUID  `json:"run_id"`
	JobKey       string     `json:"job_key"`
	Key          string     `json:"key"`
	Name         string     `json:"name"`
	ProjectSlug  string     `json:"project_slug"`
	WorkflowName string     `json:"workflow_name"`
	StartedAt    *time.Time `json:"started_at"`
	QueuedAt     time.Time  `json:"queued_at"`
	Status       string     `json:"status"`
	Environment  string     `json:"environment"`
}

// RunnerActiveJobSummaries loads in-progress job summaries grouped by runner id in one query.
func (s *Store) RunnerActiveJobSummaries(ctx context.Context, orgID uuid.UUID, runnerIDs []uuid.UUID) (map[uuid.UUID][]ActiveJobSummary, error) {
	out := make(map[uuid.UUID][]ActiveJobSummary, len(runnerIDs))
	if len(runnerIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT j.runner_id, j.id, j.run_id, j.job_key, j.key, j.name,
		       p.slug, w.name, j.started_at, j.queued_at, j.status, j.environment
		FROM jobs j
		JOIN workflow_runs r ON r.id = j.run_id
		JOIN workflows w ON w.id = r.workflow_id
		JOIN projects p ON p.id = r.project_id
		WHERE p.org_id = $1 AND j.runner_id = ANY($2) AND j.status = 'in_progress'
		ORDER BY j.started_at ASC NULLS LAST, j.queued_at ASC`, orgID, runnerIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var rid uuid.UUID
		var sum ActiveJobSummary
		if err := rows.Scan(&rid, &sum.ID, &sum.RunID, &sum.JobKey, &sum.Key, &sum.Name,
			&sum.ProjectSlug, &sum.WorkflowName, &sum.StartedAt, &sum.QueuedAt,
			&sum.Status, &sum.Environment); err != nil {
			return nil, err
		}
		out[rid] = append(out[rid], sum)
	}
	return out, rows.Err()
}

// RunnerActiveJobsBatch loads every in-progress job across many runners in one
// query — the runner listing endpoints fan out per runner otherwise (#374).
func (s *Store) RunnerActiveJobsBatch(ctx context.Context, runnerIDs []uuid.UUID) (map[uuid.UUID][]Job, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT j.id, j.run_id, j.job_key, j.key, j.name, j.status, j.conclusion, j.needs, j.runs_on,
		       j.image, j.matrix, j.env, j.if_condition, j.timeout_seconds, j.continue_on_error,
		       j.fail_fast, j.priority, j.attempt, j.runner_id, j.queued_at, j.started_at, j.completed_at,
		       j.lease_expires_at, j.error, j.outputs, j.outputs_spec, j.environment, j.environment_url,
		       j.inputs, j.services, j.permissions, j.metrics, j.classification,
		       j.runner_name, j.runner_version, j.config_warnings,
		       j.dynamic_matrix_expr, j.dynamic_matrix_spec,
		       j.max_parallel, j.matrix_group, j.concurrency_group, j.cancel_in_progress,
		       j.concurrency_group_expr, j.concurrency_cancel_expr, j.boundary
		FROM jobs j WHERE j.runner_id = ANY($1) AND j.status = 'in_progress'`, runnerIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[uuid.UUID][]Job, len(runnerIDs))
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		if j.RunnerID != nil {
			out[*j.RunnerID] = append(out[*j.RunnerID], j)
		}
	}
	return out, rows.Err()
}

// RunnerActiveJobs lists jobs currently leased to a runner.
func (s *Store) RunnerActiveJobs(ctx context.Context, runnerID uuid.UUID) ([]Job, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT j.id, j.run_id, j.job_key, j.key, j.name, j.status, j.conclusion, j.needs, j.runs_on,
		       j.image, j.matrix, j.env, j.if_condition, j.timeout_seconds, j.continue_on_error,
		       j.fail_fast, j.priority, j.attempt, j.runner_id, j.queued_at, j.started_at, j.completed_at,
		       j.lease_expires_at, j.error, j.outputs, j.outputs_spec, j.environment, j.environment_url,
		       j.inputs, j.services, j.permissions, j.metrics, j.classification,
		       j.runner_name, j.runner_version, j.config_warnings,
		       j.dynamic_matrix_expr, j.dynamic_matrix_spec,
		       j.max_parallel, j.matrix_group, j.concurrency_group, j.cancel_in_progress,
		       j.concurrency_group_expr, j.concurrency_cancel_expr, j.boundary
		FROM jobs j WHERE j.runner_id = $1 AND j.status = 'in_progress'`, runnerID)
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
