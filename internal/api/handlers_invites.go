package api

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"html"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/github"
	"github.com/dvorinka/kern/internal/store"
)

// Contributor invites (docs/contributor-access.md). A maintainer, or their
// agent, invites one GitHub account to one project, optionally one pull
// request. The link carries a secret, but the claim also has to prove that
// GitHub account through the device flow: an invite link pasted into a PR
// thread is useless to anyone else who reads it.

// inviteProfiles maps a profile to the token scopes it mints.
var inviteProfiles = map[string][]string{
	"viewer":      {"read"},
	"contributor": {"read", "write"}, // write only reaches rerun/cancel: PR tokens are route-limited
	"maintainer":  {"read", "write"},
}

const (
	inviteDefaultTokenTTL = 72 * time.Hour
	inviteMaxTokenTTL     = 30 * 24 * time.Hour
	inviteDefaultTTL      = 7 * 24 * time.Hour
	inviteMaxTTL          = 30 * 24 * time.Hour
)

func validGitHubLogin(s string) bool {
	if s == "" || len(s) > 39 || strings.HasPrefix(s, "-") || strings.HasSuffix(s, "-") {
		return false
	}
	for _, r := range s {
		if !(r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return true
}

// deviceFlow is the GitHub account proof the claim runs. ok is false when
// the server has no device-flow client id configured.
func (s *Server) deviceFlow() (github.DeviceFlow, bool) {
	if s.inviteFlow != nil {
		return *s.inviteFlow, true
	}
	id := s.Cfg.GitHub.ClientID
	return github.DeviceFlow{
		ClientID: id,
		WebURL:   github.WebURLFor(s.Cfg.GitHub.APIBaseURL),
		APIURL:   s.Cfg.GitHub.APIBaseURL,
	}, id != ""
}

type inviteView struct {
	store.AccessInvite
	State string `json:"state"`
}

func viewInvite(i store.AccessInvite) inviteView {
	return inviteView{AccessInvite: i, State: i.State(time.Now())}
}

func (s *Server) createInvite(c *gin.Context) {
	user, _ := currentUser(c)
	var req struct {
		Profile           string `json:"profile"`
		PullRequest       int    `json:"pull_request"`
		GitHubLogin       string `json:"github_login"`
		TokenTTL          string `json:"token_ttl"`
		InviteTTL         string `json:"invite_ttl"`
		MaxConcurrentJobs *int   `json:"max_concurrent_jobs"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", "invalid invite body")
		return
	}
	if req.Profile == "" {
		req.Profile = "contributor"
	}
	scopes, ok := inviteProfiles[req.Profile]
	if !ok {
		fail(c, http.StatusBadRequest, "invalid_profile", "profile must be viewer, contributor or maintainer")
		return
	}
	if req.PullRequest < 0 {
		fail(c, http.StatusBadRequest, "invalid_pr", "pull_request must be positive")
		return
	}
	if req.Profile == "contributor" && req.PullRequest == 0 {
		fail(c, http.StatusBadRequest, "pr_required", "the contributor profile is limited to one pull request; pass pull_request")
		return
	}
	if req.Profile == "maintainer" {
		// Project-wide write access is a human admin decision.
		if roleRank(user.Role) < roleRank("admin") || !scopeAllows(c, "admin") {
			fail(c, http.StatusForbidden, "forbidden", "maintainer invites require the admin role and admin token scope")
			return
		}
		req.PullRequest = 0
	}
	if !scopeAllows(c, maxScope(scopes)) {
		fail(c, http.StatusForbidden, "insufficient_scope", "token cannot invite with a broader scope than its own")
		return
	}
	// The minted token carries no runner-label pool, so a pool-limited
	// inviter would hand out more than it holds.
	if len(tokenLabels(c)) > 0 {
		fail(c, http.StatusForbidden, "label_scoped", "a runner-pool token cannot create invites")
		return
	}
	tokenTTL, err := boundedDuration(req.TokenTTL, inviteDefaultTokenTTL, inviteMaxTokenTTL)
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_ttl", "token_ttl: "+err.Error())
		return
	}
	inviteTTL, err := boundedDuration(req.InviteTTL, inviteDefaultTTL, inviteMaxTTL)
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_ttl", "invite_ttl: "+err.Error())
		return
	}
	maxJobs := 1
	if req.MaxConcurrentJobs != nil {
		maxJobs = *req.MaxConcurrentJobs
	}
	if maxJobs < 1 || maxJobs > 8 {
		fail(c, http.StatusBadRequest, "invalid_grant", "max_concurrent_jobs must be between 1 and 8")
		return
	}
	// A capped token cannot mint an invite whose token would carry a higher
	// concurrency cap than the inviter holds.
	if own := tokenCap(c); own > 0 && maxJobs > own {
		fail(c, http.StatusForbidden, "grant_denied", "a capped token cannot create an invite with a higher concurrency cap")
		return
	}
	p, err := s.Store.Project(c.Request.Context(), user.OrgID, c.Param("project"))
	if errors.Is(err, store.ErrNotFound) {
		fail(c, http.StatusNotFound, "not_found", "project not found")
		return
	}
	if err != nil {
		s.internalError(c, err)
		return
	}
	login := strings.TrimPrefix(strings.TrimSpace(req.GitHubLogin), "@")
	if login == "" && req.PullRequest > 0 && p.RepoFullName != "" {
		// Default to the PR author: "invite the person who opened #120".
		if gh, gerr := s.githubClientForOrg(c.Request.Context(), p.OrgID, p.RepoFullName); gerr == nil {
			if pr, perr := gh.PullRequest(c.Request.Context(), p.RepoFullName, req.PullRequest); perr == nil {
				login = pr.UserLogin
			}
		}
	}
	if !validGitHubLogin(login) {
		fail(c, http.StatusBadRequest, "github_login_required",
			"pass github_login (or pull_request on a GitHub-backed project to default to its author); link-only invites are not issued")
		return
	}
	secret, secretHash, err := auth.NewToken("kinv_")
	if err != nil {
		s.internalError(c, err)
		return
	}
	inv, err := s.Store.CreateInvite(c.Request.Context(), store.AccessInvite{
		OrgID: user.OrgID, ProjectID: p.ID, CreatedBy: user.ID, Profile: req.Profile,
		PullRequest: req.PullRequest, GitHubLogin: login, SecretHash: secretHash,
		TokenTTLSeconds: int(tokenTTL.Seconds()), MaxConcurrentJobs: maxJobs,
		ExpiresAt: time.Now().Add(inviteTTL),
	})
	if err != nil {
		s.internalError(c, err)
		return
	}
	s.Store.AuditMeta(c.Request.Context(), user.OrgID, &user.ID, "invite.create", inv.ID.String(), map[string]any{
		"project": p.Slug, "profile": inv.Profile, "pull_request": inv.PullRequest, "github_login": login,
	})
	// The secret rides in the fragment, which browsers and proxies do not send.
	link := fmt.Sprintf("%s/invite/%s#%s", s.Cfg.PublicBaseURL, inv.ID, secret)
	_, flowOK := s.deviceFlow()
	c.JSON(http.StatusCreated, gin.H{
		"invite":         viewInvite(inv),
		"url":            link,
		"accept_command": "kern invite accept '" + link + "'",
		"device_flow":    flowOK,
	})
}

func boundedDuration(raw string, def, max time.Duration) (time.Duration, error) {
	if raw == "" {
		return def, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, err
	}
	if d < time.Minute || d > max {
		return 0, fmt.Errorf("must be between 1m and %s", max)
	}
	return d, nil
}

func (s *Server) listInvites(c *gin.Context) {
	user, _ := currentUser(c)
	p, err := s.Store.Project(c.Request.Context(), user.OrgID, c.Param("project"))
	if errors.Is(err, store.ErrNotFound) {
		fail(c, http.StatusNotFound, "not_found", "project not found")
		return
	}
	if err != nil {
		s.internalError(c, err)
		return
	}
	list, err := s.Store.ProjectInvites(c.Request.Context(), p.ID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	out := make([]inviteView, 0, len(list))
	for _, i := range list {
		out = append(out, viewInvite(i))
	}
	c.JSON(http.StatusOK, gin.H{"invites": out})
}

func (s *Server) revokeInvite(c *gin.Context) {
	user, _ := currentUser(c)
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		fail(c, http.StatusNotFound, "not_found", "invite not found")
		return
	}
	p, err := s.Store.Project(c.Request.Context(), user.OrgID, c.Param("project"))
	if errors.Is(err, store.ErrNotFound) {
		fail(c, http.StatusNotFound, "not_found", "project not found")
		return
	}
	if err != nil {
		s.internalError(c, err)
		return
	}
	if err := s.Store.RevokeInvite(c.Request.Context(), p.ID, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			fail(c, http.StatusNotFound, "not_found", "invite not found")
			return
		}
		s.internalError(c, err)
		return
	}
	s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "invite.revoke", id.String())
	c.JSON(http.StatusOK, gin.H{"revoked": true})
}

// pendingInvite loads an invite for the unauthenticated claim endpoints and
// checks its secret in constant time. Every failure is the same 404 so the
// endpoint does not reveal which invites exist.
func (s *Server) pendingInvite(c *gin.Context, secret string) (store.AccessInvite, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		fail(c, http.StatusNotFound, "invite_unavailable", "invite not found, expired, revoked or already claimed")
		return store.AccessInvite{}, false
	}
	inv, err := s.Store.Invite(c.Request.Context(), id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.internalError(c, err)
		return store.AccessInvite{}, false
	}
	if err != nil || subtle.ConstantTimeCompare([]byte(auth.HashToken(secret)), []byte(inv.SecretHash)) != 1 ||
		inv.State(time.Now()) != "pending" {
		fail(c, http.StatusNotFound, "invite_unavailable", "invite not found, expired, revoked or already claimed")
		return store.AccessInvite{}, false
	}
	return inv, true
}

// startInviteClaim opens a GitHub device authorization for the invited
// account. Unauthenticated: possession of the link is the only input.
func (s *Server) startInviteClaim(c *gin.Context) {
	var req struct {
		Secret string `json:"secret"`
	}
	_ = c.ShouldBindJSON(&req)
	inv, ok := s.pendingInvite(c, req.Secret)
	if !ok {
		return
	}
	flow, configured := s.deviceFlow()
	if !configured {
		fail(c, http.StatusServiceUnavailable, "device_flow_unconfigured",
			"this KERN server has no KERN_GITHUB_CLIENT_ID; an admin must enable GitHub device flow before invites can be claimed")
		return
	}
	code, err := flow.Start(c.Request.Context())
	if err != nil {
		fail(c, http.StatusBadGateway, "github_unavailable", err.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"device_code":      code.DeviceCode,
		"user_code":        code.UserCode,
		"verification_uri": code.VerificationURI,
		"interval":         code.Interval,
		"expires_in":       code.ExpiresIn,
		"github_login":     inv.GitHubLogin,
		"project":          inv.ProjectSlug,
		"pull_request":     inv.PullRequest,
		"profile":          inv.Profile,
	})
}

// claimInvite finishes the device flow. When the approving GitHub account
// is the invited one, the invite is consumed and its token returned once.
func (s *Server) claimInvite(c *gin.Context) {
	var req struct {
		Secret     string `json:"secret"`
		DeviceCode string `json:"device_code"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.DeviceCode == "" {
		fail(c, http.StatusBadRequest, "invalid_body", "secret and device_code are required")
		return
	}
	inv, ok := s.pendingInvite(c, req.Secret)
	if !ok {
		return
	}
	flow, configured := s.deviceFlow()
	if !configured {
		fail(c, http.StatusServiceUnavailable, "device_flow_unconfigured", "GitHub device flow is not configured")
		return
	}
	ghToken, err := flow.Poll(c.Request.Context(), req.DeviceCode)
	switch {
	case errors.Is(err, github.ErrAuthorizationPending), errors.Is(err, github.ErrSlowDown):
		c.JSON(http.StatusAccepted, gin.H{"status": err.Error()})
		return
	case err != nil:
		fail(c, http.StatusBadRequest, "github_denied", err.Error())
		return
	}
	// The GitHub token is used for this one lookup and never stored.
	login, ghID, err := flow.User(c.Request.Context(), ghToken)
	if err != nil {
		fail(c, http.StatusBadGateway, "github_unavailable", err.Error())
		return
	}
	if !strings.EqualFold(login, inv.GitHubLogin) {
		s.Store.AuditMeta(c.Request.Context(), inv.OrgID, nil, "invite.claim_denied", inv.ID.String(),
			map[string]any{"github_login": login, "invited": inv.GitHubLogin})
		fail(c, http.StatusForbidden, "github_account_mismatch",
			fmt.Sprintf("this invite is for GitHub account @%s; you approved as @%s", inv.GitHubLogin, login))
		return
	}
	token, hash, err := auth.NewToken(auth.APIPrefix)
	if err != nil {
		s.internalError(c, err)
		return
	}
	name := "invite:" + inv.GitHubLogin + ":" + inv.ProjectSlug
	if inv.PullRequest > 0 {
		name += fmt.Sprintf("#%d", inv.PullRequest)
	}
	inv, rec, err := s.Store.ClaimInvite(c.Request.Context(), inv.ID, ghID, name, auth.TokenPrefix(token), hash, inviteProfiles[inv.Profile])
	if errors.Is(err, store.ErrInviteUnavailable) {
		fail(c, http.StatusNotFound, "invite_unavailable", "invite not found, expired, revoked or already claimed")
		return
	}
	if err != nil {
		s.internalError(c, err)
		return
	}
	s.Store.AuditMeta(c.Request.Context(), inv.OrgID, nil, "invite.claim", inv.ID.String(), map[string]any{
		"github_login": login, "github_id": ghID, "token_id": rec.ID.String(),
	})
	c.JSON(http.StatusCreated, gin.H{"token": token, "record": rec, "invite": viewInvite(inv)})
}

// invitePage answers a browser that opens the invite link. The secret sits
// in the URL fragment, which never reaches the server.
func (s *Server) invitePage(c *gin.Context) {
	id := html.EscapeString(c.Param("id"))
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(`<!doctype html><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1"><title>KERN invite</title>
<body style="font:16px/1.5 system-ui,sans-serif;max-width:40rem;margin:3rem auto;padding:0 1rem">
<h1 style="font-size:1.4rem">KERN contributor invite</h1>
<p>Invite <code>`+id+`</code>. Accept it with the <code>kern</code> CLI, passing this page's full address
including the part after <code>#</code>:</p>
<pre style="background:#8881;padding:.75rem;overflow:auto">kern invite accept '&lt;this URL&gt;'</pre>
<p>You will be asked to approve with the GitHub account the invite was made for.
Install the CLI from <a href="https://github.com/Dvorinka/kern#install-the-cli">github.com/Dvorinka/kern</a>.</p>`))
}
