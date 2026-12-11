//go:build !unix

package blobs

import "errors"

// Usage is not implemented off unix; disk-pressure eviction stays idle.
func (f *Filesystem) Usage() (free, total uint64, err error) {
	return 0, 0, errors.ErrUnsupported
}
