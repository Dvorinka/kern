package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// TestRuntimeSettingsCLI covers the `kern settings ... --scope runtime`
// surface (and the sync/diff/schema subcommands) against a stub API: value
// plumbing, dry-run, the --yes gate for writes that rewrite the managed env
// file, bootstrap-only refusal, and secret positional-value refusal.
func TestRuntimeSettingsCLI(t *testing.T) {
	var mu sync.Mutex
	var calls []recordedCall
	record := func(r *http.Request, body map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, recordedCall{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: body})
	}
	callsMatching := func(method, path string) []recordedCall {
		mu.Lock()
		defer mu.Unlock()
		var out []recordedCall
		for _, c := range calls {
			if c.Method == method && c.Path == path {
				out = append(out, c)
			}
		}
		return out
	}

	runtimeBody := `{"groups":[{"id":"general","label":"General"}],"settings":[` +
		`{"key":"default_image","env_var":"KERN_DEFAULT_IMAGE","group":"general","label":"Default job image","type":"string","default":"ubuntu:24.04","value":"ubuntu:22.04","source":"override","hot_reload":true,"revision":3},` +
		`{"key":"database_url","env_var":"KERN_DATABASE_URL","group":"bootstrap","label":"Database URL","type":"secret","secret":true,"bootstrap_only":true,"source":"default"}` +
		`],"env_sync":{"status":"synced","path":"/tmp/kern.env","drifted":["default_image"]},"env_file_configured":true}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		switch {
		case r.URL.Path == "/api/v1/settings/runtime" && r.Method == http.MethodGet:
			record(r, nil)
			_, _ = w.Write([]byte(runtimeBody))
		case r.URL.Path == "/api/v1/settings/schema" && r.Method == http.MethodGet:
			record(r, nil)
			_, _ = w.Write([]byte(`{"groups":[{"id":"general","label":"General"}],"settings":[{"key":"default_image","env_var":"KERN_DEFAULT_IMAGE","group":"general","type":"string","default":"ubuntu:24.04","hot_reload":true}]}`))
		case r.URL.Path == "/api/v1/settings/runtime" && r.Method == http.MethodPatch:
			record(r, body)
			if body["dry_run"] == true {
				_, _ = w.Write([]byte(`{"dry_run":true,"changes":[{"key":"default_image","env_var":"KERN_DEFAULT_IMAGE","value":"ubuntu:24.04"}],"restart_required":[]}`))
				return
			}
			_, _ = w.Write([]byte(`{"settings":[],"changes":[],"restart_required":["github_token"],"env_sync":{"status":"synced","path":"/tmp/kern.env","updated":["KERN_DEFAULT_IMAGE"]}}`))
		case strings.HasPrefix(r.URL.Path, "/api/v1/settings/runtime/") && r.Method == http.MethodDelete:
			record(r, nil)
			_, _ = w.Write([]byte(`{"unset":"default_image","restart_required":[],"env_sync":{"status":"synced","path":"/tmp/kern.env","removed":["KERN_DEFAULT_IMAGE"]}}`))
		case r.URL.Path == "/api/v1/settings/runtime/sync" && r.Method == http.MethodPost:
			record(r, nil)
			_, _ = w.Write([]byte(`{"env_sync":{"status":"synced","path":"/tmp/kern.env","updated":["KERN_DEFAULT_IMAGE"],"backup":"/tmp/kern.env.bak.1"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := &cli{server: srv.URL, token: "kern_test", json: true, cfg: loadConfig()}
	ctx := context.Background()

	// Read paths.
	for _, sub := range []string{"list", "get", "keys", "diff", "schema"} {
		if err := c.cmdSettings(ctx, []string{sub, "--scope", "runtime"}); err != nil {
			t.Fatalf("settings %s --scope runtime: %v", sub, err)
		}
	}
	// sync/diff/schema also work without the explicit scope.
	if err := c.cmdSettings(ctx, []string{"schema"}); err != nil {
		t.Fatalf("settings schema: %v", err)
	}
	if got := len(callsMatching(http.MethodGet, "/api/v1/settings/schema")); got != 2 {
		t.Fatalf("schema GET calls = %d, want 2", got)
	}

	// set: value plumbing and --dry-run passthrough.
	if err := c.cmdSettings(ctx, []string{"set", "--scope", "runtime", "default_image", "ubuntu:24.04"}); err != nil {
		t.Fatalf("settings set --scope runtime: %v", err)
	}
	if err := c.cmdSettings(ctx, []string{"set", "--scope", "runtime", "default_image", "ubuntu:24.04", "--dry-run"}); err != nil {
		t.Fatalf("settings set --scope runtime --dry-run: %v", err)
	}
	patches := callsMatching(http.MethodPatch, "/api/v1/settings/runtime")
	if len(patches) != 2 {
		t.Fatalf("PATCH calls = %d, want 2", len(patches))
	}
	values, _ := patches[0].Body["values"].(map[string]any)
	if values["default_image"] != "ubuntu:24.04" {
		t.Fatalf("PATCH values = %v", patches[0].Body)
	}
	if patches[0].Body["dry_run"] != nil {
		t.Fatalf("plain set sent dry_run: %v", patches[0].Body)
	}
	if patches[1].Body["dry_run"] != true {
		t.Fatalf("--dry-run did not send dry_run: %v", patches[1].Body)
	}

	// Bootstrap-only and unknown keys are refused client-side, with no request.
	if err := c.cmdSettings(ctx, []string{"set", "--scope", "runtime", "database_url", "x"}); err == nil {
		t.Fatal("bootstrap-only key accepted")
	}
	if err := c.cmdSettings(ctx, []string{"set", "--scope", "runtime", "not_a_key", "x"}); err == nil {
		t.Fatal("unknown runtime key accepted")
	}
	// A secret key never takes a positional value.
	if err := c.cmdSettings(ctx, []string{"set", "--scope", "runtime", "github_app_private_key", "plaintext"}); err == nil {
		t.Fatal("secret positional value accepted")
	}
	if got := len(callsMatching(http.MethodPatch, "/api/v1/settings/runtime")); got != 2 {
		t.Fatalf("refused sets still issued PATCH: %d", got)
	}

	// unset: --yes gate, dry-run preview makes no DELETE call.
	if err := c.cmdSettings(ctx, []string{"unset", "--scope", "runtime", "default_image"}); err == nil {
		t.Fatal("unset without --yes must fail")
	}
	if err := c.cmdSettings(ctx, []string{"unset", "--scope", "runtime", "default_image", "--dry-run"}); err != nil {
		t.Fatalf("unset --dry-run: %v", err)
	}
	if got := len(callsMatching(http.MethodDelete, "/api/v1/settings/runtime/default_image")); got != 0 {
		t.Fatalf("dry-run unset issued DELETE: %d", got)
	}
	if err := c.cmdSettings(ctx, []string{"unset", "--scope", "runtime", "default_image", "--yes"}); err != nil {
		t.Fatalf("unset --yes: %v", err)
	}
	if got := len(callsMatching(http.MethodDelete, "/api/v1/settings/runtime/default_image")); got != 1 {
		t.Fatalf("DELETE calls = %d, want 1", got)
	}

	// sync: --yes gate, dry-run reads state only.
	if err := c.cmdSettings(ctx, []string{"sync"}); err == nil {
		t.Fatal("sync without --yes must fail")
	}
	if err := c.cmdSettings(ctx, []string{"sync", "--dry-run"}); err != nil {
		t.Fatalf("sync --dry-run: %v", err)
	}
	if err := c.cmdSettings(ctx, []string{"sync", "--yes"}); err != nil {
		t.Fatalf("sync --yes: %v", err)
	}
	if got := len(callsMatching(http.MethodPost, "/api/v1/settings/runtime/sync")); got != 1 {
		t.Fatalf("sync POST calls = %d, want 1", got)
	}

	// Unknown scope is rejected before any request.
	if err := c.cmdSettings(ctx, []string{"list", "--scope", "bogus"}); err == nil {
		t.Fatal("unknown --scope accepted")
	}
	// Org policy paths still work unchanged (the legacy aliases).
	if err := c.cmdSettings(ctx, []string{"keys"}); err != nil {
		t.Fatalf("settings keys: %v", err)
	}
}

// Ensure --scope runtime reads never hit the org/project settings endpoints.
func TestRuntimeSettingsScopeStaysOffOrgEndpoints(t *testing.T) {
	var mu sync.Mutex
	hitOrg := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/settings" {
			mu.Lock()
			hitOrg = true
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
			return
		}
		if r.URL.Path == "/api/v1/settings/runtime" {
			_, _ = w.Write([]byte(`{"settings":[],"env_sync":{"status":"unconfigured"},"env_file_configured":false}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := &cli{server: srv.URL, token: "kern_test", cfg: loadConfig()}
	if err := c.cmdSettings(context.Background(), []string{"list", "--scope", "runtime"}); err != nil {
		t.Fatalf("list --scope runtime: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if hitOrg {
		t.Fatal("--scope runtime read the org settings endpoint")
	}
}

// The runtime view tolerates an unconfigured managed env file without failing.
func TestRuntimeSettingsUnconfiguredEnvFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"settings":[],"env_sync":{"status":"unconfigured"},"env_file_configured":false}`))
	}))
	defer srv.Close()
	c := &cli{server: srv.URL, token: "kern_test", cfg: loadConfig()}
	for _, sub := range []string{"list", "diff", "sync"} {
		args := []string{sub, "--scope", "runtime"}
		if sub == "sync" {
			args = append(args, "--dry-run")
		}
		if err := c.cmdSettings(context.Background(), args); err != nil {
			t.Fatalf("settings %s with unconfigured env file: %v", sub, err)
		}
	}
}
