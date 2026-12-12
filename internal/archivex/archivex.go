// Package archivex extracts KERN tar archives without letting archive- or
// job-controlled symlink components escape the destination.
package archivex

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// ExtractAuto extracts a tar archive compressed with gzip or zstd. The codec
// is sniffed from frame magic so old gzip blobs keep working. Linux resolves
// archive-controlled paths atomically beneath dest; non-Linux host executors
// use the portable extractor because they only run trusted jobs.
func ExtractAuto(archive, dest string) (int, error) {
	tr, closeReader, err := openAutoTar(archive)
	if err != nil {
		return 0, err
	}
	defer closeReader()
	if runtime.GOOS == "linux" {
		return extractSecureLinux(tr, dest)
	}
	return extractPortable(tr, dest)
}

// ExtractAutoWithin extracts beneath rel below a trusted root. Callers use
// this when rel itself came from a workflow: a symlinked destination directory
// cannot redirect extraction outside root.
func ExtractAutoWithin(archive, root, rel string) (int, error) {
	tr, closeReader, err := openAutoTar(archive)
	if err != nil {
		return 0, err
	}
	defer closeReader()
	if runtime.GOOS == "linux" {
		return extractSecureLinuxWithin(tr, root, rel)
	}
	rel = filepath.Clean(rel)
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return 0, fmt.Errorf("extraction path %q escapes the workspace", rel)
	}
	return extractPortable(tr, filepath.Join(root, rel))
}

func openAutoTar(archive string) (*tar.Reader, func() error, error) {
	fh, err := os.Open(archive)
	if err != nil {
		return nil, nil, err
	}
	var magic [4]byte
	if _, err := io.ReadFull(fh, magic[:]); err != nil {
		fh.Close()
		return nil, nil, err
	}
	if _, err := fh.Seek(0, io.SeekStart); err != nil {
		fh.Close()
		return nil, nil, err
	}
	var cr io.Reader
	var closeCodec func() error
	if magic == [4]byte{0x28, 0xB5, 0x2F, 0xFD} {
		zd, err := zstd.NewReader(fh)
		if err != nil {
			fh.Close()
			return nil, nil, err
		}
		cr = zd
		closeCodec = func() error { zd.Close(); return nil }
	} else {
		gz, err := gzip.NewReader(fh)
		if err != nil {
			fh.Close()
			return nil, nil, err
		}
		cr = gz
		closeCodec = gz.Close
	}
	return tar.NewReader(cr), func() error {
		err := closeCodec()
		if cerr := fh.Close(); err == nil {
			err = cerr
		}
		return err
	}, nil
}

func extractPortable(tr *tar.Reader, dest string) (int, error) {
	root, err := filepath.Abs(dest)
	if err != nil {
		return 0, err
	}
	count := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return count, nil
		}
		if err != nil {
			return count, err
		}
		name := filepath.Clean(hdr.Name)
		if name == "." || strings.HasPrefix(name, "..") || filepath.IsAbs(name) {
			continue // path traversal guard
		}
		path := filepath.Join(root, name)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(path, 0o755); err != nil {
				return count, err
			}
			count++
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return count, err
			}
			out, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode)&0o777)
			if err != nil {
				return count, err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return count, err
			}
			out.Close()
			count++
		case tar.TypeSymlink:
			resolved := filepath.Clean(filepath.Join(filepath.Dir(path), hdr.Linkname))
			if filepath.IsAbs(hdr.Linkname) ||
				resolved != root && !strings.HasPrefix(resolved, root+string(os.PathSeparator)) {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return count, err
			}
			_ = os.Remove(path)
			if err := os.Symlink(hdr.Linkname, path); err != nil {
				return count, err
			}
			count++
		}
	}
}
