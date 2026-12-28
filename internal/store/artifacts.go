package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type Artifact struct {
	ID        uuid.UUID  `json:"id"`
	RunID     uuid.UUID  `json:"run_id"`
	JobID     *uuid.UUID `json:"job_id"`
	Name      string     `json:"name"`
	SizeBytes int64      `json:"size_bytes"`
	SHA256    string     `json:"sha256"`
	BlobRef   string     `json:"-"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at"`
	// Joined fields for listings.
	RunNumber   int    `json:"run_number"`
	ProjectSlug string `json:"project_slug"`
}

// CreateArtifactIfQuota inserts an artifact only when the project's live
// artifact bytes stay within quotaBytes (<= 0 = unlimited), replacing any
// same-name artifact's bytes in the total. The project row is locked FOR
// UPDATE for the transaction so concurrent uploads serialize: a second
// uploader blocks until the first commits, then reads totals that already
// include it — closing the check-then-insert race a plain read could not.
func (s *Store) CreateArtifactIfQuota(ctx context.Context, runID, jobID uuid.UUID, name, blobRef string, size int64, sha256 string, quotaBytes int64, retentionDays int) (Artifact, error) {
	return s.CreateArtifactIfQuotas(ctx, runID, jobID, name, blobRef, size, sha256, quotaBytes, 0, retentionDays)
}

// CreateArtifactIfQuotas also enforces an org-wide byte cap (orgQuotaBytes,
// <= 0 = unlimited). When set, the org row is locked before the project row so
// concurrent uploads across different projects of the same org serialize on
// the org total as well.
func (s *Store) CreateArtifactIfQuotas(ctx context.Context, runID, jobID uuid.UUID, name, blobRef string, size int64, sha256 string, quotaBytes, orgQuotaBytes int64, retentionDays int) (Artifact, error) {
	if retentionDays <= 0 {
		retentionDays = 90
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Artifact{}, err
	}
	defer tx.Rollback(ctx)

	var projectID, orgID uuid.UUID
	if err := tx.QueryRow(ctx, `
		SELECT r.project_id, p.org_id
		FROM workflow_runs r JOIN projects p ON p.id = r.project_id
		WHERE r.id = $1`, runID).Scan(&projectID, &orgID); err != nil {
		return Artifact{}, err
	}
	if orgQuotaBytes > 0 {
		if _, err := tx.Exec(ctx, `SELECT id FROM orgs WHERE id = $1 FOR UPDATE`, orgID); err != nil {
			return Artifact{}, err
		}
	}
	if _, err := tx.Exec(ctx, `SELECT id FROM projects WHERE id = $1 FOR UPDATE`, projectID); err != nil {
		return Artifact{}, err
	}
	var prev int64
	_ = tx.QueryRow(ctx, `SELECT size_bytes FROM artifacts WHERE run_id = $1 AND name = $2`, runID, name).Scan(&prev)
	var total int64
	if err := tx.QueryRow(ctx, `
		SELECT coalesce(sum(a.size_bytes), 0)
		FROM artifacts a JOIN workflow_runs r ON r.id = a.run_id
		WHERE r.project_id = $1`, projectID).Scan(&total); err != nil {
		return Artifact{}, err
	}
	if quotaBytes > 0 && total-prev+size > quotaBytes {
		return Artifact{}, ErrArtifactQuota
	}
	if orgQuotaBytes > 0 {
		var orgTotal int64
		if err := tx.QueryRow(ctx, `
			SELECT coalesce(sum(a.size_bytes), 0)
			FROM artifacts a
			JOIN workflow_runs r ON r.id = a.run_id
			JOIN projects p ON p.id = r.project_id
			WHERE p.org_id = $1`, orgID).Scan(&orgTotal); err != nil {
			return Artifact{}, err
		}
		if orgTotal-prev+size > orgQuotaBytes {
			return Artifact{}, ErrOrgBlobQuota
		}
	}
	var a Artifact
	err = tx.QueryRow(ctx, `
		INSERT INTO artifacts (run_id, job_id, name, blob_ref, size_bytes, sha256, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, now() + make_interval(days => $7))
		ON CONFLICT (run_id, name) DO UPDATE SET
			job_id = EXCLUDED.job_id, blob_ref = EXCLUDED.blob_ref,
			size_bytes = EXCLUDED.size_bytes, sha256 = EXCLUDED.sha256,
			expires_at = EXCLUDED.expires_at
		RETURNING id, run_id, job_id, name, size_bytes, sha256, blob_ref, created_at, expires_at`,
		runID, jobID, name, blobRef, size, sha256, retentionDays).
		Scan(&a.ID, &a.RunID, &a.JobID, &a.Name, &a.SizeBytes, &a.SHA256, &a.BlobRef, &a.CreatedAt, &a.ExpiresAt)
	if err != nil {
		return Artifact{}, err
	}
	return a, tx.Commit(ctx)
}

