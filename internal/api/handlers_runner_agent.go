package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/blobs"
	"github.com/dvorinka/kern/internal/expressions"
	"github.com/dvorinka/kern/internal/github"
	"github.com/dvorinka/kern/internal/orchestrator"
	"github.com/dvorinka/kern/internal/secrets"
	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/telemetry"
	"github.com/dvorinka/kern/internal/workflows"
)

type registerRequest struct {
	JoinToken          string          `json:"join_token"`
	Name               string          `json:"name"`
	Hostname           string          `json:"hostname"`
	OS                 string          `json:"os"`
	Arch               string          `json:"arch"`
	CPUs               int             `json:"cpus"`
	MemoryBytes        int64           `json:"memory_bytes"`
	DiskBytes          int64           `json:"disk_bytes"`
	Labels             []string        `json:"labels"`
	Version            string          `json:"version"`
	Ephemeral          bool            `json:"ephemeral"`
	Executor           string          `json:"executor"`
	Concurrency        int             `json:"concurrency"`
	HostGroup          string          `json:"host_group"`
	HostCPUBudget      int             `json:"host_cpu_budget"`
	HostMemBudgetBytes int64           `json:"host_mem_budget_bytes"`
	Capabilities       json.RawMessage `json:"capabilities"`
}

// registerRunner accepts either the shared static join token (dev escape
// hatch) or a one-time enrollment token minted via POST /enroll-tokens.
func (s *Server) registerRunner(c *gin.Context) {
	regKey := "register|" + c.ClientIP()
	if !s.limiter.allow(c.Request.Context(), regKey) {
		fail(c, http.StatusTooManyRequests, "rate_limited", "too many runner registration attempts; try again later")
		return
	}
	var req registerRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", "invalid registration body")
		return
	}
	var orgID uuid.UUID
	var enrollCfg store.RunnerEnrollConfig
	usedStaticJoin := false
	if s.joinTokenValid(req.JoinToken) {
		usedStaticJoin = true
		org, err := s.Store.FirstOrg(c.Request.Context())
		if err != nil {
			s.internalError(c, err)
			return
		}
		orgID = org.ID
	} else {
		var err error
		orgID, enrollCfg, err = s.Store.ConsumeEnrollToken(c.Request.Context(), auth.HashToken(req.JoinToken))
		if err != nil {
			s.limiter.record(c.Request.Context(), regKey)
			fail(c, http.StatusUnauthorized, "invalid_join_token",
				"join token is invalid, expired or already used")
			return
		}
		s.Store.Audit(c.Request.Context(), orgID, nil, "runner.enroll", req.Name)
	}
	if req.Name == "" {
		req.Name = "runner-" + uuid.NewString()[:8]
	}
	switch req.Executor {
	case "", "docker", "host":
	default:
		fail(c, http.StatusBadRequest, "invalid_executor", "executor must be docker or host")
		return
	}
	if usedStaticJoin {
		if existing, err := s.Store.OnlineRunnerByName(c.Request.Context(), orgID, req.Name, 2*time.Minute); err == nil {
			// A rolling self-update replaces the container of a runner that may
			// still look online (for example after a premature rollback
			// timeout). Let the replacement re-register instead of returning
			// 409 and leaving the new container restart-looping.
			if !staticJoinReplacementAllowed(existing) {
				fail(c, http.StatusConflict, "runner_already_online",
					"a runner with this name is currently online; use an enrollment token to replace it")
				return
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			s.internalError(c, err)
			return
		}
	}
	token, hash, err := auth.NewToken(auth.RunnerPrefix)
	if err != nil {
		s.internalError(c, err)
		return
	}
	runner, err := s.Store.RegisterRunner(c.Request.Context(), store.RegisterRunnerParams{
		Concurrency: req.Concurrency,
		OrgID:       orgID, Name: req.Name, Hostname: req.Hostname, OS: req.OS, Arch: req.Arch,
		CPUs: req.CPUs, MemoryBytes: req.MemoryBytes, DiskBytes: req.DiskBytes,
		Labels: req.Labels, Version: req.Version, TokenHash: hash, Ephemeral: req.Ephemeral,
		Executor: req.Executor, HostGroup: req.HostGroup, HostCPUBudget: req.HostCPUBudget,
		HostMemBudgetBytes: req.HostMemBudgetBytes, Capabilities: req.Capabilities,
	})
	if err != nil {
		s.internalError(c, err)
		return
	}
	s.Store.Audit(c.Request.Context(), orgID, nil, "runner.register", runner.Name)
	s.Log.Info("runner registered", zap.String("runner", runner.Name), zap.String("runner_id", runner.ID.String()))
	if ip := clientIP(c); geoForRunner(runner, ip) {
		go s.resolveRunnerGeo(runner.ID, ip)
	}
	// Enrollment-time desired config rides the token: auto_update opt-in and
	// operator env overrides land on the runner row at registration.
	if enrollCfg.AutoUpdate != nil {
		_ = s.Store.SetRunnerAutoUpdate(c.Request.Context(), orgID, runner.ID, *enrollCfg.AutoUpdate)
	}
	if enrollCfg.Env != nil {
		_ = s.Store.SetRunnerEnv(c.Request.Context(), orgID, runner.ID, enrollCfg.Env)
	}
	go s.primeNewRunner(runner)
	c.JSON(http.StatusCreated, gin.H{"runner_id": runner.ID, "name": runner.Name, "token": token})
}

// staticJoinReplacementAllowed permits a static-join runner registration to
// take over an existing online row while that runner is draining or has an
// active rollout state. Normal online runners still reject silent credential
// replacement.
func staticJoinReplacementAllowed(existing store.Runner) bool {
	return existing.Draining || strings.TrimSpace(existing.UpdateState) != ""
}

// primeNewRunner fires each opted-in project's prime workflow pinned at the
// freshly registered runner, so its caches are warm before real jobs land.
// Opt-in per project: prime_workflow + prime_auto=on settings. Best effort —
// failures log and never block registration.
func (s *Server) primeNewRunner(r store.Runner) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	projects, err := s.Store.Projects(ctx, r.OrgID)
	if err != nil {
		s.Log.Warn("prime: could not list projects", zap.String("runner", r.Name), zap.Error(err))
		return
	}
	for _, p := range projects {
		raw, err := s.Store.ProjectSettings(ctx, p.ID)
		if err != nil {
			continue
		}
		wfPath := settingsValue(raw, "prime_workflow", "")
		if settingsValue(raw, "prime_auto", "off") != "on" || wfPath == "" {
			continue
		}
		wf, version, err := s.Store.LatestWorkflowVersion(ctx, p.ID, wfPath)
		if err != nil || !version.Valid || wf.Disabled {
			s.Log.Warn("prime: configured workflow unusable; skipping",
				zap.String("project", p.Slug), zap.String("workflow", wfPath), zap.Error(err))
			continue
		}
		run, err := s.Orch.StartRun(ctx, store.CreateRunParams{
			ProjectID:         p.ID,
			WorkflowID:        wf.ID,
			WorkflowVersionID: version.ID,
			Event:             "prime",
			Ref:               "refs/heads/" + p.DefaultBranch,
			SHA:               version.CommitSHA,
			Actor:             "prime",
			TrustLevel:        "trusted",
			Source: map[string]any{
				"repo_url":       p.RepoURL,
				"repo_full_name": p.RepoFullName,
				"local_path":     p.LocalPath,
				"default_branch": p.DefaultBranch,
				"prime_runner":   r.Name,
			},
			EachRunner:  true,
			RunnerNames: []string{r.Name},
		})
		if err != nil {
			s.Log.Warn("prime: run failed to start",
				zap.String("project", p.Slug), zap.String("runner", r.Name), zap.Error(err))
			continue
		}
		s.Log.Info("prime run fired for new runner",
			zap.String("project", p.Slug), zap.String("runner", r.Name), zap.String("run", run.ID.String()))
		s.Store.Audit(ctx, r.OrgID, nil, "prime.runner", p.Slug+"="+r.Name)
	}
}

// isClientCanceled reports whether both the store error and request context
// indicate the caller disconnected or timed out before the server responded.
func isClientCanceled(c *gin.Context, err error) bool {
	return errors.Is(err, context.Canceled) && c.Request.Context().Err() != nil
}

