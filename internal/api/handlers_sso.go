package api

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/oidc"
	"github.com/dvorinka/kern/internal/store"
)

const (
	ssoFlowTTL         = 10 * time.Minute
	ssoStateCookie     = "kern_oidc_state"
	ssoStateCookiePath = "/api/v1/auth/oidc"
	ssoProvider        = "oidc"
)

// initOIDCSSO builds the generic OIDC SSO client once. An empty
// KERN_OIDC_ISSUER leaves SSO disabled while local password login stays on.
func (s *Server) initOIDCSSO() {
	if s.OIDCSSO != nil || s.Cfg == nil || strings.TrimSpace(s.Cfg.OIDCSSOIssuer) == "" {
		return
	}
	s.OIDCSSO = oidc.NewClient(oidc.ClientConfig{
		Issuer:       s.Cfg.OIDCSSOIssuer,
		ClientID:     s.Cfg.OIDCSSOClientID,
		ClientSecret: s.Cfg.OIDCSSOClientSecret,
		RedirectURL:  s.Cfg.OIDCSSORedirectURL,
		Scopes:       s.Cfg.OIDCSSOScopes,
	})
	if s.Log != nil {
		s.Log.Info("generic OIDC SSO enabled",
			zap.String("issuer", s.Cfg.OIDCSSOIssuer),
			zap.String("default_role", s.Cfg.OIDCSSODefaultRole),
			zap.Bool("jit", s.Cfg.OIDCSSOJIT))
	}
}

func ssoRandomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// safeSSONextPath allows only a local absolute path; scheme-relative,
// backslash, control-character, and absolute-URL values fall back to "/".
func safeSSONextPath(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 {
		return "/"
	}
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return "/"
	}
	if strings.ContainsAny(raw, "\\\r\n\t\x00") {
		return "/"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || !strings.HasPrefix(u.Path, "/") ||
		strings.HasPrefix(u.Path, "//") {
		return "/"
	}
	return raw
}

// resolveSSORole maps token role/group claims through KERN_OIDC_ROLE_MAP.
// Highest mapped role wins (owner > admin > member); no match uses
// KERN_OIDC_DEFAULT_ROLE.
func (s *Server) resolveSSORole(claims map[string]any) string {
	def := "member"
	claimName := "groups"
	if s.Cfg != nil {
		if r := strings.ToLower(strings.TrimSpace(s.Cfg.OIDCSSODefaultRole)); r != "" && roleRank(r) > 0 {
			def = r
		}
		if c := strings.TrimSpace(s.Cfg.OIDCSSORoleClaim); c != "" {
			claimName = c
		}
	}
	if s.Cfg == nil || len(s.Cfg.OIDCSSORoleMap) == 0 {
		return def
	}
	var rawValues []string
	switch v := claims[claimName].(type) {
	case string:
		rawValues = []string{v}
	case []string:
		rawValues = v
	case []any:
		for _, item := range v {
			if str, ok := item.(string); ok {
				rawValues = append(rawValues, str)
			}
		}
	}
	best := ""
	bestRank := 0
	for _, raw := range rawValues {
		group := strings.TrimSpace(raw)
		if group == "" {
			continue
		}
		role, ok := s.Cfg.OIDCSSORoleMap[group]
		if !ok {
			continue
		}
		role = strings.ToLower(strings.TrimSpace(role))
		rank := roleRank(role)
		if rank > bestRank {
			best, bestRank = role, rank
		}
	}
	if best == "" {
		return def
	}
	return best
}

