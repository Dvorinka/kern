package api

import (
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/store"
)

var orgSlugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// normalizeOrgSlug derives or validates an org slug from the request body.
func normalizeOrgSlug(slug, name string) string {
	slug = strings.ToLower(strings.TrimSpace(slug))
	if slug != "" {
		return slug
	}
	var b strings.Builder
	lastDash := true
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		default:
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
		if b.Len() >= 48 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

// listOrgs returns every org membership of the authenticated user with the
// session's active org flagged.
func (s *Server) listOrgs(c *gin.Context) {
	user, _ := currentUser(c)
	orgs, err := s.Store.OrgsForUser(c.Request.Context(), user.ID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	for i := range orgs {
		orgs[i].Active = orgs[i].ID == user.OrgID
	}
	c.JSON(http.StatusOK, gin.H{"orgs": orgs})
}

type createOrgRequest struct {
	Slug string `json:"slug"`
	Name string `json:"name"`
}

// createOrg creates a new org owned by the caller. Existing owners may use
// it when KERN_ALLOW_ORG_CREATE is enabled (the default).
func (s *Server) createOrg(c *gin.Context) {
	user, _ := currentUser(c)
	if s.Cfg == nil || !s.Cfg.AllowOrgCreate {
		fail(c, http.StatusForbidden, "org_create_disabled", "organization creation is disabled")
		return
	}
	if user.Role != "owner" {
		fail(c, http.StatusForbidden, "forbidden", "only an owner can create an organization")
		return
	}
	var req createOrgRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", "name is required")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 128 {
		fail(c, http.StatusBadRequest, "invalid_name", "organization name is required and must be at most 128 characters")
		return
	}
	slug := normalizeOrgSlug(req.Slug, req.Name)
	if slug == "" || !orgSlugRe.MatchString(slug) {
		fail(c, http.StatusBadRequest, "invalid_slug", "slug must use lowercase letters, digits and hyphens (1-63 chars)")
		return
	}
	org, err := s.Store.CreateOrg(c.Request.Context(), user.ID, slug, req.Name)
	if err != nil {
		if errors.Is(err, store.ErrExists) {
			fail(c, http.StatusConflict, "duplicate_slug", "organization slug already exists")
			return
		}
		s.internalError(c, err)
		return
	}
	s.Store.Audit(c.Request.Context(), org.ID, &user.ID, "org.create", org.Slug)
	c.JSON(http.StatusCreated, gin.H{"org": org})
}

type switchOrgRequest struct {
	OrgID string `json:"org_id"`
	Slug  string `json:"slug"`
}

// switchOrg updates the browser session's active org after verifying the
// user is a member. Non-members get 404 to avoid an org-existence oracle.
func (s *Server) switchOrg(c *gin.Context) {
	user, _ := currentUser(c)
	if c.GetString(ctxAuthKind) != "session" {
		fail(c, http.StatusBadRequest, "session_required", "switching organizations requires a browser session")
		return
	}
	var req switchOrgRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", "org_id is required")
		return
	}
	orgs, err := s.Store.OrgsForUser(c.Request.Context(), user.ID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	var target *store.UserOrg
	if raw := strings.TrimSpace(req.OrgID); raw != "" {
		id, perr := uuid.Parse(raw)
		if perr != nil {
			fail(c, http.StatusBadRequest, "invalid_id", "org_id must be a uuid")
			return
		}
		for i := range orgs {
			if orgs[i].ID == id {
				target = &orgs[i]
				break
			}
		}
	} else if slug := strings.ToLower(strings.TrimSpace(req.Slug)); slug != "" {
		for i := range orgs {
			if orgs[i].Slug == slug {
				target = &orgs[i]
				break
			}
		}
	} else {
		fail(c, http.StatusBadRequest, "invalid_body", "org_id is required")
		return
	}
	if target == nil {
		fail(c, http.StatusNotFound, "not_found", "organization not found")
		return
	}
	cookie, err := c.Cookie(auth.SessionCookie)
	if err != nil || cookie == "" {
		fail(c, http.StatusUnauthorized, "unauthenticated", "session cookie required")
		return
	}
	updated, err := s.Store.SwitchSessionOrg(c.Request.Context(), auth.HashToken(cookie), target.ID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			fail(c, http.StatusNotFound, "not_found", "organization not found")
			return
		}
		s.internalError(c, err)
		return
	}
	target.Active = true
	s.Store.Audit(c.Request.Context(), updated.OrgID, &updated.ID, "org.switch", target.Slug)
	c.JSON(http.StatusOK, gin.H{"user": updated, "org": target})
}
