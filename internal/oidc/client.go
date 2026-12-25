package oidc

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Generic OpenID Connect SSO client (R7.1): discovery, JWKS cache with kid
// rotation, PKCE S256, code exchange, and strict ID token verification.

var (
	// ErrIDTokenInvalid is returned for a malformed, mis-signed, or
	// claim-invalid ID token.
	ErrIDTokenInvalid = errors.New("invalid ID token")
	// ErrNonceMismatch is returned when the ID token nonce does not match
	// the server-persisted login flow.
	ErrNonceMismatch = errors.New("ID token nonce mismatch")
	// ErrDiscovery wraps OpenID Connect discovery and JWKS fetch failures.
	ErrDiscovery = errors.New("OIDC discovery failed")
)

const (
	ssoDiscoveryTTL = 10 * time.Minute
	ssoJWKSTTL      = 5 * time.Minute
	ssoBodyLimit    = 1 << 20
)

var allowedIDTokenAlgs = map[string]bool{
	"RS256": true, "RS384": true, "RS512": true,
	"PS256": true, "PS384": true, "PS512": true,
	"ES256": true, "ES384": true, "ES512": true,
}

// ClientConfig is the generic OIDC provider configuration. Empty Issuer
// disables the client; local password login is unaffected.
type ClientConfig struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	RedirectURL  string
	Scopes       []string
	HTTPClient   *http.Client
}

// Client talks to one configured OIDC provider. Discovery and JWKS documents
// are cached in memory with bounded TTLs; an unknown signing kid triggers one
// forced JWKS refresh so provider key rotation works without a restart.
type Client struct {
	cfg ClientConfig

	mu          sync.Mutex
	discovery   *providerDiscovery
	discoveryAt time.Time
	jwks        []verificationKey
	jwksAt      time.Time
}

type providerDiscovery struct {
	Issuer                            string   `json:"issuer"`
	AuthorizationEndpoint             string   `json:"authorization_endpoint"`
	TokenEndpoint                     string   `json:"token_endpoint"`
	JWKSURI                           string   `json:"jwks_uri"`
	TokenEndpointAuthMethodsSupported []string `json:"token_endpoint_auth_methods_supported"`
}

type verificationKey struct {
	Kid string
	Alg string
	Kty string
	Key crypto.PublicKey
}

