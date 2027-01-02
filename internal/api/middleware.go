package api

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/store"
)

const (
	ctxUser        = "kern.user"
	ctxAuthKind    = "kern.auth_kind"
	ctxRunner      = "kern.runner"
	ctxCacheJob    = "kern.cache_job"
	ctxAPIScopes   = "kern.api_scopes"
	ctxTokenName   = "kern.token_name"
	ctxTokenPrefix = "kern.token_prefix"
)

func contextWithTimeout(c *gin.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(c.Request.Context(), d)
}

// requireAuth accepts either an API token (Authorization: Bearer) or the session cookie.
// Cookie-authenticated writes must come from an allowed origin to block CSRF.
func (s *Server) requireAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		if token := bearer(c); token != "" {
			user, grant, err := s.Store.UserByAPIToken(c.Request.Context(), auth.HashToken(token))
			if err != nil {
				s.authLookup(c, err, "API token is invalid or expired")
				return
			}
			c.Set(ctxUser, user)
			c.Set(ctxAuthKind, "api_token")
			c.Set(ctxAPIScopes, grant.Scopes)
			c.Set(ctxTokenID, grant.ID)
			c.Set(ctxTokenName, grant.Name)
			c.Set(ctxTokenPrefix, grant.Prefix)
			c.Set(ctxTokenProjects, grant.Projects)
			c.Set(ctxTokenLabels, grant.Labels)
			c.Set(ctxTokenCap, grant.MaxConcurrent)
			c.Set(ctxTokenPR, grant.PullRequest)
			c.Set(ctxTokenGitHub, grant.GitHubLogin)
			c.Next()
			return
		}
		if cookie, err := c.Cookie(auth.SessionCookie); err == nil && cookie != "" {
			user, err := s.Store.UserBySession(c.Request.Context(), auth.HashToken(cookie))
			if err != nil {
				s.authLookup(c, err, "session is invalid or expired")
				return
			}
			// Origin check for state-changing requests.
			if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
				if !s.originAllowed(c.GetHeader("Origin")) {
					fail(c, http.StatusForbidden, "csrf", "request origin is not allowed")
					return
				}
			}
			c.Set(ctxUser, user)
			c.Set(ctxAuthKind, "session")
			c.Next()
			return
		}
		fail(c, http.StatusUnauthorized, "unauthenticated", "authentication required")
	}
}

// roleRank orders org roles; owner outranks admin outranks member.
func roleRank(role string) int {
	switch role {
	case "owner":
		return 3
	case "admin":
		return 2
	case "member":
		return 1
	default:
		return 0
	}
}

// requireRole gates a route to users whose org role is at least min.
// It applies to sessions and API tokens alike.
func (s *Server) requireRole(min string) gin.HandlerFunc {
	need := roleRank(min)
	return func(c *gin.Context) {
		user, ok := currentUser(c)
		if !ok {
			fail(c, http.StatusUnauthorized, "unauthenticated", "authentication required")
			return
		}
		if roleRank(user.Role) < need {
			fail(c, http.StatusForbidden, "forbidden", "requires the "+min+" role")
			return
		}
		c.Next()
	}
}

// scopeRank orders API token scopes; admin outranks write outranks read.
func scopeRank(scope string) int {
	switch scope {
	case "admin":
		return 3
	case "write":
		return 2
	case "read":
		return 1
	default:
		return 0
	}
}

// scopeAllows reports whether the request carries at least the min scope.
// Session-authenticated requests carry no scopes and always pass.
func scopeAllows(c *gin.Context, min string) bool {
	if c.GetString(ctxAuthKind) != "api_token" {
		return true
	}
	have := 0
	if list, ok := c.Get(ctxAPIScopes); ok {
		if scopes, ok := list.([]string); ok {
			for _, sc := range scopes {
				if scopeRank(sc) > have {
					have = scopeRank(sc)
				}
			}
		}
	}
	return have >= scopeRank(min)
}

