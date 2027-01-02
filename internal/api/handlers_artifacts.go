package api

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/blobs"
	"github.com/dvorinka/kern/internal/store"
)

var artifactNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// uploadArtifact stores a tar.gz payload produced by actions/upload-artifact on the runner.
func (s *Server) uploadArtifact(c *gin.Context) {
	job, _, ok := s.runnerJob(c)
	if !ok {
		return
	}
	name := c.Param("name")
	if !artifactNameRe.MatchString(name) {
		fail(c, http.StatusBadRequest, "invalid_name", "artifact name may contain letters, digits, '.', '_' and '-'")
		return
	}
	// retention_days overrides the instance default expiry (clamped 1..365).
	retention := 30
	if s.Cfg != nil && s.Cfg.ArtifactRetentionDays > 0 {
		retention = s.Cfg.ArtifactRetentionDays
	}
	if raw := c.Query("retention_days"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			retention = min(max(n, 1), 365)
		}
	}
	// Content-addressed storage deduplicates identical artifacts across runs.
	key, size, sha, deduped, err := blobs.PutContentAddressed(c.Request.Context(), s.Blobs, "artifacts", io.LimitReader(c.Request.Body, 4<<30))
	if err != nil {
		s.internalError(c, err)
		return
	}
	var orgQuota int64
	if s.Cfg != nil && s.Cfg.OrgBlobQuotaMB > 0 {
		orgQuota = s.Cfg.OrgBlobQuotaMB << 20
	}
	a, err := s.Store.CreateArtifactIfQuotas(c.Request.Context(), job.RunID, job.ID,
		name, key, size, sha, s.artifactQuotaBytes(c, job.RunID), orgQuota, retention)
	if errors.Is(err, store.ErrOrgBlobQuota) {
		if !deduped {
			s.deleteBlobIfUnused(c.Request.Context(), key)
		}
		fail(c, http.StatusRequestEntityTooLarge, "org_blob_quota_exceeded", "organization blob quota exceeded")
		return
	}
	if errors.Is(err, store.ErrArtifactQuota) {
		if !deduped {
			s.deleteBlobIfUnused(c.Request.Context(), key)
		}
		fail(c, http.StatusRequestEntityTooLarge, "quota_exceeded", "artifact quota exceeded")
		return
	}
	if err != nil {
		if !deduped {
			s.deleteBlobIfUnused(c.Request.Context(), key)
		}
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"artifact": gin.H{"id": a.ID, "name": a.Name, "size": a.SizeBytes, "deduped": deduped}})
}

// artifactQuotaBytes resolves the project's artifact_quota_mb setting to
// bytes. Any lookup failure yields 0 (unlimited) — quota enforcement must
// never fail an upload it cannot evaluate.
func (s *Server) artifactQuotaBytes(c *gin.Context, runID uuid.UUID) int64 {
	run, err := s.Store.Run(c.Request.Context(), runID)
	if err != nil {
		return 0
	}
	raw, err := s.Store.ProjectSettings(c.Request.Context(), run.ProjectID)
	if err != nil {
		return 0
	}
	mb, err := strconv.ParseInt(settingsValue(raw, "artifact_quota_mb", "0"), 10, 64)
	if err != nil || mb <= 0 {
		return 0
	}
	return mb << 20
}

// deleteBlobIfUnused deletes key immediately for legacy non-CAS keys, or
// checks database references first for content-addressed cas/ keys.
func (s *Server) deleteBlobIfUnused(ctx context.Context, key string) {
	if s.Blobs == nil || key == "" {
		return
	}
	if blobs.IsCASKey(key) {
		inUse, err := s.Store.BlobRefInUse(ctx, key)
		if err != nil || inUse {
			return
		}
	}
	if err := s.blobStore(ctx).Delete(key); err != nil && s.Log != nil {
		s.Log.Error("delete blob", zap.String("ref", key), zap.Error(err))
	}
}

