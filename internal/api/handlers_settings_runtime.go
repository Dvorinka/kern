package api

import (
	"net/http"
	"os"

	"github.com/gin-gonic/gin"

	"github.com/dvorinka/kern/internal/settings"
)

func (s *Server) settingsResolver() *settings.Resolver {
	return settings.NewResolver(os.LookupEnv, 0)
}

func (s *Server) getSettingsSchema(c *gin.Context) {
	resolved := s.settingsResolver().Resolve(nil, nil, false)
	c.JSON(http.StatusOK, gin.H{
		"groups":   settings.Groups(),
		"settings": resolved,
	})
}
