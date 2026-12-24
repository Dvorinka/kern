package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ErrNotReviewer is returned when the caller is outside the environment's
// reviewer list. An empty list means any org member. Owners and admins bypass
// the list so a rule cannot deadlock the org.
var ErrNotReviewer = errors.New("not a reviewer for this environment")

// Environment is a deployment target. When protected, its rules can require
// named reviewers, a wait, and a branch pattern before a job may run.
type Environment struct {
	ID                uuid.UUID `json:"id"`
	ProjectID         uuid.UUID `json:"project_id"`
	Name              string    `json:"name"`
	Protected         bool      `json:"protected"`
	RequiredApprovals int       `json:"required_approvals"`
	Reviewers         []string  `json:"reviewers"`
	ReviewerEmails    []string  `json:"reviewer_emails"`
	WaitMinutes       int       `json:"wait_minutes"`
	BranchPolicy      string    `json:"branch_policy"`
	BranchPatterns    []string  `json:"branch_patterns"`
	CreatedAt         time.Time `json:"created_at"`
}

// EnvironmentInput is the full protection rule written by PutEnvironment.
// Omitted slices are stored empty; BranchPolicy defaults to "all".
type EnvironmentInput struct {
	Protected         bool
	RequiredApprovals int
	Reviewers         []string
	WaitMinutes       int
	BranchPolicy      string
	BranchPatterns    []string
}

func (in EnvironmentInput) normalized() EnvironmentInput {
	if in.Reviewers == nil {
		in.Reviewers = []string{}
	}
	if in.BranchPatterns == nil {
		in.BranchPatterns = []string{}
	}
	if in.BranchPolicy == "" {
		in.BranchPolicy = "all"
	}
	return in
}

func scanEnvironment(row pgx.Row) (Environment, error) {
	var e Environment
	err := row.Scan(
		&e.ID, &e.ProjectID, &e.Name, &e.Protected, &e.RequiredApprovals,
		&e.Reviewers, &e.ReviewerEmails, &e.WaitMinutes, &e.BranchPolicy, &e.BranchPatterns,
		&e.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Environment{}, ErrNotFound
	}
	if err != nil {
		return Environment{}, err
	}
	if e.Reviewers == nil {
		e.Reviewers = []string{}
	}
	if e.ReviewerEmails == nil {
		e.ReviewerEmails = []string{}
	}
	if e.BranchPatterns == nil {
		e.BranchPatterns = []string{}
	}
	return e, nil
}

const envCols = `id, project_id, name, protected, required_approvals, reviewers,
	COALESCE((SELECT array_agg(u.email ORDER BY u.email) FROM users u WHERE u.id::text = ANY(environments.reviewers)), '{}'),
	wait_minutes, branch_policy, branch_patterns, created_at`

const envSelect = `SELECT ` + envCols + ` FROM environments`

// EnsureEnvironment returns the named environment, creating it unprotected on
// first use. The conflict update does not touch protection rules.
func (s *Store) EnsureEnvironment(ctx context.Context, projectID uuid.UUID, name string) (Environment, error) {
	return scanEnvironment(s.pool.QueryRow(ctx, `
		INSERT INTO environments (project_id, name)
		VALUES ($1, $2)
		ON CONFLICT (project_id, name) DO UPDATE SET name = EXCLUDED.name
		RETURNING `+envCols, projectID, name))
}

// Environment returns the named environment or ErrNotFound.
func (s *Store) Environment(ctx context.Context, projectID uuid.UUID, name string) (Environment, error) {
	return scanEnvironment(s.pool.QueryRow(ctx, envSelect+`
		WHERE project_id = $1 AND name = $2`, projectID, name))
}

