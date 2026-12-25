package oidc

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type clientTestIDP struct {
	server *httptest.Server

	mu            sync.Mutex
	keys          map[string]*rsa.PrivateKey
	activeKid     string
	discoveryHits int
	jwksHits      int
	codes         map[string]clientTestCode
	tokenClaims   map[string]any
	tokenAlg      string
	tokenKid      string
	tokenStatus   int
	tokenFailBody string
}

type clientTestCode struct {
	challenge string
}

func newClientTestIDP(t *testing.T) *clientTestIDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	idp := &clientTestIDP{
		keys:      map[string]*rsa.PrivateKey{"kid-1": key},
		activeKid: "kid-1",
		codes:     map[string]clientTestCode{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		idp.mu.Lock()
		idp.discoveryHits++
		idp.mu.Unlock()
		writeJSON(w, map[string]any{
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
		writeJSON(w, keys)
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
		code, ok := idp.codes[r.Form.Get("code")]
		if !ok {
			http.Error(w, "bad code", http.StatusBadRequest)
			return
		}
		delete(idp.codes, r.Form.Get("code"))
		if CodeChallengeS256(r.Form.Get("code_verifier")) != code.challenge {
			http.Error(w, "bad verifier", http.StatusBadRequest)
			return
		}
		claims := map[string]any{}
		for k, v := range idp.tokenClaims {
			claims[k] = v
		}
		alg := idp.tokenAlg
		if alg == "" {
			alg = "RS256"
		}
		kid := idp.tokenKid
		if kid == "" {
			kid = idp.activeKid
		}
		token, err := signTestIDToken(idp.keys[kid], kid, alg, claims)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]any{
			"access_token": "at", "token_type": "Bearer", "expires_in": 300, "id_token": token,
		})
	})
	idp.server = httptest.NewServer(mux)
	t.Cleanup(idp.server.Close)
	return idp
}

