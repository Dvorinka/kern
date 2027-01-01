package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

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
		          local_path, created_at, updated_at, archived_at`,
		orgID, slug, name, repoURL, repoFullName, localPath, branch).
		Scan(&p.ID, &p.OrgID, &p.Slug, &p.Name, &p.Provider, &p.RepoFullName, &p.RepoURL,
			&p.DefaultBranch, &p.LocalPath, &p.CreatedAt, &p.UpdatedAt, &p.ArchivedAt)
	p.Archived = p.ArchivedAt != nil
	return p, err
}

const projectColumns = `id, org_id, slug, name, provider, repo_full_name, repo_url, default_branch,
	local_path, created_at, updated_at, archived_at`

func scanProject(row pgx.Row) (Project, error) {
	var p Project
	err := row.Scan(&p.ID, &p.OrgID, &p.Slug, &p.Name, &p.Provider, &p.RepoFullName, &p.RepoURL,
		&p.DefaultBranch, &p.LocalPath, &p.CreatedAt, &p.UpdatedAt, &p.ArchivedAt)
	p.Archived = p.ArchivedAt != nil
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

// workflowContentSHA hashes the canonical stored body (raw YAML + compiled
// parsed plan + resolved deps JSON) so identical workflow content across
// commit SHAs stores one body while different plans never collide.
func workflowContentSHA(content string, parsedJSON, depsJSON []byte) string {
	h := sha256.New()
	_, _ = h.Write([]byte(content))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(parsedJSON)
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(depsJSON)
	return hex.EncodeToString(h.Sum(nil))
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
	contentSHA := workflowContentSHA(content, parsedJSON, depsJSON)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return WorkflowVersion{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		INSERT INTO workflow_version_bodies (content_sha256, content, parsed, deps)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (content_sha256) DO NOTHING`,
		contentSHA, content, parsedJSON, depsJSON); err != nil {
		return WorkflowVersion{}, err
	}
	var id uuid.UUID
	err = tx.QueryRow(ctx, `
		INSERT INTO workflow_versions (workflow_id, commit_sha, content, parsed, valid, diagnostics, deps, trusted, content_sha256)
		VALUES ($1, $2, '', NULL, $3, $4, '{}'::jsonb, $5, $6)
		ON CONFLICT (workflow_id, commit_sha) DO UPDATE
		SET content = CASE WHEN workflow_versions.trusted AND NOT EXCLUDED.trusted
				THEN workflow_versions.content ELSE '' END,
		    parsed = CASE WHEN workflow_versions.trusted AND NOT EXCLUDED.trusted
				THEN workflow_versions.parsed ELSE NULL END,
		    deps = CASE WHEN workflow_versions.trusted AND NOT EXCLUDED.trusted
				THEN workflow_versions.deps ELSE '{}'::jsonb END,
		    content_sha256 = CASE WHEN workflow_versions.trusted AND NOT EXCLUDED.trusted
				THEN workflow_versions.content_sha256 ELSE EXCLUDED.content_sha256 END,
		    valid = CASE WHEN workflow_versions.trusted AND NOT EXCLUDED.trusted
				THEN workflow_versions.valid ELSE EXCLUDED.valid END,
		    diagnostics = CASE WHEN workflow_versions.trusted AND NOT EXCLUDED.trusted
				THEN workflow_versions.diagnostics ELSE EXCLUDED.diagnostics END,
		    trusted = workflow_versions.trusted OR EXCLUDED.trusted
		RETURNING id`,
		workflowID, sha, valid, diagJSON, trusted, contentSHA).Scan(&id)
	if err != nil {
		return WorkflowVersion{}, err
	}
	v, err := scanWorkflowVersion(tx.QueryRow(ctx, workflowVersionSelect+` WHERE v.id = $1`, id))
	if err != nil {
		return WorkflowVersion{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return WorkflowVersion{}, err
	}
	return v, nil
}

// PruneWorkflowVersions deletes unreferenced workflow_versions rows older
// than maxAge in batches of 1000. It always keeps the latest trusted valid
// version for each workflow and every version referenced by a workflow run,
// so run history and commit_sha audit stay intact.
func (s *Store) PruneWorkflowVersions(ctx context.Context, maxAge time.Duration) (int64, error) {
	if maxAge <= 0 {
		return 0, nil
	}
	var total int64
	const batch = 1000
	for {
		rows, err := s.pool.Query(ctx, `
			WITH doomed AS (
				SELECT v.id
				FROM workflow_versions v
				WHERE v.created_at < now() - make_interval(secs => $1)
				  AND NOT EXISTS (
					SELECT 1 FROM workflow_runs r WHERE r.workflow_version_id = v.id
				  )
				  AND v.id IS DISTINCT FROM (
					SELECT l.id FROM workflow_versions l
					WHERE l.workflow_id = v.workflow_id AND l.trusted AND l.valid
					ORDER BY l.created_at DESC, l.id DESC
					LIMIT 1
				  )
				ORDER BY v.created_at, v.id
				LIMIT $2
				FOR UPDATE SKIP LOCKED
			)
			DELETE FROM workflow_versions v
			USING doomed d
			WHERE v.id = d.id
			RETURNING v.id`, maxAge.Seconds(), batch)
		if err != nil {
			return total, err
		}
		var n int64
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return total, err
			}
			n++
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return total, err
		}
		rows.Close()
		total += n
		if n < batch {
			break
		}
	}
	return total, nil
}