func (s *Store) ListEnvironments(ctx context.Context, projectID uuid.UUID) ([]Environment, error) {
	rows, err := s.pool.Query(ctx, envSelect+` WHERE project_id = $1 ORDER BY name`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Environment{}
	for rows.Next() {
		e, err := scanEnvironment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// PutEnvironment upserts the full protection rule for a named environment.
func (s *Store) PutEnvironment(ctx context.Context, projectID uuid.UUID, name string, in EnvironmentInput) (Environment, error) {
	in = in.normalized()
	return scanEnvironment(s.pool.QueryRow(ctx, `
		INSERT INTO environments (
			project_id, name, protected, required_approvals,
			reviewers, wait_minutes, branch_policy, branch_patterns)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (project_id, name) DO UPDATE SET
			protected = EXCLUDED.protected,
			required_approvals = EXCLUDED.required_approvals,
			reviewers = EXCLUDED.reviewers,
			wait_minutes = EXCLUDED.wait_minutes,
			branch_policy = EXCLUDED.branch_policy,
			branch_patterns = EXCLUDED.branch_patterns
		RETURNING `+envCols,
		projectID, name, in.Protected, in.RequiredApprovals,
		in.Reviewers, in.WaitMinutes, in.BranchPolicy, in.BranchPatterns))
}

func (s *Store) DeleteEnvironment(ctx context.Context, projectID uuid.UUID, name string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM environments WHERE project_id = $1 AND name = $2`, projectID, name)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// RefBranch strips the Git ref prefix so a pattern can name the branch.
func RefBranch(ref string) string {
	ref = strings.TrimPrefix(ref, "refs/heads/")
	return strings.TrimPrefix(ref, "refs/tags/")
}

// BranchAllowed reports whether ref may deploy under the policy.
// policy "all" allows everything. "selected" matches path patterns against
// the short branch name and the full ref. * does not cross /.
func BranchAllowed(policy string, patterns []string, ref string) bool {
	if policy != "selected" {
		return true
	}
	name := RefBranch(ref)
	for _, p := range patterns {
		if ok, err := path.Match(p, name); err == nil && ok {
			return true
		}
		if ok, err := path.Match(p, ref); err == nil && ok {
			return true
		}
	}
	return false
}

// Holds reports whether a protected environment parks the job before a runner
// may claim it. A branch pattern alone does not park: a denied ref fails the job.
func (e Environment) Holds() bool {
	return e.Protected && (e.RequiredApprovals > 0 || e.WaitMinutes > 0)
}

// Approval records one user's sign-off on a deployment.
type Approval struct {
	UserID uuid.UUID `json:"user_id"`
	Email  string    `json:"email"`
	At     time.Time `json:"at"`
}

// Deployment records a job's use of an environment.
type Deployment struct {
	ID              uuid.UUID       `json:"id"`
	ProjectID       uuid.UUID       `json:"project_id"`
	EnvironmentID   uuid.UUID       `json:"environment_id"`
	EnvironmentName string          `json:"environment_name"`
	RunID           uuid.UUID       `json:"run_id"`
	JobID           uuid.UUID       `json:"job_id"`
	Ref             string          `json:"ref"`
	SHA             string          `json:"sha"`
	Status          string          `json:"status"`
	URL             string          `json:"url"`
	Approvals       json.RawMessage `json:"approvals"`
	Required        int             `json:"required_approvals"`
	ReviewerEmails  []string        `json:"reviewer_emails"`
	WaitUntil       *time.Time      `json:"wait_until"`
	RunNumber       int             `json:"run_number"`
	ProjectSlug     string          `json:"project_slug"`
	JobName         string          `json:"job_name"`
	CreatedAt       time.Time       `json:"created_at"`
	CompletedAt     *time.Time      `json:"completed_at"`
	// GitHubDeploymentID is the linked GitHub Deployment row; nil until the
	// first successful sync.
	GitHubDeploymentID *int64 `json:"github_deployment_id,omitempty"`
	// PreviewURL is internal state stored in deployment metadata (never
	// returned in JSON): the active preview capability URL, if any.
	PreviewURL string `json:"-"`
	// PreviousDeploymentID links to the deployment that preceded this one in
	// the same environment, forming the history timeline.
	PreviousDeploymentID *uuid.UUID `json:"previous_deployment_id"`
	// RollbackOf identifies the deployment this rollback run reverts.
	RollbackOf *uuid.UUID `json:"rollback_of"`
	// PromotedFromEnv names the source environment when a deployment was
	// promoted into this one.
	PromotedFromEnv      string     `json:"promoted_from_env"`
	HealthURL            string     `json:"health_url"`
	HealthStatus         string     `json:"health_status"`
	HealthTimeoutSeconds int        `json:"health_timeout_seconds"`
	HealthExpectedStatus int        `json:"health_expected_status"`
	HealthCheckedAt      *time.Time `json:"health_checked_at"`
	HealthDetail         string     `json:"health_detail"`
}

// DeploymentOptions carries lineage, promotion and health-check metadata for a
// new deployment. Zero values keep the previous behavior (no lineage apart
// from the automatic previous_deployment_id, no health check).
type DeploymentOptions struct {
	PreviousDeploymentID *uuid.UUID
	RollbackOf           *uuid.UUID
	PromotedFromEnv      string
	HealthURL            string
	HealthTimeoutSeconds int
	HealthExpectedStatus int
}

const deploymentSelect = `
	SELECT d.id, d.project_id, d.environment_id, e.name, d.run_id, d.job_id,
	       d.ref, d.sha, d.status, d.url, d.approvals, e.required_approvals,
	       COALESCE((SELECT array_agg(u.email ORDER BY u.email) FROM users u WHERE u.id::text = ANY(e.reviewers)), '{}'),
	       d.wait_until,
	       r.run_number, p.slug, j.name, d.created_at, d.completed_at,
	       d.github_deployment_id, COALESCE(d.metadata->>'preview_url', ''),
	       d.previous_deployment_id, d.rollback_of, d.promoted_from_env,
	       d.health_url, d.health_status, d.health_timeout_seconds,
	       d.health_expected_status, d.health_checked_at, d.health_detail
	FROM deployments d
	JOIN environments e ON e.id = d.environment_id
	JOIN workflow_runs r ON r.id = d.run_id
	JOIN projects p ON p.id = d.project_id
	JOIN jobs j ON j.id = d.job_id`

func scanDeployment(row pgx.Row) (Deployment, error) {
	var d Deployment
	err := row.Scan(&d.ID, &d.ProjectID, &d.EnvironmentID, &d.EnvironmentName, &d.RunID, &d.JobID,
		&d.Ref, &d.SHA, &d.Status, &d.URL, &d.Approvals, &d.Required, &d.ReviewerEmails, &d.WaitUntil,
		&d.RunNumber, &d.ProjectSlug, &d.JobName, &d.CreatedAt, &d.CompletedAt,
		&d.GitHubDeploymentID, &d.PreviewURL,
		&d.PreviousDeploymentID, &d.RollbackOf, &d.PromotedFromEnv,
		&d.HealthURL, &d.HealthStatus, &d.HealthTimeoutSeconds,
		&d.HealthExpectedStatus, &d.HealthCheckedAt, &d.HealthDetail)
	if errors.Is(err, pgx.ErrNoRows) {
		return Deployment{}, ErrNotFound
	}
	if err != nil {
		return Deployment{}, err
	}
	if d.ReviewerEmails == nil {
		d.ReviewerEmails = []string{}
	}
	if d.HealthTimeoutSeconds <= 0 {
		d.HealthTimeoutSeconds = 10
	}
	if d.HealthExpectedStatus <= 0 {
		d.HealthExpectedStatus = 200
	}
	return d, nil
}

// CreateDeployment records a queued deployment for a job that named an
// environment. waitUntil is the absolute time the wait rule expires; nil
// means there is no wait. Called once, before the job parks or queues.
func (s *Store) CreateDeployment(ctx context.Context, projectID, envID, runID, jobID uuid.UUID, ref, sha, url string, waitUntil *time.Time) (Deployment, error) {
	return s.CreateDeploymentWithMeta(ctx, projectID, envID, runID, jobID, ref, sha, url, waitUntil, DeploymentOptions{})
}

// CreateDeploymentWithMeta is CreateDeployment plus lineage, promotion and
// health-check metadata. previous_deployment_id defaults to the newest
// deployment already recorded for the same environment.
func (s *Store) CreateDeploymentWithMeta(ctx context.Context, projectID, envID, runID, jobID uuid.UUID, ref, sha, url string, waitUntil *time.Time, opts DeploymentOptions) (Deployment, error) {
	if opts.HealthTimeoutSeconds <= 0 {
		opts.HealthTimeoutSeconds = 10
	}
	if opts.HealthTimeoutSeconds > 120 {
		opts.HealthTimeoutSeconds = 120
	}
	if opts.HealthExpectedStatus <= 0 {
		opts.HealthExpectedStatus = 200
	}
	if opts.HealthExpectedStatus < 100 || opts.HealthExpectedStatus > 599 {
		return Deployment{}, fmt.Errorf("health_expected_status must be between 100 and 599")
	}
	var id uuid.UUID
	err := s.pool.QueryRow(ctx, `
		INSERT INTO deployments (
			project_id, environment_id, run_id, job_id, ref, sha, status, url, wait_until,
			previous_deployment_id, rollback_of, promoted_from_env,
			health_url, health_timeout_seconds, health_expected_status)
		VALUES ($1, $2, $3, $4, $5, $6, 'queued', $7, $8,
			COALESCE($9::uuid, (SELECT id FROM deployments WHERE environment_id = $2 ORDER BY created_at DESC, id DESC LIMIT 1)),
			$10, $11, $12, $13, $14)
		RETURNING id`,
		projectID, envID, runID, jobID, ref, sha, url, waitUntil,
		opts.PreviousDeploymentID, opts.RollbackOf, opts.PromotedFromEnv,
		opts.HealthURL, opts.HealthTimeoutSeconds, opts.HealthExpectedStatus).Scan(&id)
	if err != nil {
		return Deployment{}, err
	}
	return s.deployment(ctx, id)
}

func (s *Store) deployment(ctx context.Context, id uuid.UUID) (Deployment, error) {
	return scanDeployment(s.pool.QueryRow(ctx, deploymentSelect+` WHERE d.id = $1`, id))
}

// DeploymentForJob returns the newest deployment of a job. One row per job
// keeps approvals anchored across the wait.
func (s *Store) DeploymentForJob(ctx context.Context, jobID uuid.UUID) (Deployment, error) {
	return scanDeployment(s.pool.QueryRow(ctx, deploymentSelect+`
		WHERE d.job_id = $1 ORDER BY d.created_at DESC LIMIT 1`, jobID))
}

func (s *Store) DeploymentsForRun(ctx context.Context, runID uuid.UUID) ([]Deployment, error) {
	return s.scanDeployments(s.pool.Query(ctx, deploymentSelect+`
		WHERE d.run_id = $1 ORDER BY d.created_at`, runID))
}

func (s *Store) ListDeployments(ctx context.Context, orgID uuid.UUID, projectID *uuid.UUID, limit int) ([]Deployment, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	return s.scanDeployments(s.pool.Query(ctx, deploymentSelect+`
		WHERE p.org_id = $1 AND ($2::uuid IS NULL OR d.project_id = $2)
		ORDER BY d.created_at DESC LIMIT $3`, orgID, projectID, limit))
}

// DeploymentInOrg resolves one deployment scoped to the caller's org.
// Foreign or unknown ids both return ErrNotFound.
func (s *Store) DeploymentInOrg(ctx context.Context, orgID, id uuid.UUID) (Deployment, error) {
	return scanDeployment(s.pool.QueryRow(ctx, deploymentSelect+`
		WHERE d.id = $1 AND p.org_id = $2`, id, orgID))
}

// LastGreenDeploymentBefore returns the most recent successful deployment in
// the same environment recorded at or before the reference deployment, never
// the reference itself. Used as the rollback target.
func (s *Store) LastGreenDeploymentBefore(ctx context.Context, orgID, envID, excludeID uuid.UUID, before time.Time) (Deployment, error) {
	return scanDeployment(s.pool.QueryRow(ctx, deploymentSelect+`
		WHERE p.org_id = $1 AND d.environment_id = $2 AND d.status = 'success'
		  AND d.id <> $3 AND d.created_at <= $4
		ORDER BY d.created_at DESC, d.id DESC LIMIT 1`,
		orgID, envID, excludeID, before))
}

// LatestGreenDeploymentInEnvironment returns the newest successful deployment
// in one environment, optionally restricted to a commit SHA. Promotion uses
// it to pick the source deployment when no run id is supplied.
func (s *Store) LatestGreenDeploymentInEnvironment(ctx context.Context, orgID, envID uuid.UUID, sha string) (Deployment, error) {
	return scanDeployment(s.pool.QueryRow(ctx, deploymentSelect+`
		WHERE p.org_id = $1 AND d.environment_id = $2 AND d.status = 'success'
		  AND ($3 = '' OR d.sha = $3)
		ORDER BY d.created_at DESC, d.id DESC LIMIT 1`,
		orgID, envID, sha))
}

// DeploymentForRunEnv resolves one run's deployment in a specific environment
// inside the caller's org, newest first. Foreign or unknown rows return
// ErrNotFound.
func (s *Store) DeploymentForRunEnv(ctx context.Context, orgID, runID, envID uuid.UUID) (Deployment, error) {
	return scanDeployment(s.pool.QueryRow(ctx, deploymentSelect+`
		WHERE p.org_id = $1 AND d.run_id = $2 AND d.environment_id = $3
		ORDER BY d.created_at DESC, d.id DESC LIMIT 1`,
		orgID, runID, envID))
}

// MarkDeploymentRolledBack retires a successful deployment that a rollback
// replaced. Other statuses are left untouched.
func (s *Store) MarkDeploymentRolledBack(ctx context.Context, orgID, id uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE deployments d SET status = 'rolled_back', completed_at = COALESCE(d.completed_at, now())
		FROM projects p
		WHERE d.id = $1 AND d.project_id = p.id AND p.org_id = $2
		  AND d.status = 'success'`, id, orgID)
	return err
}

// BeginDeploymentHealthCheck claims a successful deployment's health check by
// moving it from unset to pending. Returns false when no check is due (no
// health_url, not successful, already checked, or another worker claimed it).
func (s *Store) BeginDeploymentHealthCheck(ctx context.Context, id uuid.UUID) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE deployments
		SET health_status = 'pending', health_checked_at = now(), health_detail = ''
		WHERE id = $1 AND status = 'success' AND health_url <> '' AND health_status = ''`, id)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// SetDeploymentHealth records the terminal health-check result.
func (s *Store) SetDeploymentHealth(ctx context.Context, id uuid.UUID, status, detail string) error {
	if status != "healthy" && status != "unhealthy" {
		return fmt.Errorf("invalid deployment health status %q", status)
	}
	if len(detail) > 1024 {
		detail = detail[:1024]
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE deployments
		SET health_status = $2, health_checked_at = now(), health_detail = $3
		WHERE id = $1`, id, status, detail)
	return err
}

