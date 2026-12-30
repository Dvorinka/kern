package blobs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFilesystemList(t *testing.T) {
	f, err := NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"gh-incoming/1/0", "gh-incoming/1/64", "gh-incoming/2/0", "cache/x/y"} {
		if _, _, err := f.Put(k, strings.NewReader("data")); err != nil {
			t.Fatal(err)
		}
	}
	// A mid-Put temp file must not surface in listings.
	if err := os.WriteFile(filepath.Join(f.root, "gh-incoming/1/.put-deadbeef"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	keys, err := f.List("gh-incoming/")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"gh-incoming/1/0", "gh-incoming/1/64", "gh-incoming/2/0"}
	if len(keys) != len(want) {
		t.Fatalf("got %v", keys)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Fatalf("got %v", keys)
		}
	}
	if keys, err := f.List("nonexistent/"); err != nil || len(keys) != 0 {
		t.Fatalf("missing prefix: %v %v", keys, err)
	}
}

func TestValidateKey(t *testing.T) {
	bad := []string{
		"",
		"/",
		"../secret",
		"a/../b",
		"sources/orga/proj/../../../artifacts/orgb/secret.tar.gz",
		`sources\org\secret`,
		`a/..\b`,
		"sources/orga\x00/secret",
		"/etc/passwd",
		"//etc/passwd",
		"../",
		"C:/windows/win.ini",
	}
	for _, key := range bad {
		if err := ValidateKey(key); err == nil {
			t.Errorf("ValidateKey(%q) = nil, want error", key)
		}
	}
	good := []string{
		"sources/550e8400-e29b-41d4-a716-446655440000/proj/abc.tar.gz",
		"artifacts/orga/file..tar.gz",
		"gh-incoming/",
		"logs/a/b/1.log",
		"cache/x/y",
	}
	for _, key := range good {
		if err := ValidateKey(key); err != nil {
			t.Errorf("ValidateKey(%q) = %v, want nil", key, err)
		}
	}
}

func TestFilesystemRejectsTraversalKeys(t *testing.T) {
	f, err := NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.Put("artifacts/orgb/secret.tar.gz", strings.NewReader("tenant-b-secret")); err != nil {
		t.Fatal(err)
	}
	badKeys := []string{
		"sources/orga/proj/../../../artifacts/orgb/secret.tar.gz",
		"sources/orga/proj/../../../../etc/passwd",
		"../outside",
		"a/../../b",
		`a/..\b`,
		"sources/orga\x00/secret",
	}
	for _, key := range badKeys {
		if rc, _, err := f.Open(key); err == nil || rc != nil {
			t.Errorf("Open(%q) = rc=%v err=%v, want error", key, rc != nil, err)
		}
		if _, err := f.Size(key); err == nil {
			t.Errorf("Size(%q) = nil, want error", key)
		}
		if _, _, err := f.Put(key, strings.NewReader("x")); err == nil {
			t.Errorf("Put(%q) = nil, want error", key)
		}
		if err := f.Delete(key); err == nil {
			t.Errorf("Delete(%q) = nil, want error", key)
		}
		if _, err := f.List(key); err == nil {
			t.Errorf("List(%q) = nil, want error", key)
		}
	}
	// A valid key whose filename merely contains dots still works.
	if _, _, err := f.Put("artifacts/orga/file..tar.gz", strings.NewReader("ok")); err != nil {
		t.Fatalf("valid dotted key rejected: %v", err)
	}
}

func TestFilesystemUsage(t *testing.T) {
	fs, err := NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	free, total, err := fs.Usage()
	if err != nil {
		t.Skipf("usage unsupported here: %v", err)
	}
	if total == 0 || free > total {
		t.Fatalf("free %d total %d", free, total)
	}
}
