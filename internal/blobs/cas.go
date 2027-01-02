package blobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ZstdMagic is the 4-byte frame header of every standard zstd stream.
var ZstdMagic = []byte{0x28, 0xb5, 0x2f, 0xfd}

// GzipMagic is the 2-byte header of every gzip stream.
var GzipMagic = []byte{0x1f, 0x8b}

// CASPrefix is the root namespace for content-addressed deduplicated blobs.
const CASPrefix = "cas/"

// IsCASKey reports whether key points into the content-addressed store.
// Callers must check database references before deleting CAS objects because
// multiple artifacts, cache entries, or build-cache rows can share one blob.
func IsCASKey(key string) bool {
	return strings.HasPrefix(key, CASPrefix)
}

// CASKey builds a deterministic content-addressed blob key under cas/<ns>/<ab>/<sha256>.
func CASKey(namespace, sha256Hex string) string {
	ns := strings.Trim(namespace, "/")
	if ns == "" {
		ns = "generic"
	}
	h := strings.ToLower(strings.TrimSpace(sha256Hex))
	if len(h) < 2 {
		return CASPrefix + ns + "/" + h
	}
	return fmt.Sprintf("%s%s/%s/%s", CASPrefix, ns, h[:2], h)
}

// PutContentAddressed writes r once under cas/<namespace>/<ab>/<sha256>.
// On Filesystem it streams to a temp file, hashes on the fly, and atomically
// moves into place only if the target digest does not already exist (returning
// deduplicated=true when an identical blob was already on disk). On remote
// stores it writes a temp key, moves or copies into the CAS key, and cleans up.
func PutContentAddressed(ctx context.Context, st Store, namespace string, r io.Reader) (key string, size int64, sha string, deduped bool, err error) {
	if st == nil {
		return "", 0, "", false, errors.New("blob store is nil")
	}
	if fsStore, ok := unwrapFilesystem(st); ok {
		return fsStore.putContentAddressed(ctx, namespace, r)
	}
	// Non-filesystem (e.g. S3) fallback: stream into a scratch file on local
	// temp disk only to compute sha256 before uploading once if absent.
	tmp, err := os.CreateTemp("", "kern-cas-*")
	if err != nil {
		return "", 0, "", false, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	h := sha256.New()
	size, err = io.Copy(io.MultiWriter(tmp, h), r)
	if err != nil {
		tmp.Close()
		return "", 0, "", false, err
	}
	if err := tmp.Close(); err != nil {
		return "", 0, "", false, err
	}
	sha = hex.EncodeToString(h.Sum(nil))
	key = CASKey(namespace, sha)
	bound := WithContext(ctx, st)
	if existing, serr := bound.Size(key); serr == nil && existing == size && size > 0 {
		return key, size, sha, true, nil
	}
	fh, err := os.Open(tmpName)
	if err != nil {
		return "", 0, "", false, err
	}
	defer fh.Close()
	if _, _, err := bound.Put(key, fh); err != nil {
		return "", 0, "", false, err
	}
	return key, size, sha, false, nil
}

func unwrapFilesystem(st Store) (*Filesystem, bool) {
	switch t := st.(type) {
	case *Filesystem:
		return t, true
	case *ctxBoundStore:
		fs, ok := t.st.(*Filesystem)
		return fs, ok
	default:
		return nil, false
	}
}

func (f *Filesystem) putContentAddressed(ctx context.Context, namespace string, r io.Reader) (key string, size int64, sha string, deduped bool, err error) {
	if err := ctx.Err(); err != nil {
		return "", 0, "", false, err
	}
	stageDir := filepath.Join(f.root, ".cas-tmp")
	if err := os.MkdirAll(stageDir, 0o750); err != nil {
		return "", 0, "", false, err
	}
	tmp, err := os.CreateTemp(stageDir, ".put-*")
	if err != nil {
		return "", 0, "", false, err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	h := sha256.New()
	size, err = io.Copy(io.MultiWriter(tmp, h), r)
	if err != nil {
		tmp.Close()
		cleanup()
		return "", 0, "", false, err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return "", 0, "", false, err
	}
	if err := os.Chmod(tmpName, 0o640); err != nil {
		cleanup()
		return "", 0, "", false, err
	}
	sha = hex.EncodeToString(h.Sum(nil))
	key = CASKey(namespace, sha)
	dest, err := f.path(key)
	if err != nil {
		cleanup()
		return "", 0, "", false, err
	}
	if info, serr := os.Stat(dest); serr == nil && info.Size() == size {
		cleanup()
		return key, size, sha, true, nil
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
		cleanup()
		return "", 0, "", false, err
	}
	if err := os.Rename(tmpName, dest); err != nil {
		cleanup()
		return "", 0, "", false, err
	}
	return key, size, sha, false, nil
}

// IsZstdHeader reports whether b begins with the 4-byte zstd frame magic.
func IsZstdHeader(b []byte) bool {
	return len(b) >= len(ZstdMagic) && bytes.Equal(b[:len(ZstdMagic)], ZstdMagic)
}

// PeekReader peeks up to n bytes from r without consuming them, returning a
// reader that replays those bytes followed by the remainder of r.
func PeekReader(r io.Reader, n int) ([]byte, io.Reader, error) {
	buf := make([]byte, n)
	read, err := io.ReadFull(r, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, nil, err
	}
	head := buf[:read]
	return head, io.MultiReader(bytes.NewReader(head), r), nil
}