func (s *Store) ArtifactByName(ctx context.Context, runID uuid.UUID, name string) (Artifact, error) {
	var a Artifact
	err := s.pool.QueryRow(ctx, `
		SELECT id, run_id, job_id, name, size_bytes, sha256, blob_ref, created_at, expires_at
		FROM artifacts WHERE run_id = $1 AND name = $2`, runID, name).
		Scan(&a.ID, &a.RunID, &a.JobID, &a.Name, &a.SizeBytes, &a.SHA256, &a.BlobRef, &a.CreatedAt, &a.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Artifact{}, ErrNotFound
	}
	return a, err
}

func (s *Store) Artifact(ctx context.Context, orgID, id uuid.UUID) (Artifact, error) {
	var a Artifact
	err := s.pool.QueryRow(ctx, `
		SELECT a.id, a.run_id, a.job_id, a.name, a.size_bytes, a.sha256, a.blob_ref,
		       a.created_at, a.expires_at
		FROM artifacts a
		JOIN workflow_runs r ON r.id = a.run_id
		JOIN projects p ON p.id = r.project_id
		WHERE a.id = $1 AND p.org_id = $2`, id, orgID).
		Scan(&a.ID, &a.RunID, &a.JobID, &a.Name, &a.SizeBytes, &a.SHA256, &a.BlobRef, &a.CreatedAt, &a.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Artifact{}, ErrNotFound
	}
	return a, err
}

