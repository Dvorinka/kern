package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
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
	ctxOIDCJob     = "kern.oidc_job"
	oidcTokenTTL   = 5 * time.Minute
	oidcRequestPfx = "oidc1"
	oidcAttestType = "application/vnd.in-toto+json"
	oidcAttestMax  = 1024
)

var oidcSHA256Re = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// initOIDCIssuer loads KERN_OIDC_ISSUER_KEY_FILE once. Empty means the
// feature is disabled; it never falls back to an ephemeral production key.
func (s *Server) initOIDCIssuer() {
	if s.OIDCIssuer != nil || s.Cfg == nil {
		return
	}
	if strings.TrimSpace(s.Cfg.OIDCIssuerKeyFile) == "" {
		if s.Log != nil {
			s.Log.Info("job OIDC issuer disabled: KERN_OIDC_ISSUER_KEY_FILE is empty")
		}
		return
	}
	issuerURL := strings.TrimSpace(s.Cfg.OIDCIssuerURL)
	if issuerURL == "" {
		issuerURL = strings.TrimSpace(s.Cfg.PublicBaseURL)
	}
	issuer, err := oidc.Load(s.Cfg.OIDCIssuerKeyFile, issuerURL)
	if err != nil {
		if s.Log != nil {
			s.Log.Error("job OIDC issuer disabled: invalid key or issuer URL", zap.Error(err))
		}
		return
	}
	s.OIDCIssuer = issuer
	if s.Log != nil {
		s.Log.Info("job OIDC issuer enabled",
			zap.String("issuer", issuer.Issuer()), zap.String("alg", issuer.Alg()))
	}
}

// oidcDiscovery serves GET /.well-known/openid-configuration.
func (s *Server) oidcDiscovery(c *gin.Context) {
	if s.OIDCIssuer == nil {
		fail(c, http.StatusNotFound, "oidc_disabled", "job OIDC issuer is not configured")
		return
	}
	c.Data(http.StatusOK, "application/json", s.OIDCIssuer.Discovery())
}

// oidcJWKS serves GET /.well-known/jwks.json.
func (s *Server) oidcJWKS(c *gin.Context) {
	if s.OIDCIssuer == nil {
		fail(c, http.StatusNotFound, "oidc_disabled", "job OIDC issuer is not configured")
		return
	}
	c.Data(http.StatusOK, "application/json", s.OIDCIssuer.JWKS())
}

// oidcTrustAllowed is the trust-tier gate for job OIDC tokens: fork and
// pull_request runs are hostile code and never receive an id-token.
func oidcTrustAllowed(level string) bool {
	switch level {
	case "trusted", "protected", "deployment":
		return true
	default:
		return false
	}
}

func oidcPermissionWrite(raw json.RawMessage) bool {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return false
	}
	var perms map[string]string
	if err := json.Unmarshal(raw, &perms); err != nil {
		return false
	}
	return perms["id-token"] == "write"
}

// oidcEligible reports whether a run/job may request an OIDC token.
func oidcEligible(trustLevel string, permissions json.RawMessage) bool {
	return oidcTrustAllowed(trustLevel) && oidcPermissionWrite(permissions)
}

// oidcClaimWarning explains why a job that requested id-token: write will
// not receive ACTIONS_ID_TOKEN_REQUEST_URL/TOKEN. Empty means either the job
// did not ask for id-token or the issuer will provide the credential.
func oidcClaimWarning(issuerConfigured bool, trustLevel string, permissions json.RawMessage) string {
	if !oidcPermissionWrite(permissions) {
		return ""
	}
	if !oidcTrustAllowed(trustLevel) {
		return fmt.Sprintf("id-token: write is ignored on %s runs; job OIDC tokens are issued only to trusted, protected, or deployment jobs", trustLevel)
	}
	if !issuerConfigured {
		return "id-token: write requested but the job OIDC issuer is disabled on this KERN instance (set KERN_OIDC_ISSUER_KEY_FILE on the API); ACTIONS_ID_TOKEN_REQUEST_URL and ACTIONS_ID_TOKEN_REQUEST_TOKEN were not set"
	}
	return ""
}

