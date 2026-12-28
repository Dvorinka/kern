package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/workflows"
)

const (
	ctxTokenID       = "kern.token_id"
	ctxTokenProjects = "kern.token_projects"
	ctxTokenLabels   = "kern.token_labels"
	ctxTokenCap      = "kern.token_cap"
	ctxTokenPR       = "kern.token_pr"
	ctxTokenGitHub   = "kern.token_github"
)

// actorFor names who acted on a run. A contributor token acts as its
// verified GitHub login (GITHUB_ACTOR parity, and it keeps the inviter's
// email out of runs the contributor triggers); everyone else as their email.
func actorFor(c *gin.Context, user store.User) string {
	if login := c.GetString(ctxTokenGitHub); login != "" {
		return login
	}
	return user.Email
}

// auditAs records an action with the acting credential's identity. API-token
// writes always carry token_id, token_name and token_prefix so an operator can
// attribute every agent write in the audit log; invite tokens additionally
// carry the verified GitHub login (the row's actor remains the inviter).
func (s *Server) auditAs(ctx context.Context, c *gin.Context, user store.User, action, target string) {
	s.auditAsMeta(ctx, c, user, action, target, nil)
}

func (s *Server) auditAsMeta(ctx context.Context, c *gin.Context, user store.User, action, target string, meta map[string]any) {
	out := map[string]any{}
	for k, v := range meta {
		out[k] = v
	}
	if login := c.GetString(ctxTokenGitHub); login != "" {
		out["github_login"] = login
	}
	if id, ok := tokenID(c); ok {
		out["token_id"] = id.String()
	}
	if name := c.GetString(ctxTokenName); name != "" {
		out["token_name"] = name
	}
	if prefix := c.GetString(ctxTokenPrefix); prefix != "" {
		out["token_prefix"] = prefix
	}
	if len(out) == 0 {
		s.Store.Audit(ctx, user.OrgID, &user.ID, action, target)
		return
	}
	s.Store.AuditMeta(ctx, user.OrgID, &user.ID, action, target, out)
}

// guestRuns hides email-shaped actors from invite tokens, as the public run
// view does: a maintainer who reran a contributor's PR stays private.
func guestRuns(c *gin.Context, runs []store.Run) []store.Run {
	if c.GetString(ctxTokenGitHub) == "" {
		return runs
	}
	for i := range runs {
		if strings.Contains(runs[i].Actor, "@") {
			runs[i].Actor = ""
		}
	}
	return runs
}

// tokenPR is the pull request a contributor token is limited to; 0 is none.
func tokenPR(c *gin.Context) int {
	v, _ := c.Get(ctxTokenPR)
	n, _ := v.(int)
	return n
}

// runPR reads source.pr_number; webhooks store it as a JSON number.
func runPR(run store.Run) int {
	var src struct {
		PR json.Number `json:"pr_number"`
	}
	if json.Unmarshal(run.Source, &src) != nil {
		return 0
	}
	n, _ := strconv.Atoi(src.PR.String())
	return n
}

// prRouteAllowed is the narrower surface of a PR-scoped contributor token:
// read its PR's runs, logs and artifacts, and rerun or cancel them. No
// project settings, dispatch, token minting or cross-PR log search.
func prRouteAllowed(method, path string) bool {
	switch path {
	case "/api/v1/auth/me", "/api/v1/auth/logout", "/api/v1/projects", "/api/v1/projects/:project",
		"/api/v1/runs", "/api/v1/runs/jobs", "/api/v1/runs/:id", "/api/v1/runs/:id/stream", "/api/v1/runs/:id/diagnose",
		"/api/v1/artifacts", "/api/v1/artifacts/:id", "/api/v1/artifacts/:id/download",
		"/api/v1/steps/:stepID/logs", "/api/v1/steps/:stepID/logs/stream", "/api/v1/steps/:stepID/summary",
		"/api/v1/mcp":
		return method == http.MethodGet || method == http.MethodHead ||
			path == "/api/v1/auth/logout" || path == "/api/v1/mcp"
	case "/api/v1/runs/:id/rerun", "/api/v1/runs/:id/cancel":
		return method == http.MethodPost
	}
	return false
}

