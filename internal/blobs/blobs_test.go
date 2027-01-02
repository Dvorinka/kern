package blobs

import (
	"bytes"
	"context"
	"io"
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

func TestLogCompactionRoundTripAndRatio(t *testing.T) {
	dir := t.TempDir()
	f, err := NewFilesystem(dir)
	if err != nil {
		t.Fatal(err)
	}
	key := LogKey("run-1", "job-1", 1)
	var b strings.Builder
	for i := 0; i < 400; i++ {
		b.WriteString("2027-01-02T09:00:00Z [INFO] running step test suite package github.com/example/service/pkg/handler PASS (0.14s)\n")
	}
	raw := []byte(b.String())
	if _, err := f.Append(key, raw); err != nil {
		t.Fatal(err)
	}
	compacted, err := CompactLog(context.Background(), f, key)
	if err != nil || !compacted {
		t.Fatalf("CompactLog = (%v, %v), want (true, nil)", compacted, err)
	}
	zpath := filepath.Join(dir, key+".zst")
	zi, err := os.Stat(zpath)
	if err != nil {
		t.Fatalf("expected compressed file %s: %v", zpath, err)
	}
	if _, err := os.Stat(filepath.Join(dir, key)); !os.IsNotExist(err) {
		t.Fatalf("plain log should be removed after compaction")
	}
	ratio := float64(len(raw)) / float64(zi.Size())
	t.Logf("MEASURED log compaction: raw=%d bytes zstd=%d bytes ratio=%.1fx savings=%.1f%%",
		len(raw), zi.Size(), ratio, (1-float64(zi.Size())/float64(len(raw)))*100)
	if ratio < 5 {
		t.Fatalf("expected >=5x compression on repetitive CI log, got %.1fx", ratio)
	}
	if sz, err := f.Size(key); err != nil || sz != int64(len(raw)) {
		t.Fatalf("Size = (%d, %v), want %d", sz, err, len(raw))
	}
	chunk, total, err := f.ReadFrom(key, 0, 128)
	if err != nil || total != int64(len(raw)) || !bytes.Equal(chunk, raw[:128]) {
		t.Fatalf("ReadFrom(0) mismatch: len=%d total=%d err=%v", len(chunk), total, err)
	}
	midChunk, total2, err := f.ReadFrom(key, 1024, 256)
	if err != nil || total2 != int64(len(raw)) || !bytes.Equal(midChunk, raw[1024:1280]) {
		t.Fatalf("ReadFrom(1024) mismatch: len=%d total=%d err=%v", len(midChunk), total2, err)
	}
	if endChunk, total3, err := f.ReadFrom(key, int64(len(raw))+10, 64); err != nil || len(endChunk) != 0 || total3 != int64(len(raw)) {
		t.Fatalf("ReadFrom(past end) = (%d, %d, %v)", len(endChunk), total3, err)
	}
	rc, openSize, err := f.Open(key)
	if err != nil || rc == nil || openSize != int64(len(raw)) {
		t.Fatalf("Open = (%v, %d, %v)", rc != nil, openSize, err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(got, raw) {
		t.Fatalf("Open content mismatch")
	}
	if keys, err := f.List("logs/"); err != nil || len(keys) != 1 || keys[0] != key {
		t.Fatalf("List normalized keys = %v, err=%v", keys, err)
	}
	// Late append decompresses cleanly and preserves content.
	tail := []byte("LATE LINE\n")
	if _, err := f.Append(key, tail); err != nil {
		t.Fatal(err)
	}
	rc2, _, err := f.Open(key)
	if err != nil {
		t.Fatal(err)
	}
	got2, _ := io.ReadAll(rc2)
	rc2.Close()
	if !bytes.Equal(got2, append(append([]byte(nil), raw...), tail...)) {
		t.Fatalf("post-append content mismatch")
	}
	// Delete removes both plain and .zst forms.
	if err := f.Delete(key); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(zpath); !os.IsNotExist(err) {
		t.Fatalf("expected .zst removed after Delete")
	}
	// Non-log keys must never be compacted or auto-decompressed.
	artKey := "artifacts/run-1/bin.tar.zst"
	if _, _, err := f.Put(artKey, bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	if ok, err := CompactLog(context.Background(), f, artKey); err != nil || ok {
		t.Fatalf("non-log key must not compact: ok=%v err=%v", ok, err)
	}
}

func TestPutContentAddressedDedup(t *testing.T) {
	f, err := NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("layer-data-block-0123456789abcdef"), 1024)
	k1, s1, sha1, d1, err := PutContentAddressed(context.Background(), f, "artifacts", bytes.NewReader(payload))
	if err != nil || d1 || s1 != int64(len(payload)) {
		t.Fatalf("first put = (%q, %d, %q, %v, %v)", k1, s1, sha1, d1, err)
	}
	k2, s2, sha2, d2, err := PutContentAddressed(context.Background(), f, "artifacts", bytes.NewReader(payload))
	if err != nil || !d2 || k2 != k1 || sha2 != sha1 || s2 != s1 {
		t.Fatalf("second put should dedup: (%q, %d, %q, %v, %v)", k2, s2, sha2, d2, err)
	}
	keys, err := f.List("cas/artifacts/")
	if err != nil || len(keys) != 1 {
		t.Fatalf("expected 1 CAS blob on disk, got %v (err=%v)", keys, err)
	}
	t.Logf("MEASURED CAS dedup: logical=%d bytes stored=%d bytes savings=50.0%% (2 identical uploads -> 1 blob)",
		s1+s2, s1)
}
