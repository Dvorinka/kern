package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (s *Store) CreateProject(ctx context.Context, orgID uuid.UUID, slug, name, repoURL, repoFullName, localPath, branch string) (Project, error) {
	if branch == "" {
		branch = "main"
	}
	var p Project
	err := s.pool.QueryRow(ctx, `
		INSERT INTO projects (org_id, slug, name, repo_url, repo_full_name, local_path, default_branch)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id, org_id, slug, name, provider, repo_full_name, repo_url, default_branch,
		          local_path, created_at, updated_at`,
		orgID, slug, name, repoURL, repoFullName, localPath, branch).
		Scan(&p.ID, &p.OrgID, &p.Slug, &p.Name, &p.Provider, &p.RepoFullName, &p.RepoURL,
			&p.DefaultBranch, &p.LocalPath, &p.CreatedAt, &p.UpdatedAt)
	return p, err
}

const projectColumns = `id, org_id, slug, name, provider, repo_full_name, repo_url, default_branch,
	local_path, created_at, updated_at`

func scanProject(row pgx.Row) (Project, error) {
	var p Project
	err := row.Scan(&p.ID, &p.OrgID, &p.Slug, &p.Name, &p.Provider, &p.RepoFullName, &p.RepoURL,
		&p.DefaultBranch, &p.LocalPath, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Project{}, ErrNotFound
	}
	return p, err
}