// DeleteExpiredArtifacts removes rows past expires_at and returns their blob
// references so the caller can drop the archives. Rows with NULL expires_at
// never expire.
func (s *Store) DeleteExpiredArtifacts(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		DELETE FROM artifacts WHERE expires_at IS NOT NULL AND expires_at < now()
		RETURNING blob_ref`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var refs []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	return refs, rows.Err()
}

// DeleteArtifact removes one artifact owned by the org (via run→project join)
// and returns its blob reference.
func (s *Store) DeleteArtifact(ctx context.Context, orgID, id uuid.UUID) (string, error) {
	var ref string
	err := s.pool.QueryRow(ctx, `
		DELETE FROM artifacts a USING workflow_runs r, projects p
		WHERE a.id = $1 AND r.id = a.run_id AND p.id = r.project_id AND p.org_id = $2
		RETURNING a.blob_ref`, id, orgID).Scan(&ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return ref, err
}

// ArtifactBytesForProject totals live artifact bytes for quota checks.
func (s *Store) ArtifactBytesForProject(ctx context.Context, projectID uuid.UUID) (int64, error) {
	var total int64
	err := s.pool.QueryRow(ctx, `
		SELECT coalesce(sum(a.size_bytes), 0)
		FROM artifacts a
		JOIN workflow_runs r ON r.id = a.run_id
		WHERE r.project_id = $1`, projectID).Scan(&total)
	return total, err
}

func (s *Store) Artifacts(ctx context.Context, orgID uuid.UUID, runID *uuid.UUID, limit int) ([]Artifact, error) {
	limit, _ = page(limit, 0)
	rows, err := s.pool.Query(ctx, `
		SELECT a.id, a.run_id, a.job_id, a.name, a.size_bytes, a.sha256, a.blob_ref,
		       a.created_at, a.expires_at, r.run_number, p.slug
		FROM artifacts a
		JOIN workflow_runs r ON r.id = a.run_id
		JOIN projects p ON p.id = r.project_id
		WHERE p.org_id = $1 AND ($2::uuid IS NULL OR a.run_id = $2)
		ORDER BY a.created_at DESC LIMIT $3`, orgID, runID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Artifact{}
	for rows.Next() {
		var a Artifact
		if err := rows.Scan(&a.ID, &a.RunID, &a.JobID, &a.Name, &a.SizeBytes, &a.SHA256,
			&a.BlobRef, &a.CreatedAt, &a.ExpiresAt, &a.RunNumber, &a.ProjectSlug); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ArtifactFilter selects a paginated artifact window with operator filters.
type ArtifactFilter struct {
	OrgID            uuid.UUID
	RunID            *uuid.UUID
	ProjectID        *uuid.UUID
	Name             string
	OlderThanSeconds int64
	MinBytes         *int64
	MaxBytes         *int64
	Limit            int
	Offset           int
}

func artifactFilterArgs(f ArtifactFilter, withPage bool) []any {
	var minSize, maxSize any
	if f.MinBytes != nil {
		minSize = *f.MinBytes
	}
	if f.MaxBytes != nil {
		maxSize = *f.MaxBytes
	}
	older := f.OlderThanSeconds
	if older < 0 {
		older = 0
	}
	args := []any{f.OrgID, f.RunID, f.ProjectID, f.Name, older, minSize, maxSize}
	if withPage {
		args = append(args, f.Limit, f.Offset)
	}
	return args
}

const artifactFilterWhere = `
	FROM artifacts a
	JOIN workflow_runs r ON r.id = a.run_id
	JOIN projects p ON p.id = r.project_id
	WHERE p.org_id = $1
	  AND ($2::uuid IS NULL OR a.run_id = $2)
	  AND ($3::uuid IS NULL OR r.project_id = $3)
	  AND ($4 = '' OR a.name ILIKE '%' || $4 || '%')
	  AND ($5::bigint = 0 OR a.created_at < now() - make_interval(secs => $5))
	  AND ($6::bigint IS NULL OR a.size_bytes >= $6)
	  AND ($7::bigint IS NULL OR a.size_bytes <= $7)`

// ArtifactsFiltered returns one bounded page plus the total matching rows.
func (s *Store) ArtifactsFiltered(ctx context.Context, f ArtifactFilter) ([]Artifact, int, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	f.Limit, f.Offset = limit, offset
	var total int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) `+artifactFilterWhere,
		artifactFilterArgs(f, false)...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT a.id, a.run_id, a.job_id, a.name, a.size_bytes, a.sha256, a.blob_ref,
		       a.created_at, a.expires_at, r.run_number, p.slug `+artifactFilterWhere+`
		ORDER BY a.created_at DESC, a.id DESC LIMIT $8 OFFSET $9`,
		artifactFilterArgs(f, true)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Artifact{}
	for rows.Next() {
		var a Artifact
		if err := rows.Scan(&a.ID, &a.RunID, &a.JobID, &a.Name, &a.SizeBytes, &a.SHA256,
			&a.BlobRef, &a.CreatedAt, &a.ExpiresAt, &a.RunNumber, &a.ProjectSlug); err != nil {
			return nil, 0, err
		}
		out = append(out, a)
	}
	return out, total, rows.Err()
}

// ArtifactStats reports whole-scope totals for the artifacts page — the
// list is a bounded window, the KPIs must not be.
func (s *Store) ArtifactStats(ctx context.Context, orgID uuid.UUID, runID *uuid.UUID) (count int, bytes int64, largest int64, runs int, err error) {
	err = s.pool.QueryRow(ctx, `
		SELECT count(*), COALESCE(sum(a.size_bytes), 0), COALESCE(max(a.size_bytes), 0),
		       count(DISTINCT a.run_id)
		FROM artifacts a
		JOIN workflow_runs r ON r.id = a.run_id
		JOIN projects p ON p.id = r.project_id
		WHERE p.org_id = $1 AND ($2::uuid IS NULL OR a.run_id = $2)`, orgID, runID).
		Scan(&count, &bytes, &largest, &runs)
	return count, bytes, largest, runs, err
}

// RecentSourceBundleRefs returns the distinct bundle_ref values runs created
// within the window still point at — the keep-set for the source-bundle sweep.
// Bundles are content-addressed and re-uploadable, so anything outside the
// window is safe to reclaim; a rerun of an old run simply re-uploads.
func (s *Store) RecentSourceBundleRefs(ctx context.Context, window time.Duration) (map[string]bool, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT source->>'bundle_ref' FROM workflow_runs
		WHERE created_at > now() - make_interval(secs => $1) AND source ? 'bundle_ref'`,
		window.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, err
		}
		out[ref] = true
	}
	return out, rows.Err()
}