func (s *Server) runnerHeartbeat(c *gin.Context) {
	runner, _ := currentRunner(c)
	var body struct {
		store.HostMetrics
		ActiveJobs int  `json:"active_jobs"`
		SelfUpdate bool `json:"self_update"`
		// Deregister asks the control plane to delete this runner's row —
		// the ephemeral-runner exit path. Refused while jobs are in flight.
		Deregister bool `json:"deregister"`
	}
	// An empty body is legal (older runners); fields stay nil.
	if err := c.ShouldBindJSON(&body); err != nil && err != io.EOF {
		fail(c, http.StatusBadRequest, "invalid_body", "invalid heartbeat body")
		return
	}
	if err := s.Store.Heartbeat(c.Request.Context(), runner.ID, body.HostMetrics); err != nil {
		if isClientCanceled(c, err) {
			c.Status(499)
			return
		}
		s.internalError(c, err)
		return
	}
	// Toolset drift transitions are fleet events, not telemetry: audit the
	// moment a host gains or loses a declared tool so the drift report has
	// a history instead of a snapshot.
	if body.MissingTools != nil && !slices.Equal(runner.MissingTools, *body.MissingTools) {
		s.Store.AuditMeta(c.Request.Context(), runner.OrgID, nil, "runner.toolset_drift", runner.Name,
			map[string]any{"missing": *body.MissingTools, "was": runner.MissingTools})
	}
	orgSettings, orgSettingsErr := s.cachedOrgSettings(c.Request.Context(), runner.OrgID)
	if body.DiskFreeBytes != nil && orgSettingsErr == nil {
		s.maybeAlertRunnerDisk(c.Request.Context(), runner, *body.DiskFreeBytes, orgSettings)
	}
	if ip := clientIP(c); geoForRunner(runner, ip) {
		go s.resolveRunnerGeo(runner.ID, ip)
	}
	resp := gin.H{"ok": true, "draining": runner.Draining}
	optedIn := body.SelfUpdate || runner.AutoUpdate
	canOffer := orgSettingsErr == nil && optedIn && autoUpdateEnabled(orgSettings)
	active := body.ActiveJobs
	if body.Deregister || canOffer {
		jobs, err := s.Store.RunnerActiveJobs(c.Request.Context(), runner.ID)
		if err != nil {
			c.JSON(http.StatusOK, resp)
			return
		}
		if body.Deregister {
			if len(jobs) == 0 {
				if err := s.Store.DeleteRunner(c.Request.Context(), runner.OrgID, runner.ID); err == nil {
					s.Store.Audit(c.Request.Context(), runner.OrgID, nil, "runner.deregister", runner.Name)
					s.Log.Info("ephemeral runner deregistered", zap.String("runner", runner.Name))
					c.JSON(http.StatusOK, gin.H{"ok": true, "deregistered": true})
					return
				}
			}
			resp["deregistered"] = false
		}
		if len(jobs) > active {
			active = len(jobs)
		}
	}
	if canOffer {
		if image, ver, bins, ok := s.offerRunnerUpdate(c.Request.Context(), runner, optedIn, active, orgSettings); ok {
			resp["update"] = gin.H{"version": ver, "image": image, "binaries": bins}
		}
	}
	// Operator-managed env overrides ride every heartbeat; the agent merges
	// them into each job's base env (app values win over container defaults).
	if len(runner.Env) > 0 {
		resp["env"] = runner.Env
	}
	// The declared host toolset rides heartbeats to host executors only -
	// a docker executor would diff its own container PATH and report
	// phantom drift. toolset_heal mirrors the org's self_heal=auto rung.
	if runner.Executor == "host" && orgSettingsErr == nil {
		if toolset := declaredToolset(orgSettings); len(toolset) > 0 {
			resp["toolset"] = toolset
			resp["toolset_heal"] = settingsValue(orgSettings, "self_heal", "off") == "auto"
		}
	}
	// Pending live-exec requests for jobs leased to this runner ride the
	// same heartbeat - the runner starts a session per entry (#132).
	// Stale exec expiration runs in Orchestrator.Tick instead of every heartbeat.
	if execs, err := s.Store.PendingExecForRunner(c.Request.Context(), runner.ID); err == nil && len(execs) > 0 {
		resp["exec"] = execs
	}
	c.JSON(http.StatusOK, resp)
}

// maybeAlertRunnerDisk emits a runner.disk_pressure audit event when the
// heartbeat free-space sample drops below the org's disk_alert_pct
// threshold, and runner.disk_recovered once free space climbs back above
// it. The runners.disk_alerted latch keeps it one event per episode.
func (s *Server) maybeAlertRunnerDisk(ctx context.Context, r store.Runner, free int64, raw json.RawMessage) {
	pct, _ := strconv.ParseFloat(settingsValue(raw, "disk_alert_pct", "10"), 64)
	if pct <= 0 {
		return
	}
	alert, clear, freePct := diskAlertEval(free, r.DiskBytes, pct, r.DiskAlerted)
	switch {
	case alert:
		if err := s.Store.SetRunnerDiskAlerted(ctx, r.ID, true); err == nil {
			s.Store.AuditMeta(ctx, r.OrgID, nil, "runner.disk_pressure", r.Name, map[string]any{
				"disk_free_bytes": free, "disk_bytes": r.DiskBytes,
				"free_pct": math.Round(freePct*10) / 10, "threshold_pct": pct,
			})
			s.Log.Warn("runner under disk pressure", zap.String("runner", r.Name),
				zap.Int64("disk_free_bytes", free), zap.Float64("threshold_pct", pct))
		}
	case clear:
		if err := s.Store.SetRunnerDiskAlerted(ctx, r.ID, false); err == nil {
			s.Store.AuditMeta(ctx, r.OrgID, nil, "runner.disk_recovered", r.Name, map[string]any{
				"disk_free_bytes": free, "free_pct": math.Round(freePct*10) / 10,
			})
		}
	}
}

// diskAlertEval decides whether a heartbeat sample crosses the alert
// threshold. Clearing needs +5 points of headroom so a runner hovering at
// the line doesn't flap an event every heartbeat.
func diskAlertEval(free, total int64, pct float64, alerted bool) (alert, clear bool, freePct float64) {
	if total <= 0 {
		return false, false, 0
	}
	freePct = float64(free) * 100 / float64(total)
	switch {
	case !alerted && freePct < pct:
		return true, false, freePct
	case alerted && freePct >= pct+5:
		return false, true, freePct
	}
	return false, false, freePct
}

// claimWakeFallback bounds how long a parked claim long-poll sleeps between
// claim attempts when no kern_jobs_ready notification arrives. It also
// covers notifications missed while the listener reconnects.
var claimWakeFallback = 15 * time.Second

// claimWakeJitter spreads a herd of runners woken by one notification.
var claimWakeJitter = 50 * time.Millisecond

// claimJob long-polls for compatible work; it returns 204 when the wait expires.
func (s *Server) claimJob(c *gin.Context) {
	runner, _ := currentRunner(c)
	wait := parseInt(c.DefaultQuery("wait", "25"), 25)
	if wait < 0 {
		wait = 0
	}
	if wait > 30 {
		wait = 30
	}
	lightOnly := strings.EqualFold(strings.TrimSpace(c.Query("class")), "light")
	claimed, timedOut, err := s.longPollClaim(c.Request.Context(), runner.OrgID,
		time.Duration(wait)*time.Second,
		func(ctx context.Context) (*store.ClaimedJob, error) {
			claimStart := time.Now()
			claimed, err := s.Store.ClaimJobWithOptions(ctx, runner.ID, s.Cfg.JobLease, store.ClaimJobOptions{LightOnly: lightOnly})
			if s.metrics != nil {
				s.metrics.observeClaimQuery(time.Since(claimStart))
			}
			return claimed, err
		})
	if err != nil {
		s.internalError(c, err)
		return
	}
	if claimed != nil {
		s.respondWithClaim(c, claimed, runner)
		return
	}
	s.noteQuarantinedClaimExclusion(c.Request.Context(), runner)
	if timedOut {
		c.Status(http.StatusNoContent)
	}
}

