package api

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/blobs"
	"github.com/dvorinka/kern/internal/config"
	"github.com/dvorinka/kern/internal/github"
	"github.com/dvorinka/kern/internal/oidc"
	"github.com/dvorinka/kern/internal/store"
)

func writeTestKey(t *testing.T, blockType string, der []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "oidc-key.pem")
	data := pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func miniOIDCRouter(s *Server) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/.well-known/openid-configuration", s.oidcDiscovery)
	r.GET("/.well-known/jwks.json", s.oidcJWKS)
	g := r.Group("/api/v1", s.requireOIDCClient())
	g.GET("/runners/jobs/:jobID/oidc-token", s.issueJobOIDCToken)
	g.POST("/runners/jobs/:jobID/attestations", s.issueJobAttestation)
	return r
}

func TestOIDCClaimWarningMatrix(t *testing.T) {
	write := json.RawMessage(`{"id-token":"write"}`)
	read := json.RawMessage(`{"contents":"read"}`)
	if got := oidcClaimWarning(true, "trusted", write); got != "" {
		t.Fatalf("enabled trusted warning = %q, want empty", got)
	}
	if got := oidcClaimWarning(false, "trusted", write); !strings.Contains(got, "KERN_OIDC_ISSUER_KEY_FILE") {
		t.Fatalf("disabled warning = %q, want KERN_OIDC_ISSUER_KEY_FILE hint", got)
	}
	for _, trust := range []string{"fork", "pull_request"} {
		if got := oidcClaimWarning(true, trust, write); !strings.Contains(got, trust) {
			t.Fatalf("%s warning = %q, want trust tier named", trust, got)
		}
	}
	if got := oidcClaimWarning(false, "trusted", read); got != "" {
		t.Fatalf("non-id-token job warning = %q, want empty", got)
	}
}

