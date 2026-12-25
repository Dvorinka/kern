package api

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/config"
	"github.com/dvorinka/kern/internal/github"
	"github.com/dvorinka/kern/internal/store"
)

type ssoMockCode struct {
	challenge string
	claims    map[string]any
	alg       string
	kid       string
}

type ssoMockIDP struct {
	t      *testing.T
	server *httptest.Server

	mu            sync.Mutex
	keys          map[string]*rsa.PrivateKey
	activeKid     string
	codes         map[string]ssoMockCode
	discoveryHits int
	jwksHits      int
	tokenStatus   int
	tokenFailBody string
}

func newSSOMockIDP(t *testing.T) *ssoMockIDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	idp := &ssoMockIDP{
		t:         t,
		keys:      map[string]*rsa.PrivateKey{"kid-1": key},
		activeKid: "kid-1",
		codes:     map[string]ssoMockCode{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		idp.mu.Lock()
		idp.discoveryHits++
		idp.mu.Unlock()
		writeSSOJSON(w, map[string]any{
			"issuer":                                idp.server.URL,
			"authorization_endpoint":                idp.server.URL + "/auth",
			"token_endpoint":                        idp.server.URL + "/token",
			"jwks_uri":                              idp.server.URL + "/jwks",
			"token_endpoint_auth_methods_supported": []string{"client_secret_post"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, r *http.Request) {
		idp.mu.Lock()
		idp.jwksHits++
		keys := idp.jwksDocLocked()
		idp.mu.Unlock()
		writeSSOJSON(w, keys)
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		idp.mu.Lock()
		defer idp.mu.Unlock()
		if idp.tokenStatus != 0 {
			w.WriteHeader(idp.tokenStatus)
			_, _ = w.Write([]byte(idp.tokenFailBody))
			return
		}
		if r.Form.Get("grant_type") != "authorization_code" ||
			r.Form.Get("client_id") != "kern" || r.Form.Get("client_secret") != "secret" {
			http.Error(w, "bad client", http.StatusUnauthorized)
			return
		}
		spec, ok := idp.codes[r.Form.Get("code")]
		if !ok {
			http.Error(w, "unknown code", http.StatusBadRequest)
			return
		}
		delete(idp.codes, r.Form.Get("code"))
		if ssoCodeChallenge(r.Form.Get("code_verifier")) != spec.challenge {
			http.Error(w, "bad pkce verifier", http.StatusBadRequest)
			return
		}
		if r.Form.Get("redirect_uri") != "https://ci.example.com/api/v1/auth/oidc/callback" {
			http.Error(w, "bad redirect_uri", http.StatusBadRequest)
			return
		}
		alg := spec.alg
		if alg == "" {
			alg = "RS256"
		}
		kid := spec.kid
		if kid == "" {
			kid = idp.activeKid
		}
		token, err := signSSOTestToken(idp.keys[kid], kid, alg, spec.claims)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeSSOJSON(w, map[string]any{
			"access_token": "at", "token_type": "Bearer", "expires_in": 300, "id_token": token,
		})
	})
	idp.server = httptest.NewServer(mux)
	t.Cleanup(idp.server.Close)
	return idp
}

func (idp *ssoMockIDP) jwksDocLocked() map[string]any {
	keys := make([]map[string]any, 0, len(idp.keys))
	for kid, priv := range idp.keys {
		n := base64.RawURLEncoding.EncodeToString(priv.PublicKey.N.Bytes())
		e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(priv.PublicKey.E)).Bytes())
		keys = append(keys, map[string]any{
			"kty": "RSA", "use": "sig", "alg": "RS256", "kid": kid, "n": n, "e": e,
		})
	}
	return map[string]any{"keys": keys}
}

func (idp *ssoMockIDP) addCode(code, challenge string, claims map[string]any, alg, kid string) {
	idp.mu.Lock()
	defer idp.mu.Unlock()
	idp.codes[code] = ssoMockCode{challenge: challenge, claims: claims, alg: alg, kid: kid}
}

