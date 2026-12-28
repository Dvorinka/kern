package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/github"
	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/workflows"
)

func (s *Server) listProjects(c *gin.Context) {
	user, _ := currentUser(c)
	projects, err := s.Store.Projects(c.Request.Context(), user.OrgID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	if allow := tokenProjects(c); len(allow) > 0 {
		kept := make([]store.Project, 0, len(projects))
		for _, p := range projects {
			if grantHas(allow, p.Slug) {
				kept = append(kept, p)
			}
		}
		projects = kept
	}
	if c.Query("summary") == "1" {
		summaries, err := s.Store.ProjectSummaries(c.Request.Context(), user.OrgID, projects)
		if err != nil {
			s.internalError(c, err)
			return
		}
		writeCachedJSON(c, http.StatusOK, gin.H{"projects": projects, "summaries": summaries})
		return
	}
	writeCachedJSON(c, http.StatusOK, gin.H{"projects": projects})
}

type createProjectRequest struct {
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	RepoURL       string `json:"repo_url"`
	RepoFullName  string `json:"repo_full_name"`
	LocalPath     string `json:"local_path"`
	DefaultBranch string `json:"default_branch"`
}

func (s *Server) createProject(c *gin.Context) {
	user, _ := currentUser(c)
	var req createProjectRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", "invalid project body")
		return
	}
	req.Slug = strings.ToLower(strings.TrimSpace(req.Slug))
	if req.Slug == "" || strings.ContainsAny(req.Slug, " /\\") {
		fail(c, http.StatusBadRequest, "invalid_slug", "slug must be non-empty and contain no spaces or slashes")
		return
	}
	if req.RepoURL == "" && req.LocalPath == "" {
		fail(c, http.StatusBadRequest, "missing_repo", "repo_url or local_path is required")
		return
	}
	if req.Name == "" {
		req.Name = req.Slug
	}
	p, err := s.Store.CreateProject(c.Request.Context(), user.OrgID, req.Slug, req.Name,
		req.RepoURL, req.RepoFullName, req.LocalPath, req.DefaultBranch)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			fail(c, http.StatusConflict, "duplicate_slug", "project slug already exists")
			return
		}
		s.internalError(c, err)
		return
	}
	s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "project.create", p.Slug)
	c.JSON(http.StatusCreated, gin.H{"project": p})
}

func (s *Server) getProject(c *gin.Context) {
	user, _ := currentUser(c)
	p, err := s.Store.Project(c.Request.Context(), user.OrgID, c.Param("project"))
	if err != nil {
		s.writeErr(c, err)
		return
	}
	wfs, err := s.Store.Workflows(c.Request.Context(), p.ID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"project": p, "workflows": wfs})
}

