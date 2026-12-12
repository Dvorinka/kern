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
		[]string{"self-hosted", "linux", "x64"}, []string{"app/build/outputs/**"}, "dist", 4173)
	res, err := workflows.Compile(yaml, workflows.Compiler{})
	if err != nil {
		t.Fatalf("compile error: %v", err)
	}
	if !res.Valid {
		t.Fatalf("generated workflow invalid: %+v\n%s", res.Diagnostics, yaml)
	}
	if len(res.Plan.Jobs) != 1 || len(res.Plan.Jobs[0].Steps) != 6 { // 3 caches + run, upload, serve
		t.Fatalf("plan shape = %+v", res.Plan)
	}
	if !strings.Contains(yaml, "./gradlew assembleDebug --stacktrace") ||
		!strings.Contains(yaml, "exec node /tmp/kern-preview-server.js dist 4173") ||
		!strings.Contains(yaml, "app/build/outputs/**") {
		t.Fatalf("generated workflow missing command, server, or artifact:\n%s", yaml)
	}
}

func TestGeneratedPreviewServerStepHasValidShell(t *testing.T) {
	yaml := generatedExecWorkflow("echo built", []string{"self-hosted"}, nil, "dist", 4173)
	res, err := workflows.Compile(yaml, workflows.Compiler{})
	if err != nil || !res.Valid {
		t.Fatalf("compile: %v %+v", err, res.Diagnostics)
	}
	steps := res.Plan.Jobs[0].Steps
	serve := steps[len(steps)-1]
	if serve.Name != "Serve preview" {
		t.Fatalf("last step = %q, want Serve preview", serve.Name)
	}
	cmd := exec.Command("sh", "-n")
	cmd.Stdin = strings.NewReader(serve.Run)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("preview shell invalid: %v\n%s\nscript:\n%s", err, out, serve.Run)
	}
	if !strings.Contains(serve.Run, "\nKERN_PREVIEW_EOF\n") {
		t.Fatalf("heredoc terminator is not at shell column zero:\n%s", serve.Run)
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
