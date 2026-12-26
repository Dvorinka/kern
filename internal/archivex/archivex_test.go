package archivex

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/klauspost/compress/zstd"
)

type testTarEntry struct {
	name, body, link string
	mode             int64
	dir              bool
}

func writeTestTar(t *testing.T, entries []testTarEntry) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "a.tar.gz")
	fh, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(fh)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Mode: e.mode, Linkname: e.link}
		switch {
		case e.dir:
			hdr.Typeflag = tar.TypeDir
		case e.link != "":
			hdr.Typeflag = tar.TypeSymlink
		default:
			hdr.Typeflag = tar.TypeReg
			hdr.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := fh.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestExtractAutoWithinExtractsNestedDestination(t *testing.T) {
	archive := writeTestTar(t, []testTarEntry{{name: "file.txt", body: "data", mode: 0o644}})
	root := t.TempDir()
	count, err := ExtractAutoWithin(archive, root, "nested/out")
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("count=%d", count)
	}
	b, err := os.ReadFile(filepath.Join(root, "nested", "out", "file.txt"))
	if err != nil || string(b) != "data" {
		t.Fatalf("extracted file: %q %v", b, err)
	}
}

func TestExtractAutoWithinRejectsEscapingDestination(t *testing.T) {
	archive := writeTestTar(t, []testTarEntry{{name: "file.txt", body: "data", mode: 0o644}})
	if _, err := ExtractAutoWithin(archive, t.TempDir(), "../out"); err == nil {
		t.Fatal("parent destination accepted")
	}
}

func TestExtractAutoWithinRefusesSymlinkedDestinationEscape(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux openat2 regression test")
	}
	root := t.TempDir()
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "file.txt")
	if err := os.WriteFile(outsideFile, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "out")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	archive := writeTestTar(t, []testTarEntry{{name: "file.txt", body: "overwritten", mode: 0o644}})
	if _, err := ExtractAutoWithin(archive, root, "out"); err == nil {
		t.Fatal("symlinked destination escape accepted")
	}
	b, err := os.ReadFile(outsideFile)
	if err != nil || string(b) != "untouched" {
		t.Fatalf("outside file changed: %q %v", b, err)
	}
}

func writeTestTarZstd(t *testing.T, entries []testTarEntry) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "a.tar.zst")
	fh, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw, err := zstd.NewWriter(fh, zstd.WithEncoderLevel(zstd.SpeedFastest))
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Mode: e.mode, Linkname: e.link}
		switch {
		case e.dir:
			hdr.Typeflag = tar.TypeDir
		case e.link != "":
			hdr.Typeflag = tar.TypeSymlink
		default:
			hdr.Typeflag = tar.TypeReg
			hdr.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := fh.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestExtractSplitAutoRoutesAndLazyCreatesPrefixedDest(t *testing.T) {
	entries := []testTarEntry{
		{name: "ws/file.txt", body: "workspace", mode: 0o644},
		{name: ".home/.cache/item", body: "cached", mode: 0o644},
	}
	for _, tc := range []struct {
		name string
		make func(*testing.T, []testTarEntry) string
	}{
		{"gzip", writeTestTar},
		{"zstd", writeTestTarZstd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			archive := tc.make(t, entries)
			base := t.TempDir()
			ws := filepath.Join(base, "ws")
			home := filepath.Join(base, "home")
			count, err := ExtractSplitAuto(archive, ws, ".home/", home)
			if err != nil {
				t.Fatal(err)
			}
			if count != 2 {
				t.Fatalf("count=%d, want 2", count)
			}
			if b, err := os.ReadFile(filepath.Join(ws, "ws", "file.txt")); err != nil || string(b) != "workspace" {
				t.Fatalf("ws file: %q %v", b, err)
			}
			if b, err := os.ReadFile(filepath.Join(home, ".cache", "item")); err != nil || string(b) != "cached" {
				t.Fatalf("home file: %q %v", b, err)
			}
		})
	}

	// No prefixed entries: prefixedDest must not be created.
	flatArchive := writeTestTar(t, []testTarEntry{{name: "flat.txt", body: "ok", mode: 0o644}})
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	home := filepath.Join(base, "home")
	if _, err := ExtractSplitAuto(flatArchive, ws, ".home/", home); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("prefixed dest should not be created when unused: %v", err)
	}
}

func TestExtractSplitAutoRejectsEscapes(t *testing.T) {
	cases := []struct {
		name  string
		entry testTarEntry
	}{
		{"default traversal", testTarEntry{name: "../evil", body: "x", mode: 0o644}},
		{"prefixed traversal", testTarEntry{name: ".home/../../evil", body: "x", mode: 0o644}},
		{"prefixed abs", testTarEntry{name: ".home//etc/passwd", body: "x", mode: 0o644}},
		{"default symlink escape", testTarEntry{name: "link", link: "../outside", mode: 0o777}},
		{"prefixed symlink escape", testTarEntry{name: ".home/sub/link", link: "../../outside", mode: 0o777}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			archive := writeTestTar(t, []testTarEntry{tc.entry})
			base := t.TempDir()
			if _, err := ExtractSplitAuto(archive, filepath.Join(base, "ws"), ".home/", filepath.Join(base, "home")); err == nil {
				t.Fatalf("expected escape error for %+v", tc.entry)
			}
		})
	}
}