// syncProject discovers workflow files. Local checkouts use the filesystem;
// projects bound to a GitHub repo are discovered through the contents API
// (App installation token, else KERN_GITHUB_TOKEN).
func (s *Server) syncProject(c *gin.Context) {
	user, _ := currentUser(c)
	p, err := s.Store.Project(c.Request.Context(), user.OrgID, c.Param("project"))
	if err != nil {
		s.internalError(c, err)
		return
	}
	out, err := s.syncProjectData(c.Request.Context(), user, p)
	if err != nil {
		s.writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

type syncedWorkflow struct {
	Path        string                 `json:"path"`
	Name        string                 `json:"name"`
	Valid       bool                   `json:"valid"`
	Diagnostics []workflows.Diagnostic `json:"diagnostics"`
}

// syncProjectData collects workflow sources (local dir or GitHub contents
// API), compiles each, and stores it as a workflow version. Shared by the
// HTTP sync handler and the kern_sync_project MCP tool.
func (s *Server) syncProjectData(ctx context.Context, user store.User, p store.Project) (gin.H, error) {
	type file struct{ path, content string }
	var files []file
	var sha string
	cc := s.Orch.Compiler
	switch {
	case p.LocalPath != "":
		info, err := os.Stat(p.LocalPath)
		if err != nil || !info.IsDir() {
			return nil, &statusError{http.StatusBadRequest, "local_path_invalid",
				"local_path does not point to a readable directory"}
		}
		sha = gitHead(p.LocalPath)
		pattern := filepath.Join(p.LocalPath, ".github", "workflows")
		entries, err := os.ReadDir(pattern)
		if err != nil {
			return nil, &statusError{http.StatusBadRequest, "no_workflows",
				"no .github/workflows directory in local_path"}
		}
		var names []string
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			if strings.HasSuffix(e.Name(), ".yml") || strings.HasSuffix(e.Name(), ".yaml") {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, name := range names {
			content, err := os.ReadFile(filepath.Join(pattern, name))
			if err != nil {
				continue
			}
			files = append(files, file{".github/workflows/" + name, string(content)})
		}
		cc.Resolve = s.reusableResolver(ctx, p.LocalPath, p.RepoFullName, sha, nil)
	case p.RepoFullName != "":
		gh, err := s.githubClientForOrg(ctx, p.OrgID, p.RepoFullName)
		if err != nil {
			return nil, &statusError{http.StatusBadGateway, "github_fetch_failed", err.Error()}
		}
		ref := firstNonEmpty(p.DefaultBranch, "main")
		sha, err = gh.HeadSHA(ctx, p.RepoFullName, ref)
		if err != nil {
			return nil, &statusError{http.StatusBadGateway, "github_fetch_failed",
				"could not resolve " + ref + ": " + err.Error()}
		}
		ghfiles, err := gh.ListWorkflowFiles(ctx, p.RepoFullName, ref)
		if err != nil {
			return nil, &statusError{http.StatusBadGateway, "github_fetch_failed", err.Error()}
		}
		if len(ghfiles) == 0 {
			return nil, &statusError{http.StatusBadRequest, "no_workflows",
				"no .github/workflows directory in " + p.RepoFullName}
		}
		cc.Resolve = s.reusableResolver(ctx, p.LocalPath, p.RepoFullName, sha, gh)
		for _, f := range ghfiles {
			content, err := gh.FileContent(ctx, p.RepoFullName, f.Path, sha)
			if err != nil {
				s.Log.Error("fetch workflow file", zap.String("path", f.Path), zap.Error(err))
				continue
			}
			files = append(files, file{f.Path, content})
		}
	default:
		return nil, &statusError{http.StatusNotImplemented, "github_not_configured",
			"GitHub workflow discovery requires repo_full_name on the project (or local_path for local discovery)"}
	}
	out := []syncedWorkflow{}
	for _, f := range files {
		res, err := workflows.Compile(f.content, cc)
		if err != nil {
			s.Log.Error("compile workflow during sync", zap.Error(err))
			continue
		}
		wf, err := s.Store.UpsertWorkflow(ctx, p.ID, f.path, res.Name)
		if err != nil {
			return nil, err
		}
		if _, err := s.Store.PutWorkflowVersion(ctx, wf.ID, sha,
			f.content, res.Plan, res.Valid, res.Diagnostics, res.Deps, true); err != nil {
			return nil, err
		}
		out = append(out, syncedWorkflow{Path: f.path, Name: res.Name, Valid: res.Valid, Diagnostics: res.Diagnostics})
	}
	s.autoDiscoverIcon(ctx, p, sha)
	s.Store.Audit(ctx, user.OrgID, &user.ID, "project.sync", p.Slug)
	return gin.H{"sha": sha, "workflows": out}, nil
}

func (s *Server) listWorkflows(c *gin.Context) {
	user, _ := currentUser(c)
	p, err := s.Store.Project(c.Request.Context(), user.OrgID, c.Param("project"))
	if err != nil {
		s.internalError(c, err)
		return
	}
	wfs, err := s.Store.Workflows(c.Request.Context(), p.ID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	visible := wfs[:0]
	for _, wf := range wfs {
		if !strings.HasPrefix(wf.Path, ".kern/exec/") {
			visible = append(visible, wf)
		}
	}
	c.JSON(http.StatusOK, gin.H{"workflows": visible})
}

// prNumberFromRef extracts the pull request number from refs/pull/N/head.
func prNumberFromRef(ref string) (int, bool) {
	rest, ok := strings.CutPrefix(ref, "refs/pull/")
	if !ok {
		return 0, false
	}
	numStr, ok := strings.CutSuffix(rest, "/head")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(numStr)
	return n, err == nil && n > 0
}

type triggerRequest struct {
	Event         string         `json:"event"`
	Ref           string         `json:"ref"`
	SHA           string         `json:"sha"`
	Actor         string         `json:"actor"`
	CommitMessage string         `json:"commit_message"`
	TrustLevel    string         `json:"trust_level"`
	BundleRef     string         `json:"bundle_ref"`
	Inputs        map[string]any `json:"inputs"`
	// EachRunner fans every job into one pinned copy per matching online
	// runner — prime/cache-warming triggers. Runners, when set alongside
	// EachRunner, limits the fan-out to those named runners.
	EachRunner bool     `json:"each_runner"`
	Runners    []string `json:"runners"`
	// Split / SplitAuto fan unsplit jobs into N shards or auto-sized shards
	// from live fleet slots on manual dispatch.
	Split     int  `json:"split"`
	SplitAuto bool `json:"split_auto"`
	// WorkflowPath + WorkflowYAML drive the by-path trigger route: a workflow
	// file that is not (yet) a synced workflow row — an unmerged branch file
	// or a local file shipped inline by `kern exec --workflow-file`.
	WorkflowPath string `json:"workflow_path"`
	WorkflowYAML string `json:"workflow_yaml"`
	WorkflowName string `json:"workflow_name"`
	// Optional post-deploy HTTP health check attached to environment
	// deployments created by this run (R6.2).
	HealthURL            string `json:"health_url"`
	HealthTimeoutSeconds int    `json:"health_timeout_seconds"`
	HealthExpectedStatus int    `json:"health_expected_status"`
}

func (s *Server) triggerRun(c *gin.Context) {
	user, _ := currentUser(c)
	p, err := s.Store.Project(c.Request.Context(), user.OrgID, c.Param("project"))
	if err != nil {
		s.internalError(c, err)
		return
	}
	if p.Archived {
		fail(c, http.StatusConflict, "project_archived", "project is archived; unarchive it before starting runs")
		return
	}
	workflowID, err := uuid.Parse(c.Param("workflowID"))
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_id", "workflow id must be a uuid")
		return
	}
	wf, err := s.Store.WorkflowByID(c.Request.Context(), workflowID)
	if err != nil || wf.ProjectID != p.ID {
		fail(c, http.StatusNotFound, "not_found", "workflow not found in this project")
		return
	}
	var req triggerRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", "invalid trigger body")
		return
	}
	if req.Event == "" {
		req.Event = "workflow_dispatch"
	}
	if req.Ref == "" {
		req.Ref = "refs/heads/" + p.DefaultBranch
	}
	if req.Actor == "" {
		req.Actor = user.Email
	}
	if req.TrustLevel == "" {
		req.TrustLevel = "trusted"
	}
	switch req.TrustLevel {
	case "trusted", "protected", "pull_request", "fork", "deployment":
	default:
		fail(c, http.StatusBadRequest, "invalid_trust", "unknown trust level")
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

	_, version, err := s.Store.LatestWorkflowVersion(c.Request.Context(), p.ID, wf.Path)
	if err != nil {
		s.internalError(c, err)
		return
	}
	if !version.Valid {
		fail(c, http.StatusUnprocessableEntity, "invalid_workflow",
			"the stored workflow version is invalid; fix the diagnostics and sync again")
		return
	}
	source := map[string]any{
		"repo_url":       p.RepoURL,
		"repo_full_name": p.RepoFullName,
		"local_path":     p.LocalPath,
		"default_branch": p.DefaultBranch,
	}
	if req.BundleRef != "" {
		// Bundle refs are minted by PUT /projects/:project/source; only refs
		// under this project's org-scoped prefix are honoured.
		if !s.validSourceBundleRef(c.Request.Context(), p, req.BundleRef) {
			fail(c, http.StatusBadRequest, "invalid_bundle_ref",
				"bundle_ref does not reference an uploaded source bundle for this project")
			return
		}
		source["bundle_ref"] = req.BundleRef
	}
	if healthURL != "" {
		source["health_url"] = healthURL
		source["health_timeout_seconds"] = healthTimeout
		source["health_expected_status"] = healthExpected
	}
	// Resolve the ref to its current head and compile the workflow as it
	// exists there — the stored version is sync-time state and goes stale
	// between syncs (a manual dispatch once ran a month-old commit and the
	// month-old workflow definition because of it). GitHub-backed projects
	// get webhook parity; local-path projects keep the stored version.
	sha := s.resolveTriggerSHA(c.Request.Context(), p, req.Ref, req.SHA)
	if p.RepoFullName != "" && sha != "" {
		// A manual dispatch compiles the workflow at the requested ref for this
		// run only — it must not become the canonical version cron/prime pick.
		if v, _, verr := s.workflowAtSHA(c, p.OrgID, p.RepoFullName, p.ID, wf, sha, false); verr == nil {
			version = v
		} else {
			s.Log.Warn("trigger workflow fetch failed; using stored version",
				zap.String("sha", sha), zap.Error(verr))
		}
	}
	// A manual dispatch against a PR ref must look like the webhook run it
	// replaces: synthesize the pull_request payload fields from the API or
	// payload-dependent actions (paths-filter, github-script reading
	// github.event.pull_request.number) see number=null (#176).
	if (req.Event == "pull_request" || req.Event == "pull_request_target") && p.RepoFullName != "" {
		if num, ok := prNumberFromRef(req.Ref); ok {
			if gh, gerr := s.githubClientForOrg(c.Request.Context(), p.OrgID, p.RepoFullName); gerr == nil {
				if pr, perr := gh.PullRequest(c.Request.Context(), p.RepoFullName, num); perr == nil {
					source["pr_number"] = pr.Number
					source["head_ref"] = pr.Head.Ref
					source["head_sha"] = pr.Head.SHA
					source["head_repo"] = pr.Head.RepoFullName
					source["head_repo_fork"] = pr.Head.RepoFork
					source["base_ref"] = pr.Base.Ref
					source["base_sha"] = pr.Base.SHA
				} else {
					s.Log.Warn("trigger PR metadata fetch failed; event payload will lack pull_request fields",
						zap.Int("pr", num), zap.Error(perr))
				}
			}
		}
	}
	if !s.enforceDispatchLabels(c, version.Parsed) {
		return
	}
	run, err := s.Orch.StartRun(c.Request.Context(), store.CreateRunParams{
		ProjectID:         p.ID,
		WorkflowID:        wf.ID,
		WorkflowVersionID: version.ID,
		Event:             req.Event,
		Ref:               req.Ref,
		SHA:               firstNonEmpty(sha, version.CommitSHA),
		CommitMessage:     req.CommitMessage,
		Actor:             req.Actor,
		TrustLevel:        req.TrustLevel,
		Source:            source,
		Inputs:            req.Inputs,
		EachRunner:        req.EachRunner || len(req.Runners) > 0,
		RunnerNames:       req.Runners,
		SplitN:            req.Split,
		SplitAuto:         req.SplitAuto,
		DispatchTokenID:   dispatchTokenID(c),
	})
	if err != nil {
		s.internalError(c, err)
		return
	}
	s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "run.trigger", run.ID.String())
	c.JSON(http.StatusCreated, gin.H{"run": run})
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// resolveTriggerSHA resolves req.Ref to its head sha for repo-backed
// projects; an explicit req.SHA always wins. Returns "" when the project is
// local or resolution fails — callers fall back to their stored version.
func (s *Server) resolveTriggerSHA(ctx context.Context, p store.Project, ref, sha string) string {
	if p.RepoFullName == "" || sha != "" {
		return sha
	}
	refName := strings.TrimPrefix(ref, "refs/heads/")
	refName = strings.TrimPrefix(refName, "refs/tags/")
	gh, err := s.githubClientForOrg(ctx, p.OrgID, p.RepoFullName)
	if err != nil {
		return ""
	}
	resolved, err := gh.HeadSHA(ctx, p.RepoFullName, refName)
	if err != nil {
		s.Log.Warn("trigger ref resolution failed; using workflow-version sha",
			zap.String("ref", ref), zap.Error(err))
		return ""
	}
	return resolved
}

// normWorkflowPath cleans a client-supplied workflow file path into the
// repo-relative form stored on workflow rows. Empty or escaping paths are
// rejected.
func normWorkflowPath(p string) string {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	p = strings.TrimPrefix(p, "/")
	// path.Clean collapses every traversal form — "a/../b", "a/..",
	// "./x", doubled separators — before the escape checks (#368).
	clean := path.Clean(p)
	if clean == "" || clean == "." || clean == ".." ||
		strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return ""
	}
	return clean
}

// triggerRunByPath starts a run for a workflow file that need not be a
// synced workflow row: an unmerged branch file (fetched at the resolved
// ref) or inline YAML shipped by `kern exec --workflow-file`. The workflow
// row is upserted so run history and versions stay first-class.
func (s *Server) triggerRunByPath(c *gin.Context) {
	user, _ := currentUser(c)
	p, err := s.Store.Project(c.Request.Context(), user.OrgID, c.Param("project"))
	if err != nil {
		s.internalError(c, err)
		return
	}
	var req triggerRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", "invalid trigger body")
		return
	}
	run, err := s.startRunByPath(c.Request.Context(), user, p, req, tokenLabels(c), dispatchTokenID(c))
	if err != nil {
		s.writeErr(c, err)
		return
	}
	s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "run.trigger", run.ID.String())
	c.JSON(http.StatusCreated, gin.H{"run": run})
}