func TestMetaReportsJobOIDC(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := &Server{Cfg: &config.Config{}, Log: zap.NewNop()}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/meta", nil)
	s.meta(c)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["job_oidc_enabled"] != false || out["job_oidc_issuer"] != "" {
		t.Fatalf("disabled meta = %v", out)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := oidc.New("https://ci.example.com", ecKey)
	if err != nil {
		t.Fatal(err)
	}
	s.OIDCIssuer = issuer
	w = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/meta", nil)
	s.meta(c)
	out = nil
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["job_oidc_enabled"] != true || out["job_oidc_issuer"] != "https://ci.example.com" {
		t.Fatalf("enabled meta = %v", out)
	}
}

func TestOIDCDiscoveryAndJWKSConfigured(t *testing.T) {
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(ecKey)
	if err != nil {
		t.Fatal(err)
	}
	keyFile := writeTestKey(t, "EC PRIVATE KEY", der)
	s := &Server{
		Cfg: &config.Config{
			SessionSecret:     "test-session-secret-0123456789abcdef",
			PublicBaseURL:     "https://ci.example.com",
			OIDCIssuerKeyFile: keyFile,
		},
		Log: zap.NewNop(),
	}
	s.initOIDCIssuer()
	if s.OIDCIssuer == nil {
		t.Fatal("issuer did not initialize")
	}
	r := miniOIDCRouter(s)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/.well-known/openid-configuration", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("discovery = %d %s", w.Code, w.Body)
	}
	var discovery map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &discovery); err != nil {
		t.Fatalf("discovery json: %v", err)
	}
	if discovery["issuer"] != "https://ci.example.com" ||
		discovery["jwks_uri"] != "https://ci.example.com/.well-known/jwks.json" {
		t.Fatalf("discovery = %v", discovery)
	}
	algs := discovery["id_token_signing_alg_values_supported"].([]any)
	if len(algs) != 1 || algs[0] != "ES256" {
		t.Fatalf("alg values = %v", algs)
	}

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/.well-known/jwks.json", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("jwks = %d %s", w.Code, w.Body)
	}
	var jwks struct {
		Keys []map[string]any `json:"keys"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &jwks); err != nil {
		t.Fatalf("jwks json: %v", err)
	}
	if len(jwks.Keys) != 1 || jwks.Keys[0]["alg"] != "ES256" || jwks.Keys[0]["crv"] != "P-256" {
		t.Fatalf("jwks = %v", jwks)
	}
}

func TestOIDCDiscoveryDisabledOrInvalidKey(t *testing.T) {
	for name, cfg := range map[string]*config.Config{
		"unset": {SessionSecret: "test-session-secret-0123456789abcdef"},
		"invalid": {
			SessionSecret:     "test-session-secret-0123456789abcdef",
			PublicBaseURL:     "https://ci.example.com",
			OIDCIssuerKeyFile: filepath.Join(t.TempDir(), "missing.pem"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := &Server{Cfg: cfg, Log: zap.NewNop()}
			s.initOIDCIssuer()
			if s.OIDCIssuer != nil {
				t.Fatal("issuer initialized without a valid key")
			}
			r := miniOIDCRouter(s)
			for _, path := range []string{"/.well-known/openid-configuration", "/.well-known/jwks.json"} {
				w := httptest.NewRecorder()
				r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
				if w.Code != http.StatusNotFound {
					t.Fatalf("%s = %d, want 404", path, w.Code)
				}
			}
			jobID := uuid.New()
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet,
				"/api/v1/runners/jobs/"+jobID.String()+"/oidc-token?audience=aud", nil)
			req.Header.Set("Authorization", "Bearer "+s.oidcRequestToken(jobID, 3600))
			r.ServeHTTP(w, req)
			if w.Code != http.StatusNotFound {
				t.Fatalf("token endpoint disabled = %d, want 404", w.Code)
			}
		})
	}
}

func TestOIDCRequestTokenRoundTripAndExpiry(t *testing.T) {
	s := &Server{Cfg: &config.Config{SessionSecret: "test-session-secret-0123456789abcdef"}}
	jobID := uuid.New()
	token := s.oidcRequestToken(jobID, 3600)
	got, ok := s.parseOIDCRequestToken(token)
	if !ok || got != jobID {
		t.Fatalf("round trip got=%v ok=%v", got, ok)
	}
	for name, bad := range map[string]string{
		"empty":   "",
		"garbage": "not-a-token",
		"tamper":  token[:len(token)-2] + "xx",
	} {
		if _, ok := s.parseOIDCRequestToken(bad); ok {
			t.Errorf("%s token accepted", name)
		}
	}
	// Wrong secret cannot validate.
	other := &Server{Cfg: &config.Config{SessionSecret: "other-session-secret-0123456789abcd"}}
	if _, ok := other.parseOIDCRequestToken(token); ok {
		t.Fatal("token accepted under a different secret")
	}
	// Expired token with a valid signature is refused.
	exp := time.Now().Add(-time.Hour).Unix()
	mac := hmac.New(sha256.New, []byte(s.Cfg.SessionSecret))
	_, _ = fmt.Fprintf(mac, "oidc|v1|%s|%d", jobID, exp)
	expired := fmt.Sprintf("oidc1.%s.%d.%s", jobID, exp,
		base64.RawURLEncoding.EncodeToString(mac.Sum(nil)))
	if _, ok := s.parseOIDCRequestToken(expired); ok {
		t.Fatal("expired token accepted")
	}
}

func TestOIDCEligibilityMatrix(t *testing.T) {
	write := json.RawMessage(`{"id-token":"write"}`)
	read := json.RawMessage(`{"contents":"read"}`)
	for _, tc := range []struct {
		trust string
		perms json.RawMessage
		want  bool
	}{
		{"trusted", write, true},
		{"protected", write, true},
		{"deployment", write, true},
		{"fork", write, false},
		{"pull_request", write, false},
		{"trusted", read, false},
		{"trusted", nil, false},
		{"trusted", json.RawMessage("null"), false},
	} {
		if got := oidcEligible(tc.trust, tc.perms); got != tc.want {
			t.Errorf("oidcEligible(%s, %s) = %v, want %v", tc.trust, tc.perms, got, tc.want)
		}
	}
}

func verifyJobJWT(t *testing.T, issuer *oidc.Issuer, token, wantAlg string) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d segments, want 3", len(parts))
	}
	headerJSON, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("header decode: %v", err)
	}
	var header map[string]any
	if err := json.Unmarshal(headerJSON, &header); err != nil {
		t.Fatalf("header json: %v", err)
	}
	var jwks struct {
		Keys []map[string]any `json:"keys"`
	}
	if err := json.Unmarshal(issuer.JWKS(), &jwks); err != nil || len(jwks.Keys) != 1 {
		t.Fatalf("jwks: %v %s", err, issuer.JWKS())
	}
	key := jwks.Keys[0]
	if header["alg"] != wantAlg || header["kid"] != key["kid"] || key["alg"] != wantAlg {
		t.Fatalf("header %v vs jwk %v", header, key)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("sig decode: %v", err)
	}
	switch wantAlg {
	case "RS256":
		nb, _ := base64.RawURLEncoding.DecodeString(key["n"].(string))
		eb, _ := base64.RawURLEncoding.DecodeString(key["e"].(string))
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: int(new(big.Int).SetBytes(eb).Int64())}
		if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig); err != nil {
			t.Fatalf("RS256 signature invalid: %v", err)
		}
	case "ES256":
		xb, _ := base64.RawURLEncoding.DecodeString(key["x"].(string))
		yb, _ := base64.RawURLEncoding.DecodeString(key["y"].(string))
		if len(sig) != 64 {
			t.Fatalf("ES256 sig len = %d", len(sig))
		}
		pub := &ecdsa.PublicKey{
			Curve: elliptic.P256(),
			X:     new(big.Int).SetBytes(xb),
			Y:     new(big.Int).SetBytes(yb),
		}
		if !ecdsa.Verify(pub, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			t.Fatal("ES256 signature invalid")
		}
	default:
		t.Fatalf("unexpected alg %s", wantAlg)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("payload decode: %v", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatalf("payload json: %v", err)
	}
	return claims
}

type oidcTestEnv struct {
	s       *Server
	st      *store.Store
	project store.Project
	wf      store.Workflow
	wfv     store.WorkflowVersion
	r       *gin.Engine
}

func setupOIDCTestEnv(t *testing.T) *oidcTestEnv {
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
	user, err := st.Bootstrap(ctx, "it-org", "IT Org", "it@kern.local", "IT", "x")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	p, err := st.CreateProject(ctx, user.OrgID, "oidc-"+uuid.NewString()[:8], "OIDC",
		"", "acme/widget", "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, err := st.UpsertWorkflow(ctx, p.ID, ".github/workflows/ci.yml", "CI")
	if err != nil {
		t.Fatalf("workflow: %v", err)
	}
	wfv, err := st.PutWorkflowVersion(ctx, wf.ID, "deadbeef", "on: workflow_dispatch", nil, true, nil, nil, true)
	if err != nil {
		t.Fatalf("workflow version: %v", err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(ecKey)
	if err != nil {
		t.Fatal(err)
	}
	keyFile := writeTestKey(t, "EC PRIVATE KEY", der)
	s := &Server{
		Cfg: &config.Config{
			SessionSecret:     "test-session-secret-0123456789abcdef",
			PublicBaseURL:     "https://ci.example.com",
			OIDCIssuerKeyFile: keyFile,
		},
		Store: st,
		Blobs: mustTestBlobs(t),
		GH:    &github.Resolver{},
		Log:   zap.NewNop(),
	}
	s.initOIDCIssuer()
	if s.OIDCIssuer == nil {
		t.Fatal("OIDC issuer not initialized")
	}
	env := &oidcTestEnv{s: s, st: st, project: p, wf: wf, wfv: wfv}
	env.r = miniOIDCRouter(s)
	return env
}

func mustTestBlobs(t *testing.T) blobs.Store {
	t.Helper()
	bs, err := blobs.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return bs
}

func (e *oidcTestEnv) createRunJob(t *testing.T, trust string, perms map[string]string, environment, ref string) (store.Run, store.Job) {
	t.Helper()
	ctx := context.Background()
	run, err := e.st.CreateRun(ctx, store.CreateRunParams{
		ProjectID: e.project.ID, WorkflowID: e.wf.ID, WorkflowVersionID: e.wfv.ID,
		Event: "workflow_dispatch", Ref: ref, SHA: "1234567890abcdef",
		Actor: "octocat", TrustLevel: trust,
		Source: map[string]any{
			"repo_full_name": "acme/widget",
			"repo_url":       "https://github.com/acme/widget",
			"default_branch": "main",
		},
	}, []store.JobSeed{{
		Key: "build", JobKey: "build", Name: "build", Needs: []string{},
		RunsOn: []string{"linux"}, Image: "ubuntu:24.04", TimeoutSeconds: 3600,
		Permissions: perms, Environment: environment,
	}})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	jobs, err := e.st.JobsForRunNoSteps(ctx, run.ID)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs: %v len=%d", err, len(jobs))
	}
	job := jobs[0]
	if _, err := e.st.Pool().Exec(ctx, `UPDATE jobs SET status = 'in_progress' WHERE id = $1`, job.ID); err != nil {
		t.Fatalf("mark in_progress: %v", err)
	}
	return run, job
}

func (e *oidcTestEnv) mintRequest(jobID uuid.UUID, token, audience string) *httptest.ResponseRecorder {
	target := "/api/v1/runners/jobs/" + jobID.String() + "/oidc-token"
	if audience != "" {
		target += "?audience=" + url.QueryEscape(audience)
	}
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	e.r.ServeHTTP(w, req)
	return w
}

func (e *oidcTestEnv) mintOK(t *testing.T, jobID uuid.UUID, audience string) string {
	t.Helper()
	w := e.mintRequest(jobID, e.s.oidcRequestToken(jobID, 3600), audience)
	if w.Code != http.StatusOK {
		t.Fatalf("mint = %d %s", w.Code, w.Body)
	}
	var out struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Value == "" {
		t.Fatalf("mint body %s: %v", w.Body, err)
	}
	return out.Value
}

func TestOIDCJobTokenMintAndVerify(t *testing.T) {
	env := setupOIDCTestEnv(t)
	env.s.Cfg.OIDCIssuerURL = ""
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsaIssuer, err := oidc.New("https://ci.example.com", rsaKey)
	if err != nil {
		t.Fatal(err)
	}
	run, job := env.createRunJob(t, "trusted", map[string]string{"id-token": "write"}, "", "refs/heads/main")
	for _, tc := range []struct {
		alg    string
		issuer *oidc.Issuer
	}{
		{"ES256", env.s.OIDCIssuer},
		{"RS256", rsaIssuer},
	} {
		t.Run(tc.alg, func(t *testing.T) {
			env.s.OIDCIssuer = tc.issuer
			token := env.mintOK(t, job.ID, "sts.amazonaws.com")
			claims := verifyJobJWT(t, tc.issuer, token, tc.alg)
			wants := map[string]any{
				"iss":        "https://ci.example.com",
				"aud":        "sts.amazonaws.com",
				"sub":        "repo:acme/widget:ref:refs/heads/main",
				"repository": "acme/widget",
				"ref":        "refs/heads/main",
				"sha":        "1234567890abcdef",
				"actor":      "octocat",
				"workflow":   "CI",
				"run_id":     run.ID.String(),
				"run_number": float64(run.RunNumber),
			}
			for k, want := range wants {
				if claims[k] != want {
					t.Errorf("claim %s = %v, want %v", k, claims[k], want)
				}
			}
			if jti, _ := claims["jti"].(string); jti == "" {
				t.Error("jti claim missing")
			}
			iat, _ := claims["iat"].(float64)
			exp, _ := claims["exp"].(float64)
			if int64(iat) > time.Now().Unix() || int64(exp)-int64(iat) != 300 {
				t.Errorf("iat/exp = %v/%v, want now and 5 minutes", iat, exp)
			}
			if _, ok := claims["environment"]; ok {
				t.Errorf("environment claim should be omitted without a job environment: %v", claims["environment"])
			}
			// Minted JWT joins the job's server-side log masker.
			gin.SetMode(gin.TestMode)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
			if got := env.s.maskerForJob(c, job).Mask(token); got != "***" {
				t.Errorf("masked token = %q, want ***", got)
			}
		})
	}
}

func TestOIDCJobTokenEnvironmentSubjectAndAudience(t *testing.T) {
	env := setupOIDCTestEnv(t)
	_, job := env.createRunJob(t, "deployment", map[string]string{"id-token": "write"}, "prod", "refs/heads/main")
	token := env.mintOK(t, job.ID, "aud-one")
	claims := verifyJobJWT(t, env.s.OIDCIssuer, token, "ES256")
	if claims["sub"] != "repo:acme/widget:environment:prod" || claims["environment"] != "prod" {
		t.Fatalf("environment sub claims = sub:%v environment:%v", claims["sub"], claims["environment"])
	}
	if claims["aud"] != "aud-one" {
		t.Fatalf("aud = %v", claims["aud"])
	}
	// A second request binds the requested audience rather than reusing the first.
	token2 := env.mintOK(t, job.ID, "aud-two")
	claims2 := verifyJobJWT(t, env.s.OIDCIssuer, token2, "ES256")
	if claims2["aud"] != "aud-two" {
		t.Fatalf("second aud = %v", claims2["aud"])
	}
	if claims2["jti"] == claims["jti"] {
		t.Fatal("each mint should get a fresh jti")
	}
	// Missing/empty audience is refused.
	reqTok := env.s.oidcRequestToken(job.ID, 3600)
	for _, audience := range []string{"", "   "} {
		w := env.mintRequest(job.ID, reqTok, audience)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("missing audience (%q) = %d %s", audience, w.Code, w.Body)
		}
	}
}

func TestOIDCJobTokenRefusals(t *testing.T) {
	env := setupOIDCTestEnv(t)
	_, eligibleJob := env.createRunJob(t, "trusted", map[string]string{"id-token": "write"}, "", "refs/heads/main")
	otherRun, otherJob := env.createRunJob(t, "trusted", map[string]string{"id-token": "write"}, "", "refs/heads/main")

	// Wrong job token: a token bound to otherJob cannot mint for eligibleJob.
	w := env.mintRequest(eligibleJob.ID, env.s.oidcRequestToken(otherJob.ID, 3600), "aud")
	if w.Code != http.StatusForbidden {
		t.Fatalf("wrong job token = %d %s, want 403", w.Code, w.Body)
	}
	// Missing / garbage bearer token.
	if w := env.mintRequest(eligibleJob.ID, "", "aud"); w.Code != http.StatusUnauthorized {
		t.Fatalf("missing token = %d %s, want 401", w.Code, w.Body)
	}
	if w := env.mintRequest(eligibleJob.ID, "not-a-token", "aud"); w.Code != http.StatusUnauthorized {
		t.Fatalf("garbage token = %d %s, want 401", w.Code, w.Body)
	}

	// Fork and pull_request trust tiers are refused even with id-token: write.
	for _, trust := range []string{"fork", "pull_request"} {
		_, job := env.createRunJob(t, trust, map[string]string{"id-token": "write"}, "", "refs/heads/main")
		w := env.mintRequest(job.ID, env.s.oidcRequestToken(job.ID, 3600), "aud")
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s run = %d %s, want 403", trust, w.Code, w.Body)
		}
	}
	// Missing id-token: write is refused.
	for _, perms := range []map[string]string{nil, {"contents": "read"}, {"id-token": "read"}} {
		_, job := env.createRunJob(t, "trusted", perms, "", "refs/heads/main")
		w := env.mintRequest(job.ID, env.s.oidcRequestToken(job.ID, 3600), "aud")
		if w.Code != http.StatusForbidden {
			t.Fatalf("permissions %v = %d %s, want 403", perms, w.Code, w.Body)
		}
	}
	// Finished job is refused even with a valid token.
	if _, err := env.st.Pool().Exec(context.Background(),
		`UPDATE jobs SET status = 'completed', conclusion = 'success' WHERE id = $1`, otherJob.ID); err != nil {
		t.Fatal(err)
	}
	w = env.mintRequest(otherJob.ID, env.s.oidcRequestToken(otherJob.ID, 3600), "aud")
	if w.Code != http.StatusConflict {
		t.Fatalf("finished job = %d %s, want 409", w.Code, w.Body)
	}
	_ = otherRun
	// Disabled issuer refuses even a well-formed request.
	env.s.OIDCIssuer = nil
	w = env.mintRequest(eligibleJob.ID, env.s.oidcRequestToken(eligibleJob.ID, 3600), "aud")
	if w.Code != http.StatusNotFound {
		t.Fatalf("disabled issuer = %d %s, want 404", w.Code, w.Body)
	}
}

func (e *oidcTestEnv) attest(jobID uuid.UUID, token string, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost,
		"/api/v1/runners/jobs/"+jobID.String()+"/attestations", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	e.r.ServeHTTP(w, req)
	return w
}

func TestJobAttestationSignedDSSE(t *testing.T) {
	env := setupOIDCTestEnv(t)
	_, job := env.createRunJob(t, "trusted", map[string]string{"id-token": "write"}, "", "refs/heads/main")
	reqTok := env.s.oidcRequestToken(job.ID, 3600)
	body := `{"subjects":[{"name":"dist/app-linux-amd64.tar.gz","digest":{"sha256":"` +
		strings.Repeat("a", 64) + `"}},{"name":"dist/SHA256SUMS","digest":{"sha256":"` +
		strings.Repeat("B", 64) + `"}}]}`
	w := env.attest(job.ID, reqTok, body)
	if w.Code != http.StatusOK {
		t.Fatalf("attest = %d %s", w.Code, w.Body)
	}
	var out struct {
		Bundle        oidc.DSSEEnvelope `json:"bundle"`
		Issuer        string            `json:"issuer"`
		KeyID         string            `json:"key_id"`
		JWKSURI       string            `json:"jwks_uri"`
		PredicateType string            `json:"predicate_type"`
		Subjects      int               `json:"subjects"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode attest response: %v", err)
	}
	if out.Issuer != "https://ci.example.com" || out.KeyID != env.s.OIDCIssuer.KeyID() ||
		out.JWKSURI != "https://ci.example.com/.well-known/jwks.json" ||
		out.PredicateType != "https://slsa.dev/provenance/v1" || out.Subjects != 2 {
		t.Fatalf("response metadata = %+v", out)
	}
	payload, err := oidc.VerifyDSSE(env.s.OIDCIssuer.JWKS(), out.Bundle)
	if err != nil {
		t.Fatalf("VerifyDSSE: %v", err)
	}
	var stmt struct {
		Type          string `json:"_type"`
		PredicateType string `json:"predicateType"`
		Subject       []struct {
			Name   string            `json:"name"`
			Digest map[string]string `json:"digest"`
		} `json:"subject"`
		Predicate map[string]any `json:"predicate"`
	}
	if err := json.Unmarshal(payload, &stmt); err != nil {
		t.Fatalf("decode statement: %v", err)
	}
	if stmt.Type != "https://in-toto.io/Statement/v1" || stmt.PredicateType != "https://slsa.dev/provenance/v1" || len(stmt.Subject) != 2 {
		t.Fatalf("statement = %+v", stmt)
	}
	if stmt.Subject[0].Digest["sha256"] != strings.Repeat("a", 64) ||
		stmt.Subject[1].Digest["sha256"] != strings.Repeat("b", 64) {
		t.Fatalf("subject digests = %+v", stmt.Subject)
	}
	if _, ok := stmt.Predicate["buildDefinition"]; !ok {
		t.Fatalf("predicate = %+v", stmt.Predicate)
	}

	// Refusal matrix: untrusted tiers, missing permission, bad bodies, wrong
	// job token, and disabled issuer.
	for name, tc := range map[string]struct {
		trust string
		perms map[string]string
		body  string
		code  int
	}{
		"fork":         {"fork", map[string]string{"id-token": "write"}, body, http.StatusForbidden},
		"pull_req":     {"pull_request", map[string]string{"id-token": "write"}, body, http.StatusForbidden},
		"no_perm":      {"trusted", map[string]string{"contents": "read"}, body, http.StatusForbidden},
		"empty_body":   {"trusted", map[string]string{"id-token": "write"}, `{"subjects":[]}`, http.StatusBadRequest},
		"bad_digest":   {"trusted", map[string]string{"id-token": "write"}, `{"subjects":[{"name":"a","digest":{"sha256":"short"}}]}`, http.StatusBadRequest},
		"bad_json":     {"trusted", map[string]string{"id-token": "write"}, `not-json`, http.StatusBadRequest},
		"missing_name": {"trusted", map[string]string{"id-token": "write"}, `{"subjects":[{"digest":{"sha256":"` + strings.Repeat("c", 64) + `"}}]}`, http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			_, j := env.createRunJob(t, tc.trust, tc.perms, "", "refs/heads/main")
			w := env.attest(j.ID, env.s.oidcRequestToken(j.ID, 3600), tc.body)
			if w.Code != tc.code {
				t.Fatalf("status = %d %s, want %d", w.Code, w.Body, tc.code)
			}
		})
	}
	w = env.attest(job.ID, env.s.oidcRequestToken(uuid.New(), 3600), body)
	if w.Code != http.StatusForbidden {
		t.Fatalf("wrong job token = %d %s, want 403", w.Code, w.Body)
	}
	env.s.OIDCIssuer = nil
	w = env.attest(job.ID, reqTok, body)
	if w.Code != http.StatusNotFound {
		t.Fatalf("disabled issuer = %d %s, want 404", w.Code, w.Body)
	}
}

func TestOIDCJobTokenRunnerTokenAuth(t *testing.T) {
	env := setupOIDCTestEnv(t)
	ctx := context.Background()
	_, job := env.createRunJob(t, "trusted", map[string]string{"id-token": "write"}, "", "refs/heads/main")
	runnerToken, runnerHash, err := auth.NewToken(auth.RunnerPrefix)
	if err != nil {
		t.Fatal(err)
	}
	runner, err := env.st.RegisterRunner(ctx, store.RegisterRunnerParams{
		OrgID: env.project.OrgID, Name: "oidc-runner-" + uuid.NewString()[:8],
		Hostname: "runner.test", OS: "linux", Arch: "amd64", CPUs: 2,
		MemoryBytes: 1 << 30, DiskBytes: 10 << 30, Labels: []string{}, TokenHash: runnerHash,
	})
	if err != nil {
		t.Fatalf("register runner: %v", err)
	}
	if _, err := env.st.Pool().Exec(ctx,
		`UPDATE jobs SET runner_id = $1 WHERE id = $2`, runner.ID, job.ID); err != nil {
		t.Fatal(err)
	}
	w := env.mintRequest(job.ID, runnerToken, "sts.amazonaws.com")
	if w.Code != http.StatusOK {
		t.Fatalf("runner-token mint = %d %s", w.Code, w.Body)
	}
	// A runner token cannot mint for a job leased to a different runner.
	_, otherJob := env.createRunJob(t, "trusted", map[string]string{"id-token": "write"}, "", "refs/heads/main")
	w = env.mintRequest(otherJob.ID, runnerToken, "sts.amazonaws.com")
	if w.Code != http.StatusNotFound {
		t.Fatalf("unleased runner mint = %d %s, want 404", w.Code, w.Body)
	}
	// Runner auth still enforces the job permission gate.
	_, noPermJob := env.createRunJob(t, "trusted", map[string]string{"contents": "read"}, "", "refs/heads/main")
	if _, err := env.st.Pool().Exec(ctx,
		`UPDATE jobs SET runner_id = $1 WHERE id = $2`, runner.ID, noPermJob.ID); err != nil {
		t.Fatal(err)
	}
	w = env.mintRequest(noPermJob.ID, runnerToken, "sts.amazonaws.com")
	if w.Code != http.StatusForbidden {
		t.Fatalf("runner-token no-permission mint = %d %s, want 403", w.Code, w.Body)
	}
}

func TestOIDCClaimTokenOnlyWhenEligible(t *testing.T) {
	env := setupOIDCTestEnv(t)
	ctx := context.Background()
	claimFor := func(runID, jobID uuid.UUID, trust string) (store.ClaimedJob, store.Run) {
		run, err := env.st.Run(ctx, runID)
		if err != nil {
			t.Fatal(err)
		}
		job, err := env.st.Job(ctx, jobID)
		if err != nil {
			t.Fatal(err)
		}
		src := map[string]any{}
		_ = json.Unmarshal(run.Source, &src)
		return store.ClaimedJob{
			Job: job, Run: run, Source: src, Attempt: 1,
			LeaseExpiresAt:  time.Now().Add(time.Minute),
			WorkflowContent: "on: workflow_dispatch",
		}, run
	}
	respond := func(trust string, perms map[string]string) map[string]any {
		run, job := env.createRunJob(t, trust, perms, "", "refs/heads/main")
		claimed, _ := claimFor(run.ID, job.ID, trust)
		gin.SetMode(gin.TestMode)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/runners/claim", nil)
		env.s.respondWithClaim(c, &claimed, store.Runner{OrgID: env.project.OrgID, Name: "r1"})
		if w.Code != http.StatusOK {
			t.Fatalf("respondWithClaim = %d %s", w.Code, w.Body)
		}
		var out struct {
			Job struct {
				OIDCToken   string            `json:"oidc_token"`
				Permissions map[string]string `json:"permissions"`
			} `json:"job"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("claim json: %v %s", err, w.Body)
		}
		return map[string]any{
			"token": out.Job.OIDCToken, "perms": out.Job.Permissions,
		}
	}

	ok := respond("trusted", map[string]string{"id-token": "write"})
	tok, _ := ok["token"].(string)
	if tok == "" {
		t.Fatal("eligible job claim missing OIDC request token")
	}
	claimedJobID, valid := env.s.parseOIDCRequestToken(tok)
	if !valid {
		t.Fatal("claim OIDC request token did not parse")
	}
	// Verify token is bound to the claimed job by checking against the DB.
	var count int
	if err := env.st.Pool().QueryRow(ctx,
		`SELECT count(*) FROM jobs j JOIN workflow_runs r ON r.id = j.run_id WHERE j.id = $1 AND r.trust_level = 'trusted'`,
		claimedJobID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("claim token job binding count=%d err=%v", count, err)
	}
	perms, havePerms := ok["perms"].(map[string]string)
	if !havePerms || perms["id-token"] != "write" {
		t.Fatalf("claim permissions = %v", ok["perms"])
	}
	for name, res := range map[string]map[string]any{
		"fork":     respond("fork", map[string]string{"id-token": "write"}),
		"pull_req": respond("pull_request", map[string]string{"id-token": "write"}),
		"no_perm":  respond("trusted", map[string]string{"contents": "read"}),
		"nil_perm": respond("trusted", nil),
	} {
		if res["token"] != "" {
			t.Fatalf("%s claim unexpectedly carried OIDC token", name)
		}
	}
	// Deployment is eligible too.
	if res := respond("deployment", map[string]string{"id-token": "write"}); res["token"] == "" {
		t.Fatal("deployment job claim missing OIDC token")
	}
}