func (idp *ssoMockIDP) rotate(kid string) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		idp.t.Fatal(err)
	}
	idp.mu.Lock()
	defer idp.mu.Unlock()
	idp.keys = map[string]*rsa.PrivateKey{kid: key}
	idp.activeKid = kid
}

func writeSSOJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func ssoCodeChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func signSSOTestToken(key *rsa.PrivateKey, kid, alg string, claims map[string]any) (string, error) {
	header := map[string]any{"alg": alg, "typ": "JWT"}
	if kid != "" {
		header["kid"] = kid
	}
	hb, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	pb, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(pb)
	if alg == "none" {
		return signingInput + ".", nil
	}
	if alg != "RS256" {
		return signingInput + "." + base64.RawURLEncoding.EncodeToString([]byte("bogus")), nil
	}
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

type ssoTestEnv struct {
	t     *testing.T
	st    *store.Store
	org   store.Org
	owner store.User
	idp   *ssoMockIDP
	cfg   *config.Config
	s     *Server
	r     *gin.Engine
}

func setupSSOTestEnv(t *testing.T, mutate func(*config.Config)) *ssoTestEnv {
	t.Helper()
	dsn := os.Getenv("KERN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("KERN_TEST_DATABASE_URL not set")
	}
	if !strings.Contains(dsn, "kern_test") {
		t.Skip("refusing to run against a non-kern_test database")
	}
	ctx := context.Background()
	lockTestDB(t, ctx, dsn)
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx, dsn); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	owner, err := st.Bootstrap(ctx, "it-org", "IT Org", "it@kern.local", "IT", "x")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	org, err := st.FirstOrg(ctx)
	if err != nil {
		t.Fatalf("first org: %v", err)
	}
	idp := newSSOMockIDP(t)
	cfg := &config.Config{
		Env:                 "development",
		SessionSecret:       "test-session-secret-0123456789abcdef",
		SessionTTL:          time.Hour,
		PublicBaseURL:       "https://ci.example.com",
		OIDCSSOIssuer:       idp.server.URL,
		OIDCSSOClientID:     "kern",
		OIDCSSOClientSecret: "secret",
		OIDCSSORedirectURL:  "https://ci.example.com/api/v1/auth/oidc/callback",
		OIDCSSOScopes:       []string{"openid", "profile", "email"},
		OIDCSSORoleClaim:    "groups",
		OIDCSSORoleMap: map[string]string{
			"ci-members": "member", "ci-admins": "admin", "ci-owners": "owner",
		},
		OIDCSSODefaultRole: "member",
		OIDCSSOJIT:         false,
	}
	if mutate != nil {
		mutate(cfg)
	}
	s := &Server{Cfg: cfg, Store: st, Log: zap.NewNop(), GH: &github.Resolver{},
		limiter: newLoginLimiter(8, time.Minute)}
	gin.SetMode(gin.TestMode)
	r := s.buildRouter()
	return &ssoTestEnv{t: t, st: st, org: org, owner: owner, idp: idp, cfg: cfg, s: s, r: r}
}

func (e *ssoTestEnv) request(method, path, body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, c := range cookies {
		if c != nil {
			req.AddCookie(c)
		}
	}
	w := httptest.NewRecorder()
	e.r.ServeHTTP(w, req)
	return w
}

