//go:build !linux

package runner

import "os"

// Host executors only claim trusted-tier jobs, so the Linux adversarial
// symlink race is not the trust boundary there. Keep the ordinary open on
// macOS and Windows rather than breaking artifact upload for a theoretical
// hardening path those platforms cannot express with openat2.
func openArtifactContent(f artifactEntry) (*os.File, error) {
	return os.Open(f.file)
}
