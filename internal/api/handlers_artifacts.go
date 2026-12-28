package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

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
	// retention_days overrides the 90-day default expiry (clamped 1..365).
	retention := 0
	if raw := c.Query("retention_days"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			retention = min(max(n, 1), 365)
		}
	}
	key := fmt.Sprintf("artifacts/%s/%s.tar.gz", job.RunID.String(), name)
	size, sha, err := s.blobStore(c.Request.Context()).Put(key, io.LimitReader(c.Request.Body, 4<<30))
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
		_ = s.blobStore(c.Request.Context()).Delete(key)
		fail(c, http.StatusRequestEntityTooLarge, "org_blob_quota_exceeded", "organization blob quota exceeded")
		return
	}
	if errors.Is(err, store.ErrArtifactQuota) {
		_ = s.blobStore(c.Request.Context()).Delete(key)
		fail(c, http.StatusRequestEntityTooLarge, "quota_exceeded", "artifact quota exceeded")
		return
	}
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"artifact": gin.H{"id": a.ID, "name": a.Name, "size": a.SizeBytes}})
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
	defer rc.Close()
	c.DataFromReader(http.StatusOK, size, "application/gzip", rc, nil)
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
	if err := s.blobStore(c.Request.Context()).Delete(ref); err != nil {
		s.Log.Error("delete artifact blob", zap.String("ref", ref), zap.Error(err))
	}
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
	defer rc.Close()
	c.Header("Content-Disposition", `attachment; filename="`+strings.ReplaceAll(a.Name, `"`, "")+`.tar.gz"`)
	c.DataFromReader(http.StatusOK, size, "application/gzip", rc, nil)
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
