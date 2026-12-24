package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dvorinka/kern/internal/workflows"
)

func TestParseSSHArgs(t *testing.T) {
	opts, err := parseSSHArgs([]string{"abc-123", "-c", "ls -la"})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if opts.target != "abc-123" || opts.jobKey != "" || opts.cmd != "ls -la" || opts.tty {
		t.Fatalf("got %+v", opts)
	}

	opts, err = parseSSHArgs([]string{"abc-123", "--job", "build", "-c=uname -a"})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if opts.target != "abc-123" || opts.jobKey != "build" || opts.cmd != "uname -a" {
		t.Fatalf("got %+v", opts)
	}

	opts, err = parseSSHArgs([]string{"abc-123", "--", "curl", "--json", "{}"})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if opts.target != "abc-123" || opts.jobKey != "" || opts.cmd != "curl --json {}" {
		t.Fatalf("terminator broken: %+v", opts)
	}

	opts, err = parseSSHArgs([]string{"abc-123", "--tty", "--job", "build"})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if !opts.tty || opts.jobKey != "build" || opts.cmd != "" {
		t.Fatalf("--tty parse failed: %+v", opts)
	}
	opts, err = parseSSHArgs([]string{"-t", "abc-123"})
	if err == nil && (opts.target != "abc-123" || !opts.tty) {
		t.Fatalf("-t parse failed: %+v", opts)
	}

	if _, err := parseSSHArgs([]string{"abc-123", "-c"}); err == nil {
		t.Fatal("expected error for missing -c argument")
	}
	if _, err := parseSSHArgs([]string{"abc-123", "--bogus"}); err == nil {
		t.Fatal("expected error for unknown flag")
	}
}

func TestLoadEnvFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".env")
	content := "# comment\n\nPLAIN=hello\nexport EXPORTED=\"quoted val\"\nSINGLE='keep inner \"quotes\"'\n  SPACED = raw\n"
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	if err := loadEnvFile(p, got); err != nil {
		t.Fatalf("loadEnvFile: %v", err)
	}
	want := map[string]string{
		"PLAIN":    "hello",
		"EXPORTED": "quoted val",
		"SINGLE":   `keep inner "quotes"`,
		"SPACED":   " raw",
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s = %q, want %q", k, got[k], w)
		}
	}
}

func TestTestboxClaimDefaults(t *testing.T) {
	dir := t.TempDir()
	// The test may run under a worktree-local GOTMPDIR; an empty gitfile stops
	// upward discovery so the fallback branch is the thing under test.
	if err := os.WriteFile(filepath.Join(dir, ".git"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	res := workflows.Result{Name: "ci"}
	job := workflows.JobPlan{Key: "test"}

	claim := testboxClaim(res, job, dir, map[string]string{})
	if claim.Run.TrustLevel != "untrusted" {
		t.Fatalf("default TrustLevel = %q, want untrusted", claim.Run.TrustLevel)
	}
	if claim.Run.Event != "push" {
		t.Fatalf("default Event = %q, want push", claim.Run.Event)
	}
	if claim.Run.Ref != "refs/heads/main" {
		t.Fatalf("fallback Ref = %q, want refs/heads/main", claim.Run.Ref)
	}

	priv := testboxClaim(res, job, dir, map[string]string{
		"privileged": "true",
		"event":      "pull_request",
		"ref":        "refs/heads/feat",
	})
	if priv.Run.TrustLevel != "trusted" || priv.Run.Event != "pull_request" || priv.Run.Ref != "refs/heads/feat" {
		t.Fatalf("overrides failed: %+v", priv.Run)
	}
}
