package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type Preview struct {
	ID         uuid.UUID  `json:"id"`
	OrgID      uuid.UUID  `json:"-"`
	ProjectID  uuid.UUID  `json:"project_id"`
	RunID      uuid.UUID  `json:"run_id"`
	JobID      uuid.UUID  `json:"job_id"`
	CreatedBy  *uuid.UUID `json:"created_by"`
	Port       int        `json:"port"`
	TokenHash  string     `json:"-"`
	State      string     `json:"state"`
	LastSeenAt *time.Time `json:"last_seen_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
	CreatedAt  time.Time  `json:"created_at"`
}

const previewCols = `id, org_id, project_id, run_id, job_id, created_by, port, token_hash,
	state, last_seen_at, expires_at, revoked_at, created_at`

func scanPreview(row pgx.Row) (Preview, error) {
	var p Preview
	err := row.Scan(&p.ID, &p.OrgID, &p.ProjectID, &p.RunID, &p.JobID, &p.CreatedBy,
		&p.Port, &p.TokenHash, &p.State, &p.LastSeenAt, &p.ExpiresAt, &p.RevokedAt, &p.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Preview{}, ErrNotFound
	}
	return p, err
}

func (s *Store) CreatePreview(ctx context.Context, orgID, projectID, runID, jobID, createdBy uuid.UUID, port int, tokenHash string, ttl time.Duration) (Preview, error) {
	return scanPreview(s.pool.QueryRow(ctx, `
		INSERT INTO previews (org_id, project_id, run_id, job_id, created_by, port, token_hash, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, now() + $8::interval)
		RETURNING `+previewCols,
		orgID, projectID, runID, jobID, createdBy, port, tokenHash, ttl.String()))
}

func (s *Store) Preview(ctx context.Context, id uuid.UUID) (Preview, error) {
	return scanPreview(s.pool.QueryRow(ctx, `SELECT `+previewCols+` FROM previews WHERE id = $1`, id))
}

func (s *Store) PreviewByToken(ctx context.Context, id uuid.UUID, tokenHash string) (Preview, error) {
	return scanPreview(s.pool.QueryRow(ctx, `
		SELECT `+previewCols+` FROM previews
		WHERE id = $1 AND token_hash = $2`, id, tokenHash))
}

// PreviewByTokenHash resolves wildcard-host preview URLs, where the token is
// the only credential in the hostname. token_hash is unique in the schema.
func (s *Store) PreviewByTokenHash(ctx context.Context, tokenHash string) (Preview, error) {
	return scanPreview(s.pool.QueryRow(ctx, `
		SELECT `+previewCols+` FROM previews
		WHERE token_hash = $1`, tokenHash))
}

func (s *Store) ActivePreviewsForJob(ctx context.Context, jobID uuid.UUID) ([]Preview, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+previewCols+` FROM previews
		WHERE job_id = $1 AND revoked_at IS NULL AND expires_at > now() AND state IN ('pending', 'live')
		ORDER BY created_at`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Preview{}
	for rows.Next() {
		p, err := scanPreview(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) PreviewsForJob(ctx context.Context, jobID uuid.UUID) ([]Preview, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+previewCols+` FROM previews
		WHERE job_id = $1 ORDER BY created_at DESC`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Preview{}
	for rows.Next() {
		p, err := scanPreview(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// MarkPreviewLive records the first runner tunnel for a preview. Reconnects
// only refresh last_seen; they must not resurrect ended or revoked rows.
func (s *Store) MarkPreviewLive(ctx context.Context, id uuid.UUID) {
	_, _ = s.pool.Exec(ctx, `
		UPDATE previews SET state = 'live', last_seen_at = now()
		WHERE id = $1 AND state IN ('pending', 'live') AND revoked_at IS NULL AND expires_at > now()`, id)
}

func (s *Store) EndPreviewsForJob(ctx context.Context, jobID uuid.UUID) ([]uuid.UUID, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE previews SET state = 'ended'
		WHERE job_id = $1 AND state IN ('pending', 'live', 'ended') AND revoked_at IS NULL
		RETURNING id`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []uuid.UUID{}
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return ids, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) RevokePreview(ctx context.Context, orgID, id uuid.UUID) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE previews SET state = 'revoked', revoked_at = now()
		WHERE id = $1 AND org_id = $2 AND revoked_at IS NULL`, id, orgID)
	return tag.RowsAffected() > 0, err
}

func (s *Store) PreviewForRunnerTunnel(ctx context.Context, previewID, jobID, runnerID uuid.UUID) (Preview, error) {
	return scanPreview(s.pool.QueryRow(ctx, `
		SELECT p.id, p.org_id, p.project_id, p.run_id, p.job_id, p.created_by, p.port, p.token_hash,
		       p.state, p.last_seen_at, p.expires_at, p.revoked_at, p.created_at
		FROM previews p
		JOIN jobs j ON j.id = p.job_id
		JOIN workflow_runs r ON r.id = p.run_id
		JOIN projects pr ON pr.id = r.project_id
		WHERE p.id = $1 AND p.job_id = $2 AND j.runner_id = $3
		  AND pr.org_id = (SELECT org_id FROM runners WHERE id = $3)
		  AND p.revoked_at IS NULL AND p.expires_at > now()
		  AND p.state IN ('pending', 'live') AND j.status = 'in_progress'`,
		previewID, jobID, runnerID))
}
