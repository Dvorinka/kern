package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The content digest must ignore tar metadata: same files, different mtimes,
// identical digest — that is what makes server-side dedupe hit.
func TestBundleDigestStable(t *testing.T) {
	dir := tempOutsideGit(t)
	writeFile(t, dir, "a.txt", "alpha")
	writeFile(t, dir, "sub/b.txt", "beta")

	_, _, d1, err := bundleDir(dir)
	if err != nil {
		t.Fatalf("bundle: %v", err)
	}
	past := time.Now().Add(-time.Hour)
	_ = os.Chtimes(filepath.Join(dir, "a.txt"), past, past)
	_, _, d2, err := bundleDir(dir)
	if err != nil {
		t.Fatalf("bundle 2: %v", err)
	}
	if d1 != d2 {
		t.Fatalf("digest changed on mtime-only difference: %s vs %s", d1, d2)
	}

	writeFile(t, dir, "a.txt", "alpha-changed")
	_, _, d3, err := bundleDir(dir)
	if err != nil {
		t.Fatalf("bundle 3: %v", err)
	}
	if d3 == d1 {
		t.Fatal("digest did not change when file content changed")
	}
}

func TestBundleTreeKernIgnoreAndCLIExcludes(t *testing.T) {
	dir := tempOutsideGit(t)
	writeFile(t, dir, ".kernignore", "landing/fdroid/repo/*.apk\n!keep.apk\nbuild/\n")
	writeFile(t, dir, "src/main.go", "package main\n")
	writeFile(t, dir, "landing/fdroid/repo/drop.apk", strings.Repeat("d", 100))
	writeFile(t, dir, "landing/fdroid/repo/keep.apk", strings.Repeat("k", 20))
	writeFile(t, dir, "build/output.bin", strings.Repeat("b", 50))
	writeFile(t, dir, "note.tmp", strings.Repeat("t", 10))

	b, err := bundleTree(dir, []string{"*.tmp"})
	if err != nil {
		t.Fatalf("bundleTree: %v", err)
	}
	defer os.Remove(b.Path)
	if b.Files != 3 || b.Excluded != 3 {
		t.Fatalf("files=%d excluded=%d, want 3/3", b.Files, b.Excluded)
	}
	foundKeep := false
	for _, f := range b.Largest {
		foundKeep = foundKeep || f.Path == "landing/fdroid/repo/keep.apk"
		if f.Path == "landing/fdroid/repo/drop.apk" || f.Path == "build/output.bin" || f.Path == "note.tmp" {
			t.Fatalf("excluded file in largest: %+v", b.Largest)
		}
	}
	if !foundKeep {
		t.Fatalf("keep.apk missing from largest: %+v", b.Largest)
	}
}

func tempOutsideGit(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	// GOTMPDIR may itself live inside the KERN checkout; stop upward git
	// discovery so these fixtures exercise the non-git tree walker.
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	return dir
}

func TestBundleTreeGitIgnoreOutsideGitWorktree(t *testing.T) {
	dir := tempOutsideGit(t)
	writeFile(t, dir, ".gitignore", "node_modules/\nbuild/\n")
	writeFile(t, dir, "src/main.js", "source")
	writeFile(t, dir, "node_modules/pkg/index.js", strings.Repeat("n", 100))
	writeFile(t, dir, "build/out.bin", strings.Repeat("b", 100))

	b, err := bundleTree(dir, nil)
	if err != nil {
		t.Fatalf("bundleTree: %v", err)
	}
	defer os.Remove(b.Path)
	if b.Files != 2 || b.Excluded != 2 {
		t.Fatalf("files=%d excluded=%d, want 2/2", b.Files, b.Excluded)
	}
	for _, f := range b.Largest {
		if strings.HasPrefix(f.Path, "node_modules/") || strings.HasPrefix(f.Path, "build/") {
			t.Fatalf("gitignored file in bundle: %+v", b.Largest)
		}
	}
}

