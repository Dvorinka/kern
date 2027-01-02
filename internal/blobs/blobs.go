// Package blobs stores log streams and artifacts outside PostgreSQL.
//
// The filesystem driver is the default for single-host installs; the Store interface is
// what an S3/MinIO driver will implement without touching callers.
package blobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/klauspost/compress/zstd"
)

type Store interface {
	// Append adds data to a log stream and returns the total size after the write.
	Append(key string, data []byte) (int64, error)
	// Put writes an artifact and returns its size and sha256.
	Put(key string, r io.Reader) (int64, string, error)
	// ReadFrom returns up to max bytes starting at offset, plus the total size.
	ReadFrom(key string, offset int64, max int) ([]byte, int64, error)
	// Open streams the whole object; the caller closes it. Returns ErrNotFound-able
	// nil reader semantics: (nil, 0, nil) when the key does not exist.
	Open(key string) (io.ReadCloser, int64, error)
	// Size returns the current size of a key.
	Size(key string) (int64, error)
	Delete(key string) error
	// List returns every key under prefix, recursively. A missing prefix
	// is an empty result, not an error.
	List(prefix string) ([]string, error)
}

// ContextStore is the optional context-aware half of Store. Drivers that talk
// to a network (S3) implement it so callers can propagate request deadlines
// and cancellation into every object operation. WithContext adapts it back to
// the plain Store interface.
type ContextStore interface {
	AppendContext(ctx context.Context, key string, data []byte) (int64, error)
	PutContext(ctx context.Context, key string, r io.Reader) (int64, string, error)
	ReadFromContext(ctx context.Context, key string, offset int64, max int) ([]byte, int64, error)
	OpenContext(ctx context.Context, key string) (io.ReadCloser, int64, error)
	SizeContext(ctx context.Context, key string) (int64, error)
	DeleteContext(ctx context.Context, key string) error
	ListContext(ctx context.Context, prefix string) ([]string, error)
}

// Compactor is implemented by stores that buffer appended log chunks and can
// merge them into one object. Compact is a no-op for other drivers.
type Compactor interface {
	CompactContext(ctx context.Context, key string) error
}

// Compact flushes any appended parts for key into the base object when the
// store supports it.
func Compact(ctx context.Context, st Store, key string) error {
	if st == nil {
		return nil
	}
	if c, ok := st.(Compactor); ok {
		return c.CompactContext(ctx, key)
	}
	return nil
}

// LogCompactor compresses finished step logs in place while keeping reads
// transparent. Only keys under "logs/" are eligible; artifacts and caches are
// never altered or auto-decompressed.
type LogCompactor interface {
	CompactLogContext(ctx context.Context, key string) (bool, error)
}

// CompactLog transparently zstd-compresses a finished step log when supported.
func CompactLog(ctx context.Context, st Store, key string) (bool, error) {
	if st == nil || !isLogKey(key) {
		return false, nil
	}
	if lc, ok := st.(LogCompactor); ok {
		return lc.CompactLogContext(ctx, key)
	}
	if cb, ok := st.(*ctxBoundStore); ok {
		if lc, ok := cb.st.(LogCompactor); ok {
			return lc.CompactLogContext(ctx, key)
		}
	}
	return false, nil
}

func isLogKey(key string) bool {
	return strings.HasPrefix(key, "logs/")
}

const (
	logCompactMinBytes = 512
	logZstdSuffix      = ".zst"
)

// WithContext binds ctx to the store's context-aware methods. Stores that do
// not implement ContextStore are returned unchanged (zero overhead).
func WithContext(ctx context.Context, st Store) Store {
	if st == nil {
		return nil
	}
	if cs, ok := st.(ContextStore); ok {
		if ctx == nil {
			ctx = context.Background()
		}
		return &ctxBoundStore{ctx: ctx, st: cs}
	}
	return st
}

type ctxBoundStore struct {
	ctx context.Context
	st  ContextStore
}

func (c *ctxBoundStore) Append(key string, data []byte) (int64, error) {
	return c.st.AppendContext(c.ctx, key, data)
}

func (c *ctxBoundStore) Put(key string, r io.Reader) (int64, string, error) {
	return c.st.PutContext(c.ctx, key, r)
}

func (c *ctxBoundStore) ReadFrom(key string, offset int64, max int) ([]byte, int64, error) {
	return c.st.ReadFromContext(c.ctx, key, offset, max)
}