// WorkflowVersionForEnvironment resolves the newest trusted, valid, enabled
// workflow version in the project whose compiled plan contains a job that
// deploys to envName. Promotion and rollback use it when the source run's own
// workflow does not contain a target-environment job.
func (s *Store) WorkflowVersionForEnvironment(ctx context.Context, projectID uuid.UUID, envName string) (Workflow, WorkflowVersion, error) {
	var w Workflow
	var v WorkflowVersion
	err := s.pool.QueryRow(ctx, `
		SELECT w.id, w.project_id, w.path, w.name, w.created_at, w.updated_at, w.disabled,
		       v.id, v.workflow_id, v.commit_sha,
		       CASE WHEN v.content_sha256 <> '' THEN b.content ELSE v.content END,
		       CASE WHEN v.content_sha256 <> '' THEN b.parsed ELSE v.parsed END,
		       v.valid, v.diagnostics, v.trusted, v.created_at
		FROM workflows w
		JOIN LATERAL (
			SELECT * FROM workflow_versions vv
			WHERE vv.workflow_id = w.id AND vv.trusted AND vv.valid
			ORDER BY vv.created_at DESC LIMIT 1
		) v ON true
		LEFT JOIN workflow_version_bodies b ON b.content_sha256 = v.content_sha256 AND v.content_sha256 <> ''
		WHERE w.project_id = $1 AND NOT w.disabled
		  AND EXISTS (
			SELECT 1 FROM jsonb_array_elements(
				COALESCE(CASE WHEN v.content_sha256 <> '' THEN b.parsed ELSE v.parsed END, '{}'::jsonb) -> 'jobs'
			) j WHERE j->>'environment' = $2
		  )
		ORDER BY v.created_at DESC LIMIT 1`, projectID, envName).
		Scan(&w.ID, &w.ProjectID, &w.Path, &w.Name, &w.CreatedAt, &w.UpdatedAt, &w.Disabled,
			&v.ID, &v.WorkflowID, &v.CommitSHA, &v.Content, &v.Parsed, &v.Valid,
			&v.Diagnostics, &v.Trusted, &v.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Workflow{}, WorkflowVersion{}, ErrNotFound
	}
	return w, v, err
}

