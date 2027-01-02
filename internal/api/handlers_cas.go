package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	"github.com/dvorinka/kern/internal/blobs"
	"github.com/dvorinka/kern/internal/secrets"
	"github.com/dvorinka/kern/internal/store"
)

const (
	casSubkeyLabel = "kern-cas-v1"
	casTokenPrefix = "cas1."
	ctxCASClaim    = "kern.cas_claim"
	casMaxBytes    = 2 << 30 // 2 GiB per CAS object
)

var (
	casNamespaceRe = regexp.MustCompile(`^[a-z0-9._-]{1,64}$`)
	casDigestRe    = regexp.MustCompile(`^[a-f0-9]{16,128}$`)
)

type casTokenClaims struct {
	JobID      string `json:"job_id"`
	OrgID      string `json:"org_id"`
	ProjectID  string `json:"project_id"`
	TrustLevel string `json:"trust_level"`
	Exp        int64  `json:"exp"`
}

func (s *Server) mintCASToken(job store.Job, run store.Run, orgID uuid.UUID, ttl time.Duration) string {
	if s.Cfg == nil || len(s.Cfg.SessionSecret) == 0 {
		return ""
	}
	if ttl <= 0 {
		ttl = 2 * time.Hour
	}
	claims := casTokenClaims{
		JobID:      job.ID.String(),
		OrgID:      orgID.String(),
		ProjectID:  run.ProjectID.String(),
		TrustLevel: run.TrustLevel,
		Exp:        time.Now().Add(ttl).Unix(),
	}
	raw, err := json.Marshal(claims)
	if err != nil {
		return ""
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	key := secrets.DeriveSubkey([]byte(s.Cfg.SessionSecret), casSubkeyLabel)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(payload))
	return casTokenPrefix + payload + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) parseCASToken(tok string) (casTokenClaims, bool) {
	if !strings.HasPrefix(tok, casTokenPrefix) || s.Cfg == nil {
		return casTokenClaims{}, false
	}
	rest := strings.TrimPrefix(tok, casTokenPrefix)
	payload, sigB64, ok := strings.Cut(rest, ".")
	if !ok || payload == "" || sigB64 == "" {
		return casTokenClaims{}, false
	}
	sig, err := base64.RawURLEncoding.DecodeString(sigB64)
	if err != nil {
		return casTokenClaims{}, false
	}
	verify := func(secret string) bool {
		if secret == "" {
			return false
		}
		key := secrets.DeriveSubkey([]byte(secret), casSubkeyLabel)
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(payload))
		return hmac.Equal(mac.Sum(nil), sig)
	}
	if !verify(s.Cfg.SessionSecret) && !verify(s.Cfg.SessionSecretPrevious) {
		return casTokenClaims{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return casTokenClaims{}, false
	}
	var claims casTokenClaims
	if err := json.Unmarshal(raw, &claims); err != nil {
		return casTokenClaims{}, false
	}
	if claims.Exp <= time.Now().Unix() {
		return casTokenClaims{}, false
	}
	return claims, true
}

func casWriteAllowed(trustLevel string) bool {
	return trustLevel != "fork" && trustLevel != "pull_request"
}

// requireCASClient authenticates either a job-scoped HKDF-signed cas1.* token
// or the leased runner's bearer token. Foreign jobs/orgs return 404.
func (s *Server) requireCASClient() gin.HandlerFunc {
	return func(c *gin.Context) {
		tok := bearer(c)
		if tok == "" {
			fail(c, http.StatusUnauthorized, "unauthorized", "CAS bearer token required")
			return
		}
		jobID, err := uuid.Parse(c.Param("jobID"))
		if err != nil {
			fail(c, http.StatusBadRequest, "invalid_job", "invalid job id")
			return
		}
		if strings.HasPrefix(tok, casTokenPrefix) {
			claims, ok := s.parseCASToken(tok)
			if !ok || claims.JobID != jobID.String() {
				fail(c, http.StatusUnauthorized, "unauthorized", "invalid or expired CAS token")
				return
			}
			c.Set(ctxCASClaim, claims)
			c.Next()
			return
		}
		runner, rerr := s.Store.RunnerByToken(c.Request.Context(), auth.HashToken(tok))
		if rerr != nil {
			fail(c, http.StatusUnauthorized, "unauthorized", "invalid CAS credential")
			return
		}
		job, jerr := s.Store.Job(c.Request.Context(), jobID)
		if jerr != nil || job.RunnerID == nil || *job.RunnerID != runner.ID {
			fail(c, http.StatusNotFound, "not_found", "job is not leased to this runner")
			return
		}
		run, rerr2 := s.Store.Run(c.Request.Context(), job.RunID)
		if rerr2 != nil {
			fail(c, http.StatusNotFound, "not_found", "run not found")
			return
		}
		c.Set(ctxCASClaim, casTokenClaims{
			JobID:      job.ID.String(),
			OrgID:      runner.OrgID.String(),
			ProjectID:  run.ProjectID.String(),
			TrustLevel: run.TrustLevel,
		})
		c.Next()
	}
}