// serveArtifactStream sends stored zstd or gzip artifacts cleanly. Clients
// advertising Accept: application/zstd receive zstd directly; legacy clients
// receive zstd transcoded to gzip on the fly.
func serveArtifactStream(c *gin.Context, rc io.ReadCloser, size int64, name string, attachment bool) {
	defer rc.Close()
	head, replay, err := blobs.PeekReader(rc, len(blobs.ZstdMagic))
	if err != nil {
		fail(c, http.StatusInternalServerError, "read_error", "failed to read artifact stream")
		return
	}
	isZstd := blobs.IsZstdHeader(head)
	acceptsZstd := strings.Contains(strings.ToLower(c.GetHeader("Accept")), "application/zstd")
	safeName := strings.ReplaceAll(name, `"`, "")
	if isZstd && acceptsZstd {
		if attachment {
			c.Header("Content-Disposition", `attachment; filename="`+safeName+`.tar.zst"`)
		}
		c.DataFromReader(http.StatusOK, size, "application/zstd", replay, nil)
		return
	}
	if isZstd && !acceptsZstd {
		zr, err := zstd.NewReader(replay, zstd.WithDecoderConcurrency(1))
		if err != nil {
			fail(c, http.StatusInternalServerError, "decompress_error", "failed to decode zstd artifact")
			return
		}
		defer zr.Close()
		pr, pw := io.Pipe()
		go func() {
			gw, gerr := gzip.NewWriterLevel(pw, gzip.BestSpeed)
			if gerr != nil {
				_ = pw.CloseWithError(gerr)
				return
			}
			_, cerr := io.Copy(gw, zr)
			gclose := gw.Close()
			if cerr != nil {
				_ = pw.CloseWithError(cerr)
				return
			}
			_ = pw.CloseWithError(gclose)
		}()
		defer pr.Close()
		if attachment {
			c.Header("Content-Disposition", `attachment; filename="`+safeName+`.tar.gz"`)
		}
		c.DataFromReader(http.StatusOK, -1, "application/gzip", pr, nil)
		return
	}
	if attachment {
		c.Header("Content-Disposition", `attachment; filename="`+safeName+`.tar.gz"`)
	}
	c.DataFromReader(http.StatusOK, size, "application/gzip", replay, nil)
}

// downloadArtifact streams an artifact back to a runner for actions/download-artifact.
func (s *Server) downloadArtifact(c *gin.Context) {
	job, _, ok := s.runnerJob(c)
	if !ok {
		return
	}
	a, err := s.Store.ArtifactByName(c.Request.Context(), job.RunID, c.Param("name"))
	if err != nil {
		s.internalError(c, err)
		return
	}
	rc, size, err := s.blobStore(c.Request.Context()).Open(a.BlobRef)
	if err != nil {
		s.internalError(c, err)
		return
	}
	if rc == nil {
		fail(c, http.StatusNotFound, "not_found", "artifact content missing")
		return
	}
	serveArtifactStream(c, rc, size, a.Name, false)
}

