package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestCommandUsageCoversAllRoutedCommands(t *testing.T) {
	routed := []string{
		"version", "--version", "-v",
		"install", "auth", "context", "ctx", "open", "web", "status",
		"login", "logout", "whoami", "token", "config", "projects",
		"runs", "logs", "diagnose", "doctor", "migrate", "runners",
		"artifacts", "attest", "cache", "secrets", "vars", "environments",
		"deployments", "settings", "exec", "ssh", "testbox",
		"split", "optimize", "lint", "hooks", "completion",
		"init", "top", "upgrade", "mcp", "orgs", "members", "sessions",
		"audit", "deliveries", "notifications", "usage", "github-app",
		"previews", "steps", "metrics",
	}
	for _, cmd := range routed {
		got := commandUsage(cmd)
		if got == usage {
			t.Errorf("commandUsage(%q) fell back to generic top-level usage", cmd)
		}
		if code := dispatch(&cli{}, []string{cmd, "--help"}); code != 0 {
			t.Errorf("dispatch(%q --help) = %d, want 0", cmd, code)
		}
	}
}

func TestDispatchJSONErrorOutput(t *testing.T) {
	var buf bytes.Buffer
	c := &cli{json: true, errOut: &buf}
	code := dispatch(c, []string{"nonexistent-cmd"})
	if code != 1 {
		t.Fatalf("code = %d, want 1", code)
	}
	var payload struct {
		Error string `json:"error"`
		Code  int    `json:"code"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &payload); err != nil {
		t.Fatalf("expected valid JSON error, got %q: %v", buf.String(), err)
	}
	if payload.Code != 1 || !strings.Contains(payload.Error, "unknown command") {
		t.Fatalf("unexpected JSON error payload: %+v", payload)
	}
}

func TestEmitErrorModes(t *testing.T) {
	var jsonBuf bytes.Buffer
	(&cli{json: true, errOut: &jsonBuf}).emitError(3, "gate failed")
	var payload struct {
		Error string `json:"error"`
		Code  int    `json:"code"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(jsonBuf.Bytes()), &payload); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if payload.Error != "gate failed" || payload.Code != 3 {
		t.Fatalf("unexpected JSON payload: %+v", payload)
	}

	var textBuf bytes.Buffer
	(&cli{json: false, errOut: &textBuf}).emitError(3, "gate failed")
	if got := textBuf.String(); got != "kern: gate failed\n" {
		t.Fatalf("text output = %q, want %q", got, "kern: gate failed\n")
	}
}