// startRunByPath is the transport-independent core of triggerRunByPath,
// shared with the kern_trigger_run MCP tool. Client-facing failures are
// statusError values; anything else is an internal error.
func (s *Server) startRunByPath(ctx context.Context, user store.User, p store.Project, req triggerRequest, grantLabels []string, dispatchID uuid.UUID) (store.Run, error) {
	if p.Archived {
		return store.Run{}, &statusError{http.StatusConflict, "project_archived", "project is archived; unarchive it before starting runs"}
	}
	path := normWorkflowPath(req.WorkflowPath)
	if path == "" {
		return store.Run{}, &statusError{http.StatusBadRequest, "invalid_path", "workflow_path is required and must be repo-relative"}
	}
	if req.Event == "" {
		req.Event = "workflow_dispatch"
	}
	if req.Ref == "" {
		req.Ref = "refs/heads/" + p.DefaultBranch
	}
	if req.Actor == "" {
		req.Actor = user.Email
	}
	if req.TrustLevel == "" {
		req.TrustLevel = "trusted"
	}
	switch req.TrustLevel {
	case "trusted", "protected", "pull_request", "fork", "deployment":
	default:
		return store.Run{}, &statusError{http.StatusBadRequest, "invalid_trust", "unknown trust level"}
	}
	if req.HealthURL == "" && (req.HealthTimeoutSeconds != 0 || req.HealthExpectedStatus != 0) {
		return store.Run{}, &statusError{http.StatusBadRequest, "invalid_health_url", "health_url is required when health check options are set"}
	}
	healthURL, healthTimeout, healthExpected, herr := normalizeDeploymentHealth(
		req.HealthURL, req.HealthTimeoutSeconds, req.HealthExpectedStatus, s.Cfg != nil && s.Cfg.DeployAllowPrivate)
	if herr != nil {
		return store.Run{}, &statusError{http.StatusBadRequest, "invalid_health_url", herr.Error()}
	}

	sha := s.resolveTriggerSHA(ctx, p, req.Ref, req.SHA)
	content := req.WorkflowYAML
	if content == "" {
		switch {
		case p.RepoFullName != "" && sha != "":
			gh, gerr := s.githubClientForOrg(ctx, p.OrgID, p.RepoFullName)
			if gerr != nil {
				return store.Run{}, gerr
			}
			fc, ferr := gh.FileContent(ctx, p.RepoFullName, path, sha)
			if ferr != nil {
				return store.Run{}, &statusError{http.StatusUnprocessableEntity, "workflow_fetch",
					"no workflow file at " + path + " on " + req.Ref + ": " + ferr.Error()}
			}
			content = fc
		case p.LocalPath != "":
			b, rerr := os.ReadFile(filepath.Join(p.LocalPath, filepath.FromSlash(path)))
			if rerr != nil {
				return store.Run{}, &statusError{http.StatusUnprocessableEntity, "workflow_fetch",
					"no workflow file at " + path + " in the project checkout"}
			}
			content = string(b)
		default:
			return store.Run{}, &statusError{http.StatusUnprocessableEntity, "workflow_fetch",
				"could not resolve " + req.Ref + " to a commit; pass sha explicitly or ship workflow_yaml"}
		}
	}
	var gh *github.Client
	if p.RepoFullName != "" {
		if g, gerr := s.githubClientForOrg(ctx, p.OrgID, p.RepoFullName); gerr == nil {
			gh = g
		}
	}
	cc := s.Orch.Compiler
	cc.Resolve = s.reusableResolver(ctx, p.LocalPath, p.RepoFullName, sha, gh)
	res, err := workflows.Compile(content, cc)
	if err != nil || !res.Valid || res.Plan == nil {
		// Keep the compile diagnostics in the message — a bare "does not
		// compile" sends the operator hunting for what the compiler already
		// knew.
		msg := "workflow does not compile"
		if err != nil {
			msg += ": " + err.Error()
		} else {
			for i, d := range res.Diagnostics {
				if i >= 3 {
					msg += fmt.Sprintf(" (+%d more)", len(res.Diagnostics)-3)
					break
				}
				msg += "; " + d.Message
			}
		}
		return store.Run{}, &statusError{http.StatusUnprocessableEntity, "invalid_workflow", msg}
	}
	if msg := runsOnDenial(grantLabels, res.Plan.Jobs); msg != "" {
		return store.Run{}, &statusError{http.StatusForbidden, "label_denied", msg}
	}
	name := firstNonEmpty(req.WorkflowName, res.Name, filepath.Base(path))
	storePath := path
	if req.WorkflowYAML != "" {
		// Inline YAML is not a repository file. Keep it out of real workflow
		// rows so an ad-hoc dispatch can never become the latest definition of
		// .github/workflows/ci.yml; the digest path also keeps run names stable.
		storePath = inlineWorkflowStorePath(content)
	}
	wf, err := s.Store.UpsertWorkflow(ctx, p.ID, storePath, name)
	if err != nil {
		return store.Run{}, err
	}
	version, err := s.Store.PutWorkflowVersion(ctx, wf.ID,
		workflowVersionKey(sha, content, req.WorkflowYAML != ""), content, res.Plan, res.Valid, res.Diagnostics, res.Deps, false)
	if err != nil {
		return store.Run{}, err
	}

	source := map[string]any{
		"repo_url":       p.RepoURL,
		"repo_full_name": p.RepoFullName,
		"local_path":     p.LocalPath,
		"default_branch": p.DefaultBranch,
	}
	if req.WorkflowYAML != "" {
		source["workflow_path"] = path
	}
	if req.BundleRef != "" {
		if !s.validSourceBundleRef(ctx, p, req.BundleRef) {
			return store.Run{}, &statusError{http.StatusBadRequest, "invalid_bundle_ref",
				"bundle_ref does not reference an uploaded source bundle for this project"}
		}
		source["bundle_ref"] = req.BundleRef
	}
	if healthURL != "" {
		source["health_url"] = healthURL
		source["health_timeout_seconds"] = healthTimeout
		source["health_expected_status"] = healthExpected
	}
	return s.Orch.StartRun(ctx, store.CreateRunParams{
		ProjectID:         p.ID,
		WorkflowID:        wf.ID,
		WorkflowVersionID: version.ID,
		Event:             req.Event,
		Ref:               req.Ref,
		SHA:               firstNonEmpty(sha, version.CommitSHA),
		CommitMessage:     req.CommitMessage,
		Actor:             req.Actor,
		TrustLevel:        req.TrustLevel,
		Source:            source,
		Inputs:            req.Inputs,
		EachRunner:        req.EachRunner || len(req.Runners) > 0,
		RunnerNames:       req.Runners,
		SplitN:            req.Split,
		SplitAuto:         req.SplitAuto,
		DispatchTokenID:   dispatchID,
	})
}