func casScope(c *gin.Context) (orgID, projectID uuid.UUID, trust, namespace, digest string, ok bool) {
	v, exists := c.Get(ctxCASClaim)
	if !exists {
		fail(c, http.StatusUnauthorized, "unauthorized", "missing CAS claims")
		return uuid.Nil, uuid.Nil, "", "", "", false
	}
	claims := v.(casTokenClaims)
	var err1, err2 error
	orgID, err1 = uuid.Parse(claims.OrgID)
	projectID, err2 = uuid.Parse(claims.ProjectID)
	if err1 != nil || err2 != nil {
		fail(c, http.StatusUnauthorized, "unauthorized", "invalid CAS scope")
		return uuid.Nil, uuid.Nil, "", "", "", false
	}
	namespace = strings.ToLower(strings.TrimSpace(c.Param("namespace")))
	digest = strings.ToLower(strings.TrimSpace(c.Param("digest")))
	if !casNamespaceRe.MatchString(namespace) {
		fail(c, http.StatusBadRequest, "invalid_namespace", "namespace must match ^[a-z0-9._-]{1,64}$")
		return uuid.Nil, uuid.Nil, "", "", "", false
	}
	if !casDigestRe.MatchString(digest) {
		fail(c, http.StatusBadRequest, "invalid_digest", "digest must be 16-128 lowercase hex characters")
		return uuid.Nil, uuid.Nil, "", "", "", false
	}
	return orgID, projectID, claims.TrustLevel, namespace, digest, true
}

func (s *Server) casHead(c *gin.Context) {
	orgID, projectID, _, ns, digest, ok := casScope(c)
	if !ok {
		return
	}
	entry, err := s.Store.LookupCASEntry(c.Request.Context(), orgID, projectID, ns, digest)
	if errors.Is(err, store.ErrNotFound) {
		c.Status(http.StatusNotFound)
		return
	}
	if err != nil {
		s.internalError(c, err)
		return
	}
	s.Store.TouchCASEntry(c.Request.Context(), entry.ID)
	c.Header("X-Kern-CAS-Digest", entry.Digest)
	c.Header("Content-Length", strconv.FormatInt(entry.SizeBytes, 10))
	c.Status(http.StatusOK)
}

func (s *Server) casGet(c *gin.Context) {
	orgID, projectID, _, ns, digest, ok := casScope(c)
	if !ok {
		return
	}
	entry, err := s.Store.LookupCASEntry(c.Request.Context(), orgID, projectID, ns, digest)
	if errors.Is(err, store.ErrNotFound) {
		fail(c, http.StatusNotFound, "cas_miss", "CAS object not found")
		return
	}
	if err != nil {
		s.internalError(c, err)
		return
	}
	rc, size, err := s.blobStore(c.Request.Context()).Open(entry.BlobRef)
	if err != nil {
		s.internalError(c, err)
		return
	}
	if rc == nil {
		_ = s.Store.DeleteCASEntryByID(c.Request.Context(), entry.ID)
		fail(c, http.StatusNotFound, "cas_miss", "CAS blob missing")
		return
	}
	defer rc.Close()
	s.Store.TouchCASEntry(c.Request.Context(), entry.ID)
	c.Header("X-Kern-CAS-Digest", entry.Digest)
	c.DataFromReader(http.StatusOK, size, "application/octet-stream", rc, nil)
}

func (s *Server) casPut(c *gin.Context) {
	orgID, projectID, trust, ns, digest, ok := casScope(c)
	if !ok {
		return
	}
	if !casWriteAllowed(trust) {
		fail(c, http.StatusForbidden, "forbidden", "untrusted fork and pull_request jobs have read-only CAS access")
		return
	}
	// Stream to CAS while verifying SHA-256 against full 64-hex digests.
	if len(digest) == 64 {
		if _, err := hex.DecodeString(digest); err != nil {
			fail(c, http.StatusBadRequest, "invalid_digest", "digest must be valid hex")
			return
		}
	}
	if c.Request.ContentLength > casMaxBytes {
		fail(c, http.StatusRequestEntityTooLarge, "cas_too_large", "CAS object exceeds 2 GiB limit")
		return
	}
	blobRef, size, sha, deduped, err := blobs.PutContentAddressed(c.Request.Context(), s.Blobs, "build", io.LimitReader(c.Request.Body, casMaxBytes+1))
	if err != nil {
		s.internalError(c, err)
		return
	}
	if size > casMaxBytes {
		if !deduped {
			s.deleteBlobIfUnused(c.Request.Context(), blobRef)
		}
		fail(c, http.StatusRequestEntityTooLarge, "cas_too_large", "CAS object exceeds 2 GiB limit")
		return
	}
	if len(digest) == 64 && sha != digest {
		if !deduped {
			s.deleteBlobIfUnused(c.Request.Context(), blobRef)
		}
		fail(c, http.StatusBadRequest, "digest_mismatch", "uploaded content SHA-256 does not match digest")
		return
	}
	ttl := 7 * 24 * time.Hour
	if s.Cfg != nil && s.Cfg.CASRetention > 0 {
		ttl = s.Cfg.CASRetention
	}
	entry, err := s.Store.UpsertCASEntry(c.Request.Context(), orgID, projectID, ns, digest, blobRef, size, ttl)
	if err != nil {
		if !deduped {
			s.deleteBlobIfUnused(c.Request.Context(), blobRef)
		}
		s.internalError(c, err)
		return
	}
	go s.evictCASOverflow(projectID)
	c.JSON(http.StatusCreated, gin.H{
		"id":         entry.ID,
		"namespace":  entry.Namespace,
		"digest":     entry.Digest,
		"size_bytes": entry.SizeBytes,
		"sha256":     sha,
		"deduped":    deduped,
	})
}

func (s *Server) evictCASOverflow(projectID uuid.UUID) {
	if s.Cfg == nil || s.Blobs == nil || s.Cfg.CASProjectMaxBytes <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	refs, err := s.Store.DeleteProjectCASOverflow(ctx, projectID, s.Cfg.CASProjectMaxBytes)
	if err != nil {
		if s.Log != nil {
			s.Log.Error("evict cas overflow", zap.String("project", projectID.String()), zap.Error(err))
		}
		return
	}
	for _, ref := range refs {
		s.deleteBlobIfUnused(ctx, ref)
	}
}
