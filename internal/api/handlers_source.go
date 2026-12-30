package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/blobs"
	"github.com/dvorinka/kern/internal/store"
)

var bundleDigestRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// sourceBundlePrefix namespaces uploaded workspaces by org before project:
// equal slugs in different tenants must never dedupe into each other's trees.
func sourceBundlePrefix(orgID uuid.UUID, slug string) string {
	return "sources/" + orgID.String() + "/" + slug + "/"
}

// bundleRef names a source blob: content-addressed when the client supplies a
// digest, a fresh uuid otherwise.
func bundleRef(orgID uuid.UUID, slug, digest string) string {
	name := uuid.NewString()
	if bundleDigestRe.MatchString(digest) {
		name = digest
	}
	return fmt.Sprintf("%s%s.tar.gz", sourceBundlePrefix(orgID, slug), name)
}

// validSourceBundleRef reports whether ref belongs to this project's
// org-scoped upload prefix and currently has content.
func (s *Server) validSourceBundleRef(ctx context.Context, p store.Project, ref string) bool {
	if err := blobs.ValidateKey(ref); err != nil {
		return false
	}
	if !strings.HasPrefix(ref, sourceBundlePrefix(p.OrgID, p.Slug)) {
		return false
	}
	size, err := s.blobStore(ctx).Size(ref)
	return err == nil && size > 0
}

// uploadSource stores a tar.gz workspace bundle produced by `kern exec`. The
// blob reference it returns is passed back in the run trigger as bundle_ref.
// With ?sha256=<content digest> the store becomes content-addressed: an
// identical tree already present is returned without being written again.
func (s *Server) uploadSource(c *gin.Context) {
	user, _ := currentUser(c)
	p, err := s.Store.Project(c.Request.Context(), user.OrgID, c.Param("project"))
	if err != nil {
		s.internalError(c, err)
		return
	}
	digest := c.Query("sha256")
	if digest != "" && !bundleDigestRe.MatchString(digest) {
		fail(c, http.StatusBadRequest, "invalid_digest", "sha256 must be 64 lowercase hex characters")
		return
	}
	ref := bundleRef(p.OrgID, p.Slug, digest)
	if digest != "" {
		if rc, _, err := s.blobStore(c.Request.Context()).Open(ref); err == nil && rc != nil {
			rc.Close()
			size, _ := s.blobStore(c.Request.Context()).Size(ref)
			c.JSON(http.StatusOK, gin.H{"bundle_ref": ref, "size_bytes": size, "deduped": true})
			return
		}
	}
	max := s.Cfg.SourceMaxBytes
	if max > 0 && c.Request.ContentLength > max {
		fail(c, http.StatusRequestEntityTooLarge, "source_too_large",
			"source bundle exceeds KERN_SOURCE_MAX_BYTES")
		return
	}
	var body io.Reader = c.Request.Body
	if max > 0 {
		// Read one byte past the cap so chunked/lying Content-Length clients
		// cannot be silently truncated into a valid-looking blob.
		body = io.LimitReader(c.Request.Body, max+1)
	}
	size, sha, err := s.blobStore(c.Request.Context()).Put(ref, body)
	if err != nil {
		s.internalError(c, err)
		return
	}
	if max > 0 && size > max {
		if derr := s.blobStore(c.Request.Context()).Delete(ref); derr != nil {
			s.Log.Error("delete oversized source blob", zap.String("ref", ref), zap.Error(derr))
		}
		fail(c, http.StatusRequestEntityTooLarge, "source_too_large",
			"source bundle exceeds KERN_SOURCE_MAX_BYTES")
		return
	}
	if digest != "" && sha != digest {
		if derr := s.blobStore(c.Request.Context()).Delete(ref); derr != nil {
			s.Log.Error("delete digest-mismatched source blob", zap.String("ref", ref), zap.Error(derr))
		}
		fail(c, http.StatusBadRequest, "digest_mismatch",
			"uploaded content does not match the sha256 content digest")
		return
	}
	s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "source.upload", ref)
	c.JSON(http.StatusCreated, gin.H{"bundle_ref": ref, "size_bytes": size, "sha256": sha})
}

// resolveSource maps a content digest to an existing bundle, letting `kern
// exec` skip the upload entirely on a hit.
func (s *Server) resolveSource(c *gin.Context) {
	user, _ := currentUser(c)
	p, err := s.Store.Project(c.Request.Context(), user.OrgID, c.Param("project"))
	if err != nil {
		s.internalError(c, err)
		return
	}
	digest := c.Query("sha256")
	if !bundleDigestRe.MatchString(digest) {
		fail(c, http.StatusBadRequest, "invalid_digest", "sha256 must be 64 lowercase hex characters")
		return
	}
	ref := bundleRef(p.OrgID, p.Slug, digest)
	rc, _, err := s.blobStore(c.Request.Context()).Open(ref)
	if err != nil {
		s.internalError(c, err)
		return
	}
	if rc == nil {
		fail(c, http.StatusNotFound, "not_found", "no bundle for this content digest")
		return
	}
	rc.Close()
	size, _ := s.blobStore(c.Request.Context()).Size(ref)
	c.JSON(http.StatusOK, gin.H{"bundle_ref": ref, "size_bytes": size, "deduped": true})
}

// jobSource streams a run's uploaded workspace bundle to the runner leasing the
// job. Bundle refs are minted by uploadSource and carried in run.source.
func (s *Server) jobSource(c *gin.Context) {
	job, _, ok := s.runnerJob(c)
	if !ok {
		return
	}
	run, err := s.Store.Run(c.Request.Context(), job.RunID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	var src map[string]any
	_ = json.Unmarshal(run.Source, &src)
	ref, _ := src["bundle_ref"].(string)
	if ref == "" || blobs.ValidateKey(ref) != nil || !strings.HasPrefix(ref, "sources/") {
		fail(c, http.StatusNotFound, "not_found", "run has no uploaded source bundle")
		return
	}
	// The ref must live in this run's own org+project namespace. The legacy
	// slug-scoped prefix stays readable so bundles uploaded before org
	// keying still resolve; new uploads only mint the scoped form (#368).
	project, err := s.Store.ProjectByID(c.Request.Context(), run.ProjectID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	scoped := sourceBundlePrefix(project.OrgID, project.Slug)
	legacy := "sources/" + project.Slug + "/"
	if !strings.HasPrefix(ref, scoped) && !strings.HasPrefix(ref, legacy) {
		fail(c, http.StatusNotFound, "not_found", "source bundle not found for this run")
		return
	}
	rc, size, err := s.blobStore(c.Request.Context()).Open(ref)
	if err != nil {
		s.internalError(c, err)
		return
	}
	if rc == nil {
		fail(c, http.StatusNotFound, "not_found", "source bundle content missing")
		return
	}
	defer rc.Close()
	c.DataFromReader(http.StatusOK, size, "application/gzip", rc, nil)
}