// Token grants limit an API token to projects and a runner-label pool.
// Empty lists are unrestricted (sessions, and tokens minted without them).

func tokenProjects(c *gin.Context) []string {
	list, _ := c.Get(ctxTokenProjects)
	out, _ := list.([]string)
	return out
}

func tokenLabels(c *gin.Context) []string {
	list, _ := c.Get(ctxTokenLabels)
	out, _ := list.([]string)
	return out
}

func tokenID(c *gin.Context) (uuid.UUID, bool) {
	v, ok := c.Get(ctxTokenID)
	if !ok {
		return uuid.Nil, false
	}
	id, ok := v.(uuid.UUID)
	return id, ok && id != uuid.Nil
}

// dispatchTokenID stamps the run with the token that started it so the
// claim query can hold the token to its max_concurrent_jobs budget.
func dispatchTokenID(c *gin.Context) uuid.UUID {
	id, _ := tokenID(c)
	return id
}

// tokenCap is the dispatching token's max_concurrent_jobs; 0 is uncapped
// (sessions, and tokens minted without a cap).
func tokenCap(c *gin.Context) int {
	v, _ := c.Get(ctxTokenCap)
	n, _ := v.(int)
	return n
}

func grantRestricted(c *gin.Context) bool {
	return len(tokenProjects(c)) > 0 || len(tokenLabels(c)) > 0 || tokenCap(c) > 0 || tokenPR(c) > 0
}

// tokenProjectAllowed checks a slug against the token's project list. An empty
// list is an unrestricted project dimension (sessions, and label/cap-only
// tokens); callers must already have confined the operation to a surface that
// is allowed for that grant.
func tokenProjectAllowed(c *gin.Context, slug string) bool {
	granted := tokenProjects(c)
	return len(granted) == 0 || grantHas(granted, slug)
}

func grantHas(list []string, v string) bool {
	for _, item := range list {
		if item == v {
			return true
		}
	}
	return false
}

