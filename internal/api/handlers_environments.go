package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/github"
	"github.com/dvorinka/kern/internal/store"
)

// projectFromParam resolves :project (slug) inside the caller's org.
func (s *Server) projectFromParam(c *gin.Context) (store.Project, bool) {
	user, _ := currentUser(c)
	p, err := s.Store.Project(c.Request.Context(), user.OrgID, c.Param("project"))
	if err != nil {
		s.internalError(c, err)
		return store.Project{}, false
	}
	return p, true
}

func (s *Server) listEnvironments(c *gin.Context) {
	p, ok := s.projectFromParam(c)
	if !ok {
		return
	}
	envs, err := s.Store.ListEnvironments(c.Request.Context(), p.ID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"environments": envs})
}

type environmentRequest struct {
	Protected         bool     `json:"protected"`
	RequiredApprovals int      `json:"required_approvals"`
	ReviewerEmails    []string `json:"reviewer_emails"`
	WaitMinutes       int      `json:"wait_minutes"`
	BranchPolicy      string   `json:"branch_policy"`
	BranchPatterns    []string `json:"branch_patterns"`
}

func (s *Server) putEnvironment(c *gin.Context) {
	user, _ := currentUser(c)
	p, ok := s.projectFromParam(c)
	if !ok {
		return
	}
	name := strings.TrimSpace(c.Param("name"))
	if name == "" || strings.ContainsAny(name, " =") {
		fail(c, http.StatusBadRequest, "invalid_name", "environment name must not contain spaces or '='")
		return
	}
	var req environmentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", "expected an environment protection rule")
		return
	}
	in, emails, msg := normalizeEnvironment(req)
	if msg != "" {
		fail(c, http.StatusBadRequest, "invalid_body", msg)
		return
	}
	ids, err := s.Store.OrgUserIDsByEmail(c.Request.Context(), user.OrgID, emails)
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", err.Error())
		return
	}
	in.Reviewers = ids
	env, err := s.Store.PutEnvironment(c.Request.Context(), p.ID, name, in)
	if err != nil {
		s.internalError(c, err)
		return
	}
	s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "environment.write", p.Slug+"/"+name)
	c.JSON(http.StatusOK, gin.H{"environment": env})
}

func normalizeEnvironment(req environmentRequest) (store.EnvironmentInput, []string, string) {
	if req.RequiredApprovals < 0 || req.RequiredApprovals > 6 {
		return store.EnvironmentInput{}, nil, "required_approvals must be between 0 and 6"
	}
	if req.WaitMinutes < 0 || req.WaitMinutes > 43200 {
		return store.EnvironmentInput{}, nil, "wait_minutes must be between 0 and 43200"
	}
	policy := req.BranchPolicy
	if policy == "" {
		policy = "all"
	}
	if policy != "all" && policy != "selected" {
		return store.EnvironmentInput{}, nil, "branch_policy must be all or selected"
	}
	patterns := make([]string, 0, len(req.BranchPatterns))
	seen := map[string]bool{}
	for _, raw := range req.BranchPatterns {
		p := strings.TrimSpace(raw)
		if p == "" || seen[p] {
			continue
		}
		if strings.ContainsAny(p, " \t") || len(p) > 200 {
			return store.EnvironmentInput{}, nil, "branch pattern " + p + " is invalid"
		}
		if _, err := path.Match(p, "x"); err != nil {
			return store.EnvironmentInput{}, nil, "branch pattern " + p + " is invalid"
		}
		seen[p] = true
		patterns = append(patterns, p)
	}
	if len(patterns) > 20 {
		return store.EnvironmentInput{}, nil, "at most 20 branch patterns"
	}
	emails := make([]string, 0, len(req.ReviewerEmails))
	seenEmail := map[string]bool{}
	for _, raw := range req.ReviewerEmails {
		e := strings.ToLower(strings.TrimSpace(raw))
		if e == "" || seenEmail[e] {
			continue
		}
		seenEmail[e] = true
		emails = append(emails, e)
	}
	if len(emails) > 20 {
		return store.EnvironmentInput{}, nil, "at most 20 reviewers"
	}
	if len(emails) > 0 && req.RequiredApprovals > len(emails) {
		return store.EnvironmentInput{}, nil, "required_approvals cannot exceed the reviewer list"
	}
	if len(emails) > 0 && req.RequiredApprovals < 1 {
		return store.EnvironmentInput{}, nil, "named reviewers need at least 1 approval"
	}
	if policy == "selected" && len(patterns) == 0 {
		return store.EnvironmentInput{}, nil, "selected branches need at least one pattern"
	}
	if req.Protected && req.RequiredApprovals < 1 && req.WaitMinutes < 1 && policy != "selected" {
		return store.EnvironmentInput{}, nil, "a protected environment needs approvals, a wait, or selected branches"
	}
	return store.EnvironmentInput{
		Protected:         req.Protected,
		RequiredApprovals: req.RequiredApprovals,
		WaitMinutes:       req.WaitMinutes,
		BranchPolicy:      policy,
		BranchPatterns:    patterns,
	}, emails, ""
}

