package main

import (
	"strings"
	"testing"

	"golang.org/x/term"
)

func TestParseComposeArgs(t *testing.T) {
	runID := "11111111-2222-3333-4444-555555555555"
	opts, err := parseComposeArgs([]string{"up", "--run", runID, "--artifact", "api-image.tar", "--file", "compose.ci.yml", "--dry-run", "--", "-d", "--build"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if opts.Run != runID || opts.Artifact != "api-image.tar" || opts.File != "compose.ci.yml" || !opts.DryRun {
		t.Fatalf("opts = %+v", opts)
	}
	if strings.Join(opts.UpArgs, " ") != "-d --build" {
		t.Fatalf("up args = %v", opts.UpArgs)
	}
	if _, err := parseComposeArgs([]string{"down", "--run", runID}); err == nil {
		t.Fatal("expected usage error for non-up subcommand")
	}
	if _, err := parseComposeArgs([]string{"up", "--run", "not-a-uuid"}); err == nil {
		t.Fatal("expected invalid run uuid error")
	}
	if _, err := parseComposeArgs([]string{"up", "--run", runID, "--bogus"}); err == nil {
		t.Fatal("expected unknown flag error")
	}
}

func TestSelectComposeArtifacts(t *testing.T) {
	items := []artifact{
		{ID: "a1", Name: "api-image.tar", SizeBytes: 100},
		{ID: "a2", Name: "web-image.tar.gz", SizeBytes: 200},
		{ID: "a3", Name: "kern-exec-result.tar.gz", SizeBytes: 300},
		{ID: "a4", Name: "notes.txt", SizeBytes: 10},
	}
	auto, err := selectComposeArtifacts(items, "")
	if err != nil {
		t.Fatalf("auto select: %v", err)
	}
	if len(auto) != 2 || auto[0].Name != "api-image.tar" || auto[1].Name != "web-image.tar.gz" {
		t.Fatalf("auto selected = %+v", auto)
	}
	one, err := selectComposeArtifacts(items, "api-image.tar")
	if err != nil || len(one) != 1 || one[0].ID != "a1" {
		t.Fatalf("filter select = %+v err=%v", one, err)
	}
	glob, err := selectComposeArtifacts(items, "*-image.tar*")
	if err != nil || len(glob) != 2 {
		t.Fatalf("glob select = %+v err=%v", glob, err)
	}
	if _, err := selectComposeArtifacts(items, "missing.tar"); err == nil {
		t.Fatal("expected error for missing artifact")
	}
	if _, err := selectComposeArtifacts([]artifact{{ID: "x", Name: "app-output.tar.gz"}}, ""); err == nil {
		t.Fatalf("expected error when only non-image tar.gz exists")
	}
}

func TestComposeDryRunLinesAndArgv(t *testing.T) {
	runID := "11111111-2222-3333-4444-555555555555"
	opts, err := parseComposeArgs([]string{"up", "--run", runID, "--file", "compose.ci.yml", "--project-name", "demo", "--dry-run", "--", "-d"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	arts := []artifact{{ID: "a1", Name: "api-image.tar", SizeBytes: 1234}}
	lines := composeDryRunLines(arts, opts)
	if len(lines) != 2 {
		t.Fatalf("dry run lines = %v", lines)
	}
	if !strings.Contains(lines[0], "docker load -i") || !strings.Contains(lines[0], "api-image.tar") {
		t.Fatalf("load line = %q", lines[0])
	}
	want := "docker compose -f compose.ci.yml -p demo up --pull never -d"
	if lines[1] != want {
		t.Fatalf("compose line = %q, want %q", lines[1], want)
	}
	loaded := parseDockerLoadedImages("Loaded image: api:latest\nLoaded image ID: sha256:abc\nLoaded image: web:1.2\n")
	if len(loaded) != 2 || loaded[0] != "api:latest" || loaded[1] != "web:1.2" {
		t.Fatalf("loaded images = %v", loaded)
	}
}

func TestRunWithTerminalRawGuaranteesRestore(t *testing.T) {
	makeRaw := func(fd int) (*term.State, error) { return &term.State{}, nil }
	restores := 0
	restore := func(fd int, st *term.State) error { restores++; return nil }

	// Not a TTY: no raw mode, no restore.
	if err := runWithTerminalRaw(false, 0, makeRaw, restore, func() error { return nil }); err != nil {
		t.Fatalf("non-tty err: %v", err)
	}
	if restores != 0 {
		t.Fatalf("non-tty restore called %d times", restores)
	}
	// Normal return restores once.
	if err := runWithTerminalRaw(true, 0, makeRaw, restore, func() error { return nil }); err != nil {
		t.Fatalf("tty err: %v", err)
	}
	if restores != 1 {
		t.Fatalf("tty restore count = %d, want 1", restores)
	}
	// Error path still restores.
	wantErr := &apiError{Status: 500, Code: "x", Message: "boom"}
	if err := runWithTerminalRaw(true, 0, makeRaw, restore, func() error { return wantErr }); err != wantErr {
		t.Fatalf("error path returned %v", err)
	}
	if restores != 2 {
		t.Fatalf("error path restore count = %d, want 2", restores)
	}
	// Panic path restores then re-panics.
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("panic was swallowed")
			}
		}()
		_ = runWithTerminalRaw(true, 0, makeRaw, restore, func() error { panic("boom") })
	}()
	if restores != 3 {
		t.Fatalf("panic path restore count = %d, want 3", restores)
	}
}