func findResponseCookie(w *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func (e *ssoTestEnv) claims(nonce, subject, email string, groups []string, verified bool) map[string]any {
	now := time.Now().Unix()
	return map[string]any{
		"iss":            e.idp.server.URL,
		"sub":            subject,
		"aud":            "kern",
		"iat":            now,
		"exp":            now + 300,
		"nonce":          nonce,
		"email":          email,
		"email_verified": verified,
		"name":           "SSO User",
		"groups":         groups,
	}
}

type loginStart struct {
	state       string
	code        string
	stateCookie string
	nonce       string
}

// beginLogin exercises GET /auth/oidc/login, validates the redirect + state
// cookie + PKCE parameters, registers a mock authorization code bound to the
// provided claims builder, and returns what the callback needs.
func (e *ssoTestEnv) beginLogin(next string, claimsFor func(nonce string) map[string]any, alg, kid string) loginStart {
	e.t.Helper()
	path := "/api/v1/auth/oidc/login"
	if next != "" {
		path += "?next=" + url.QueryEscape(next)
	}
	w := e.request(http.MethodGet, path, "")
	if w.Code != http.StatusFound {
		e.t.Fatalf("login = %d %s, want 302", w.Code, w.Body)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		e.t.Errorf("login Cache-Control = %q, want no-store", cc)
	}
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		e.t.Fatalf("parse redirect: %v", err)
	}
	if !strings.HasPrefix(loc.String(), e.idp.server.URL+"/auth?") {
		e.t.Fatalf("redirect = %s, want provider auth endpoint", loc)
	}
	q := loc.Query()
	if q.Get("response_type") != "code" || q.Get("client_id") != "kern" ||
		q.Get("redirect_uri") != e.cfg.OIDCSSORedirectURL ||
		q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" ||
		!strings.Contains(q.Get("scope"), "openid") ||
		q.Get("state") == "" || q.Get("nonce") == "" {
		e.t.Fatalf("authorize query = %s", loc.RawQuery)
	}
	stateCookie := findResponseCookie(w, ssoStateCookie)
	if stateCookie == nil || stateCookie.Value != q.Get("state") {
		e.t.Fatalf("state cookie = %+v, want state %q", stateCookie, q.Get("state"))
	}
	if !stateCookie.HttpOnly || stateCookie.Path != ssoStateCookiePath ||
		stateCookie.SameSite != http.SameSiteLaxMode {
		e.t.Fatalf("state cookie attributes = %+v", stateCookie)
	}
	code := "code-" + uuid.NewString()[:8]
	nonce := q.Get("nonce")
	e.idp.addCode(code, q.Get("code_challenge"), claimsFor(nonce), alg, kid)
	return loginStart{state: q.Get("state"), code: code, stateCookie: stateCookie.Value, nonce: nonce}
}

func (e *ssoTestEnv) callback(state, code, stateCookie string) *httptest.ResponseRecorder {
	e.t.Helper()
	path := "/api/v1/auth/oidc/callback?state=" + url.QueryEscape(state) + "&code=" + url.QueryEscape(code)
	var cookie *http.Cookie
	if stateCookie != "" {
		cookie = &http.Cookie{Name: ssoStateCookie, Value: stateCookie}
	}
	return e.request(http.MethodGet, path, "", cookie)
}

