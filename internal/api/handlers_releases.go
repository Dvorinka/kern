package api

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// listProjectReleases returns one project's releases ledger, scoped to the
// caller's org through the project slug lookup.
func (s *Server) listProjectReleases(c *gin.Context) {
	p, ok := s.projectFromParam(c)
	if !ok {
		return
	}
	rows, err := s.Store.Releases(c.Request.Context(), p.OrgID, &p.ID,
		parseInt(c.DefaultQuery("limit", "200"), 200))
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"releases": rows})
}

// listReleases returns the org-wide releases ledger, optionally filtered by
// ?project=<slug>. Read scope is enough — releases are webhook-recorded.
func (s *Server) listReleases(c *gin.Context) {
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
	rows, err := s.Store.Releases(c.Request.Context(), user.OrgID, projectID,
		parseInt(c.DefaultQuery("limit", "200"), 200))
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"releases": rows})
}
