//go:build unix

package blobs

import "syscall"

// Usage reports the free (available to unprivileged writers) and total bytes
// of the filesystem holding the blob root.
func (f *Filesystem) Usage() (free, total uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(f.root, &st); err != nil {
		return 0, 0, err
	}
	bs := uint64(st.Bsize)
	return uint64(st.Bavail) * bs, uint64(st.Blocks) * bs, nil
}
