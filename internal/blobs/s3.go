package blobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// S3Config selects the S3/MinIO blob driver. Set Bucket to enable it.
type S3Config struct {
	Endpoint  string // host[:port]; empty = AWS S3 for Region
	Region    string
	Bucket    string
	Prefix    string // optional key prefix, e.g. "kern"
	AccessKey string
	SecretKey string
	Secure    bool // https unless false
	PathStyle bool // MinIO and most S3-compatible services need path-style
}

// objectBackend is the minimal S3-shaped storage surface used by the driver.
// Keeping it behind an interface lets the append/compaction logic run against
// an in-memory backend in unit tests without a live MinIO/S3 endpoint.
type objectBackend interface {
	stat(ctx context.Context, key string) (size int64, exists bool, err error)
	put(ctx context.Context, key string, r io.Reader, size int64) error
	getRange(ctx context.Context, key string, start, length int64) ([]byte, error)
	open(ctx context.Context, key string) (io.ReadCloser, error)
	list(ctx context.Context, prefix string) ([]objectInfo, error)
	delete(ctx context.Context, key string) error
	copy(ctx context.Context, dst, src string) error
}

type objectInfo struct {
	Key  string
	Size int64
}

type minioBackend struct {
	client *minio.Client
	bucket string
}

func (b *minioBackend) stat(ctx context.Context, key string) (int64, bool, error) {
	info, err := b.client.StatObject(ctx, b.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		if isNoSuchKey(err) {
			return 0, false, nil
		}
		return 0, false, err
	}
	return info.Size, true, nil
}

func (b *minioBackend) put(ctx context.Context, key string, r io.Reader, size int64) error {
	_, err := b.client.PutObject(ctx, b.bucket, key, r, size, minio.PutObjectOptions{PartSize: 64 << 20})
	return err
}

func (b *minioBackend) getRange(ctx context.Context, key string, start, length int64) ([]byte, error) {
	if length <= 0 {
		return nil, nil
	}
	opts := minio.GetObjectOptions{}
	if err := opts.SetRange(start, start+length-1); err != nil {
		return nil, err
	}
	obj, err := b.client.GetObject(ctx, b.bucket, key, opts)
	if err != nil {
		return nil, err
	}
	defer obj.Close()
	return io.ReadAll(obj)
}

func (b *minioBackend) open(ctx context.Context, key string) (io.ReadCloser, error) {
	obj, err := b.client.GetObject(ctx, b.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}
	if _, err := obj.Stat(); err != nil {
		obj.Close()
		return nil, err
	}
	return obj, nil
}

func (b *minioBackend) list(ctx context.Context, prefix string) ([]objectInfo, error) {
	var out []objectInfo
	for obj := range b.client.ListObjects(ctx, b.bucket, minio.ListObjectsOptions{
		Prefix:    prefix,
		Recursive: true,
	}) {
		if obj.Err != nil {
			return nil, obj.Err
		}
		out = append(out, objectInfo{Key: obj.Key, Size: obj.Size})
	}
	return out, nil
}

func (b *minioBackend) delete(ctx context.Context, key string) error {
	return b.client.RemoveObject(ctx, b.bucket, key, minio.RemoveObjectOptions{})
}

func (b *minioBackend) copy(ctx context.Context, dst, src string) error {
	_, err := b.client.CopyObject(ctx,
		minio.CopyDestOptions{Bucket: b.bucket, Object: dst},
		minio.CopySrcOptions{Bucket: b.bucket, Object: src})
	return err
}

const (
	s3StripeCount   = 256
	s3CompactParts  = 32
	s3CompactBytes  = 8 << 20
	s3PartsInfix    = ".parts/"
	s3CompactPrefix = ".compact-"
)

// S3 stores blobs in an S3-compatible bucket. Append writes immutable chunk
// objects under "<key>.parts/<seq>-<uuid>" so appends are O(chunk) rather than
// an O(N^2) full-object rewrite. Reads merge the compacted base object with
// the sorted part list; FinishStep or the size/part threshold compacts them
// back into one immutable "<key>" object and removes the parts. Per-key
// serialization uses a fixed striped mutex array so memory stays bounded
// regardless of how many keys pass through.
type S3 struct {
	client  *minio.Client
	backend objectBackend
	bucket  string
	prefix  string
	stripes [s3StripeCount]sync.RWMutex
}

