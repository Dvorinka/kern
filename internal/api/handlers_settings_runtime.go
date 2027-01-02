package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/dvorinka/kern/internal/settings"
	"github.com/dvorinka/kern/internal/store"
)

func (s *Server) settingsResolver() *settings.Resolver {
	return settings.NewResolver(os.LookupEnv, 0)
}

func (s *Server) loadRuntimeOverrides(ctx context.Context) (overrides map[string]settings.Override, desiredPlain map[string]string, err error) {
	rows, err := s.Store.ListInstanceSettings(ctx)
	if err != nil {
		return nil, nil, err
	}
	overrides = make(map[string]settings.Override, len(rows))
	desiredPlain = make(map[string]string, len(rows))
	for _, row := range rows {
		ts := row.UpdatedAt
		ov := settings.Override{
			Revision:  row.Revision,
			Source:    row.Source,
			UpdatedAt: &ts,
		}
		if row.IsSecret {
			ov.SecretSet = len(row.Ciphertext) > 0
			if s.Cipher != nil && ov.SecretSet {
				if plain, derr := s.Cipher.DecryptAAD(row.Ciphertext, row.Nonce, "instance_setting|"+row.Key); derr == nil {
					ov.Value = plain
					desiredPlain[row.Key] = plain
				}
			}
		} else {
			ov.Value = row.Value
			desiredPlain[row.Key] = row.Value
		}
		overrides[row.Key] = ov
	}
	return overrides, desiredPlain, nil
}

func (s *Server) resolveRuntimeView(ctx context.Context) (items []settings.ResolvedSetting, envSync settings.EnvSyncResult, err error) {
	overrides, desiredPlain, err := s.loadRuntimeOverrides(ctx)
	if err != nil {
		return nil, settings.EnvSyncResult{}, err
	}
	envPath := ""
	if s.Cfg != nil {
		envPath = s.Cfg.EnvFile
	}
	var envFileMap map[string]string
	if strings.TrimSpace(envPath) != "" {
		envFileMap, err = settings.ReadEnvFile(envPath)
		if err != nil {
			envSync = settings.EnvSyncResult{Status: "error", Path: envPath, Error: err.Error()}
		} else {
			drifted, _ := settings.DetectDrift(envPath, desiredPlain)
			envSync = settings.EnvSyncResult{Status: "synced", Path: envPath, Drifted: drifted}
		}
	} else {
		envSync = settings.EnvSyncResult{Status: "unconfigured"}
	}
	items = s.settingsResolver().Resolve(overrides, envFileMap, false)
	return items, envSync, nil
}

func (s *Server) applyHotToOrchestrator() {
	if s.Orch == nil || s.Cfg == nil {
		return
	}
	s.Orch.MaxAttempts = s.Cfg.MaxJobAttempts
	s.Orch.CacheMaxAge = s.Cfg.CacheMaxAge
	s.Orch.CacheProjectMaxBytes = s.Cfg.CacheProjectMaxBytes
	s.Orch.BlobMinFreePercent = s.Cfg.BlobMinFreePercent
	s.Orch.SourceRetention = s.Cfg.SourceRetention
	s.Orch.LogRetention = s.Cfg.LogRetention
	s.Orch.WebhookRetention = s.Cfg.WebhookRetention
	s.Orch.WebhookIgnoredRetention = s.Cfg.WebhookIgnoredRetention
	s.Orch.WebhookProcessedPayloadTTL = s.Cfg.WebhookProcessedPayloadTTL
	s.Orch.AuditRetention = s.Cfg.AuditRetention
	s.Orch.NotifyRetention = s.Cfg.NotifyRetention
	s.Orch.WorkflowVersionRetention = s.Cfg.WorkflowVersionRetention
	s.Orch.TestResultsRetention = s.Cfg.TestResultsRetention
	s.Orch.StepSpecRetention = s.Cfg.StepSpecRetention
	s.Orch.OrgMaxRunsPerHour = s.Cfg.OrgMaxRunsPerHour
}

func (s *Server) getSettingsSchema(c *gin.Context) {
	items, _, err := s.resolveRuntimeView(c.Request.Context())
	if err != nil {
		// Still serve schema metadata cleanly when DB lookup is unavailable in unit tests.
		items = s.settingsResolver().Resolve(nil, nil, false)
	}
	c.JSON(http.StatusOK, gin.H{
		"groups":   settings.Groups(),
		"settings": items,
	})
}

func (s *Server) getRuntimeSettings(c *gin.Context) {
	items, envSync, err := s.resolveRuntimeView(c.Request.Context())
	if err != nil {
		s.internalError(c, err)
		return
	}
	envPath := ""
	if s.Cfg != nil {
		envPath = s.Cfg.EnvFile
	}
	c.JSON(http.StatusOK, gin.H{
		"groups":              settings.Groups(),
		"settings":            items,
		"env_sync":            envSync,
		"env_file_configured": strings.TrimSpace(envPath) != "",
	})
}

type patchRuntimeSettingsRequest struct {
	Values            map[string]string `json:"values"`
	ExpectedRevisions map[string]int64  `json:"expected_revisions"`
	DryRun            bool              `json:"dry_run"`
}

