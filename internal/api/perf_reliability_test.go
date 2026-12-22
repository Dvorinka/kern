package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/config"
	"github.com/dvorinka/kern/internal/github"
	"github.com/dvorinka/kern/internal/store"
)

func TestShouldSkipGitHubRun(t *testing.T) {
	if !shouldSkipGitHubRun(store.Run{Event: "exec"}, map[string]any{"repo_full_name": "a/b"}) {
		t.Fatal("exec runs must skip GitHub status/check posts")
	}
	if !shouldSkipGitHubRun(store.Run{Event: "push"}, map[string]any{"bundle_ref": "sources/abc.tar.gz"}) {
		t.Fatal("bundle_ref runs must skip GitHub status/check posts")
	}
	if shouldSkipGitHubRun(store.Run{Event: "push"}, map[string]any{"repo_full_name": "a/b"}) {
		t.Fatal("ordinary push run must not be skipped")
	}
}

func TestGHSkipCacheOn422(t *testing.T) {
	s := &Server{}
	if s.isGHSkipped("check", "o/r", "abc") {
		t.Fatal("empty cache must not skip")
	}
	if s.noteGHError("check", "o/r", "abc", errors.New("500 boom")) {
		t.Fatal("500 must not enter 422 skip cache")
	}
	if s.noteGHError("check", "o/r", "abc", errors.New("422 bad field")) {
		t.Fatal("unrelated 422 must not enter skip cache")
	}
	if !s.noteGHError("check", "o/r", "abc", errors.New("422 No commit found for SHA: abc")) {
		t.Fatal("missing commit 422 must enter skip cache")
	}
	if !s.isGHSkipped("check", "o/r", "abc") {
		t.Fatal("expected check SHA to be skipped")
	}
	if !s.noteGHError("status", "o/r", "def", errors.New("422 maximum number of statuses")) {
		t.Fatal("max statuses 422 must enter skip cache")
	}
	if !s.isGHSkipped("status", "o/r", "def") {
		t.Fatal("expected status SHA to be skipped")
	}
	s.ghSkipMu.Lock()
	s.ghSkipSHA["check:o/r:abc"] = time.Now().Add(-time.Second)
	s.ghSkipMu.Unlock()
	if s.isGHSkipped("check", "o/r", "abc") {
		t.Fatal("expired entry must be cleared")
	}
}

func TestScheduleJobCheckNonBlockingAndSuppressed422(t *testing.T) {
	var hits atomic.Int32
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(150 * time.Millisecond)
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"message":"No commit found for SHA: deadbeef"}`))
	}))
	defer ghSrv.Close()

	s := &Server{
		Cfg:           &config.Config{},
		Log:           zap.NewNop(),
		GH:            &github.Resolver{PAT: github.New(ghSrv.URL, "tok")},
		jobCheckSem:   make(chan struct{}, 4),
		jobCheckLocks: make(map[uuid.UUID]*jobCheckLock),
		ghSkipSHA:     make(map[string]time.Time),
	}
	src, _ := json.Marshal(map[string]any{"repo_full_name": "owner/repo"})
	run := store.Run{
		ID:           uuid.New(),
		OrgID:        uuid.New(),
		WorkflowName: "CI",
		SHA:          "deadbeef",
		Source:       src,
	}
	job := store.Job{ID: uuid.New(), Key: "test", Name: "test", Status: "in_progress"}

	start := time.Now()
	s.scheduleJobCheck(run, job, "in_progress")
	if elapsed := time.Since(start); elapsed > 40*time.Millisecond {
		t.Fatalf("scheduleJobCheck blocked caller for %v", elapsed)
	}
	time.Sleep(250 * time.Millisecond)
	if hits.Load() != 1 {
		t.Fatalf("expected 1 GitHub call, got %d", hits.Load())
	}
	if !s.isGHSkipped("check", "owner/repo", "deadbeef") {
		t.Fatal("expected 422 missing commit SHA to be cached")
	}
	s.scheduleJobCheck(run, job, "in_progress")
	time.Sleep(80 * time.Millisecond)
	if hits.Load() != 1 {
		t.Fatalf("expected cached 422 to suppress repeat GitHub call, got %d hits", hits.Load())
	}
}

func TestCachedReleaseStaleWhileRevalidateAndSingleflight(t *testing.T) {
	var hits atomic.Int32
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(150 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tag_name":"v0.29.0","html_url":"https://example.test/v0.29.0","assets":[]}`))
	}))
	defer ghSrv.Close()

	prev := struct {
		info       updateInfo
		until      time.Time
		refreshing bool
		done       chan struct{}
	}{}
	updateCache.mu.Lock()
	prev.info, prev.until, prev.refreshing, prev.done = updateCache.info, updateCache.until, updateCache.refreshing, updateCache.done
	updateCache.info = updateInfo{
		OK:        true,
		Current:   "v0.28.1",
		Latest:    "v0.28.1",
		Repo:      "Dvorinka/kern",
		CheckedAt: time.Now().Add(-2 * time.Hour),
	}
	updateCache.until = time.Now().Add(-time.Minute)
	updateCache.refreshing = false
	updateCache.done = nil
	updateCache.mu.Unlock()
	defer func() {
		updateCache.mu.Lock()
		updateCache.info, updateCache.until, updateCache.refreshing, updateCache.done = prev.info, prev.until, prev.refreshing, prev.done
		updateCache.mu.Unlock()
	}()

	s := &Server{
		Cfg: &config.Config{
			GitHub: config.GitHubConfig{APIBaseURL: ghSrv.URL},
		},
	}

	start := time.Now()
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got := s.cachedRelease(context.Background(), "Dvorinka/kern", false)
			if got.Latest != "v0.28.1" {
				t.Errorf("expected stale cached version v0.28.1 immediately, got %q", got.Latest)
			}
		}()
	}
	wg.Wait()
	if elapsed := time.Since(start); elapsed > 40*time.Millisecond {
		t.Fatalf("stale-while-revalidate blocked for %v", elapsed)
	}
	time.Sleep(250 * time.Millisecond)
	if hits.Load() != 1 {
		t.Fatalf("expected singleflight refresh to hit GitHub once, got %d", hits.Load())
	}
	got := s.cachedRelease(context.Background(), "Dvorinka/kern", false)
	if got.Latest != "v0.29.0" {
		t.Fatalf("expected refreshed version v0.29.0, got %q", got.Latest)
	}
}
