package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/blobs"
	"github.com/dvorinka/kern/internal/config"
	"github.com/dvorinka/kern/internal/store"
)

func testGHCacheServer() *Server {
	return &Server{
		Cfg: &config.Config{SessionSecret: "test-session-secret-0123456789abcdef"},
	}
}

func TestCacheJobTokenRoundTrip(t *testing.T) {
	s := testGHCacheServer()
	jobID := uuid.New()
	token := s.cacheJobToken(jobID)
	got, ok := s.parseCacheJobToken(token)
	if !ok || got != jobID {
		t.Fatalf("round trip failed: got %v ok=%v", got, ok)
	}
}

// TestCacheJobTokenBuildxClaims pins the JWT shape buildx's type=gha cache
// backend requires before it will call ACTIONS_CACHE_URL: three segments,
// and `ac` (a string of JSON scopes), `exp` and `nbf` claims (#321).
func TestCacheJobTokenBuildxClaims(t *testing.T) {
	s := testGHCacheServer()
	token := s.cacheJobToken(uuid.New())
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token is not a JWT: %d segments", len(parts))
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("payload not base64url: %v", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatalf("payload not JSON: %v", err)
	}
	ac, ok := claims["ac"].(string)
	if !ok {
		t.Fatalf("ac claim missing or not a string: %v", claims["ac"])
	}
	var scopes []struct {
		Scope      string
		Permission int
	}
	if err := json.Unmarshal([]byte(ac), &scopes); err != nil || len(scopes) == 0 ||
		scopes[0].Permission&3 != 3 {
		t.Fatalf("ac scopes unparseable or read-only: %v %s", err, ac)
	}
	for _, k := range []string{"exp", "nbf"} {
		if _, ok := claims[k].(float64); !ok {
			t.Fatalf("%s claim missing or not numeric: %v", k, claims[k])
		}
	}
}

func TestCacheJobTokenRejects(t *testing.T) {
	s := testGHCacheServer()
	jobID := uuid.New()
	token := s.cacheJobToken(jobID)
	for name, bad := range map[string]string{
		"empty":      "",
		"garbage":    "not-a-token",
		"runner-ish": "run_abc.def",
		"wrong sig":  token[:len(token)-2] + "xx",
	} {
		if _, ok := s.parseCacheJobToken(bad); ok {
			t.Fatalf("%s: token unexpectedly accepted", name)
		}
	}
	// A token minted for another job parses fine — the route layer binds it
	// to the :jobID param, so cross-job use is rejected there.
	other := s.cacheJobToken(uuid.New())
	if got, ok := s.parseCacheJobToken(other); !ok || got == jobID {
		t.Fatalf("other-job token should parse to its own job id, got %v ok=%v", got, ok)
	}
}

func TestCacheJobTokenExpiry(t *testing.T) {
	s := testGHCacheServer()
	// Forge an expired token carrying a valid signature.
	jobID := uuid.New()
	exp := time.Now().Add(-time.Hour).Unix()
	mac := hmac.New(sha256.New, []byte(s.Cfg.SessionSecret))
	_, _ = fmt.Fprintf(mac, "ghcache|%s|%d", jobID, exp)
	token := fmt.Sprintf("kc1.%s.%d.%s", jobID, exp,
		base64.RawURLEncoding.EncodeToString(mac.Sum(nil)))
	if _, ok := s.parseCacheJobToken(token); ok {
		t.Fatal("expired token accepted")
	}
}