func (idp *clientTestIDP) jwksDocLocked() map[string]any {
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

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func signTestIDToken(key *rsa.PrivateKey, kid, alg string, claims map[string]any) (string, error) {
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

func testSSOClient(idp *clientTestIDP) *Client {
	return NewClient(ClientConfig{
		Issuer:       idp.server.URL,
		ClientID:     "kern",
		ClientSecret: "secret",
		RedirectURL:  "https://ci.example.com/api/v1/auth/oidc/callback",
		Scopes:       []string{"openid", "profile", "email", "groups"},
	})
}

func testIDTokenClaims(idp *clientTestIDP, nonce string) map[string]any {
	now := time.Now().Unix()
	return map[string]any{
		"iss":            idp.server.URL,
		"sub":            "sub-1",
		"aud":            "kern",
		"iat":            now,
		"exp":            now + 300,
		"nonce":          nonce,
		"email":          "user@example.com",
		"email_verified": true,
		"name":           "SSO User",
		"groups":         []string{"ci-admins"},
	}
}

func TestSSOClientHappyPathPKCEAndClaims(t *testing.T) {
	idp := newClientTestIDP(t)
	client := testSSOClient(idp)
	ctx := context.Background()

	verifier, err := NewCodeVerifier()
	if err != nil {
		t.Fatal(err)
	}
	if len(verifier) != 43 {
		t.Fatalf("verifier length = %d, want 43", len(verifier))
	}
	authURL, err := client.AuthCodeURL(ctx, "state-1", "nonce-1", verifier)
	if err != nil {
		t.Fatalf("AuthCodeURL: %v", err)
	}
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	for k, want := range map[string]string{
		"response_type":         "code",
		"client_id":             "kern",
		"redirect_uri":          "https://ci.example.com/api/v1/auth/oidc/callback",
		"scope":                 "openid profile email groups",
		"state":                 "state-1",
		"nonce":                 "nonce-1",
		"code_challenge_method": "S256",
		"code_challenge":        CodeChallengeS256(verifier),
	} {
		if q.Get(k) != want {
			t.Errorf("authorize %s = %q, want %q", k, q.Get(k), want)
		}
	}

	idp.mu.Lock()
	idp.codes["code-1"] = clientTestCode{challenge: q.Get("code_challenge")}
	idp.tokenClaims = testIDTokenClaims(idp, "nonce-1")
	idp.mu.Unlock()

	tokens, err := client.ExchangeCode(ctx, "code-1", verifier)
	if err != nil {
		t.Fatalf("ExchangeCode: %v", err)
	}
	if tokens.IDToken == "" {
		t.Fatal("missing id_token")
	}
	idt, err := client.VerifyIDToken(ctx, tokens.IDToken, "nonce-1")
	if err != nil {
		t.Fatalf("VerifyIDToken: %v", err)
	}
	if idt.Subject != "sub-1" || idt.Email != "user@example.com" || !idt.EmailVerified || idt.Name != "SSO User" {
		t.Fatalf("unexpected claims: %+v", idt)
	}
	if len(idt.Audience) != 1 || idt.Audience[0] != "kern" {
		t.Fatalf("audience = %v", idt.Audience)
	}
	groups, ok := idt.Claims["groups"].([]any)
	if !ok || len(groups) != 1 || groups[0] != "ci-admins" {
		t.Fatalf("groups claim = %v", idt.Claims["groups"])
	}

	// Discovery is cached across authorize, token exchange, and verification.
	idp.mu.Lock()
	discoveryHits := idp.discoveryHits
	idp.mu.Unlock()
	if discoveryHits != 1 {
		t.Fatalf("discovery hits = %d, want 1 (cached)", discoveryHits)
	}

	// Nonce mismatch is distinct from other token failures.
	if _, err := client.VerifyIDToken(ctx, tokens.IDToken, "other-nonce"); !errors.Is(err, ErrNonceMismatch) {
		t.Fatalf("nonce mismatch err = %v, want ErrNonceMismatch", err)
	}
}

func TestSSOClientRejectsBadTokensAndRefreshesJWKSOnKidRotation(t *testing.T) {
	idp := newClientTestIDP(t)
	client := testSSOClient(idp)
	ctx := context.Background()

	issue := func(alg, kid string, mutate func(map[string]any)) string {
		t.Helper()
		idp.mu.Lock()
		defer idp.mu.Unlock()
		claims := testIDTokenClaims(idp, "nonce-1")
		if mutate != nil {
			mutate(claims)
		}
		token, err := signTestIDToken(idp.keys[kid], kid, alg, claims)
		if err != nil {
			t.Fatalf("sign %s/%s: %v", alg, kid, err)
		}
		return token
	}

	// First valid token populates the JWKS cache with kid-1.
	good := issue("RS256", "kid-1", nil)
	if _, err := client.VerifyIDToken(ctx, good, "nonce-1"); err != nil {
		t.Fatalf("valid token rejected: %v", err)
	}

	// alg none and HS256 are never accepted.
	for _, alg := range []string{"none", "HS256"} {
		bad := issue(alg, "kid-1", nil)
		if _, err := client.VerifyIDToken(ctx, bad, "nonce-1"); !errors.Is(err, ErrIDTokenInvalid) {
			t.Fatalf("alg %s accepted: %v", alg, err)
		}
	}

	// Expiry, audience, issuer, and azp rules are enforced.
	for name, mutate := range map[string]func(map[string]any){
		"expired":  func(c map[string]any) { c["exp"] = time.Now().Add(-time.Minute).Unix() },
		"audience": func(c map[string]any) { c["aud"] = "other-client" },
		"issuer":   func(c map[string]any) { c["iss"] = "https://evil.example" },
		"azp": func(c map[string]any) {
			c["aud"] = []string{"kern", "other"}
			c["azp"] = "other"
		},
		"missing exp": func(c map[string]any) { delete(c, "exp") },
	} {
		t.Run(name, func(t *testing.T) {
			bad := issue("RS256", "kid-1", mutate)
			if _, err := client.VerifyIDToken(ctx, bad, "nonce-1"); !errors.Is(err, ErrIDTokenInvalid) {
				t.Fatalf("%s accepted: %v", name, err)
			}
		})
	}

	// Key rotation: the provider swaps to kid-2 and serves only the new key.
	idp.mu.Lock()
	beforeHits := idp.jwksHits
	newKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		idp.mu.Unlock()
		t.Fatal(err)
	}
	idp.keys = map[string]*rsa.PrivateKey{"kid-2": newKey}
	idp.activeKid = "kid-2"
	idp.mu.Unlock()

	rotated := issue("RS256", "kid-2", nil)
	if _, err := client.VerifyIDToken(ctx, rotated, "nonce-1"); err != nil {
		t.Fatalf("token signed by rotated key rejected: %v", err)
	}
	idp.mu.Lock()
	afterHits := idp.jwksHits
	idp.mu.Unlock()
	if afterHits <= beforeHits {
		t.Fatalf("JWKS was not refreshed on unknown kid: before=%d after=%d", beforeHits, afterHits)
	}
	if _, err := client.VerifyIDToken(ctx, good, "nonce-1"); err == nil {
		t.Fatal("old kid-1 token accepted after key removed")
	}
}

func TestSSOClientDisabledAndDiscoveryValidation(t *testing.T) {
	if NewClient(ClientConfig{Issuer: ""}) != nil {
		t.Fatal("empty issuer should return nil client")
	}
	// Configured issuer must match the discovery document issuer.
	mismatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"issuer":                 "https://other.example",
			"authorization_endpoint": "https://other.example/auth",
			"token_endpoint":         "https://other.example/token",
			"jwks_uri":               "https://other.example/jwks",
		})
	}))
	t.Cleanup(mismatch.Close)
	client := NewClient(ClientConfig{
		Issuer:      mismatch.URL,
		ClientID:    "kern",
		RedirectURL: "https://ci.example.com/cb",
		HTTPClient:  mismatch.Client(),
	})
	if _, err := client.AuthCodeURL(context.Background(), "s", "n", "v"); !errors.Is(err, ErrDiscovery) {
		t.Fatalf("discovery issuer mismatch err = %v, want ErrDiscovery", err)
	}

	// Token endpoint failures surface as exchange errors (non-200).
	idp := newClientTestIDP(t)
	idp.mu.Lock()
	idp.tokenStatus = http.StatusInternalServerError
	idp.tokenFailBody = "provider exploded"
	idp.mu.Unlock()
	okClient := testSSOClient(idp)
	if _, err := okClient.ExchangeCode(context.Background(), "code", "verifier"); err == nil ||
		!strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("token endpoint failure err = %v", err)
	}
}