func (s *Server) deleteEnvironment(c *gin.Context) {
	user, _ := currentUser(c)
	p, ok := s.projectFromParam(c)
	if !ok {
		return
	}
	if err := s.Store.DeleteEnvironment(c.Request.Context(), p.ID, c.Param("name")); err != nil {
		s.internalError(c, err)
		return
	}
	s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "environment.delete", p.Slug+"/"+c.Param("name"))
	c.Status(http.StatusNoContent)
}

func (s *Server) listDeployments(c *gin.Context) {
	user, _ := currentUser(c)
	var projectID *uuid.UUID
	if scope := c.Query("project"); scope != "" {
		p, err := s.Store.Project(c.Request.Context(), user.OrgID, scope)
		if err != nil {
			s.internalError(c, err)
			return
		}
		projectID = &p.ID
	}
	limit := parseInt(c.Query("limit"), 50)
	deps, err := s.Store.ListDeployments(c.Request.Context(), user.OrgID, projectID, limit)
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"deployments": deps})
}

// approveDeployment records the caller's approval. The job is released once
// the approval count is met and the wait, if any, has elapsed. An empty
// reviewer list means any org member; owners and admins bypass a named list.
func (s *Server) approveDeployment(c *gin.Context) {
	user, _ := currentUser(c)
	jobID, ok := s.jobIDParam(c)
	if !ok {
		return
	}
	dep, released, err := s.Store.ApproveDeployment(c.Request.Context(), user.OrgID, jobID, user.ID, user.Email, user.Role)
	if err != nil {
		if errors.Is(err, store.ErrNotReviewer) {
			fail(c, http.StatusForbidden, "not_reviewer", err.Error())
			return
		}
		if strings.Contains(err.Error(), "no pending deployment") || strings.Contains(err.Error(), "already approved") {
			fail(c, http.StatusConflict, "no_pending_approval", err.Error())
			return
		}
		s.internalError(c, err)
		return
	}
	s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "deployment.approve",
		dep.EnvironmentName+" job "+jobID.String())
	s.reportDeployment(c.Request.Context(), jobID)
	c.JSON(http.StatusOK, gin.H{"deployment": dep, "released": released})
}

// rejectDeployment refuses a pending deployment; the job is cancelled.
func (s *Server) rejectDeployment(c *gin.Context) {
	user, _ := currentUser(c)
	jobID, ok := s.jobIDParam(c)
	if !ok {
		return
	}
	dep, err := s.Store.RejectDeployment(c.Request.Context(), user.OrgID, jobID, user.ID, user.Role)
	if err != nil {
		if errors.Is(err, store.ErrNotReviewer) {
			fail(c, http.StatusForbidden, "not_reviewer", err.Error())
			return
		}
		if strings.Contains(err.Error(), "no pending deployment") {
			fail(c, http.StatusConflict, "no_pending_approval", err.Error())
			return
		}
		s.internalError(c, err)
		return
	}
	s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "deployment.reject",
		dep.EnvironmentName+" job "+jobID.String())
	s.reportDeployment(c.Request.Context(), jobID)
	c.JSON(http.StatusOK, gin.H{"deployment": dep})
}