func (e *ssoTestEnv) meWithSession(sessionToken string) map[string]any {
	e.t.Helper()
	w := e.request(http.MethodGet, "/api/v1/auth/me", "", &http.Cookie{Name: auth.SessionCookie, Value: sessionToken})
	if w.Code != http.StatusOK {
		e.t.Fatalf("auth/me = %d %s", w.Code, w.Body)
	}
	var out struct {
		User struct {
			ID    string `json:"id"`
			Email string `json:"email"`
			Role  string `json:"role"`
			OrgID string `json:"org_id"`
		} `json:"user"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		e.t.Fatalf("decode me: %v", err)
	}
	return map[string]any{"id": out.User.ID, "email": out.User.Email, "role": out.User.Role, "org_id": out.User.OrgID}
}

func (e *ssoTestEnv) countRows(query string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.st.Pool().QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		e.t.Fatalf("count query: %v", err)
	}
	return n
}

func TestOIDCSSOHappyPathPKCEAndSession(t *testing.T) {
	env := setupSSOTestEnv(t, func(cfg *config.Config) { cfg.OIDCSSOJIT = true })
	email := "sso-happy-" + uuid.NewString()[:8] + "@example.com"
	subject := "sub-happy-" + uuid.NewString()[:8]

	start := env.beginLogin("/runs?tab=1", func(nonce string) map[string]any {
		return env.claims(nonce, subject, email, nil, true)
	}, "", "")
	w := env.callback(start.state, start.code, start.stateCookie)
	if w.Code != http.StatusFound {
		t.Fatalf("callback = %d %s, want 302", w.Code, w.Body)
	}
	if loc := w.Header().Get("Location"); loc != "/runs?tab=1" {
		t.Fatalf("callback redirect = %q, want safe next path", loc)
	}
	session := findResponseCookie(w, auth.SessionCookie)
	if session == nil || session.Value == "" || !session.HttpOnly || session.Path != "/" {
		t.Fatalf("session cookie = %+v", session)
	}
	me := env.meWithSession(session.Value)
	if me["email"] != email || me["role"] != "member" || me["org_id"] != env.org.ID.String() {
		t.Fatalf("me = %v", me)
	}
	if n := env.countRows(`SELECT count(*) FROM users WHERE email = $1 AND auth_source = 'oidc' AND password_hash = ''`, email); n != 1 {
		t.Fatalf("JIT oidc user rows = %d, want 1", n)
	}
	if n := env.countRows(`SELECT count(*) FROM auth_identities WHERE provider = 'oidc' AND subject = $1 AND email = $2`, subject, email); n != 1 {
		t.Fatalf("linked identity rows = %d, want 1", n)
	}
	if n := env.countRows(`SELECT count(*) FROM oidc_flows WHERE state = $1`, start.state); n != 0 {
		t.Fatalf("flow row survived callback: %d", n)
	}
	// The flow is single-use: replaying the callback cannot mint another session.
	replay := env.callback(start.state, start.code, start.stateCookie)
	if replay.Code != http.StatusBadRequest || !strings.Contains(replay.Body.String(), "invalid_state") {
		t.Fatalf("replayed callback = %d %s, want 400 invalid_state", replay.Code, replay.Body)
	}
	if findResponseCookie(replay, auth.SessionCookie) != nil {
		t.Fatal("replayed callback set a session cookie")
	}

	// Unsafe next values fall back to "/" instead of becoming open redirects.
	start2 := env.beginLogin("//evil.example/phish", func(nonce string) map[string]any {
		return env.claims(nonce, subject, email, nil, true)
	}, "", "")
	cb2 := env.callback(start2.state, start2.code, start2.stateCookie)
	if cb2.Code != http.StatusFound || cb2.Header().Get("Location") != "/" {
		t.Fatalf("unsafe next callback = %d Location=%q, want /", cb2.Code, cb2.Header().Get("Location"))
	}
}

func TestOIDCSSOStateAndNonceRejection(t *testing.T) {
	env := setupSSOTestEnv(t, func(cfg *config.Config) { cfg.OIDCSSOJIT = true })
	email := "sso-state-" + uuid.NewString()[:8] + "@example.com"
	subject := "sub-state-" + uuid.NewString()[:8]
	claimsFor := func(nonce string) map[string]any {
		return env.claims(nonce, subject, email, nil, true)
	}

	// State mismatch: query state differs from the browser-bound cookie.
	start := env.beginLogin("", claimsFor, "", "")
	w := env.callback("wrong-state", start.code, start.stateCookie)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_state") {
		t.Fatalf("state mismatch = %d %s, want 400 invalid_state", w.Code, w.Body)
	}
	// Missing state cookie (login CSRF / attacker-supplied flow).
	w = env.callback(start.state, start.code, "")
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_state") {
		t.Fatalf("missing state cookie = %d %s, want 400 invalid_state", w.Code, w.Body)
	}
	// Provider error parameter is refused without exchanging.
	errW := env.request(http.MethodGet, "/api/v1/auth/oidc/callback?error=access_denied", "")
	if errW.Code != http.StatusBadRequest || !strings.Contains(errW.Body.String(), "oidc_denied") {
		t.Fatalf("provider error = %d %s", errW.Code, errW.Body)
	}

	// Nonce mismatch: provider returns a token carrying a different nonce.
	badNonceStart := env.beginLogin("", func(nonce string) map[string]any {
		c := env.claims(nonce, subject, email, nil, true)
		c["nonce"] = "attacker-nonce"
		return c
	}, "", "")
	w = env.callback(badNonceStart.state, badNonceStart.code, badNonceStart.stateCookie)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "invalid_nonce") {
		t.Fatalf("nonce mismatch = %d %s, want 401 invalid_nonce", w.Code, w.Body)
	}
	if findResponseCookie(w, auth.SessionCookie) != nil {
		t.Fatal("nonce mismatch set a session cookie")
	}
	// alg=none tokens are rejected outright.
	noneStart := env.beginLogin("", claimsFor, "none", "kid-1")
	w = env.callback(noneStart.state, noneStart.code, noneStart.stateCookie)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "invalid_id_token") {
		t.Fatalf("alg none = %d %s, want 401 invalid_id_token", w.Code, w.Body)
	}
	if n := env.countRows(`SELECT count(*) FROM users WHERE email = $1`, email); n != 0 {
		t.Fatalf("failed logins created %d users", n)
	}
}

func TestOIDCSSOJWKSKidRotation(t *testing.T) {
	env := setupSSOTestEnv(t, func(cfg *config.Config) { cfg.OIDCSSOJIT = true })
	email := "sso-rotate-" + uuid.NewString()[:8] + "@example.com"
	subject := "sub-rotate-" + uuid.NewString()[:8]
	claimsFor := func(nonce string) map[string]any {
		return env.claims(nonce, subject, email, nil, true)
	}
	start := env.beginLogin("", claimsFor, "", "")
	w := env.callback(start.state, start.code, start.stateCookie)
	if w.Code != http.StatusFound {
		t.Fatalf("first login = %d %s", w.Code, w.Body)
	}
	env.idp.mu.Lock()
	before := env.idp.jwksHits
	env.idp.mu.Unlock()

	// Rotate the provider signing key and serve only the new kid.
	env.idp.rotate("kid-2")
	start2 := env.beginLogin("", claimsFor, "", "")
	w2 := env.callback(start2.state, start2.code, start2.stateCookie)
	if w2.Code != http.StatusFound {
		t.Fatalf("login after kid rotation = %d %s, want 302", w2.Code, w2.Body)
	}
	env.idp.mu.Lock()
	after := env.idp.jwksHits
	env.idp.mu.Unlock()
	if after <= before {
		t.Fatalf("JWKS was not refreshed for rotated kid: before=%d after=%d", before, after)
	}
	if n := env.countRows(`SELECT count(*) FROM users WHERE email = $1`, email); n != 1 {
		t.Fatalf("user rows after rotation = %d, want 1", n)
	}
	if n := env.countRows(`SELECT count(*) FROM auth_identities WHERE subject = $1`, subject); n != 1 {
		t.Fatalf("identity rows after rotation = %d, want 1", n)
	}
}

func TestOIDCSSOUnverifiedEmailRefusesLinkAndBreakGlassStays(t *testing.T) {
	env := setupSSOTestEnv(t, func(cfg *config.Config) { cfg.OIDCSSOJIT = true })
	suffix := uuid.NewString()[:8]
	email := "sso-local-" + suffix + "@example.com"
	password := "local-break-glass-pw"
	hash, err := auth.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	local, err := env.st.CreateMember(context.Background(), env.org.ID, email, "Local Admin", hash, "admin")
	if err != nil {
		t.Fatalf("create local user: %v", err)
	}
	subject := "sub-local-" + suffix

	// Unverified email matching an existing local account must not link.
	start := env.beginLogin("", func(nonce string) map[string]any {
		return env.claims(nonce, subject, email, []string{"ci-owners"}, false)
	}, "", "")
	w := env.callback(start.state, start.code, start.stateCookie)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "email_unverified") {
		t.Fatalf("unverified link = %d %s, want 403 email_unverified", w.Code, w.Body)
	}
	if n := env.countRows(`SELECT count(*) FROM auth_identities WHERE subject = $1`, subject); n != 0 {
		t.Fatalf("unverified email linked %d identities", n)
	}
	if n := env.countRows(`SELECT count(*) FROM org_members WHERE user_id = $1 AND role = 'admin'`, local.ID); n != 1 {
		t.Fatal("unverified email changed the local role")
	}
	if findResponseCookie(w, auth.SessionCookie) != nil {
		t.Fatal("unverified email set a session cookie")
	}

	// Verified email links the existing local account and syncs mapped role.
	verified := env.beginLogin("", func(nonce string) map[string]any {
		return env.claims(nonce, subject, email, []string{"ci-admins"}, true)
	}, "", "")
	w = env.callback(verified.state, verified.code, verified.stateCookie)
	if w.Code != http.StatusFound {
		t.Fatalf("verified link = %d %s", w.Code, w.Body)
	}
	session := findResponseCookie(w, auth.SessionCookie)
	if session == nil {
		t.Fatal("verified link did not set a session")
	}
	me := env.meWithSession(session.Value)
	if me["id"] != local.ID.String() || me["role"] != "admin" {
		t.Fatalf("linked me = %v, want local user %s admin", me, local.ID)
	}
	if n := env.countRows(`SELECT count(*) FROM auth_identities WHERE subject = $1 AND user_id = $2`, subject, local.ID); n != 1 {
		t.Fatalf("identity link rows = %d, want 1", n)
	}

	// Break-glass: local password login keeps working while SSO is enabled.
	w = env.request(http.MethodPost, "/api/v1/auth/login",
		`{"email":"`+email+`","password":"`+password+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("break-glass login = %d %s, want 200", w.Code, w.Body)
	}
	if findResponseCookie(w, auth.SessionCookie) == nil {
		t.Fatal("break-glass login did not set session cookie")
	}
}

func TestOIDCSSORolePrecedenceAndSync(t *testing.T) {
	env := setupSSOTestEnv(t, func(cfg *config.Config) { cfg.OIDCSSOJIT = true })

	// Unit-level precedence table with owner > admin > member and default.
	s := &Server{Cfg: env.cfg}
	for name, tc := range map[string]struct {
		claims map[string]any
		want   string
	}{
		"owner wins":     {map[string]any{"groups": []any{"ci-members", "ci-admins", "ci-owners"}}, "owner"},
		"admin + member": {map[string]any{"groups": []any{"ci-members", "ci-admins"}}, "admin"},
		"member mapped":  {map[string]any{"groups": []string{"ci-members"}}, "member"},
		"unmapped":       {map[string]any{"groups": []any{"other"}}, "member"},
		"missing claim":  {map[string]any{}, "member"},
		"string claim":   {map[string]any{"groups": "ci-admins"}, "admin"},
	} {
		if got := s.resolveSSORole(tc.claims); got != tc.want {
			t.Errorf("%s: resolveSSORole = %q, want %q", name, got, tc.want)
		}
	}
	s.Cfg = &config.Config{OIDCSSORoleClaim: "groups", OIDCSSORoleMap: map[string]string{"a": "admin"},
		OIDCSSODefaultRole: "owner"}
	if got := s.resolveSSORole(map[string]any{"groups": []any{"other"}}); got != "owner" {
		t.Fatalf("custom default role = %q, want owner", got)
	}

	// JIT login with multiple groups writes the highest role.
	suffix := uuid.NewString()[:8]
	email := "sso-role-" + suffix + "@example.com"
	subject := "sub-role-" + suffix
	start := env.beginLogin("", func(nonce string) map[string]any {
		return env.claims(nonce, subject, email, []string{"ci-members", "ci-admins", "ci-owners"}, true)
	}, "", "")
	w := env.callback(start.state, start.code, start.stateCookie)
	if w.Code != http.StatusFound {
		t.Fatalf("role callback = %d %s", w.Code, w.Body)
	}
	session := findResponseCookie(w, auth.SessionCookie)
	me := env.meWithSession(session.Value)
	if me["role"] != "owner" {
		t.Fatalf("JIT role = %v, want owner", me["role"])
	}

	// Next login with only admin mapping demotes the linked user.
	start2 := env.beginLogin("", func(nonce string) map[string]any {
		return env.claims(nonce, subject, email, []string{"ci-admins"}, true)
	}, "", "")
	w2 := env.callback(start2.state, start2.code, start2.stateCookie)
	if w2.Code != http.StatusFound {
		t.Fatalf("role sync callback = %d %s", w2.Code, w2.Body)
	}
	me2 := env.meWithSession(findResponseCookie(w2, auth.SessionCookie).Value)
	if me2["role"] != "admin" {
		t.Fatalf("synced role = %v, want admin", me2["role"])
	}
	// Unmapped groups fall back to the configured default (member here).
	start3 := env.beginLogin("", func(nonce string) map[string]any {
		return env.claims(nonce, subject, email, []string{"unmapped"}, true)
	}, "", "")
	w3 := env.callback(start3.state, start3.code, start3.stateCookie)
	if w3.Code != http.StatusFound {
		t.Fatalf("default role callback = %d %s", w3.Code, w3.Body)
	}
	me3 := env.meWithSession(findResponseCookie(w3, auth.SessionCookie).Value)
	if me3["role"] != "member" {
		t.Fatalf("default synced role = %v, want member", me3["role"])
	}
}

func TestOIDCSSOJITOffAndMeta(t *testing.T) {
	// JIT off: unknown user gets a clear refusal and no account/identity.
	env := setupSSOTestEnv(t, nil)
	email := "sso-nojit-" + uuid.NewString()[:8] + "@example.com"
	subject := "sub-nojit-" + uuid.NewString()[:8]
	start := env.beginLogin("", func(nonce string) map[string]any {
		return env.claims(nonce, subject, email, []string{"ci-admins"}, true)
	}, "", "")
	w := env.callback(start.state, start.code, start.stateCookie)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "user_not_provisioned") {
		t.Fatalf("JIT off login = %d %s, want 403 user_not_provisioned", w.Code, w.Body)
	}
	if n := env.countRows(`SELECT count(*) FROM users WHERE email = $1`, email); n != 0 {
		t.Fatalf("JIT off created %d users", n)
	}
	if n := env.countRows(`SELECT count(*) FROM auth_identities WHERE subject = $1`, subject); n != 0 {
		t.Fatalf("JIT off created %d identities", n)
	}
	if findResponseCookie(w, auth.SessionCookie) != nil {
		t.Fatal("JIT off refusal set a session cookie")
	}

	// Meta endpoint reports SSO fields publicly.
	metaW := env.request(http.MethodGet, "/api/v1/meta", "")
	if metaW.Code != http.StatusOK {
		t.Fatalf("meta = %d %s", metaW.Code, metaW.Body)
	}
	var meta map[string]any
	if err := json.Unmarshal(metaW.Body.Bytes(), &meta); err != nil {
		t.Fatal(err)
	}
	if meta["oidc_enabled"] != true || meta["oidc_issuer"] != env.idp.server.URL ||
		meta["oidc_default_role"] != "member" || meta["oidc_jit"] != false {
		t.Fatalf("meta = %v", meta)
	}
}

