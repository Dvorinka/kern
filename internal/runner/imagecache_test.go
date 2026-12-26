package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

func TestImagePullPolicyMatrix(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-14 * time.Minute)
	stale := now.Add(-15 * time.Minute)
	longAgo := now.Add(-time.Hour)

	cases := []struct {
		name     string
		policy   string
		image    string
		exists   bool
		lastPull time.Time
		want     bool
	}{
		{"always missing", PullPolicyAlways, "ubuntu:24.04", false, time.Time{}, true},
		{"always present", PullPolicyAlways, "ubuntu:24.04", true, recent, true},
		{"if-not-present missing", PullPolicyIfNotPresent, "ubuntu:24.04", false, time.Time{}, true},
		{"if-not-present present", PullPolicyIfNotPresent, "ubuntu:24.04", true, longAgo, false},
		{"smart missing mutable", PullPolicySmart, "ubuntu:24.04", false, recent, true},
		{"smart digest present", PullPolicySmart, "ghcr.io/o/i@sha256:abc", true, longAgo, false},
		{"smart digest missing", PullPolicySmart, "ghcr.io/o/i@sha256:abc", false, time.Time{}, true},
		{"smart semver present", PullPolicySmart, "node:22.1.0", true, longAgo, false},
		{"smart v-semver present", PullPolicySmart, "ghcr.io/o/i:v1.2.3", true, longAgo, false},
		{"smart semver suffix present", PullPolicySmart, "ghcr.io/o/i:1.2.3-alpine", true, longAgo, false},
		{"smart mutable recent", PullPolicySmart, "ubuntu:24.04", true, recent, false},
		{"smart mutable at ttl", PullPolicySmart, "ubuntu:24.04", true, stale, true},
		{"smart mutable never pulled", PullPolicySmart, "ubuntu:24.04", true, time.Time{}, true},
		{"smart untagged present", PullPolicySmart, "ubuntu", true, recent, false},
		{"smart untagged stale", PullPolicySmart, "ubuntu", true, stale, true},
		{"invalid policy defaults smart recent", "bogus", "ubuntu:24.04", true, recent, false},
		{"invalid policy defaults smart stale", "bogus", "ubuntu:24.04", true, stale, true},
		{"case-insensitive policy", " ALWAYS ", "ubuntu:24.04", true, recent, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := imagePullNeeded(c.policy, c.image, c.exists, c.lastPull, now); got != c.want {
				t.Fatalf("imagePullNeeded(%q, %q, exists=%v, last=%v) = %v, want %v",
					c.policy, c.image, c.exists, c.lastPull, got, c.want)
			}
		})
	}
	if got := NormalizePullPolicy(""); got != PullPolicySmart {
		t.Fatalf("empty policy = %q", got)
	}
}

