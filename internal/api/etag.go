package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// writeCachedJSON serializes payload once, adds a strong ETag and conditional
// revalidation for read-write polling endpoints. It never overrides a handler's
// Cache-Control (no-store responses stay uncached and carry no ETag) and keeps
// auth-sensitive responses private and varied by credential headers.
func writeCachedJSON(c *gin.Context, status int, payload any) {
	headers := c.Writer.Header()
	cc := strings.ToLower(headers.Get("Cache-Control"))
	if strings.Contains(cc, "no-store") {
		c.JSON(status, payload)
		return
	}
	data, err := json.Marshal(payload)
	if err != nil {
		c.JSON(status, payload)
		return
	}
	sum := sha256.Sum256(data)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	if headers.Get("Cache-Control") == "" {
		c.Header("Cache-Control", "private, no-cache")
	}
	if headers.Get("Vary") == "" {
		c.Header("Vary", "Cookie, Authorization")
	}
	c.Header("ETag", etag)
	if etagMatches(c.GetHeader("If-None-Match"), etag) {
		c.Status(http.StatusNotModified)
		return
	}
	if c.Request.Method == http.MethodHead {
		c.Status(status)
		return
	}
	c.Data(status, "application/json; charset=utf-8", data)
}

func etagMatches(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		v := strings.TrimSpace(part)
		v = strings.TrimPrefix(v, "W/")
		if v == "*" || v == etag {
			return true
		}
	}
	return false
}