type promoteRequest struct {
	FromEnv              string `json:"from_env"`
	SHA                  string `json:"sha"`
	RunID                string `json:"run_id"`
	HealthURL            string `json:"health_url"`
	HealthTimeoutSeconds int    `json:"health_timeout_seconds"`
	HealthExpectedStatus int    `json:"health_expected_status"`
}

type rollbackRequest struct {
	HealthURL            string `json:"health_url"`
	HealthTimeoutSeconds int    `json:"health_timeout_seconds"`
	HealthExpectedStatus int    `json:"health_expected_status"`
}

// workflowPlanHasEnvironment reports whether a stored compiled plan contains
// a job deploying to envName.
func workflowPlanHasEnvironment(parsed json.RawMessage, envName string) bool {
	if len(parsed) == 0 || envName == "" {
		return false
	}
	var plan struct {
		Jobs []struct {
			Environment string `json:"environment"`
		} `json:"jobs"`
	}
	if json.Unmarshal(parsed, &plan) != nil {
		return false
	}
	for _, j := range plan.Jobs {
		if j.Environment == envName {
			return true
		}
	}
	return false
}

// deploymentWorkflowForEnv picks the trusted workflow version to dispatch for
// envName. It prefers the source run's version when that plan actually targets
// the environment, then falls back to the newest trusted workflow version in
// the project that declares an envName job.
func (s *Server) deploymentWorkflowForEnv(ctx context.Context, projectID uuid.UUID, envName string, preferredRunID *uuid.UUID) (store.Workflow, store.WorkflowVersion, error) {
	if preferredRunID != nil && *preferredRunID != uuid.Nil {
		if run, err := s.Store.Run(ctx, *preferredRunID); err == nil && run.ProjectID == projectID {
			wf, werr := s.Store.WorkflowByID(ctx, run.WorkflowID)
			ver, verr := s.Store.WorkflowVersion(ctx, run.WorkflowVersionID)
			if werr == nil && verr == nil && wf.ProjectID == projectID && !wf.Disabled &&
				ver.Valid && ver.Trusted && workflowPlanHasEnvironment(ver.Parsed, envName) {
				return wf, ver, nil
			}
		}
	}
	return s.Store.WorkflowVersionForEnvironment(ctx, projectID, envName)
}