// noteQuarantinedClaimExclusion records one throttled audit event when a
// runner under min_runner_version / quarantine_dev_runners is left without
// a claim because compliant peers own the matching work (R5.1).
func (s *Server) noteQuarantinedClaimExclusion(ctx context.Context, runner store.Runner) {
	raw, err := s.cachedOrgSettings(ctx, runner.OrgID)
	if err != nil {
		return
	}
	minVersion := settingsValue(raw, "min_runner_version", "")
	quarantineDev := settingsValue(raw, "quarantine_dev_runners", "off") == "on"
	if minVersion == "" && !quarantineDev {
		return
	}
	if store.RunnerVersionCompliant(runner.Version, minVersion, quarantineDev) {
		return
	}
	now := time.Now()
	s.quarantineAuditMu.Lock()
	if s.quarantineAudit == nil {
		s.quarantineAudit = map[uuid.UUID]time.Time{}
	}
	if until, ok := s.quarantineAudit[runner.ID]; ok && now.Before(until) {
		s.quarantineAuditMu.Unlock()
		return
	}
	if len(s.quarantineAudit) >= 1024 {
		for id, until := range s.quarantineAudit {
			if now.After(until) {
				delete(s.quarantineAudit, id)
			}
		}
		if len(s.quarantineAudit) >= 1024 {
			for id := range s.quarantineAudit {
				delete(s.quarantineAudit, id)
				break
			}
		}
	}
	s.quarantineAudit[runner.ID] = now.Add(time.Hour)
	s.quarantineAuditMu.Unlock()
	s.Store.AuditMeta(ctx, runner.OrgID, nil, "runner.quarantined_excluded", runner.Name, map[string]any{
		"runner_id": runner.ID.String(), "version": runner.Version,
		"min_runner_version": minVersion, "quarantine_dev_runners": quarantineDev,
	})
}

// longPollClaim makes one immediate claim attempt, then parks on the org wake
// channel until notified, the wait deadline, or the fallback timer. Returns
// timedOut=true when the wait expired without claiming; context cancellation
// returns (nil, false, nil).
func (s *Server) longPollClaim(ctx context.Context, orgID uuid.UUID, wait time.Duration,
	attempt func(context.Context) (*store.ClaimedJob, error),
) (*store.ClaimedJob, bool, error) {
	deadline := time.Now().Add(wait)
	var wake <-chan struct{}
	unsubscribe := func() {}
	if s.jobWakeBus != nil {
		wake, unsubscribe = s.jobWakeBus.subscribe(orgID.String())
	}
	defer unsubscribe()
	for {
		claimed, err := attempt(ctx)
		if err != nil {
			return nil, false, err
		}
		if claimed != nil {
			return claimed, false, nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, true, nil
		}
		sleep := claimWakeFallback
		if remaining < sleep {
			sleep = remaining
		}
		timer := time.NewTimer(sleep)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, false, nil
		case <-wake:
			timer.Stop()
			if claimWakeJitter > 0 {
				d := time.Duration(rand.Int64N(int64(claimWakeJitter)))
				if d > 0 {
					jitter := time.NewTimer(d)
					select {
					case <-ctx.Done():
						jitter.Stop()
						return nil, false, nil
					case <-jitter.C:
					}
				}
			}
		case <-timer.C:
		}
	}
}

// jobImageFor picks the image the claiming runner should pull. The default
// job image gets an arch-specific substitute on arm64 runners when one is
// configured; explicit container: and label-mapped images are untouched.
func (s *Server) jobImageFor(runner store.Runner, image string) string {
	if runner.Arch == "arm64" && s.Cfg.Arm64Image != "" && image == s.Cfg.DefaultImage {
		return s.Cfg.Arm64Image
	}
	return image
}

