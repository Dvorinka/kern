package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/workflows"
)

func TestCleanGrantList(t *testing.T) {
	got, err := cleanGrantList("project", []string{" Runway ", "runway", "other"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "runway" || got[1] != "other" {
		t.Fatalf("got %v", got)
	}
	if _, err := cleanGrantList("label", []string{"pool a"}, false); err == nil {
		t.Fatal("space in a label was accepted")
	}
	long := make([]string, 33)
	for i := range long {
		long[i] = "x"
	}
	if _, err := cleanGrantList("project", long, true); err == nil {
		t.Fatal("33 projects was accepted")
	}
}

func TestNarrowList(t *testing.T) {
	if err := narrowList("project", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := narrowList("project", []string{"a"}, nil); err == nil {
		t.Fatal("scoped parent minted an unrestricted child")
	}
	if err := narrowList("project", []string{"a"}, []string{"a", "b"}); err == nil {
		t.Fatal("child widened the grant")
	}
	if err := narrowList("label", []string{"pool-a", "linux"}, []string{"pool-a"}); err != nil {
		t.Fatal(err)
	}
}

func TestRunsOnDenial(t *testing.T) {
	if runsOnDenial(nil, nil) != "" {
		t.Fatal("unrestricted token denied a plan")
	}
	ok := []workflows.JobPlan{{Key: "build", RunsOn: []string{"pool-a", "linux"}}}
	if msg := runsOnDenial([]string{"pool-a", "linux", "docker"}, ok); msg != "" {
		t.Fatal(msg)
	}
	if msg := runsOnDenial([]string{"pool-a"}, ok); msg == "" {
		t.Fatal("label outside the pool was allowed")
	}
	if msg := runsOnDenial([]string{"pool-a"}, []workflows.JobPlan{{Key: "build"}}); msg == "" {
		t.Fatal("empty runs-on was allowed")
	}
}

func TestGrantRestrictedIncludesPRAndLabelCap(t *testing.T) {
	user := store.User{ID: uuid.New(), OrgID: uuid.New(), Role: "owner"}
	for _, tc := range []struct {
		name           string
		c              *gin.Context
		wantRestricted bool
	}{
		{"PR only", mcpGrantContext(user, nil, nil, []string{"read"}, 0, 7, uuid.New()), true},
		{"label only", mcpGrantContext(user, nil, []string{"linux"}, []string{"read"}, 0, 0, uuid.New()), true},
		{"cap only", mcpGrantContext(user, nil, nil, []string{"read"}, 2, 0, uuid.New()), true},
		{"unrestricted", mcpGrantContext(user, nil, nil, []string{"read"}, 0, 0, uuid.New()), false},
	} {
		if got := grantRestricted(tc.c); got != tc.wantRestricted {
			t.Errorf("%s grantRestricted = %v, want %v", tc.name, got, tc.wantRestricted)
		}
	}
	// REST constrainGrant refuses PR-only tokens outside the narrow PR route
	// set before any handler runs, while the PR MCP route passes the surface.
	pr := mcpGrantContext(user, nil, nil, []string{"read"}, 0, 9, uuid.New())
	for _, path := range []string{"/api/v1/secrets", "/api/v1/runners", "/api/v1/settings"} {
		gin.SetMode(gin.TestMode)
		r := gin.New()
		r.Use(func(c *gin.Context) {
			c.Set(ctxAuthKind, "api_token")
			c.Set(ctxTokenPR, 9)
			c.Set(ctxAPIScopes, []string{"read"})
			c.Set(ctxUser, user)
			c.Set(ctxTokenID, uuid.New())
			c.Next()
		})
		next := false
		r.GET(path, (&Server{}).constrainGrant(), func(c *gin.Context) {
			next = true
			c.Status(http.StatusOK)
		})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusForbidden || next {
			t.Errorf("PR token %s = %d next=%v, want 403 without handler", path, w.Code, next)
		}
	}
	if err := (&Server{}).mcpToolAllowed(pr, "get_run", "", map[string]json.RawMessage{}); err != nil && strings.Contains(err.Error(), "pull request #9") {
		t.Fatalf("PR MCP route rejected at surface: %v", err)
	}
}

func TestNarrowTokenMintSharedRules(t *testing.T) {
	user := store.User{ID: uuid.New(), OrgID: uuid.New(), Role: "admin"}
	c := mcpGrantContext(user, []string{"herald"}, []string{"linux"}, []string{"read", "write"}, 2, 0, uuid.New())
	if err := narrowTokenMint(c, user, []string{"read"}, []string{"herald"}, []string{"linux"}, 2); err != nil {
		t.Fatalf("valid narrowed mint denied: %v", err)
	}
	for _, tc := range []struct {
		name     string
		scopes   []string
		projects []string
		labels   []string
		cap      int
		want     string
	}{
		{"unlimited", []string{"read"}, []string{"herald"}, []string{"linux"}, 0, "unlimited job cap"},
		{"higher", []string{"read"}, []string{"herald"}, []string{"linux"}, 3, "higher or unlimited"},
		{"wider scope", []string{"read", "write", "admin"}, []string{"herald"}, []string{"linux"}, 2, "broader scope"},
		{"wider project", []string{"read"}, []string{"other"}, []string{"linux"}, 2, "outside this token's grant"},
		{"wider label", []string{"read"}, []string{"herald"}, []string{"macos"}, 2, "outside this token's grant"},
		{"bad scope", []string{"root"}, []string{"herald"}, []string{"linux"}, 2, "scopes must be"},
		{"bad cap", []string{"read"}, []string{"herald"}, []string{"linux"}, 129, "max_concurrent must be"},
	} {
		err := narrowTokenMint(c, user, tc.scopes, tc.projects, tc.labels, tc.cap)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err=%v want %q", tc.name, err, tc.want)
		}
	}
	// Member/admin role ceiling applies before token grants.
	member := store.User{ID: uuid.New(), OrgID: user.OrgID, Role: "member"}
	mc := mcpGrantContext(member, nil, nil, []string{"read", "write", "admin"}, 0, 0, uuid.New())
	if err := narrowTokenMint(mc, member, []string{"admin"}, nil, nil, 0); err == nil || !strings.Contains(err.Error(), "only org admins") {
		t.Fatalf("member admin-scope mint error = %v", err)
	}
}

func TestGrantRouteAllowed(t *testing.T) {
	if !grantRouteAllowed("/api/v1/projects/:project/runs") {
		t.Fatal("project dispatch route denied")
	}
	if !grantRouteAllowed("/api/v1/runs/:id/cancel") {
		t.Fatal("cancel denied")
	}
	if !grantRouteAllowed("/api/v1/jobs/:id/previews") || !grantRouteAllowed("/api/v1/previews/:id") {
		t.Fatal("preview routes denied to project-scoped tokens")
	}
	// MCP and log search are allowed — their handlers re-check the project
	// grant inside the tool call / query params.
	if !grantRouteAllowed("/api/v1/mcp") || !grantRouteAllowed("/api/v1/logs/search") {
		t.Fatal("mcp/log-search denied to scoped tokens")
	}
	if grantRouteAllowed("/api/v1/secrets") || grantRouteAllowed("") {
		t.Fatal("org-wide route allowed")
	}
}