// requireScope constrains API tokens only — session-authenticated requests
// (the dashboard) are full-power.
func (s *Server) requireScope(min string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !scopeAllows(c, min) {
			fail(c, http.StatusForbidden, "insufficient_scope", "token requires the "+min+" scope")
			return
		}
		c.Next()
	}
}

// securityHeaders sets a strict baseline on every response. Fonts and map
// data are served from this origin; the only optional script origin is
// Cloudflare Insights, enabled explicitly by configuration.
func (s *Server) securityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		scriptSrc := "'self'"
		if s.Cfg != nil && s.Cfg.CSPCloudflareInsights {
			scriptSrc += " https://static.cloudflareinsights.com"
		}
		csp := "default-src 'self'; script-src " + scriptSrc + "; " +
			"style-src 'self' 'unsafe-inline'; " +
			"font-src 'self' data:; " +
			"img-src 'self' data: https://raw.githubusercontent.com https://avatars.githubusercontent.com; " +
			"connect-src 'self'; " +
			"frame-ancestors 'none'; base-uri 'self'; form-action 'self' https://github.com"
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("X-Frame-Options", "DENY")
		c.Header("Referrer-Policy", "no-referrer")
		c.Header("Content-Security-Policy", csp)
		if s.Cfg != nil && s.Cfg.Env == "production" && strings.HasPrefix(s.Cfg.PublicBaseURL, "https://") {
			c.Header("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		c.Next()
	}
}

// auditTokenWrites records every successful non-MCP write made with an API
// token (CLI, scripts, direct HTTP) with the acting token identity. MCP tool
// writes emit their own tool-specific rows via auditAsMeta.
func (s *Server) auditTokenWrites() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()
		if c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead || c.Request.Method == http.MethodOptions {
			return
		}
		if c.GetString(ctxAuthKind) != "api_token" || c.Writer.Status() >= 400 {
			return
		}
		route := c.FullPath()
		if strings.HasSuffix(route, "/mcp") {
			return
		}
		user, ok := currentUser(c)
		if !ok {
			return
		}
		meta := map[string]any{"method": c.Request.Method, "route": route}
		if id, ok := tokenID(c); ok {
			meta["token_id"] = id.String()
		}
		if name := c.GetString(ctxTokenName); name != "" {
			meta["token_name"] = name
		}
		if prefix := c.GetString(ctxTokenPrefix); prefix != "" {
			meta["token_prefix"] = prefix
		}
		target := c.Param("project")
		if target == "" {
			target = c.Param("id")
		}
		if target == "" {
			target = c.Param("name")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		s.Store.AuditMeta(ctx, user.OrgID, &user.ID, "api.write", strings.TrimSpace(route+" "+target), meta)
	}
}

func (s *Server) originAllowed(origin string) bool {
	if origin == "" {
		// Non-browser clients do not send Origin; cookies are still HttpOnly and random.
		return s.Cfg.Env == "development"
	}
	if s.Cfg.Env == "development" {
		return true
	}
	for _, allowed := range s.Cfg.AllowedOrigins {
		if strings.EqualFold(origin, allowed) {
			return true
		}
	}
	return false
}