func setupGHCacheTest(t *testing.T, projectMaxBytes int64) (*Server, *store.Store, store.Project, store.Job, *gin.Engine, string) {
	t.Helper()
	dsn := os.Getenv("KERN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("KERN_TEST_DATABASE_URL not set")
	}
	if !strings.Contains(dsn, "kern_test") {
		t.Skip("refusing to run against a non-kern_test database")
	}
	ctx := context.Background()
	lockTestDB(t, ctx, dsn)
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)

	// Reuse the store suite's org slug: FirstOrg picks the earliest org, so a
	// distinct slug here hijacks internal/store tests on a fresh DB.
	user, err := st.Bootstrap(ctx, "it-org", "IT Org", "it@kern.local", "IT", "x")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	p, err := st.CreateProject(ctx, user.OrgID, "ghc-"+uuid.NewString()[:8], "GHC", "", "mcp/repo", "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, err := st.UpsertWorkflow(ctx, p.ID, ".github/workflows/ci.yml", "CI")
	if err != nil {
		t.Fatalf("workflow: %v", err)
	}
	wfv, err := st.PutWorkflowVersion(ctx, wf.ID, "deadbeef", "on: push", nil, true, nil, nil, true)
	if err != nil {
		t.Fatalf("workflow version: %v", err)
	}
	run, err := st.CreateRun(ctx, store.CreateRunParams{
		ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: wfv.ID,
		Event: "push", Ref: "refs/heads/main", SHA: "deadbeef",
	}, []store.JobSeed{{Key: "j1", JobKey: "j1", Name: "test", Needs: []string{}, RunsOn: []string{"linux"}}})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	jobs, err := st.JobsForRun(ctx, run.ID)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs: %v len=%d", err, len(jobs))
	}
	job := jobs[0]
	// Cache endpoints only accept in-progress jobs (#369).
	if _, err := st.Pool().Exec(ctx, `UPDATE jobs SET status = 'in_progress' WHERE id = $1`, job.ID); err != nil {
		t.Fatalf("mark job in_progress: %v", err)
	}

	bs, err := blobs.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatalf("blobs: %v", err)
	}
	s := testGHCacheServer()
	s.Cfg.CacheProjectMaxBytes = projectMaxBytes
	s.Store = st
	s.Blobs = bs
	s.Log = zap.NewNop()

	gin.SetMode(gin.TestMode)
	r := gin.New()
	g := r.Group("", s.requireCacheClient())
	g.GET("/runners/jobs/:jobID/ghcache/_apis/artifactcache/cache", s.ghCacheLookup)
	g.POST("/runners/jobs/:jobID/ghcache/_apis/artifactcache/caches", s.ghCacheReserve)
	g.PATCH("/runners/jobs/:jobID/ghcache/_apis/artifactcache/caches/:cacheID", s.ghCacheUpload)
	g.POST("/runners/jobs/:jobID/ghcache/_apis/artifactcache/caches/:cacheID", s.ghCacheCommit)

	base := fmt.Sprintf("/runners/jobs/%s/ghcache/_apis/artifactcache/caches", job.ID)
	return s, st, p, job, r, base
}

