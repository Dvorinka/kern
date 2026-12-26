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
)

var ErrNotFound = errors.New("not found")

// ErrArtifactQuota rejects an artifact insert that would push the project's
// live artifact bytes over its quota. quotaBytes <= 0 means unlimited.
var ErrArtifactQuota = errors.New("artifact quota exceeded")

// ErrOrgBlobQuota rejects an artifact insert that would push the org's live
// artifact bytes over KERN_ORG_BLOB_QUOTA_MB. Zero disables the check.
var ErrOrgBlobQuota = errors.New("organization blob quota exceeded")

// ErrOrgRunQuota rejects a run insert beyond KERN_ORG_MAX_RUNS_PER_HOUR.
var ErrOrgRunQuota = errors.New("organization run rate limit exceeded")

// ErrConflict marks a state guard violation (e.g. demoting the last owner).
var ErrConflict = errors.New("conflict")

// Bootstrap creates the default organization and admin user when they do not exist.
func (s *Store) Bootstrap(ctx context.Context, orgSlug, orgName, email, name, passwordHash string) (User, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback(ctx)

	var orgID uuid.UUID
	err = tx.QueryRow(ctx, `
		INSERT INTO orgs (slug, name) VALUES ($1, $2)
		ON CONFLICT (slug) DO UPDATE SET name = orgs.name
		RETURNING id`, orgSlug, orgName).Scan(&orgID)
	if err != nil {
		return User{}, fmt.Errorf("bootstrap org: %w", err)
	}

	var userID uuid.UUID
	err = tx.QueryRow(ctx, `
		INSERT INTO users (email, name, password_hash) VALUES ($1, $2, $3)
		ON CONFLICT (email) DO UPDATE SET name = users.name
		RETURNING id`, email, name, passwordHash).Scan(&userID)
	if err != nil {
		return User{}, fmt.Errorf("bootstrap user: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO org_members (org_id, user_id, role) VALUES ($1, $2, 'owner')
		ON CONFLICT DO NOTHING`, orgID, userID); err != nil {
		return User{}, fmt.Errorf("bootstrap membership: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return User{}, err
	}
	return s.UserByEmail(ctx, email)
}

func (s *Store) UserByEmail(ctx context.Context, email string) (User, error) {
	var u User
	err := s.pool.QueryRow(ctx, `
		SELECT u.id, u.email, u.name, u.password_hash, u.created_at,
		       COALESCE(m.org_id, '00000000-0000-0000-0000-000000000000'::uuid),
		       COALESCE(m.role, 'member')
		FROM users u
		LEFT JOIN org_members m ON m.user_id = u.id
		WHERE u.email = $1
		ORDER BY m.created_at
		LIMIT 1`, email).
		Scan(&u.ID, &u.Email, &u.Name, &u.PasswordHash, &u.CreatedAt, &u.OrgID, &u.Role)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

// OrgUserIDsByEmail resolves org members by email. Missing emails are an error.
// Returned ids are lowercase uuid strings, matching environments.reviewers.
func (s *Store) OrgUserIDsByEmail(ctx context.Context, orgID uuid.UUID, emails []string) ([]string, error) {
	if len(emails) == 0 {
		return []string{}, nil
	}
	want := make([]string, len(emails))
	for i, e := range emails {
		want[i] = strings.ToLower(strings.TrimSpace(e))
	}
	rows, err := s.pool.Query(ctx, `
		SELECT lower(u.email), u.id::text
		FROM users u
		JOIN org_members m ON m.user_id = u.id
		WHERE m.org_id = $1 AND lower(u.email) = ANY($2)`, orgID, want)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := map[string]string{}
	for rows.Next() {
		var email, id string
		if err := rows.Scan(&email, &id); err != nil {
			return nil, err
		}
		found[email] = id
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(want))
	var missing []string
	seen := map[string]bool{}
	for _, email := range want {
		if seen[email] {
			continue
		}
		seen[email] = true
		id, ok := found[email]
		if !ok {
			missing = append(missing, email)
			continue
		}
		ids = append(ids, id)
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("unknown org member: %s", strings.Join(missing, ", "))
	}
	return ids, nil
}

func (s *Store) UserByID(ctx context.Context, id uuid.UUID) (User, error) {
	var u User
	err := s.pool.QueryRow(ctx, `
		SELECT u.id, u.email, u.name, u.password_hash, u.created_at,
		       COALESCE(m.org_id, '00000000-0000-0000-0000-000000000000'::uuid),
		       COALESCE(m.role, 'member')
		FROM users u
		LEFT JOIN org_members m ON m.user_id = u.id
		WHERE u.id = $1
		ORDER BY m.created_at
		LIMIT 1`, id).
		Scan(&u.ID, &u.Email, &u.Name, &u.PasswordHash, &u.CreatedAt, &u.OrgID, &u.Role)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

type Member struct {
	ID        uuid.UUID `json:"id"`
	Email     string    `json:"email"`
	Name      string    `json:"name"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`
}

// UserOrg is one org membership returned to the authenticated user.
type UserOrg struct {
	ID        uuid.UUID `json:"id"`
	Slug      string    `json:"slug"`
	Name      string    `json:"name"`
	Role      string    `json:"role"`
	Active    bool      `json:"active"`
	CreatedAt time.Time `json:"created_at"`
}

// OrgsForUser lists every org the user belongs to, oldest membership first.
func (s *Store) OrgsForUser(ctx context.Context, userID uuid.UUID) ([]UserOrg, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT o.id, o.slug, o.name, m.role, m.created_at
		FROM org_members m JOIN orgs o ON o.id = m.org_id
		WHERE m.user_id = $1
		ORDER BY m.created_at, o.created_at`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UserOrg{}
	for rows.Next() {
		var o UserOrg
		if err := rows.Scan(&o.ID, &o.Slug, &o.Name, &o.Role, &o.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// CreateOrg creates an org and makes userID its owner in one transaction.
func (s *Store) CreateOrg(ctx context.Context, userID uuid.UUID, slug, name string) (UserOrg, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return UserOrg{}, err
	}
	defer tx.Rollback(ctx)
	var o UserOrg
	err = tx.QueryRow(ctx, `
		INSERT INTO orgs (slug, name) VALUES ($1, $2)
		RETURNING id, slug, name, created_at`, slug, name).
		Scan(&o.ID, &o.Slug, &o.Name, &o.CreatedAt)
	if err != nil {
		if strings.Contains(err.Error(), "duplicate key") || strings.Contains(err.Error(), "23505") {
			return UserOrg{}, fmt.Errorf("%w: org slug already exists", ErrExists)
		}
		return UserOrg{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO org_members (org_id, user_id, role) VALUES ($1, $2, 'owner')`,
		o.ID, userID); err != nil {
		return UserOrg{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return UserOrg{}, err
	}
	o.Role = "owner"
	return o, nil
}

// SwitchSessionOrg sets a session's active org after verifying the session's
// user is a member. A non-member (or foreign org id) returns ErrNotFound so
// callers cannot probe org existence.
func (s *Store) SwitchSessionOrg(ctx context.Context, tokenHash string, orgID uuid.UUID) (User, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback(ctx)
	var userID uuid.UUID
	err = tx.QueryRow(ctx, `
		SELECT user_id FROM sessions
		WHERE token_hash = $1 AND expires_at > now()
		FOR UPDATE`, tokenHash).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, err
	}
	var role string
	err = tx.QueryRow(ctx, `
		SELECT role FROM org_members WHERE org_id = $1 AND user_id = $2`,
		orgID, userID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE sessions SET active_org_id = $2 WHERE token_hash = $1`,
		tokenHash, orgID); err != nil {
		return User{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return User{}, err
	}
	return s.UserBySession(ctx, tokenHash)
}

func (s *Store) Members(ctx context.Context, orgID uuid.UUID) ([]Member, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT u.id, u.email, u.name, m.role, m.created_at
		FROM org_members m JOIN users u ON u.id = m.user_id
		WHERE m.org_id = $1 ORDER BY m.created_at`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Member{}
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.ID, &m.Email, &m.Name, &m.Role, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// CreateMember inserts a user and grants them an org membership in one
// transaction. A duplicate email returns ErrExists-flavored text for the API
// to map to 409.
func (s *Store) CreateMember(ctx context.Context, orgID uuid.UUID, email, name, passwordHash, role string) (User, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback(ctx)
	var userID uuid.UUID
	err = tx.QueryRow(ctx, `
		INSERT INTO users (email, name, password_hash) VALUES ($1, $2, $3)
		RETURNING id`, email, name, passwordHash).Scan(&userID)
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
	if err := tx.Commit(ctx); err != nil {
		return User{}, err
	}
	return s.UserByEmail(ctx, email)
}

// SetMemberRole updates a member's role. The last owner cannot be demoted —
// checked inside the transaction so a concurrent demotion cannot race it.
func (s *Store) SetMemberRole(ctx context.Context, orgID, userID uuid.UUID, role string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var current string
	err = tx.QueryRow(ctx, `
		SELECT role FROM org_members WHERE org_id = $1 AND user_id = $2 FOR UPDATE`,
		orgID, userID).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if current == "owner" && role != "owner" {
		var owners int
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*) FROM org_members WHERE org_id = $1 AND role = 'owner'`,
			orgID).Scan(&owners); err != nil {
			return err
		}
		if owners <= 1 {
			return fmt.Errorf("%w: cannot demote the last owner", ErrConflict)
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE org_members SET role = $3 WHERE org_id = $1 AND user_id = $2`,
		orgID, userID, role); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RemoveMember deletes a membership plus the user's sessions and API tokens,
// so a removed member cannot authenticate at all. The last owner cannot be
// removed.
func (s *Store) RemoveMember(ctx context.Context, orgID, userID uuid.UUID) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var current string
	err = tx.QueryRow(ctx, `
		SELECT role FROM org_members WHERE org_id = $1 AND user_id = $2 FOR UPDATE`,
		orgID, userID).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if current == "owner" {
		var owners int
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*) FROM org_members WHERE org_id = $1 AND role = 'owner'`,
			orgID).Scan(&owners); err != nil {
			return err
		}
		if owners <= 1 {
			return fmt.Errorf("%w: cannot remove the last owner", ErrConflict)
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM org_members WHERE org_id = $1 AND user_id = $2`, orgID, userID); err != nil {
		return err
	}
	// Multi-org memberships keep their sessions; only a user left with no
	// memberships loses every session and token (single-org behavior).
	var remaining int
	if err := tx.QueryRow(ctx,
		`SELECT COUNT(*) FROM org_members WHERE user_id = $1`, userID).Scan(&remaining); err != nil {
		return err
	}
	if remaining == 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM api_tokens WHERE user_id = $1`, userID); err != nil {
			return err
		}
	} else {
		if _, err := tx.Exec(ctx, `
			UPDATE sessions SET active_org_id = NULL
			WHERE user_id = $1 AND active_org_id = $2`, userID, orgID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *Store) CreateSession(ctx context.Context, userID uuid.UUID, tokenHash string, expiresAt time.Time) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO sessions (user_id, token_hash, expires_at) VALUES ($1, $2, $3)`,
		userID, tokenHash, expiresAt)
	return err
}

func (s *Store) UserBySession(ctx context.Context, tokenHash string) (User, error) {
	var u User
	err := s.pool.QueryRow(ctx, `
		SELECT u.id, u.email, u.name, u.password_hash, u.created_at,
		       COALESCE(m.org_id, '00000000-0000-0000-0000-000000000000'::uuid),
		       COALESCE(m.role, 'member')
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		LEFT JOIN org_members m ON m.user_id = u.id
		WHERE s.token_hash = $1 AND s.expires_at > now()
		ORDER BY CASE WHEN m.org_id = s.active_org_id THEN 0 ELSE 1 END, m.created_at
		LIMIT 1`, tokenHash).
		Scan(&u.ID, &u.Email, &u.Name, &u.PasswordHash, &u.CreatedAt, &u.OrgID, &u.Role)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, tokenHash)
	return err
}

// SessionInfo is one active login session. TokenHash is internal — it lets the
// API mark the caller's current session without ever exposing the hash.
type SessionInfo struct {
	ID        uuid.UUID `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Current   bool      `json:"current"`
	TokenHash string    `json:"-"`
}

// ListSessions returns a user's unexpired sessions, newest first.
func (s *Store) ListSessions(ctx context.Context, userID uuid.UUID) ([]SessionInfo, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, token_hash, created_at, expires_at
		FROM sessions WHERE user_id = $1 AND expires_at > now()
		ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SessionInfo{}
	for rows.Next() {
		var se SessionInfo
		if err := rows.Scan(&se.ID, &se.TokenHash, &se.CreatedAt, &se.ExpiresAt); err != nil {
			return nil, err
		}
		out = append(out, se)
	}
	return out, rows.Err()
}

// DeleteSessionByID removes one of the user's own sessions.
func (s *Store) DeleteSessionByID(ctx context.Context, userID, id uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1 AND id = $2`, userID, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteOtherSessions removes every session of the user except keepHash —
// the "sign out everywhere else" path. Returns the number revoked.
func (s *Store) DeleteOtherSessions(ctx context.Context, userID uuid.UUID, keepHash string) (int64, error) {
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM sessions WHERE user_id = $1 AND token_hash <> $2`, userID, keepHash)
	return tag.RowsAffected(), err
}

type APIToken struct {
	ID       uuid.UUID `json:"id"`
	Name     string    `json:"name"`
	Prefix   string    `json:"prefix"`
	Scopes   []string  `json:"scopes"`
	Projects []string  `json:"projects"`
	Labels   []string  `json:"labels"`
	// MaxConcurrentJobs caps in-progress jobs this token's dispatches may
	// hold at once. 0 is uncapped.
	MaxConcurrentJobs int `json:"max_concurrent_jobs"`
	// PullRequest narrows a project-scoped token to one PR's runs; 0 is none.
	PullRequest int `json:"pull_request"`
	// GitHubLogin is the verified account a contributor invite was claimed by.
	GitHubLogin string     `json:"github_login"`
	LastUsedAt  *time.Time `json:"last_used_at"`
	ExpiresAt   *time.Time `json:"expires_at"`
	CreatedAt   time.Time  `json:"created_at"`
}

const apiTokenCols = `id, name, prefix, scopes, projects, labels, max_concurrent_jobs, pull_request, github_login, last_used_at, expires_at, created_at`

func (t *APIToken) scanDest() []any {
	return []any{&t.ID, &t.Name, &t.Prefix, &t.Scopes, &t.Projects, &t.Labels, &t.MaxConcurrentJobs, &t.PullRequest, &t.GitHubLogin, &t.LastUsedAt, &t.ExpiresAt, &t.CreatedAt}
}

// textArray stores an empty slice as '{}' so a NOT NULL text[] never sees NULL.
func textArray(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func (s *Store) CreateAPIToken(ctx context.Context, userID uuid.UUID, name, prefix, hash string, scopes []string, expiresAt *time.Time, projects, labels []string, maxConcurrent int) (APIToken, error) {
	var t APIToken
	err := s.pool.QueryRow(ctx, `
		INSERT INTO api_tokens (user_id, name, prefix, token_hash, scopes, expires_at, projects, labels, max_concurrent_jobs)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING `+apiTokenCols,
		userID, name, prefix, hash, scopes, expiresAt, textArray(projects), textArray(labels), maxConcurrent).
		Scan(t.scanDest()...)
	return t, err
}

func (s *Store) ListAPITokens(ctx context.Context, userID uuid.UUID) ([]APIToken, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+apiTokenCols+`
		FROM api_tokens WHERE user_id = $1 ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []APIToken{}
	for rows.Next() {
		var t APIToken
		if err := rows.Scan(t.scanDest()...); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) DeleteAPIToken(ctx context.Context, userID, id uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM api_tokens WHERE user_id = $1 AND id = $2`, userID, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// TokenGrant is what an API token is allowed to do beyond the user's role.
// Empty Projects or Labels means unrestricted. ID is the token row.
type TokenGrant struct {
	ID            uuid.UUID
	Name          string
	Prefix        string
	Scopes        []string
	Projects      []string
	Labels        []string
	MaxConcurrent int
	// PullRequest > 0 limits the token to that PR's runs inside Projects.
	PullRequest int
	GitHubLogin string
}

func (s *Store) UserByAPIToken(ctx context.Context, hash string) (User, TokenGrant, error) {
	var u User
	var g TokenGrant
	err := s.pool.QueryRow(ctx, `
		SELECT t.id, t.name, t.prefix, u.id, u.email, u.name, u.password_hash, u.created_at,
		       COALESCE(m.org_id, '00000000-0000-0000-0000-000000000000'::uuid),
		       COALESCE(m.role, 'member'), t.scopes, t.projects, t.labels, t.max_concurrent_jobs,
		       t.pull_request, t.github_login
		FROM api_tokens t
		JOIN users u ON u.id = t.user_id
		LEFT JOIN org_members m ON m.user_id = u.id
		WHERE t.token_hash = $1 AND (t.expires_at IS NULL OR t.expires_at > now())
		ORDER BY m.created_at
		LIMIT 1`, hash).
		Scan(&g.ID, &g.Name, &g.Prefix, &u.ID, &u.Email, &u.Name, &u.PasswordHash, &u.CreatedAt, &u.OrgID, &u.Role, &g.Scopes, &g.Projects, &g.Labels, &g.MaxConcurrent, &g.PullRequest, &g.GitHubLogin)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, TokenGrant{}, ErrNotFound
	}
	if err != nil {
		return User{}, TokenGrant{}, err
	}
	// last_used_at is informational; throttle the row write to hourly so every
	// authenticated API request does not churn api_tokens (#374).
	_, _ = s.pool.Exec(ctx, `UPDATE api_tokens SET last_used_at = now()
		WHERE token_hash = $1 AND (last_used_at IS NULL OR last_used_at < now() - interval '1 hour')`, hash)
	return u, g, nil
}

// TouchAPIToken stamps last_used_at immediately. Used when an agent connects
// over MCP initialize so the Connect page shows the real last-connected time
// instead of waiting for the hourly throttled touch in UserByAPIToken.
func (s *Store) TouchAPIToken(ctx context.Context, id uuid.UUID) error {
	if id == uuid.Nil {
		return nil
	}
	_, err := s.pool.Exec(ctx, `UPDATE api_tokens SET last_used_at = now() WHERE id = $1`, id)
	return err
}

func (s *Store) Audit(ctx context.Context, orgID uuid.UUID, actor *uuid.UUID, action, target string) {
	s.AuditMeta(ctx, orgID, actor, action, target, nil)
}

// AuditMeta is Audit with a metadata payload for actions where the target
// string alone is not the record (e.g. the approved fix commands).
func (s *Store) AuditMeta(ctx context.Context, orgID uuid.UUID, actor *uuid.UUID, action, target string, meta map[string]any) {
	m, _ := json.Marshal(meta)
	_, _ = s.pool.Exec(ctx, `
		INSERT INTO audit_events (org_id, actor_user_id, action, target, metadata) VALUES ($1, $2, $3, $4, $5)`,
		orgID, actor, action, target, m)
}

// UserPrefs returns the caller's stored UI preferences, or an empty object
// when nothing was saved yet.
func (s *Store) UserPrefs(ctx context.Context, userID uuid.UUID) (map[string]any, error) {
	var raw []byte
	err := s.pool.QueryRow(ctx, `SELECT prefs FROM user_prefs WHERE user_id = $1`, userID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, err
	}
	prefs := map[string]any{}
	if err := json.Unmarshal(raw, &prefs); err != nil {
		return map[string]any{}, nil
	}
	return prefs, nil
}

// PutUserPrefs replaces the caller's preference object wholesale — the
// client owns the full shape, so partial-update semantics would surprise.
func (s *Store) PutUserPrefs(ctx context.Context, userID uuid.UUID, prefs map[string]any) error {
	raw, err := json.Marshal(prefs)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO user_prefs (user_id, prefs, updated_at) VALUES ($1, $2, now())
		ON CONFLICT (user_id) DO UPDATE SET prefs = $2, updated_at = now()`, userID, raw)
	return err
}

// CreatePRToken mints a project- and pull-request-scoped API token for the
// autonomous CI-fixer flow (R8.1). The token is narrowed to one PR's runs via
// the existing pull_request grant column; expiresAt bounds its lifetime.
func (s *Store) CreatePRToken(ctx context.Context, userID uuid.UUID, name, prefix, hash string, scopes []string, expiresAt *time.Time, projects []string, pullRequest int) (APIToken, error) {
	var t APIToken
	err := s.pool.QueryRow(ctx, `
		INSERT INTO api_tokens (user_id, name, prefix, token_hash, scopes, expires_at, projects, pull_request)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING `+apiTokenCols,
		userID, name, prefix, hash, scopes, expiresAt, textArray(projects), pullRequest).
		Scan(t.scanDest()...)
	return t, err
}

// OrgOwnerUserID returns the highest-privileged member of an org (owner, then
// admin, then earliest member) so auto-minted agent tokens are owned by a real
// user in the org.
func (s *Store) OrgOwnerUserID(ctx context.Context, orgID uuid.UUID) (uuid.UUID, error) {
	var id uuid.UUID
	err := s.pool.QueryRow(ctx, `
		SELECT m.user_id
		FROM org_members m
		WHERE m.org_id = $1
		ORDER BY CASE m.role WHEN 'owner' THEN 0 WHEN 'admin' THEN 1 ELSE 2 END, m.user_id
		LIMIT 1`, orgID).Scan(&id)
	return id, err
}