// cleanGrantList trims, dedupes and rejects values that cannot be a project
// slug or a runner label. lower folds project slugs; labels keep their case.
func cleanGrantList(kind string, in []string, lower bool) ([]string, error) {
	if len(in) > 32 {
		return nil, fmt.Errorf("too many %ss (max 32)", kind)
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		v := strings.TrimSpace(raw)
		if lower {
			v = strings.ToLower(v)
		}
		if v == "" {
			continue
		}
		if strings.ContainsAny(v, " \t,/\\") || len(v) > 64 {
			return nil, fmt.Errorf("invalid %s %q", kind, raw)
		}
		if seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out, nil
}

// narrowList refuses a child grant wider than its parent. An empty parent
// is unrestricted and may mint anything, including an empty child.
func narrowList(kind string, parent, child []string) error {
	if len(parent) == 0 {
		return nil
	}
	if len(child) == 0 {
		return fmt.Errorf("a %s-scoped token cannot mint an unrestricted token", kind)
	}
	for _, c := range child {
		if !grantHas(parent, c) {
			return fmt.Errorf("%s %q is outside this token's grant", kind, c)
		}
	}
	return nil
}

// grantDenial carries an HTTP status and API error code for grant refusals
// shared by REST handlers and MCP tools.
type grantDenial struct {
	status int
	code   string
	msg    string
}

func (e *grantDenial) Error() string { return e.msg }

// narrowTokenMint is the single rule set for creating a child API token. A
// caller can never mint a broader scope, project, label pool, concurrency cap
// or PR-freed token than its own credential (REST createToken, MCP
// manage_tokens and legacy kern_mint_agent_token all call it).
func narrowTokenMint(c *gin.Context, user store.User, scopes []string, projects, labels []string, maxConcurrent int) error {
	if maxConcurrent < 0 || maxConcurrent > 128 {
		return &grantDenial{http.StatusBadRequest, "invalid_grant", "max_concurrent must be between 0 and 128"}
	}
	if len(scopes) == 0 {
		scopes = []string{"read"}
	}
	for _, sc := range scopes {
		switch sc {
		case "read", "write", "admin":
		default:
			return &grantDenial{http.StatusBadRequest, "invalid_scope", "scopes must be read, write or admin"}
		}
	}
	// Role ceiling (#368): only org admins and owners may mint tokens that
	// carry the admin scope, regardless of the caller's auth kind.
	if roleRank(user.Role) < roleRank("admin") && maxScope(scopes) == "admin" {
		return &grantDenial{http.StatusForbidden, "role_denied", "only org admins can mint admin-scoped tokens"}
	}
	if c.GetString(ctxAuthKind) == "api_token" {
		if tokenPR(c) > 0 {
			return &grantDenial{http.StatusForbidden, "grant_denied", "a pull request-scoped token cannot mint tokens"}
		}
		if !scopeAllows(c, maxScope(scopes)) {
			return &grantDenial{http.StatusForbidden, "insufficient_scope", "token cannot mint a broader scope than its own"}
		}
		if err := narrowList("project", tokenProjects(c), projects); err != nil {
			return &grantDenial{http.StatusForbidden, "grant_denied", err.Error()}
		}
		if err := narrowList("label", tokenLabels(c), labels); err != nil {
			return &grantDenial{http.StatusForbidden, "grant_denied", err.Error()}
		}
		// A capped token cannot mint an uncapped or more generous child.
		if own := tokenCap(c); own > 0 && (maxConcurrent == 0 || maxConcurrent > own) {
			return &grantDenial{http.StatusForbidden, "grant_denied", "a capped token cannot mint a higher or unlimited job cap"}
		}
	}
	return nil
}

func maxScope(scopes []string) string {
	best := "read"
	for _, sc := range scopes {
		if scopeRank(sc) > scopeRank(best) {
			best = sc
		}
	}
	return best
}

// runsOnDenial reports why a pool token cannot dispatch these jobs.
// An empty allowlist is unrestricted. Every requested label must be in the
// allowlist, and a job with no runs-on is refused: it would match any runner.
func runsOnDenial(allow []string, jobs []workflows.JobPlan) string {
	if len(allow) == 0 {
		return ""
	}
	if len(jobs) == 0 {
		return "this token is limited to a runner pool and the workflow has no jobs"
	}
	for _, j := range jobs {
		name := j.Key
		if name == "" {
			name = j.Name
		}
		if len(j.RunsOn) == 0 {
			return "job " + name + " has no runs-on; a pool token cannot dispatch it"
		}
		for _, label := range j.RunsOn {
			if !grantHas(allow, label) {
				return fmt.Sprintf("job %s requests label %q outside this token's pool", name, label)
			}
		}
	}
	return ""
}

// grantRouteAllowed is the surface a project-scoped token may touch.
// Everything else (secrets, runners, MCP, org settings) stays on a
// session or an unrestricted token.
func grantRouteAllowed(path string) bool {
	switch path {
	case "/api/v1/auth/me", "/api/v1/auth/logout",
		"/api/v1/auth/tokens", "/api/v1/auth/tokens/:id",
		"/api/v1/projects",
		"/api/v1/runs", "/api/v1/runs/jobs", "/api/v1/runs/:id", "/api/v1/runs/:id/cancel", "/api/v1/runs/:id/rerun",
		"/api/v1/runs/:id/stream", "/api/v1/runs/:id/diagnose",
		"/api/v1/artifacts", "/api/v1/artifacts/:id", "/api/v1/artifacts/:id/download",
		"/api/v1/steps/:stepID/logs", "/api/v1/steps/:stepID/logs/stream", "/api/v1/steps/:stepID/summary",
		"/api/v1/jobs/:id/previews", "/api/v1/previews/:id",
		"/api/v1/mcp", "/api/v1/logs/search":
		return true
	default:
		return strings.HasPrefix(path, "/api/v1/projects/:project")
	}
}

// constrainGrant keeps a restricted token inside its grant. Empty project
// or label lists mean unrestricted on that dimension; a cap-only token is
// still confined to the project/run surface so it cannot reach /secrets,
// /runners or /settings (#368). Label pools are checked at dispatch, where
// the workflow plan exists.
func (s *Server) constrainGrant() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.GetString(ctxAuthKind) != "api_token" || !grantRestricted(c) {
			c.Next()
			return
		}
		path := c.FullPath()
		if path == "" || !grantRouteAllowed(path) {
			fail(c, http.StatusForbidden, "token_scoped", "this token is limited by its grant")
			return
		}
		// Project lifecycle operations (archive/unarchive, clear, delete) are
		// admin-wide destructive actions, never granted by a project-scoped
		// token even when it also carries admin scope.
		if (path == "/api/v1/projects/:project" &&
			(c.Request.Method == http.MethodDelete || c.Request.Method == http.MethodPatch)) ||
			path == "/api/v1/projects/:project/delete-impact" ||
			path == "/api/v1/projects/:project/clear" {
			fail(c, http.StatusForbidden, "token_scoped", "project lifecycle operations are not available to grant-restricted tokens")
			return
		}
		if pr := tokenPR(c); pr > 0 && !prRouteAllowed(c.Request.Method, path) {
			fail(c, http.StatusForbidden, "token_scoped", fmt.Sprintf("this token is limited to pull request #%d", pr))
			return
		}
		projects := tokenProjects(c)
		if p := c.Param("project"); p != "" && len(projects) > 0 && !grantHas(projects, p) {
			fail(c, http.StatusForbidden, "project_denied", "token cannot access project "+p)
			return
		}
		if !s.enforceGrantIDs(c, path) {
			return
		}
		c.Next()
	}
}

