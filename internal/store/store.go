// Package store is the PostgreSQL persistence layer. It uses pgx directly with
// explicit scans so every column that crosses the boundary is accounted for.
package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/exaring/otelpgx"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
)

type Store struct {
	pool *pgxpool.Pool
}

func Open(ctx context.Context, dsn string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	cfg.MaxConnLifetime = 30 * time.Minute
	cfg.MaxConnIdleTime = 5 * time.Minute
	cfg.MaxConns = 32
	// No-op until an OTLP endpoint is configured; then every query gets a span.
	cfg.ConnConfig.Tracer = otelpgx.NewTracer()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect database: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return &Store{pool: pool}, nil
}

func (s *Store) Close() { s.pool.Close() }

// Pool exposes the underlying pool for health checks.
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

// Migrate applies pending migrations. Runs are idempotent and serialized
// across replicas with a session-level advisory lock.
func (s *Store) Migrate(ctx context.Context, dsn string) error {
	return runMigrations(ctx, dsn)
}

type Org struct {
	ID        uuid.UUID `json:"id"`
	Slug      string    `json:"slug"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

type User struct {
	ID           uuid.UUID `json:"id"`
	Email        string    `json:"email"`
	Name         string    `json:"name"`
	PasswordHash string    `json:"-"`
	OrgID        uuid.UUID `json:"org_id"`
	Role         string    `json:"role"`
	CreatedAt    time.Time `json:"created_at"`
}

type Project struct {
	ID            uuid.UUID  `json:"id"`
	OrgID         uuid.UUID  `json:"org_id"`
	Slug          string     `json:"slug"`
	Name          string     `json:"name"`
	Provider      string     `json:"provider"`
	RepoFullName  string     `json:"repo_full_name"`
	RepoURL       string     `json:"repo_url"`
	DefaultBranch string     `json:"default_branch"`
	LocalPath     string     `json:"local_path"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	ArchivedAt    *time.Time `json:"archived_at"`
	Archived      bool       `json:"archived"`
}

