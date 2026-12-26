package runner

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func archiveNames(t *testing.T, path string) []string {
	t.Helper()
	fh, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	gr, err := gzip.NewReader(fh)
	if err != nil {
		t.Fatal(err)
	}
	defer gr.Close()
	tr := tar.NewReader(gr)
	var names []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, hdr.Name)
	}
	return names
}

func TestCachePathsRestoreHomeAndWorkspace(t *testing.T) {
	t.Setenv("KERN_CACHE_CODEC", "gzip")
	root := t.TempDir()
	ws := filepath.Join(root, "workspace")
	home := filepath.Join(root, "home")
	writeTestFile(t, filepath.Join(ws, "build.txt"), "workspace")
	writeTestFile(t, filepath.Join(home, ".cache", "tool", "item"), "home-cache")
	out := filepath.Join(root, "cache.tar.gz")
	n, err := tarPaths(ws, []string{"build.txt", "~/.cache/tool", "$HOME/.cache/tool/item"}, out)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("packed %d entries, want 3", n)
	}
	names := strings.Join(archiveNames(t, out), "\n")
	if !strings.Contains(names, "build.txt") {
		t.Fatalf("workspace path missing from archive:\n%s", names)
	}
	if !strings.Contains(names, cacheHomePrefix+".cache/tool/item") {
		t.Fatalf("home path not marked in archive:\n%s", names)
	}
	restoreRoot := filepath.Join(root, "restore")
	ws2 := filepath.Join(restoreRoot, "workspace")
	home2 := filepath.Join(restoreRoot, "home")
	if err := os.MkdirAll(ws2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := extractCacheArchive(out, ws2, home2); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(ws2, "build.txt")); err != nil || string(data) != "workspace" {
		t.Fatalf("workspace restore: %q %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(home2, ".cache", "tool", "item")); err != nil || string(data) != "home-cache" {
		t.Fatalf("home restore: %q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(ws2, ".cache")); !os.IsNotExist(err) {
		t.Fatalf("home path leaked into workspace: %v", err)
	}
}

func TestCachePathsRejectTraversalAndSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(root, "workspace")
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(root, "cache.tar.gz")
	for _, p := range []string{
		"../../etc/passwd",
		"~/../../etc/passwd",
		"$HOME/../../etc/passwd",
		"/etc/passwd",
		`..\..\etc\passwd`,
		"~root/.ssh",
	} {
		if _, err := tarPaths(ws, []string{p}, out); err == nil {
			t.Errorf("cache path %q was accepted, want traversal rejection", p)
		}
	}

	outside := t.TempDir()
	writeTestFile(t, filepath.Join(outside, "secret"), "nope")
	if err := os.Symlink(outside, filepath.Join(ws, "escape")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := tarPaths(ws, []string{"escape/secret"}, out); err == nil {
		t.Error("workspace symlink escape was accepted")
	}
	if err := os.Symlink(outside, filepath.Join(home, "home-escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := tarPaths(ws, []string{"~/home-escape/secret"}, out); err == nil {
		t.Error("home symlink escape was accepted")
	}

	writeTestFile(t, filepath.Join(ws, "dir", "ok"), "ok")
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(ws, "dir", "evil")); err != nil {
		t.Fatal(err)
	}
	if _, err := tarPaths(ws, []string{"dir"}, out); err == nil {
		t.Error("nested symlink escape was accepted")
	}
}

func TestExtractCacheArchiveLegacyWorkspaceFlat(t *testing.T) {
	root := t.TempDir()
	archive := filepath.Join(root, "legacy.tar.gz")
	fh, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(fh)
	tw := tar.NewWriter(gw)
	body := []byte("legacy")
	hdr := &tar.Header{Name: "src/legacy.txt", Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := fh.Close(); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(root, "workspace")
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := extractCacheArchive(archive, ws, home); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(ws, "src", "legacy.txt"))
	if err != nil || string(data) != "legacy" {
		t.Fatalf("legacy restore: %q %v", data, err)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("legacy archive created home dir: %v", err)
	}
}

func BenchmarkExtractCacheArchive(b *testing.B) {
	root := b.TempDir()
	ws := filepath.Join(root, "src-ws")
	home := filepath.Join(root, "src-home")
	payload := strings.Repeat("kern-cache-bench-payload-", 256)
	for i := 0; i < 64; i++ {
		name := filepath.Join("pkg", string(rune('a'+i%26)), "file-"+string(rune('0'+i%10))+".txt")
		if err := os.MkdirAll(filepath.Dir(filepath.Join(ws, name)), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, name), []byte(payload), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(home, ".cache"), 0o755); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".cache", "blob.bin"), []byte(payload), 0o644); err != nil {
		b.Fatal(err)
	}
	archive := filepath.Join(root, "cache.tar.zst")
	if _, err := tarCachePaths(ws, home, []string{"pkg", "~/.cache/blob.bin"}, archive); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		dst := filepath.Join(root, "dst")
		_ = os.RemoveAll(dst)
		if err := extractCacheArchive(archive, filepath.Join(dst, "ws"), filepath.Join(dst, "home")); err != nil {
			b.Fatal(err)
		}
	}
}
