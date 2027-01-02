package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/blobs"
	"github.com/dvorinka/kern/internal/github"
	"github.com/dvorinka/kern/internal/store"
)

const defaultPruneAgeSeconds = 30 * 24 * 60 * 60

func decodeOptionalJSON(c *gin.Context, dst any) bool {
	if c.Request.Body == nil {
		return true
	}
	err := json.NewDecoder(c.Request.Body).Decode(dst)
	if err != nil && !errors.Is(err, io.EOF) {
		fail(c, http.StatusBadRequest, "invalid_body", "invalid JSON body")
		return false
	}
	return true
}

// splitStatusList parses a comma-separated status filter into a slice.
func splitStatusList(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func (s *Server) resolveProjectFilter(c *gin.Context, orgID uuid.UUID, ref string) (*uuid.UUID, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, true
	}
	p, err := s.Store.Project(c.Request.Context(), orgID, ref)
	if err != nil {
		s.writeErr(c, err)
		return nil, false
	}
	return &p.ID, true
}

func olderSecondsOrDefault(v *int64, def int64) time.Duration {
	n := def
	if v != nil {
		n = *v
	}
	if n < 0 {
		n = 0
	}
	return time.Duration(n) * time.Second
}

// cleanupBlobObjects deletes exact keys and every object under the returned
// prefixes. It runs detached from the request context so a client disconnect
// cannot strand database-committed rows with orphaned blobs.
func (s *Server) cleanupBlobObjects(refs, prefixes []string) (int, int) {
	if s.Blobs == nil || (len(refs) == 0 && len(prefixes) == 0) {
		return 0, 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	st := s.blobStore(ctx)
	keys := map[string]struct{}{}
	for _, ref := range refs {
		if ref = strings.TrimSpace(ref); ref != "" {
			keys[ref] = struct{}{}
		}
	}
	errCount := 0
	for _, prefix := range prefixes {
		if prefix == "" {
			continue
		}
		found, err := st.List(prefix)
		if err != nil {
			errCount++
			if s.Log != nil {
				s.Log.Warn("list blob prefix for cleanup", zap.String("prefix", prefix), zap.Error(err))
			}
			continue
		}
		for _, key := range found {
			keys[key] = struct{}{}
		}
	}
	deleted := 0
	for key := range keys {
		if blobs.IsCASKey(key) {
			if inUse, err := s.Store.BlobRefInUse(ctx, key); err != nil || inUse {
				continue
			}
		}
		if err := st.Delete(key); err != nil {
			errCount++
			if s.Log != nil {
				s.Log.Warn("delete blob for cleanup", zap.String("key", key), zap.Error(err))
			}
			continue
		}
		deleted++
	}
	return deleted, errCount
}

// Project lifecycle ---------------------------------------------------------

type projectArchiveRequest struct {
	Archived *bool `json:"archived"`
}

func (s *Server) patchProject(c *gin.Context) {
	user, _ := currentUser(c)
	var req projectArchiveRequest
	if !decodeOptionalJSON(c, &req) {
		return
	}
	if req.Archived == nil {
		fail(c, http.StatusBadRequest, "invalid_body", "archived is required (true to archive, false to unarchive)")
		return
	}
	p, err := s.Store.SetProjectArchived(c.Request.Context(), user.OrgID, c.Param("project"), *req.Archived)
	if err != nil {
		s.writeErr(c, err)
		return
	}
	action := "project.unarchive"
	if *req.Archived {
		action = "project.archive"
	}
	s.auditAsMeta(c.Request.Context(), c, user, action, p.Slug, map[string]any{
		"project_id": p.ID, "archived": *req.Archived,
	})
	c.JSON(http.StatusOK, gin.H{"project": p})
}

func (s *Server) projectDeleteImpact(c *gin.Context) {
	user, _ := currentUser(c)
	impact, err := s.Store.ProjectDeleteImpact(c.Request.Context(), user.OrgID, c.Param("project"))
	if err != nil {
		s.writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, impact)
}

func (s *Server) deleteProject(c *gin.Context) {
	user, _ := currentUser(c)
	result, err := s.Store.DeleteProject(c.Request.Context(), user.OrgID, c.Param("project"))
	if err != nil {
		s.writeErr(c, err)
		return
	}
	deleted, errs := s.cleanupBlobObjects(result.BlobRefList, result.BlobPrefixes)
	result.BlobsDeleted = deleted
	result.BlobErrors = errs
	s.auditAsMeta(c.Request.Context(), c, user, "project.delete", result.Slug, map[string]any{
		"project_id": result.ProjectID, "runs": result.Runs, "jobs": result.Jobs,
		"workflows": result.Workflows, "workflow_versions": result.WorkflowVersions,
		"secrets": result.Secrets, "vars": result.Vars,
		"environments": result.Environments, "deployments": result.Deployments,
		"invites": result.Invites, "artifacts": result.Artifacts,
		"cache_entries": result.CacheEntries, "previews": result.Previews,
		"runs_cancelled": result.RunsCancelled, "jobs_cancelled": result.JobsCancelled,
		"blobs_deleted": deleted, "blob_errors": errs,
	})
	c.JSON(http.StatusOK, result)
}

type projectClearRequest struct {
	OlderThanSeconds int64 `json:"older_than_seconds"`
	DryRun           bool  `json:"dry_run"`
}

type projectClearResult struct {
	DryRun       bool                 `json:"dry_run"`
	Project      string               `json:"project"`
	Runs         store.RunPruneResult `json:"runs"`
	CacheEntries store.CleanupResult  `json:"cache_entries"`
	BlobsDeleted int                  `json:"blobs_deleted"`
	BlobErrors   int                  `json:"blob_errors"`
}

func (s *Server) clearProject(c *gin.Context) {
	user, _ := currentUser(c)
	p, err := s.Store.Project(c.Request.Context(), user.OrgID, c.Param("project"))
	if err != nil {
		s.writeErr(c, err)
		return
	}
	var req projectClearRequest
	if !decodeOptionalJSON(c, &req) {
		return
	}
	older := olderSecondsOrDefault(&req.OlderThanSeconds, 0)
	runRes, err := s.Store.PruneRuns(c.Request.Context(), store.RunPruneFilter{
		OrgID: user.OrgID, ProjectID: &p.ID, Statuses: []string{"completed", "cancelled"},
		OlderThan: older, DryRun: req.DryRun,
	})
	if err != nil {
		s.writeErr(c, err)
		return
	}
	cacheRes, err := s.Store.PruneCacheEntries(c.Request.Context(), user.OrgID, &p.ID, older, req.DryRun)
	if err != nil {
		s.writeErr(c, err)
		return
	}
	out := projectClearResult{DryRun: req.DryRun, Project: p.Slug, Runs: runRes, CacheEntries: cacheRes}
	if !req.DryRun {
		refs := append(append([]string{}, runRes.BlobRefList...), cacheRes.BlobRefList...)
		prefixes := append(append([]string{}, runRes.BlobPrefixes...), cacheRes.BlobPrefixes...)
		out.BlobsDeleted, out.BlobErrors = s.cleanupBlobObjects(refs, prefixes)
		out.Runs.BlobsDeleted = out.BlobsDeleted
		s.auditAsMeta(c.Request.Context(), c, user, "project.clear", p.Slug, map[string]any{
			"project_id": p.ID, "older_than_seconds": int64(older.Seconds()),
			"runs": runRes.Runs, "jobs": runRes.Jobs, "cache_entries": cacheRes.Entries,
			"blobs_deleted": out.BlobsDeleted, "blob_errors": out.BlobErrors,
		})
	}
	c.JSON(http.StatusOK, out)
}

// Queue ---------------------------------------------------------------------

func (s *Server) queueSummary(c *gin.Context) {
	user, _ := currentUser(c)
	projectID, ok := s.resolveProjectFilter(c, user.OrgID, c.Query("project"))
	if !ok {
		return
	}
	summary, err := s.Store.QueueSummary(c.Request.Context(), user.OrgID, projectID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, summary)
}

type queueCleanupRequest struct {
	DryRun bool `json:"dry_run"`
}

func (s *Server) queueCleanup(c *gin.Context) {
	user, _ := currentUser(c)
	var req queueCleanupRequest
	if !decodeOptionalJSON(c, &req) {
		return
	}
	n, err := s.Store.CleanupOrphanedJobs(c.Request.Context(), user.OrgID, req.DryRun)
	if err != nil {
		s.internalError(c, err)
		return
	}
	if !req.DryRun {
		s.auditAsMeta(c.Request.Context(), c, user, "queue.cleanup", fmt.Sprintf("%d orphaned jobs", n), map[string]any{
			"cancelled_jobs": n,
		})
	}
	c.JSON(http.StatusOK, gin.H{"dry_run": req.DryRun, "cancelled_jobs": n})
}

// Run admin operations ------------------------------------------------------

type runAdminRequest struct {
	Project          string `json:"project"`
	Status           string `json:"status"`
	OlderThanSeconds *int64 `json:"older_than_seconds"`
	DryRun           bool   `json:"dry_run"`
}

func (s *Server) pruneRuns(c *gin.Context) {
	user, _ := currentUser(c)
	var req runAdminRequest
	if !decodeOptionalJSON(c, &req) {
		return
	}
	projectID, ok := s.resolveProjectFilter(c, user.OrgID, req.Project)
	if !ok {
		return
	}
	older := olderSecondsOrDefault(req.OlderThanSeconds, defaultPruneAgeSeconds)
	res, err := s.Store.PruneRuns(c.Request.Context(), store.RunPruneFilter{
		OrgID: user.OrgID, ProjectID: projectID, Statuses: splitStatusList(req.Status),
		OlderThan: older, DryRun: req.DryRun,
	})
	if err != nil {
		s.writeErr(c, err)
		return
	}
	if !req.DryRun {
		deleted, errs := s.cleanupBlobObjects(res.BlobRefList, res.BlobPrefixes)
		res.BlobsDeleted = deleted
		s.auditAsMeta(c.Request.Context(), c, user, "runs.prune", req.Project, map[string]any{
			"runs": res.Runs, "jobs": res.Jobs, "older_than_seconds": int64(older.Seconds()),
			"status": req.Status, "blobs_deleted": deleted, "blob_errors": errs,
		})
	}
	c.JSON(http.StatusOK, res)
}

func (s *Server) clearRuns(c *gin.Context) {
	user, _ := currentUser(c)
	var req runAdminRequest
	if !decodeOptionalJSON(c, &req) {
		return
	}
	projectID, ok := s.resolveProjectFilter(c, user.OrgID, req.Project)
	if !ok {
		return
	}
	older := olderSecondsOrDefault(req.OlderThanSeconds, 0)
	res, err := s.Store.ClearRuns(c.Request.Context(), store.RunPruneFilter{
		OrgID: user.OrgID, ProjectID: projectID, Statuses: splitStatusList(req.Status),
		OlderThan: older, DryRun: req.DryRun,
	})
	if err != nil {
		s.writeErr(c, err)
		return
	}
	if !req.DryRun {
		s.auditAsMeta(c.Request.Context(), c, user, "runs.clear", req.Project, map[string]any{
			"cleared": res.Cleared, "older_than_seconds": int64(older.Seconds()), "status": req.Status,
		})
	}
	c.JSON(http.StatusOK, res)
}

func (s *Server) deleteRun(c *gin.Context) {
	user, _ := currentUser(c)
	id, ok := s.runIDParam(c, user.OrgID)
	if !ok {
		return
	}
	if _, ok := s.runForOrg(c, id); !ok {
		return
	}
	res, err := s.Store.DeleteRun(c.Request.Context(), user.OrgID, id)
	if err != nil {
		s.writeErr(c, err)
		return
	}
	deleted, errs := s.cleanupBlobObjects(res.BlobRefList, res.BlobPrefixes)
	res.BlobsDeleted = deleted
	s.auditAsMeta(c.Request.Context(), c, user, "run.delete", id.String(), map[string]any{
		"run_id": id, "jobs": res.Jobs, "artifacts": res.Artifacts,
		"blobs_deleted": deleted, "blob_errors": errs,
	})
	c.JSON(http.StatusOK, res)
}

type runCancelBulkRequest struct {
	Project          string `json:"project"`
	PR               int    `json:"pr"`
	Ref              string `json:"ref"`
	Status           string `json:"status"`
	OlderThanSeconds *int64 `json:"older_than_seconds"`
	DryRun           bool   `json:"dry_run"`
}

func (s *Server) cancelRunsBulk(c *gin.Context) {
	user, _ := currentUser(c)
	var req runCancelBulkRequest
	if !decodeOptionalJSON(c, &req) {
		return
	}
	projectID, ok := s.resolveProjectFilter(c, user.OrgID, req.Project)
	if !ok {
		return
	}
	pr := ""
	if req.PR > 0 {
		pr = strconv.Itoa(req.PR)
	}
	older := olderSecondsOrDefault(req.OlderThanSeconds, 0)
	res, err := s.Store.CancelRunsBulk(c.Request.Context(), store.RunCancelBulkFilter{
		OrgID: user.OrgID, ProjectID: projectID, PR: pr, Ref: req.Ref,
		Statuses: splitStatusList(req.Status), OlderThan: older, DryRun: req.DryRun,
	})
	if err != nil {
		s.writeErr(c, err)
		return
	}
	if !req.DryRun {
		s.auditAsMeta(c.Request.Context(), c, user, "runs.cancel_bulk", req.Project, map[string]any{
			"project": req.Project, "pr": req.PR, "ref": req.Ref, "runs": res.Runs,
			"jobs": res.Jobs, "older_than_seconds": int64(older.Seconds()),
		})
	}
	c.JSON(http.StatusOK, res)
}

// Artifact/cache bulk cleanup ----------------------------------------------

type pruneDataRequest struct {
	Project          string `json:"project"`
	OlderThanSeconds *int64 `json:"older_than_seconds"`
	DryRun           bool   `json:"dry_run"`
}

func (s *Server) pruneArtifacts(c *gin.Context) {
	user, _ := currentUser(c)
	var req pruneDataRequest
	if !decodeOptionalJSON(c, &req) {
		return
	}
	projectID, ok := s.resolveProjectFilter(c, user.OrgID, req.Project)
	if !ok {
		return
	}
	older := olderSecondsOrDefault(req.OlderThanSeconds, defaultPruneAgeSeconds)
	res, err := s.Store.PruneArtifacts(c.Request.Context(), user.OrgID, projectID, older, req.DryRun)
	if err != nil {
		s.writeErr(c, err)
		return
	}
	if !req.DryRun {
		deleted, errs := s.cleanupBlobObjects(res.BlobRefList, res.BlobPrefixes)
		res.BlobsDeleted = deleted
		s.auditAsMeta(c.Request.Context(), c, user, "artifacts.prune", req.Project, map[string]any{
			"artifacts": res.Entries, "bytes": res.Bytes, "blobs_deleted": deleted,
			"blob_errors": errs, "older_than_seconds": int64(older.Seconds()),
		})
	}
	c.JSON(http.StatusOK, res)
}

func (s *Server) pruneCache(c *gin.Context) {
	user, _ := currentUser(c)
	var req pruneDataRequest
	if !decodeOptionalJSON(c, &req) {
		return
	}
	projectID, ok := s.resolveProjectFilter(c, user.OrgID, req.Project)
	if !ok {
		return
	}
	older := olderSecondsOrDefault(req.OlderThanSeconds, defaultPruneAgeSeconds)
	res, err := s.Store.PruneCacheEntries(c.Request.Context(), user.OrgID, projectID, older, req.DryRun)
	if err != nil {
		s.writeErr(c, err)
		return
	}
	if !req.DryRun {
		deleted, errs := s.cleanupBlobObjects(res.BlobRefList, res.BlobPrefixes)
		res.BlobsDeleted = deleted
		s.auditAsMeta(c.Request.Context(), c, user, "cache.prune", req.Project, map[string]any{
			"entries": res.Entries, "bytes": res.Bytes, "blobs_deleted": deleted,
			"blob_errors": errs, "older_than_seconds": int64(older.Seconds()),
		})
	}
	c.JSON(http.StatusOK, res)
}

// System diagnostics and maintenance ---------------------------------------

func (s *Server) systemDiagnostics(c *gin.Context) {
	user, _ := currentUser(c)
	diag, err := s.Store.SystemDiagnostics(c.Request.Context(), user.OrgID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	minFree := 0
	if s.Cfg != nil {
		minFree = s.Cfg.BlobMinFreePercent
	}
	blobStore := map[string]any{"backend": "remote"}
	if free, total, ok := s.blobDisk(); ok {
		blobStore = map[string]any{
			"backend":          "filesystem",
			"free_bytes":       free,
			"total_bytes":      total,
			"used_bytes":       total - free,
			"min_free_percent": minFree,
		}
	}
	var retention map[string]any
	if s.Orch != nil {
		retention = s.Orch.MaintenanceStatus()
	}
	resp := gin.H{
		"generated_at":   diag.GeneratedAt,
		"database_bytes": diag.DatabaseBytes,
		"tables":         diag.Tables,
		"org_row_counts": diag.OrgRowCounts,
		"storage":        diag.Storage,
		"blob_store":     blobStore,
		"retention":      retention,
	}
	if ov, oerr := s.Store.Overview(c.Request.Context(), user.OrgID); oerr == nil {
		resp["overview"] = ov
		resp["queue_wait_p95_seconds"] = ov.P95QueueSeconds
	}
	if qsum, qerr := s.Store.QueueSummary(c.Request.Context(), user.OrgID, nil); qerr == nil {
		resp["queue"] = qsum
	}
	c.JSON(http.StatusOK, resp)
}

type maintenanceRequest struct {
	Action           string   `json:"action"`
	Tables           []string `json:"tables"`
	Target           string   `json:"target"`
	Project          string   `json:"project"`
	Status           string   `json:"status"`
	OlderThanSeconds *int64   `json:"older_than_seconds"`
	DryRun           bool     `json:"dry_run"`
}

func (s *Server) systemMaintenance(c *gin.Context) {
	user, _ := currentUser(c)
	var req maintenanceRequest
	if !decodeOptionalJSON(c, &req) {
		return
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	switch action {
	case "vacuum", "analyze":
		stmts, err := s.Store.RunMaintenance(c.Request.Context(), action, req.Tables, req.DryRun)
		if err != nil {
			if len(stmts) == 0 {
				fail(c, http.StatusBadRequest, "invalid_request", err.Error())
				return
			}
			s.internalError(c, err)
			return
		}
		if !req.DryRun {
			s.auditAsMeta(c.Request.Context(), c, user, "system.maintenance", action, map[string]any{
				"action": action, "tables": len(stmts),
			})
		}
		c.JSON(http.StatusOK, gin.H{
			"action": action, "dry_run": req.DryRun, "statements": stmts,
		})
		return
	case "prune":
		s.systemPrune(c, user, req)
		return
	default:
		fail(c, http.StatusBadRequest, "invalid_action", "action must be vacuum, analyze or prune")
	}
}

func (s *Server) systemPrune(c *gin.Context, user store.User, req maintenanceRequest) {
	target := strings.ToLower(strings.TrimSpace(req.Target))
	projectID, ok := s.resolveProjectFilter(c, user.OrgID, req.Project)
	if !ok {
		return
	}
	older := olderSecondsOrDefault(req.OlderThanSeconds, defaultPruneAgeSeconds)
	baseMeta := map[string]any{
		"target": target, "project": req.Project, "older_than_seconds": int64(older.Seconds()),
	}
	var result any
	refs := []string{}
	prefixes := []string{}
	var err error
	switch target {
	case "runs":
		var res store.RunPruneResult
		res, err = s.Store.PruneRuns(c.Request.Context(), store.RunPruneFilter{
			OrgID: user.OrgID, ProjectID: projectID, Statuses: splitStatusList(req.Status),
			OlderThan: older, DryRun: req.DryRun,
		})
		result = res
		if err == nil && !req.DryRun {
			refs, prefixes = res.BlobRefList, res.BlobPrefixes
			baseMeta["runs"], baseMeta["jobs"] = res.Runs, res.Jobs
		}
	case "artifacts":
		var res store.CleanupResult
		res, err = s.Store.PruneArtifacts(c.Request.Context(), user.OrgID, projectID, older, req.DryRun)
		result = res
		if err == nil && !req.DryRun {
			refs = res.BlobRefList
			baseMeta["entries"], baseMeta["bytes"] = res.Entries, res.Bytes
		}
	case "cache":
		var res store.CleanupResult
		res, err = s.Store.PruneCacheEntries(c.Request.Context(), user.OrgID, projectID, older, req.DryRun)
		result = res
		if err == nil && !req.DryRun {
			refs = res.BlobRefList
			baseMeta["entries"], baseMeta["bytes"] = res.Entries, res.Bytes
		}
	case "step_logs":
		var res store.CleanupResult
		res, err = s.Store.PruneStepBlobsOrg(c.Request.Context(), user.OrgID, projectID, older, req.DryRun)
		result = res
		if err == nil && !req.DryRun {
			refs = res.BlobRefList
			baseMeta["entries"], baseMeta["bytes"] = res.Entries, res.Bytes
		}
	case "workflow_versions":
		var res store.PruneCountResult
		res, err = s.Store.PruneWorkflowVersionsOrg(c.Request.Context(), user.OrgID, projectID, older, req.DryRun)
		result = res
		if err == nil {
			baseMeta["deleted"] = res.Deleted
		}
	case "webhook_deliveries":
		var res store.PruneCountResult
		res, err = s.Store.PruneWebhookDeliveriesOrg(c.Request.Context(), user.OrgID, older, req.DryRun)
		result = res
		if err == nil {
			baseMeta["deleted"] = res.Deleted
		}
	case "notify_deliveries":
		var res store.PruneCountResult
		res, err = s.Store.PruneNotifyDeliveriesOrg(c.Request.Context(), user.OrgID, older, req.DryRun)
		result = res
		if err == nil {
			baseMeta["deleted"] = res.Deleted
		}
	case "audit_events":
		var res store.PruneCountResult
		res, err = s.Store.PruneAuditEventsOrg(c.Request.Context(), user.OrgID, older, req.DryRun)
		result = res
		if err == nil {
			baseMeta["deleted"] = res.Deleted
		}
	case "test_results":
		var res store.PruneCountResult
		res, err = s.Store.PruneTestResultsOrg(c.Request.Context(), user.OrgID, projectID, older, req.DryRun)
		result = res
		if err == nil {
			baseMeta["deleted"] = res.Deleted
		}
	default:
		fail(c, http.StatusBadRequest, "invalid_target",
			"target must be runs, artifacts, cache, step_logs, workflow_versions, webhook_deliveries, notify_deliveries, audit_events or test_results")
		return
	}
	if err != nil {
		s.writeErr(c, err)
		return
	}
	deletedBlobs, blobErrs := 0, 0
	if !req.DryRun {
		deletedBlobs, blobErrs = s.cleanupBlobObjects(refs, prefixes)
		baseMeta["blobs_deleted"] = deletedBlobs
		baseMeta["blob_errors"] = blobErrs
		s.auditAsMeta(c.Request.Context(), c, user, "system.maintenance", "prune:"+target, baseMeta)
	}
	c.JSON(http.StatusOK, gin.H{
		"action": "prune", "target": target, "dry_run": req.DryRun,
		"result": result, "blobs_deleted": deletedBlobs, "blob_errors": blobErrs,
	})
}

type systemRekeyRequest struct {
	DryRun bool `json:"dry_run"`
}

func (s *Server) systemRekey(c *gin.Context) {
	user, _ := currentUser(c)
	if s.Cipher == nil {
		fail(c, http.StatusInternalServerError, "cipher_unavailable", "secret cipher is not initialized")
		return
	}
	var req systemRekeyRequest
	if !decodeOptionalJSON(c, &req) {
		return
	}
	res, err := s.Store.RekeyOrg(c.Request.Context(), user.OrgID, s.Cipher, req.DryRun)
	if err != nil {
		s.internalError(c, err)
		return
	}
	if !req.DryRun {
		s.invalidateOrgSettings(user.OrgID)
		s.invalidateMaskers()
		s.ghAppsMu.Lock()
		s.ghApps = make(map[uuid.UUID]*github.App)
		s.ghAppsMu.Unlock()
		s.auditAsMeta(c.Request.Context(), c, user, "system.rekey", "org", map[string]any{
			"secrets_rekeyed":          res.SecretsRekeyed,
			"org_settings_rekeyed":     res.OrgSettingsRekeyed,
			"project_settings_rekeyed": res.ProjectSettingsRekeyed,
			"github_apps_rekeyed":      res.GitHubAppsRekeyed,
			"total_rekeyed":            res.TotalRekeyed,
		})
	}
	c.JSON(http.StatusOK, res)
}