func newImageTestExecutor(t *testing.T, image string) *executor {
	t.Helper()
	cfg := Config{WorkRoot: t.TempDir()}
	claim := &Claim{}
	claim.Job.Image = image
	claim.Job.ID = "image-meta-test"
	e, err := newJobExecutor(cfg, &client{}, claim, nil, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestImageMetadataCacheHitAndInvalidation(t *testing.T) {
	e := newImageTestExecutor(t, "ubuntu:24.04")
	ctx := context.Background()

	id := "sha256:one"
	imagePath := "/usr/local/bin:/usr/bin"
	probeCalls, inspectCalls := 0, 0
	home := "/home/runner"
	hasBash := true
	e.imageInspectFn = func(context.Context, string) (string, string, error) {
		inspectCalls++
		return id, imagePath, nil
	}
	e.imageProbeFn = func(context.Context, string) (imageProbeResult, error) {
		probeCalls++
		return imageProbeResult{Home: home, HasBash: hasBash}, nil
	}

	meta := e.imageMetadata(ctx)
	if meta.Path != imagePath || meta.Home != home || !meta.HasBash {
		t.Fatalf("first metadata = %+v", meta)
	}
	if probeCalls != 1 || inspectCalls != 1 {
		t.Fatalf("first lookup: probe=%d inspect=%d, want 1/1", probeCalls, inspectCalls)
	}

	// Same image ID: hit memory cache, no throwaway probe.
	meta = e.imageMetadata(ctx)
	if meta.Path != imagePath || meta.Home != home || !meta.HasBash {
		t.Fatalf("cached metadata = %+v", meta)
	}
	if probeCalls != 1 || inspectCalls != 2 {
		t.Fatalf("cache hit: probe=%d inspect=%d, want 1/2", probeCalls, inspectCalls)
	}

	// Repushed tag resolves to a new image ID: invalidate and re-probe.
	id = "sha256:two"
	imagePath = "/opt/bin:/usr/bin"
	home = "/home/other"
	hasBash = false
	meta = e.imageMetadata(ctx)
	if meta.Path != imagePath || meta.Home != home || meta.HasBash {
		t.Fatalf("invalidated metadata = %+v", meta)
	}
	if probeCalls != 2 || inspectCalls != 3 {
		t.Fatalf("new image id: probe=%d inspect=%d, want 2/3", probeCalls, inspectCalls)
	}

	// Same ID but changed inspected PATH (defensive metadata-change check).
	imagePath = "/opt/bin2:/usr/bin"
	meta = e.imageMetadata(ctx)
	if meta.Path != imagePath {
		t.Fatalf("changed path metadata = %+v", meta)
	}
	if probeCalls != 3 {
		t.Fatalf("changed metadata: probe=%d, want 3", probeCalls)
	}

	// Persisted JSON cache is loaded for a fresh work root without probing.
	root := t.TempDir()
	if err := os.WriteFile(imageMetadataPath(root), []byte(`{"sha256:disk":{"path":"/disk/bin","home":"/home/disk","has_bash":true,"last_used":1}}`), 0o640); err != nil {
		t.Fatal(err)
	}
	cfg := Config{WorkRoot: root}
	claim := &Claim{}
	claim.Job.Image = "ubuntu:24.04"
	claim.Job.ID = "image-disk-test"
	diskExec, err := newJobExecutor(cfg, &client{}, claim, nil, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	diskProbes := 0
	diskExec.imageInspectFn = func(context.Context, string) (string, string, error) {
		return "sha256:disk", "/disk/bin", nil
	}
	diskExec.imageProbeFn = func(context.Context, string) (imageProbeResult, error) {
		diskProbes++
		return imageProbeResult{}, nil
	}
	diskMeta := diskExec.imageMetadata(ctx)
	if diskMeta.Path != "/disk/bin" || diskMeta.Home != "/home/disk" || !diskMeta.HasBash {
		t.Fatalf("disk metadata = %+v", diskMeta)
	}
	if diskProbes != 0 {
		t.Fatalf("disk cache hit ran %d probes, want 0", diskProbes)
	}
}

func TestImageMetadataCacheBoundsAndRoundTrip(t *testing.T) {
	entries := map[string]imageMetadata{}
	for i := 1; i <= 5; i++ {
		entries["sha256:"+string(rune('0'+i))] = imageMetadata{
			Path: "/usr/bin", LastUsed: int64(i),
		}
	}
	pruneImageMetadata(entries, 2, 0)
	if len(entries) != 2 {
		t.Fatalf("entry-bound cache has %d entries, want 2", len(entries))
	}
	if _, ok := entries["sha256:5"]; !ok {
		t.Fatal("newest entry evicted")
	}
	if _, ok := entries["sha256:1"]; ok {
		t.Fatal("oldest entry kept")
	}

	byteEntries := map[string]imageMetadata{}
	for i := 0; i < 5; i++ {
		byteEntries["sha256:byte-"+string(rune('a'+i))] = imageMetadata{
			Path:     strings.Repeat("x", 120),
			LastUsed: int64(i + 1),
		}
	}
	pruneImageMetadata(byteEntries, 100, 400)
	data, err := json.Marshal(byteEntries)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > 400 {
		t.Fatalf("byte-bound cache = %d bytes, want <= 400", len(data))
	}

	root := t.TempDir()
	persist := map[string]imageMetadata{
		"sha256:keep": {Path: "/bin", Home: "/home/u", HasBash: true, LastUsed: 10},
	}
	saveImageMetadataFile(root, persist)
	loaded := loadImageMetadataFile(root)
	got, ok := loaded["sha256:keep"]
	if !ok || got.Path != "/bin" || got.Home != "/home/u" || !got.HasBash {
		t.Fatalf("loaded metadata = %+v", loaded)
	}
}

func TestResetCmdFilesGoSide(t *testing.T) {
	e := newImageTestExecutor(t, "ubuntu:24.04")
	e.enc.persistPaths([]string{"/opt/custom/bin"})
	cmd := e.cmdDir()
	stale := map[string]string{
		"GITHUB_ENV":    "OLD_ENV=1\n",
		"GITHUB_OUTPUT": "old=out\n",
		"STEP_SUMMARY":  "old summary\n",
		"GITHUB_STATE":  "OLD_STATE=1\n",
	}
	for name, content := range stale {
		if err := os.WriteFile(filepath.Join(cmd, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cmd, "PATH_LINES"), []byte("/stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	e.resetCmdFiles()

	for name := range stale {
		p := filepath.Join(cmd, name)
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("%s missing after reset: %v", name, err)
		}
		if len(data) != 0 {
			t.Fatalf("%s not cleared: %q", name, data)
		}
	}
	pathData, err := os.ReadFile(filepath.Join(cmd, "PATH_LINES"))
	if err != nil {
		t.Fatal(err)
	}
	if string(pathData) != "/opt/custom/bin\n" {
		t.Fatalf("PATH_LINES after reset = %q", pathData)
	}
}

func TestPullSmartDecisionAndBackgroundDedup(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	stale := now.Add(-20 * time.Minute)
	fresh := now.Add(-5 * time.Minute)

	// Cached stale mutable tag refreshes asynchronously without blocking.
	if s, a := pullSmartDecision(PullPolicySmart, "ubuntu:24.04", true, stale, now); s || !a {
		t.Fatalf("smart stale present = (%v,%v), want (false,true)", s, a)
	}
	// Missing image always pulls synchronously.
	if s, a := pullSmartDecision(PullPolicySmart, "ubuntu:24.04", false, fresh, now); !s || a {
		t.Fatalf("smart missing = (%v,%v), want (true,false)", s, a)
	}
	// Always policy stays synchronous.
	if s, a := pullSmartDecision(PullPolicyAlways, "ubuntu:24.04", true, fresh, now); !s || a {
		t.Fatalf("always present = (%v,%v), want (true,false)", s, a)
	}
	// Single-flight background pull dedup.
	release := make(chan struct{})
	started := make(chan struct{})
	img := "test-swr-dedup:latest"
	if !triggerBackgroundPull(img, func(context.Context) error {
		close(started)
		<-release
		return nil
	}) {
		t.Fatal("first background pull should start")
	}
	<-started
	if triggerBackgroundPull(img, func(context.Context) error { return nil }) {
		t.Fatal("duplicate concurrent background pull should be skipped")
	}
	close(release)
}
