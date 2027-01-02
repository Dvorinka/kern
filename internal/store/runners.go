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

	"github.com/dvorinka/kern/internal/update"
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

// OrgBySlug resolves an org by its URL slug (case-insensitive).
func (s *Store) OrgBySlug(ctx context.Context, slug string) (Org, error) {
	var o Org
	err := s.pool.QueryRow(ctx, `SELECT id, slug, name, created_at FROM orgs WHERE lower(slug) = lower($1)`, slug).
		Scan(&o.ID, &o.Slug, &o.Name, &o.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Org{}, ErrNotFound
	}
	return o, err
}

// CountOrgs reports how many organizations exist in the deployment.
func (s *Store) CountOrgs(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM orgs`).Scan(&n)
	return n, err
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
	Concurrency        int
	HostGroup          string
	HostCPUBudget      int
	HostMemBudgetBytes int64
	Capabilities       json.RawMessage
}

func runnerCapabilitiesJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || !json.Valid(raw) {
		return json.RawMessage("{}")
	}
	return raw
}

func (s *Store) RegisterRunner(ctx context.Context, p RegisterRunnerParams) (Runner, error) {
	labels := textArray(p.Labels)
	return scanRunner(s.pool.QueryRow(ctx, `
		INSERT INTO runners (org_id, name, hostname, os, arch, cpus, memory_bytes, disk_bytes,
		                     labels, version, status, ephemeral, token_hash, last_heartbeat_at,
		                     executor, concurrency, host_group, host_cpu_budget, host_mem_budget_bytes, capabilities)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'online', $11, $12, now(),
		        COALESCE(NULLIF($13, ''), 'docker'), GREATEST($14, 1), $15, GREATEST($16, 0), GREATEST($17::bigint, 0::bigint), $18)
		ON CONFLICT (org_id, name) DO UPDATE SET
			hostname = EXCLUDED.hostname, os = EXCLUDED.os, arch = EXCLUDED.arch,
			cpus = EXCLUDED.cpus, memory_bytes = EXCLUDED.memory_bytes,
			disk_bytes = EXCLUDED.disk_bytes, labels = EXCLUDED.labels,
			version = EXCLUDED.version,
			status = CASE WHEN runners.draining THEN 'draining' ELSE 'online' END,
			ephemeral = EXCLUDED.ephemeral,
			token_hash = EXCLUDED.token_hash, last_heartbeat_at = now(),
			executor = EXCLUDED.executor, concurrency = EXCLUDED.concurrency,
			host_group = EXCLUDED.host_group, host_cpu_budget = EXCLUDED.host_cpu_budget,
			host_mem_budget_bytes = EXCLUDED.host_mem_budget_bytes, capabilities = EXCLUDED.capabilities
		RETURNING `+runnerCols,
		p.OrgID, p.Name, p.Hostname, p.OS, p.Arch, p.CPUs, p.MemoryBytes, p.DiskBytes,
		labels, p.Version, p.Ephemeral, p.TokenHash, p.Executor, p.Concurrency,
		p.HostGroup, p.HostCPUBudget, p.HostMemBudgetBytes, runnerCapabilitiesJSON(p.Capabilities)))
}

// InsertRunner creates a runner row without the (org, name) upsert used by
// registration. The JIT endpoint uses it so a name collision fails instead of
// silently rotating an existing runner's credential.
func (s *Store) InsertRunner(ctx context.Context, p RegisterRunnerParams) (Runner, error) {
	labels := textArray(p.Labels)
	return scanRunner(s.pool.QueryRow(ctx, `
		INSERT INTO runners (org_id, name, hostname, os, arch, cpus, memory_bytes, disk_bytes,
		                     labels, version, status, ephemeral, token_hash, last_heartbeat_at,
		                     executor, concurrency, host_group, host_cpu_budget, host_mem_budget_bytes, capabilities)
		-- 'offline': an unbooted JIT runner cannot claim (fleet requires
		-- status='online') and must not absorb yield either. The first
		-- heartbeat flips it online (#372).
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'offline', $11, $12, now(),
		        COALESCE(NULLIF($13, ''), 'docker'), GREATEST($14, 1), $15, GREATEST($16, 0), GREATEST($17::bigint, 0::bigint), $18)
		RETURNING `+runnerCols,
		p.OrgID, p.Name, p.Hostname, p.OS, p.Arch, p.CPUs, p.MemoryBytes, p.DiskBytes,
		labels, p.Version, p.Ephemeral, p.TokenHash, p.Executor, p.Concurrency,
		p.HostGroup, p.HostCPUBudget, p.HostMemBudgetBytes, runnerCapabilitiesJSON(p.Capabilities)))
}

// runnerCols is the full runners column list; keep scan order in lockstep.
const runnerCols = `id, org_id, name, hostname, os, arch, cpus, memory_bytes, disk_bytes, labels,
	version, status, draining, ephemeral, last_heartbeat_at, cpu_percent,
	mem_used_bytes, disk_free_bytes, metrics_at, geo_lat, geo_lng, geo_city,
	geo_country, geo_source, geo_ip, geo_updated_at, executor, created_at, icon, auto_update,
	wake_on_demand, env, disk_alerted, claims_paused, missing_tools, concurrency,
	update_state, update_target_version, update_started_at, update_error,
	host_group, host_cpu_budget, host_mem_budget_bytes, capabilities, drain_reason`

func scanRunner(row pgx.Row) (Runner, error) {
	var r Runner
	err := row.Scan(&r.ID, &r.OrgID, &r.Name, &r.Hostname, &r.OS, &r.Arch, &r.CPUs,
		&r.MemoryBytes, &r.DiskBytes, &r.Labels, &r.Version, &r.Status, &r.Draining,
		&r.Ephemeral, &r.LastHeartbeatAt, &r.CPUPercent, &r.MemUsedBytes,
		&r.DiskFreeBytes, &r.MetricsAt, &r.GeoLat, &r.GeoLng, &r.GeoCity,
		&r.GeoCountry, &r.GeoSource, &r.GeoIP, &r.GeoUpdatedAt, &r.Executor, &r.CreatedAt,
		&r.Icon, &r.AutoUpdate, &r.WakeOnDemand, &r.Env, &r.DiskAlerted, &r.ClaimsPaused,
		&r.MissingTools, &r.Concurrency, &r.UpdateState, &r.UpdateTargetVersion,
		&r.UpdateStartedAt, &r.UpdateError,
		&r.HostGroup, &r.HostCPUBudget, &r.HostMemBudgetBytes, &r.Capabilities, &r.DrainReason)
	return r, err
}

// OnlineRunnerByName returns the named runner if it is online and heartbeated
// within freshWithin. Static join-token registration uses it to refuse
// hijacking a live runner's credential.
func (s *Store) OnlineRunnerByName(ctx context.Context, orgID uuid.UUID, name string, freshWithin time.Duration) (Runner, error) {
	secs := int(freshWithin.Seconds())
	if secs < 1 {
		secs = 1
	}
	r, err := scanRunner(s.pool.QueryRow(ctx, `
		SELECT `+runnerCols+` FROM runners
		WHERE org_id = $1 AND name = $2
		  AND status = 'online'
		  AND last_heartbeat_at > now() - ($3::int * interval '1 second')`,
		orgID, name, secs))
	if errors.Is(err, pgx.ErrNoRows) {
		return Runner{}, ErrNotFound
	}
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

// SetRunnerAutoUpdate flips the server-side self-update opt-in. Enabling it
// also clears a sticky rollback/failed update state so an operator can retry
// a failed update (`kern runners self-update <runner> on`) without recreating
// the runner container.
func (s *Store) SetRunnerAutoUpdate(ctx context.Context, orgID, id uuid.UUID, on bool) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE runners SET auto_update = $3,
			update_state = CASE WHEN $3 AND update_state IN ('rollback', 'failed') THEN '' ELSE update_state END,
			update_target_version = CASE WHEN $3 AND update_state IN ('rollback', 'failed') THEN '' ELSE update_target_version END,
			update_started_at = CASE WHEN $3 AND update_state IN ('rollback', 'failed') THEN NULL ELSE update_started_at END,
			update_error = CASE WHEN $3 AND update_state IN ('rollback', 'failed') THEN '' ELSE update_error END
		WHERE org_id = $1 AND id = $2`, orgID, id, on)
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