// promoteDeployment dispatches a run into the target environment from the
// latest successful (or explicitly run/sha-selected) deployment in from_env.
// The target environment's branch policy is enforced before dispatch and its
// approval/wait rules still gate the job in the orchestrator.
func (s *Server) promoteDeployment(c *gin.Context) {
	user, _ := currentUser(c)
	p, ok := s.projectFromParam(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	targetName := strings.TrimSpace(c.Param("name"))
	if targetName == "" || strings.ContainsAny(targetName, " =") {
		fail(c, http.StatusBadRequest, "invalid_name", "environment name must not contain spaces or '='")
		return
	}
	var req promoteRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", "expected from_env and optional sha or run_id")
		return
	}
	fromName := strings.TrimSpace(req.FromEnv)
	if fromName == "" {
		fail(c, http.StatusBadRequest, "invalid_from_env", "from_env is required")
		return
	}
	if fromName == targetName {
		fail(c, http.StatusBadRequest, "same_environment", "from_env and target environment must differ")
		return
	}
	targetEnv, err := s.Store.Environment(ctx, p.ID, targetName)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			fail(c, http.StatusNotFound, "not_found", "target environment not found")
			return
		}
		s.internalError(c, err)
		return
	}
	fromEnv, err := s.Store.Environment(ctx, p.ID, fromName)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			fail(c, http.StatusNotFound, "not_found", "source environment not found")
			return
		}
		s.internalError(c, err)
		return
	}
	if req.HealthURL == "" && (req.HealthTimeoutSeconds != 0 || req.HealthExpectedStatus != 0) {
		fail(c, http.StatusBadRequest, "invalid_health_url", "health_url is required when health check options are set")
		return
	}
	healthURL, healthTimeout, healthExpected, herr := normalizeDeploymentHealth(
		req.HealthURL, req.HealthTimeoutSeconds, req.HealthExpectedStatus, s.Cfg != nil && s.Cfg.DeployAllowPrivate)
	if herr != nil {
		fail(c, http.StatusBadRequest, "invalid_health_url", herr.Error())
		return
	}

	sha := strings.TrimSpace(req.SHA)
	var dep store.Deployment
	var sourceRunID *uuid.UUID
	if raw := strings.TrimSpace(req.RunID); raw != "" {
		runID, perr := uuid.Parse(raw)
		if perr != nil {
			fail(c, http.StatusBadRequest, "invalid_id", "run_id must be a uuid")
			return
		}
		run, rerr := s.Store.Run(ctx, runID)
		if rerr != nil || run.OrgID != user.OrgID || run.ProjectID != p.ID {
			fail(c, http.StatusNotFound, "not_found", "run not found in this project")
			return
		}
		dep, err = s.Store.DeploymentForRunEnv(ctx, user.OrgID, runID, fromEnv.ID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				fail(c, http.StatusNotFound, "not_found", "run has no deployment in "+fromName)
				return
			}
			s.internalError(c, err)
			return
		}
		if dep.Status != "success" {
			fail(c, http.StatusConflict, "source_not_green", "source deployment is not successful")
			return
		}
		if sha != "" && dep.SHA != sha {
			fail(c, http.StatusConflict, "source_sha_mismatch", "source deployment sha does not match the requested sha")
			return
		}
		sourceRunID = &runID
	} else {
		dep, err = s.Store.LatestGreenDeploymentInEnvironment(ctx, user.OrgID, fromEnv.ID, sha)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				fail(c, http.StatusConflict, "no_green_deployment", "no successful deployment in "+fromName)
				return
			}
			s.internalError(c, err)
			return
		}
		id := dep.RunID
		sourceRunID = &id
	}
	ref := dep.Ref
	if ref == "" {
		ref = "refs/heads/" + p.DefaultBranch
	}
	if targetEnv.Protected && !store.BranchAllowed(targetEnv.BranchPolicy, targetEnv.BranchPatterns, ref) {
		fail(c, http.StatusUnprocessableEntity, "branch_not_allowed",
			fmt.Sprintf("branch %s is not allowed to deploy to %s", store.RefBranch(ref), targetEnv.Name))
		return
	}
	wf, ver, err := s.deploymentWorkflowForEnv(ctx, p.ID, targetEnv.Name, sourceRunID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			fail(c, http.StatusUnprocessableEntity, "no_workflow",
				"no trusted workflow deploys to environment "+targetEnv.Name)
			return
		}
		s.internalError(c, err)
		return
	}
	source := map[string]any{
		"repo_url":                     p.RepoURL,
		"repo_full_name":               p.RepoFullName,
		"local_path":                   p.LocalPath,
		"default_branch":               p.DefaultBranch,
		"deployment_target_env":        targetEnv.Name,
		"promoted_from_env":            fromEnv.Name,
		"promote_source_deployment_id": dep.ID.String(),
	}
	if healthURL != "" {
		source["health_url"] = healthURL
		source["health_timeout_seconds"] = healthTimeout
		source["health_expected_status"] = healthExpected
	}
	run, err := s.Orch.StartRun(ctx, store.CreateRunParams{
		ProjectID:         p.ID,
		WorkflowID:        wf.ID,
		WorkflowVersionID: ver.ID,
		Event:             "workflow_dispatch",
		Ref:               ref,
		SHA:               firstNonEmpty(dep.SHA, ver.CommitSHA),
		Actor:             user.Email,
		TrustLevel:        "trusted",
		Source:            source,
		DispatchTokenID:   dispatchTokenID(c),
	})
	if err != nil {
		s.writeErr(c, err)
		return
	}
	s.Store.AuditMeta(ctx, user.OrgID, &user.ID, "deployment.promote", p.Slug+"/"+targetEnv.Name, map[string]any{
		"project":              p.Slug,
		"from_env":             fromEnv.Name,
		"environment":          targetEnv.Name,
		"source_deployment_id": dep.ID.String(),
		"sha":                  dep.SHA,
		"ref":                  ref,
		"run_id":               run.ID.String(),
	})
	c.JSON(http.StatusCreated, gin.H{"run": run, "source_deployment": dep})
}