// jobArtifacts lists artifact names in this run (runner-side download-all).
func (s *Server) jobArtifacts(c *gin.Context) {
	job, _, ok := s.runnerJob(c)
	if !ok {
		return
	}
	run, err := s.Store.Run(c.Request.Context(), job.RunID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	project, err := s.Store.ProjectByID(c.Request.Context(), run.ProjectID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	rows, err := s.Store.Artifacts(c.Request.Context(), project.OrgID, &job.RunID, 500)
	if err != nil {
		s.internalError(c, err)
		return
	}
	names := []string{}
	for _, a := range rows {
		names = append(names, a.Name)
	}
	c.JSON(http.StatusOK, gin.H{"artifacts": names})
}

func parseOptionalInt64(raw string) (*int64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, true
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return nil, false
	}
	return &n, true
}

func (s *Server) listArtifacts(c *gin.Context) {
	user, _ := currentUser(c)
	var runID *uuid.UUID
	if v := c.Query("run_id"); v != "" {
		id, ok := s.resolveRunID(c, v, user.OrgID)
		if !ok {
			return
		}
		runID = &id
	}
	var projectID *uuid.UUID
	if slug := strings.TrimSpace(c.Query("project")); slug != "" {
		p, err := s.Store.Project(c.Request.Context(), user.OrgID, slug)
		if err != nil {
			s.writeErr(c, err)
			return
		}
		projectID = &p.ID
	}
	minBytes, okMin := parseOptionalInt64(c.Query("min_size"))
	maxBytes, okMax := parseOptionalInt64(c.Query("max_size"))
	if !okMin || !okMax {
		fail(c, http.StatusBadRequest, "invalid_size", "min_size and max_size must be non-negative byte counts")
		return
	}
	older, okOlder := parseOptionalInt64(c.Query("older_than_seconds"))
	if !okOlder {
		fail(c, http.StatusBadRequest, "invalid_age", "older_than_seconds must be a non-negative integer")
		return
	}
	olderSecs := int64(0)
	if older != nil {
		olderSecs = *older
	}
	limit := parseInt(c.DefaultQuery("limit", "200"), 200)
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	offset := parseInt(c.DefaultQuery("offset", "0"), 0)
	if offset < 0 {
		offset = 0
	}
	rows, total, err := s.Store.ArtifactsFiltered(c.Request.Context(), store.ArtifactFilter{
		OrgID: user.OrgID, RunID: runID, ProjectID: projectID,
		Name: strings.TrimSpace(c.Query("name")), OlderThanSeconds: olderSecs,
		MinBytes: minBytes, MaxBytes: maxBytes, Limit: limit, Offset: offset,
	})
	if err != nil {
		s.internalError(c, err)
		return
	}
	count, bytes, largest, runs, err := s.Store.ArtifactStats(c.Request.Context(), user.OrgID, runID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"artifacts": rows,
		"total":     total,
		"limit":     limit,
		"offset":    offset,
		"stats":     gin.H{"count": count, "bytes": bytes, "largest": largest, "runs": runs},
	})
}

func (s *Server) deleteArtifact(c *gin.Context) {
	user, _ := currentUser(c)
	id, ok := s.artifactIDParam(c)
	if !ok {
		return
	}
	ref, err := s.Store.DeleteArtifact(c.Request.Context(), user.OrgID, id)
	if err != nil {
		s.internalError(c, err)
		return
	}
	s.deleteBlobIfUnused(c.Request.Context(), ref)
	s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "artifact.delete", id.String())
	c.Status(http.StatusNoContent)
}

func (s *Server) getArtifact(c *gin.Context) {
	user, _ := currentUser(c)
	id, ok := s.artifactIDParam(c)
	if !ok {
		return
	}
	a, err := s.Store.Artifact(c.Request.Context(), user.OrgID, id)
	if err != nil {
		s.internalError(c, err)
		return
	}
	rc, size, err := s.blobStore(c.Request.Context()).Open(a.BlobRef)
	if err != nil {
		s.internalError(c, err)
		return
	}
	if rc == nil {
		fail(c, http.StatusNotFound, "not_found", "artifact content missing")
		return
	}
	serveArtifactStream(c, rc, size, a.Name, true)
}

// getArtifactProvenance returns the in-toto/SLSA-style metadata attestation
// for one artifact in the caller's org. It is explicitly labeled unsigned
// metadata — KERN has no configured cosign/Sigstore signing key.
func (s *Server) getArtifactProvenance(c *gin.Context) {
	user, _ := currentUser(c)
	id, ok := s.artifactIDParam(c)
	if !ok {
		return
	}
	prov, err := s.Store.ArtifactProvenance(c.Request.Context(), user.OrgID, id)
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, prov)
}
