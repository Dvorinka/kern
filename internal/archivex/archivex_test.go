package archivex

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"runtime"
	"testing"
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