func (s *Server) patchRuntimeSettings(c *gin.Context) {
	user, _ := currentUser(c)
	var req patchRuntimeSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil || len(req.Values) == 0 {
		fail(c, http.StatusBadRequest, "invalid_body", "values object with at least one setting key is required")
		return
	}
	keys := make([]string, 0, len(req.Values))
	for k := range req.Values {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var restartRequired []string
	var changes []gin.H
	for _, k := range keys {
		spec, ok := settings.Lookup(k)
		if !ok {
			fail(c, http.StatusBadRequest, "unknown_setting", "unknown runtime setting: "+k)
			return
		}
		if spec.BootstrapOnly {
			fail(c, http.StatusBadRequest, "bootstrap_only", k+" is bootstrap-only and must be changed via environment")
			return
		}
		if err := settings.ValidateValue(spec, req.Values[k]); err != nil {
			fail(c, http.StatusBadRequest, "invalid_value", k+": "+err.Error())
			return
		}
		if !spec.HotReload {
			restartRequired = append(restartRequired, k)
		}
		displayVal := req.Values[k]
		if spec.Secret {
			displayVal = "[redacted]"
		}
		changes = append(changes, gin.H{
			"key":              k,
			"env_var":          spec.EnvVar,
			"value":            displayVal,
			"secret":           spec.Secret,
			"restart_required": !spec.HotReload,
		})
	}
	if req.DryRun {
		c.JSON(http.StatusOK, gin.H{
			"dry_run":          true,
			"changes":          changes,
			"restart_required": restartRequired,
		})
		return
	}

	applied := make(map[string]string, len(keys))
	for _, k := range keys {
		spec, _ := settings.Lookup(k)
		val := req.Values[k]
		var expPtr *int64
		if rev, ok := req.ExpectedRevisions[k]; ok {
			r := rev
			expPtr = &r
		}
		var ct, nonce []byte
		if spec.Secret {
			if s.Cipher == nil {
				fail(c, http.StatusInternalServerError, "cipher_unavailable", "secret cipher is not initialized")
				return
			}
			var err error
			ct, nonce, err = s.Cipher.EncryptAAD(val, "instance_setting|"+k)
			if err != nil {
				s.internalError(c, err)
				return
			}
		}
		if _, err := s.Store.UpsertInstanceSetting(c.Request.Context(), k, val, ct, nonce, spec.Secret, "api", &user.ID, expPtr); err != nil {
			if errors.Is(err, store.ErrConflict) {
				fail(c, http.StatusConflict, "revision_conflict", "setting "+k+" changed concurrently; reload and retry")
				return
			}
			s.internalError(c, err)
			return
		}
		if spec.HotReload {
			applied[k] = val
		}
		auditVal := val
		if spec.Secret {
			auditVal = "[redacted]"
		}
		s.auditAsMeta(c.Request.Context(), c, user, "settings."+k, k, map[string]any{
			"env_var": spec.EnvVar, "value": auditVal, "secret": spec.Secret, "restart_required": !spec.HotReload,
		})
	}

	if len(applied) > 0 && s.Cfg != nil {
		if err := settings.ApplyToConfig(s.Cfg, applied); err == nil {
			s.applyHotToOrchestrator()
		}
	}

	_, desiredPlain, err := s.loadRuntimeOverrides(c.Request.Context())
	if err != nil {
		s.internalError(c, err)
		return
	}
	envPath := ""
	if s.Cfg != nil {
		envPath = s.Cfg.EnvFile
	}
	envSync := settings.SyncEnvFile(envPath, desiredPlain, nil)
	items, _, err := s.resolveRuntimeView(c.Request.Context())
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"settings":         items,
		"changes":          changes,
		"restart_required": restartRequired,
		"env_sync":         envSync,
	})
}

func (s *Server) deleteRuntimeSetting(c *gin.Context) {
	user, _ := currentUser(c)
	key := strings.TrimSpace(c.Param("key"))
	spec, ok := settings.Lookup(key)
	if !ok {
		fail(c, http.StatusBadRequest, "unknown_setting", "unknown runtime setting: "+key)
		return
	}
	if spec.BootstrapOnly {
		fail(c, http.StatusBadRequest, "bootstrap_only", key+" is bootstrap-only and cannot be unset")
		return
	}
	if err := s.Store.DeleteInstanceSetting(c.Request.Context(), key); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			fail(c, http.StatusNotFound, "not_found", "runtime override not found")
			return
		}
		s.internalError(c, err)
		return
	}
	s.auditAsMeta(c.Request.Context(), c, user, "settings."+key, key, map[string]any{
		"action": "unset", "env_var": spec.EnvVar, "secret": spec.Secret,
	})
	_, desiredPlain, err := s.loadRuntimeOverrides(c.Request.Context())
	if err != nil {
		s.internalError(c, err)
		return
	}
	envPath := ""
	if s.Cfg != nil {
		envPath = s.Cfg.EnvFile
	}
	envSync := settings.SyncEnvFile(envPath, desiredPlain, []string{key})
	var restartRequired []string
	if !spec.HotReload {
		restartRequired = []string{key}
	}
	c.JSON(http.StatusOK, gin.H{
		"unset":            key,
		"restart_required": restartRequired,
		"env_sync":         envSync,
	})
}

func (s *Server) syncRuntimeSettings(c *gin.Context) {
	user, _ := currentUser(c)
	_, desiredPlain, err := s.loadRuntimeOverrides(c.Request.Context())
	if err != nil {
		s.internalError(c, err)
		return
	}
	envPath := ""
	if s.Cfg != nil {
		envPath = s.Cfg.EnvFile
	}
	envSync := settings.SyncEnvFile(envPath, desiredPlain, nil)
	s.auditAsMeta(c.Request.Context(), c, user, "settings.sync", "env_file", map[string]any{
		"status": envSync.Status, "updated": len(envSync.Updated), "removed": len(envSync.Removed),
	})
	c.JSON(http.StatusOK, gin.H{"env_sync": envSync})
}