// BackfillWorkflowVersionBodies migrates legacy inline workflow_versions rows
// into workflow_version_bodies in one bounded transaction. Safe to call
// repeatedly from hourly maintenance until no inline rows remain.
func (s *Store) BackfillWorkflowVersionBodies(ctx context.Context, batchLimit int) (int64, error) {
	if batchLimit <= 0 {
		batchLimit = 100
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	type legacyRow struct {
		id      uuid.UUID
		content string
		parsed  []byte
		deps    []byte
	}
	rows, err := tx.Query(ctx, `
		SELECT id, content, parsed, COALESCE(deps, '{}'::jsonb)
		FROM workflow_versions
		WHERE content_sha256 = '' AND (content <> '' OR parsed IS NOT NULL)
		ORDER BY id
		LIMIT $1
		FOR UPDATE SKIP LOCKED`, batchLimit)
	if err != nil {
		return 0, err
	}
	var batch []legacyRow
	for rows.Next() {
		var r legacyRow
		if err := rows.Scan(&r.id, &r.content, &r.parsed, &r.deps); err != nil {
			rows.Close()
			return 0, err
		}
		batch = append(batch, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(batch) == 0 {
		return 0, nil
	}
	for _, r := range batch {
		parsedHash := r.parsed
		if parsedHash == nil {
			parsedHash = []byte("null")
		}
		sha := workflowContentSHA(r.content, parsedHash, r.deps)
		if _, err := tx.Exec(ctx, `
			INSERT INTO workflow_version_bodies (content_sha256, content, parsed, deps)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (content_sha256) DO NOTHING`,
			sha, r.content, r.parsed, r.deps); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE workflow_versions
			SET content = '', parsed = NULL, deps = '{}'::jsonb, content_sha256 = $2
			WHERE id = $1`, r.id, sha); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return int64(len(batch)), nil
}

const workflowVersionSelect = `
		SELECT v.id, v.workflow_id, v.commit_sha,
		       CASE WHEN v.content_sha256 <> '' THEN b.content ELSE v.content END,
		       CASE WHEN v.content_sha256 <> '' THEN b.parsed ELSE v.parsed END,
		       v.valid, v.diagnostics,
		       CASE WHEN v.content_sha256 <> '' THEN b.deps ELSE v.deps END,
		       v.trusted, v.created_at
		FROM workflow_versions v
		LEFT JOIN workflow_version_bodies b
		       ON b.content_sha256 = v.content_sha256 AND v.content_sha256 <> ''`

func scanWorkflowVersion(row pgx.Row) (WorkflowVersion, error) {
	var v WorkflowVersion
	err := row.Scan(&v.ID, &v.WorkflowID, &v.CommitSHA, &v.Content, &v.Parsed, &v.Valid,
		&v.Diagnostics, &v.Deps, &v.Trusted, &v.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return WorkflowVersion{}, ErrNotFound
	}
	return v, err
}

func (s *Store) WorkflowVersion(ctx context.Context, id uuid.UUID) (WorkflowVersion, error) {
	return scanWorkflowVersion(s.pool.QueryRow(ctx, workflowVersionSelect+` WHERE v.id = $1`, id))
}

// LatestWorkflowVersion returns the most recent trusted stored version for a
// workflow path — the canonical definition cron, prime and dispatch fallbacks
// execute. Untrusted pull-request and ad-hoc versions never qualify.
func (s *Store) LatestWorkflowVersion(ctx context.Context, projectID uuid.UUID, path string) (Workflow, WorkflowVersion, error) {
	var w Workflow
	var v WorkflowVersion
	err := s.pool.QueryRow(ctx, `
		SELECT w.id, w.project_id, w.path, w.name, w.created_at, w.updated_at, w.disabled,
		       v.id, v.workflow_id, v.commit_sha,
		       CASE WHEN v.content_sha256 <> '' THEN b.content ELSE v.content END,
		       CASE WHEN v.content_sha256 <> '' THEN b.parsed ELSE v.parsed END,
		       v.valid, v.diagnostics, v.trusted, v.created_at
		FROM workflows w
		JOIN workflow_versions v ON v.workflow_id = w.id
		LEFT JOIN workflow_version_bodies b ON b.content_sha256 = v.content_sha256 AND v.content_sha256 <> ''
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