func (s *Server) respondWithClaim(c *gin.Context, claimed *store.ClaimedJob, runner store.Runner) {
	steps := make([]gin.H, 0, len(claimed.Job.Steps))
	for _, st := range claimed.Job.Steps {
		var spec workflows.StepPlan
		if len(st.Spec) > 0 {
			_ = json.Unmarshal(st.Spec, &spec)
		}
		steps = append(steps, gin.H{
			"number": st.Number, "id": spec.ID, "name": st.Name, "status": st.Status,
			"run": spec.Run, "uses": spec.Uses, "shell": spec.Shell,
			"working_directory": spec.WorkingDirectory, "if": spec.If,
			"env": spec.Env, "with": spec.With, "continue_on_error": spec.ContinueOnError,
			"timeout_seconds": spec.TimeoutSeconds,
		})
	}
	secretNames := []string{}
	definedSecrets := map[string]bool{}
	definedVars := map[string]bool{}
	flakyQuarantine := false
	quarantinedTests := []string{}
	project := claimed.Project
	projectOK := project.ID != uuid.Nil
	if !projectOK {
		if p, err := s.Store.ProjectByID(c.Request.Context(), claimed.Run.ProjectID); err == nil {
			project = p
			projectOK = true
		}
	}
	if projectOK {
		if secretRows, err := s.Store.SecretsForProject(c.Request.Context(), project.OrgID, project.ID); err == nil {
			for _, sec := range secretRows {
				secretNames = append(secretNames, sec.Name)
				definedSecrets[sec.Name] = true
			}
		}
		if claimed.Job.Environment != "" {
			if envRows, err := s.Store.SecretsForEnvironment(c.Request.Context(), project.ID, claimed.Job.Environment); err == nil {
				for _, sec := range envRows {
					secretNames = append(secretNames, sec.Name)
					definedSecrets[sec.Name] = true
				}
			}
		}
		if varRows, err := s.Store.VarsForProject(c.Request.Context(), project.ID); err == nil {
			for _, v := range varRows {
				definedVars[v.Name] = true
			}
		}
		if secretsEligibleTrust(claimed.Run.TrustLevel) {
			if raw, serr := s.Store.ProjectSettings(c.Request.Context(), project.ID); serr == nil &&
				settingsValue(raw, "flaky_quarantine", "off") == "on" {
				flakyQuarantine = true
				if names, nerr := s.Store.QuarantinedTestNames(c.Request.Context(), project.OrgID, project.ID); nerr == nil {
					quarantinedTests = names
				} else if s.Log != nil {
					s.Log.Warn("quarantine flakes lookup", zap.Error(nerr))
				}
			}
		}
	}
	// Undefined secrets.*/vars.* references expand to "" silently; record
	// them on the job so step setup and `kern diagnose` can warn (#413).
	// Untrusted runs never receive secrets by design — only vars warn.
	configWarnings := missingConfigRefs(claimed.WorkflowContent, definedSecrets, definedVars,
		secretsEligibleTrust(claimed.Run.TrustLevel))
	if w := oidcClaimWarning(s.OIDCIssuer != nil, claimed.Run.TrustLevel, claimed.Job.Permissions); w != "" {
		configWarnings = append(configWarnings, w)
	}
	if len(configWarnings) > 0 {
		if err := s.Store.SetJobConfigWarnings(c.Request.Context(), claimed.Job.ID, configWarnings); err != nil {
			s.Log.Warn("record config warnings", zap.String("job", claimed.Job.ID.String()), zap.Error(err))
		}
	}
	// needs.* context: the runner resolves needs.<id>.outputs in step bodies and
	// conditions; by then every needed job has reached a terminal state.
	needsCtx := map[string]any{}
	if len(claimed.Job.Needs) > 0 {
		if jobs, err := s.Store.JobsForRunNoSteps(c.Request.Context(), claimed.Job.RunID); err == nil {
			byJobKey := map[string][]store.Job{}
			for _, j := range jobs {
				byJobKey[j.JobKey] = append(byJobKey[j.JobKey], j)
			}
			all := orchestrator.NeedsMap(byJobKey)
			for _, need := range claimed.Job.Needs {
				if v, ok := all[need]; ok {
					needsCtx[need] = v
				}
			}
			// Inside a reusable-workflow subgraph the same entries are visible
			// under the called workflow's local job ids.
			needsCtx = orchestrator.NeedsWithAliases(claimed.Job.Key, needsCtx)
		}
	}
	remediations, _ := s.Store.ApprovedFixes(c.Request.Context(), claimed.Job.ID)
	policy, _ := s.Store.SelfHealPolicy(c.Request.Context(), claimed.Run.ID)
	s.scheduleJobCheck(claimed.Run, claimed.Job, "in_progress")
	s.reportDeployment(c.Request.Context(), claimed.Job.ID)
	// Private repos clone with a short-lived installation token minted at
	// claim time, scoped to the clone target repo with contents:read only.
	// GITHUB_TOKEN is a per-run token scoped to the base repo and narrowed by
	// the workflow's permissions: ceiling. Untrusted runs still get a token —
	// GitHub parity gives fork PRs a read-only GITHUB_TOKEN so API-backed
	// actions (paths-filter, github-script) work — but the ceiling is forced
	// read-only and the workflow's permissions: block is ignored. Repository
	// secrets remain eligible-trust only. Both tokens come from an App
	// installed for the runner's org (env app or org-registered), never a
	// wider credential (#368).
	var cloneToken, githubToken string
	full, _ := claimed.Source["repo_full_name"].(string)
	var ghApp *github.App
	if full != "" {
		ghApp = s.githubAppForOrg(c.Request.Context(), runner.OrgID, full)
	}
	if ghApp != nil {
		// pull_request clones the head repo (the fork for cross-repo PRs);
		// every other event clones the base repo.
		cloneRepo := full
		if claimed.Run.Event == "pull_request" {
			if hr, ok := claimed.Source["head_repo"].(string); ok && hr != "" {
				cloneRepo = hr
			}
		}
		reqCtx := c.Request.Context()
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			if tok, err := ghApp.CloneToken(reqCtx, cloneRepo); err == nil {
				cloneToken = tok
			} else {
				s.Log.Warn("clone token mint failed; public clones unaffected",
					zap.String("repo", cloneRepo), zap.Error(err))
			}
		}()
		go func() {
			defer wg.Done()
			var perms map[string]string
			if secretsEligibleTrust(claimed.Run.TrustLevel) {
				if len(claimed.Job.Permissions) > 0 && string(claimed.Job.Permissions) != "null" {
					_ = json.Unmarshal(claimed.Job.Permissions, &perms)
				}
			} else {
				perms = forkTokenPermissions
			}
			if tok, _, err := ghApp.RunToken(reqCtx, full, perms); err == nil {
				githubToken = tok
			} else {
				s.Log.Warn("github token mint failed; steps run without GITHUB_TOKEN",
					zap.String("repo", full), zap.String("job", claimed.Job.Key), zap.Error(err))
			}
		}()
		wg.Wait()
	}
	cacheToken := s.cacheJobToken(claimed.Job.ID)
	casToken := s.mintCASToken(claimed.Job, claimed.Run, runner.OrgID, time.Duration(claimed.Job.TimeoutSeconds+600)*time.Second)
	var oidcToken string
	if s.OIDCIssuer != nil && oidcEligible(claimed.Run.TrustLevel, claimed.Job.Permissions) {
		oidcToken = s.oidcRequestToken(claimed.Job.ID, claimed.Job.TimeoutSeconds)
	}
	// The claim-time credentials are secrets for masking purposes: any
	// later echo in logs, errors, outputs or summaries must be hidden.
	maskValues := []string{cloneToken, githubToken, cacheToken}
	if casToken != "" {
		maskValues = append(maskValues, casToken)
	}
	if oidcToken != "" {
		maskValues = append(maskValues, oidcToken)
	}
	s.setClaimMasks(claimed.Job.ID, maskValues...)
	// Rebuild both the cached masker and any chunked streams from a previous
	// attempt so the freshly minted claim tokens are masked too.
	s.dropJobMasking(claimed.Job.ID)
	c.JSON(http.StatusOK, gin.H{
		"job": gin.H{
			"id": claimed.Job.ID, "run_id": claimed.Job.RunID, "key": claimed.Job.Key,
			// Job-scoped cache credential: steps receive it as
			// ACTIONS_RUNTIME_TOKEN so @actions/cache works without ever
			// exposing the runner's broad token to job code.
			"cache_token": cacheToken,
			// Job-scoped CAS credential for built-in remote build cache (R12.2).
			"cas_token": casToken,
			// Resource profile for work-conserving container sizing.
			"resource_class": claimed.Job.ResourceClass,
			"est_cpu_milli":  claimed.Job.EstCPUMilli,
			"est_mem_bytes":  claimed.Job.EstMemBytes,
			// Job-scoped OIDC request credential: steps receive it as
			// ACTIONS_ID_TOKEN_REQUEST_TOKEN when id-token: write is granted.
			"oidc_token":  oidcToken,
			"permissions": claimed.Job.Permissions,
			"name":        claimed.Job.Name, "attempt": claimed.Attempt, "image": s.jobImageFor(runner, claimed.Job.Image),
			"mem_boost_factor": claimMemBoostFactor(claimed),
			"env":              claimed.Job.Env, "matrix": claimed.Job.Matrix, "runs_on": claimed.Job.RunsOn,
			"timeout_seconds": claimed.Job.TimeoutSeconds, "continue_on_error": claimed.Job.ContinueOnError,
			"outputs_spec":      claimed.Job.OutputsSpec,
			"inputs":            claimed.Job.Inputs,
			"services":          claimed.Job.Services,
			"needs":             needsCtx,
			"flaky_quarantine":  flakyQuarantine,
			"quarantined_tests": quarantinedTests,
		},
		"run": gin.H{
			"id": claimed.Run.ID, "number": claimed.Run.RunNumber, "event": claimed.Run.Event,
			"ref": claimed.Run.Ref, "sha": claimed.Run.SHA, "actor": claimed.Run.Actor,
			"workflow": claimed.Run.WorkflowName, "project": claimed.Run.ProjectName,
			"project_slug": claimed.Run.ProjectSlug, "trust_level": claimed.Run.TrustLevel,
			"repo_url": claimed.Source["repo_url"], "repo_full_name": claimed.Source["repo_full_name"],
			"clone_token":    cloneToken,
			"github_token":   githubToken,
			"default_branch": claimed.Source["default_branch"], "local_path": claimed.Source["local_path"],
			"bundle_ref": claimed.Source["bundle_ref"], "head_ref": claimed.Source["head_ref"],
			"head_sha": claimed.Source["head_sha"],
			// The full source map feeds the GITHUB_EVENT_PATH payload (PR
			// numbers, before SHAs, base refs) that third-party actions read.
			"source":         claimed.Source,
			"commit_message": claimed.Run.CommitMessage,
		},
		"steps":            steps,
		"secrets":          secretNames,
		"config_warnings":  configWarnings,
		"lease_expires_at": claimed.LeaseExpiresAt,
		"remediations":     remediations,
		"self_heal":        policy,
		"traceparent":      claimed.Traceparent,
	})
}

// configRefRe finds secrets.NAME / vars.NAME references in workflow source.
// Scanning raw YAML can catch a mention inside a comment — acceptable: a
// false positive warns, never blocks.
var configRefRe = regexp.MustCompile(`\b(secrets|vars)\.([A-Za-z_][A-Za-z0-9_]*)`)

// missingConfigRefs returns sorted "secrets.NAME"/"vars.NAME" refs found in
// the workflow that have no matching defined secret/var. checkSecrets=false
// (untrusted runs) skips the secrets half: those runs receive no secrets by
// design, so every secrets.* ref would warn spuriously.
func missingConfigRefs(content string, definedSecrets, definedVars map[string]bool, checkSecrets bool) []string {
	missing := map[string]bool{}
	for _, m := range configRefRe.FindAllStringSubmatch(content, -1) {
		kind, name := m[1], m[2]
		if kind == "secrets" {
			// GITHUB_TOKEN is built in and minted per run; it never needs a
			// stored project secret of the same name.
			if name == "GITHUB_TOKEN" || !checkSecrets || definedSecrets[name] {
				continue
			}
		} else if definedVars[name] {
			continue
		}
		missing[kind+"."+name] = true
	}
	out := make([]string, 0, len(missing))
	for k := range missing {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func (s *Server) renewJobLease(c *gin.Context) {
	start := time.Now()
	job, runner, ok := s.runnerJob(c)
	if !ok {
		return
	}
	alive, err := s.Store.RenewLease(c.Request.Context(), runner.ID, job.ID, s.Cfg.JobLease)
	if err != nil {
		s.internalError(c, err)
		return
	}
	runStatus, _, _ := s.Store.RunStatus(c.Request.Context(), job.RunID)
	if !alive && s.Log != nil {
		s.Log.Debug("lease renewal after job transition",
			zap.String("job", job.ID.String()), zap.String("run_status", runStatus),
			zap.Duration("latency", time.Since(start)))
	}
	c.JSON(http.StatusOK, gin.H{"ok": alive, "cancelled": !alive || runStatus == "cancelled"})
}

func (s *Server) startStep(c *gin.Context) {
	job, _, ok := s.runnerJob(c)
	if !ok {
		return
	}
	n := parseInt(c.Param("n"), 0)
	step, err := s.Store.StartStep(c.Request.Context(), job.ID, n)
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"step": step})
}