func TestBundleTreeKernIgnoreInsideGitWorktree(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, ".gitignore", "ignored.txt\n")
	writeFile(t, dir, ".kernignore", "heavy/*.apk\n")
	writeFile(t, dir, "src.txt", "source")
	writeFile(t, dir, "heavy/release.apk", "large")
	writeFile(t, dir, "ignored.txt", "ignored")
	for _, args := range [][]string{{"init"}, {"add", ".gitignore", "src.txt"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	b, err := bundleTree(dir, nil)
	if err != nil {
		t.Fatalf("bundleTree: %v", err)
	}
	defer os.Remove(b.Path)
	if b.Files != 3 || b.Excluded != 1 {
		t.Fatalf("files=%d excluded=%d, want 3/1", b.Files, b.Excluded)
	}
}

func TestIgnorePatternOrdering(t *testing.T) {
	var patterns []ignorePattern
	for _, line := range []string{"*.apk", "!keep.apk", "build/"} {
		p, ok, err := parseIgnorePattern(line)
		if err != nil || !ok {
			t.Fatalf("pattern %q did not parse: %v", line, err)
		}
		patterns = append(patterns, p)
	}
	if !ignoredByPatterns(patterns, "landing/fdroid/repo/drop.apk") {
		t.Fatal("drop.apk should be excluded")
	}
	if ignoredByPatterns(patterns, "landing/fdroid/repo/keep.apk") {
		t.Fatal("later negation should re-include keep.apk")
	}
	if !ignoredByPatterns(patterns, "app/build/outputs/apk/debug/app.apk") {
		t.Fatal("build directory rule should exclude descendants")
	}
	nested, ok, err := parseIgnorePattern("landing/*.apk")
	if err != nil || !ok {
		t.Fatalf("nested pathspec did not parse: %v", err)
	}
	if !ignoredByPatterns([]ignorePattern{nested}, "landing/fdroid/repo/app.apk") {
		t.Fatal("git pathspec * should cross directory boundaries")
	}
}

func TestCheckSourceBundleSizePreflight(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/meta" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprint(w, `{"source_max_bytes":100}`)
	}))
	defer srv.Close()
	c := &cli{server: srv.URL}
	err := c.checkSourceBundleSize(context.Background(), bundleResult{
		Size:    101,
		Largest: []bundleLargeFile{{Path: "landing/fdroid/repo/app.apk", Size: 90}},
	})
	if err == nil || !strings.Contains(err.Error(), "KERN_SOURCE_MAX_BYTES") || !strings.Contains(err.Error(), "app.apk") {
		t.Fatalf("preflight error missing limit or largest path: %v", err)
	}
	if err := c.checkSourceBundleSize(context.Background(), bundleResult{Size: 100}); err != nil {
		t.Fatalf("exact-limit bundle refused: %v", err)
	}
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLocalGitStateReportsHead(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=user.name", "GIT_CONFIG_VALUE_0=Kern Test", "GIT_CONFIG_KEY_1=user.email", "GIT_CONFIG_VALUE_1=kern@test")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "a.txt")
	run("commit", "-m", "init")
	ref, sha := localGitState(dir)
	if ref != "refs/heads/main" {
		t.Fatalf("ref=%q", ref)
	}
	if len(sha) != 40 {
		t.Fatalf("sha=%q", sha)
	}
}

func TestQueueNote(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	q := now.Add(-3 * time.Minute)
	got := queueNote([]job{{Status: "queued", RunsOn: []string{"linux", "x64"}, QueuedAt: &q, QueueReason: "all matching runners busy"}}, now)
	for _, want := range []string{"runs-on: linux,x64", "queued 3m0s", "all matching runners busy"} {
		if !strings.Contains(got, want) {
			t.Fatalf("queueNote = %q, missing %q", got, want)
		}
	}
	if got := queueNote([]job{{Status: "queued"}, {Status: "running"}}, now); got != "" {
		t.Fatalf("running job should silence the note, got %q", got)
	}
	if got := queueNote([]job{{Status: "completed"}}, now); got != "" {
		t.Fatalf("finished jobs should not note, got %q", got)
	}
}

func tarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPullArtifactsFailsOnEmptyArchive(t *testing.T) {
	for _, tc := range []struct {
		name    string
		files   map[string]string
		wantErr bool
	}{
		{"empty", map[string]string{}, true},
		{"populated", map[string]string{"result.txt": "true\n"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			archive := tarGz(t, tc.files)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/artifacts":
					fmt.Fprint(w, `{"artifacts":[{"id":"a1","run_id":"r1","name":"kern-exec-result"}]}`)
				case "/api/v1/artifacts/a1/download":
					w.Write(archive)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			c := &cli{server: srv.URL}
			var out bytes.Buffer
			err := c.pullArtifacts(context.Background(), &out, "r1", t.TempDir())
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "was empty") {
					t.Fatalf("empty artifact accepted: %v (%s)", err, out.String())
				}
				return
			}
			if err != nil {
				t.Fatalf("populated artifact rejected: %v", err)
			}
		})
	}
}
