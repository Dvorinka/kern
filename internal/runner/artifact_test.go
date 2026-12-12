package runner

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCollectArtifactFilesExpandsExactDirectory(t *testing.T) {
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "dist", "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "dist", "index.html"), []byte("html"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "dist", "assets", "app.js"), []byte("js"), 0o644); err != nil {
		t.Fatal(err)
	}
	files, err := collectArtifactFiles(ws, []string{"dist"})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("files = %#v", files)
	}
	archive := filepath.Join(t.TempDir(), "artifact.tar.gz")
	if err := tarGz(files, archive); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	if err := untarGz(archive, dest); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"index.html", filepath.Join("assets", "app.js")} {
		if _, err := os.Stat(filepath.Join(dest, name)); err != nil {
			t.Fatalf("extracted %s: %v", name, err)
		}
	}
}

func TestCollectArtifactFilesRejectsWorkspaceEscape(t *testing.T) {
	ws := t.TempDir()
	if _, err := collectArtifactFiles(ws, []string{"../secret/**"}); err == nil {
		t.Fatal("parent traversal accepted")
	}
	if _, err := collectArtifactFiles(ws, []string{"/etc/passwd"}); err == nil {
		t.Fatal("absolute path accepted")
	}
}

func TestCollectArtifactFilesSkipsEscapingSymlink(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(ws, "out")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	files, err := collectArtifactFiles(ws, []string{"out/**"})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 0 {
		t.Fatalf("outside files collected: %#v", files)
	}
}

func TestSelectArtifactNames(t *testing.T) {
	all := []string{"bins-linux-amd64", "bins-linux-arm64", "sbom"}
	got := selectArtifactNames(all, "bins-*")
	if len(got) != 2 || got[0] != all[0] || got[1] != all[1] {
		t.Fatalf("selectArtifactNames bins-* = %v", got)
	}
	if got := selectArtifactNames(all, ""); len(got) != len(all) {
		t.Fatalf("empty pattern = %v", got)
	}
	if got := selectArtifactNames(all, "missing-*"); len(got) != 0 {
		t.Fatalf("missing pattern = %v", got)
	}
}

func TestWithBool(t *testing.T) {
	if !withBool(StepSpec{With: map[string]any{"merge-multiple": true}}, "merge-multiple", false) {
		t.Error("bool true not decoded")
	}
	if !withBool(StepSpec{With: map[string]any{"merge-multiple": "true"}}, "merge-multiple", false) {
		t.Error("string true not decoded")
	}
	if withBool(StepSpec{}, "merge-multiple", false) {
		t.Error("missing key should use false default")
	}
}