func TestOIDCSSODisabledRoutesMetaAndLocalLogin(t *testing.T) {
	disabled := setupSSOTestEnv(t, func(cfg *config.Config) {
		cfg.OIDCSSOIssuer = ""
		cfg.OIDCSSOClientID = ""
		cfg.OIDCSSOClientSecret = ""
		cfg.OIDCSSORedirectURL = ""
	})
	if w := disabled.request(http.MethodGet, "/api/v1/auth/oidc/login", ""); w.Code != http.StatusNotFound {
		t.Fatalf("disabled login = %d %s, want 404", w.Code, w.Body)
	}
	if w := disabled.request(http.MethodGet, "/api/v1/auth/oidc/callback?state=s&code=c", ""); w.Code != http.StatusNotFound {
		t.Fatalf("disabled callback = %d %s, want 404", w.Code, w.Body)
	}
	metaW := disabled.request(http.MethodGet, "/api/v1/meta", "")
	var meta map[string]any
	if err := json.Unmarshal(metaW.Body.Bytes(), &meta); err != nil {
		t.Fatal(err)
	}
	if meta["oidc_enabled"] != false || meta["oidc_issuer"] != "" {
		t.Fatalf("disabled meta = %v", meta)
	}
	hash, err := auth.HashPassword("disabled-sso-password")
	if err != nil {
		t.Fatal(err)
	}
	dsuffix := uuid.NewString()[:8]
	dmail := "sso-disabled-" + dsuffix + "@example.com"
	if _, err := disabled.st.CreateMember(context.Background(), disabled.org.ID, dmail, "Local", hash, "member"); err != nil {
		t.Fatal(err)
	}
	lw := disabled.request(http.MethodPost, "/api/v1/auth/login",
		`{"email":"`+dmail+`","password":"disabled-sso-password"}`)
	if lw.Code != http.StatusOK || findResponseCookie(lw, auth.SessionCookie) == nil {
		t.Fatalf("local login with SSO disabled = %d %s", lw.Code, lw.Body)
	}
}

