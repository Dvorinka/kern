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

func TestMirrorFetchArgsNeverShallowsAndHealsShallowMirror(t *testing.T) {
	has := func(args []string, want string) bool {
		for _, a := range args {
			if a == want {
				return true
			}
		}
		return false
	}
	for _, tc := range []struct {
		name       string
		needTags   bool
		shallow    bool
		wantUnsha  bool
		wantTags   bool
		wantNoTags bool
	}{
		{"routine on full mirror", false, false, false, false, true},
		{"tags on full mirror", true, false, false, true, false},
		{"routine heals shallow mirror", false, true, true, false, true},
		{"tags heals shallow mirror", true, true, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := mirrorFetchArgs("refs/pull/1/head", tc.needTags, tc.shallow)
			if has(args, "--depth=1") || has(args, "--depth") {
				t.Fatalf("mirror fetch must never shallow history: %v", args)
			}
			if got := has(args, "--unshallow"); got != tc.wantUnsha {
				t.Errorf("--unshallow = %v, want %v: %v", got, tc.wantUnsha, args)
			}
			if got := has(args, "--tags"); got != tc.wantTags {
				t.Errorf("--tags = %v, want %v: %v", got, tc.wantTags, args)
			}
			if got := has(args, "--no-tags"); got != tc.wantNoTags {
				t.Errorf("--no-tags = %v, want %v: %v", got, tc.wantNoTags, args)
			}
			if !has(args, "origin") || args[len(args)-1] != "refs/pull/1/head" {
				t.Errorf("fetch must carry origin and target: %v", args)
			}
		})
	}
}