// rollbackDeployment dispatches a new run into the deployment's environment
// pinned to the last successful deployment before it. A successful current
// deployment is retired to rolled_back once the replacement run is created.
func (s *Server) rollbackDeployment(c *gin.Context) {
	user, _ := currentUser(c)
	ctx := c.Request.Context()
	id, perr := uuid.Parse(c.Param("id"))
	if perr != nil {
		fail(c, http.StatusBadRequest, "invalid_id", "deployment id must be a uuid")
		return
	}
	dep, err := s.Store.DeploymentInOrg(ctx, user.OrgID, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			fail(c, http.StatusNotFound, "not_found", "deployment not found")
			return
		}
		s.internalError(c, err)
		return
	}
	var req rollbackRequest
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		fail(c, http.StatusBadRequest, "invalid_body", "invalid rollback body")
		return
	}
	if req.HealthURL == "" && (req.HealthTimeoutSeconds != 0 || req.HealthExpectedStatus != 0) {
		fail(c, http.StatusBadRequest, "invalid_health_url", "health_url is required when health check options are set")
		return
	}
	healthURL, healthTimeout, healthExpected, herr := normalizeDeploymentHealth(
		req.HealthURL, req.HealthTimeoutSeconds, req.HealthExpectedStatus, s.Cfg != nil && s.Cfg.DeployAllowPrivate)
	if herr != nil {
		fail(c, http.StatusBadRequest, "invalid_health_url", herr.Error())
		return
	}
	p, err := s.Store.ProjectByID(ctx, dep.ProjectID)
	if err != nil || p.OrgID != user.OrgID {
		fail(c, http.StatusNotFound, "not_found", "deployment not found")
		return
	}
	env, err := s.Store.Environment(ctx, p.ID, dep.EnvironmentName)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			fail(c, http.StatusNotFound, "not_found", "environment not found")
			return
		}
		s.internalError(c, err)
		return
	}
	target, err := s.Store.LastGreenDeploymentBefore(ctx, user.OrgID, dep.EnvironmentID, dep.ID, dep.CreatedAt)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			fail(c, http.StatusConflict, "no_green_deployment", "no successful deployment to roll back to")
			return
		}
		s.internalError(c, err)
		return
	}
	ref := target.Ref
	if ref == "" {
		ref = "refs/heads/" + p.DefaultBranch
	}
	if env.Protected && !store.BranchAllowed(env.BranchPolicy, env.BranchPatterns, ref) {
		fail(c, http.StatusUnprocessableEntity, "branch_not_allowed",
			fmt.Sprintf("branch %s is not allowed to deploy to %s", store.RefBranch(ref), env.Name))
		return
	}
	wf, ver, err := s.deploymentWorkflowForEnv(ctx, p.ID, env.Name, &target.RunID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			fail(c, http.StatusUnprocessableEntity, "no_workflow",
				"no trusted workflow deploys to environment "+env.Name)
			return
		}
		s.internalError(c, err)
		return
	}
	source := map[string]any{
		"repo_url":                      p.RepoURL,
		"repo_full_name":                p.RepoFullName,
		"local_path":                    p.LocalPath,
		"default_branch":                p.DefaultBranch,
		"deployment_target_env":         env.Name,
		"rollback_of":                   dep.ID.String(),
		"rollback_target_deployment_id": target.ID.String(),
	}
	if healthURL != "" {
		source["health_url"] = healthURL
		source["health_timeout_seconds"] = healthTimeout
		source["health_expected_status"] = healthExpected
	}
	run, err := s.Orch.StartRun(ctx, store.CreateRunParams{
		ProjectID:         p.ID,
		WorkflowID:        wf.ID,
		WorkflowVersionID: ver.ID,
		Event:             "workflow_dispatch",
		Ref:               ref,
		SHA:               firstNonEmpty(target.SHA, ver.CommitSHA),
		Actor:             user.Email,
		TrustLevel:        "trusted",
		Source:            source,
		DispatchTokenID:   dispatchTokenID(c),
	})
	if err != nil {
		s.writeErr(c, err)
		return
	}
	if dep.Status == "success" {
		if merr := s.Store.MarkDeploymentRolledBack(ctx, user.OrgID, dep.ID); merr != nil && s.Log != nil {
			s.Log.Warn("mark deployment rolled back", zap.String("deployment", dep.ID.String()), zap.Error(merr))
		}
	}
	s.Store.AuditMeta(ctx, user.OrgID, &user.ID, "deployment.rollback", p.Slug+"/"+env.Name, map[string]any{
		"project":              p.Slug,
		"environment":          env.Name,
		"deployment_id":        dep.ID.String(),
		"target_deployment_id": target.ID.String(),
		"target_sha":           target.SHA,
		"ref":                  ref,
		"run_id":               run.ID.String(),
	})
	c.JSON(http.StatusCreated, gin.H{
		"run":               run,
		"target_deployment": target,
		"rolled_back":       dep.ID,
	})
}

