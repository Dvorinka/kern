package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestDeploymentsPromoteAndRollbackCLI(t *testing.T) {
	t.Setenv("KERN_SERVER", "")
	t.Setenv("KERN_URL", "")
	t.Setenv("KERN_TOKEN", "")
	t.Setenv("KERN_PROJECT", "")
	t.Setenv("KERN_CONTEXT", "")

	type captured struct {
		method string
		path   string
		query  string
		body   map[string]any
	}
	var calls []captured
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		calls = append(calls, captured{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, body: body})
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/projects/demo/environments/prod/promote":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"run":{"id":"run-promote","run_number":7,"sha":"abc123","ref":"refs/heads/main"}}`))
		case "/api/v1/deployments/dep-1/rollback":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"run":{"id":"run-rollback","run_number":8,"sha":"abc123","ref":"refs/heads/main"}}`))
		case "/api/v1/deployments":
			_, _ = w.Write([]byte(`{"deployments":[` +
				`{"id":"dep-1","environment_name":"prod","status":"success","sha":"abc123","job_name":"deploy","run_number":7,"project_slug":"demo","ref":"refs/heads/main","approvals":[],"required_approvals":1,"created_at":"2026-12-24T00:00:00Z","promoted_from_env":"staging","health_status":"healthy","health_detail":"HTTP 200"},` +
				`{"id":"dep-2","environment_name":"staging","status":"failed","sha":"def456","job_name":"stage","run_number":6,"project_slug":"demo","ref":"refs/heads/main","approvals":[],"required_approvals":0,"created_at":"2026-12-23T00:00:00Z","rollback_of":"dep-1"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := &cli{server: srv.URL, token: "kern_test", project: "demo", json: true, cfg: loadConfig()}
	ctx := context.Background()

	if err := c.cmdDeployments(ctx, []string{"promote", "staging", "prod", "--sha", "abc123", "--health-url", "https://status.example/health", "--yes"}); err != nil {
		t.Fatalf("promote: %v", err)
	}
	if err := c.cmdDeployments(ctx, []string{"rollback", "dep-1", "--health-url", "https://status.example/health", "--yes"}); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if err := c.cmdDeployments(ctx, []string{"list", "--project", "demo", "--env", "prod"}); err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(calls) != 3 {
		t.Fatalf("calls = %d, want 3: %+v", len(calls), calls)
	}
	if calls[0].method != http.MethodPost || calls[0].path != "/api/v1/projects/demo/environments/prod/promote" {
		t.Fatalf("promote call = %+v", calls[0])
	}
	if calls[0].body["from_env"] != "staging" || calls[0].body["sha"] != "abc123" || calls[0].body["health_url"] != "https://status.example/health" {
		t.Fatalf("promote body = %v", calls[0].body)
	}
	if calls[1].method != http.MethodPost || calls[1].path != "/api/v1/deployments/dep-1/rollback" {
		t.Fatalf("rollback call = %+v", calls[1])
	}
	if calls[1].body["health_url"] != "https://status.example/health" {
		t.Fatalf("rollback body = %v", calls[1].body)
	}
	if calls[2].method != http.MethodGet || calls[2].path != "/api/v1/deployments" || !strings.Contains(calls[2].query, "project=demo") {
		t.Fatalf("list call = %+v", calls[2])
	}

	// Missing environments fail locally before any HTTP call.
	if err := c.cmdDeployments(ctx, []string{"promote", "staging"}); err == nil {
		t.Fatal("promote with one env should fail")
	}
	if len(calls) != 3 {
		t.Fatalf("invalid promote made HTTP calls: %+v", calls)
	}
}

func TestDeploymentsListTimelineOutput(t *testing.T) {
	t.Setenv("KERN_SERVER", "")
	t.Setenv("KERN_URL", "")
	t.Setenv("KERN_TOKEN", "")
	t.Setenv("KERN_PROJECT", "")
	t.Setenv("KERN_CONTEXT", "")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/deployments" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"deployments":[` +
			`{"id":"dep-1","environment_name":"prod","status":"success","sha":"abc123","job_name":"deploy","run_number":7,"project_slug":"demo","ref":"refs/heads/main","approvals":[],"required_approvals":1,"created_at":"2026-12-24T00:00:00Z","promoted_from_env":"staging","health_status":"healthy"},` +
			`{"id":"dep-2","environment_name":"staging","status":"failed","sha":"def456","job_name":"stage","run_number":6,"project_slug":"demo","ref":"refs/heads/main","approvals":[],"required_approvals":0,"created_at":"2026-12-23T00:00:00Z","rollback_of":"dep-1"}]}`))
	}))
	defer srv.Close()

	capStdout := func(fn func() error) (string, error) {
		old := os.Stdout
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stdout = w
		fnErr := fn()
		_ = w.Close()
		os.Stdout = old
		out, _ := io.ReadAll(r)
		_ = r.Close()
		return string(out), fnErr
	}

	c := &cli{server: srv.URL, token: "kern_test", project: "demo", cfg: loadConfig()}
	out, err := capStdout(func() error {
		return c.cmdDeployments(context.Background(), []string{"history", "--env", "prod"})
	})
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if !strings.Contains(out, "TIMELINE") || !strings.Contains(out, "HEALTH") || !strings.Contains(out, "from staging") || !strings.Contains(out, "dep-1") {
		t.Fatalf("history table missing timeline columns/rows:\n%s", out)
	}
	if strings.Contains(out, "staging\tfailed") {
		t.Fatalf("env filter did not drop staging row:\n%s", out)
	}
}