func (c *ctxBoundStore) Open(key string) (io.ReadCloser, int64, error) {
	return c.st.OpenContext(c.ctx, key)
}

func (c *ctxBoundStore) Size(key string) (int64, error) {
	return c.st.SizeContext(c.ctx, key)
}

func (c *ctxBoundStore) Delete(key string) error {
	return c.st.DeleteContext(c.ctx, key)
}

func (c *ctxBoundStore) List(prefix string) ([]string, error) {
	return c.st.ListContext(c.ctx, prefix)
}

// UsageReporter is implemented by stores on a local filesystem, so KERN can
// watch the disk its blobs live on. S3 has no such limit and does not.
type UsageReporter interface {
	Usage() (free, total uint64, err error)
}

type Filesystem struct {
	root string
	mu   sync.Mutex
}

func NewFilesystem(root string) (*Filesystem, error) {
	if err := os.MkdirAll(root, 0o750); err != nil {
		return nil, fmt.Errorf("create blob dir: %w", err)
	}
	return &Filesystem{root: root}, nil
}

// ValidateKey rejects keys that could escape a storage namespace on any
// driver: NUL and backslash are never valid key characters, absolute or
// volume-relative keys are rejected, and no raw path segment may be "..".
// Callers must validate before comparing a key against an ownership prefix
// (path.Clean inside a driver would otherwise resolve internal ".." segments
// into another namespace before the lookup).
func ValidateKey(key string) error {
	if key == "" || strings.HasPrefix(key, "/") || strings.ContainsAny(key, "\\\x00") {
		return fmt.Errorf("invalid blob key %q", key)
	}
	for _, seg := range strings.Split(key, "/") {
		if seg == ".." {
			return fmt.Errorf("invalid blob key %q", key)
		}
	}
	clean := path.Clean(key)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || path.IsAbs(clean) {
		return fmt.Errorf("invalid blob key %q", key)
	}
	if len(clean) >= 2 && clean[1] == ':' &&
		((clean[0] >= 'a' && clean[0] <= 'z') || (clean[0] >= 'A' && clean[0] <= 'Z')) {
		return fmt.Errorf("invalid blob key %q", key)
	}
	return nil
}

// path validates keys so callers cannot escape the blob root.
func (f *Filesystem) path(key string) (string, error) {
	if err := ValidateKey(key); err != nil {
		return "", err
	}
	clean := filepath.Clean(key)
	p := filepath.Join(f.root, clean)
	rel, err := filepath.Rel(f.root, p)
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("invalid blob key %q", key)
	}
	return p, nil
}

func (f *Filesystem) Append(key string, data []byte) (int64, error) {
	p, err := f.path(key)
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		return 0, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if isLogKey(key) {
		if _, serr := os.Stat(p); os.IsNotExist(serr) {
			zp := p + logZstdSuffix
			if _, zerr := os.Stat(zp); zerr == nil {
				if err := decompressFileAtomic(zp, p); err != nil {
					return 0, err
				}
			}
		}
	}
	fh, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return 0, err
	}
	defer fh.Close()
	if _, err := fh.Write(data); err != nil {
		return 0, err
	}
	info, err := fh.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func (f *Filesystem) Put(key string, r io.Reader) (int64, string, error) {
	p, err := f.path(key)
	if err != nil {
		return 0, "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		return 0, "", err
	}
	// tmp + rename: readers never see a partial object, and the write holds
	// no lock — the old global mu stalled every log Append fleet-wide for
	// the duration of a large upload (#369). Concurrent Puts to one key
	// resolve last-rename-wins, which matches prior last-writer semantics.
	tmp, err := os.CreateTemp(filepath.Dir(p), ".put-*")
	if err != nil {
		return 0, "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), r)
	if err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return 0, "", err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return 0, "", err
	}
	if err := os.Chmod(tmp.Name(), 0o640); err != nil {
		os.Remove(tmp.Name())
		return 0, "", err
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		os.Remove(tmp.Name())
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

func (f *Filesystem) ReadFrom(key string, offset int64, max int) ([]byte, int64, error) {
	p, err := f.path(key)
	if err != nil {
		return nil, 0, err
	}
	info, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) && isLogKey(key) {
			return readFromZstdLog(p+logZstdSuffix, offset, max)
		}
		if os.IsNotExist(err) {
			return nil, 0, nil
		}
		return nil, 0, err
	}
	size := info.Size()
	if offset >= size {
		return nil, size, nil
	}
	if max <= 0 || max > 1<<20 {
		max = 256 << 10
	}
	fh, err := os.Open(p)
	if err != nil {
		return nil, size, err
	}
	defer fh.Close()
	if _, err := fh.Seek(offset, io.SeekStart); err != nil {
		return nil, size, err
	}
	buf := make([]byte, max)
	n, err := fh.Read(buf)
	if err != nil && err != io.EOF {
		return nil, size, err
	}
	return buf[:n], size, nil
}

