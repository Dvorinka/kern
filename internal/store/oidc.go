package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// OIDCFlow is one server-side single-use authorization-code flow: PKCE
// verifier, OIDC nonce, and safe post-login redirect path.
type OIDCFlow struct {
	State        string
	Nonce        string
	CodeVerifier string
	NextPath     string
	ExpiresAt    time.Time
}

// CreateOIDCFlow stores a login flow and prunes expired flows so the table
// stays bounded by active login attempts.
func (s *Store) CreateOIDCFlow(ctx context.Context, flow OIDCFlow) error {
	_, _ = s.pool.Exec(ctx, `DELETE FROM oidc_flows WHERE expires_at <= now()`)
	_, err := s.pool.Exec(ctx, `
		INSERT INTO oidc_flows (state, nonce, code_verifier, next_path, expires_at)
		VALUES ($1, $2, $3, $4, $5)`,
		flow.State, flow.Nonce, flow.CodeVerifier, flow.NextPath, flow.ExpiresAt)
	return err
}

// ConsumeOIDCFlow atomically deletes and returns a live flow. A replayed or
// expired state returns ErrNotFound, enforcing single use and TTL.
func (s *Store) ConsumeOIDCFlow(ctx context.Context, state string) (OIDCFlow, error) {
	var flow OIDCFlow
	err := s.pool.QueryRow(ctx, `
		WITH removed AS (
			DELETE FROM oidc_flows WHERE state = $1
			RETURNING state, nonce, code_verifier, next_path, expires_at
		)
		SELECT state, nonce, code_verifier, next_path, expires_at
		FROM removed WHERE expires_at > now()`, state).
		Scan(&flow.State, &flow.Nonce, &flow.CodeVerifier, &flow.NextPath, &flow.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return OIDCFlow{}, ErrNotFound
	}
	return flow, err
}

// AuthIdentity links an external identity (provider + subject) to a local
// user inside a specific org. The unique (provider, subject) key keeps a
// subject from being re-bound to another account.
type AuthIdentity struct {
	ID        uuid.UUID
	UserID    uuid.UUID
	OrgID     uuid.UUID
	Provider  string
	Subject   string
	Email     string
	CreatedAt time.Time
}

// AuthIdentityBySubject resolves an external identity by provider + subject.
func (s *Store) AuthIdentityBySubject(ctx context.Context, provider, subject string) (AuthIdentity, error) {
	var id AuthIdentity
	err := s.pool.QueryRow(ctx, `
		SELECT id, user_id, org_id, provider, subject, email, created_at
		FROM auth_identities
		WHERE provider = $1 AND subject = $2`, provider, subject).
		Scan(&id.ID, &id.UserID, &id.OrgID, &id.Provider, &id.Subject, &id.Email, &id.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return AuthIdentity{}, ErrNotFound
	}
	return id, err
}

// UserByEmailFold resolves a user case-insensitively for OIDC email linking.
// The earliest org membership wins, matching password login.
func (s *Store) UserByEmailFold(ctx context.Context, email string) (User, error) {
	var u User
	err := s.pool.QueryRow(ctx, `
		SELECT u.id, u.email, u.name, u.password_hash, u.created_at,
		       COALESCE(m.org_id, '00000000-0000-0000-0000-000000000000'::uuid),
		       COALESCE(m.role, 'member')
		FROM users u
		LEFT JOIN org_members m ON m.user_id = u.id
		WHERE lower(u.email) = lower($1)
		ORDER BY m.created_at
		LIMIT 1`, strings.TrimSpace(email)).
		Scan(&u.ID, &u.Email, &u.Name, &u.PasswordHash, &u.CreatedAt, &u.OrgID, &u.Role)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

// UserInOrg returns a user only when they are a member of orgID, carrying the
// role of that specific membership. Cross-org users/memberships are ErrNotFound.
func (s *Store) UserInOrg(ctx context.Context, userID, orgID uuid.UUID) (User, error) {
	var u User
	err := s.pool.QueryRow(ctx, `
		SELECT u.id, u.email, u.name, u.password_hash, u.created_at, m.org_id, m.role
		FROM users u
		JOIN org_members m ON m.user_id = u.id AND m.org_id = $2
		WHERE u.id = $1`, userID, orgID).
		Scan(&u.ID, &u.Email, &u.Name, &u.PasswordHash, &u.CreatedAt, &u.OrgID, &u.Role)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

// LinkOIDCIdentityAndRole links a subject to an existing member of orgID and
// synchronizes that membership's role from IdP group mapping inside one
// transaction. The last owner cannot be demoted, and non-members are rejected.
func (s *Store) LinkOIDCIdentityAndRole(ctx context.Context, orgID, userID uuid.UUID, subject, email, role string) (User, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback(ctx)

	var current string
	err = tx.QueryRow(ctx, `
		SELECT role FROM org_members WHERE org_id = $1 AND user_id = $2 FOR UPDATE`,
		orgID, userID).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO auth_identities (user_id, org_id, provider, subject, email)
		VALUES ($1, $2, 'oidc', $3, $4)`, userID, orgID, subject, email); err != nil {
		if strings.Contains(err.Error(), "duplicate key") || strings.Contains(err.Error(), "23505") {
			return User{}, fmt.Errorf("%w: identity is already linked", ErrConflict)
		}
		return User{}, err
	}
	if current == "owner" && role != "owner" {
		var owners int
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*) FROM org_members WHERE org_id = $1 AND role = 'owner'`,
			orgID).Scan(&owners); err != nil {
			return User{}, err
		}
		if owners <= 1 {
			return User{}, fmt.Errorf("%w: cannot demote the last owner", ErrConflict)
		}
	}
	if current != role {
		if _, err := tx.Exec(ctx, `
			UPDATE org_members SET role = $3 WHERE org_id = $1 AND user_id = $2`,
			orgID, userID, role); err != nil {
			return User{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return User{}, err
	}
	return s.UserInOrg(ctx, userID, orgID)
}

// ProvisionOIDCUser atomically creates a JIT OIDC account (no local
// password), its membership in orgID, and its linked external identity.
func (s *Store) ProvisionOIDCUser(ctx context.Context, orgID uuid.UUID, email, name, subject, role string) (User, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	name = strings.TrimSpace(name)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback(ctx)

	var userID uuid.UUID
	err = tx.QueryRow(ctx, `
		INSERT INTO users (email, name, password_hash, auth_source)
		VALUES ($1, $2, '', 'oidc')
		RETURNING id`, email, name).Scan(&userID)
	if err != nil {
		if strings.Contains(err.Error(), "duplicate key") || strings.Contains(err.Error(), "23505") {
			return User{}, fmt.Errorf("%w: email already registered", ErrExists)
		}
		return User{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO org_members (org_id, user_id, role) VALUES ($1, $2, $3)`,
		orgID, userID, role); err != nil {
		return User{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO auth_identities (user_id, org_id, provider, subject, email)
		VALUES ($1, $2, 'oidc', $3, $4)`, userID, orgID, subject, email); err != nil {
		if strings.Contains(err.Error(), "duplicate key") || strings.Contains(err.Error(), "23505") {
			return User{}, fmt.Errorf("%w: identity is already linked", ErrConflict)
		}
		return User{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return User{}, err
	}
	return s.UserInOrg(ctx, userID, orgID)
}