func NewS3(cfg S3Config) (*S3, error) {
	if cfg.Bucket == "" {
		return nil, fmt.Errorf("s3 blob driver requires a bucket")
	}
	if cfg.Prefix != "" {
		if err := ValidateKey(strings.Trim(cfg.Prefix, "/")); err != nil {
			return nil, fmt.Errorf("s3 blob prefix: %w", err)
		}
	}
	var creds *credentials.Credentials
	if cfg.AccessKey != "" {
		creds = credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, "")
	} else {
		creds = credentials.NewChainCredentials([]credentials.Provider{
			&credentials.EnvAWS{},
			&credentials.EnvMinio{},
			&credentials.IAM{},
		})
	}
	lookup := minio.BucketLookupAuto
	if cfg.PathStyle {
		lookup = minio.BucketLookupPath
	}
	cl, err := minio.New(cfg.Endpoint, &minio.Options{
		Creds:        creds,
		Secure:       cfg.Secure,
		Region:       cfg.Region,
		BucketLookup: lookup,
	})
	if err != nil {
		return nil, fmt.Errorf("s3 client: %w", err)
	}
	return &S3{
		client:  cl,
		backend: &minioBackend{client: cl, bucket: cfg.Bucket},
		bucket:  cfg.Bucket,
		prefix:  strings.Trim(cfg.Prefix, "/"),
	}, nil
}

// key validates and prefixes a blob key. The guard matches Filesystem.path.
func (s *S3) key(k string) (string, error) {
	if err := ValidateKey(k); err != nil {
		return "", err
	}
	clean := path.Clean(k)
	if s.prefix != "" {
		return s.prefix + "/" + clean, nil
	}
	return clean, nil
}

func (s *S3) stripe(k string) *sync.RWMutex {
	var h uint32 = 2166136261
	for i := 0; i < len(k); i++ {
		h ^= uint32(k[i])
		h *= 16777619
	}
	return &s.stripes[h%uint32(s3StripeCount)]
}

func isNoSuchKey(err error) bool {
	return minio.ToErrorResponse(err).Code == "NoSuchKey"
}

type s3Part struct {
	key  string
	seq  int64
	size int64
}

// listParts returns the sorted immutable part objects for key and the total
// size of their payloads. Objects that do not match the sequence-name format
// (for example a crash-left compaction temp) are ignored here and reclaimed on
// compaction or delete.
func (s *S3) listParts(ctx context.Context, k string) ([]s3Part, int64, error) {
	prefix := k + s3PartsInfix
	objs, err := s.backend.list(ctx, prefix)
	if err != nil {
		return nil, 0, err
	}
	parts := make([]s3Part, 0, len(objs))
	var total int64
	for _, obj := range objs {
		name := strings.TrimPrefix(obj.Key, prefix)
		seqStr, _, ok := strings.Cut(name, "-")
		if !ok {
			continue
		}
		seq, err := strconv.ParseInt(seqStr, 10, 64)
		if err != nil || seq < 0 {
			continue
		}
		parts = append(parts, s3Part{key: obj.Key, seq: seq, size: obj.Size})
		total += obj.Size
	}
	sort.Slice(parts, func(i, j int) bool {
		if parts[i].seq != parts[j].seq {
			return parts[i].seq < parts[j].seq
		}
		return parts[i].key < parts[j].key
	})
	return parts, total, nil
}

func (s *S3) baseSize(ctx context.Context, k string) (int64, bool, error) {
	return s.backend.stat(ctx, k)
}

func (s *S3) Append(key string, data []byte) (int64, error) {
	return s.AppendContext(context.Background(), key, data)
}