func (s *Store) scanDeployments(rows pgx.Rows, err error) ([]Deployment, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Deployment{}
	for rows.Next() {
		d, err := scanDeployment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func reviewerAllowed(reviewers []string, userID uuid.UUID, role string) bool {
	if role == "owner" || role == "admin" {
		return true
	}
	if len(reviewers) == 0 {
		return true
	}
	id := userID.String()
	for _, r := range reviewers {
		if r == id {
			return true
		}
	}
	return false
}

// ApproveDeployment records the user's approval. The job is released only
// when the approval count is met and the wait, if any, has elapsed.
func (s *Store) ApproveDeployment(ctx context.Context, orgID, jobID, userID uuid.UUID, email, role string) (Deployment, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Deployment{}, false, err
	}
	defer tx.Rollback(ctx)

	var pendingCheck int
	if err := tx.QueryRow(ctx, `
		SELECT 1 FROM jobs j
		JOIN workflow_runs r ON r.id = j.run_id
		JOIN projects p ON p.id = r.project_id
		WHERE j.id = $1 AND p.org_id = $2`, jobID, orgID).Scan(&pendingCheck); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Deployment{}, false, ErrNotFound
		}
		return Deployment{}, false, err
	}
	var depID uuid.UUID
	var approvals json.RawMessage
	var required int
	var reviewers []string
	var waitUntil *time.Time
	err = tx.QueryRow(ctx, `
		SELECT d.id, d.approvals, e.required_approvals, e.reviewers, d.wait_until
		FROM deployments d
		JOIN environments e ON e.id = d.environment_id
		JOIN jobs j ON j.id = d.job_id
		JOIN workflow_runs r ON r.id = j.run_id
		JOIN projects p ON p.id = r.project_id
		WHERE d.job_id = $1 AND p.org_id = $2 AND d.status = 'queued' AND j.status = 'waiting_approval'
		ORDER BY d.created_at DESC LIMIT 1
		FOR UPDATE OF d`, jobID, orgID).Scan(&depID, &approvals, &required, &reviewers, &waitUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return Deployment{}, false, fmt.Errorf("no pending deployment approval for this job")
	}
	if err != nil {
		return Deployment{}, false, err
	}
	if !reviewerAllowed(reviewers, userID, role) {
		return Deployment{}, false, ErrNotReviewer
	}

	var list []Approval
	_ = json.Unmarshal(approvals, &list)
	for _, a := range list {
		if a.UserID == userID {
			return Deployment{}, false, fmt.Errorf("already approved by this user")
		}
	}
	list = append(list, Approval{UserID: userID, Email: email, At: time.Now()})
	raw, err := json.Marshal(list)
	if err != nil {
		return Deployment{}, false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE deployments SET approvals = $2 WHERE id = $1`, depID, raw); err != nil {
		return Deployment{}, false, err
	}

	released := len(list) >= required && (waitUntil == nil || !waitUntil.After(time.Now()))
	if released {
		if _, err := tx.Exec(ctx, `
			UPDATE jobs SET status = 'queued', queued_at = now()
			WHERE id = $1 AND status = 'waiting_approval'`, jobID); err != nil {
			return Deployment{}, false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Deployment{}, false, err
	}
	dep, err := s.DeploymentForJob(ctx, jobID)
	return dep, released, err
}

// RejectDeployment refuses the job's pending deployment. The same reviewer
// rule as approval applies.
func (s *Store) RejectDeployment(ctx context.Context, orgID, jobID, userID uuid.UUID, role string) (Deployment, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Deployment{}, err
	}
	defer tx.Rollback(ctx)

	var pendingCheck int
	if err := tx.QueryRow(ctx, `
		SELECT 1 FROM jobs j
		JOIN workflow_runs r ON r.id = j.run_id
		JOIN projects p ON p.id = r.project_id
		WHERE j.id = $1 AND p.org_id = $2`, jobID, orgID).Scan(&pendingCheck); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Deployment{}, ErrNotFound
		}
		return Deployment{}, err
	}
	var depID uuid.UUID
	var reviewers []string
	err = tx.QueryRow(ctx, `
		SELECT d.id, e.reviewers FROM deployments d
		JOIN environments e ON e.id = d.environment_id
		JOIN jobs j ON j.id = d.job_id
		JOIN workflow_runs r ON r.id = j.run_id
		JOIN projects p ON p.id = r.project_id
		WHERE d.job_id = $1 AND p.org_id = $2 AND d.status = 'queued' AND j.status = 'waiting_approval'
		ORDER BY d.created_at DESC LIMIT 1`, jobID, orgID).Scan(&depID, &reviewers)
	if errors.Is(err, pgx.ErrNoRows) {
		return Deployment{}, fmt.Errorf("no pending deployment approval for this job")
	}
	if err != nil {
		return Deployment{}, err
	}
	if !reviewerAllowed(reviewers, userID, role) {
		return Deployment{}, ErrNotReviewer
	}
	if _, err := tx.Exec(ctx, `
		UPDATE deployments SET status = 'failure', completed_at = now() WHERE id = $1`, depID); err != nil {
		return Deployment{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE jobs SET status = 'cancelled', conclusion = 'cancelled', completed_at = now(),
			error = 'deployment rejected'
		WHERE id = $1 AND status = 'waiting_approval'`, jobID); err != nil {
		return Deployment{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE steps SET status = 'cancelled', conclusion = 'cancelled', completed_at = now()
		WHERE job_id = $1 AND status = 'queued'`, jobID); err != nil {
		return Deployment{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Deployment{}, err
	}
	return s.DeploymentForJob(ctx, jobID)
}

// FailDeployment closes a deployment that was refused before the job parked,
// typically because the ref is outside the branch policy. The job fails.
func (s *Store) FailDeployment(ctx context.Context, jobID uuid.UUID, reason string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		UPDATE deployments SET status = 'failure', completed_at = now()
		WHERE job_id = $1 AND status = 'queued'`, jobID); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE jobs SET status = 'completed', conclusion = 'failure', completed_at = now(), error = $2
		WHERE id = $1 AND status = 'waiting'`, jobID, reason)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("job %s is not waiting", jobID)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE steps SET status = 'cancelled', conclusion = 'cancelled', completed_at = now()
		WHERE job_id = $1 AND status = 'queued'`, jobID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SetDeploymentGitHubID persists the linked GitHub Deployment id after the
// first successful create.
func (s *Store) SetDeploymentGitHubID(ctx context.Context, id uuid.UUID, ghID int64) error {
	_, err := s.pool.Exec(ctx, `UPDATE deployments SET github_deployment_id = $2 WHERE id = $1`, id, ghID)
	return err
}

// SetDeploymentPreviewURL records the active preview capability URL in the
// deployment metadata for GitHub environment_url reporting. Metadata is not
// exposed by list/detail payloads.
func (s *Store) SetDeploymentPreviewURL(ctx context.Context, jobID uuid.UUID, previewURL string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE deployments SET metadata = jsonb_set(metadata, '{preview_url}', to_jsonb($2::text), true)
		WHERE id = (SELECT id FROM deployments WHERE job_id = $1 ORDER BY created_at DESC LIMIT 1)`,
		jobID, previewURL)
	return err
}

// ReleaseDueDeployments queues parked jobs whose approvals are met and whose
// wait has elapsed. Opening the environment also releases them.
func (s *Store) ReleaseDueDeployments(ctx context.Context) (int64, error) {
	jobs, err := s.ReleaseDueDeploymentJobs(ctx)
	return int64(len(jobs)), err
}

// ReleaseDueDeploymentJobs is ReleaseDueDeployments returning the released
// job ids so callers can report the waiting_approval -> queued transition.
func (s *Store) ReleaseDueDeploymentJobs(ctx context.Context) ([]uuid.UUID, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE jobs j
		SET status = 'queued', queued_at = now()
		FROM deployments d
		JOIN environments e ON e.id = d.environment_id
		WHERE d.job_id = j.id
		  AND j.status = 'waiting_approval'
		  AND d.status = 'queued'
		  AND (
		    NOT e.protected
		    OR (
		      (d.wait_until IS NULL OR d.wait_until <= now())
		      AND COALESCE(jsonb_array_length(d.approvals), 0) >= e.required_approvals
		    )
		  )
		RETURNING j.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ClosePRDeployments expires previews and active deployments belonging to
// runs matching a closed pull request's ref or pr_number. Returns preview ids
// (to close tunnels) and deployment job ids (to report the terminal state).
func (s *Store) ClosePRDeployments(ctx context.Context, projectID uuid.UUID, prNumber int, ref string) ([]uuid.UUID, []uuid.UUID, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback(ctx)
	pr := strconv.Itoa(prNumber)
	prows, err := tx.Query(ctx, `
		UPDATE previews p SET state = 'ended'
		FROM jobs j JOIN workflow_runs r ON r.id = j.run_id
		WHERE p.job_id = j.id AND p.project_id = $1
		  AND p.state IN ('pending', 'live') AND p.revoked_at IS NULL
		  AND (($3 <> '' AND r.ref = $3) OR r.source->>'pr_number' = $2)
		RETURNING p.id`, projectID, pr, ref)
	if err != nil {
		return nil, nil, err
	}
	var previewIDs []uuid.UUID
	for prows.Next() {
		var id uuid.UUID
		if err := prows.Scan(&id); err != nil {
			prows.Close()
			return nil, nil, err
		}
		previewIDs = append(previewIDs, id)
	}
	prows.Close()
	if err := prows.Err(); err != nil {
		return nil, nil, err
	}
	drows, err := tx.Query(ctx, `
		UPDATE deployments d SET status = 'failure', completed_at = COALESCE(d.completed_at, now())
		FROM workflow_runs r
		WHERE d.run_id = r.id AND d.project_id = $1
		  AND d.status IN ('queued', 'in_progress')
		  AND (($3 <> '' AND r.ref = $3) OR r.source->>'pr_number' = $2)
		RETURNING d.job_id`, projectID, pr, ref)
	if err != nil {
		return nil, nil, err
	}
	var jobIDs []uuid.UUID
	for drows.Next() {
		var id *uuid.UUID
		if err := drows.Scan(&id); err != nil {
			drows.Close()
			return nil, nil, err
		}
		if id != nil {
			jobIDs = append(jobIDs, *id)
		}
	}
	drows.Close()
	if err := drows.Err(); err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	return previewIDs, jobIDs, nil
}

// SetJobWaitingApproval parks a job behind its environment's approval or wait.
func (s *Store) SetJobWaitingApproval(ctx context.Context, jobID uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE jobs SET status = 'waiting_approval' WHERE id = $1 AND status = 'waiting'`, jobID)
	return err
}