// appendLog stores a masked log chunk for a step.
func (s *Server) appendLog(c *gin.Context) {
	job, _, ok := s.runnerJob(c)
	if !ok {
		return
	}
	n := parseInt(c.Param("n"), 0)
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", "log chunk too large or unreadable")
		return
	}
	// Chunked masking: a secret split across two POSTs is held at the
	// boundary and masked once complete (#368).
	data := s.logStreamFor(c, job, n).Write(body)
	key := blobs.LogKey(job.RunID.String(), job.ID.String(), n)
	size, err := s.blobStore(c.Request.Context()).Append(key, data)
	if err != nil {
		s.internalError(c, err)
		return
	}
	if err := s.Store.AppendStepLog(c.Request.Context(), job.ID, n, key, len(data)); err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "size": size})
}

// uploadStepSummary stores a step's GITHUB_STEP_SUMMARY markdown as a blob.
// GitHub caps summaries at 1 MiB per step; the same bound applies here and the
// content is masked like log output.
func (s *Server) uploadStepSummary(c *gin.Context) {
	job, _, ok := s.runnerJob(c)
	if !ok {
		return
	}
	n := parseInt(c.Param("n"), 0)
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", "summary too large or unreadable")
		return
	}
	if len(body) == 0 {
		c.JSON(http.StatusOK, gin.H{"ok": true})
		return
	}
	masker := s.maskerForJob(c, job)
	ref := blobs.SummaryKey(job.ID.String(), n)
	if _, _, err := s.blobStore(c.Request.Context()).Put(ref, bytes.NewReader(masker.MaskBytes(body))); err != nil {
		s.internalError(c, err)
		return
	}
	if err := s.Store.SetStepSummary(c.Request.Context(), job.ID, n, ref); err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (s *Server) setClaimMasks(jobID uuid.UUID, values ...string) {
	cleaned := make([]string, 0, len(values))
	for _, v := range values {
		if v != "" {
			cleaned = append(cleaned, v)
		}
	}
	s.claimMaskMu.Lock()
	s.claimMasks.Store(jobID, cleaned)
	s.claimMaskMu.Unlock()
}

// addClaimMasks appends runtime-minted credentials (for example each issued
// OIDC JWT) to the job's mask set and updates any cached masker in place.
func (s *Server) addClaimMasks(jobID uuid.UUID, values ...string) {
	keep := make([]string, 0, len(values))
	for _, v := range values {
		if v != "" {
			keep = append(keep, v)
		}
	}
	if len(keep) == 0 {
		return
	}
	s.claimMaskMu.Lock()
	var existing []string
	if v, ok := s.claimMasks.Load(jobID); ok {
		existing, _ = v.([]string)
	}
	merged := make([]string, 0, len(existing)+len(keep))
	merged = append(merged, existing...)
	merged = append(merged, keep...)
	s.claimMasks.Store(jobID, merged)
	s.claimMaskMu.Unlock()
	if v, ok := s.maskers.Load(jobID); ok {
		if e, ok := v.(maskerCacheEntry); ok {
			for _, val := range keep {
				e.m.Add(val)
			}
		}
	}
}

// maskerForJob collects every secret value that could appear in this job's
// logs — project/org secrets plus the job's environment-scoped secrets.
// Failed lookups return a best-effort masker without caching it so a transient
// database error cannot suppress masking for the whole TTL.
func (s *Server) maskerForJob(c *gin.Context, job store.Job) *secrets.Masker {
	if v, ok := s.maskers.Load(job.ID); ok {
		if e := v.(maskerCacheEntry); time.Now().Before(e.exp) {
			return e.m
		}
		s.maskers.Delete(job.ID)
	}
	m, complete := s.buildJobMasker(c, job)
	if complete {
		s.maskers.Store(job.ID, maskerCacheEntry{m: m, exp: time.Now().Add(5 * time.Minute)})
	}
	return m
}

func (s *Server) buildJobMasker(c *gin.Context, job store.Job) (*secrets.Masker, bool) {
	run, err := s.Store.Run(c.Request.Context(), job.RunID)
	if err != nil {
		return secrets.NewMasker(nil), false
	}
	project, err := s.Store.ProjectByID(c.Request.Context(), run.ProjectID)
	if err != nil {
		return secrets.NewMasker(nil), false
	}
	rows, err := s.Store.SecretsForProject(c.Request.Context(), project.OrgID, project.ID)
	if err != nil {
		return secrets.NewMasker(nil), false
	}
	if job.Environment != "" {
		envRows, err := s.Store.SecretsForEnvironment(c.Request.Context(), project.ID, job.Environment)
		if err != nil {
			return secrets.NewMasker(nil), false
		}
		rows = append(rows, envRows...)
	}
	values := make([]string, 0, len(rows))
	for _, sec := range rows {
		if plain, err := s.Cipher.DecryptAAD(sec.Ciphertext, sec.Nonce, secretAAD(sec)); err == nil {
			values = append(values, plain)
		}
	}
	// Claim-time credentials mask like secrets so they cannot leak through
	// logs, errors, outputs or summaries (#368).
	if v, ok := s.claimMasks.Load(job.ID); ok {
		values = append(values, v.([]string)...)
	}
	return secrets.NewMasker(values), true
}

// dropJobMasking evicts a job's cached masker and chunked log streams so the
// next write rebuilds them from current secrets and claim credentials.
func (s *Server) dropJobMasking(jobID uuid.UUID) {
	s.maskers.Delete(jobID)
	prefix := jobID.String() + "/"
	s.logMasks.Range(func(k, _ any) bool {
		if key, ok := k.(string); ok && strings.HasPrefix(key, prefix) {
			s.logMasks.Delete(key)
		}
		return true
	})
}

// invalidateMaskers refreshes every active job masker after a secret write or
// delete. Existing chunked streams are dropped so new secrets are masked from
// the next log chunk on; a held-back partial suffix (bounded by max secret
// length) is discarded rather than emitted unmasked.
func (s *Server) invalidateMaskers() {
	s.maskers.Range(func(k, _ any) bool {
		s.maskers.Delete(k)
		return true
	})
	s.logMasks.Range(func(k, _ any) bool {
		s.logMasks.Delete(k)
		return true
	})
}

// logStreamFor returns the chunked masking stream for a job step, creating
// it on first use. The stream holds back suffixes that could be a secret
// split across log POSTs.
func (s *Server) logStreamFor(c *gin.Context, job store.Job, n int) *secrets.Stream {
	key := job.ID.String() + "/" + strconv.Itoa(n)
	if v, ok := s.logMasks.Load(key); ok {
		return v.(*secrets.Stream)
	}
	st := s.maskerForJob(c, job).NewStream()
	actual, _ := s.logMasks.LoadOrStore(key, st)
	return actual.(*secrets.Stream)
}

// flushLogStream releases any masked tail a step's stream is holding and
// appends it to the step log, then drops the stream.
func (s *Server) flushLogStream(ctx context.Context, job store.Job, n int) {
	key := job.ID.String() + "/" + strconv.Itoa(n)
	v, ok := s.logMasks.LoadAndDelete(key)
	if !ok {
		return
	}
	s.emitLogTail(ctx, job, n, v.(*secrets.Stream))
}

// flushJobLogStreams flushes every step stream a job left open.
func (s *Server) flushJobLogStreams(ctx context.Context, job store.Job) {
	prefix := job.ID.String() + "/"
	s.logMasks.Range(func(k, v any) bool {
		key, _ := k.(string)
		if !strings.HasPrefix(key, prefix) {
			return true
		}
		s.logMasks.Delete(key)
		if n, err := strconv.Atoi(strings.TrimPrefix(key, prefix)); err == nil {
			s.emitLogTail(ctx, job, n, v.(*secrets.Stream))
			s.compactStepLog(ctx, job, n)
		}
		return true
	})
}

func (s *Server) emitLogTail(ctx context.Context, job store.Job, n int, st *secrets.Stream) {
	tail := st.Flush()
	if len(tail) == 0 {
		return
	}
	logKey := blobs.LogKey(job.RunID.String(), job.ID.String(), n)
	if _, err := s.blobStore(ctx).Append(logKey, tail); err != nil {
		return
	}
	_ = s.Store.AppendStepLog(ctx, job.ID, n, logKey, len(tail))
}

