package api

import (
	"context"
	"encoding/json"
	"errors"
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