func (s *S3) AppendContext(ctx context.Context, key string, data []byte) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	k, err := s.key(key)
	if err != nil {
		return 0, err
	}
	mu := s.stripe(k)
	mu.Lock()
	defer mu.Unlock()

	base, hasBase, err := s.baseSize(ctx, k)
	if err != nil {
		return 0, err
	}
	parts, partsBytes, err := s.listParts(ctx, k)
	if err != nil {
		return 0, err
	}
	if len(data) == 0 && !hasBase && len(parts) == 0 {
		if err := s.backend.put(ctx, k, bytes.NewReader(nil), 0); err != nil {
			return 0, err
		}
		return 0, nil
	}
	next := int64(1)
	if len(parts) > 0 {
		next = parts[len(parts)-1].seq + 1
	}
	partKey := k + s3PartsInfix + fmt.Sprintf("%010d-%s", next, uuid.NewString())
	if err := s.backend.put(ctx, partKey, bytes.NewReader(data), int64(len(data))); err != nil {
		return 0, err
	}
	total := base + partsBytes + int64(len(data))

	// Compact automatically once the part list or live size crosses the
	// threshold. The appended part is already durable, so a compaction error
	// is retried by the next append/threshold or FinishStep without failing
	// the append and risking a duplicate retry.
	if len(parts)+1 >= s3CompactParts || total >= s3CompactBytes {
		_ = s.compactLocked(ctx, k)
	}
	return total, nil
}

func (s *S3) Put(key string, r io.Reader) (int64, string, error) {
	return s.PutContext(context.Background(), key, r)
}

func (s *S3) PutContext(ctx context.Context, key string, r io.Reader) (int64, string, error) {
	if err := ctx.Err(); err != nil {
		return 0, "", err
	}
	k, err := s.key(key)
	if err != nil {
		return 0, "", err
	}
	mu := s.stripe(k)
	mu.Lock()
	defer mu.Unlock()
	// Stream with unknown length so minio-go uses its multipart path instead
	// of buffering the whole object in heap — artifacts reach 4 GiB (#369).
	h := sha256.New()
	if err := s.backend.put(ctx, k, io.TeeReader(r, h), -1); err != nil {
		return 0, "", err
	}
	// A whole-object Put replaces any previously appended parts too.
	if err := s.deleteParts(ctx, k); err != nil {
		return 0, "", err
	}
	// Compute size from the stored object to match the prior minio UploadInfo
	// return without buffering the stream.
	size, _, err := s.baseSize(ctx, k)
	if err != nil {
		return 0, "", err
	}
	return size, hex.EncodeToString(h.Sum(nil)), nil
}

func (s *S3) deleteParts(ctx context.Context, k string) error {
	prefix := k + s3PartsInfix
	objs, err := s.backend.list(ctx, prefix)
	if err != nil {
		return err
	}
	for _, obj := range objs {
		if err := s.backend.delete(ctx, obj.Key); err != nil {
			return err
		}
	}
	return nil
}

func (s *S3) ReadFrom(key string, offset int64, max int) ([]byte, int64, error) {
	return s.ReadFromContext(context.Background(), key, offset, max)
}

func (s *S3) ReadFromContext(ctx context.Context, key string, offset int64, max int) ([]byte, int64, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	k, err := s.key(key)
	if err != nil {
		return nil, 0, err
	}
	mu := s.stripe(k)
	mu.RLock()
	defer mu.RUnlock()

	base, hasBase, err := s.baseSize(ctx, k)
	if err != nil {
		return nil, 0, err
	}
	parts, partsBytes, err := s.listParts(ctx, k)
	if err != nil {
		return nil, 0, err
	}
	if !hasBase && len(parts) == 0 {
		return nil, 0, nil
	}
	size := base + partsBytes
	if offset >= size {
		return nil, size, nil
	}
	if max <= 0 || max > 1<<20 {
		max = 256 << 10
	}
	limit := offset + int64(max)
	buf := make([]byte, 0, max)

	readSegment := func(objKey string, segStart, segLen, pos int64) error {
		segEnd := pos + segLen
		if segEnd <= offset || pos >= limit {
			return nil
		}
		from := offset
		if from < pos {
			from = pos
		}
		to := limit
		if to > segEnd {
			to = segEnd
		}
		if to <= from {
			return nil
		}
		chunk, err := s.backend.getRange(ctx, objKey, from-pos, to-from)
		if err != nil {
			return err
		}
		buf = append(buf, chunk...)
		return nil
	}

	if hasBase {
		if err := readSegment(k, 0, base, 0); err != nil {
			return nil, size, err
		}
	}
	var pos int64
	if hasBase {
		pos = base
	}
	for _, part := range parts {
		if int64(len(buf)) >= int64(max) {
			break
		}
		if err := readSegment(part.key, 0, part.size, pos); err != nil {
			return nil, size, err
		}
		pos += part.size
	}
	return buf, size, nil
}