func oidcRequestTokenTTL(timeoutSeconds int) time.Duration {
	if timeoutSeconds <= 0 {
		timeoutSeconds = 3600
	}
	ttl := time.Duration(timeoutSeconds+300) * time.Second
	if ttl < 15*time.Minute {
		ttl = 15 * time.Minute
	}
	if ttl > 24*time.Hour {
		ttl = 24 * time.Hour
	}
	return ttl
}

// oidcRequestToken mints the short-lived job-scoped request credential that
// steps receive as ACTIONS_ID_TOKEN_REQUEST_TOKEN.
func (s *Server) oidcRequestToken(jobID uuid.UUID, timeoutSeconds int) string {
	exp := time.Now().Add(oidcRequestTokenTTL(timeoutSeconds)).Unix()
	mac := hmac.New(sha256.New, []byte(s.Cfg.SessionSecret))
	_, _ = fmt.Fprintf(mac, "oidc|v1|%s|%d", jobID, exp)
	return fmt.Sprintf("%s.%s.%d.%s", oidcRequestPfx, jobID, exp,
		base64.RawURLEncoding.EncodeToString(mac.Sum(nil)))
}

func (s *Server) parseOIDCRequestToken(token string) (uuid.UUID, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 4 || parts[0] != oidcRequestPfx {
		return uuid.Nil, false
	}
	jobID, err := uuid.Parse(parts[1])
	if err != nil {
		return uuid.Nil, false
	}
	exp, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return uuid.Nil, false
	}
	mac := hmac.New(sha256.New, []byte(s.Cfg.SessionSecret))
	_, _ = fmt.Fprintf(mac, "oidc|v1|%s|%s", parts[1], parts[2])
	want, err := base64.RawURLEncoding.DecodeString(parts[3])
	if err != nil || !hmac.Equal(mac.Sum(nil), want) {
		return uuid.Nil, false
	}
	return jobID, true
}

// requireOIDCClient authenticates the job OIDC token route: either the
// job-scoped request token exposed to steps or the runner's own token
// (lease-checked downstream).
func (s *Server) requireOIDCClient() gin.HandlerFunc {
	return func(c *gin.Context) {
		token := bearer(c)
		if token == "" {
			fail(c, http.StatusUnauthorized, "unauthenticated", "runner or job OIDC token required")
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
		jobID, ok := s.parseOIDCRequestToken(token)
		if !ok {
			fail(c, http.StatusUnauthorized, "invalid_token", "not a runner or job OIDC token")
			return
		}
		c.Set(ctxOIDCJob, jobID)
		c.Next()
	}
}

func (s *Server) runRepoFullName(ctx context.Context, run store.Run) string {
	var src map[string]any
	if len(run.Source) > 0 {
		_ = json.Unmarshal(run.Source, &src)
	}
	if repo, ok := src["repo_full_name"].(string); ok && repo != "" {
		return repo
	}
	if project, err := s.Store.ProjectByID(ctx, run.ProjectID); err == nil {
		return project.RepoFullName
	}
	return ""
}

// oidcJobGate resolves the authenticated job and enforces the shared OIDC
// gate: active in_progress job, eligible trust tier, and id-token: write.
func (s *Server) oidcJobGate(c *gin.Context) (store.Job, store.Run, bool) {
	jobID, err := uuid.Parse(c.Param("jobID"))
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_id", "job id must be a uuid")
		return store.Job{}, store.Run{}, false
	}
	var job store.Job
	if _, isRunner := currentRunner(c); isRunner {
		j, _, ok := s.runnerJob(c)
		if !ok {
			return store.Job{}, store.Run{}, false
		}
		if j.ID != jobID {
			fail(c, http.StatusForbidden, "forbidden", "job token is not valid for this job")
			return store.Job{}, store.Run{}, false
		}
		job = j
	} else {
		bound, ok := c.Get(ctxOIDCJob)
		if !ok {
			fail(c, http.StatusUnauthorized, "unauthenticated", "job OIDC token required")
			return store.Job{}, store.Run{}, false
		}
		if id := bound.(uuid.UUID); id != jobID {
			fail(c, http.StatusForbidden, "forbidden", "OIDC token is not valid for this job")
			return store.Job{}, store.Run{}, false
		}
		job, err = s.Store.Job(c.Request.Context(), jobID)
		if err != nil {
			s.internalError(c, err)
			return store.Job{}, store.Run{}, false
		}
	}
	if job.Status != "in_progress" {
		fail(c, http.StatusConflict, "job_not_running", "job is not in progress")
		return store.Job{}, store.Run{}, false
	}
	run, err := s.Store.Run(c.Request.Context(), job.RunID)
	if err != nil {
		s.internalError(c, err)
		return store.Job{}, store.Run{}, false
	}
	if !oidcEligible(run.TrustLevel, job.Permissions) {
		fail(c, http.StatusForbidden, "oidc_not_allowed",
			"job trust level or permissions do not allow id-token")
		return store.Job{}, store.Run{}, false
	}
	return job, run, true
}

