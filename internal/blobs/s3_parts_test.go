package blobs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
)

// memBackend is an in-memory objectBackend so the S3 append/part-manifest
// implementation can be exercised without a live MinIO/S3 endpoint.
type memBackend struct {
	mu   sync.RWMutex
	objs map[string][]byte
}

func newMemBackend() *memBackend { return &memBackend{objs: map[string][]byte{}} }

func (m *memBackend) check(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

func (m *memBackend) stat(ctx context.Context, key string) (int64, bool, error) {
	if err := m.check(ctx); err != nil {
		return 0, false, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	data, ok := m.objs[key]
	if !ok {
		return 0, false, nil
	}
	return int64(len(data)), true, nil
}

func (m *memBackend) put(ctx context.Context, key string, r io.Reader, size int64) error {
	if err := m.check(ctx); err != nil {
		return err
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if size >= 0 && int64(len(data)) != size {
		return fmt.Errorf("put %s: size %d != declared %d", key, len(data), size)
	}
	m.mu.Lock()
	m.objs[key] = data
	m.mu.Unlock()
	return nil
}

func (m *memBackend) getRange(ctx context.Context, key string, start, length int64) ([]byte, error) {
	if err := m.check(ctx); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	data, ok := m.objs[key]
	if !ok {
		return nil, fmt.Errorf("missing object %s", key)
	}
	if start < 0 || length < 0 || start+length > int64(len(data)) {
		return nil, fmt.Errorf("range %d+%d out of %d for %s", start, length, len(data), key)
	}
	out := make([]byte, length)
	copy(out, data[start:start+length])
	return out, nil
}

func (m *memBackend) open(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := m.check(ctx); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	data, ok := m.objs[key]
	if !ok {
		return nil, fmt.Errorf("missing object %s", key)
	}
	return io.NopCloser(bytes.NewReader(append([]byte(nil), data...))), nil
}

func (m *memBackend) list(ctx context.Context, prefix string) ([]objectInfo, error) {
	if err := m.check(ctx); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []objectInfo
	for k, v := range m.objs {
		if strings.HasPrefix(k, prefix) {
			out = append(out, objectInfo{Key: k, Size: int64(len(v))})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (m *memBackend) delete(ctx context.Context, key string) error {
	if err := m.check(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.objs, key)
	m.mu.Unlock()
	return nil
}

func (m *memBackend) copy(ctx context.Context, dst, src string) error {
	if err := m.check(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.objs[src]
	if !ok {
		return fmt.Errorf("missing copy source %s", src)
	}
	m.objs[dst] = append([]byte(nil), data...)
	return nil
}

func newMemS3() (*S3, *memBackend) {
	m := newMemBackend()
	return &S3{backend: m, bucket: "test"}, m
}

func TestS3AppendReadBoundariesAndCompaction(t *testing.T) {
	st, mem := newMemS3()
	ctx := context.Background()
	for _, chunk := range []string{"hello ", "world", "!"} {
		if _, err := st.Append("logs/1/1.log", []byte(chunk)); err != nil {
			t.Fatalf("append %q: %v", chunk, err)
		}
	}
	if size, err := st.Size("logs/1/1.log"); err != nil || size != 12 {
		t.Fatalf("size = %d %v, want 12", size, err)
	}
	// Parts live under <key>.parts/, no base object yet.
	if _, ok := mem.objs["logs/1/1.log"]; ok {
		t.Fatal("base object should not exist before compaction")
	}
	parts, err := mem.list(ctx, "logs/1/1.log.parts/")
	if err != nil || len(parts) != 3 {
		t.Fatalf("parts = %d %v, want 3", len(parts), err)
	}

	cases := []struct {
		offset int64
		max    int
		want   string
	}{
		{0, 100, "hello world!"},
		{4, 5, "o wor"},
		{5, 6, " world"},
		{10, 5, "d!"},
		{12, 5, ""},
		{0, 1, "h"},
	}
	for _, tc := range cases {
		got, total, err := st.ReadFrom("logs/1/1.log", tc.offset, tc.max)
		if err != nil || total != 12 || string(got) != tc.want {
			t.Fatalf("ReadFrom(%d,%d) = %q,%d,%v; want %q,12,nil",
				tc.offset, tc.max, got, total, err, tc.want)
		}
	}
	rc, size, err := st.Open("logs/1/1.log")
	if err != nil || size != 12 || rc == nil {
		t.Fatalf("open = %v,%d,%v", rc, size, err)
	}
	body, _ := io.ReadAll(rc)
	rc.Close()
	if string(body) != "hello world!" {
		t.Fatalf("open body %q", body)
	}

	if err := st.CompactContext(ctx, "logs/1/1.log"); err != nil {
		t.Fatalf("compact: %v", err)
	}
	if got := string(mem.objs["logs/1/1.log"]); got != "hello world!" {
		t.Fatalf("compacted base %q", got)
	}
	if parts, _ := mem.list(ctx, "logs/1/1.log.parts/"); len(parts) != 0 {
		t.Fatalf("parts left after compaction: %v", parts)
	}
	// Appending after compaction appends to the existing compacted base.
	if n, err := st.Append("logs/1/1.log", []byte(" more")); err != nil || n != 17 {
		t.Fatalf("append after compact = %d %v", n, err)
	}
	if got, total, err := st.ReadFrom("logs/1/1.log", 11, 6); err != nil || total != 17 || string(got) != "! more" {
		t.Fatalf("post-compact read = %q %d %v", got, total, err)
	}
	// Put replaces base and drops any parts.
	if _, _, err := st.Put("logs/1/1.log", strings.NewReader("new")); err != nil {
		t.Fatalf("put: %v", err)
	}
	if got, total, err := st.ReadFrom("logs/1/1.log", 0, 10); err != nil || total != 3 || string(got) != "new" {
		t.Fatalf("post-put read = %q %d %v", got, total, err)
	}
	if parts, _ := mem.list(ctx, "logs/1/1.log.parts/"); len(parts) != 0 {
		t.Fatalf("parts survived Put: %v", parts)
	}
}

func TestS3AppendConcurrent(t *testing.T) {
	st, _ := newMemS3()
	const goroutines = 8
	const perG = 25
	var wg sync.WaitGroup
	errCh := make(chan error, goroutines)
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for c := 0; c < perG; c++ {
				chunk := fmt.Sprintf("g%02d-c%02d\n", g, c)
				if _, err := st.Append("logs/concurrent.log", []byte(chunk)); err != nil {
					errCh <- err
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent append: %v", err)
	}
	total, err := st.Size("logs/concurrent.log")
	wantSize := int64(goroutines * perG * len("g00-c00\n"))
	if err != nil || total != wantSize {
		t.Fatalf("total size = %d %v, want %d", total, err, wantSize)
	}
	rc, size, err := st.Open("logs/concurrent.log")
	if err != nil || size != wantSize {
		t.Fatalf("open = %d %v", size, err)
	}
	body, _ := io.ReadAll(rc)
	rc.Close()
	text := string(body)
	for g := 0; g < goroutines; g++ {
		last := -1
		for c := 0; c < perG; c++ {
			token := fmt.Sprintf("g%02d-c%02d\n", g, c)
			if n := strings.Count(text, token); n != 1 {
				t.Fatalf("token %q appears %d times", token, n)
			}
			idx := strings.Index(text, token)
			if idx < last {
				t.Fatalf("goroutine %d order violated at %q", g, token)
			}
			last = idx
		}
	}
	if err := st.CompactContext(context.Background(), "logs/concurrent.log"); err != nil {
		t.Fatalf("compact: %v", err)
	}
	got, _, err := st.ReadFrom("logs/concurrent.log", 0, 1<<20)
	if err != nil || len(got) != int(wantSize) {
		t.Fatalf("post-compact read len=%d err=%v", len(got), err)
	}
}

func TestS3AppendThresholdCompacts(t *testing.T) {
	st, mem := newMemS3()
	for i := 0; i < s3CompactParts; i++ {
		if _, err := st.Append("logs/thresh.log", []byte("x")); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	// The threshold append compacted everything into the base object.
	base, ok := mem.objs["logs/thresh.log"]
	if !ok || len(base) != s3CompactParts {
		t.Fatalf("base size %d ok=%v want %d", len(base), ok, s3CompactParts)
	}
	if parts, _ := mem.list(context.Background(), "logs/thresh.log.parts/"); len(parts) != 0 {
		t.Fatalf("parts left at threshold: %d", len(parts))
	}
	for i := 0; i < 2; i++ {
		if _, err := st.Append("logs/thresh.log", []byte("y")); err != nil {
			t.Fatalf("post-threshold append: %v", err)
		}
	}
	got, total, err := st.ReadFrom("logs/thresh.log", s3CompactParts-2, 10)
	if err != nil || total != int64(s3CompactParts+2) || string(got) != "xxyy" {
		t.Fatalf("read = %q %d %v", got, total, err)
	}
}

func TestS3DeleteCleansPartsAndList(t *testing.T) {
	st, mem := newMemS3()
	ctx := context.Background()
	if _, err := st.Append("logs/del.log", []byte("abc")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append("logs/del.log", []byte("def")); err != nil {
		t.Fatal(err)
	}
	keys, err := st.List("logs/")
	if err != nil || len(keys) != 1 || keys[0] != "logs/del.log" {
		t.Fatalf("list with parts = %v %v", keys, err)
	}
	if err := st.Delete("logs/del.log"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	left, _ := mem.list(ctx, "logs/")
	if len(left) != 0 {
		t.Fatalf("objects left after delete: %v", left)
	}
	if keys, err := st.List("logs/"); err != nil || len(keys) != 0 {
		t.Fatalf("list after delete = %v %v", keys, err)
	}
	if size, err := st.Size("logs/del.log"); err != nil || size != 0 {
		t.Fatalf("size after delete = %d %v", size, err)
	}
	if data, total, err := st.ReadFrom("logs/del.log", 0, 10); err != nil || total != 0 || len(data) != 0 {
		t.Fatalf("read after delete = %q %d %v", data, total, err)
	}
}

func TestS3RejectsTraversalKeys(t *testing.T) {
	st, mem := newMemS3()
	if _, _, err := st.Put("artifacts/orgb/secret.tar.gz", strings.NewReader("tenant-b-secret")); err != nil {
		t.Fatal(err)
	}
	badKeys := []string{
		"sources/orga/proj/../../../artifacts/orgb/secret.tar.gz",
		"../outside",
		`a/..\b`,
		"sources/orga\x00/secret",
		"C:/windows/win.ini",
	}
	for _, key := range badKeys {
		if _, err := st.key(key); err == nil {
			t.Errorf("key(%q) = nil, want error", key)
		}
		if _, err := st.Size(key); err == nil {
			t.Errorf("Size(%q) = nil, want error", key)
		}
		if _, _, err := st.Open(key); err == nil {
			t.Errorf("Open(%q) = nil, want error", key)
		}
		if err := st.Delete(key); err == nil {
			t.Errorf("Delete(%q) = nil, want error", key)
		}
		if _, err := st.List(key); err == nil {
			t.Errorf("List(%q) = nil, want error", key)
		}
		if _, err := st.Append(key, []byte("x")); err == nil {
			t.Errorf("Append(%q) = nil, want error", key)
		}
	}
	if got := string(mem.objs["artifacts/orgb/secret.tar.gz"]); got != "tenant-b-secret" {
		t.Fatalf("traversal altered another object: %q", got)
	}
	if _, err := st.key("artifacts/orga/file..tar.gz"); err != nil {
		t.Fatalf("valid dotted key rejected: %v", err)
	}
}

func TestS3StripedLocksBounded(t *testing.T) {
	typ := reflect.TypeOf(S3{})
	for i := 0; i < typ.NumField(); i++ {
		if typ.Field(i).Type.Kind() == reflect.Map {
			t.Fatalf("S3 must not keep an unbounded per-key map field: %s", typ.Field(i).Name)
		}
	}
	if s3StripeCount != 256 {
		t.Fatalf("stripe count = %d, want 256", s3StripeCount)
	}
	st, _ := newMemS3()
	for i := 0; i < 10000; i++ {
		key := fmt.Sprintf("logs/%d.log", i)
		if _, err := st.Append(key, []byte("x")); err != nil {
			t.Fatalf("append key %d: %v", i, err)
		}
		if err := st.Delete(key); err != nil {
			t.Fatalf("delete key %d: %v", i, err)
		}
	}
	if keys, err := st.List(""); err == nil || keys != nil {
		// Empty prefix is rejected by key validation, matching existing behavior.
		t.Fatalf("empty prefix list = %v %v", keys, err)
	}
	if keys, err := st.List("logs/"); err != nil || len(keys) != 0 {
		t.Fatalf("leftover keys after 10k cycles = %v %v", keys, err)
	}
}

func TestS3ContextPropagation(t *testing.T) {
	st, _ := newMemS3()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := st.AppendContext(ctx, "logs/ctx.log", []byte("x")); !errors.Is(err, context.Canceled) {
		t.Fatalf("AppendContext canceled = %v, want context.Canceled", err)
	}
	bound := WithContext(ctx, st)
	if _, _, err := bound.ReadFrom("logs/ctx.log", 0, 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("bound ReadFrom canceled = %v, want context.Canceled", err)
	}
	if _, err := st.Append("logs/ctx.log", []byte("x")); err != nil {
		t.Fatalf("plain append: %v", err)
	}
	if err := Compact(context.Background(), st, "logs/ctx.log"); err != nil {
		t.Fatalf("compact: %v", err)
	}
}