// wireDeployments hooks the orchestrator's async worker pool to the GitHub
// Deployments sync so scheduler ticks and runner requests never block on API
// calls.
func (s *Server) wireDeployments() {
	if s.Orch != nil {
		s.Orch.PostDeployment = s.syncDeploymentToGitHub
	}
}

// reportDeployment schedules an async GitHub deployment sync for jobID.
func (s *Server) reportDeployment(ctx context.Context, jobID uuid.UUID) {
	if s.Orch != nil {
		s.Orch.ReportDeployment(ctx, jobID)
	}
}

// reportRunDeployments resyncs every deployment job belonging to runID.
func (s *Server) reportRunDeployments(ctx context.Context, runID uuid.UUID) {
	if s.Store == nil {
		return
	}
	deps, err := s.Store.DeploymentsForRun(ctx, runID)
	if err != nil {
		return
	}
	for _, dep := range deps {
		s.reportDeployment(ctx, dep.JobID)
	}
}

// githubDeploymentState maps KERN deployment/job state to the GitHub
// Deployment Status state and description.
func githubDeploymentState(dep store.Deployment, job store.Job) (state, description string) {
	switch {
	case dep.Status == "success":
		return "success", "Deployment succeeded"
	case dep.Status == "rolled_back":
		return "inactive", "Deployment rolled back"
	case dep.Status == "failure":
		if job.Status == "cancelled" || job.Conclusion == "cancelled" {
			return "failure", "Deployment cancelled"
		}
		if strings.Contains(strings.ToLower(job.Error), "rejected") {
			return "failure", "Deployment rejected"
		}
		return "failure", "Deployment failed"
	case dep.Status == "in_progress" || job.Status == "in_progress":
		return "in_progress", "Deployment in progress"
	case job.Status == "waiting_approval":
		return "pending", "Waiting for deployment approval"
	default:
		return "queued", "Deployment queued"
	}
}