// enforceGrantIDs checks run, artifact and step ids on the allowed routes.
// It returns false when it has already answered the request.
func (s *Server) enforceGrantIDs(c *gin.Context, path string) bool {
	user, _ := currentUser(c)
	switch path {
	case "/api/v1/runs":
		if len(tokenProjects(c)) == 0 && tokenPR(c) == 0 {
			return true // project-unrestricted grant (labels/cap only)
		}
		slug := c.Query("project")
		if slug == "" {
			fail(c, http.StatusForbidden, "project_required", "this token must pass ?project= set to one of its projects")
			return false
		}
		if !grantHas(tokenProjects(c), slug) {
			fail(c, http.StatusForbidden, "project_denied", "token cannot access project "+slug)
			return false
		}
		if pr := tokenPR(c); pr > 0 && c.Query("pr") != strconv.Itoa(pr) {
			fail(c, http.StatusForbidden, "pr_required", fmt.Sprintf("this token must pass ?pr=%d", pr))
			return false
		}
		return true
	case "/api/v1/runs/jobs":
		// Every requested run must sit inside the token's projects.
		raw := strings.Split(c.Query("ids"), ",")
		ids := make([]uuid.UUID, 0, len(raw))
		for _, v := range raw {
			if id, err := uuid.Parse(strings.TrimSpace(v)); err == nil {
				ids = append(ids, id)
			}
		}
		if tokenPR(c) > 0 || len(tokenProjects(c)) == 0 {
			// Project-unrestricted grants (labels/cap only) still get the
			// org + PR checks enforceRunGrant applies.
			for _, id := range ids {
				if !s.enforceRunGrant(c, id) {
					return false
				}
			}
			return true
		}
		projects, err := s.Store.RunProjects(c.Request.Context(), ids)
		if err != nil {
			s.internalError(c, err)
			return false
		}
		for _, pid := range projects {
			p, err := s.Store.ProjectByID(c.Request.Context(), pid)
			if err != nil {
				continue
			}
			if !grantHas(tokenProjects(c), p.Slug) {
				fail(c, http.StatusNotFound, "not_found", "resource not found")
				return false
			}
		}
		return true
	case "/api/v1/artifacts":
		raw := c.Query("run_id")
		if raw == "" {
			fail(c, http.StatusForbidden, "run_required", "this token must pass run_id")
			return false
		}
		id, err := uuid.Parse(raw)
		if err != nil {
			return true
		}
		return s.enforceRunGrant(c, id)
	case "/api/v1/runs/:id", "/api/v1/runs/:id/cancel", "/api/v1/runs/:id/rerun",
		"/api/v1/runs/:id/stream", "/api/v1/runs/:id/diagnose":
		// Full UUIDs and short prefixes. A prefix must be resolved here:
		// falling through lets the handler serve another project's run.
		id, ok := s.runIDParam(c, user.OrgID)
		if !ok {
			return false
		}
		return s.enforceRunGrant(c, id)
	case "/api/v1/logs/search":
		// Restricted tokens must pin the search to one project. A token with
		// no project list (label/cap only) may pick any project; a
		// project-scoped token must pick one of its own.
		slug := c.Query("project")
		if slug == "" {
			fail(c, http.StatusForbidden, "project_required", "this token must pass ?project= set to one of its projects")
			return false
		}
		if projects := tokenProjects(c); len(projects) > 0 && !grantHas(projects, slug) {
			fail(c, http.StatusForbidden, "project_denied", "token cannot access project "+slug)
			return false
		}
		return true
	case "/api/v1/artifacts/:id", "/api/v1/artifacts/:id/download":
		id, err := uuid.Parse(c.Param("id"))
		if err != nil {
			return true
		}
		a, err := s.Store.Artifact(c.Request.Context(), user.OrgID, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return true
			}
			s.internalError(c, err)
			return false
		}
		return s.enforceRunGrant(c, a.RunID)
	case "/api/v1/steps/:stepID/logs", "/api/v1/steps/:stepID/logs/stream", "/api/v1/steps/:stepID/summary":
		id, err := uuid.Parse(c.Param("stepID"))
		if err != nil {
			return true
		}
		_, runID, _, err := s.Store.StepByID(c.Request.Context(), id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return true
			}
			s.internalError(c, err)
			return false
		}
		return s.enforceRunGrant(c, runID)
	case "/api/v1/jobs/:id/previews":
		id, err := uuid.Parse(c.Param("id"))
		if err != nil {
			return true
		}
		job, err := s.Store.Job(c.Request.Context(), id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return true
			}
			s.internalError(c, err)
			return false
		}
		return s.enforceRunGrant(c, job.RunID)
	case "/api/v1/previews/:id":
		id, err := uuid.Parse(c.Param("id"))
		if err != nil {
			return true
		}
		pv, err := s.Store.Preview(c.Request.Context(), id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return true
			}
			s.internalError(c, err)
			return false
		}
		return s.enforceRunGrant(c, pv.RunID)
	default:
		return true
	}
}