// issueJobOIDCToken serves GET /api/v1/runners/jobs/:jobID/oidc-token.
// It verifies the request token is bound to an active in_progress job whose
// trust tier and id-token: write permission allow issuance, then signs a
// 5-minute JWT for the requested audience and masks it in job logs.
func (s *Server) issueJobOIDCToken(c *gin.Context) {
	if s.OIDCIssuer == nil {
		fail(c, http.StatusNotFound, "oidc_disabled", "job OIDC issuer is not configured (set KERN_OIDC_ISSUER_KEY_FILE)")
		return
	}
	job, run, ok := s.oidcJobGate(c)
	if !ok {
		return
	}
	audience := ""
	for _, raw := range c.QueryArray("audience") {
		if v := strings.TrimSpace(raw); v != "" {
			audience = v
			break
		}
	}
	if audience == "" {
		fail(c, http.StatusBadRequest, "missing_audience", "audience query parameter is required")
		return
	}
	repo := s.runRepoFullName(c.Request.Context(), run)
	if repo == "" {
		fail(c, http.StatusConflict, "missing_repository", "run has no repository identity")
		return
	}
	sub := fmt.Sprintf("repo:%s:ref:%s", repo, run.Ref)
	if job.Environment != "" {
		sub = fmt.Sprintf("repo:%s:environment:%s", repo, job.Environment)
	}
	workflow := run.WorkflowName
	if workflow == "" {
		workflow = run.WorkflowPath
	}
	now := time.Now().UTC()
	token, err := s.OIDCIssuer.Sign(oidc.Claims{
		Sub:         sub,
		Aud:         audience,
		Iat:         now.Unix(),
		Exp:         now.Add(oidcTokenTTL).Unix(),
		Jti:         uuid.NewString(),
		Repository:  repo,
		Ref:         run.Ref,
		Sha:         run.SHA,
		Actor:       run.Actor,
		Workflow:    workflow,
		Environment: job.Environment,
		RunID:       run.ID.String(),
		RunNumber:   run.RunNumber,
	})
	if err != nil {
		s.internalError(c, err)
		return
	}
	s.addClaimMasks(job.ID, token)
	if s.Log != nil {
		s.Log.Info("job OIDC token issued",
			zap.String("job", job.ID.String()), zap.String("audience", audience))
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"value": token})
}

type attestRequest struct {
	Subjects []struct {
		Name   string            `json:"name"`
		Digest map[string]string `json:"digest"`
	} `json:"subjects"`
}

type inTotoSubject struct {
	Name   string            `json:"name"`
	Digest map[string]string `json:"digest"`
}

type inTotoStatement struct {
	Type          string          `json:"_type"`
	Subject       []inTotoSubject `json:"subject"`
	PredicateType string          `json:"predicateType"`
	Predicate     map[string]any  `json:"predicate"`
}