func (f *Filesystem) Open(key string) (io.ReadCloser, int64, error) {
	p, err := f.path(key)
	if err != nil {
		return nil, 0, err
	}
	fh, err := os.Open(p)
	if err != nil {
		if os.IsNotExist(err) && isLogKey(key) {
			return openZstdLog(p + logZstdSuffix)
		}
		if os.IsNotExist(err) {
			return nil, 0, nil
		}
		return nil, 0, err
	}
	info, err := fh.Stat()
	if err != nil {
		fh.Close()
		return nil, 0, err
	}
	return fh, info.Size(), nil
}

func (f *Filesystem) Size(key string) (int64, error) {
	p, err := f.path(key)
	if err != nil {
		return 0, err
	}
	info, err := os.Stat(p)
	if os.IsNotExist(err) && isLogKey(key) {
		return zstdLogUncompressedSize(p + logZstdSuffix)
	}
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func (f *Filesystem) Delete(key string) error {
	p, err := f.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	if isLogKey(key) {
		if err := os.Remove(p + logZstdSuffix); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func (f *Filesystem) List(prefix string) ([]string, error) {
	p, err := f.path(prefix)
	if err != nil {
		return nil, err
	}
	var keys []string
	seen := map[string]struct{}{}
	err = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || strings.HasPrefix(d.Name(), ".put-") || strings.HasSuffix(d.Name(), ".zst.tmp") {
			return nil
		}
		rel, rerr := filepath.Rel(f.root, path)
		if rerr != nil {
			return rerr
		}
		norm := filepath.ToSlash(rel)
		if isLogKey(norm) {
			norm = strings.TrimSuffix(norm, logZstdSuffix)
		}
		if _, dup := seen[norm]; dup {
			return nil
		}
		seen[norm] = struct{}{}
		keys = append(keys, norm)
		return nil
	})
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return keys, nil
}

// CompactLogContext zstd-compresses a finished step log if it is at least
// logCompactMinBytes and shrinks by more than 10%. Compression runs without
// holding f.mu; the mutex is held only for the final re-stat and atomic swap
// so concurrent live log appends are never stalled.
func (f *Filesystem) CompactLogContext(ctx context.Context, key string) (bool, error) {
	if !isLogKey(key) {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	p, err := f.path(key)
	if err != nil {
		return false, err
	}
	info, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	origSize, origMod := info.Size(), info.ModTime()
	if origSize < logCompactMinBytes {
		return false, nil
	}
	zp := p + logZstdSuffix
	tmpFile, err := os.CreateTemp(filepath.Dir(zp), ".compact-*.zst.tmp")
	if err != nil {
		return false, err
	}
	tmp := tmpFile.Name()
	src, err := os.Open(p)
	if err != nil {
		tmpFile.Close()
		_ = os.Remove(tmp)
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	zw, err := zstd.NewWriter(tmpFile, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(1))
	if err != nil {
		src.Close()
		tmpFile.Close()
		_ = os.Remove(tmp)
		return false, err
	}
	_, copyErr := io.Copy(zw, src)
	src.Close()
	closeZErr := zw.Close()
	closeDErr := tmpFile.Close()
	if copyErr != nil || closeZErr != nil || closeDErr != nil {
		_ = os.Remove(tmp)
		if copyErr != nil {
			return false, copyErr
		}
		if closeZErr != nil {
			return false, closeZErr
		}
		return false, closeDErr
	}
	zinfo, err := os.Stat(tmp)
	if err != nil {
		_ = os.Remove(tmp)
		return false, err
	}
	// Require at least 10% savings before replacing the plain file.
	if zinfo.Size()*10 >= origSize*9 {
		_ = os.Remove(tmp)
		return false, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	cur, err := os.Stat(p)
	if err != nil || cur.Size() != origSize || !cur.ModTime().Equal(origMod) {
		_ = os.Remove(tmp)
		return false, nil
	}
	if err := os.Rename(tmp, zp); err != nil {
		_ = os.Remove(tmp)
		return false, err
	}
	_ = os.Remove(p)
	return true, nil
}

type zstdReadCloser struct {
	zr *zstd.Decoder
	fh *os.File
}

func (z *zstdReadCloser) Read(p []byte) (int, error) { return z.zr.Read(p) }
func (z *zstdReadCloser) Close() error {
	z.zr.Close()
	return z.fh.Close()
}

func openZstdLog(zp string) (io.ReadCloser, int64, error) {
	fh, err := os.Open(zp)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, nil
		}
		return nil, 0, err
	}
	size, err := zstdLogUncompressedSize(zp)
	if err != nil {
		fh.Close()
		return nil, 0, err
	}
	zr, err := zstd.NewReader(fh, zstd.WithDecoderConcurrency(1))
	if err != nil {
		fh.Close()
		return nil, 0, err
	}
	return &zstdReadCloser{zr: zr, fh: fh}, size, nil
}

func zstdLogUncompressedSize(zp string) (int64, error) {
	fh, err := os.Open(zp)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	defer fh.Close()
	zr, err := zstd.NewReader(fh, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return 0, err
	}
	defer zr.Close()
	return io.Copy(io.Discard, zr)
}

func readFromZstdLog(zp string, offset int64, max int) ([]byte, int64, error) {
	fh, err := os.Open(zp)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, nil
		}
		return nil, 0, err
	}
	defer fh.Close()
	zr, err := zstd.NewReader(fh, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, 0, err
	}
	defer zr.Close()
	if offset < 0 {
		offset = 0
	}
	if max <= 0 || max > 1<<20 {
		max = 256 << 10
	}
	var total int64
	if offset > 0 {
		n, err := io.CopyN(io.Discard, zr, offset)
		total += n
		if err == io.EOF {
			return nil, total, nil
		}
		if err != nil {
			return nil, total, err
		}
	}
	buf := make([]byte, max)
	got := 0
	for got < max {
		n, rerr := zr.Read(buf[got:])
		got += n
		total += int64(n)
		if rerr == io.EOF {
			return buf[:got], total, nil
		}
		if rerr != nil {
			return nil, total, rerr
		}
	}
	rest, err := io.Copy(io.Discard, zr)
	total += rest
	if err != nil {
		return nil, total, err
	}
	return buf[:got], total, nil
}

