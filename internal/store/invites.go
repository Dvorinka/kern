package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// AccessInvite is a single-use promise of a scoped API token for one GitHub
// account (migration 0045). The secret only gates who may start a claim;
// the GitHub device flow proves the account.
type AccessInvite struct {
	ID                uuid.UUID  `json:"id"`
	OrgID             uuid.UUID  `json:"-"`
	ProjectID         uuid.UUID  `json:"project_id"`
	ProjectSlug       string     `json:"project"`
	CreatedBy         uuid.UUID  `json:"created_by"`
	Profile           string     `json:"profile"`
	PullRequest       int        `json:"pull_request"`
	GitHubLogin       string     `json:"github_login"`
	SecretHash        string     `json:"-"`
	TokenTTLSeconds   int        `json:"token_ttl_seconds"`
	MaxConcurrentJobs int        `json:"max_concurrent_jobs"`
	ExpiresAt         time.Time  `json:"expires_at"`
	ClaimedAt         *time.Time `json:"claimed_at"`
	TokenID           *uuid.UUID `json:"token_id"`
	RevokedAt         *time.Time `json:"revoked_at"`
	CreatedAt         time.Time  `json:"created_at"`
}

// State is pending, claimed, revoked or expired.
func (i AccessInvite) State(now time.Time) string {
	switch {
	case i.RevokedAt != nil:
		return "revoked"
	case i.ClaimedAt != nil:
		return "claimed"
	case !now.Before(i.ExpiresAt):
		return "expired"
	default:
		return "pending"
	}
}

// ErrInviteUnavailable is a claim against an invite that is no longer pending.
var ErrInviteUnavailable = errors.New("invite is claimed, revoked or expired")

const inviteCols = `i.id, i.org_id, i.project_id, p.slug, i.created_by, i.profile, i.pull_request,
	i.github_login, i.secret_hash, i.token_ttl_seconds, i.max_concurrent_jobs, i.expires_at,
	i.claimed_at, i.token_id, i.revoked_at, i.created_at`

func scanInvite(row pgx.Row) (AccessInvite, error) {
	var i AccessInvite
	err := row.Scan(&i.ID, &i.OrgID, &i.ProjectID, &i.ProjectSlug, &i.CreatedBy, &i.Profile, &i.PullRequest,
		&i.GitHubLogin, &i.SecretHash, &i.TokenTTLSeconds, &i.MaxConcurrentJobs, &i.ExpiresAt,
		&i.ClaimedAt, &i.TokenID, &i.RevokedAt, &i.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return AccessInvite{}, ErrNotFound
	}
	return i, err
}

func (s *Store) CreateInvite(ctx context.Context, i AccessInvite) (AccessInvite, error) {
	var id uuid.UUID
	err := s.pool.QueryRow(ctx, `
		INSERT INTO access_invites (org_id, project_id, created_by, profile, pull_request, github_login,
			secret_hash, token_ttl_seconds, max_concurrent_jobs, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id`,
		i.OrgID, i.ProjectID, i.CreatedBy, i.Profile, i.PullRequest, i.GitHubLogin,
		i.SecretHash, i.TokenTTLSeconds, i.MaxConcurrentJobs, i.ExpiresAt).Scan(&id)
	if err != nil {
		return AccessInvite{}, err
	}
	return s.Invite(ctx, id)
}

func (s *Store) Invite(ctx context.Context, id uuid.UUID) (AccessInvite, error) {
	return scanInvite(s.pool.QueryRow(ctx, `
		SELECT `+inviteCols+` FROM access_invites i JOIN projects p ON p.id = i.project_id
		WHERE i.id = $1`, id))
}

func (s *Store) ProjectInvites(ctx context.Context, projectID uuid.UUID) ([]AccessInvite, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+inviteCols+` FROM access_invites i JOIN projects p ON p.id = i.project_id
		WHERE i.project_id = $1 ORDER BY i.created_at DESC LIMIT 200`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AccessInvite{}
	for rows.Next() {
		i, err := scanInvite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// RevokeInvite marks the invite revoked and deletes the token it minted, so
// revocation cuts off a contributor who already claimed it.
func (s *Store) RevokeInvite(ctx context.Context, projectID, id uuid.UUID) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var tokenID *uuid.UUID
	err = tx.QueryRow(ctx, `
		UPDATE access_invites SET revoked_at = COALESCE(revoked_at, now())
		WHERE id = $1 AND project_id = $2 RETURNING token_id`, id, projectID).Scan(&tokenID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if tokenID != nil {
		if _, err := tx.Exec(ctx, `DELETE FROM api_tokens WHERE id = $1`, *tokenID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// ClaimInvite consumes a pending invite and mints its token in one
// transaction. The token belongs to the inviter's user row, so it can never
// outrank the inviter; scopes, project, PR and cap narrow it.
func (s *Store) ClaimInvite(ctx context.Context, id uuid.UUID, githubID int64, name, prefix, hash string, scopes []string) (AccessInvite, APIToken, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return AccessInvite{}, APIToken{}, err
	}
	defer tx.Rollback(ctx)
	inv, err := scanInvite(tx.QueryRow(ctx, `
		SELECT `+inviteCols+` FROM access_invites i JOIN projects p ON p.id = i.project_id
		WHERE i.id = $1 FOR UPDATE OF i`, id))
	if err != nil {
		return AccessInvite{}, APIToken{}, err
	}
	if inv.State(time.Now()) != "pending" {
		return AccessInvite{}, APIToken{}, ErrInviteUnavailable
	}
	expires := time.Now().Add(time.Duration(inv.TokenTTLSeconds) * time.Second)
	var t APIToken
	err = tx.QueryRow(ctx, `
		INSERT INTO api_tokens (user_id, name, prefix, token_hash, scopes, expires_at, projects, labels,
			max_concurrent_jobs, pull_request, github_login)
		VALUES ($1, $2, $3, $4, $5, $6, $7, '{}', $8, $9, $10)
		RETURNING `+apiTokenCols,
		inv.CreatedBy, name, prefix, hash, scopes, expires, []string{inv.ProjectSlug},
		inv.MaxConcurrentJobs, inv.PullRequest, inv.GitHubLogin).Scan(t.scanDest()...)
	if err != nil {
		return AccessInvite{}, APIToken{}, fmt.Errorf("mint invite token: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE access_invites SET claimed_at = now(), claimed_github_id = $2, token_id = $3 WHERE id = $1`,
		id, githubID, t.ID); err != nil {
		return AccessInvite{}, APIToken{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return AccessInvite{}, APIToken{}, err
	}
	now := time.Now()
	inv.ClaimedAt, inv.TokenID = &now, &t.ID
	return inv, t, nil
}
