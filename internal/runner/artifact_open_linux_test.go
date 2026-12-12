//go:build linux

package runner

import (
	"os"
	"path/filepath"
	"testing"
)

func TestArtifactOpenRejectsParentSymlinkSwap(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "dist", "index.html"), []byte("inside"), 0o644); err != nil {
		t.Fatal(err)
	}
	files, err := collectArtifactFiles(ws, []string{"dist/**"})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Fatalf("files = %#v", files)
	}
	if err := os.WriteFile(filepath.Join(outside, "index.html"), []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(ws, "dist"), filepath.Join(ws, "dist-moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(ws, "dist")); err != nil {
		t.Fatal(err)
	}
	if err := tarGz(files, filepath.Join(t.TempDir(), "artifact.tar.gz")); err == nil {
		t.Fatal("swapped outside symlink was archived")
	}
}