// logCompactSem bounds background step-log zstd compression so bursts of
// finishing steps do not saturate CPU or disk I/O.
var logCompactSem = make(chan struct{}, 4)

// compactStepLog merges any S3 part objects for a finished step log and
// asynchronously zstd-compresses finished filesystem logs with a bounded pool.
func (s *Server) compactStepLog(ctx context.Context, job store.Job, n int) {
	logKey := blobs.LogKey(job.RunID.String(), job.ID.String(), n)
	if err := blobs.Compact(ctx, s.Blobs, logKey); err != nil && s.Log != nil {
		s.Log.Warn("compact step log", zap.String("key", logKey), zap.Error(err))
	}
	if s.Blobs == nil {
		return
	}
	select {
	case logCompactSem <- struct{}{}:
		go func() {
			defer func() { <-logCompactSem }()
			cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if _, err := blobs.CompactLog(cctx, s.Blobs, logKey); err != nil && s.Log != nil {
				s.Log.Warn("zstd compact step log", zap.String("key", logKey), zap.Error(err))
			}
		}()
	default:
		// Best effort: drop under heavy burst rather than blocking finishStep.
	}
}

type finishStepRequest struct {
	Conclusion  string          `json:"conclusion"`
	ExitCode    *int            `json:"exit_code"`
	Diagnosis   json.RawMessage `json:"diagnosis"`
	Annotations json.RawMessage `json:"annotations"`
}

func (s *Server) finishStep(c *gin.Context) {
	job, _, ok := s.runnerJob(c)
	if !ok {
		return
	}
	n := parseInt(c.Param("n"), 0)
	var req finishStepRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", "invalid finish body")
		return
	}
	switch req.Conclusion {
	case "success", "failure", "skipped", "cancelled":
	default:
		fail(c, http.StatusBadRequest, "invalid_conclusion", "conclusion must be success, failure, skipped or cancelled")
		return
	}
	// The diagnosis carries raw log tails (detail, agent_prompt) that bypass
	// the ingest-time masker — mask every string before it is persisted.
	diag := maskDiagnosis(req.Diagnosis, s.maskerForJob(c, job))
	// Annotations are job-authored text too — same masking pass as diagnosis.
	// Anything that is not a JSON array is dropped rather than poisoning the
	// jsonb column.
	anns := maskDiagnosis(req.Annotations, s.maskerForJob(c, job))
	var annList []any
	if json.Unmarshal(anns, &annList) != nil {
		annList = nil
	}
	if annList == nil {
		anns = json.RawMessage("[]")
	}
	if err := s.Store.FinishStep(c.Request.Context(), job.ID, n, req.Conclusion, req.ExitCode, diag, anns); err != nil {
		s.internalError(c, err)
		return
	}
	// The step's log stream is done — release any masked tail it held, then
	// compact any S3 log parts into the final base object.
	s.flushLogStream(c.Request.Context(), job, n)
	s.compactStepLog(c.Request.Context(), job, n)
	// Refresh the per-job check so the GitHub UI narrates the step that
	// just finished and the one now running (#331).
	run, rerr := s.Store.Run(c.Request.Context(), job.RunID)
	if rerr == nil {
		job.Steps = nil // force a fresh step read inside the narrative
		s.scheduleJobCheck(run, job, "in_progress")
	}
	// Audit auto-remediations the runner reports applying.
	var d struct {
		Remediation *struct {
			Applied bool `json:"applied"`
		} `json:"remediation"`
	}
	if json.Unmarshal(diag, &d) == nil && d.Remediation != nil && d.Remediation.Applied && rerr == nil {
		if p, err := s.Store.ProjectByID(c.Request.Context(), run.ProjectID); err == nil {
			s.Store.Audit(c.Request.Context(), p.OrgID, nil, "remediation.apply",
				fmt.Sprintf("job %s step %d", job.ID, n))
		}
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

type finishJobRequest struct {
	Conclusion string            `json:"conclusion"`
	Outputs    map[string]string `json:"outputs"`
	Error      string            `json:"error"`
	// Metrics is the runner's docker-stats peak sample; invalid JSON is
	// dropped rather than failing the finish.
	Metrics json.RawMessage `json:"metrics"`
}

func (s *Server) finishJob(c *gin.Context) {
	start := time.Now()
	job, runner, ok := s.runnerJob(c)
	if !ok {
		return
	}
	var req finishJobRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", "invalid finish body")
		return
	}
	switch req.Conclusion {
	case "success", "failure", "cancelled", "skipped":
	default:
		fail(c, http.StatusBadRequest, "invalid_conclusion", "invalid conclusion")
		return
	}
	// Job errors and outputs surface in the dashboard, downstream
	// expressions and status payloads; mask like logs — outputs feed
	// needs.<job>.outputs of dependent jobs (#368).
	defer s.maskers.Delete(job.ID)
	finishMasker := s.maskerForJob(c, job)
	req.Error = finishMasker.Mask(req.Error)
	for k, v := range req.Outputs {
		req.Outputs[k] = finishMasker.Mask(v)
	}
	// Failed-step kinds feed both the transient-requeue check and the
	// job's rolled-up classification — fetch once.
	var kinds []string
	if req.Conclusion == "failure" {
		kinds, _ = s.Store.JobFailureKinds(c.Request.Context(), job.ID)
	}
	if req.Conclusion == "failure" && s.maybeRequeueTransient(c, job, runner, req.Error, kinds) {
		// A transient requeue is the same logical job, not a terminal state.
		// Its preview rows stay usable for the next attempt; the dying runner's
		// tunnel connections close with its executor cleanup.
		s.reportDeployment(c.Request.Context(), job.ID)
		c.JSON(http.StatusOK, gin.H{"ok": true, "requeued": true})
		return
	}
	if len(req.Metrics) > 0 && !json.Valid(req.Metrics) {
		req.Metrics = nil
	}
	classification := ""
	if req.Conclusion == "failure" {
		classification = classifyJobFailure(kinds, req.Error)
	}
	updated, err := s.Store.FinishJob(c.Request.Context(), runner.ID, job.ID, req.Conclusion, req.Error, req.Outputs, req.Metrics, classification)
	if err != nil {
		s.internalError(c, err)
		return
	}
	if !updated {
		if s.Log != nil {
			s.Log.Debug("finish job lease lost",
				zap.String("job", job.ID.String()), zap.String("runner", runner.Name),
				zap.Duration("latency", time.Since(start)))
		}
		fail(c, http.StatusConflict, "lease_lost", "job is no longer leased to this runner")
		return
	}
	// Job finished: release held log tails and drop the claim credentials —
	// they must not mask (or linger for) a later attempt's streams.
	s.flushJobLogStreams(c.Request.Context(), job)
	s.claimMasks.Delete(job.ID)
	// FinishJob has already committed the job's terminal state; detach from the
	// HTTP request context and run GitHub check-run upserts + run advancement
	// asynchronously so slow GitHub calls never stall /finish or trip runner timeouts.
	postCtx, postCancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 60*time.Second)
	s.reportDeployment(postCtx, job.ID)
	if req.Conclusion == "success" && job.Environment != "" {
		s.scheduleDeploymentHealthCheck(postCtx, job.ID)
	}
	job.Conclusion = req.Conclusion
	if s.metrics != nil {
		s.metrics.observeJobFinish(req.Conclusion, classification)
	}
	// Export per-phase durations to Prometheus (R4.5). Phases ride inside
	// the metrics JSON the runner submitted; additive keys, absent on old
	// runners or host executors that recorded none.
	observeJobPhases(req.Metrics)
	// A finished job's container is going away; no exec session or preview may outlive it.
	_ = s.Store.FailExecsForJob(postCtx, job.ID, "job finished")
	endedPreviews, _ := s.Store.EndPreviewsForJob(postCtx, job.ID)
	for _, id := range endedPreviews {
		s.previews.close(id)
	}
	go func(job store.Job) {
		defer postCancel()
		s.advanceRunAfterJobFinish(postCtx, job)
	}(job)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// advanceRunAfterJobFinish advances the DAG before posting the GitHub check:
// the check path can block on GitHub DNS/API for the whole postCtx budget, and
// downstream jobs must not wait on an outbound status update.
func (s *Server) advanceRunAfterJobFinish(ctx context.Context, job store.Job) {
	if s.Orch != nil {
		if err := s.Orch.AdvanceRun(ctx, job.RunID); err != nil && s.Log != nil {
			s.Log.Error("advance after job finish", zap.Error(err))
		}
	}
	if run, rerr := s.Store.Run(ctx, job.RunID); rerr == nil {
		s.postJobCheck(ctx, run, job, "completed")
	}
}

// observeJobPhases parses the phases object from a finishJob metrics payload
// and exports each non-zero phase to the Prometheus histogram (R4.5). Invalid
// or absent phases are silently ignored — metrics are additive and must never
// fail the finish request.
func observeJobPhases(metrics json.RawMessage) {
	if len(metrics) == 0 {
		return
	}
	var doc struct {
		Phases map[string]int64 `json:"phases"`
	}
	if err := json.Unmarshal(metrics, &doc); err != nil {
		return
	}
	for phase, ms := range doc.Phases {
		if ms <= 0 {
			continue
		}
		telemetry.ObserveJobPhase(phase, float64(ms)/1000)
	}
}

// transientRetryKinds are diagnosis classes that flake on infrastructure
// rather than code — a registry 429, a reset connection, a cgroup OOM, an
// ENOSPC on the runner host. disk_full/disk_quota retry too: the requeue
// lands on a different runner (claim anti-affinity) or on the same host
// after its GC pass. script_failure-class results are deterministic;
// retrying them only doubles the bill. local_connection_refused (the step's
// own app server never listened on loopback) stays out: it is an app bug.
var transientRetryKinds = map[string]bool{
	"network": true, "oom": true, "daemon_gone": true,
	"disk_full": true, "disk_quota": true,
	// build_killed is getployz/build@v1's internal 60s execution kill —
	// cold-runner flake, not a script error; the requeue usually passes.
	"build_killed": true,
	// Windows AV/search-indexer archive locks are the same class of flake.
	"windows_file_lock": true,
	// Service containers crashing/OOM-killed during startup are transient
	// infra failures (bounded by max_transient_retries).
	"service_oom": true, "service_crashed": true,
}

// claimMemBoostFactor is the memory multiplier sent to the runner in a claim
// payload. Fork/pull_request runs never receive a boost even if a stale row
// carries one.
func claimMemBoostFactor(claimed *store.ClaimedJob) float64 {
	if claimed == nil || !secretsEligibleTrust(claimed.Run.TrustLevel) {
		return 1
	}
	return store.ClampMemBoostFactor(claimed.Job.MemBoostFactor)
}

// retryMemBoostFactor decides the memory multiplier recorded for an automatic
// oom retry: a one-step 1.5x bump capped at 2x and at the runner's reported
// memory_bytes ceiling when the job's requested memory is known. Untrusted
// runs and fork/pull_request tiers are refused.
func retryMemBoostFactor(job store.Job, runner store.Runner, trust string) float64 {
	if !secretsEligibleTrust(trust) {
		return 1
	}
	ceiling := float64(store.MaxMemBoostFactor)
	if base := jobRequestedMemoryBytes(job); base > 0 && runner.MemoryBytes > 0 {
		if runnerCap := float64(runner.MemoryBytes) / float64(base); runnerCap < ceiling {
			ceiling = runnerCap
		}
	}
	if ceiling < 1 {
		ceiling = 1
	}
	requested := job.MemBoostFactor
	if requested < store.OOMRetryMemBoostFactor {
		requested = store.OOMRetryMemBoostFactor
	}
	factor := store.ClampMemBoostFactor(requested)
	if factor > ceiling {
		factor = ceiling
	}
	if factor < 1 {
		factor = 1
	}
	return factor
}

// jobRequestedMemoryBytes parses the job's KERN_JOB_MEMORY override, if any.
func jobRequestedMemoryBytes(job store.Job) int64 {
	env, err := job.EnvMap()
	if err != nil {
		return 0
	}
	s := strings.TrimSpace(strings.ToLower(env["KERN_JOB_MEMORY"]))
	i := 0
	for i < len(s) && (s[i] == '.' || (s[i] >= '0' && s[i] <= '9')) {
		i++
	}
	n, err := strconv.ParseFloat(s[:i], 64)
	if err != nil {
		return 0
	}
	var mult float64
	switch strings.TrimSpace(s[i:]) {
	case "", "b":
		mult = 1
	case "k", "kb", "kib":
		mult = 1 << 10
	case "m", "mb", "mib":
		mult = 1 << 20
	case "g", "gb", "gib":
		mult = 1 << 30
	case "t", "tb", "tib":
		mult = 1 << 40
	default:
		return 0
	}
	return int64(n * mult)
}

// maybeRequeueTransient puts a failed job back on the queue when every
// failed step carries a transient diagnosis and the project's
// max_transient_retries budget is not spent. Prepare-phase failures record
// no step diagnosis (#209), so the runner-reported job error is scanned
// with the same transient signatures as a fallback, plus the classifyJobError
// vocabulary — "disk full"/"disk_quota" prepare errors never matched the
// network signatures but are exactly the retryable infra deaths. kinds is
// the caller's JobFailureKinds result (nil = fetch skipped, treated as no
// step kinds).
func (s *Server) maybeRequeueTransient(c *gin.Context, job store.Job, runner store.Runner, jobErr string, kinds []string) bool {
	limit, err := s.Store.TransientRetryLimit(c.Request.Context(), job.RunID)
	if err != nil || limit <= 0 || job.Attempt >= 1+limit {
		return false
	}
	disk := false
	oomRetry := false
	if len(kinds) == 0 {
		class := classifyJobError(jobErr)
		if transientRetryKinds[class] {
			disk = class == "disk_full" || class == "disk_quota"
			oomRetry = class == "oom"
		} else if !looksTransientError(jobErr) {
			return false
		}
	} else {
		for _, k := range kinds {
			if !transientRetryKinds[k] {
				return false
			}
			disk = disk || k == "disk_full" || k == "disk_quota"
			oomRetry = oomRetry || k == "oom"
		}
	}
	reason := "transient failure (" + strings.Join(kinds, ",") + "): auto-requeued"
	if len(kinds) == 0 {
		reason = "transient failure: auto-requeued"
	}
	memBoost := 1.0
	if oomRetry {
		if run, rerr := s.Store.Run(c.Request.Context(), job.RunID); rerr == nil {
			memBoost = retryMemBoostFactor(job, runner, run.TrustLevel)
		}
	}
	var ok bool
	if memBoost > 1 {
		ok, err = s.Store.RequeueJobWithMemBoost(c.Request.Context(), runner.ID, job.ID, reason, memBoost)
	} else {
		ok, err = s.Store.RequeueJob(c.Request.Context(), runner.ID, job.ID, reason)
	}
	if err != nil {
		s.Log.Warn("transient requeue failed", zap.String("job", job.ID.String()), zap.Error(err))
		return false
	}
	if ok {
		// Disk deaths flag the host: warn + audit so a fat runner surfaces
		// in fleet health instead of silently absorbing the next job too.
		log := s.Log.Info
		if disk {
			log = s.Log.Warn
			s.Store.AuditMeta(c.Request.Context(), runner.OrgID, nil, "runner.disk_requeue", runner.Name,
				map[string]any{"job_id": job.ID.String(), "kinds": kinds, "attempt": job.Attempt})
		}
		fields := []zap.Field{
			zap.String("job", job.ID.String()), zap.Strings("kinds", kinds),
			zap.String("runner", runner.Name), zap.Int("attempt", job.Attempt),
		}
		if memBoost > 1 {
			fields = append(fields, zap.Float64("mem_boost_factor", memBoost))
		}
		log("job requeued after transient failure", fields...)
		_ = s.Store.FailExecsForJob(c.Request.Context(), job.ID, "job requeued")
	}
	return ok
}

// classifyJobFailure rolls a failed job's diagnosis kinds up to a single
// class: the first failed step's kind when a step diagnosis exists, or a
// class derived from the job error for prepare-phase failures that never
// reached a step (#209).
func classifyJobFailure(kinds []string, jobErr string) string {
	if len(kinds) > 0 {
		return kinds[0]
	}
	return classifyJobError(jobErr)
}