// ArtifactProvenance is an in-toto Statement v1 / SLSA provenance v1-style
// metadata attestation built from persisted artifact, run, job and runner
// rows. It is an unsigned metadata attestation, not a Sigstore/cosign
// signature; subject.digest.sha256 is the archive checksum computed at upload.
type ArtifactProvenance struct {
	Type          string              `json:"_type"`
	Subject       []ProvenanceSubject `json:"subject"`
	PredicateType string              `json:"predicateType"`
	Predicate     ProvenancePredicate `json:"predicate"`
	Attestation   string              `json:"attestation"`
	Signed        bool                `json:"signed"`
}

type ProvenanceSubject struct {
	Name   string           `json:"name"`
	Digest ProvenanceDigest `json:"digest"`
}

type ProvenanceDigest struct {
	SHA256 string `json:"sha256"`
}

type ProvenancePredicate struct {
	BuildDefinition ProvenanceBuildDefinition `json:"buildDefinition"`
	RunDetails      ProvenanceRunDetails      `json:"runDetails"`
}

type ProvenanceBuildDefinition struct {
	BuildType            string                   `json:"buildType"`
	ExternalParameters   ProvenanceExternalParams `json:"externalParameters"`
	InternalParameters   map[string]any           `json:"internalParameters"`
	ResolvedDependencies []ProvenanceDependency   `json:"resolvedDependencies,omitempty"`
}

type ProvenanceExternalParams struct {
	Artifact          string    `json:"artifact"`
	ArtifactSizeBytes int64     `json:"artifact_size_bytes"`
	ArtifactCreatedAt time.Time `json:"artifact_created_at"`
	Repo              string    `json:"repo"`
	Ref               string    `json:"ref"`
	SHA               string    `json:"sha"`
	WorkflowName      string    `json:"workflow_name"`
	WorkflowPath      string    `json:"workflow_path"`
	RunID             string    `json:"run_id"`
	RunNumber         int       `json:"run_number"`
	Actor             string    `json:"actor"`
	Event             string    `json:"event"`
}

type ProvenanceDependency struct {
	URI    string              `json:"uri"`
	Digest ProvenanceGitDigest `json:"digest"`
}

type ProvenanceGitDigest struct {
	GitCommit string `json:"gitCommit"`
}

type ProvenanceRunDetails struct {
	Builder  ProvenanceBuilder  `json:"builder"`
	Metadata ProvenanceMetadata `json:"metadata"`
}

type ProvenanceBuilder struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	RunnerID string `json:"runner_id"`
	Version  string `json:"version"`
}

type ProvenanceMetadata struct {
	InvocationID      string     `json:"invocationId"`
	RunCreatedAt      time.Time  `json:"run_created_at"`
	StartedOn         *time.Time `json:"startedOn"`
	FinishedOn        *time.Time `json:"finishedOn"`
	ArtifactCreatedAt time.Time  `json:"artifact_created_at"`
}

