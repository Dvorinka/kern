package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

func TestSelfCheckReportsBrokenMirrorAndStaleWorkspace(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "_cache", "_repos", "deadbeef.git"), 0o755); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(root, "old-job-dir")
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	a := New(Config{WorkRoot: root, Concurrency: 1}, zap.NewNop())
	rep := a.selfCheck(context.Background())
	joined := strings.Join(rep.Issues, "\n")
	if rep.BrokenMirrors != 1 || !strings.Contains(joined, "broken git mirror") {
		t.Fatalf("broken mirror not reported: %+v", rep)
	}
	if rep.StaleWorkspaces != 1 || !strings.Contains(joined, "stale job workspace") {
		t.Fatalf("stale workspace not reported: %+v", rep)
	}
}

func TestSelfCheckHealthyWorkRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "_cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	a := New(Config{WorkRoot: root, Concurrency: 1}, zap.NewNop())
	rep := a.selfCheck(context.Background())
	if len(rep.Issues) != 0 {
		t.Fatalf("healthy work root reported issues: %+v", rep)
	}
}