func (s *S3) Open(key string) (io.ReadCloser, int64, error) {
	return s.OpenContext(context.Background(), key)
}

type s3MultiReader struct {
	r       io.Reader
	closers []io.Closer
	unlock  func()
	once    sync.Once
}

func (m *s3MultiReader) Read(p []byte) (int, error) { return m.r.Read(p) }

func (m *s3MultiReader) Close() error {
	var first error
	m.once.Do(func() {
		for _, cl := range m.closers {
			if err := cl.Close(); err != nil && first == nil {
				first = err
			}
		}
		if m.unlock != nil {
			m.unlock()
		}
	})
	return first
}

func (s *S3) OpenContext(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	k, err := s.key(key)
	if err != nil {
		return nil, 0, err
	}
	mu := s.stripe(k)
	mu.RLock()

	base, hasBase, err := s.baseSize(ctx, k)
	if err != nil {
		mu.RUnlock()
		return nil, 0, err
	}
	parts, partsBytes, err := s.listParts(ctx, k)
	if err != nil {
		mu.RUnlock()
		return nil, 0, err
	}
	if !hasBase && len(parts) == 0 {
		mu.RUnlock()
		return nil, 0, nil
	}
	var (
		readers []io.Reader
		closers []io.Closer
	)
	closeAll := func() {
		for _, cl := range closers {
			cl.Close()
		}
	}
	if hasBase {
		rc, err := s.backend.open(ctx, k)
		if err != nil {
			closeAll()
			mu.RUnlock()
			return nil, 0, err
		}
		readers = append(readers, rc)
		closers = append(closers, rc)
	}
	for _, part := range parts {
		rc, err := s.backend.open(ctx, part.key)
		if err != nil {
			closeAll()
			mu.RUnlock()
			return nil, 0, err
		}
		readers = append(readers, rc)
		closers = append(closers, rc)
	}
	size := base + partsBytes
	return &s3MultiReader{
		r:       io.MultiReader(readers...),
		closers: closers,
		unlock:  mu.RUnlock,
	}, size, nil
}

func (s *S3) Size(key string) (int64, error) {
	return s.SizeContext(context.Background(), key)
}

func (s *S3) SizeContext(ctx context.Context, key string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	k, err := s.key(key)
	if err != nil {
		return 0, err
	}
	mu := s.stripe(k)
	mu.RLock()
	defer mu.RUnlock()
	base, hasBase, err := s.baseSize(ctx, k)
	if err != nil {
		return 0, err
	}
	parts, partsBytes, err := s.listParts(ctx, k)
	if err != nil {
		return 0, err
	}
	if !hasBase && len(parts) == 0 {
		return 0, nil
	}
	return base + partsBytes, nil
}

func (s *S3) Delete(key string) error {
	return s.DeleteContext(context.Background(), key)
}

func (s *S3) DeleteContext(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	k, err := s.key(key)
	if err != nil {
		return err
	}
	mu := s.stripe(k)
	mu.Lock()
	defer mu.Unlock()
	if err := s.backend.delete(ctx, k); err != nil {
		return err
	}
	return s.deleteParts(ctx, k)
}