// oidcLogin starts SSO: persists PKCE verifier, state, nonce, and safe next
// path in oidc_flows, binds state to an HttpOnly cookie, and redirects to the
// provider authorization endpoint.
func (s *Server) oidcLogin(c *gin.Context) {
	if s.OIDCSSO == nil || s.Cfg == nil || strings.TrimSpace(s.Cfg.OIDCSSOIssuer) == "" {
		fail(c, http.StatusNotFound, "oidc_disabled", "SSO is not configured")
		return
	}
	ctx, cancel := contextWithTimeout(c, 15*time.Second)
	defer cancel()
	state, err := ssoRandomToken()
	if err != nil {
		s.internalError(c, err)
		return
	}
	nonce, err := ssoRandomToken()
	if err != nil {
		s.internalError(c, err)
		return
	}
	verifier, err := oidc.NewCodeVerifier()
	if err != nil {
		s.internalError(c, err)
		return
	}
	authURL, err := s.OIDCSSO.AuthCodeURL(ctx, state, nonce, verifier)
	if err != nil {
		if s.Log != nil {
			s.Log.Warn("SSO discovery failed", zap.Error(err))
		}
		fail(c, http.StatusBadGateway, "oidc_discovery_failed", "could not load the SSO provider configuration")
		return
	}
	flow := store.OIDCFlow{
		State:        state,
		Nonce:        nonce,
		CodeVerifier: verifier,
		NextPath:     safeSSONextPath(c.Query("next")),
		ExpiresAt:    time.Now().Add(ssoFlowTTL),
	}
	if err := s.Store.CreateOIDCFlow(ctx, flow); err != nil {
		s.internalError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(ssoStateCookie, state, int(ssoFlowTTL.Seconds()), ssoStateCookiePath,
		"", s.Cfg.Env == "production", true)
	c.Redirect(http.StatusFound, authURL)
}

// oidcCallback completes SSO: verifies state cookie/flow single-use, exchanges
// the code with PKCE, validates the ID token, enforces email_verified, links
// or JIT-provisions the account, syncs the mapped org role, and issues a
// normal revocable kern_session cookie.
func (s *Server) oidcCallback(c *gin.Context) {
	if s.OIDCSSO == nil || s.Cfg == nil || strings.TrimSpace(s.Cfg.OIDCSSOIssuer) == "" {
		fail(c, http.StatusNotFound, "oidc_disabled", "SSO is not configured")
		return
	}
	ctx, cancel := contextWithTimeout(c, 20*time.Second)
	defer cancel()

	cookieState, _ := c.Cookie(ssoStateCookie)
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(ssoStateCookie, "", -1, ssoStateCookiePath, "", s.Cfg.Env == "production", true)

	if providerErr := strings.TrimSpace(c.Query("error")); providerErr != "" {
		if len(providerErr) > 80 {
			providerErr = providerErr[:80]
		}
		fail(c, http.StatusBadRequest, "oidc_denied", "SSO provider returned error: "+providerErr)
		return
	}
	state := strings.TrimSpace(c.Query("state"))
	code := strings.TrimSpace(c.Query("code"))
	if state == "" || code == "" {
		fail(c, http.StatusBadRequest, "invalid_request", "state and code query parameters are required")
		return
	}
	if cookieState == "" || subtle.ConstantTimeCompare([]byte(cookieState), []byte(state)) != 1 {
		fail(c, http.StatusBadRequest, "invalid_state", "SSO state does not match this browser session")
		return
	}
	flow, err := s.Store.ConsumeOIDCFlow(ctx, state)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			fail(c, http.StatusBadRequest, "invalid_state", "SSO state is invalid, expired, or already used")
			return
		}
		s.internalError(c, err)
		return
	}
	nextPath := safeSSONextPath(flow.NextPath)

	tokens, err := s.OIDCSSO.ExchangeCode(ctx, code, flow.CodeVerifier)
	if err != nil {
		if s.Log != nil {
			s.Log.Warn("SSO token exchange failed", zap.Error(err))
		}
		fail(c, http.StatusBadGateway, "token_exchange_failed", "SSO token exchange failed")
		return
	}
	idToken, err := s.OIDCSSO.VerifyIDToken(ctx, tokens.IDToken, flow.Nonce)
	if err != nil {
		switch {
		case errors.Is(err, oidc.ErrNonceMismatch):
			fail(c, http.StatusUnauthorized, "invalid_nonce", "ID token nonce does not match the login flow")
		case errors.Is(err, oidc.ErrDiscovery):
			if s.Log != nil {
				s.Log.Warn("SSO discovery failed", zap.Error(err))
			}
			fail(c, http.StatusBadGateway, "oidc_discovery_failed", "could not load the SSO provider configuration")
		default:
			fail(c, http.StatusUnauthorized, "invalid_id_token", "ID token validation failed")
		}
		return
	}
	if strings.TrimSpace(idToken.Email) == "" {
		fail(c, http.StatusForbidden, "email_missing", "SSO provider returned no email claim")
		return
	}
	if !idToken.EmailVerified {
		fail(c, http.StatusForbidden, "email_unverified", "SSO provider did not assert email_verified=true")
		return
	}
	email := strings.ToLower(strings.TrimSpace(idToken.Email))
	role := s.resolveSSORole(idToken.Claims)

	var user store.User
	identity, err := s.Store.AuthIdentityBySubject(ctx, ssoProvider, idToken.Subject)
	switch {
	case err == nil:
		user, err = s.Store.UserInOrg(ctx, identity.UserID, identity.OrgID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				fail(c, http.StatusForbidden, "not_org_member", "account is no longer a member of the linked organization")
				return
			}
			s.internalError(c, err)
			return
		}
		if user.Role != role {
			if err := s.Store.SetMemberRole(ctx, identity.OrgID, identity.UserID, role); err != nil {
				switch {
				case errors.Is(err, store.ErrConflict):
					fail(c, http.StatusConflict, "role_conflict", err.Error())
				case errors.Is(err, store.ErrNotFound):
					fail(c, http.StatusForbidden, "not_org_member", "account is no longer a member of the linked organization")
				default:
					s.internalError(c, err)
				}
				return
			}
			user.Role = role
		}
	case errors.Is(err, store.ErrNotFound):
		existing, lookupErr := s.Store.UserByEmailFold(ctx, email)
		switch {
		case lookupErr == nil:
			if existing.OrgID == uuid.Nil {
				fail(c, http.StatusForbidden, "not_org_member", "account is not a member of an organization")
				return
			}
			user, err = s.Store.LinkOIDCIdentityAndRole(ctx, existing.OrgID, existing.ID,
				idToken.Subject, email, role)
			if err != nil {
				switch {
				case errors.Is(err, store.ErrConflict):
					fail(c, http.StatusConflict, "conflict", err.Error())
				case errors.Is(err, store.ErrNotFound):
					fail(c, http.StatusForbidden, "not_org_member", "account is not a member of an organization")
				default:
					s.internalError(c, err)
				}
				return
			}
		case errors.Is(lookupErr, store.ErrNotFound):
			if !s.Cfg.OIDCSSOJIT {
				fail(c, http.StatusForbidden, "user_not_provisioned",
					"no KERN account matches this email and JIT provisioning is disabled")
				return
			}
			org, orgErr := s.Store.FirstOrg(ctx)
			if orgErr != nil {
				s.internalError(c, orgErr)
				return
			}
			user, err = s.Store.ProvisionOIDCUser(ctx, org.ID, email, idToken.Name, idToken.Subject, role)
			if err != nil {
				switch {
				case errors.Is(err, store.ErrExists):
					fail(c, http.StatusConflict, "conflict", "account was created concurrently; retry SSO sign-in")
				case errors.Is(err, store.ErrConflict):
					fail(c, http.StatusConflict, "conflict", err.Error())
				default:
					s.internalError(c, err)
				}
				return
			}
		default:
			s.internalError(c, lookupErr)
			return
		}
	default:
		s.internalError(c, err)
		return
	}

	token, hash, err := auth.NewToken("")
	if err != nil {
		s.internalError(c, err)
		return
	}
	ttl := s.Cfg.SessionTTL
	if ttl <= 0 {
		ttl = 14 * 24 * time.Hour
	}
	expires := time.Now().Add(ttl)
	if err := s.Store.CreateSession(ctx, user.ID, hash, expires); err != nil {
		s.internalError(c, err)
		return
	}
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(auth.SessionCookie, token, int(ttl.Seconds()), "/", "",
		s.Cfg.Env == "production", true)
	s.Store.AuditMeta(ctx, user.OrgID, &user.ID, "auth.login", user.Email,
		map[string]any{"provider": ssoProvider, "role": user.Role})
	c.Header("Cache-Control", "no-store")
	c.Redirect(http.StatusFound, nextPath)
}
