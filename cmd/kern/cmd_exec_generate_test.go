package main

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/dvorinka/kern/internal/workflows"
)

func TestGeneratedExecWorkflowCompiles(t *testing.T) {
	yaml := generatedExecWorkflow("./gradlew assembleDebug --stacktrace",
		[]string{"self-hosted", "linux", "x64"}, []string{"app/build/outputs/**"}, "dist", 4173, 0)
	res, err := workflows.Compile(yaml, workflows.Compiler{})
	if err != nil {
		t.Fatalf("compile error: %v", err)
	}
	if !res.Valid {
		t.Fatalf("generated workflow invalid: %+v\n%s", res.Diagnostics, yaml)
	}
	if len(res.Plan.Jobs) != 1 || len(res.Plan.Jobs[0].Steps) != 3 {
		t.Fatalf("plan shape = %+v", res.Plan)
	}
	if !strings.Contains(yaml, "./gradlew assembleDebug --stacktrace") ||
		!strings.Contains(yaml, "exec node /tmp/kern-preview-server.js dist 4173") ||
		!strings.Contains(yaml, "app/build/outputs/**") {
		t.Fatalf("generated workflow missing command, server, or artifact:\n%s", yaml)
	}
}

func TestGeneratedPreviewServerStepHasValidShell(t *testing.T) {
	yaml := generatedExecWorkflow("echo built", []string{"self-hosted"}, nil, "dist", 4173, 0)
	res, err := workflows.Compile(yaml, workflows.Compiler{})
	if err != nil || !res.Valid {
		t.Fatalf("compile: %v %+v", err, res.Diagnostics)
	}
	steps := res.Plan.Jobs[0].Steps
	if len(steps) != 2 {
		t.Fatalf("steps = %+v", steps)
	}
	cmd := exec.Command("sh", "-n")
	cmd.Stdin = strings.NewReader(steps[1].Run)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("preview shell invalid: %v\n%s\nscript:\n%s", err, out, steps[1].Run)
	}
	if !strings.Contains(steps[1].Run, "\nKERN_PREVIEW_EOF\n") {
		t.Fatalf("heredoc terminator is not at shell column zero:\n%s", steps[1].Run)
	}
}

func TestSplitDoubleDashAndShellJoin(t *testing.T) {
	flags, cmd := splitDoubleDash([]string{"--dir", ".", "--", "./gradlew", "assembleDebug", "--tests", "com.acme.*"})
	if !reflect.DeepEqual(flags, []string{"--dir", "."}) {
		t.Fatalf("flags = %v", flags)
	}
	got := shellJoin(cmd)
	want := "./gradlew assembleDebug --tests 'com.acme.*'"
	if got != want {
		t.Fatalf("shellJoin = %q, want %q", got, want)
	}
}

func TestParseExecInputs(t *testing.T) {
	got, err := parseExecInputs([]string{"channel=beta", "overwrite=yes"}, `{"threads":4,"overwrite":"no"}`)
	if err != nil {
		t.Fatalf("parseExecInputs: %v", err)
	}
	if got["threads"] != float64(4) || got["channel"] != "beta" || got["overwrite"] != "yes" {
		t.Fatalf("inputs = %#v", got)
	}
	if _, err := parseExecInputs([]string{"broken"}, ""); err == nil {
		t.Fatal("broken input accepted")
	}
}

func TestCleanServeDir(t *testing.T) {
	for raw, want := range map[string]string{"dist": "dist", "./dist/": "dist", `web\\dist`: "web/dist", ".": "."} {
		if got, err := cleanServeDir(raw); err != nil || got != want {
			t.Fatalf("cleanServeDir(%q) = %q,%v want %q", raw, got, err, want)
		}
	}
	for _, bad := range []string{"/tmp/dist", "../dist", "a/../../dist"} {
		if _, err := cleanServeDir(bad); err == nil {
			t.Fatalf("cleanServeDir(%q) accepted escape", bad)
		}
	}
}

func TestExtractTarGzExtractsAndSkipsTraversal(t *testing.T) {
	archive := filepath.Join(t.TempDir(), "artifact.tar.gz")
	fh, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(fh)
	tw := tar.NewWriter(gz)
	write := func(name, body string) {
		t.Helper()
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	write("dist/index.html", "<h1>ok</h1>")
	write("../escape.txt", "bad")
	write("/abs.txt", "bad")
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := fh.Close(); err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(t.TempDir(), "out")
	count, err := extractTarGz(archive, dest)
	if err != nil {
		t.Fatalf("extractTarGz: %v", err)
	}
	if count != 1 {
		t.Fatalf("entries = %d, want 1", count)
	}
	data, err := os.ReadFile(filepath.Join(dest, "dist", "index.html"))
	if err != nil || string(data) != "<h1>ok</h1>" {
		t.Fatalf("extracted content %q err=%v", data, err)
	}
	if _, err := os.Lstat(filepath.Join(dest, "escape.txt")); !os.IsNotExist(err) {
		t.Fatalf("traversal file exists err=%v", err)
	}
}

// Quick tunnels must land in the step that hosts the server, compile, pass
// `sh -n`, and print a line the CLI recognises — while the script source that
// KERN echoes into the log must never be mistaken for that line.
func TestGeneratedQuickTunnelStep(t *testing.T) {
	cases := []struct {
		name     string
		serveDir string
		step     int
	}{{"serve", "dist", 1}, {"expose", "", 0}}
	for _, tc := range cases {
		yaml := generatedExecWorkflow("npm run dev", []string{"self-hosted"}, nil, tc.serveDir, 4173, 4173)
		res, err := workflows.Compile(yaml, workflows.Compiler{})
		if err != nil || !res.Valid {
			t.Fatalf("%s: compile: %v %+v", tc.name, err, res.Diagnostics)
		}
		steps := res.Plan.Jobs[0].Steps
		script := steps[tc.step].Run
		if strings.Count(yaml, "cloudflared tunnel") != 0 || !strings.Contains(script, `tunnel --no-autoupdate --url http://127.0.0.1:4173`) {
			t.Fatalf("%s: tunnel not in step %d:\n%s", tc.name, tc.step, yaml)
		}
		cmd := exec.Command("sh", "-n")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: shell invalid: %v\n%s", tc.name, err, out)
		}
		if got, _ := matchLogLine(script+"\n", isQuickTunnelLine); got != "" {
			t.Fatalf("%s: echoed script source matched as preview line %q", tc.name, got)
		}
	}
	if yaml := generatedExecWorkflow("make", []string{"self-hosted"}, nil, "dist", 4173, 0); strings.Contains(yaml, "cloudflared") {
		t.Fatalf("tunnel added without tunnelPort:\n%s", yaml)
	}
}

func TestMatchLogLineAcrossChunks(t *testing.T) {
	got, rest := matchLogLine("building\nKERN preview: https://a-b.trycloud", isQuickTunnelLine)
	if got != "" || rest != "KERN preview: https://a-b.trycloud" {
		t.Fatalf("partial line matched early: %q rest %q", got, rest)
	}
	got, _ = matchLogLine(rest+"flare.com\n", isQuickTunnelLine)
	if got != "KERN preview: https://a-b.trycloudflare.com" {
		t.Fatalf("got %q", got)
	}
	got, _ = matchLogLine("  KERN preview unavailable: cloudflared download failed\n", isQuickTunnelLine)
	if got != "KERN preview unavailable: cloudflared download failed" {
		t.Fatalf("failure line not matched: %q", got)
	}
}
