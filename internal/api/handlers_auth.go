package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/store"
)

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (s *Server) login(c *gin.Context) {
	var req loginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", "email and password are required")
		return
	}
	key := c.ClientIP() + "|" + strings.ToLower(req.Email)
	if !s.limiter.allow(c.Request.Context(), key) {
		fail(c, http.StatusTooManyRequests, "rate_limited", "too many login attempts; try again later")
		return
	}
	user, err := s.Store.UserByEmail(c.Request.Context(), strings.ToLower(strings.TrimSpace(req.Email)))
	if err != nil || !auth.VerifyPassword(user.PasswordHash, req.Password) {
		s.invalidCredentials(c, err, key)
		return
	}
	s.limiter.reset(c.Request.Context(), key)

	token, hash, err := auth.NewToken("")
	if err != nil {
		s.internalError(c, err)
		return
	}
	expires := time.Now().Add(s.Cfg.SessionTTL)
	if err := s.Store.CreateSession(c.Request.Context(), user.ID, hash, expires); err != nil {
		s.internalError(c, err)
		return
	}
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(auth.SessionCookie, token, int(s.Cfg.SessionTTL.Seconds()), "/", "", s.Cfg.Env == "production", true)
	s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "auth.login", user.Email)
	c.JSON(http.StatusOK, gin.H{"user": user, "expires_at": expires})
}

// cliToken is the kern CLI login path: password credentials in, an API token
// out. It shares the login rate limiter and never mints a session cookie, so it
// needs no CSRF origin check.
type cliTokenRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	Name     string `json:"name"`
	Days     int    `json:"days"`
}

func (s *Server) cliToken(c *gin.Context) {
	var req cliTokenRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", "email and password are required")
		return
	}
	key := c.ClientIP() + "|" + strings.ToLower(req.Email)
	if !s.limiter.allow(c.Request.Context(), key) {
		fail(c, http.StatusTooManyRequests, "rate_limited", "too many login attempts; try again later")
		return
	}
	user, err := s.Store.UserByEmail(c.Request.Context(), strings.ToLower(strings.TrimSpace(req.Email)))
	if err != nil || !auth.VerifyPassword(user.PasswordHash, req.Password) {
		s.invalidCredentials(c, err, key)
		return
	}
	s.limiter.reset(c.Request.Context(), key)
	if req.Name == "" {
		req.Name = "kern-cli"
	}
	var expires *time.Time
	if req.Days > 0 {
		t := time.Now().Add(time.Duration(req.Days) * 24 * time.Hour)
		expires = &t
	}
	token, hash, err := auth.NewToken(auth.APIPrefix)
	if err != nil {
		s.internalError(c, err)
		return
	}
	// Role ceiling (#368): a member's CLI token may not carry the admin
	// scope — that would outlive a later demotion and bypass requireRole.
	scopes := []string{"read", "write", "admin"}
	if roleRank(user.Role) < roleRank("admin") {
		scopes = []string{"read", "write"}
	}
	rec, err := s.Store.CreateAPIToken(c.Request.Context(), user.ID, req.Name,
		auth.TokenPrefix(token), hash, scopes, expires, nil, nil, 0)
	if err != nil {
		s.internalError(c, err)
		return
	}
	s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "token.create", req.Name)
	c.JSON(http.StatusCreated, gin.H{"token": token, "record": rec,
		"user": gin.H{"email": user.Email, "org_id": user.OrgID}})
}

// invalidCredentials answers a failed password login: a wrong email or
// password is a rate-limited 401, but a store failure is a server error —
// not a credential mismatch.
func (s *Server) invalidCredentials(c *gin.Context, err error, key string) {
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.internalError(c, err)
		return
	}
	s.limiter.record(c.Request.Context(), key)
	fail(c, http.StatusUnauthorized, "invalid_credentials", "email or password is incorrect")
}

func (s *Server) logout(c *gin.Context) {
	if cookie, err := c.Cookie(auth.SessionCookie); err == nil && cookie != "" {
		_ = s.Store.DeleteSession(c.Request.Context(), auth.HashToken(cookie))
	}
	c.SetCookie(auth.SessionCookie, "", -1, "/", "", s.Cfg.Env == "production", true)
	c.Status(http.StatusNoContent)
}