// TokenResponse is the token endpoint's response for the authorization code
// grant. Only the ID token is consumed by SSO login.
type TokenResponse struct {
	AccessToken string `json:"access_token"`
	IDToken     string `json:"id_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int64  `json:"expires_in"`
}

// IDToken is the verified subset of standard ID token claims.
type IDToken struct {
	Subject       string
	Email         string
	EmailVerified bool
	Name          string
	Issuer        string
	Audience      []string
	ExpiresAt     time.Time
	Claims        map[string]any
}

// NewClient builds a generic OIDC client. An empty Issuer returns nil so
// callers can treat SSO as disabled.
func NewClient(cfg ClientConfig) *Client {
	cfg.Issuer = normalizeOIDCIssuer(cfg.Issuer)
	if cfg.Issuer == "" {
		return nil
	}
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{"openid", "profile", "email"}
	}
	hasOpenID := false
	for _, scope := range cfg.Scopes {
		if scope == "openid" {
			hasOpenID = true
			break
		}
	}
	if !hasOpenID {
		cfg.Scopes = append([]string{"openid"}, cfg.Scopes...)
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 10 * time.Second}
	}
	return &Client{cfg: cfg}
}

// Issuer returns the normalized configured issuer URL.
func (c *Client) Issuer() string { return c.cfg.Issuer }

// NewCodeVerifier returns a 43-character RFC 7636 PKCE verifier.
func NewCodeVerifier() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// CodeChallengeS256 derives the S256 PKCE challenge for a verifier.
func CodeChallengeS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func normalizeOIDCIssuer(raw string) string {
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

func (c *Client) discoveryDoc(ctx context.Context) (providerDiscovery, error) {
	c.mu.Lock()
	if c.discovery != nil && time.Since(c.discoveryAt) < ssoDiscoveryTTL {
		doc := *c.discovery
		c.mu.Unlock()
		return doc, nil
	}
	c.mu.Unlock()

	endpoint := c.cfg.Issuer + "/.well-known/openid-configuration"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return providerDiscovery{}, fmt.Errorf("%w: build request: %v", ErrDiscovery, err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.cfg.HTTPClient.Do(req)
	if err != nil {
		return providerDiscovery{}, fmt.Errorf("%w: %v", ErrDiscovery, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return providerDiscovery{}, fmt.Errorf("%w: discovery returned HTTP %d", ErrDiscovery, resp.StatusCode)
	}
	var doc providerDiscovery
	if err := json.NewDecoder(io.LimitReader(resp.Body, ssoBodyLimit)).Decode(&doc); err != nil {
		return providerDiscovery{}, fmt.Errorf("%w: decode discovery: %v", ErrDiscovery, err)
	}
	if normalizeOIDCIssuer(doc.Issuer) != c.cfg.Issuer {
		return providerDiscovery{}, fmt.Errorf("%w: discovery issuer %q does not match configured %q",
			ErrDiscovery, doc.Issuer, c.cfg.Issuer)
	}
	for name, raw := range map[string]string{
		"authorization_endpoint": doc.AuthorizationEndpoint,
		"token_endpoint":         doc.TokenEndpoint,
		"jwks_uri":               doc.JWKSURI,
	} {
		if err := validateEndpointURL(raw); err != nil {
			return providerDiscovery{}, fmt.Errorf("%w: %s: %v", ErrDiscovery, name, err)
		}
	}

	c.mu.Lock()
	c.discovery = &doc
	c.discoveryAt = time.Now()
	c.mu.Unlock()
	return doc, nil
}

func validateEndpointURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return errors.New("must be an absolute URL")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	return nil
}

func (c *Client) keys(ctx context.Context, meta providerDiscovery, force bool) ([]verificationKey, error) {
	if !force {
		c.mu.Lock()
		if len(c.jwks) > 0 && time.Since(c.jwksAt) < ssoJWKSTTL {
			keys := append([]verificationKey(nil), c.jwks...)
			c.mu.Unlock()
			return keys, nil
		}
		c.mu.Unlock()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, meta.JWKSURI, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: jwks request: %v", ErrDiscovery, err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.cfg.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: jwks fetch: %v", ErrDiscovery, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: jwks returned HTTP %d", ErrDiscovery, resp.StatusCode)
	}
	var doc struct {
		Keys []jwk `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, ssoBodyLimit)).Decode(&doc); err != nil {
		return nil, fmt.Errorf("%w: decode jwks: %v", ErrDiscovery, err)
	}
	parsed := make([]verificationKey, 0, len(doc.Keys))
	for _, raw := range doc.Keys {
		use := strings.ToLower(strings.TrimSpace(raw.Use))
		if use != "" && use != "sig" {
			continue
		}
		pub, err := publicKeyFromJWK(raw)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrDiscovery, err)
		}
		if pub == nil {
			continue
		}
		parsed = append(parsed, verificationKey{
			Kid: raw.Kid,
			Alg: raw.Alg,
			Kty: raw.Kty,
			Key: pub,
		})
	}
	if len(parsed) == 0 {
		return nil, fmt.Errorf("%w: jwks contained no usable signature keys", ErrDiscovery)
	}
	c.mu.Lock()
	c.jwks = append([]verificationKey(nil), parsed...)
	c.jwksAt = time.Now()
	c.mu.Unlock()
	return parsed, nil
}

func publicKeyFromJWK(raw jwk) (crypto.PublicKey, error) {
	switch strings.ToUpper(strings.TrimSpace(raw.Kty)) {
	case "RSA":
		nb, err := base64.RawURLEncoding.DecodeString(raw.N)
		if err != nil || len(nb) == 0 {
			return nil, errors.New("RSA jwk has invalid n")
		}
		eb, err := base64.RawURLEncoding.DecodeString(raw.E)
		if err != nil || len(eb) == 0 {
			return nil, errors.New("RSA jwk has invalid e")
		}
		e := new(big.Int).SetBytes(eb)
		if !e.IsInt64() || e.Int64() < 2 || e.Int64() > 1<<31-1 {
			return nil, errors.New("RSA jwk has invalid exponent")
		}
		return &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: int(e.Int64())}, nil
	case "EC":
		var curve elliptic.Curve
		switch strings.TrimSpace(raw.Crv) {
		case "P-256":
			curve = elliptic.P256()
		case "P-384":
			curve = elliptic.P384()
		case "P-521":
			curve = elliptic.P521()
		default:
			return nil, fmt.Errorf("EC jwk has unsupported curve %q", raw.Crv)
		}
		xb, err := base64.RawURLEncoding.DecodeString(raw.X)
		if err != nil {
			return nil, errors.New("EC jwk has invalid x")
		}
		yb, err := base64.RawURLEncoding.DecodeString(raw.Y)
		if err != nil {
			return nil, errors.New("EC jwk has invalid y")
		}
		x := new(big.Int).SetBytes(xb)
		y := new(big.Int).SetBytes(yb)
		if !curve.IsOnCurve(x, y) {
			return nil, errors.New("EC jwk point is not on curve")
		}
		return &ecdsa.PublicKey{Curve: curve, X: x, Y: y}, nil
	default:
		// Symmetric and unsupported key types can never verify an
		// allowlisted asymmetric ID token; ignore them.
		return nil, nil
	}
}