type Workflow struct {
	ID        uuid.UUID `json:"id"`
	ProjectID uuid.UUID `json:"project_id"`
	Path      string    `json:"path"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// Disabled workflows keep their versions and history but no trigger can
	// start a run (webhook, schedule, dispatch, rerun).
	Disabled bool `json:"disabled"`
	// Diagnostics carries the latest version's compile diagnostics so the
	// UI can surface lint warnings (e.g. ghcr-token) outside sync results.
	Diagnostics json.RawMessage `json:"diagnostics,omitempty"`
}

type WorkflowVersion struct {
	ID          uuid.UUID       `json:"id"`
	WorkflowID  uuid.UUID       `json:"workflow_id"`
	CommitSHA   string          `json:"commit_sha"`
	Content     string          `json:"content"`
	Parsed      json.RawMessage `json:"parsed,omitempty"`
	Valid       bool            `json:"valid"`
	Diagnostics json.RawMessage `json:"diagnostics"`
	Deps        json.RawMessage `json:"deps"`
	// Trusted marks versions eligible as the canonical workflow definition —
	// default-branch syncs and pushes. Pull-request heads and ad-hoc dispatch
	// versions stay untrusted so they can never become the "latest" version
	// cron, prime or fallback triggers execute.
	Trusted   bool      `json:"trusted"`
	CreatedAt time.Time `json:"created_at"`
}

type Run struct {
	ID                uuid.UUID       `json:"id"`
	ProjectID         uuid.UUID       `json:"project_id"`
	WorkflowID        uuid.UUID       `json:"workflow_id"`
	WorkflowVersionID uuid.UUID       `json:"workflow_version_id"`
	RunNumber         int             `json:"run_number"`
	Event             string          `json:"event"`
	Ref               string          `json:"ref"`
	SHA               string          `json:"sha"`
	CommitMessage     string          `json:"commit_message"`
	Actor             string          `json:"actor"`
	Status            string          `json:"status"`
	Conclusion        string          `json:"conclusion"`
	TrustLevel        string          `json:"trust_level"`
	Source            json.RawMessage `json:"source"`
	ConcurrencyGroup  string          `json:"concurrency_group"`
	StartedAt         *time.Time      `json:"started_at"`
	CompletedAt       *time.Time      `json:"completed_at"`
	CreatedAt         time.Time       `json:"created_at"`
	// ClearedAt hides the run from default lists (rerun of a cancelled run,
	// or an explicit clear). The row and its history remain.
	ClearedAt *time.Time `json:"cleared_at,omitempty"`
	// Classification rolls up the first failed job's classification so a
	// runs list can name the failure mode without loading every job.
	Classification string `json:"classification,omitempty"`
	// Joined fields.
	WorkflowName string `json:"workflow_name"`
	WorkflowPath string `json:"workflow_path"`
	ProjectSlug  string `json:"project_slug"`
	ProjectName  string `json:"project_name"`
	// OrgID is the owning org, joined from projects. Internal only —
	// handlers compare it against the caller's org for tenant isolation.
	OrgID uuid.UUID `json:"-"`
}

type Job struct {
	ID              uuid.UUID       `json:"id"`
	RunID           uuid.UUID       `json:"run_id"`
	JobKey          string          `json:"job_key"`
	Key             string          `json:"key"`
	Name            string          `json:"name"`
	Status          string          `json:"status"`
	Conclusion      string          `json:"conclusion"`
	Needs           []string        `json:"needs"`
	RunsOn          []string        `json:"runs_on"`
	Image           string          `json:"image"`
	Matrix          json.RawMessage `json:"matrix"`
	Env             json.RawMessage `json:"env"`
	IfCondition     string          `json:"if_condition"`
	TimeoutSeconds  int             `json:"timeout_seconds"`
	ContinueOnError bool            `json:"continue_on_error"`
	FailFast        bool            `json:"fail_fast"`
	Priority        int             `json:"priority"`
	Attempt         int             `json:"attempt"`
	RunnerID        *uuid.UUID      `json:"runner_id"`
	RunnerName      string          `json:"runner_name"`
	// RunnerVersion is the version the claiming runner reported at claim
	// time — historical runs keep it after the runner self-updates (#413).
	RunnerVersion string `json:"runner_version"`
	// ConfigWarnings lists secrets.*/vars.* references that resolved to
	// nothing at claim time ("secrets:FOO", "vars:BAR").
	ConfigWarnings []string `json:"config_warnings,omitempty"`
	// DynamicMatrixExpr and DynamicMatrixSpec carry the runtime matrix
	// template on the single waiting placeholder row before expansion.
	DynamicMatrixExpr string          `json:"-"`
	DynamicMatrixSpec json.RawMessage `json:"-"`
	// MaxParallel and MatrixGroup enforce strategy.max-parallel over matrix
	// siblings sharing (run_id, matrix_group). ConcurrencyGroup and
	// CancelInProgress are the resolved job-level jobs.<id>.concurrency values;
	// the raw templates remain for reruns.
	MaxParallel           int             `json:"max_parallel,omitempty"`
	MatrixGroup           string          `json:"matrix_group,omitempty"`
	ConcurrencyGroup      string          `json:"concurrency_group,omitempty"`
	CancelInProgress      bool            `json:"cancel_in_progress,omitempty"`
	ConcurrencyGroupExpr  string          `json:"-"`
	ConcurrencyCancelExpr string          `json:"-"`
	Boundary              bool            `json:"-"`
	QueuedAt              time.Time       `json:"queued_at"`
	StartedAt             *time.Time      `json:"started_at"`
	CompletedAt           *time.Time      `json:"completed_at"`
	LeaseExpiresAt        *time.Time      `json:"lease_expires_at"`
	Error                 string          `json:"error"`
	Outputs               json.RawMessage `json:"outputs"`
	OutputsSpec           json.RawMessage `json:"outputs_spec"`
	Inputs                json.RawMessage `json:"inputs"`
	Services              json.RawMessage `json:"services"`
	// Permissions is the job's GitHub Actions permissions ceiling, used to
	// scope the per-run GITHUB_TOKEN at claim time.
	Permissions    json.RawMessage `json:"permissions"`
	Environment    string          `json:"environment"`
	EnvironmentURL string          `json:"environment_url"`
	// Metrics holds per-job container resource peaks written by the runner
	// at finish (cpu_pct_peak, mem_bytes_peak); '{}' for host executors and
	// jobs finished before the runner sampled (#134).
	Metrics json.RawMessage `json:"metrics"`
	// Classification is the rolled-up failure class: the first failed
	// step's diagnosis kind, or a class derived from the job error for
	// prepare-phase failures that never reached a step.
	Classification string `json:"classification"`
	// MemBoostFactor is the OOM-retry memory multiplier (1 = none, 1.5x
	// capped at 2x); internal scheduling state, sent only to the claiming
	// runner payload where the host ceiling and trust gate still apply.
	MemBoostFactor      float64 `json:"-"`
	EstCPUMilli         int     `json:"est_cpu_milli,omitempty"`
	EstMemBytes         int64   `json:"est_mem_bytes,omitempty"`
	ResourceClass       string  `json:"resource_class,omitempty"`
	CriticalPathSeconds float64 `json:"critical_path_seconds,omitempty"`
	// QueueReason is advisory, computed at read time (never stored): why a
	// queued job cannot be claimed, e.g. no online runner matches runs-on.
	QueueReason string `json:"queue_reason,omitempty"`
	Steps       []Step `json:"steps,omitempty"`
}

// InputsMap decodes the job's workflow_call inputs.
func (j Job) InputsMap() (map[string]string, error) {
	out := map[string]string{}
	if len(j.Inputs) == 0 {
		return out, nil
	}
	err := json.Unmarshal(j.Inputs, &out)
	return out, err
}

// HasDynamicMatrix reports whether the job row is an unexpanded dynamic
// matrix placeholder awaiting evaluation in AdvanceRun.
func (j Job) HasDynamicMatrix() bool {
	spec := strings.TrimSpace(string(j.DynamicMatrixSpec))
	return spec != "" && spec != "{}" && spec != "null"
}

// EnvMap decodes the job environment.
func (j Job) EnvMap() (map[string]string, error) {
	out := map[string]string{}
	if len(j.Env) == 0 || string(j.Env) == "{}" {
		return out, nil
	}
	if err := json.Unmarshal(j.Env, &out); err != nil {
		return nil, err
	}
	return out, nil
}

type Step struct {
	ID          uuid.UUID       `json:"id"`
	JobID       uuid.UUID       `json:"job_id"`
	Number      int             `json:"number"`
	Key         string          `json:"key"`
	Name        string          `json:"name"`
	Status      string          `json:"status"`
	Conclusion  string          `json:"conclusion"`
	ExitCode    *int            `json:"exit_code"`
	StartedAt   *time.Time      `json:"started_at"`
	CompletedAt *time.Time      `json:"completed_at"`
	Spec        json.RawMessage `json:"spec,omitempty"`
	LogRef      string          `json:"-"`
	LogBytes    int64           `json:"log_bytes"`
	Diagnosis   json.RawMessage `json:"diagnosis,omitempty"`
	Annotations json.RawMessage `json:"annotations,omitempty"`
	SummaryRef  string          `json:"-"`
	HasSummary  bool            `json:"has_summary"`
}

type Runner struct {
	ID          uuid.UUID `json:"id"`
	OrgID       uuid.UUID `json:"org_id"`
	Name        string    `json:"name"`
	Hostname    string    `json:"hostname"`
	OS          string    `json:"os"`
	Arch        string    `json:"arch"`
	CPUs        int       `json:"cpus"`
	MemoryBytes int64     `json:"memory_bytes"`
	DiskBytes   int64     `json:"disk_bytes"`
	Labels      []string  `json:"labels"`
	Version     string    `json:"version"`
	Status      string    `json:"status"`
	Draining    bool      `json:"draining"`
	// DrainReason explains why the runner is draining: "manual" (operator) or
	// "update" (rolling self-update); "" when not draining.
	DrainReason string `json:"drain_reason"`
	// AutoUpdate is the server-side self-update opt-in — settable via API/CLI
	// independent of the runner's local KERN_RUNNER_UPDATE env flag.
	AutoUpdate bool `json:"auto_update"`
	// WakeOnDemand marks the runner's host as safe for an external scaler
	// (deployments/vm-scaler.sh) to power on for queued work. Advisory only.
	WakeOnDemand bool `json:"wake_on_demand"`
	// ClaimsPaused carries the runner's live claim-gate reasons
	// (disk,memory,overload; '' = claiming normally), reported on each
	// heartbeat so a gated runner stops reading as merely idle.
	ClaimsPaused string `json:"claims_paused"`
	// Concurrency is the runner's worker-slot count as reported at
	// register/heartbeat time; defaults to 1 for pre-#372 runners.
	Concurrency     int        `json:"concurrency"`
	Ephemeral       bool       `json:"ephemeral"`
	LastHeartbeatAt *time.Time `json:"last_heartbeat_at"`
	CPUPercent      *float64   `json:"cpu_percent"`
	MemUsedBytes    *int64     `json:"mem_used_bytes"`
	DiskFreeBytes   *int64     `json:"disk_free_bytes"`
	MetricsAt       *time.Time `json:"metrics_at"`
	GeoLat          *float64   `json:"geo_lat"`
	GeoLng          *float64   `json:"geo_lng"`
	GeoCity         string     `json:"geo_city"`
	GeoCountry      string     `json:"geo_country"`
	GeoSource       string     `json:"geo_source"`
	GeoIP           string     `json:"geo_ip"`
	GeoUpdatedAt    *time.Time `json:"geo_updated_at"`
	// Executor is the job execution substrate: "docker" (container, default)
	// or "host" (local processes — trusted trust tiers only).
	Executor string `json:"executor"`
	// MissingTools is the host executor's drift report against the org's
	// declared toolset: the tool names absent from its PATH. Nil means the
	// runner never reported (docker executor or pre-toolset agent);
	// empty-but-set means the check ran and found nothing.
	MissingTools []string `json:"missing_tools"`
	// Icon is an operator-set glyph: an emoji or an image URL/path. Empty
	// renders the default marker.
	Icon string `json:"icon"`
	// Env is the operator-managed env override map delivered on heartbeat
	// and merged into unrestricted jobs' base env — app-set values win over
	// container and env-file defaults.
	Env map[string]string `json:"env"`
	// DiskAlerted latches while the runner's free-space sample sits below
	// the org's disk_alert_pct threshold — one audit event per episode.
	DiskAlerted bool      `json:"disk_alerted"`
	CreatedAt   time.Time `json:"created_at"`
	// Rollout state for DB-backed rolling self-updates (R5.1): '' idle,
	// pending/draining/swapping/verifying in flight, rollback/failed terminal
	// until the runner reports the target version or an operator resets it.
	UpdateState         string          `json:"update_state"`
	UpdateTargetVersion string          `json:"update_target_version"`
	UpdateStartedAt     *time.Time      `json:"update_started_at"`
	UpdateError         string          `json:"update_error"`
	HostGroup           string          `json:"host_group,omitempty"`
	HostCPUBudget       int             `json:"host_cpu_budget,omitempty"`
	HostMemBudgetBytes  int64           `json:"host_mem_budget_bytes,omitempty"`
	Capabilities        json.RawMessage `json:"capabilities,omitempty"`
}

// HostMetrics is the live utilization snapshot a runner sends with each
// heartbeat. Pointer fields let the server distinguish "not reported" from 0.
type HostMetrics struct {
	MemoryBytes   int64    `json:"memory_bytes"`
	CPUPercent    *float64 `json:"cpu_percent"`
	MemUsedBytes  *int64   `json:"mem_used_bytes"`
	DiskFreeBytes *int64   `json:"disk_free_bytes"`
	DiskBytes     *int64   `json:"disk_bytes"`
	Version       string   `json:"version"`
	// ClaimsPaused is the runner's live claim-gate state: '' while claiming,
	// comma-joined engaged gates (disk,memory,overload) otherwise.
	ClaimsPaused string `json:"claims_paused"`
	// Labels is the runner's advertised label set — nil means "not
	// reported" (pre-label-sync runner), and the store keeps the row's
	// existing labels.
	Labels []string `json:"labels"`
	// MissingTools carries the host executor's toolset drift list — nil
	// means "not reporting" and the column is left alone; an empty slice
	// clears recorded drift.
	MissingTools *[]string `json:"missing_tools"`
	// Concurrency reports the runner's configured worker slots so the
	// claim query can compare free slots rather than raw job counts. Nil
	// leaves the column untouched (pre-#372 runner).
	Concurrency        *int            `json:"concurrency,omitempty"`
	HostGroup          *string         `json:"host_group,omitempty"`
	HostCPUBudget      *int            `json:"host_cpu_budget,omitempty"`
	HostMemBudgetBytes *int64          `json:"host_mem_budget_bytes,omitempty"`
	Capabilities       json.RawMessage `json:"capabilities,omitempty"`
}

type Secret struct {
	ID            uuid.UUID  `json:"id"`
	OrgID         uuid.UUID  `json:"org_id"`
	ProjectID     *uuid.UUID `json:"project_id"`
	EnvironmentID *uuid.UUID `json:"environment_id"`
	Name          string     `json:"name"`
	Ciphertext    []byte     `json:"-"`
	Nonce         []byte     `json:"-"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

type Overview struct {
	RunsTotal       int64      `json:"runs_total"`
	RunsSuccess     int64      `json:"runs_success"`
	RunsFailure     int64      `json:"runs_failure"`
	RunsActive      int64      `json:"runs_active"`
	JobsQueued      int64      `json:"jobs_queued"`
	JobsRunning     int64      `json:"jobs_running"`
	RunnersOnline   int64      `json:"runners_online"`
	RunnersTotal    int64      `json:"runners_total"`
	AvgQueueSeconds float64    `json:"avg_queue_seconds"`
	AvgRunSeconds   float64    `json:"avg_run_seconds"`
	P95QueueSeconds float64    `json:"p95_queue_seconds"`
	LastRunAt       *time.Time `json:"last_run_at"`
}

// page applies limit/offset bounds shared by list queries.
func page(limit, offset int) (int, int) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

func nullableUUID(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}