// inlineWorkflowStorePath gives each distinct inline workflow one stable,
// hidden registry row. Repeating the same command dedupes; editing it cannot
// mutate a row older runs still display.
func inlineWorkflowStorePath(content string) string {
	sum := sha256.Sum256([]byte(content))
	return fmt.Sprintf(".kern/exec/%x.yml", sum)
}

// workflowVersionKey keeps inline/ad-hoc workflow versions immutable. The
// triggering commit does not identify generated YAML: two commands run from
// the same dirty checkout share that commit but must never overwrite one row.
func workflowVersionKey(sha, content string, inline bool) string {
	if inline {
		sum := sha256.Sum256([]byte(content))
		return fmt.Sprintf("adhoc-%x", sum)
	}
	return firstNonEmpty(sha, "adhoc")
}

func gitHead(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		return "local"
	}
	return strings.TrimSpace(string(out))
}

type readinessIssue struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type readinessJob struct {
	Key             string   `json:"key"`
	RunsOn          []string `json:"runs_on"`
	MatchingRunners int      `json:"matching_runners"`
	RunnerNames     []string `json:"runner_names,omitempty"`
}

// workflowReadiness is the release-migration preflight the webhook cannot
// perform on its own: a syntactically valid workflow can still be disabled,
// have no runner covering its labels, or carry a GHCR credential pattern that
// is guaranteed to fail under KERN's GitHub App token. Blockers are explicit;
// missing secrets are warnings because workflows sometimes treat them as
// optional and GitHub expands them to empty strings too.
func (s *Server) workflowReadiness(c *gin.Context) {
	user, _ := currentUser(c)
	ctx := c.Request.Context()
	p, err := s.Store.Project(ctx, user.OrgID, c.Param("project"))
	if err != nil {
		s.internalError(c, err)
		return
	}
	workflowID, err := uuid.Parse(c.Param("workflowID"))
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_id", "workflow id must be a uuid")
		return
	}
	row, err := s.Store.WorkflowByID(ctx, workflowID)
	if err != nil || row.ProjectID != p.ID {
		fail(c, http.StatusNotFound, "not_found", "workflow not found in this project")
		return
	}
	_, version, err := s.Store.LatestWorkflowVersion(ctx, p.ID, row.Path)
	if err != nil {
		s.internalError(c, err)
		return
	}
	wf := row

	blockers := []readinessIssue{}
	warnings := []readinessIssue{}
	if wf.Disabled {
		blockers = append(blockers, readinessIssue{"workflow_disabled",
			"workflow is disabled in KERN; enable it before relying on tag pushes"})
	}
	if !version.Valid {
		blockers = append(blockers, readinessIssue{"workflow_invalid",
			"latest synced workflow version is invalid; fix diagnostics and sync again"})
	}
	var plan workflows.Plan
	if len(version.Parsed) > 0 {
		_ = json.Unmarshal(version.Parsed, &plan)
	}
	if len(plan.Jobs) == 0 {
		blockers = append(blockers, readinessIssue{"workflow_empty", "workflow has no schedulable jobs"})
	}
	tagTriggered := false
	if len(plan.Events) > 0 {
		tagTriggered, _ = pushMatchesPlan(ctx, &plan, "refs/tags/v0", nil)
	}
	if !tagTriggered {
		blockers = append(blockers, readinessIssue{"tag_not_triggered",
			"workflow does not subscribe to tag pushes, or its tags filters exclude v* tags"})
	}

	secretRows, err := s.Store.SecretsForProject(ctx, p.OrgID, p.ID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	definedSecrets := map[string]bool{}
	for _, sec := range secretRows {
		definedSecrets[sec.Name] = true
	}
	// Environment secrets count for jobs that name those environments.
	envs := map[string]bool{}
	for _, j := range plan.Jobs {
		if j.Environment != "" {
			envs[j.Environment] = true
		}
	}
	for env := range envs {
		if rows, err := s.Store.SecretsForEnvironment(ctx, p.ID, env); err == nil {
			for _, sec := range rows {
				definedSecrets[sec.Name] = true
			}
		}
	}
	definedVars := map[string]bool{}
	if rows, err := s.Store.VarsForProject(ctx, p.ID); err == nil {
		for _, v := range rows {
			definedVars[v.Name] = true
		}
	}
	for _, missing := range missingConfigRefs(version.Content, definedSecrets, definedVars, true) {
		warnings = append(warnings, readinessIssue{"missing_config_ref",
			missing + " is referenced but not defined; it expands empty unless the workflow treats it as optional"})
	}

	ghcrWarn := false
	var diags []struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(version.Diagnostics, &diags)
	for _, d := range diags {
		if d.Code == "ghcr-token" {
			ghcrWarn = true
		}
	}
	if ghcrWarn && (!definedSecrets["GHCR_TOKEN"] || !strings.Contains(version.Content, "secrets.GHCR_TOKEN")) {
		blockers = append(blockers, readinessIssue{"ghcr_token",
			"GHCR publishing references GITHUB_TOKEN, which KERN cannot use for package writes; define GHCR_TOKEN as a PAT with write:packages and reference it in the login step"})
	}

	runners, err := s.Store.Runners(ctx, user.OrgID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	jobs := []readinessJob{}
	seen := map[string]bool{}
	for _, jp := range plan.Jobs {
		sig := jp.Key + "\x00" + strings.Join(jp.RunsOn, "\x00")
		if seen[sig] {
			continue
		}
		seen[sig] = true
		names := []string{}
		for _, r := range runners {
			if r.Status != "online" || r.Draining || r.ClaimsPaused != "" {
				continue
			}
			eff := append(append([]string{}, r.Labels...), "self-hosted", "kern", r.Name)
			if labelsCover(eff, jp.RunsOn) {
				names = append(names, r.Name)
			}
		}
		sort.Strings(names)
		jobs = append(jobs, readinessJob{Key: jp.Key, RunsOn: jp.RunsOn, MatchingRunners: len(names), RunnerNames: names})
		if len(names) == 0 {
			blockers = append(blockers, readinessIssue{"no_matching_runner",
				"job " + jp.Key + " has no online runner covering runs-on [" + strings.Join(jp.RunsOn, ", ") + "]"})
		}
	}
	ready := len(blockers) == 0
	c.JSON(http.StatusOK, gin.H{
		"workflow": gin.H{"id": wf.ID, "name": wf.Name, "path": wf.Path, "disabled": wf.Disabled},
		"ready":    ready, "tag_triggered": tagTriggered,
		"blockers": blockers, "warnings": warnings, "jobs": jobs,
	})
}

func labelsCover(have, want []string) bool {
	set := map[string]bool{}
	for _, l := range have {
		set[l] = true
	}
	for _, l := range want {
		if !set[l] {
			return false
		}
	}
	return true
}

// setWorkflowDisabled toggles the per-workflow run gate. Disabled workflows
// keep versions and history; webhook, schedule, dispatch and rerun all refuse
// to start runs until re-enabled.
func (s *Server) setWorkflowDisabled(c *gin.Context) {
	user, _ := currentUser(c)
	p, err := s.Store.Project(c.Request.Context(), user.OrgID, c.Param("project"))
	if err != nil {
		s.internalError(c, err)
		return
	}
	workflowID, err := uuid.Parse(c.Param("workflowID"))
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_id", "workflow id must be a uuid")
		return
	}
	wf, err := s.Store.WorkflowByID(c.Request.Context(), workflowID)
	if err != nil || wf.ProjectID != p.ID {
		fail(c, http.StatusNotFound, "not_found", "workflow not found in this project")
		return
	}
	var req struct {
		Disabled bool `json:"disabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", "invalid body")
		return
	}
	if err := s.Store.SetWorkflowDisabled(c.Request.Context(), wf.ID, req.Disabled); err != nil {
		s.internalError(c, err)
		return
	}
	s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "workflow.set_disabled", wf.ID.String())
	wf.Disabled = req.Disabled
	c.JSON(http.StatusOK, gin.H{"workflow": wf})
}