func (s *Server) me(c *gin.Context) {
	user, ok := currentUser(c)
	if !ok {
		fail(c, http.StatusUnauthorized, "unauthenticated", "authentication required")
		return
	}
	prefs, err := s.Store.UserPrefs(c.Request.Context(), user.ID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	if login := c.GetString(ctxTokenGitHub); login != "" {
		// Invite tokens are owned by the inviter; the contributor holding one
		// must not learn the inviter's email or name.
		user.Email, user.Name = "", "@"+login
	}
	out := gin.H{"user": user, "prefs": prefs}
	if c.GetString(ctxAuthKind) == "api_token" {
		scopes, _ := c.Get(ctxAPIScopes)
		out["grant"] = gin.H{
			"scopes": scopes, "projects": tokenProjects(c), "labels": tokenLabels(c),
			"max_concurrent_jobs": tokenCap(c), "pull_request": tokenPR(c),
			"github_login": c.GetString(ctxTokenGitHub),
		}
	}
	c.JSON(http.StatusOK, out)
}

// putPrefs replaces the caller's preference object (theme and friends).
// The shape is client-owned; the only guard is a size cap so a runaway
// client cannot stuff megabytes into every /auth/me response.
func (s *Server) putPrefs(c *gin.Context) {
	user, _ := currentUser(c)
	var req struct {
		Prefs map[string]any `json:"prefs"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Prefs == nil {
		fail(c, http.StatusBadRequest, "invalid_body", "prefs object is required")
		return
	}
	raw, err := json.Marshal(req.Prefs)
	if err != nil || len(raw) > 8192 {
		fail(c, http.StatusBadRequest, "invalid_body", "prefs must be a JSON object under 8 KiB")
		return
	}
	if err := s.Store.PutUserPrefs(c.Request.Context(), user.ID, req.Prefs); err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"prefs": req.Prefs})
}

// currentSessionHash is the hash of the caller's session cookie, empty for
// API-token auth. It identifies "this device" in session lists without ever
// exposing the token.
func (s *Server) currentSessionHash(c *gin.Context) string {
	if cookie, err := c.Cookie(auth.SessionCookie); err == nil && cookie != "" {
		return auth.HashToken(cookie)
	}
	return ""
}

// listSessions shows the caller's live login sessions; the current one is
// flagged so the UI can label it.
func (s *Server) listSessions(c *gin.Context) {
	user, _ := currentUser(c)
	sessions, err := s.Store.ListSessions(c.Request.Context(), user.ID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	cur := s.currentSessionHash(c)
	for i := range sessions {
		sessions[i].Current = cur != "" && sessions[i].TokenHash == cur
	}
	c.JSON(http.StatusOK, gin.H{"sessions": sessions})
}

// revokeSession deletes one of the caller's own sessions by id.
func (s *Server) revokeSession(c *gin.Context) {
	user, _ := currentUser(c)
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_id", "session id must be a uuid")
		return
	}
	if err := s.Store.DeleteSessionByID(c.Request.Context(), user.ID, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			fail(c, http.StatusNotFound, "not_found", "session not found")
			return
		}
		s.internalError(c, err)
		return
	}
	s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "session.revoke", id.String())
	c.Status(http.StatusNoContent)
}

// revokeOtherSessions signs the user out everywhere except the session making
// the call. API-token callers have no session to keep, so every web session
// is revoked — the token itself stays valid.
func (s *Server) revokeOtherSessions(c *gin.Context) {
	user, _ := currentUser(c)
	n, err := s.Store.DeleteOtherSessions(c.Request.Context(), user.ID, s.currentSessionHash(c))
	if err != nil {
		s.internalError(c, err)
		return
	}
	s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "session.revoke_others", fmt.Sprintf("%d revoked", n))
	c.JSON(http.StatusOK, gin.H{"revoked": n})
}

type createTokenRequest struct {
	Name          string   `json:"name"`
	Scopes        []string `json:"scopes"`
	Days          int      `json:"days"`
	Projects      []string `json:"projects"`
	Labels        []string `json:"labels"`
	MaxConcurrent int      `json:"max_concurrent"`
}

func (s *Server) createToken(c *gin.Context) {
	user, _ := currentUser(c)
	var req createTokenRequest
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Name) == "" {
		fail(c, http.StatusBadRequest, "invalid_body", "token name is required")
		return
	}
	scopes := req.Scopes
	if len(scopes) == 0 {
		scopes = []string{"read"}
	}
	for _, sc := range scopes {
		switch sc {
		case "read", "write", "admin":
		default:
			fail(c, http.StatusBadRequest, "invalid_scope", "scopes must be read, write or admin")
			return
		}
	}
	projects, err := cleanGrantList("project", req.Projects, true)
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_grant", err.Error())
		return
	}
	labels, err := cleanGrantList("label", req.Labels, false)
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_grant", err.Error())
		return
	}
	if req.MaxConcurrent < 0 || req.MaxConcurrent > 128 {
		fail(c, http.StatusBadRequest, "invalid_grant", "max_concurrent must be between 0 and 128")
		return
	}
	// Role ceiling (#368): only org admins and owners may mint tokens that
	// carry the admin scope, regardless of the caller's auth kind.
	if roleRank(user.Role) < roleRank("admin") && maxScope(scopes) == "admin" {
		fail(c, http.StatusForbidden, "role_denied", "only org admins can mint admin-scoped tokens")
		return
	}
	// A scoped token must not mint a wider one. Sessions are unrestricted.
	if c.GetString(ctxAuthKind) == "api_token" {
		if !scopeAllows(c, maxScope(scopes)) {
			fail(c, http.StatusForbidden, "insufficient_scope", "token cannot mint a broader scope than its own")
			return
		}
		if err := narrowList("project", tokenProjects(c), projects); err != nil {
			fail(c, http.StatusForbidden, "grant_denied", err.Error())
			return
		}
		if err := narrowList("label", tokenLabels(c), labels); err != nil {
			fail(c, http.StatusForbidden, "grant_denied", err.Error())
			return
		}
		// A capped token cannot mint an uncapped or more generous one.
		if own := tokenCap(c); own > 0 && (req.MaxConcurrent == 0 || req.MaxConcurrent > own) {
			fail(c, http.StatusForbidden, "grant_denied", "a capped token cannot mint a higher or unlimited job cap")
			return
		}
	}
	var expires *time.Time
	if req.Days > 0 {
		t := time.Now().Add(time.Duration(req.Days) * 24 * time.Hour)
		expires = &t
	}
	token, hash, err := auth.NewToken(auth.APIPrefix)
	if err != nil {
		s.internalError(c, err)
		return
	}
	rec, err := s.Store.CreateAPIToken(c.Request.Context(), user.ID, req.Name, auth.TokenPrefix(token), hash, scopes, expires, projects, labels, req.MaxConcurrent)
	if err != nil {
		s.internalError(c, err)
		return
	}
	s.Store.AuditMeta(c.Request.Context(), user.OrgID, &user.ID, "token.create", req.Name, map[string]any{
		"scopes": scopes, "projects": projects, "labels": labels, "max_concurrent": req.MaxConcurrent,
	})
	c.JSON(http.StatusCreated, gin.H{"token": token, "record": rec})
}

func (s *Server) listTokens(c *gin.Context) {
	user, _ := currentUser(c)
	tokens, err := s.Store.ListAPITokens(c.Request.Context(), user.ID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	// A scoped token only sees itself. Listing the operator's other tokens
	// would leak their names and prefixes to a tenant.
	if own, ok := tokenID(c); ok && grantRestricted(c) {
		kept := tokens[:0]
		for _, t := range tokens {
			if t.ID == own {
				kept = append(kept, t)
			}
		}
		tokens = kept
	}
	c.JSON(http.StatusOK, gin.H{"tokens": tokens})
}

func (s *Server) deleteToken(c *gin.Context) {
	user, _ := currentUser(c)
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_id", "token id must be a uuid")
		return
	}
	if own, ok := tokenID(c); ok && grantRestricted(c) && own != id {
		fail(c, http.StatusForbidden, "grant_denied", "a scoped token can only revoke itself")
		return
	}
	if err := s.Store.DeleteAPIToken(c.Request.Context(), user.ID, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			fail(c, http.StatusNotFound, "not_found", "token not found")
			return
		}
		s.internalError(c, err)
		return
	}
	s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "token.delete", id.String())
	c.Status(http.StatusNoContent)
}