// issueJobAttestation serves POST /api/v1/runners/jobs/:jobID/attestations.
// KERN signs an in-toto Statement v1 / SLSA provenance v1 predicate over the
// job-supplied subjects with the same issuer key that signs job OIDC tokens,
// returning a DSSE envelope verifiable against /.well-known/jwks.json. This
// is the KERN-native alternative to GitHub's actions/attest-build-provenance,
// whose Sigstore Fulcio and attestations API trust GitHub-issued OIDC only.
func (s *Server) issueJobAttestation(c *gin.Context) {
	if s.OIDCIssuer == nil {
		fail(c, http.StatusNotFound, "oidc_disabled", "job OIDC issuer is not configured (set KERN_OIDC_ISSUER_KEY_FILE)")
		return
	}
	job, run, ok := s.oidcJobGate(c)
	if !ok {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20)
	var req attestRequest
	if err := json.NewDecoder(c.Request.Body).Decode(&req); err != nil && err != io.EOF {
		fail(c, http.StatusBadRequest, "invalid_body", "request body must be JSON with a subjects array")
		return
	}
	if len(req.Subjects) == 0 {
		fail(c, http.StatusBadRequest, "missing_subjects", "at least one subject is required")
		return
	}
	if len(req.Subjects) > oidcAttestMax {
		fail(c, http.StatusBadRequest, "too_many_subjects", fmt.Sprintf("at most %d subjects are allowed", oidcAttestMax))
		return
	}
	subjects := make([]inTotoSubject, 0, len(req.Subjects))
	seen := map[string]bool{}
	for _, sub := range req.Subjects {
		name := strings.TrimSpace(sub.Name)
		if name == "" || len(name) > 512 {
			fail(c, http.StatusBadRequest, "invalid_subject", "each subject needs a non-empty name up to 512 characters")
			return
		}
		sha := strings.ToLower(strings.TrimSpace(sub.Digest["sha256"]))
		if !oidcSHA256Re.MatchString(sha) {
			fail(c, http.StatusBadRequest, "invalid_digest", "each subject digest.sha256 must be 64 hex characters")
			return
		}
		key := name + "\x00" + sha
		if seen[key] {
			continue
		}
		seen[key] = true
		subjects = append(subjects, inTotoSubject{Name: name, Digest: map[string]string{"sha256": sha}})
	}
	repo := s.runRepoFullName(c.Request.Context(), run)
	workflow := run.WorkflowName
	if workflow == "" {
		workflow = run.WorkflowPath
	}
	builderID := "kern-runner:unknown"
	runnerIDStr := ""
	if job.RunnerID != nil {
		runnerIDStr = job.RunnerID.String()
		builderID = "kern-runner:" + runnerIDStr
	} else if job.RunnerName != "" {
		builderID = "kern-runner:" + job.RunnerName
	}
	deps := []map[string]any{}
	if repo != "" && run.SHA != "" {
		deps = append(deps, map[string]any{
			"uri":    "https://github.com/" + repo,
			"digest": map[string]string{"gitCommit": run.SHA},
		})
	}
	statement := inTotoStatement{
		Type:          "https://in-toto.io/Statement/v1",
		Subject:       subjects,
		PredicateType: "https://slsa.dev/provenance/v1",
		Predicate: map[string]any{
			"buildDefinition": map[string]any{
				"buildType": "https://kern.dev/buildtypes/workflow/v1",
				"externalParameters": map[string]any{
					"repo": repo, "ref": run.Ref, "sha": run.SHA,
					"workflow_name": workflow, "workflow_path": run.WorkflowPath,
					"run_id": run.ID.String(), "run_number": run.RunNumber,
					"actor": run.Actor, "event": run.Event,
				},
				"internalParameters": map[string]any{
					"job_id": job.ID.String(), "job_key": job.Key, "job_name": job.Name,
					"environment": job.Environment, "trust_level": run.TrustLevel,
				},
				"resolvedDependencies": deps,
			},
			"runDetails": map[string]any{
				"builder": map[string]any{
					"id": builderID, "name": "KERN runner",
					"runner_id": runnerIDStr, "version": job.RunnerVersion,
				},
				"metadata": map[string]any{
					"invocationId": run.ID.String(),
					"startedOn":    job.StartedAt,
					"finishedOn":   job.CompletedAt,
				},
			},
		},
	}
	payload, err := json.Marshal(statement)
	if err != nil {
		s.internalError(c, err)
		return
	}
	env, err := s.OIDCIssuer.SignDSSE(oidcAttestType, payload)
	if err != nil {
		s.internalError(c, err)
		return
	}
	issuer := strings.TrimRight(s.OIDCIssuer.Issuer(), "/")
	if s.Log != nil {
		s.Log.Info("job provenance signed",
			zap.String("job", job.ID.String()), zap.Int("subjects", len(subjects)),
			zap.String("predicate_type", "https://slsa.dev/provenance/v1"))
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{
		"bundle":         env,
		"issuer":         issuer,
		"key_id":         s.OIDCIssuer.KeyID(),
		"jwks_uri":       issuer + "/.well-known/jwks.json",
		"predicate_type": "https://slsa.dev/provenance/v1",
		"subjects":       len(subjects),
	})
}