// enforceRunGrant hides runs outside the token's projects. A missing run
// falls through so the handler returns the same 404 a real miss would.
func (s *Server) enforceRunGrant(c *gin.Context, runID uuid.UUID) bool {
	run, err := s.Store.Run(c.Request.Context(), runID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return true
		}
		s.internalError(c, err)
		return false
	}
	p, err := s.Store.ProjectByID(c.Request.Context(), run.ProjectID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return true
		}
		s.internalError(c, err)
		return false
	}
	user, _ := currentUser(c)
	projects := tokenProjects(c)
	if p.OrgID != user.OrgID || (len(projects) > 0 && !grantHas(projects, p.Slug)) {
		fail(c, http.StatusNotFound, "not_found", "resource not found")
		return false
	}
	if pr := tokenPR(c); pr > 0 && runPR(run) != pr {
		fail(c, http.StatusNotFound, "not_found", "resource not found")
		return false
	}
	return true
}

// enforceDispatchLabels refuses a pool token whose workflow asks for a
// runner label outside the grant, or for no labels at all.
func (s *Server) enforceDispatchLabels(c *gin.Context, parsed json.RawMessage) bool {
	labels := tokenLabels(c)
	if len(labels) == 0 {
		return true
	}
	var plan workflows.Plan
	if len(parsed) == 0 || json.Unmarshal(parsed, &plan) != nil {
		fail(c, http.StatusForbidden, "label_denied", "this token is limited to a runner pool and the workflow plan could not be checked")
		return false
	}
	if msg := runsOnDenial(labels, plan.Jobs); msg != "" {
		fail(c, http.StatusForbidden, "label_denied", msg)
		return false
	}
	return true
}