func (s *Store) Projects(ctx context.Context, orgID uuid.UUID) ([]Project, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+projectColumns+` FROM projects WHERE org_id = $1 ORDER BY name`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Project{}
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ProjectSummary carries card-level health, latest runs, and the latest
// default-branch run's jobs so the Projects page loads in a single request.
type ProjectSummary struct {
	TotalRuns     int    `json:"total_runs"`
	CompletedRuns int    `json:"completed_runs"`
	SuccessRuns   int    `json:"success_runs"`
	FailedRuns    int    `json:"failed_runs"`
	ActiveRuns    int    `json:"active_runs"`
	WorkflowCount int    `json:"workflow_count"`
	IconPath      string `json:"icon_path,omitempty"`
	RecentRuns    []Run  `json:"recent_runs"`
	MainRun       *Run   `json:"main_run,omitempty"`
	MainJobs      []Job  `json:"main_jobs"`
}

func (s *Store) ProjectSummaries(ctx context.Context, orgID uuid.UUID, projects []Project) (map[string]ProjectSummary, error) {
	out := make(map[string]ProjectSummary, len(projects))
	if len(projects) == 0 {
		return out, nil
	}
	ids := make([]uuid.UUID, len(projects))
	branchBySlug := make(map[string]string, len(projects))
	for i, p := range projects {
		ids[i] = p.ID
		branchBySlug[p.Slug] = p.DefaultBranch
		out[p.Slug] = ProjectSummary{RecentRuns: []Run{}, MainJobs: []Job{}}
	}

	rows, err := s.pool.Query(ctx, `
		SELECT p.slug,
		       COALESCE(p.settings->>'icon_path', ''),
		       (SELECT count(*) FROM workflows w WHERE w.project_id = p.id AND w.path NOT LIKE '.kern/exec/%'),
		       count(r.id) FILTER (WHERE r.cleared_at IS NULL),
		       count(r.id) FILTER (WHERE r.cleared_at IS NULL AND r.status = 'completed'),
		       count(r.id) FILTER (WHERE r.cleared_at IS NULL AND r.conclusion = 'success'),
		       count(r.id) FILTER (WHERE r.cleared_at IS NULL AND r.conclusion = 'failure'),
		       count(r.id) FILTER (WHERE r.cleared_at IS NULL AND r.status IN ('awaiting_approval', 'queued', 'in_progress'))
		FROM projects p
		LEFT JOIN workflow_runs r ON r.project_id = p.id
		WHERE p.org_id = $1 AND p.id = ANY($2)
		GROUP BY p.id, p.slug, p.settings`, orgID, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var slug string
		sum := ProjectSummary{RecentRuns: []Run{}, MainJobs: []Job{}}
		if err := rows.Scan(&slug, &sum.IconPath, &sum.WorkflowCount, &sum.TotalRuns,
			&sum.CompletedRuns, &sum.SuccessRuns, &sum.FailedRuns, &sum.ActiveRuns); err != nil {
			return nil, err
		}
		out[slug] = sum
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	runRows, err := s.pool.Query(ctx, `
		SELECT `+runSelectCols+`
		FROM (
			SELECT id, ROW_NUMBER() OVER (PARTITION BY project_id ORDER BY created_at DESC) AS rn
			FROM workflow_runs
			WHERE project_id = ANY($1) AND cleared_at IS NULL
		) picked
		JOIN workflow_runs r ON r.id = picked.id
		JOIN workflows w ON w.id = r.workflow_id
		JOIN projects p ON p.id = r.project_id
		WHERE picked.rn <= 10 AND p.org_id = $2
		ORDER BY r.project_id, r.created_at DESC`, ids, orgID)
	if err != nil {
		return nil, err
	}
	defer runRows.Close()
	for runRows.Next() {
		r, err := scanRun(runRows)
		if err != nil {
			return nil, err
		}
		sum := out[r.ProjectSlug]
		sum.RecentRuns = append(sum.RecentRuns, r)
		out[r.ProjectSlug] = sum
	}
	if err := runRows.Err(); err != nil {
		return nil, err
	}

	mainIDs := make([]uuid.UUID, 0, len(projects))
	for slug, sum := range out {
		if len(sum.RecentRuns) == 0 {
			continue
		}
		branch := branchBySlug[slug]
		if branch == "" {
			branch = "main"
		}
		var picked *Run
		for i := range sum.RecentRuns {
			r := &sum.RecentRuns[i]
			onBranch := r.Ref == "refs/heads/"+branch || r.Ref == branch
			if onBranch && strings.EqualFold(r.WorkflowName, "ci") {
				picked = r
				break
			}
			if onBranch && picked == nil {
				picked = r
			}
		}
		if picked == nil {
			picked = &sum.RecentRuns[0]
		}
		cp := *picked
		sum.MainRun = &cp
		out[slug] = sum
		mainIDs = append(mainIDs, cp.ID)
	}
	if len(mainIDs) > 0 {
		jobs, err := s.JobsForRunsInOrg(ctx, orgID, mainIDs)
		if err != nil {
			return nil, err
		}
		byRun := make(map[uuid.UUID][]Job, len(mainIDs))
		for _, j := range jobs {
			byRun[j.RunID] = append(byRun[j.RunID], j)
		}
		for slug, sum := range out {
			if sum.MainRun != nil && len(byRun[sum.MainRun.ID]) > 0 {
				sum.MainJobs = byRun[sum.MainRun.ID]
				out[slug] = sum
			}
		}
	}
	return out, nil
}

// ProjectsByRepoFullName finds projects bound to a provider repo across orgs.
// Webhook deliveries are instance-level, so the match is not org-scoped.
func (s *Store) ProjectsByRepoFullName(ctx context.Context, fullName string) ([]Project, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+projectColumns+` FROM projects WHERE LOWER(repo_full_name) = LOWER($1)`, fullName)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Project{}
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ProjectOrg is the owning org of a project. Public run pages use it to
// read the org toggle without a session.
func (s *Store) ProjectOrg(ctx context.Context, projectID uuid.UUID) (uuid.UUID, error) {
	var id uuid.UUID
	err := s.pool.QueryRow(ctx, `SELECT org_id FROM projects WHERE id = $1`, projectID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, ErrNotFound
	}
	return id, err
}

func (s *Store) Project(ctx context.Context, orgID uuid.UUID, id string) (Project, error) {
	uid, err := uuid.Parse(id)
	if err != nil {
		// Accept the slug as an identifier as well; the UI links by slug.
		return scanProject(s.pool.QueryRow(ctx,
			`SELECT `+projectColumns+` FROM projects WHERE org_id = $1 AND slug = $2`, orgID, id))
	}
	return scanProject(s.pool.QueryRow(ctx,
		`SELECT `+projectColumns+` FROM projects WHERE org_id = $1 AND id = $2`, orgID, uid))
}

func (s *Store) UpsertWorkflow(ctx context.Context, projectID uuid.UUID, path, name string) (Workflow, error) {
	var w Workflow
	err := s.pool.QueryRow(ctx, `
		INSERT INTO workflows (project_id, path, name) VALUES ($1, $2, $3)
		ON CONFLICT (project_id, path) DO UPDATE SET name = EXCLUDED.name, updated_at = now()
		RETURNING id, project_id, path, name, created_at, updated_at, disabled`,
		projectID, path, name).
		Scan(&w.ID, &w.ProjectID, &w.Path, &w.Name, &w.CreatedAt, &w.UpdatedAt, &w.Disabled)
	return w, err
}

// SetWorkflowDisabled flips the run gate for a workflow. Sync never touches
// the flag — a user's disable survives re-syncs.
func (s *Store) SetWorkflowDisabled(ctx context.Context, id uuid.UUID, disabled bool) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE workflows SET disabled = $2, updated_at = now() WHERE id = $1`, id, disabled)
	return err
}

func (s *Store) Workflows(ctx context.Context, projectID uuid.UUID) ([]Workflow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT w.id, w.project_id, w.path, w.name, w.created_at, w.updated_at, w.disabled,
		       v.diagnostics
		FROM workflows w
		LEFT JOIN LATERAL (
			SELECT diagnostics FROM workflow_versions
			WHERE workflow_id = w.id
			ORDER BY created_at DESC LIMIT 1
		) v ON true
		WHERE w.project_id = $1 ORDER BY w.path`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Workflow{}
	for rows.Next() {
		var w Workflow
		if err := rows.Scan(&w.ID, &w.ProjectID, &w.Path, &w.Name, &w.CreatedAt, &w.UpdatedAt, &w.Disabled, &w.Diagnostics); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *Store) WorkflowByID(ctx context.Context, id uuid.UUID) (Workflow, error) {
	var w Workflow
	err := s.pool.QueryRow(ctx, `
		SELECT id, project_id, path, name, created_at, updated_at, disabled FROM workflows WHERE id = $1`, id).
		Scan(&w.ID, &w.ProjectID, &w.Path, &w.Name, &w.CreatedAt, &w.UpdatedAt, &w.Disabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return Workflow{}, ErrNotFound
	}
	return w, err
}

// PutWorkflowVersion stores an immutable version. Identical content for the same commit is reused.
// trusted marks the version canonical-eligible; trust is sticky — once any
// trusted write lands for a commit, later untrusted writes cannot downgrade it.
func (s *Store) PutWorkflowVersion(ctx context.Context, workflowID uuid.UUID, sha, content string, parsed any, valid bool, diagnostics, deps any, trusted bool) (WorkflowVersion, error) {
	parsedJSON, err := json.Marshal(parsed)
	if err != nil {
		return WorkflowVersion{}, err
	}
	diagJSON, err := json.Marshal(diagnostics)
	if err != nil {
		return WorkflowVersion{}, err
	}
	depsJSON, err := json.Marshal(deps)
	if err != nil {
		return WorkflowVersion{}, err
	}
	var v WorkflowVersion
	err = s.pool.QueryRow(ctx, `
		INSERT INTO workflow_versions (workflow_id, commit_sha, content, parsed, valid, diagnostics, deps, trusted)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (workflow_id, commit_sha) DO UPDATE
		SET content = EXCLUDED.content, parsed = EXCLUDED.parsed,
		    valid = EXCLUDED.valid, diagnostics = EXCLUDED.diagnostics, deps = EXCLUDED.deps,
		    trusted = workflow_versions.trusted OR EXCLUDED.trusted
		RETURNING id, workflow_id, commit_sha, content, parsed, valid, diagnostics, deps, trusted, created_at`,
		workflowID, sha, content, parsedJSON, valid, diagJSON, depsJSON, trusted).
		Scan(&v.ID, &v.WorkflowID, &v.CommitSHA, &v.Content, &v.Parsed, &v.Valid, &v.Diagnostics, &v.Deps, &v.Trusted, &v.CreatedAt)
	return v, err
}

func (s *Store) WorkflowVersion(ctx context.Context, id uuid.UUID) (WorkflowVersion, error) {
	var v WorkflowVersion
	err := s.pool.QueryRow(ctx, `
		SELECT id, workflow_id, commit_sha, content, parsed, valid, diagnostics, deps, trusted, created_at
		FROM workflow_versions WHERE id = $1`, id).
		Scan(&v.ID, &v.WorkflowID, &v.CommitSHA, &v.Content, &v.Parsed, &v.Valid, &v.Diagnostics, &v.Deps, &v.Trusted, &v.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return WorkflowVersion{}, ErrNotFound
	}
	return v, err
}

// LatestWorkflowVersion returns the most recent trusted stored version for a
// workflow path — the canonical definition cron, prime and dispatch fallbacks
// execute. Untrusted pull-request and ad-hoc versions never qualify.
func (s *Store) LatestWorkflowVersion(ctx context.Context, projectID uuid.UUID, path string) (Workflow, WorkflowVersion, error) {
	var w Workflow
	var v WorkflowVersion
	err := s.pool.QueryRow(ctx, `
		SELECT w.id, w.project_id, w.path, w.name, w.created_at, w.updated_at, w.disabled,
		       v.id, v.workflow_id, v.commit_sha, v.content, v.parsed, v.valid, v.diagnostics, v.trusted, v.created_at
		FROM workflows w
		JOIN workflow_versions v ON v.workflow_id = w.id
		WHERE w.project_id = $1 AND w.path = $2 AND v.trusted
		ORDER BY v.created_at DESC
		LIMIT 1`, projectID, path).
		Scan(&w.ID, &w.ProjectID, &w.Path, &w.Name, &w.CreatedAt, &w.UpdatedAt, &w.Disabled,
			&v.ID, &v.WorkflowID, &v.CommitSHA, &v.Content, &v.Parsed, &v.Valid, &v.Diagnostics, &v.Trusted, &v.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Workflow{}, WorkflowVersion{}, ErrNotFound
	}
	return w, v, err
}
