//go:build !linux

package archivex

import (
	"archive/tar"
	"fmt"
)

// extractSecureLinux is called only on linux; this stub keeps the shared branch
// compiling everywhere while non-Linux uses extractPortable.
func extractSecureLinux(tr *tar.Reader, dest string) (int, error) {
	return 0, fmt.Errorf("secure linux extraction unavailable on this platform")
}

func extractSecureLinuxWithin(tr *tar.Reader, root, rel string) (int, error) {
	return 0, fmt.Errorf("secure linux extraction unavailable on this platform")
}

func extractSecureLinuxSplit(tr *tar.Reader, defaultDest, prefix, prefixedDest string) (int, error) {
	return 0, fmt.Errorf("secure linux extraction unavailable on this platform")
}