func decompressFileAtomic(zp, plain string) error {
	src, err := os.Open(zp)
	if err != nil {
		return err
	}
	defer src.Close()
	zr, err := zstd.NewReader(src, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return err
	}
	defer zr.Close()
	tmp := plain + ".tmp"
	dst, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(dst, zr)
	closeErr := dst.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmp)
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	}
	if err := os.Rename(tmp, plain); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = os.Remove(zp)
	return nil
}

// Context-aware methods keep the filesystem driver compatible with
// blobs.WithContext without changing its zero-overhead local behavior.
func (f *Filesystem) AppendContext(ctx context.Context, key string, data []byte) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return f.Append(key, data)
}

func (f *Filesystem) PutContext(ctx context.Context, key string, r io.Reader) (int64, string, error) {
	if err := ctx.Err(); err != nil {
		return 0, "", err
	}
	return f.Put(key, r)
}

func (f *Filesystem) ReadFromContext(ctx context.Context, key string, offset int64, max int) ([]byte, int64, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	return f.ReadFrom(key, offset, max)
}

func (f *Filesystem) OpenContext(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	return f.Open(key)
}

func (f *Filesystem) SizeContext(ctx context.Context, key string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return f.Size(key)
}

func (f *Filesystem) DeleteContext(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return f.Delete(key)
}

func (f *Filesystem) ListContext(ctx context.Context, prefix string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return f.List(prefix)
}

// LogKey is the canonical blob key for a step log.
func LogKey(runID, jobID string, stepNumber int) string {
	return fmt.Sprintf("logs/%s/%s/%d.log", runID, jobID, stepNumber)
}

// SummaryKey is the canonical blob key for a step's markdown summary.
func SummaryKey(jobID string, stepNumber int) string {
	return fmt.Sprintf("summaries/%s/%d.md", jobID, stepNumber)
}

// ExecOutKey is the blob key for an exec session's combined output stream.
func ExecOutKey(jobID, execID string) string {
	return fmt.Sprintf("exec/%s/%s.out", jobID, execID)
}

// ExecStdinKey is the blob key for an exec session's stdin pipe.
func ExecStdinKey(jobID, execID string) string {
	return fmt.Sprintf("exec/%s/%s.stdin", jobID, execID)
}