func commitGHCacheEntry(t *testing.T, r *gin.Engine, base, tok, key, body string) {
	t.Helper()
	do := func(method, url, payload string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, url, strings.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	resBody := fmt.Sprintf(`{"key":%q,"version":"v1","cacheSize":%d}`, key, len(body))
	w := do(http.MethodPost, base, resBody)
	if w.Code != http.StatusOK {
		t.Fatalf("reserve %s: %d %s", key, w.Code, w.Body)
	}
	var res struct {
		CacheID int64 `json:"cacheId"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || res.CacheID == 0 {
		t.Fatalf("reserve body %s: %v %s", key, err, w.Body)
	}
	upload := base + "/" + fmt.Sprint(res.CacheID)

	req := httptest.NewRequest(http.MethodPatch, upload, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(body)-1, len(body)))
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("upload %s: %d %s", key, w.Code, w.Body)
	}

	w = do(http.MethodPost, upload, fmt.Sprintf(`{"size":%d}`, len(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("commit %s: %d %s", key, w.Code, w.Body)
	}
}

// TestGHCacheReserveUploadCommitCycle drives the real reserve→chunk→commit
// path end to end. Regression: the upload temp file was opened O_WRONLY, so
// commit's Blobs.Put read failed EBADF and every save returned 500.
func TestGHCacheReserveUploadCommitCycle(t *testing.T) {
	s, st, p, job, r, base := setupGHCacheTest(t, 0)
	tok := s.cacheJobToken(job.ID)
	commitGHCacheEntry(t, r, base, tok, "it-key", "hello")

	entry, err := st.CacheLookup(context.Background(), p.ID, "it-key", "", nil, []string{"trusted"})
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	rc, _, err := s.Blobs.Open(entry.BlobRef)
	if err != nil {
		t.Fatalf("blob open: %v", err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if string(got) != "hello" {
		t.Fatalf("blob content %q", got)
	}
}

// Regression: reserving an existing key must succeed (buildx 0.38+ fails
// the build on a reserve 409, where older clients only warned). The second
// upload commits as a no-op — the first saver's content wins.
func TestGHCacheReserveExistingKeySucceeds(t *testing.T) {
	s, st, p, job, r, base := setupGHCacheTest(t, 0)
	tok := s.cacheJobToken(job.ID)
	commitGHCacheEntry(t, r, base, tok, "dup-key", "first")
	commitGHCacheEntry(t, r, base, tok, "dup-key", "second")

	entry, err := st.CacheLookup(context.Background(), p.ID, "dup-key", "", nil, []string{"trusted"})
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	rc, _, err := s.Blobs.Open(entry.BlobRef)
	if err != nil {
		t.Fatalf("blob open: %v", err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if string(got) != "first" {
		t.Fatalf("content = %q, want first saver's %q", got, "first")
	}
}

func TestGHCacheCommitEvictsOverflow(t *testing.T) {
	ctx := context.Background()
	s, st, p, job, r, base := setupGHCacheTest(t, 8)
	tok := s.cacheJobToken(job.ID)

	commitGHCacheEntry(t, r, base, tok, "old-key", "12345")
	oldEntry, err := st.CacheLookup(ctx, p.ID, "old-key", "", nil, []string{"trusted"})
	if err != nil {
		t.Fatalf("old lookup: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `UPDATE cache_entries SET last_used_at = now() - interval '1 hour' WHERE id = $1`, oldEntry.ID); err != nil {
		t.Fatalf("backdate old entry: %v", err)
	}

	commitGHCacheEntry(t, r, base, tok, "new-key", "67890")

	if _, err := st.CacheLookup(ctx, p.ID, "old-key", "", nil, []string{"trusted"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("old-key lookup = %v, want ErrNotFound", err)
	}
	if rc, _, err := s.Blobs.Open(oldEntry.BlobRef); err != nil || rc != nil {
		if rc != nil {
			rc.Close()
		}
		t.Fatalf("old blob %s should be removed (rc=%v, err=%v)", oldEntry.BlobRef, rc, err)
	}

	newEntry, err := st.CacheLookup(ctx, p.ID, "new-key", "", nil, []string{"trusted"})
	if err != nil {
		t.Fatalf("new lookup: %v", err)
	}
	rc, _, err := s.Blobs.Open(newEntry.BlobRef)
	if err != nil || rc == nil {
		t.Fatalf("new blob open: rc=%v err=%v", rc, err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if string(got) != "67890" {
		t.Fatalf("new blob content %q, want 67890", got)
	}
}

func TestGHCacheLookupAndReserveHealMissingBlob(t *testing.T) {
	ctx := context.Background()
	s, st, p, job, r, base := setupGHCacheTest(t, 0)
	tok := s.cacheJobToken(job.ID)
	lookupURL := strings.TrimSuffix(base, "s") + "?keys=heal-key&version=v1"

	lookup := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, lookupURL, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	commitGHCacheEntry(t, r, base, tok, "heal-key", "initial-payload")
	if w := lookup(); w.Code != http.StatusOK {
		t.Fatalf("lookup after commit = %d %s, want 200", w.Code, w.Body)
	}
	entry, err := st.CacheLookup(ctx, p.ID, "heal-key", "v1", nil, []string{"trusted"})
	if err != nil {
		t.Fatalf("store lookup: %v", err)
	}

	// Simulate an external or interrupted blob removal without deleting the row.
	if err := s.Blobs.Delete(entry.BlobRef); err != nil {
		t.Fatalf("delete blob: %v", err)
	}
	if w := lookup(); w.Code != http.StatusNoContent {
		t.Fatalf("lookup with missing blob = %d %s, want 204", w.Code, w.Body)
	}
	if _, err := st.CacheLookup(ctx, p.ID, "heal-key", "v1", nil, []string{"trusted"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected pruned row after lookup miss, got %v", err)
	}

	// Subsequent save succeeds and restores lookup hits.
	commitGHCacheEntry(t, r, base, tok, "heal-key", "rebuilt-payload")
	if w := lookup(); w.Code != http.StatusOK {
		t.Fatalf("lookup after rebuild = %d %s, want 200", w.Code, w.Body)
	}

	// Reserve path also heals directly without a prior lookup.
	entry, err = st.CacheLookup(ctx, p.ID, "heal-key", "v1", nil, []string{"trusted"})
	if err != nil {
		t.Fatalf("second store lookup: %v", err)
	}
	if err := s.Blobs.Delete(entry.BlobRef); err != nil {
		t.Fatalf("second delete blob: %v", err)
	}
	commitGHCacheEntry(t, r, base, tok, "heal-key", "direct-rebuild")
	healed, err := st.CacheLookup(ctx, p.ID, "heal-key", "v1", nil, []string{"trusted"})
	if err != nil {
		t.Fatalf("healed store lookup: %v", err)
	}
	rc, _, err := s.Blobs.Open(healed.BlobRef)
	if err != nil || rc == nil {
		t.Fatalf("open healed blob: rc=%v err=%v", rc, err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if string(got) != "direct-rebuild" {
		t.Fatalf("healed blob content = %q, want direct-rebuild", got)
	}
}

// TestGHCacheHAUploadsAcrossReplicas proves a cache upload reserved on one
// API instance can be PATCHed and committed on another: session/chunk metadata
// live in Postgres and chunk bytes live in the shared blob store.
func TestGHCacheHAUploadsAcrossReplicas(t *testing.T) {
	s1, st, p, job, r1, base := setupGHCacheTest(t, 0)
	s2 := &Server{Cfg: s1.Cfg, Store: s1.Store, Blobs: s1.Blobs, Log: zap.NewNop()}
	r2 := gin.New()
	g2 := r2.Group("", s2.requireCacheClient())
	g2.GET("/runners/jobs/:jobID/ghcache/_apis/artifactcache/cache", s2.ghCacheLookup)
	g2.POST("/runners/jobs/:jobID/ghcache/_apis/artifactcache/caches", s2.ghCacheReserve)
	g2.PATCH("/runners/jobs/:jobID/ghcache/_apis/artifactcache/caches/:cacheID", s2.ghCacheUpload)
	g2.POST("/runners/jobs/:jobID/ghcache/_apis/artifactcache/caches/:cacheID", s2.ghCacheCommit)

	tok := s1.cacheJobToken(job.ID)
	do := func(r *gin.Engine, method, url, body string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, url, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	w := do(r1, http.MethodPost, base,
		`{"key":"ha-key","version":"v1","cacheSize":11}`,
		map[string]string{"Content-Type": "application/json"})
	if w.Code != http.StatusOK {
		t.Fatalf("reserve on replica 1: %d %s", w.Code, w.Body)
	}
	var res struct {
		CacheID int64 `json:"cacheId"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || res.CacheID == 0 {
		t.Fatalf("reserve body %s: %v", w.Body, err)
	}
	upload := base + "/" + fmt.Sprint(res.CacheID)

	if _, err := st.Pool().Exec(context.Background(),
		`UPDATE gh_cache_uploads SET updated_at = now() - interval '2 hours' WHERE id = $1`, res.CacheID); err != nil {
		t.Fatalf("backdate updated_at: %v", err)
	}
	if w := do(r2, http.MethodPatch, upload, "hello",
		map[string]string{"Content-Range": "bytes 0-4/*"}); w.Code != http.StatusOK {
		t.Fatalf("patch chunk 1 on replica 2: %d %s", w.Code, w.Body)
	}
	if w := do(r1, http.MethodPatch, upload, " world",
		map[string]string{"Content-Range": "bytes 5-10/*"}); w.Code != http.StatusOK {
		t.Fatalf("patch chunk 2 on replica 1: %d %s", w.Code, w.Body)
	}
	var updated time.Time
	if err := st.Pool().QueryRow(context.Background(),
		`SELECT updated_at FROM gh_cache_uploads WHERE id = $1`, res.CacheID).Scan(&updated); err != nil {
		t.Fatalf("read updated_at: %v", err)
	}
	if time.Since(updated) > time.Minute {
		t.Fatalf("chunk insert did not refresh updated_at: %v", updated)
	}
	if w := do(r2, http.MethodPost, upload, `{"size":11}`,
		map[string]string{"Content-Type": "application/json"}); w.Code != http.StatusOK {
		t.Fatalf("commit on replica 2: %d %s", w.Code, w.Body)
	}

	entry, err := st.CacheLookup(context.Background(), p.ID, "ha-key", "v1", nil, []string{"trusted"})
	if err != nil {
		t.Fatalf("lookup after HA commit: %v", err)
	}
	rc, _, err := s2.Blobs.Open(entry.BlobRef)
	if err != nil || rc == nil {
		t.Fatalf("open committed blob: rc=%v err=%v", rc, err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "hello world" {
		t.Fatalf("committed content %q", got)
	}
	if keys, err := s1.Blobs.List("gh-incoming/"); err != nil || len(keys) != 0 {
		t.Fatalf("chunk temp objects left after commit: %v %v", keys, err)
	}
}

func TestParseContentRange(t *testing.T) {
	for _, tc := range []struct {
		h          string
		start, end int64
		ok         bool
	}{
		{"bytes 0-99/*", 0, 99, true},
		{"bytes 100-199/1024", 100, 199, true},
		{"bytes 0-0/*", 0, 0, true},
		{"", 0, 0, false},
		{"bytes */*", 0, 0, false},
		{"bytes 5-3/*", 0, 0, false},
		{"items 0-9/*", 0, 0, false},
	} {
		st, en, ok := parseContentRange(tc.h)
		if ok != tc.ok || st != tc.start || en != tc.end {
			t.Fatalf("parseContentRange(%q) = %d,%d,%v; want %d,%d,%v",
				tc.h, st, en, ok, tc.start, tc.end, tc.ok)
		}
	}
}

func TestGHIncomingID(t *testing.T) {
	for _, tc := range []struct {
		key  string
		id   int64
		want bool
	}{
		{"gh-incoming/42/0", 42, true},
		{"gh-incoming/7/4096", 7, true},
		{"gh-incoming/abc/0", 0, false},
		{"gh-incoming/0/0", 0, false},
		{"cache/x/y", 0, false},
	} {
		id, ok := ghIncomingID(tc.key)
		if id != tc.id || ok != tc.want {
			t.Fatalf("%s: got %d,%v", tc.key, id, ok)
		}
	}
}

func TestGHCacheUploadStreamingValidation(t *testing.T) {
	s, _, _, job, r, base := setupGHCacheTest(t, 0)
	tok := s.cacheJobToken(job.ID)

	req := httptest.NewRequest(http.MethodPost, base, strings.NewReader(`{"key":"stream-key","version":"v1","cacheSize":5}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("reserve: %d %s", w.Code, w.Body)
	}
	var res struct {
		CacheID int64 `json:"cacheId"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || res.CacheID == 0 {
		t.Fatalf("reserve decode: %v %s", err, w.Body)
	}
	upload := fmt.Sprintf("%s/%d", base, res.CacheID)

	patch := func(contentRange, body string) *httptest.ResponseRecorder {
		p := httptest.NewRequest(http.MethodPatch, upload, strings.NewReader(body))
		p.Header.Set("Authorization", "Bearer "+tok)
		p.Header.Set("Content-Range", contentRange)
		pw := httptest.NewRecorder()
		r.ServeHTTP(pw, p)
		return pw
	}

	// Short body rejected and leaves no orphan chunk.
	if pw := patch("bytes 0-4/*", "hi"); pw.Code != http.StatusBadRequest {
		t.Fatalf("short chunk = %d %s, want 400", pw.Code, pw.Body)
	}
	if keys, err := s.Blobs.List("gh-incoming/"); err != nil || len(keys) != 0 {
		t.Fatalf("short chunk leaked blobs: %v %v", keys, err)
	}

	// Oversized body rejected and leaves no orphan chunk.
	if pw := patch("bytes 0-4/*", "123456"); pw.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized chunk = %d %s, want 413", pw.Code, pw.Body)
	}
	if keys, err := s.Blobs.List("gh-incoming/"); err != nil || len(keys) != 0 {
		t.Fatalf("oversized chunk leaked blobs: %v %v", keys, err)
	}

	// Truncated transport body is a client range error, not a 500, and leaves
	// no orphan chunk behind.
	tp := httptest.NewRequest(http.MethodPatch, upload, iotest.ErrReader(io.ErrUnexpectedEOF))
	tp.Header.Set("Authorization", "Bearer "+tok)
	tp.Header.Set("Content-Range", "bytes 0-4/*")
	tpw := httptest.NewRecorder()
	r.ServeHTTP(tpw, tp)
	if tpw.Code != http.StatusBadRequest {
		t.Fatalf("truncated chunk = %d %s, want 400", tpw.Code, tpw.Body)
	}
	if keys, err := s.Blobs.List("gh-incoming/"); err != nil || len(keys) != 0 {
		t.Fatalf("truncated chunk leaked blobs: %v %v", keys, err)
	}

	// Exact body succeeds.
	if pw := patch("bytes 0-4/*", "hello"); pw.Code != http.StatusOK {
		t.Fatalf("exact chunk = %d %s, want 200", pw.Code, pw.Body)
	}
}