// AuthCodeURL builds the provider authorization redirect with PKCE S256,
// state, and nonce.
func (c *Client) AuthCodeURL(ctx context.Context, state, nonce, codeVerifier string) (string, error) {
	meta, err := c.discoveryDoc(ctx)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(meta.AuthorizationEndpoint)
	if err != nil {
		return "", fmt.Errorf("%w: authorization endpoint: %v", ErrDiscovery, err)
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", c.cfg.ClientID)
	q.Set("redirect_uri", c.cfg.RedirectURL)
	q.Set("scope", strings.Join(c.cfg.Scopes, " "))
	q.Set("state", state)
	q.Set("nonce", nonce)
	q.Set("code_challenge", CodeChallengeS256(codeVerifier))
	q.Set("code_challenge_method", "S256")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (c *Client) useBasicAuth(meta providerDiscovery) bool {
	if c.cfg.ClientSecret == "" {
		return false
	}
	if len(meta.TokenEndpointAuthMethodsSupported) == 0 {
		return false
	}
	basic, post := false, false
	for _, method := range meta.TokenEndpointAuthMethodsSupported {
		switch method {
		case "client_secret_basic":
			basic = true
		case "client_secret_post":
			post = true
		}
	}
	return basic && !post
}

// ExchangeCode exchanges an authorization code plus PKCE verifier at the
// provider token endpoint and returns the token response (ID token required).
func (c *Client) ExchangeCode(ctx context.Context, code, codeVerifier string) (TokenResponse, error) {
	meta, err := c.discoveryDoc(ctx)
	if err != nil {
		return TokenResponse{}, err
	}
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", c.cfg.RedirectURL)
	form.Set("code_verifier", codeVerifier)
	useBasic := c.useBasicAuth(meta)
	if !useBasic {
		form.Set("client_id", c.cfg.ClientID)
		if c.cfg.ClientSecret != "" {
			form.Set("client_secret", c.cfg.ClientSecret)
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, meta.TokenEndpoint,
		strings.NewReader(form.Encode()))
	if err != nil {
		return TokenResponse{}, fmt.Errorf("build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if useBasic {
		req.SetBasicAuth(url.QueryEscape(c.cfg.ClientID), url.QueryEscape(c.cfg.ClientSecret))
	}
	resp, err := c.cfg.HTTPClient.Do(req)
	if err != nil {
		return TokenResponse{}, fmt.Errorf("token exchange: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return TokenResponse{}, fmt.Errorf("token exchange HTTP %d: %s",
			resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out TokenResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, ssoBodyLimit)).Decode(&out); err != nil {
		return TokenResponse{}, fmt.Errorf("decode token response: %w", err)
	}
	if strings.TrimSpace(out.IDToken) == "" {
		return TokenResponse{}, errors.New("token response carried no id_token")
	}
	return out, nil
}

// VerifyIDToken validates a provider ID token: allowed asymmetric alg (never
// none/HS*), signature via cached JWKS with one kid-rotation refresh, exact
// nonce, issuer, audience, expiry, and nbf. Claim values are returned for
// linking/JIT/role mapping.
func (c *Client) VerifyIDToken(ctx context.Context, rawToken, expectedNonce string) (IDToken, error) {
	parts := strings.Split(rawToken, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return IDToken{}, fmt.Errorf("%w: malformed compact JWT", ErrIDTokenInvalid)
	}
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return IDToken{}, fmt.Errorf("%w: decode header: %v", ErrIDTokenInvalid, err)
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return IDToken{}, fmt.Errorf("%w: parse header: %v", ErrIDTokenInvalid, err)
	}
	if !allowedIDTokenAlgs[header.Alg] {
		return IDToken{}, fmt.Errorf("%w: algorithm %q is not allowed", ErrIDTokenInvalid, header.Alg)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return IDToken{}, fmt.Errorf("%w: decode signature: %v", ErrIDTokenInvalid, err)
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return IDToken{}, fmt.Errorf("%w: decode payload: %v", ErrIDTokenInvalid, err)
	}
	var claims map[string]any
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return IDToken{}, fmt.Errorf("%w: parse payload: %v", ErrIDTokenInvalid, err)
	}

	meta, err := c.discoveryDoc(ctx)
	if err != nil {
		return IDToken{}, err
	}
	signingInput := parts[0] + "." + parts[1]
	keys, err := c.keys(ctx, meta, false)
	if err != nil {
		return IDToken{}, err
	}
	key, ok := selectVerificationKey(keys, header.Kid)
	if !ok || (key.Alg != "" && key.Alg != header.Alg) || !keyTypeMatchesAlg(key.Kty, header.Alg) {
		if header.Kid != "" {
			// Provider rotated signing keys: force one JWKS refresh for
			// the new kid, then retry key selection.
			keys, err = c.keys(ctx, meta, true)
			if err != nil {
				return IDToken{}, err
			}
			key, ok = selectVerificationKey(keys, header.Kid)
		} else {
			ok = false
		}
	}
	if !ok {
		return IDToken{}, fmt.Errorf("%w: no signing key matches kid %q", ErrIDTokenInvalid, header.Kid)
	}
	if (key.Alg != "" && key.Alg != header.Alg) || !keyTypeMatchesAlg(key.Kty, header.Alg) {
		return IDToken{}, fmt.Errorf("%w: jwk %s cannot verify %s", ErrIDTokenInvalid, key.Kty, header.Alg)
	}
	if err := verifyJWTSignature(key.Key, header.Alg, signingInput, sig); err != nil {
		return IDToken{}, fmt.Errorf("%w: signature: %v", ErrIDTokenInvalid, err)
	}

	if err := validateIDTokenClaims(c.cfg, claims); err != nil {
		return IDToken{}, err
	}
	nonce, _ := claims["nonce"].(string)
	if expectedNonce == "" || subtle.ConstantTimeCompare([]byte(nonce), []byte(expectedNonce)) != 1 {
		return IDToken{}, ErrNonceMismatch
	}

	out := IDToken{Claims: claims}
	out.Subject, _ = claims["sub"].(string)
	out.Issuer, _ = claims["iss"].(string)
	out.Email = strings.TrimSpace(stringClaim(claims, "email"))
	out.EmailVerified = boolClaim(claims, "email_verified")
	out.Audience = audienceClaim(claims)
	out.ExpiresAt = time.Unix(int64(numberClaim(claims, "exp")), 0).UTC()
	out.Name = strings.TrimSpace(stringClaim(claims, "name"))
	if out.Name == "" {
		out.Name = strings.TrimSpace(stringClaim(claims, "preferred_username"))
	}
	if out.Name == "" && out.Email != "" {
		if i := strings.IndexByte(out.Email, '@'); i > 0 {
			out.Name = out.Email[:i]
		}
	}
	return out, nil
}

func selectVerificationKey(keys []verificationKey, kid string) (verificationKey, bool) {
	if kid == "" {
		if len(keys) == 1 {
			return keys[0], true
		}
		return verificationKey{}, false
	}
	for _, key := range keys {
		if key.Kid == kid {
			return key, true
		}
	}
	return verificationKey{}, false
}

func keyTypeMatchesAlg(kty, alg string) bool {
	switch alg {
	case "RS256", "RS384", "RS512", "PS256", "PS384", "PS512":
		return strings.EqualFold(kty, "RSA")
	case "ES256", "ES384", "ES512":
		return strings.EqualFold(kty, "EC")
	default:
		return false
	}
}

func algHash(alg string) (hash.Hash, crypto.Hash, error) {
	switch alg {
	case "RS256", "PS256", "ES256":
		return sha256.New(), crypto.SHA256, nil
	case "RS384", "PS384", "ES384":
		return sha512.New384(), crypto.SHA384, nil
	case "RS512", "PS512", "ES512":
		return sha512.New(), crypto.SHA512, nil
	default:
		return nil, 0, fmt.Errorf("unsupported alg %q", alg)
	}
}

func verifyJWTSignature(pub crypto.PublicKey, alg, signingInput string, sig []byte) error {
	h, ch, err := algHash(alg)
	if err != nil {
		return err
	}
	_, _ = h.Write([]byte(signingInput))
	digest := h.Sum(nil)
	switch strings.TrimSpace(alg)[:2] {
	case "RS":
		rsaKey, ok := pub.(*rsa.PublicKey)
		if !ok {
			return errors.New("key is not RSA")
		}
		return rsa.VerifyPKCS1v15(rsaKey, ch, digest, sig)
	case "PS":
		rsaKey, ok := pub.(*rsa.PublicKey)
		if !ok {
			return errors.New("key is not RSA")
		}
		return rsa.VerifyPSS(rsaKey, ch, digest, sig, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthAuto})
	case "ES":
		ecKey, ok := pub.(*ecdsa.PublicKey)
		if !ok {
			return errors.New("key is not EC")
		}
		var wantCurve elliptic.Curve
		var coordLen int
		switch alg {
		case "ES256":
			wantCurve, coordLen = elliptic.P256(), 32
		case "ES384":
			wantCurve, coordLen = elliptic.P384(), 48
		case "ES512":
			wantCurve, coordLen = elliptic.P521(), 66
		}
		if ecKey.Curve != wantCurve {
			return fmt.Errorf("%s requires curve %s", alg, wantCurve.Params().Name)
		}
		if len(sig) != 2*coordLen {
			return fmt.Errorf("%s signature length %d, want %d", alg, len(sig), 2*coordLen)
		}
		r := new(big.Int).SetBytes(sig[:coordLen])
		s := new(big.Int).SetBytes(sig[coordLen:])
		if !ecdsa.Verify(ecKey, digest, r, s) {
			return errors.New("ecdsa verification failed")
		}
		return nil
	default:
		return fmt.Errorf("unsupported alg %q", alg)
	}
}

func validateIDTokenClaims(cfg ClientConfig, claims map[string]any) error {
	iss, _ := claims["iss"].(string)
	if normalizeOIDCIssuer(iss) != normalizeOIDCIssuer(cfg.Issuer) {
		return fmt.Errorf("%w: issuer %q does not match %q", ErrIDTokenInvalid, iss, cfg.Issuer)
	}
	auds := audienceClaim(claims)
	if len(auds) == 0 {
		return fmt.Errorf("%w: aud claim missing", ErrIDTokenInvalid)
	}
	hasClient := false
	for _, aud := range auds {
		if aud == cfg.ClientID {
			hasClient = true
			break
		}
	}
	if !hasClient {
		return fmt.Errorf("%w: audience does not contain client id", ErrIDTokenInvalid)
	}
	if azp, _ := claims["azp"].(string); azp != "" && azp != cfg.ClientID {
		return fmt.Errorf("%w: azp %q does not match client id", ErrIDTokenInvalid, azp)
	} else if azp == "" && len(auds) > 1 {
		return fmt.Errorf("%w: multiple audiences require azp", ErrIDTokenInvalid)
	}
	exp, ok := numericClaim(claims, "exp")
	if !ok {
		return fmt.Errorf("%w: exp claim missing", ErrIDTokenInvalid)
	}
	now := time.Now()
	if !time.Unix(int64(exp), 0).After(now) {
		return fmt.Errorf("%w: token expired", ErrIDTokenInvalid)
	}
	if nbf, ok := numericClaim(claims, "nbf"); ok && time.Unix(int64(nbf), 0).After(now) {
		return fmt.Errorf("%w: token not yet valid", ErrIDTokenInvalid)
	}
	sub, _ := claims["sub"].(string)
	if strings.TrimSpace(sub) == "" {
		return fmt.Errorf("%w: sub claim missing", ErrIDTokenInvalid)
	}
	return nil
}

func audienceClaim(claims map[string]any) []string {
	switch aud := claims["aud"].(type) {
	case string:
		if aud == "" {
			return nil
		}
		return []string{aud}
	case []any:
		out := make([]string, 0, len(aud))
		for _, item := range aud {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return aud
	default:
		return nil
	}
}

func stringClaim(claims map[string]any, key string) string {
	v, _ := claims[key].(string)
	return v
}

func numericClaim(claims map[string]any, key string) (float64, bool) {
	switch v := claims[key].(type) {
	case float64:
		return v, true
	case int64:
		return float64(v), true
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func numberClaim(claims map[string]any, key string) float64 {
	v, _ := numericClaim(claims, key)
	return v
}

func boolClaim(claims map[string]any, key string) bool {
	switch v := claims[key].(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "true")
	default:
		return false
	}
}
