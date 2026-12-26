//go:build linux

package archivex

import (
	"archive/tar"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"golang.org/x/sys/unix"
)

// extractSecureLinux extracts beneath dest with openat2(RESOLVE_BENEATH).
// Archive entries and jobs can both create symlinks, so validating a lexical
// path before a normal open/mkdir is not a security boundary: a symlink chain
// such as a -> b/c plus b -> .. escapes it. Resolution here is atomic against
// one pinned root file descriptor; escapes fail instead of writing with
// runner-host privileges.
func extractSecureLinux(tr *tar.Reader, dest string) (int, error) {
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return 0, err
	}
	rootfd, err := unix.Open(dest, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, err
	}
	defer unix.Close(rootfd)
	return extractSecureLinuxFD(tr, rootfd)
}

func extractSecureLinuxWithin(tr *tar.Reader, root, rel string) (int, error) {
	name, ok := secureTarName(rel)
	if rel == "." {
		name, ok = ".", true
	}
	if !ok {
		return 0, fmt.Errorf("extraction path %q escapes the workspace", rel)
	}
	rootfd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, err
	}
	defer unix.Close(rootfd)
	x := &secureUntar{rootfd: rootfd}
	if err := x.mkdirAll(name); err != nil {
		return 0, err
	}
	dirfd, err := x.openDir(name)
	if err != nil {
		return 0, err
	}
	defer unix.Close(dirfd)
	return extractSecureLinuxFD(tr, dirfd)
}

func extractSecureLinuxSplit(tr *tar.Reader, defaultDest, prefix, prefixedDest string) (int, error) {
	if err := os.MkdirAll(defaultDest, 0o755); err != nil {
		return 0, err
	}
	defFD, err := unix.Open(defaultDest, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, err
	}
	defer unix.Close(defFD)
	defX := &secureUntar{rootfd: defFD}

	preFD := -1
	var preX *secureUntar
	defer func() {
		if preFD >= 0 {
			_ = unix.Close(preFD)
		}
	}()

	count := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return count, nil
		}
		if err != nil {
			return count, err
		}
		isPrefixed, name, skip, err := splitTarEntry(hdr.Name, prefix)
		if err != nil {
			return count, err
		}
		if skip {
			continue
		}
		x := defX
		if isPrefixed {
			if preX == nil {
				if err := os.MkdirAll(prefixedDest, 0o755); err != nil {
					return count, err
				}
				fd, err := unix.Open(prefixedDest, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
				if err != nil {
					return count, err
				}
				preFD = fd
				preX = &secureUntar{rootfd: preFD}
			}
			x = preX
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := x.mkdirAll(name); err != nil {
				return count, err
			}
			count++
		case tar.TypeReg, tar.TypeRegA:
			if err := x.writeFile(name, hdr, tr); err != nil {
				return count, err
			}
			count++
		case tar.TypeSymlink:
			if !safeLinkTarget(name, hdr.Linkname) {
				return count, fmt.Errorf("symlink %q escapes destination", hdr.Name)
			}
			if err := x.symlink(name, hdr.Linkname); err != nil {
				return count, err
			}
			count++
		}
	}
}

func extractSecureLinuxFD(tr *tar.Reader, rootfd int) (int, error) {
	x := &secureUntar{rootfd: rootfd}
	count := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return count, nil
		}
		if err != nil {
			return count, err
		}
		name, ok := secureTarName(hdr.Name)
		if !ok {
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := x.mkdirAll(name); err != nil {
				return count, err
			}
			count++
		case tar.TypeReg:
			if err := x.writeFile(name, hdr, tr); err != nil {
				return count, err
			}
			count++
		case tar.TypeSymlink:
			if !safeLinkTarget(name, hdr.Linkname) {
				continue
			}
			if err := x.symlink(name, hdr.Linkname); err != nil {
				return count, err
			}
			count++
		}
	}
}

type secureUntar struct{ rootfd int }

func secureTarName(raw string) (string, bool) {
	name := path.Clean(raw)
	if name == "." || name == ".." || strings.HasPrefix(name, "../") || path.IsAbs(name) {
		return "", false
	}
	return name, true
}

func safeLinkTarget(name, target string) bool {
	if path.IsAbs(target) {
		return false
	}
	// Symlink targets are interpreted relative to the directory containing the
	// link. Track that depth explicitly: path.Clean discards leading .. at a
	// filesystem root, which is exactly the escape this check must reject.
	depth := 0
	if dir := path.Dir(name); dir != "." {
		depth = len(strings.Split(dir, "/"))
	}
	for _, part := range strings.Split(target, "/") {
		switch part {
		case "", ".":
		case "..":
			depth--
			if depth < 0 {
				return false
			}
		default:
			depth++
		}
	}
	return true
}

func (x *secureUntar) openDir(rel string) (int, error) {
	fd, err := unix.Openat2(x.rootfd, rel, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH,
	})
	if err != nil {
		return 0, fmt.Errorf("open extraction directory %q: %w", rel, err)
	}
	return fd, nil
}

// mkdirAll creates rel one component at a time. Each parent is pinned after a
// beneath-root resolution, so later archive entries cannot redirect it outside
// the destination even when symlinks are involved.
func (x *secureUntar) mkdirAll(rel string) error {
	if rel == "." {
		return nil
	}
	parts := strings.Split(rel, "/")
	for i := range parts {
		cur := strings.Join(parts[:i+1], "/")
		parent := "."
		if i > 0 {
			parent = strings.Join(parts[:i], "/")
		}
		pfd, err := x.openDir(parent)
		if err != nil {
			return err
		}
		err = unix.Mkdirat(pfd, parts[i], 0o755)
		_ = unix.Close(pfd)
		if err != nil && err != unix.EEXIST {
			return fmt.Errorf("mkdir %q: %w", cur, err)
		}
		// Reopen the component through the root: EEXIST may mean a symlink, and
		// anything escaping the destination must fail rather than be written through.
		fd, err := x.openDir(cur)
		if err != nil {
			return err
		}
		_ = unix.Close(fd)
	}
	return nil
}

func (x *secureUntar) writeFile(name string, hdr *tar.Header, body io.Reader) error {
	if err := x.mkdirAll(path.Dir(name)); err != nil {
		return err
	}
	fd, err := unix.Openat2(x.rootfd, name, &unix.OpenHow{
		Flags:   unix.O_WRONLY | unix.O_CREAT | unix.O_TRUNC | unix.O_CLOEXEC,
		Mode:    uint64(hdr.Mode) & 0o777,
		Resolve: unix.RESOLVE_BENEATH,
	})
	if err != nil {
		return fmt.Errorf("open %q beneath extraction root: %w", name, err)
	}
	out := os.NewFile(uintptr(fd), name)
	_, copyErr := io.Copy(out, body)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func (x *secureUntar) symlink(name, target string) error {
	if err := x.mkdirAll(path.Dir(name)); err != nil {
		return err
	}
	parent := path.Dir(name)
	pfd, err := x.openDir(parent)
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	base := path.Base(name)
	_ = unix.Unlinkat(pfd, base, 0)
	if err := unix.Symlinkat(target, pfd, base); err != nil {
		return fmt.Errorf("symlink %q: %w", name, err)
	}
	return nil
}
