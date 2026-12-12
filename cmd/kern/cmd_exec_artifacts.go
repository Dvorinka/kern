package main

import "github.com/dvorinka/kern/internal/archivex"

// extractTarGz unpacks one artifact archive beneath dest using the same
// symlink-safe extraction path as runners. The archive format is the runner's
// own upload-artifact tar.gz.
func extractTarGz(archive, dest string) (int, error) {
	return archivex.ExtractAuto(archive, dest)
}
