package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

func TestStaleWorkspaceContainer(t *testing.T) {
	const live = "526e4794-9f35-48e4-b6f6-c15639082edc"
	labels := "dev.cloudreve.role=test,dev.cloudreve.worktree=/github/workspaces/" + live + "/cli"
	if staleWorkspaceContainer(labels, func(id string) bool { return id == live }) {
		t.Fatal("container pointing at a live workspace must stay")
	}
	if !staleWorkspaceContainer(labels, func(string) bool { return false }) {
		t.Fatal("container pointing at a gone workspace must go")
	}
	if staleWorkspaceContainer("com.docker.compose.project=cal", func(string) bool { return false }) {
		t.Fatal("a container with no workspace label is not ours to remove")
	}
}

func TestSweepWorkspaces(t *testing.T) {
	root := t.TempDir()
	old := time.Now().Add(-48 * time.Hour)
	mk := func(name string, mtime time.Time) {
		d := filepath.Join(root, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(d, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	mk("stale-job-dir", old)        // removed
	mk("fresh-job-dir", time.Now()) // kept: too new
	mk("_cache", old)               // kept: managed cache
	mk("_actions", old)             // kept: managed cache
	if err := os.WriteFile(filepath.Join(root, "image-usage.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	a := &Agent{cfg: Config{WorkRoot: root}, log: zap.NewNop()}
	a.sweepWorkspaces()

	for _, gone := range []string{"stale-job-dir"} {
		if _, err := os.Stat(filepath.Join(root, gone)); !os.IsNotExist(err) {
			t.Errorf("%s should be removed", gone)
		}
	}
	for _, kept := range []string{"fresh-job-dir", "_cache", "_actions", "image-usage.json"} {
		if _, err := os.Stat(filepath.Join(root, kept)); err != nil {
			t.Errorf("%s should be kept: %v", kept, err)
		}
	}
}

func TestSweepBoundedCache(t *testing.T) {
	root := t.TempDir()
	cache := filepath.Join(root, "_cache")
	old := time.Now().Add(-48 * time.Hour)
	write := func(name string, size int, mtime time.Time) string {
		p := filepath.Join(cache, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		return p
	}
	oldBig := write("old.bin", 600, old)
	newBig := write("new.bin", 600, time.Now())

	// Cap of 700 bytes against 1200 total: the oldest file goes, the fresh
	// one stays even though it alone nearly fills the cap.
	a := &Agent{cfg: Config{WorkRoot: root, CacheMaxBytes: 700}, log: zap.NewNop()}
	a.sweepBoundedCache()
	if _, err := os.Stat(oldBig); !os.IsNotExist(err) {
		t.Error("oldest cache file should be evicted")
	}
	if _, err := os.Stat(newBig); err != nil {
		t.Error("fresh cache file should be kept")
	}

	// A job in flight freezes eviction entirely.
	write("old2.bin", 600, old)
	a.active.Store(1)
	a.sweepBoundedCache()
	a.active.Store(0)
	if _, err := os.Stat(filepath.Join(cache, "old2.bin")); err != nil {
		t.Error("cache bound must not run while a job is active")
	}

	// Zero cap disables the bound.
	write("old3.bin", 600, old)
	a.cfg.CacheMaxBytes = 0
	a.sweepBoundedCache()
	if _, err := os.Stat(filepath.Join(cache, "old2.bin")); err != nil {
		t.Error("cache bound disabled must evict nothing")
	}
}

func TestSweepBoundedCacheForBytes(t *testing.T) {
	root := t.TempDir()
	cache := filepath.Join(root, "_cache", "gocache")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(cache, "old.bin")
	newPath := filepath.Join(cache, "new.bin")
	for _, p := range []string{oldPath, newPath} {
		if err := os.WriteFile(p, make([]byte, 500), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(oldPath, old, old); err != nil {
		t.Fatal(err)
	}
	a := &Agent{cfg: Config{WorkRoot: root}, log: zap.NewNop()}
	a.sweepBoundedCacheForBytes(400)
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatal("oldest cache unit should be evicted to meet the byte target")
	}
	if _, err := os.Stat(newPath); err != nil {
		t.Fatalf("fresh cache unit should remain: %v", err)
	}
}

// A latched disk gate keeps claims paused until free space reaches the
// threshold + hysteresis margin. Reclaim must use that same target even when
// base pressure is already gone (e.g. 10.8% free against a 10% threshold).
func TestMaybePruneDiskUsesResumeTarget(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	root := t.TempDir()
	cache := filepath.Join(root, "_cache", "gocache")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(cache, "old.bin")
	if err := os.WriteFile(oldPath, make([]byte, 500), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(oldPath, old, old); err != nil {
		t.Fatal(err)
	}

	oldProbe := diskSpaceFn
	diskSpaceFn = func(string) (int64, int64) { return 108, 1000 } // 10.8% free
	defer func() { diskSpaceFn = oldProbe }()

	a := &Agent{
		cfg: Config{
			WorkRoot:               root,
			DiskMinFreePct:         10,
			DiskCriticalFreePct:    5,
			DiskCriticalFloorBytes: 0,
			CacheMaxBytes:          1 << 30,
		},
		log:      zap.NewNop(),
		dockerFn: func() bool { return false },
	}
	a.diskPaused.Store(true)
	a.maybePruneDisk(context.Background())
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatal("latched disk gate above base threshold should still trigger cache reclaim")
	}
}

// Extracted module trees, tool installs and action checkouts are atomic:
// eviction removes the whole entry or leaves it intact — never loose
// files inside one (go stamps module files with old mtimes, so file-level
// eviction shredded gomod first on the fleet).
func TestSweepBoundedCacheAtomicUnits(t *testing.T) {
	root := t.TempDir()
	cache := filepath.Join(root, "_cache")
	old := time.Now().Add(-48 * time.Hour)
	write := func(name string, size int, mtime time.Time) {
		p := filepath.Join(cache, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	write("gomod/github.com/foo/bar@v1.0.0/a.go", 300, old)
	write("gomod/github.com/foo/bar@v1.0.0/sub/b.go", 300, old)
	write("gomod/github.com/foo/baz@v2.0.0/c.go", 300, time.Now())
	write("_toolcache/go/1.26.10/x64/bin/go", 100, old)
	write("_toolcache/go/1.26.10.complete", 10, old)
	write("gocache/aa/newer", 290, time.Now())

	// Total 1300 against a 600 cap: evicts the cold module tree (600),
	// then the cold tool install (110) — the marker dies with it. The
	// fresh module and flat-section file stay.
	a := &Agent{cfg: Config{WorkRoot: root, CacheMaxBytes: 600}, log: zap.NewNop()}
	a.sweepBoundedCache()

	for _, gone := range []string{
		"gomod/github.com/foo/bar@v1.0.0",
		"_toolcache/go/1.26.10",
		"_toolcache/go/1.26.10.complete",
	} {
		if _, err := os.Stat(filepath.Join(cache, gone)); !os.IsNotExist(err) {
			t.Errorf("%s should be evicted whole", gone)
		}
	}
	for _, kept := range []string{
		"gomod/github.com/foo/baz@v2.0.0/c.go",
		"gocache/aa/newer",
	} {
		if _, err := os.Stat(filepath.Join(cache, kept)); err != nil {
			t.Errorf("%s should be kept: %v", kept, err)
		}
	}
}

// _repos mirrors back live job worktrees: they sit outside the cache bound
// entirely — an evicted mirror leaves every running job's .git dangling.
func TestSweepBoundedCacheKeepsRepos(t *testing.T) {
	root := t.TempDir()
	cache := filepath.Join(root, "_cache")
	old := time.Now().Add(-48 * time.Hour)
	write := func(name string, size int, mtime time.Time) {
		p := filepath.Join(cache, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	write("_repos/54b6061956feb41d.git/objects/aa/bb", 500, old)
	write("buildx/instances/kern", 300, old.Add(-24*time.Hour))
	write("gocache/aa/old", 600, old)

	a := &Agent{cfg: Config{WorkRoot: root, CacheMaxBytes: 100}, log: zap.NewNop()}
	a.sweepBoundedCache()

	if _, err := os.Stat(filepath.Join(cache, "_repos/54b6061956feb41d.git/objects/aa/bb")); err != nil {
		t.Error("_repos mirror must survive cache eviction")
	}
	// The oldest file of all, yet evicting it breaks every docker build.
	if _, err := os.Stat(filepath.Join(cache, "buildx/instances/kern")); err != nil {
		t.Error("shared buildx builder metadata must survive cache eviction")
	}
	if _, err := os.Stat(filepath.Join(cache, "gocache/aa/old")); !os.IsNotExist(err) {
		t.Error("ordinary cache entries should still be evicted")
	}
}

func TestCacheEvictionUnit(t *testing.T) {
	cases := []struct {
		rel  string
		want string
		dir  bool
	}{
		{"gomod/github.com/foo/bar@v1.0.0/a.go", "gomod/github.com/foo/bar@v1.0.0", true},
		{"gomod/cache/download/github.com/foo/@v/v1.0.0.zip", "gomod/cache/download/github.com/foo/@v", true},
		{"gomod/cache/lock", "gomod/cache/lock", false},
		{"_toolcache/go/1.26.10/x64/bin/go", "_toolcache/go/1.26.10", true},
		{"_toolcache/go/1.26.10.complete", "_toolcache/go/1.26.10", true},
		{"_actions/actions__checkout__abc123/dist/index.js", "_actions/actions__checkout__abc123", true},
		{"ms-playwright/chromium-1187/chrome-linux/chrome", "ms-playwright/chromium-1187", true},
		{"cargo/registry/src/index.crates.io-6f1b/serde-1.0.0/src/lib.rs", "cargo/registry/src/index.crates.io-6f1b/serde-1.0.0", true},
		{"cargo/registry/cache/index.crates.io-6f1b/serde-1.0.0.crate", "cargo/registry/cache/index.crates.io-6f1b/serde-1.0.0.crate", false},
		{"cargo/registry/index/index.crates.io-6f1b/.cache/se/rd/serde", "cargo/registry/index/index.crates.io-6f1b/.cache/se/rd/serde", false},
		{"cargo/git/db/foo-abc123/objects/pack/p1", "cargo/git/db/foo-abc123", true},
		{"cargo/git/checkouts/foo-abc123/def456/build.rs", "cargo/git/checkouts/foo-abc123", true},
		{"cargo/credentials.toml", "cargo/credentials.toml", false},
		{"gocache/aa/bb0123", "gocache/aa/bb0123", false},
		{"pnpm-store/v3/files/ab/cd", "pnpm-store/v3/files/ab/cd", false},
		{"unknown-section/sub/file", "unknown-section/sub", true},
		{"loose.bin", "loose.bin", false},
	}
	for _, c := range cases {
		got, dir := cacheEvictionUnit("/root", c.rel)
		if want := filepath.Join("/root", c.want); got != want || dir != c.dir {
			t.Errorf("cacheEvictionUnit(%q) = %q,%v want %q,%v", c.rel, got, dir, want, c.dir)
		}
	}
}

func TestDiskUnderPressure(t *testing.T) {
	cases := []struct {
		free, total int64
		pct         float64
		want        bool
	}{
		{5 << 30, 100 << 30, 10, true},   // 5% free < 10%
		{20 << 30, 100 << 30, 10, false}, // 20% free
		{5 << 30, 100 << 30, 0, false},   // disabled
		{0, 0, 10, false},                // statfs failure
	}
	for _, c := range cases {
		if got := diskUnderPressure(c.free, c.total, c.pct); got != c.want {
			t.Errorf("diskUnderPressure(%d,%d,%v) = %v, want %v", c.free, c.total, c.pct, got, c.want)
		}
	}
}

func TestDiskCritical(t *testing.T) {
	cases := []struct {
		free, total int64
		pct         float64
		floor       int64
		want        bool
	}{
		{4 << 30, 100 << 30, 5, 2 << 30, true},  // 4% < 5%
		{1 << 30, 100 << 30, 0, 2 << 30, true},  // floor trips with pct off
		{4 << 30, 100 << 30, 0, 10 << 30, true}, // below floor alone
		{6 << 30, 100 << 30, 5, 2 << 30, false}, // inside both bounds
		{4 << 30, 100 << 30, 0, 0, false},       // fully disabled
	}
	for _, c := range cases {
		if got := diskCritical(c.free, c.total, c.pct, c.floor); got != c.want {
			t.Errorf("diskCritical(%d,%d,%v,%d) = %v, want %v", c.free, c.total, c.pct, c.floor, got, c.want)
		}
	}
}

// The critical tier runs the same sweeps at tighter horizons: 2h-old
// workspaces and a halved cache floor reclaim what the warn tier leaves.
func TestCriticalSweepHorizons(t *testing.T) {
	root := t.TempDir()
	recent := time.Now().Add(-3 * time.Hour) // stale for 2h, fresh for 24h
	mk := func(name string, mtime time.Time) {
		d := filepath.Join(root, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(d, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	mk("job-dir", recent)

	a := &Agent{cfg: Config{WorkRoot: root}, log: zap.NewNop()}
	a.sweepWorkspaces() // warn-tier horizon keeps it
	if _, err := os.Stat(filepath.Join(root, "job-dir")); err != nil {
		t.Fatal("warn tier must keep a 3h-old workspace")
	}
	a.sweepWorkspacesOlderThan(criticalWorkspaceAge)
	if _, err := os.Stat(filepath.Join(root, "job-dir")); !os.IsNotExist(err) {
		t.Fatal("critical tier must sweep a 3h-old workspace")
	}
}

func TestJobActive(t *testing.T) {
	a := &Agent{}
	if a.jobActive("kern-svc-abc-svc") {
		t.Fatal("empty activeJobs must report inactive")
	}
	id := "123e4567-e89b-42d3-a456-426614174000"
	a.activeJobs.Store(id, struct{}{})
	for _, name := range []string{"kern-svc-" + id + "-postgres", "kern-job-" + id + "-1", "kern-svc-" + id} {
		if !a.jobActive(name) {
			t.Fatalf("expected active: %s", name)
		}
	}
	for _, name := range []string{"kern-svc-deadbeef-postgres", "kern-runner", "kern-svc-123e4567-e89b-42d3-a456-426614174001-postgres"} {
		if a.jobActive(name) {
			t.Fatalf("expected inactive: %s", name)
		}
	}
}

func TestSweepTmpStale(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	stale := filepath.Join(tmp, "pytest-of-root")
	fresh := filepath.Join(tmp, "trivy-scan-1")
	keep := filepath.Join(tmp, "gha-gocache")
	for _, d := range []string{stale, fresh, keep} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-48 * time.Hour)
	for _, d := range []string{stale, keep} {
		if err := os.Chtimes(d, old, old); err != nil {
			t.Fatal(err)
		}
	}
	a := &Agent{log: zap.NewNop()}
	a.sweepTmpStale(24 * time.Hour)
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("stale pytest dir survived")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("fresh trivy dir removed")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("gha-gocache removed — operator path must stay")
	}
}

// A fetch or unpack interrupted mid-install leaves a <ver> dir with no
// done-marker; actions report it cached and jobs fail missing_binary
// (issue #286, ci-runner-906's empty Java toolcache). The sweep removes
// markerless versions and the now-empty tool dirs — but never while a job
// is active, since an in-flight install is markerless by definition.
func TestSweepToolcacheIncomplete(t *testing.T) {
	root := t.TempDir()
	tc := filepath.Join(root, "_cache", "_toolcache")
	file := func(rel string) {
		p := filepath.Join(tc, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dir := func(rel string) {
		if err := os.MkdirAll(filepath.Join(tc, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	file("go/1.26.10/x64/bin/go")
	file("go/1.26.10/x64.complete") // arch marker: complete
	dir("python/3.12.0")
	file("python/3.12.0.complete") // arch-less sibling marker: complete
	file("Java_Temurin-Hotspot_jdk/21.0.13-9.0.LTS/x64/bin/java")
	// markerless: evicted, leaving the tool dir empty -> also removed
	dir("Empty_Tool") // empty tool dir: removed

	a := &Agent{cfg: Config{WorkRoot: root}, log: zap.NewNop()}
	a.sweepToolcacheIncomplete()

	for _, kept := range []string{
		"go/1.26.10",
		"python/3.12.0",
		"python/3.12.0.complete",
	} {
		if _, err := os.Stat(filepath.Join(tc, kept)); err != nil {
			t.Errorf("%s should be kept: %v", kept, err)
		}
	}
	for _, gone := range []string{
		"Java_Temurin-Hotspot_jdk/21.0.13-9.0.LTS",
		"Java_Temurin-Hotspot_jdk",
		"Empty_Tool",
	} {
		if _, err := os.Stat(filepath.Join(tc, gone)); !os.IsNotExist(err) {
			t.Errorf("%s should be removed", gone)
		}
	}

	// An in-flight job freezes the sweep — its installs are markerless.
	dir("rust/1.80.0")
	a.active.Store(1)
	a.sweepToolcacheIncomplete()
	a.active.Store(0)
	if _, err := os.Stat(filepath.Join(tc, "rust/1.80.0")); err != nil {
		t.Error("toolcache sweep must not run while a job is active")
	}
}

// #333: BuildKit keep-storage renders an 8 GiB default and honors the config cap.
func TestBuildxKeep(t *testing.T) {
	a := &Agent{}
	if got := a.buildxKeep(); got != fmt.Sprint(8<<30) {
		t.Fatalf("default keep = %q, want %d", got, 8<<30)
	}
	a.cfg.BuildxKeepBytes = 5 << 30
	if got := a.buildxKeep(); got != fmt.Sprint(5<<30) {
		t.Fatalf("keep = %q", got)
	}
}

func TestBuildkitdTOMLAndPruneCmd(t *testing.T) {
	toml := renderBuildkitdTOML(8 << 30)
	for _, want := range []string{"gc = true", "gckeepstorage = 8192", "keepBytes = 8589934592", "all = true"} {
		if !strings.Contains(toml, want) {
			t.Fatalf("buildkitd.toml missing %q:\n%s", want, toml)
		}
	}
	root := t.TempDir()
	cmd := buildxPruneCmd(context.Background(), root, "8589934592")
	joined := strings.Join(cmd.Args, " ")
	if !strings.Contains(joined, "buildx prune --builder kern -af --keep-storage 8589934592") {
		t.Fatalf("unexpected buildx prune args: %s", joined)
	}
	wantEnv := "BUILDX_CONFIG=" + filepath.Join(cacheDir(root), "buildx")
	found := false
	for _, kv := range cmd.Env {
		if kv == wantEnv {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("buildx prune missing env %q", wantEnv)
	}
}

func TestSelectStaleJobImages(t *testing.T) {
	now := time.Now()
	old := now.Add(-100 * time.Hour)
	fresh := now.Add(-2 * time.Hour)
	rows := []dockerImageRow{
		{ID: "sha256:stale-app", Ref: "app-build:old", CreatedAt: old},
		{ID: "sha256:stale-none", Ref: "<none>:<none>", CreatedAt: old},
		{ID: "sha256:fresh-app", Ref: "app-build:new", CreatedAt: fresh},
		{ID: "sha256:ledger", Ref: "ubuntu:24.04", CreatedAt: old},
		{ID: "sha256:prepull", Ref: "golang:1.27", CreatedAt: old},
		{ID: "sha256:active", Ref: "postgres:16", CreatedAt: old},
		{ID: "sha256:buildkit", Ref: "moby/buildkit:buildx-stable-1", CreatedAt: old},
		{ID: "sha256:runner", Ref: "ghcr.io/dvorinka/kern-runner:v1.5.0", CreatedAt: old},
		{ID: "sha256:egress", Ref: "kern-egress:local", CreatedAt: old},
	}
	inUse := map[string]bool{"postgres:16": true}
	protected := map[string]bool{"ubuntu:24.04": true, "golang:1.27": true}
	got := selectStaleJobImages(rows, inUse, protected, now.Add(-72*time.Hour))
	if len(got) != 2 || got[0] != "app-build:old" || got[1] != "sha256:stale-none" {
		t.Fatalf("selectStaleJobImages = %v, want [app-build:old sha256:stale-none]", got)
	}
}

func TestSweepLegacyCacheDirsAt(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "cache")

	oldStamp := time.Now().Add(-10 * 24 * time.Hour).Unix()
	recentStamp := time.Now().Add(-24 * time.Hour).Unix()

	expiredDir := fmt.Sprintf("%s.legacy-%d", link, oldStamp)
	recentDir := fmt.Sprintf("%s.legacy-%d", link, recentStamp)
	targetDir := filepath.Join(dir, "real-target")
	symlinkLegacy := fmt.Sprintf("%s.legacy-%d", link, oldStamp-100)

	for _, d := range []string{expiredDir, recentDir, targetDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(expiredDir, "stale"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recentDir, "keep"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "target"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(targetDir, symlinkLegacy); err != nil {
		t.Fatal(err)
	}

	sweepLegacyCacheDirsAt(link, legacyCacheDirAge, zap.NewNop())

	if _, err := os.Stat(expiredDir); !os.IsNotExist(err) {
		t.Errorf("expired legacy dir %s should be removed", expiredDir)
	}
	if _, err := os.Stat(recentDir); err != nil {
		t.Errorf("recent legacy dir %s should be kept: %v", recentDir, err)
	}
	if _, err := os.Lstat(symlinkLegacy); err != nil {
		t.Errorf("symlink %s should not be removed: %v", symlinkLegacy, err)
	}
	if _, err := os.Stat(filepath.Join(targetDir, "target")); err != nil {
		t.Errorf("symlink target should remain intact: %v", err)
	}
}

func TestTrashDirAndSweepTrash(t *testing.T) {
	root := t.TempDir()
	jobDir := filepath.Join(root, "job-1")
	if err := os.MkdirAll(filepath.Join(jobDir, "workspace"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(jobDir, "workspace", "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var got string
	e := &executor{
		cfg:     Config{WorkRoot: root},
		trashFn: func(p string) { got = p },
	}
	e.trashDir(jobDir)
	if _, err := os.Stat(jobDir); !os.IsNotExist(err) {
		t.Fatalf("jobDir should be renamed out of WorkRoot immediately: %v", err)
	}
	if got == "" || !strings.HasPrefix(got, filepath.Join(root, "_trash")) {
		t.Fatalf("trashFn got %q, want path under _trash", got)
	}
	if _, err := os.Stat(got); err != nil {
		t.Fatalf("trashed dir missing before sweep: %v", err)
	}
	a := &Agent{cfg: Config{WorkRoot: root}, log: zap.NewNop()}
	a.sweepTrash()
	if _, err := os.Stat(got); !os.IsNotExist(err) {
		t.Fatalf("sweepTrash did not remove %s: %v", got, err)
	}
}
