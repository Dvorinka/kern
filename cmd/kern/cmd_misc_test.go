package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestNewOperatorCLICommandsAgainstMock(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("KERN_SERVER", "")
	t.Setenv("KERN_URL", "")
	t.Setenv("KERN_TOKEN", "")
	t.Setenv("KERN_PROJECT", "")
	t.Setenv("KERN_CONTEXT", "")

	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/orgs" && r.Method == "GET":
			_, _ = w.Write([]byte(`{"orgs":[{"id":"o1","slug":"acme","name":"Acme","role":"owner","active":true}]}`))
		case r.URL.Path == "/api/v1/orgs" && r.Method == "POST":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"org":{"id":"o2","slug":"beta","name":"Beta"}}`))
		case r.URL.Path == "/api/v1/members" && r.Method == "GET":
			_, _ = w.Write([]byte(`{"members":[{"id":"m1","email":"a@b.c","name":"A","role":"admin"}]}`))
		case r.URL.Path == "/api/v1/members" && r.Method == "POST":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"member":{"id":"m2"}}`))
		case r.URL.Path == "/api/v1/members/m1" && r.Method == "PATCH":
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/api/v1/members/m1" && r.Method == "DELETE":
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/api/v1/auth/sessions" && r.Method == "GET":
			_, _ = w.Write([]byte(`{"sessions":[{"id":"s1","created_at":"2026-12-26T00:00:00Z","expires_at":"2026-12-27T00:00:00Z","current":true}]}`))
		case r.URL.Path == "/api/v1/auth/sessions/s1" && r.Method == "DELETE":
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/api/v1/auth/sessions/revoke-others":
			_, _ = w.Write([]byte(`{"revoked":2}`))
		case r.URL.Path == "/api/v1/audit":
			_, _ = w.Write([]byte(`{"events":[{"action":"mcp.control_run","target":"control_run:cancel","actor":"a@b.c","created_at":"2026-12-26T00:00:00Z","metadata":{"token_id":"t1"}}]}`))
		case r.URL.Path == "/api/v1/audit/export":
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write([]byte("{\"action\":\"one\"}\n{\"action\":\"two\"}\n"))
		case r.URL.Path == "/api/v1/webhooks/deliveries":
			_, _ = w.Write([]byte(`{"deliveries":[{"id":"d1","event":"push","status":"processed","received_at":"2026-12-26T00:00:00Z"}]}`))
		case strings.HasPrefix(r.URL.Path, "/api/v1/webhooks/deliveries/"):
			_, _ = w.Write([]byte(`{"delivery":{"id":"d1","event":"push","status":"processed"}}`))
		case r.URL.Path == "/api/v1/notifications/deliveries":
			_, _ = w.Write([]byte(`{"deliveries":[{"id":"n1","event":"run.failure","attempts":1}]}`))
		case r.URL.Path == "/api/v1/notifications":
			_, _ = w.Write([]byte(`{"notifications":[{"id":"k1","kind":"run_failure","title":"failed","detail":"x"}]}`))
		case r.URL.Path == "/api/v1/usage":
			_, _ = w.Write([]byte(`{"days":30,"usage":{"totals":{"billable_minutes":5}},"hosted_equiv_usd":0.03}`))
		case r.URL.Path == "/api/v1/github-app/status":
			_, _ = w.Write([]byte(`{"apps":[{"id":"a1","slug":"kern-ci","name":"kern-ci"}]}`))
		case strings.HasPrefix(r.URL.Path, "/api/v1/github-app/"):
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.URL.Path == "/api/v1/jobs/j1/previews" && r.Method == "POST":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"preview":{"id":"p1","port":8080},"url":"https://p.example"}`))
		case r.URL.Path == "/api/v1/jobs/j1/previews" && r.Method == "GET":
			_, _ = w.Write([]byte(`{"previews":[{"id":"p1","port":8080,"state":"live"}]}`))
		case strings.HasPrefix(r.URL.Path, "/api/v1/previews/"):
			_, _ = w.Write([]byte(`{"ok":true}`))
		case strings.HasPrefix(r.URL.Path, "/api/v1/steps/") && strings.HasSuffix(r.URL.Path, "/summary"):
			_, _ = w.Write([]byte(`{"text":"# summary line"}`))
		case r.URL.Path == "/api/v1/metrics":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("kern_runs_total 1\n"))
		case r.URL.Path == "/api/v1/runs/jobs":
			_, _ = w.Write([]byte(`{"jobs":{"r1":[{"name":"build","status":"completed","conclusion":"success"}]}}`))
		case r.URL.Path == "/api/v1/runs/day-counts":
			_, _ = w.Write([]byte(`{"days":[{"day":"2026-12-26","project":"demo","total":2,"failed":1}]}`))
		case r.URL.Path == "/api/v1/jobs":
			_, _ = w.Write([]byte(`{"jobs":[{"id":"j1","name":"build","status":"queued","queue_reason":"no runner"}]}`))
		case strings.HasSuffix(r.URL.Path, "/tests"):
			_, _ = w.Write([]byte(`{"tests":[{"name":"TestX","status":"pass","job_key":"build","flaky":false}],"summary":{"total":1}}`))
		case r.URL.Path == "/api/v1/runs/clear-cancelled":
			_, _ = w.Write([]byte(`{"cleared":3}`))
		case r.URL.Path == "/api/v1/projects/demo/workflows" && r.Method == "GET":
			_, _ = w.Write([]byte(`{"workflows":[{"id":"w1","path":".github/workflows/ci.yml","name":"CI"}]}`))
		case r.URL.Path == "/api/v1/projects/demo/workflows/w1" && r.Method == "PATCH":
			_, _ = w.Write([]byte(`{"workflow":{"id":"w1","path":".github/workflows/ci.yml","name":"CI","disabled":true}}`))
		case r.URL.Path == "/api/v1/projects/demo/source" && r.Method == "PUT":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"bundle_ref":"sources/x","size_bytes":3,"sha256":"abc"}`))
		case r.URL.Path == "/api/v1/projects/demo/source/resolve":
			_, _ = w.Write([]byte(`{"bundle_ref":"sources/x","size_bytes":3,"deduped":true}`))
		case r.URL.Path == "/api/v1/runners":
			_, _ = w.Write([]byte(`{"runners":[{"id":"r1","name":"r1","status":"online","labels":["linux"]}]}`))
		case r.URL.Path == "/api/v1/instance/map":
			_, _ = w.Write([]byte(`{"runners":[{"name":"r1","status":"online","city":"Paris","country":"FR","lat":48.8,"lng":2.3}]}`))
		case r.URL.Path == "/api/v1/instance/geo":
			_, _ = w.Write([]byte(`{"ok":true,"source":"manual"}`))
		case strings.HasSuffix(r.URL.Path, "/geo"):
			_, _ = w.Write([]byte(`{"ok":true,"geo_source":"manual"}`))
		case r.URL.Path == "/api/v1/instance/update":
			_, _ = w.Write([]byte(`{"available":false,"current":"dev","latest":"v1.0.0"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := &cli{server: srv.URL, token: "kern_test", json: true, cfg: loadConfig()}
	ctx := context.Background()
	if err := c.cmdOrgs(ctx, []string{"list"}); err != nil {
		t.Fatalf("orgs list: %v", err)
	}
	if err := c.cmdOrgs(ctx, []string{"create", "--slug", "beta", "--name", "Beta"}); err != nil {
		t.Fatalf("orgs create: %v", err)
	}
	if err := c.cmdMembers(ctx, []string{"list"}); err != nil {
		t.Fatalf("members list: %v", err)
	}
	if err := c.cmdMembers(ctx, []string{"create", "--email", "a@b.c", "--name", "A", "--password", "password1", "--role", "admin"}); err != nil {
		t.Fatalf("members create: %v", err)
	}
	if err := c.cmdMembers(ctx, []string{"update", "m1", "--role", "owner"}); err != nil {
		t.Fatalf("members update: %v", err)
	}
	if err := c.cmdMembers(ctx, []string{"delete", "m1"}); err == nil {
		t.Fatal("members delete without --yes should fail")
	}
	if err := c.cmdMembers(ctx, []string{"delete", "m1", "--yes"}); err != nil {
		t.Fatalf("members delete --yes: %v", err)
	}
	if err := c.cmdSessions(ctx, []string{"list"}); err != nil {
		t.Fatalf("sessions list: %v", err)
	}
	if err := c.cmdSessions(ctx, []string{"revoke", "s1"}); err == nil {
		t.Fatal("sessions revoke without --yes should fail")
	}
	if err := c.cmdSessions(ctx, []string{"revoke-others", "--yes"}); err != nil {
		t.Fatalf("sessions revoke-others: %v", err)
	}
	if err := c.cmdAudit(ctx, []string{"list"}); err != nil {
		t.Fatalf("audit list: %v", err)
	}
	outFile := filepath.Join(t.TempDir(), "audit.jsonl")
	if err := c.cmdAudit(ctx, []string{"export", "--out", outFile}); err != nil {
		t.Fatalf("audit export: %v", err)
	}
	if data, err := os.ReadFile(outFile); err != nil || !strings.Contains(string(data), `"one"`) {
		t.Fatalf("audit export file = %q (%v)", data, err)
	}
	for _, args := range [][]string{
		{"webhooks"}, {"webhook", "d1"}, {"notifications"},
	} {
		if err := c.cmdDeliveries(ctx, args); err != nil {
			t.Fatalf("deliveries %v: %v", args, err)
		}
	}
	if err := c.cmdNotifications(ctx, []string{"list"}); err != nil {
		t.Fatalf("notifications: %v", err)
	}
	if err := c.cmdUsage(ctx, nil); err != nil {
		t.Fatalf("usage: %v", err)
	}
	if err := c.cmdGithubApp(ctx, []string{"status"}); err != nil {
		t.Fatalf("github-app status: %v", err)
	}
	if err := c.cmdGithubApp(ctx, []string{"disconnect", "a1"}); err == nil {
		t.Fatal("github-app disconnect without --yes should fail")
	}
	if err := c.cmdPreviews(ctx, []string{"create", "j1", "--port", "8080"}); err != nil {
		t.Fatalf("previews create: %v", err)
	}
	if err := c.cmdPreviews(ctx, []string{"list", "j1"}); err != nil {
		t.Fatalf("previews list: %v", err)
	}
	if err := c.cmdPreviews(ctx, []string{"revoke", "p1", "--yes"}); err != nil {
		t.Fatalf("previews revoke: %v", err)
	}
	if err := c.cmdSteps(ctx, []string{"summary", "s1"}); err != nil {
		t.Fatalf("steps summary: %v", err)
	}
	if err := c.cmdMetrics(ctx, nil); err != nil {
		t.Fatalf("metrics: %v", err)
	}
	for _, args := range [][]string{
		{"jobs", "r1"}, {"counts", "--project", "demo"}, {"queued"}, {"tests", "r1"},
		{"clear-cancelled", "--yes"},
	} {
		if err := c.cmdRuns(ctx, args); err != nil {
			t.Fatalf("runs %v: %v", args, err)
		}
	}
	if err := c.cmdProjects(ctx, []string{"disable", "demo", "CI", "--yes"}); err != nil {
		t.Fatalf("projects disable: %v", err)
	}
	bundle := filepath.Join(t.TempDir(), "src.tar.gz")
	if err := os.WriteFile(bundle, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.cmdProjects(ctx, []string{"source", "upload", "demo", bundle}); err != nil {
		t.Fatalf("projects source upload: %v", err)
	}
	if err := c.cmdProjects(ctx, []string{"source", "resolve", "demo", "--sha256", strings.Repeat("a", 64)}); err != nil {
		t.Fatalf("projects source resolve: %v", err)
	}
	for _, args := range [][]string{
		{"map"},
		{"control-geo", "--auto"},
		{"geo", "r1", "--lat", "48.8", "--lng", "2.3", "--city", "Paris", "--country", "FR"},
	} {
		if err := c.cmdRunners(ctx, args); err != nil {
			t.Fatalf("runners %v: %v", args, err)
		}
	}
	if err := c.cmdUpgrade(ctx, []string{"--check"}); err != nil {
		t.Fatalf("upgrade --check: %v", err)
	}
	mu.Lock()
	joined := strings.Join(calls, "\n")
	mu.Unlock()
	for _, want := range []string{
		"GET /api/v1/orgs", "POST /api/v1/orgs", "PATCH /api/v1/members/m1", "DELETE /api/v1/members/m1",
		"GET /api/v1/audit/export", "GET /api/v1/webhooks/deliveries/d1", "POST /api/v1/runs/clear-cancelled?",
		"PATCH /api/v1/projects/demo/workflows/w1", "PUT /api/v1/projects/demo/source?",
		"PATCH /api/v1/runners/r1/geo", "PATCH /api/v1/instance/geo", "GET /api/v1/instance/update",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected HTTP call %q in calls:\n%s", want, joined)
		}
	}
}