// SetRunnerDraining toggles an operator drain. Draining records reason
// "manual" so a rolling self-update preserves the operator's state across the
// container swap; undraining clears it.
func (s *Store) SetRunnerDraining(ctx context.Context, orgID, id uuid.UUID, draining bool) error {
	return s.SetRunnerDrainingReason(ctx, orgID, id, draining, "manual")
}

func (s *Store) SetRunnerDrainingReason(ctx context.Context, orgID, id uuid.UUID, draining bool, reason string) error {
	reason = strings.TrimSpace(reason)
	if !draining {
		reason = ""
	} else if reason == "" {
		reason = "manual"
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE runners SET draining = $3, drain_reason = $4,
			status = CASE WHEN $3 THEN 'draining' WHEN status = 'draining' THEN 'online' ELSE status END
		WHERE org_id = $1 AND id = $2`, orgID, id, draining, reason)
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
		       j.concurrency_group_expr, j.concurrency_cancel_expr, j.boundary, j.mem_boost_factor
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
		       j.concurrency_group_expr, j.concurrency_cancel_expr, j.boundary, j.mem_boost_factor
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

// RunnerUpdateTimeout bounds how long a runner may sit in swapping without a
// healthy heartbeat reporting the target version before the rollout marks it
// rollback and releases the label-pool lock (R5.1). It covers pulling the new
// runner image on slower links (the runner-side update window is 10m), so a
// normal swap does not race a premature rollback.
const RunnerUpdateTimeout = 5 * time.Minute

// RunnerUpdateEvent describes a rollout transition that needs operator
// visibility (timeout rollback) so the caller can write an audit event.
type RunnerUpdateEvent struct {
	ID            uuid.UUID
	OrgID         uuid.UUID
	Name          string
	TargetVersion string
	Error         string
}

// RunnerUpdateResult is the outcome of one heartbeat-driven rollout step.
type RunnerUpdateResult struct {
	Offer   bool
	State   string
	Expired []RunnerUpdateEvent
}

func runnerVersionsEqual(a, b string) bool {
	n := func(v string) string { return strings.TrimPrefix(strings.TrimSpace(v), "v") }
	na, nb := n(a), n(b)
	return na != "" && na == nb
}

// RunnerVersionCompliant reports whether version satisfies the org's
// min_runner_version setting and is not a quarantined dev stamp.
func RunnerVersionCompliant(version, minVersion string, quarantineDev bool) bool {
	v := strings.TrimSpace(version)
	if quarantineDev && strings.EqualFold(v, "dev") {
		return false
	}
	min := strings.TrimSpace(minVersion)
	if min == "" || !update.Comparable(min) {
		return true
	}
	if !update.Comparable(v) {
		return false
	}
	return !update.Newer(v, min)
}

func expireRunnerUpdatePoolTx(ctx context.Context, tx pgx.Tx, orgID uuid.UUID,
	osName, arch string, selfHosted bool, timeout time.Duration) ([]RunnerUpdateEvent, error) {
	if timeout <= 0 {
		timeout = RunnerUpdateTimeout
	}
	rows, err := tx.Query(ctx, `
		UPDATE runners
		SET update_state = 'rollback',
		    update_error = 'update timed out waiting for healthy heartbeat',
		    draining = CASE WHEN drain_reason = 'manual' THEN true ELSE false END,
		    status = CASE WHEN drain_reason = 'manual' THEN 'draining'
		                  WHEN status = 'draining' THEN 'online' ELSE status END,
		    drain_reason = CASE WHEN drain_reason = 'manual' THEN 'manual' ELSE '' END
		WHERE org_id = $1 AND os = $2 AND arch = $3
		  AND ('self-hosted' = ANY(labels)) = $4
		  AND update_state = 'swapping'
		  AND update_started_at IS NOT NULL
		  AND update_started_at < now() - make_interval(secs => $5)
		RETURNING id, org_id, name, update_target_version, update_error`,
		orgID, osName, arch, selfHosted, timeout.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunnerUpdateEvent
	for rows.Next() {
		var ev RunnerUpdateEvent
		if err := rows.Scan(&ev.ID, &ev.OrgID, &ev.Name, &ev.TargetVersion, &ev.Error); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// ExpireRunnerUpdateTimeouts flags every swapping runner whose rollout missed
// the healthy-heartbeat window as rollback, releasing its pool lock.
func (s *Store) ExpireRunnerUpdateTimeouts(ctx context.Context, timeout time.Duration) ([]RunnerUpdateEvent, error) {
	if timeout <= 0 {
		timeout = RunnerUpdateTimeout
	}
	rows, err := s.pool.Query(ctx, `
		UPDATE runners
		SET update_state = 'rollback',
		    update_error = 'update timed out waiting for healthy heartbeat',
		    draining = CASE WHEN drain_reason = 'manual' THEN true ELSE false END,
		    status = CASE WHEN drain_reason = 'manual' THEN 'draining'
		                  WHEN status = 'draining' THEN 'online' ELSE status END,
		    drain_reason = CASE WHEN drain_reason = 'manual' THEN 'manual' ELSE '' END
		WHERE update_state = 'swapping'
		  AND update_started_at IS NOT NULL
		  AND update_started_at < now() - make_interval(secs => $1)
		RETURNING id, org_id, name, update_target_version, update_error`,
		timeout.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunnerUpdateEvent
	for rows.Next() {
		var ev RunnerUpdateEvent
		if err := rows.Scan(&ev.ID, &ev.OrgID, &ev.Name, &ev.TargetVersion, &ev.Error); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func clearRunnerUpdateTx(ctx context.Context, tx pgx.Tx, runnerID uuid.UUID) error {
	_, err := tx.Exec(ctx, `
		UPDATE runners SET update_state = '', update_target_version = '',
			update_started_at = NULL, update_error = '',
			draining = CASE WHEN drain_reason = 'manual' THEN true ELSE false END,
			status = CASE WHEN drain_reason = 'manual' THEN 'draining'
			              WHEN status = 'draining' THEN 'online' ELSE status END,
			drain_reason = CASE WHEN drain_reason = 'manual' THEN 'manual' ELSE '' END
		WHERE id = $1`, runnerID)
	return err
}

// AdvanceRunnerUpdate runs one heartbeat step of the rolling rollout state
// machine. allowStart is only true when the runner opted in and auto_update is
// enabled; an already-active rollout still advances/drains/clears regardless.
// The label pool is self-hosted + OS/arch and at most one runner per pool may
// hold an active state (pending/draining/swapping/verifying) at a time.
func (s *Store) AdvanceRunnerUpdate(ctx context.Context, runnerID uuid.UUID,
	targetVersion string, allowStart bool, timeout time.Duration) (RunnerUpdateResult, error) {
	if timeout <= 0 {
		timeout = RunnerUpdateTimeout
	}
	var result RunnerUpdateResult
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)

	var orgID uuid.UUID
	var osName, arch string
	var labels []string
	err = tx.QueryRow(ctx, `SELECT org_id, os, arch, labels FROM runners WHERE id = $1`, runnerID).
		Scan(&orgID, &osName, &arch, &labels)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, ErrNotFound
	}
	if err != nil {
		return result, err
	}
	selfHosted := false
	for _, l := range labels {
		if l == "self-hosted" {
			selfHosted = true
			break
		}
	}
	poolKey := fmt.Sprintf("runner_update:%s:%s:%s:%t", orgID, osName, arch, selfHosted)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, poolKey); err != nil {
		return result, err
	}
	result.Expired, err = expireRunnerUpdatePoolTx(ctx, tx, orgID, osName, arch, selfHosted, timeout)
	if err != nil {
		return result, err
	}
	r, err := scanRunner(tx.QueryRow(ctx, `SELECT `+runnerCols+` FROM runners WHERE id = $1 FOR UPDATE`, runnerID))
	if err != nil {
		return result, err
	}
	result.State = r.UpdateState
	if r.UpdateState != "" {
		target := r.UpdateTargetVersion
		if target == "" {
			target = targetVersion
		}
		if runnerVersionsEqual(r.Version, target) {
			if err := clearRunnerUpdateTx(ctx, tx, runnerID); err != nil {
				return result, err
			}
			if err := tx.Commit(ctx); err != nil {
				return result, err
			}
			result.State = ""
			return result, nil
		}
	}

	activeJobs := func() (int, error) {
		var n int
		err := tx.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE runner_id = $1 AND status = 'in_progress'`, runnerID).Scan(&n)
		return n, err
	}
	setState := func(state string, started bool) error {
		_, err := tx.Exec(ctx, `
			UPDATE runners SET update_state = $2,
				update_target_version = COALESCE(NULLIF(update_target_version, ''), $3),
				update_started_at = CASE WHEN $4 THEN now() ELSE update_started_at END,
				update_error = '',
				draining = true, status = 'draining',
				drain_reason = CASE WHEN drain_reason = 'manual' THEN 'manual' ELSE 'update' END
			WHERE id = $1`, runnerID, state, targetVersion, started)
		return err
	}

	switch r.UpdateState {
	case "":
		// A paused or operator-drained runner is still safe to roll: entering
		// draining waits for any in-flight jobs before swapping, and a
		// drained runner must be able to converge instead of staying stuck on
		// the old binary forever (its manual drain reason is preserved).
		if !allowStart || targetVersion == "" || !update.Newer(r.Version, targetVersion) {
			break
		}
		var poolBusy bool
		err = tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM runners
				WHERE org_id = $1 AND os = $2 AND arch = $3
				  AND ('self-hosted' = ANY(labels)) = $4
				  AND id <> $5
				  AND update_state IN ('pending', 'draining', 'swapping', 'verifying')
			)`, orgID, osName, arch, selfHosted, runnerID).Scan(&poolBusy)
		if err != nil {
			return result, err
		}
		if poolBusy {
			break
		}
		n, err := activeJobs()
		if err != nil {
			return result, err
		}
		if n > 0 {
			if err := setState("draining", true); err != nil {
				return result, err
			}
			result.State = "draining"
			break
		}
		if err := setState("swapping", true); err != nil {
			return result, err
		}
		result.Offer, result.State = true, "swapping"
	case "pending", "draining":
		n, err := activeJobs()
		if err != nil {
			return result, err
		}
		if n == 0 {
			if err := setState("swapping", true); err != nil {
				return result, err
			}
			result.Offer, result.State = true, "swapping"
			break
		}
		if err := setState("draining", false); err != nil {
			return result, err
		}
		result.State = "draining"
	case "rollback", "failed":
		// Clear sticky failure/rollback automatically once a newer release
		// supersedes the failed target version so runners never wedge forever.
		if allowStart && targetVersion != "" && r.UpdateTargetVersion != "" &&
			update.Newer(r.UpdateTargetVersion, targetVersion) && update.Newer(r.Version, targetVersion) {
			if err := clearRunnerUpdateTx(ctx, tx, runnerID); err != nil {
				return result, err
			}
			result.State = ""
		}
	case "swapping", "verifying":
		// Active swap waits for the next heartbeat (or timeout sweep).
	}
	if err := tx.Commit(ctx); err != nil {
		return result, err
	}
	return result, nil
}

// ReportRunnerUpdate records the runner-side apply outcome. "failed" releases
// the pool lock with update_state='failed'; "applied" moves an in-flight swap
// to verifying until the first healthy heartbeat carrying the target version.
func (s *Store) ReportRunnerUpdate(ctx context.Context, runnerID uuid.UUID, state, version, errMsg string) error {
	switch state {
	case "failed":
		_, err := s.pool.Exec(ctx, `
			UPDATE runners SET update_state = 'failed',
				update_target_version = CASE WHEN $3 <> '' THEN $3 ELSE update_target_version END,
				update_started_at = COALESCE(update_started_at, now()),
				update_error = $2,
				draining = CASE WHEN drain_reason = 'manual' THEN true ELSE false END,
				status = CASE WHEN drain_reason = 'manual' THEN 'draining'
				              WHEN status = 'draining' THEN 'online' ELSE status END,
				drain_reason = CASE WHEN drain_reason = 'manual' THEN 'manual' ELSE '' END
			WHERE id = $1`, runnerID, errMsg, version)
		return err
	case "applied":
		_, err := s.pool.Exec(ctx, `
			UPDATE runners SET
				update_state = CASE WHEN update_state IN ('swapping', 'verifying') THEN 'verifying' ELSE update_state END,
				update_target_version = CASE WHEN update_target_version = '' AND $2 <> '' THEN $2 ELSE update_target_version END,
				update_started_at = COALESCE(update_started_at, now())
			WHERE id = $1`, runnerID, version)
		return err
	}
	return fmt.Errorf("unknown runner update state %q", state)
}