// ArtifactProvenance derives the attestation for one artifact owned by orgID.
// It selects only whitelisted metadata columns (never run.source wholesale or
// secrets) so payload fields cannot leak into the document.
func (s *Store) ArtifactProvenance(ctx context.Context, orgID, id uuid.UUID) (ArtifactProvenance, error) {
	var (
		name, sha, event, ref, runSHA, actor, repo, wfName, wfPath string
		runnerName, runnerVersion                                  string
		size                                                       int64
		runID                                                      uuid.UUID
		runNumber                                                  int
		artifactCreatedAt, runCreatedAt                            time.Time
		startedAt, completedAt                                     *time.Time
		runnerID                                                   *uuid.UUID
	)
	err := s.pool.QueryRow(ctx, `
		SELECT a.name, a.size_bytes, a.sha256, a.created_at,
		       r.id, r.run_number, r.event, r.ref, r.sha, r.actor,
		       r.created_at, r.started_at, r.completed_at,
		       COALESCE(NULLIF(r.source->>'repo_full_name', ''), p.repo_full_name),
		       w.name, w.path,
		       j.runner_id, COALESCE(j.runner_name, ''), COALESCE(j.runner_version, '')
		FROM artifacts a
		JOIN workflow_runs r ON r.id = a.run_id
		JOIN projects p ON p.id = r.project_id
		JOIN workflows w ON w.id = r.workflow_id
		LEFT JOIN jobs j ON j.id = a.job_id
		WHERE a.id = $1 AND p.org_id = $2`, id, orgID).
		Scan(&name, &size, &sha, &artifactCreatedAt,
			&runID, &runNumber, &event, &ref, &runSHA, &actor,
			&runCreatedAt, &startedAt, &completedAt,
			&repo, &wfName, &wfPath,
			&runnerID, &runnerName, &runnerVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return ArtifactProvenance{}, ErrNotFound
	}
	if err != nil {
		return ArtifactProvenance{}, err
	}
	builderID := "kern-runner:unknown"
	runnerIDStr := ""
	if runnerID != nil {
		runnerIDStr = runnerID.String()
		builderID = "kern-runner:" + runnerIDStr
	} else if runnerName != "" {
		builderID = "kern-runner:" + runnerName
	}
	deps := []ProvenanceDependency{}
	if repo != "" && runSHA != "" {
		deps = append(deps, ProvenanceDependency{
			URI:    "https://github.com/" + repo,
			Digest: ProvenanceGitDigest{GitCommit: runSHA},
		})
	}
	return ArtifactProvenance{
		Type: "https://in-toto.io/Statement/v1",
		Subject: []ProvenanceSubject{{
			Name:   name,
			Digest: ProvenanceDigest{SHA256: sha},
		}},
		PredicateType: "https://slsa.dev/provenance/v1",
		Predicate: ProvenancePredicate{
			BuildDefinition: ProvenanceBuildDefinition{
				BuildType: "https://kern.dev/build/v1",
				ExternalParameters: ProvenanceExternalParams{
					Artifact:          name,
					ArtifactSizeBytes: size,
					ArtifactCreatedAt: artifactCreatedAt,
					Repo:              repo,
					Ref:               ref,
					SHA:               runSHA,
					WorkflowName:      wfName,
					WorkflowPath:      wfPath,
					RunID:             runID.String(),
					RunNumber:         runNumber,
					Actor:             actor,
					Event:             event,
				},
				InternalParameters:   map[string]any{},
				ResolvedDependencies: deps,
			},
			RunDetails: ProvenanceRunDetails{
				Builder: ProvenanceBuilder{
					ID:       builderID,
					Name:     runnerName,
					RunnerID: runnerIDStr,
					Version:  runnerVersion,
				},
				Metadata: ProvenanceMetadata{
					InvocationID:      runID.String(),
					RunCreatedAt:      runCreatedAt,
					StartedOn:         startedAt,
					FinishedOn:        completedAt,
					ArtifactCreatedAt: artifactCreatedAt,
				},
			},
		},
		Attestation: "metadata",
		Signed:      false,
	}, nil
}