// Compact merges appended parts into one base object and removes the parts.
// No-op for stores without a parts scheme (filesystem).
func (s *S3) CompactContext(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	k, err := s.key(key)
	if err != nil {
		return err
	}
	mu := s.stripe(k)
	mu.Lock()
	defer mu.Unlock()
	return s.compactLocked(ctx, k)
}

func (s *S3) compactLocked(ctx context.Context, k string) error {
	prefix := k + s3PartsInfix
	objs, err := s.backend.list(ctx, prefix)
	if err != nil {
		return err
	}
	parts, partsBytes, err := s.listParts(ctx, k)
	if err != nil {
		return err
	}
	if len(parts) == 0 {
		return nil
	}
	base, hasBase, err := s.baseSize(ctx, k)
	if err != nil {
		return err
	}
	total := base + partsBytes

	var (
		readers []io.Reader
		closers []io.Closer
	)
	if hasBase {
		rc, err := s.backend.open(ctx, k)
		if err != nil {
			return err
		}
		readers = append(readers, rc)
		closers = append(closers, rc)
	}
	for _, part := range parts {
		rc, err := s.backend.open(ctx, part.key)
		if err != nil {
			for _, cl := range closers {
				cl.Close()
			}
			return err
		}
		readers = append(readers, rc)
		closers = append(closers, rc)
	}
	tmp := prefix + s3CompactPrefix + uuid.NewString()
	putErr := s.backend.put(ctx, tmp, io.MultiReader(readers...), total)
	for _, cl := range closers {
		cl.Close()
	}
	if putErr != nil {
		_ = s.backend.delete(ctx, tmp)
		return putErr
	}
	if err := s.backend.copy(ctx, k, tmp); err != nil {
		_ = s.backend.delete(ctx, tmp)
		return err
	}
	// Remove the previous parts and any stale temp objects in one pass. Base
	// is already atomically replaced before parts disappear so a crash leaves
	// readable content (at worst duplicate parts handled by the next compact).
	for _, obj := range objs {
		if err := s.backend.delete(ctx, obj.Key); err != nil {
			return err
		}
	}
	return s.backend.delete(ctx, tmp)
}

func (s *S3) List(prefix string) ([]string, error) {
	return s.ListContext(context.Background(), prefix)
}

func (s *S3) ListContext(ctx context.Context, prefix string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p, err := s.key(prefix)
	if err != nil {
		return nil, err
	}
	objs, err := s.backend.list(ctx, p)
	if err != nil {
		return nil, err
	}
	seen := map[string]struct{}{}
	var keys []string
	add := func(k string) {
		if _, ok := seen[k]; ok {
			return
		}
		seen[k] = struct{}{}
		keys = append(keys, k)
	}
	for _, obj := range objs {
		k := obj.Key
		if s.prefix != "" {
			k = strings.TrimPrefix(k, s.prefix+"/")
		}
		// Part objects are not user-visible keys, but an object with only
		// appended parts still exists as the logical base key.
		if base, rest, ok := strings.Cut(k, s3PartsInfix); ok {
			if strings.HasPrefix(rest, s3CompactPrefix) {
				continue
			}
			add(base)
			continue
		}
		add(k)
	}
	sort.Strings(keys)
	return keys, nil
}

// Presigner is the optional half of Store: backends that can hand out
// pre-signed object URLs let runners upload/download blobs directly,
// taking the cache archive off the API's bandwidth budget entirely
// (#369). Filesystem intentionally does not implement it — callers fall
// back to the proxied path.
type Presigner interface {
	PresignPut(ctx context.Context, key string, ttl time.Duration) (string, error)
	PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error)
}

func (s *S3) PresignPut(ctx context.Context, key string, ttl time.Duration) (string, error) {
	k, err := s.key(key)
	if err != nil {
		return "", err
	}
	u, err := s.client.PresignedPutObject(ctx, s.bucket, k, ttl)
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

func (s *S3) PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error) {
	k, err := s.key(key)
	if err != nil {
		return "", err
	}
	u, err := s.client.PresignedGetObject(ctx, s.bucket, k, ttl, nil)
	if err != nil {
		return "", err
	}
	return u.String(), nil
}