// syncDeploymentToGitHub creates the linked GitHub Deployment (once) and
// posts the current Deployment Status. The whole body is best-effort: a
// missing deployments:write permission degrades to a throttled warning and
// never affects the deployment or scheduler.
func (s *Server) syncDeploymentToGitHub(ctx context.Context, jobID uuid.UUID) {
	if s.Store == nil {
		return
	}
	unlock := s.lockJobCheck(jobID)
	defer unlock()
	dep, err := s.Store.DeploymentForJob(ctx, jobID)
	if err != nil {
		return
	}
	run, err := s.Store.Run(ctx, dep.RunID)
	if err != nil {
		return
	}
	var src map[string]any
	_ = json.Unmarshal(run.Source, &src)
	repo, _ := src["repo_full_name"].(string)
	if repo == "" || shouldSkipGitHubRun(run, src) {
		return
	}
	job, err := s.Store.Job(ctx, dep.JobID)
	if err != nil {
		return
	}
	cl, err := s.githubClientForOrg(ctx, run.OrgID, repo)
	if err != nil {
		if s.noteGHFailure("github-client", repo, err) && s.Log != nil {
			s.Log.Warn("github client", zap.String("repo", repo), zap.Error(err))
		}
		return
	}
	state, desc := githubDeploymentState(dep, job)
	envURL := dep.PreviewURL
	if envURL == "" {
		envURL = dep.URL
	}
	ghID := int64(0)
	if dep.GitHubDeploymentID != nil {
		ghID = *dep.GitHubDeploymentID
	} else {
		ref := dep.Ref
		if ref == "" {
			ref = run.Ref
		}
		if ref == "" {
			ref = dep.SHA
		}
		autoMerge := false
		req := github.DeploymentRequest{
			Ref: ref, Environment: dep.EnvironmentName,
			Description:          "KERN deployment: " + dep.JobName,
			RequiredContexts:     []string{},
			AutoMerge:            &autoMerge,
			TransientEnvironment: strings.HasPrefix(dep.Ref, "refs/pull/"),
		}
		err := s.githubCall(ctx, func(callCtx context.Context) error {
			id, cerr := cl.CreateDeployment(callCtx, repo, req)
			if cerr != nil {
				return cerr
			}
			ghID = id
			return nil
		})
		if err != nil {
			s.warnDeploymentFailure(repo, "create", err)
			return
		}
		if ghID == 0 {
			return
		}
		if err := s.Store.SetDeploymentGitHubID(ctx, dep.ID, ghID); err != nil && s.Log != nil {
			s.Log.Warn("persist github deployment id", zap.String("deployment", dep.ID.String()), zap.Error(err))
		}
		dep.GitHubDeploymentID = &ghID
	}
	status := github.DeploymentStatusRequest{
		State: state, LogURL: s.runPageURL(ctx, run),
		Description: desc, EnvironmentURL: envURL,
	}
	err = s.githubCall(ctx, func(callCtx context.Context) error {
		return cl.CreateDeploymentStatus(callCtx, repo, ghID, status)
	})
	if err != nil {
		s.warnDeploymentFailure(repo, "status", err)
	}
}

// warnDeploymentFailure logs a throttled warning; 403 names the missing
// GitHub App permission explicitly.
func (s *Server) warnDeploymentFailure(repo, stage string, err error) {
	if s.noteGHFailure("github-deployment-"+stage, repo, err) && s.Log != nil {
		if github.StatusCode(err) == http.StatusForbidden {
			s.Log.Warn("github deployment sync degraded: App lacks deployments:write permission",
				zap.String("repo", repo), zap.String("stage", stage), zap.Error(err))
			return
		}
		s.Log.Warn("github deployment sync failed", zap.String("repo", repo), zap.String("stage", stage), zap.Error(err))
	}
}
