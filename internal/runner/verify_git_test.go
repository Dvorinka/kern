package runner

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Sandboxed jobs chown their workspace to jobUID, while the runner-owned
// checkout verification runs as root: git must be invoked with a wildcard
// safe.directory override or every pull_request/fork job fails verification.
func TestVerifyGitWorkspaceOverridesDubiousOwnership(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake git shim uses a POSIX shell")
	}
	ws := t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	shim := `#!/bin/sh
for a in "$@"; do
  case "$a" in
    safe.directory=*) echo true; exit 0 ;;
  esac
done
echo "fatal: detected dubious ownership in repository" >&2
exit 128
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := verifyGitWorkspace(context.Background(), ws); err != nil {
		t.Fatalf("verifyGitWorkspace without safe.directory override: %v", err)
	}
	if _, err := os.Stat(filepath.Join(bin, "git")); err != nil || !strings.Contains(shim, "safe.directory") {
		t.Fatal("test shim not installed")
	}
}
