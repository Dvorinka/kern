//go:build linux

package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// openArtifactContent resolves symlinks atomically beneath the job workspace.
// Artifact globbing runs with runner-host privileges while the workflow may
// still be mutating the tree; validating a path and then opening it normally
// is a symlink-swap race. RESOLVE_BENEATH closes that race on the docker
// executor's Linux trust boundary.
func openArtifactContent(f artifactEntry) (*os.File, error) {
	if f.workspace == "" {
		return os.Open(f.file)
	}
	rel, err := filepath.Rel(f.workspace, f.file)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return nil, fmt.Errorf("artifact path %q escapes the workspace", f.file)
	}
	root, err := unix.Open(f.workspace, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(root)
	fd, err := unix.Openat2(root, rel, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH,
	})
	if err != nil {
		return nil, fmt.Errorf("open artifact beneath workspace: %w", err)
	}
	return os.NewFile(uintptr(fd), f.file), nil
}