func TestOIDCSSOOrgBindingIsolation(t *testing.T) {
	env := setupSSOTestEnv(t, func(cfg *config.Config) { cfg.OIDCSSOJIT = true })
	ctx := context.Background()
	suffix := uuid.NewString()[:8]
	email := "sso-org-" + suffix + "@example.com"
	hash, err := auth.HashPassword("org-isolation-password")
	if err != nil {
		t.Fatal(err)
	}
	userA, err := env.st.CreateMember(ctx, env.org.ID, email, "Org A User", hash, "member")
	if err != nil {
		t.Fatalf("create org A user: %v", err)
	}
	orgBUser, err := env.st.Bootstrap(ctx, "org-b-"+suffix, "Org B",
		"orgb-"+suffix+"@example.com", "Org B Owner", "x")
	if err != nil {
		t.Fatalf("bootstrap org B: %v", err)
	}
	orgBID := orgBUser.OrgID
	// Give userA a membership in org B with a distinct local role.
	if _, err := env.st.Pool().Exec(ctx, `
		INSERT INTO org_members (org_id, user_id, role) VALUES ($1, $2, 'member')`,
		orgBID, userA.ID); err != nil {
		t.Fatalf("add org B membership: %v", err)
	}
	subject := "sub-org-" + suffix
	start := env.beginLogin("", func(nonce string) map[string]any {
		return env.claims(nonce, subject, email, []string{"ci-owners"}, true)
	}, "", "")
	w := env.callback(start.state, start.code, start.stateCookie)
	if w.Code != http.StatusFound {
		t.Fatalf("org login = %d %s", w.Code, w.Body)
	}
	me := env.meWithSession(findResponseCookie(w, auth.SessionCookie).Value)
	if me["org_id"] != env.org.ID.String() || me["role"] != "owner" {
		t.Fatalf("me = %v, want org A owner", me)
	}
	var roleA, roleB, identityOrg string
	if err := env.st.Pool().QueryRow(ctx,
		`SELECT role FROM org_members WHERE org_id = $1 AND user_id = $2`, env.org.ID, userA.ID).Scan(&roleA); err != nil {
		t.Fatal(err)
	}
	if err := env.st.Pool().QueryRow(ctx,
		`SELECT role FROM org_members WHERE org_id = $1 AND user_id = $2`, orgBID, userA.ID).Scan(&roleB); err != nil {
		t.Fatal(err)
	}
	if err := env.st.Pool().QueryRow(ctx,
		`SELECT org_id FROM auth_identities WHERE subject = $1`, subject).Scan(&identityOrg); err != nil {
		t.Fatal(err)
	}
	if roleA != "owner" || roleB != "member" || identityOrg != env.org.ID.String() {
		t.Fatalf("org isolation broken: roleA=%s roleB=%s identityOrg=%s", roleA, roleB, identityOrg)
	}
}
