package settings

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestSyncEnvFileAtomicPreservesCommentsModeAndBackups(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	initial := "# Header comment\nKERN_DATABASE_URL=postgres://keep\nCUSTOM_FLAG=hello\nKERN_DEFAULT_IMAGE=ubuntu:22.04\n"
	if err := os.WriteFile(path, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	// Attempt to write both a runtime key and a bootstrap-only key; bootstrap must stay untouched.
	res := SyncEnvFile(path, map[string]string{
		"default_image": "ghcr.io/example/ci:1",
		"database_url":  "postgres://must-not-change",
		"log_retention": "48h",
	}, []string{"database_url"})
	if res.Status != "synced" || res.Error != "" {
		t.Fatalf("SyncEnvFile = %+v", res)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 0600", fi.Mode().Perm())
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	for _, want := range []string{
		"# Header comment",
		"KERN_DATABASE_URL=postgres://keep",
		"CUSTOM_FLAG=hello",
		"KERN_DEFAULT_IMAGE=ghcr.io/example/ci:1",
		"KERN_LOG_RETENTION=48h",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in:\n%s", want, s)
		}
	}
	if strings.Contains(s, "must-not-change") {
		t.Fatalf("bootstrap key was overwritten:\n%s", s)
	}

	// Drift detection flags manual edit.
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(s, "48h", "99h")), 0o600); err != nil {
		t.Fatal(err)
	}
	drifted, err := DetectDrift(path, map[string]string{"default_image": "ghcr.io/example/ci:1", "log_retention": "48h"})
	if err != nil || len(drifted) != 1 || drifted[0] != "log_retention" {
		t.Fatalf("DetectDrift = %v err=%v", drifted, err)
	}

	// Backup retention stays bounded at 5.
	for i := range 8 {
		val := "24h"
		if i%2 == 0 {
			val = "36h"
		}
		r := SyncEnvFile(path, map[string]string{"log_retention": val}, nil)
		if r.Status != "synced" {
			t.Fatalf("iter %d sync failed: %+v", i, r)
		}
	}
	baks, _ := filepath.Glob(path + ".bak.*")
	if len(baks) > maxEnvBackups {
		t.Fatalf("backups = %d, want <= %d", len(baks), maxEnvBackups)
	}

	// Unset removes managed runtime key cleanly.
	r := SyncEnvFile(path, nil, []string{"log_retention"})
	if r.Status != "synced" {
		t.Fatalf("unset sync = %+v", r)
	}
	after, _ := ReadEnvFile(path)
	if _, exists := after["KERN_LOG_RETENTION"]; exists {
		t.Fatalf("KERN_LOG_RETENTION should have been removed: %v", after)
	}
}

func TestSyncEnvFileSymlinkUnconfiguredAndConcurrent(t *testing.T) {
	if res := SyncEnvFile("", map[string]string{"default_image": "x"}, nil); res.Status != "unconfigured" {
		t.Fatalf("empty path status = %+v, want unconfigured", res)
	}

	dir := t.TempDir()
	realFile := filepath.Join(dir, "real.env")
	link := filepath.Join(dir, "link.env")
	_ = os.WriteFile(realFile, []byte("KERN_DEFAULT_IMAGE=old\n"), 0o600)
	if err := os.Symlink(realFile, link); err != nil {
		t.Fatal(err)
	}
	if res := SyncEnvFile(link, map[string]string{"default_image": "new"}, nil); res.Status != "error" {
		t.Fatalf("symlink sync must fail, got %+v", res)
	}

	// Concurrent writers never corrupt or lose file.
	target := filepath.Join(dir, "conc.env")
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			val := "ubuntu:24.04"
			if n%2 == 0 {
				val = "ubuntu:22.04"
			}
			res := SyncEnvFile(target, map[string]string{"default_image": val}, nil)
			if res.Status != "synced" {
				t.Errorf("concurrent sync %d failed: %+v", n, res)
			}
		}(i)
	}
	wg.Wait()
	m, err := ReadEnvFile(target)
	if err != nil || (m["KERN_DEFAULT_IMAGE"] != "ubuntu:24.04" && m["KERN_DEFAULT_IMAGE"] != "ubuntu:22.04") {
		t.Fatalf("concurrent ReadEnvFile = %v err=%v", m, err)
	}
}