// classifyJobError maps the runner-reported job error onto the diagnosis
// vocabulary for failures that produced no step diagnosis. Order matters:
// ENOSPC before the transient signatures, since looksTransientError lists
// "no space left on device" under network.
func classifyJobError(msg string) string {
	m := strings.ToLower(msg)
	switch {
	case strings.Contains(m, "no space left on device"), strings.Contains(m, "disk full"),
		strings.Contains(m, "disk_quota"):
		return "disk_full"
	case strings.Contains(m, "service_oom"), strings.Contains(m, "oomkilled=true"):
		return "service_oom"
	case strings.Contains(m, "service_crashed"), strings.Contains(m, "service exited during startup"):
		return "service_crashed"
	case strings.Contains(m, "out of memory"), strings.Contains(m, "oomkilled"),
		strings.Contains(m, "signal: killed"):
		return "oom"
	case strings.Contains(m, "docker daemon"), strings.Contains(m, "error during connect"),
		strings.Contains(m, "docker.sock: connect:"):
		return "daemon_gone"
	case strings.Contains(m, "port is already allocated"), strings.Contains(m, "address already in use"),
		strings.Contains(m, "driver failed programming external connectivity"),
		strings.Contains(m, "failed to set up container networking"):
		return "infra"
	case looksTransientError(msg):
		return "network"
	case strings.Contains(m, "timed out"), strings.Contains(m, "timeout"):
		return "timeout"
	case strings.Contains(m, "panic"):
		return "infra"
	default:
		return "prepare"
	}
}

// looksTransientError matches the transient network signatures a
// prepare-phase failure leaves in the job error instead of a step
// diagnosis — image-pull timeouts, registry 429s, disk pressure.
func looksTransientError(msg string) bool {
	m := strings.ToLower(msg)
	for _, sig := range []string{
		"i/o timeout", "tls handshake timeout", "connection reset",
		"too many requests", "status code 429", "status code 502",
		"status code 503", "status code 504", "temporary failure",
		"network is unreachable", "econnreset", "no space left on device",
		"docker daemon", "error during connect",
		// Prepare-phase container/service failures: port squatting by a
		// leaked kern-svc container, dead job netns, OOM-killed shim.
		"port is already allocated", "address already in use",
		"driver failed programming external connectivity",
		"failed to set up container networking", "signal: killed", "oomkilled",
		// Git transport deaths during checkout/clone — smart-http RPC
		// resets, DNS blips, peer disconnects. Auth failures say
		// "Authentication failed"/"403", never these.
		"rpc failed", "could not resolve host", "remote end hung up",
	} {
		if strings.Contains(m, sig) {
			return true
		}
	}
	return false
}

func (s *Server) cancelCheck(c *gin.Context) {
	job, _, ok := s.runnerJob(c)
	if !ok {
		return
	}
	runStatus, conclusion, err := s.Store.RunStatus(c.Request.Context(), job.RunID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	cancelled := job.Status == "cancelled" || runStatus == "cancelled" ||
		(runStatus == "completed" && conclusion == "cancelled")
	previews, err := s.Store.ActivePreviewsForJob(c.Request.Context(), job.ID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	type previewOffer struct {
		ID   uuid.UUID `json:"id"`
		Port int       `json:"port"`
	}
	offers := make([]previewOffer, len(previews))
	for i, pv := range previews {
		offers[i] = previewOffer{ID: pv.ID, Port: pv.Port}
	}
	c.JSON(http.StatusOK, gin.H{"cancelled": cancelled, "previews": offers})
}

// forkTokenPermissions is the forced GITHUB_TOKEN ceiling for untrusted
// (fork/pull_request) runs. Read-only scopes let API-backed actions work
// without letting untrusted code write to the repository. Keys use the
// GitHub REST spelling — RunToken also accepts Actions hyphenated names.
var forkTokenPermissions = map[string]string{
	"contents":      "read",
	"pull_requests": "read",
	"issues":        "read",
}

// secretsEligibleTrust reports whether a run trust level may receive
// repository secrets and a workflow-ceilinged GITHUB_TOKEN. fork and
// pull_request runs are untrusted code: no secrets, and only the forced
// read-only forkTokenPermissions ceiling on their token.
func secretsEligibleTrust(level string) bool {
	return level != "fork" && level != "pull_request"
}

// jobSecrets delivers decrypted secret values only to trusted runs.
func (s *Server) jobSecrets(c *gin.Context) {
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
	// Vars are configuration, not credentials: they ride along even for
	// untrusted runs, matching GitHub's vars context semantics.
	varRows, err := s.Store.VarsForProject(c.Request.Context(), project.ID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	vars := make(map[string]string, len(varRows))
	for _, v := range varRows {
		vars[v.Name] = v.Value
	}
	if !secretsEligibleTrust(run.TrustLevel) {
		c.JSON(http.StatusOK, gin.H{"secrets": map[string]string{}, "vars": vars, "blocked": true,
			"reason": "untrusted pull request runs never receive repository secrets"})
		return
	}
	rows, err := s.Store.SecretsForProject(c.Request.Context(), project.OrgID, project.ID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	out := map[string]string{}
	decryptInto := func(rows []store.Secret) {
		for _, sec := range rows {
			plain, err := s.Cipher.DecryptAAD(sec.Ciphertext, sec.Nonce, secretAAD(sec))
			if err != nil {
				s.Log.Error("decrypt secret", zap.String("secret", sec.Name), zap.Error(err))
				continue
			}
			out[sec.Name] = plain
		}
	}
	decryptInto(rows)
	// Environment secrets outrank project and org values for jobs that name
	// the environment.
	if job.Environment != "" {
		if envRows, err := s.Store.SecretsForEnvironment(c.Request.Context(), project.ID, job.Environment); err == nil {
			decryptInto(envRows)
		}
	}
	// Reusable-workflow callers can narrow what the called jobs see via
	// jobs.<id>.secrets: a map resolves each called name against the caller's
	// secrets/vars context here, server-side, so raw caller values never
	// leave the control plane under the wrong name. nil = full set,
	// empty = none.
	if sm, err := s.Store.JobSecretsMap(c.Request.Context(), job.ID); err != nil {
		s.Log.Warn("job secrets map", zap.String("job", job.ID.String()), zap.Error(err))
	} else if sm != nil {
		sctx := map[string]any{
			"secrets": stringAnyMap(out), "vars": stringAnyMap(vars),
		}
		filtered := make(map[string]string, len(sm))
		for name, expr := range sm {
			v := expr
			if r, rerr := expressions.Interpolate(expr, sctx); rerr == nil {
				v = r
			}
			filtered[name] = v
		}
		out = filtered
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"secrets": out, "vars": vars, "blocked": false})
}

// stringAnyMap widens map[string]string for the expressions context.
func stringAnyMap(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// maskDiagnosis masks every string inside a step diagnosis JSON blob before
// it is stored. Returns the input unchanged when it is not a JSON object.
func maskDiagnosis(raw json.RawMessage, m *secrets.Masker) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return raw
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return raw
	}
	masked, err := json.Marshal(maskJSONStrings(v, m))
	if err != nil {
		return raw
	}
	return masked
}

// maskJSONStrings walks a decoded JSON value and masks each string it holds.
func maskJSONStrings(v any, m *secrets.Masker) any {
	switch t := v.(type) {
	case string:
		return m.Mask(t)
	case []any:
		for i, e := range t {
			t[i] = maskJSONStrings(e, m)
		}
		return t
	case map[string]any:
		for k, e := range t {
			t[k] = maskJSONStrings(e, m)
		}
		return t
	default:
		return v
	}
}

// runnerJob loads the job and verifies it is leased to the authenticated runner.
func (s *Server) runnerJob(c *gin.Context) (store.Job, store.Runner, bool) {
	runner, ok := currentRunner(c)
	if !ok {
		fail(c, http.StatusUnauthorized, "unauthenticated", "runner authentication required")
		return store.Job{}, store.Runner{}, false
	}
	id, err := uuid.Parse(c.Param("jobID"))
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_id", "job id must be a uuid")
		return store.Job{}, store.Runner{}, false
	}
	job, found, err := s.Store.JobForRunner(c.Request.Context(), id, runner.ID, runner.OrgID)
	if err != nil {
		s.internalError(c, err)
		return store.Job{}, store.Runner{}, false
	}
	if !found {
		fail(c, http.StatusNotFound, "not_found", "job is not leased to this runner")
		return store.Job{}, store.Runner{}, false
	}
	return job, runner, true
}
