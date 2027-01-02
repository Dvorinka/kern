package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/config"
	"github.com/dvorinka/kern/internal/store"
)

func exerciseUser(kind, role string, scopes []string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set(ctxUser, store.User{Role: role})
		c.Set(ctxAuthKind, kind)
		c.Set(ctxAPIScopes, scopes)
		c.Next()
	}
}

func TestRequireRole(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := &Server{Cfg: &config.Config{}}
	for _, tc := range []struct {
		role string
		want int
	}{
		{"owner", http.StatusOK},
		{"admin", http.StatusOK},
		{"member", http.StatusForbidden},
		{"", http.StatusForbidden},
	} {
		r := gin.New()
		r.GET("/x", exerciseUser("session", tc.role, nil), s.requireRole("admin"),
			func(c *gin.Context) { c.Status(http.StatusOK) })
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
		if w.Code != tc.want {
			t.Fatalf("role %q: got %d want %d", tc.role, w.Code, tc.want)
		}
	}
}

func TestRequireScope(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := &Server{Cfg: &config.Config{}}
	for _, tc := range []struct {
		name   string
		kind   string
		scopes []string
		min    string
		want   int
	}{
		{"session passes any level", "session", nil, "admin", http.StatusOK},
		{"read token reads", "api_token", []string{"read"}, "read", http.StatusOK},
		{"read token cannot write", "api_token", []string{"read"}, "write", http.StatusForbidden},
		{"write token cannot admin", "api_token", []string{"write"}, "admin", http.StatusForbidden},
		{"admin token does all", "api_token", []string{"admin"}, "admin", http.StatusOK},
		{"multi-scope picks highest", "api_token", []string{"read", "admin"}, "write", http.StatusOK},
		{"empty scopes fail", "api_token", nil, "read", http.StatusForbidden},
	} {
		r := gin.New()
		r.GET("/x", exerciseUser(tc.kind, "owner", tc.scopes), s.requireScope(tc.min),
			func(c *gin.Context) { c.Status(http.StatusOK) })
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
		if w.Code != tc.want {
			t.Fatalf("%s: got %d want %d", tc.name, w.Code, tc.want)
		}
	}
}

// A dead store must not report as invalid credentials: ErrNotFound is a
// 401, any other lookup failure is a 500 (CT908's full-disk outage flattened
// every lookup error to invalid_token, taking the whole fleet offline).
func TestAuthLookupErrorMapping(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := &Server{Cfg: &config.Config{}, Log: zap.NewNop()}
	for _, tc := range []struct {
		name string
		err  error
		want int
		body string
	}{
		{"missing credential is 401", store.ErrNotFound, http.StatusUnauthorized, "invalid_token"},
		{"store failure is 500", errors.New("disk full"), http.StatusInternalServerError, "internal"},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/x", nil)
		s.authLookup(c, tc.err, "token is invalid")
		if w.Code != tc.want || !strings.Contains(w.Body.String(), tc.body) {
			t.Fatalf("%s: got %d %q", tc.name, w.Code, w.Body.String())
		}
	}
}

func TestSecurityHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := &Server{Cfg: &config.Config{}}
	r := gin.New()
	r.Use(s.securityHeaders())
	r.GET("/x", func(c *gin.Context) { c.Status(http.StatusOK) })
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
	for _, h := range []string{
		"X-Content-Type-Options", "X-Frame-Options", "Referrer-Policy", "Content-Security-Policy",
	} {
		if w.Header().Get(h) == "" {
			t.Fatalf("missing header %s", h)
		}
	}
	csp := w.Header().Get("Content-Security-Policy")
	for _, forbidden := range []string{
		"cloudflareinsights.com", "fonts.googleapis.com", "fonts.gstatic.com", "nominatim.openstreetmap.org",
	} {
		if strings.Contains(csp, forbidden) {
			t.Fatalf("default CSP must not allow %s: %s", forbidden, csp)
		}
	}
	if !strings.Contains(csp, "font-src 'self' data:;") ||
		!strings.Contains(csp, "connect-src 'self';") {
		t.Fatalf("CSP must keep fonts/connect same-origin: %s", csp)
	}

	enabled := &Server{Cfg: &config.Config{CSPCloudflareInsights: true}}
	r2 := gin.New()
	r2.Use(enabled.securityHeaders())
	r2.GET("/x", func(c *gin.Context) { c.Status(http.StatusOK) })
	w2 := httptest.NewRecorder()
	r2.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/x", nil))
	if got := w2.Header().Get("Content-Security-Policy"); !strings.Contains(got, "script-src 'self' https://static.cloudflareinsights.com;") {
		t.Fatalf("configured CSP should allow Cloudflare Insights: %s", got)
	}
	if w.Header().Get("Strict-Transport-Security") != "" {
		t.Fatal("dev response must not emit HSTS")
	}

	prodHTTP := &Server{Cfg: &config.Config{Env: "production", PublicBaseURL: "http://ci.example.test"}}
	r3 := gin.New()
	r3.Use(prodHTTP.securityHeaders())
	r3.GET("/x", func(c *gin.Context) { c.Status(http.StatusOK) })
	w3 := httptest.NewRecorder()
	r3.ServeHTTP(w3, httptest.NewRequest(http.MethodGet, "/x", nil))
	if w3.Header().Get("Strict-Transport-Security") != "" {
		t.Fatal("HTTP production response must not emit HSTS")
	}

	prodHTTPS := &Server{Cfg: &config.Config{Env: "production", PublicBaseURL: "https://ci.example.test"}}
	r4 := gin.New()
	r4.Use(prodHTTPS.securityHeaders())
	r4.GET("/x", func(c *gin.Context) { c.Status(http.StatusOK) })
	w4 := httptest.NewRecorder()
	r4.ServeHTTP(w4, httptest.NewRequest(http.MethodGet, "/x", nil))
	if got := w4.Header().Get("Strict-Transport-Security"); got != "max-age=31536000; includeSubDomains" {
		t.Fatalf("HTTPS production HSTS = %q", got)
	}
}