func bearer(c *gin.Context) string {
	h := c.GetHeader("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

func currentUser(c *gin.Context) (store.User, bool) {
	v, ok := c.Get(ctxUser)
	if !ok {
		return store.User{}, false
	}
	u, ok := v.(store.User)
	return u, ok
}

// authLookup maps a failed credential lookup: a missing row is a 401, but a
// store failure is a server error — flattening both to 401 reports an outage
// as revoked credentials (fleet-wide "invalid_token" on a full postgres disk).
func (s *Server) authLookup(c *gin.Context, err error, notFoundMsg string) {
	if errors.Is(err, store.ErrNotFound) {
		fail(c, http.StatusUnauthorized, "invalid_token", notFoundMsg)
		return
	}
	s.internalError(c, err)
}

// requireRunner authenticates runner agents with their per-runner token.
func (s *Server) requireRunner() gin.HandlerFunc {
	return func(c *gin.Context) {
		token := bearer(c)
		if token == "" {
			fail(c, http.StatusUnauthorized, "unauthenticated", "runner token required")
			return
		}
		if !strings.HasPrefix(token, auth.RunnerPrefix) {
			fail(c, http.StatusUnauthorized, "invalid_token", "not a runner token")
			return
		}
		runner, err := s.Store.RunnerByToken(c.Request.Context(), auth.HashToken(token))
		if err != nil {
			s.authLookup(c, err, "runner token is invalid or revoked")
			return
		}
		c.Set(ctxRunner, runner)
		c.Next()
	}
}

func currentRunner(c *gin.Context) (store.Runner, bool) {
	v, ok := c.Get(ctxRunner)
	if !ok {
		return store.Runner{}, false
	}
	r, ok := v.(store.Runner)
	return r, ok
}

// requireCacheClient authenticates the GitHub cache-service protocol: either
// a runner token (lease-checked downstream) or a kc1 job token minted at
// claim time and exposed to steps as ACTIONS_RUNTIME_TOKEN. The job token is
// HMAC-bound to one jobID, so untrusted job code cannot reach runner-wide
// endpoints with it.
func (s *Server) requireCacheClient() gin.HandlerFunc {
	return func(c *gin.Context) {
		token := bearer(c)
		if token == "" {
			fail(c, http.StatusUnauthorized, "unauthenticated", "runner or job token required")
			return
		}
		if strings.HasPrefix(token, auth.RunnerPrefix) {
			runner, err := s.Store.RunnerByToken(c.Request.Context(), auth.HashToken(token))
			if err != nil {
				s.authLookup(c, err, "runner token is invalid or revoked")
				return
			}
			c.Set(ctxRunner, runner)
			c.Next()
			return
		}
		jobID, ok := s.parseCacheJobToken(token)
		if !ok {
			fail(c, http.StatusUnauthorized, "invalid_token", "not a runner or job token")
			return
		}
		c.Set(ctxCacheJob, jobID)
		c.Next()
	}
}

func (s *Server) joinTokenValid(token string) bool {
	want := s.Cfg.RunnerJoinToken
	if want == "" || token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(want)) == 1
}

// loginLimiter is a brute-force guard. Production servers back it with
// Postgres (login_attempts) so every API replica shares the same failure
// buckets; newLoginLimiter without a store is the in-memory test/fallback path.
type loginLimiter struct {
	mu       sync.Mutex
	attempts map[string][]time.Time
	limit    int
	window   time.Duration
	store    *store.Store
}

func newLoginLimiter(limit int, window time.Duration) *loginLimiter {
	return &loginLimiter{attempts: map[string][]time.Time{}, limit: limit, window: window}
}

func newLoginLimiterWithStore(st *store.Store, limit int, window time.Duration) *loginLimiter {
	l := newLoginLimiter(limit, window)
	l.store = st
	return l
}

func (l *loginLimiter) allow(ctx context.Context, key string) bool {
	if l == nil {
		return true
	}
	if l.store != nil {
		n, err := l.store.LoginAttempts(ctx, key, l.window)
		if err == nil {
			return n < l.limit
		}
	}
	return l.allowMemory(key)
}

func (l *loginLimiter) allowMemory(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	kept := l.attempts[key][:0]
	for _, t := range l.attempts[key] {
		if now.Sub(t) < l.window {
			kept = append(kept, t)
		}
	}
	l.attempts[key] = kept
	return len(kept) < l.limit
}

func (l *loginLimiter) record(ctx context.Context, key string) {
	if l == nil {
		return
	}
	if l.store != nil {
		if err := l.store.RecordLoginAttempt(ctx, key, l.window); err == nil {
			return
		}
	}
	l.recordMemory(key)
}

func (l *loginLimiter) recordMemory(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.attempts[key] = append(l.attempts[key], time.Now())
}

func (l *loginLimiter) reset(ctx context.Context, key string) {
	if l == nil {
		return
	}
	if l.store != nil {
		_ = l.store.ResetLoginAttempts(ctx, key)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.attempts, key)
}
