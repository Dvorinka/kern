package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestWriteCachedJSONConditional(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := func(setNoStore bool) gin.HandlerFunc {
		return func(c *gin.Context) {
			if setNoStore {
				c.Header("Cache-Control", "no-store")
			}
			writeCachedJSON(c, http.StatusOK, gin.H{"ok": true, "n": 1})
		}
	}

	r := gin.New()
	r.GET("/cached", handler(false))
	r.GET("/nostore", handler(true))
	r.GET("/custom", func(c *gin.Context) {
		c.Header("Cache-Control", "private, max-age=30")
		c.Header("Vary", "Accept-Encoding")
		writeCachedJSON(c, http.StatusOK, gin.H{"x": "y"})
	})
	r.GET("/bad", func(c *gin.Context) {
		writeCachedJSON(c, http.StatusOK, gin.H{"bad": make(chan int)})
	})
	r.GET("/health", func(c *gin.Context) { c.Status(http.StatusOK) })

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/cached", nil))
	if w.Code != http.StatusOK || w.Body.Len() == 0 {
		t.Fatalf("first response = %d %q", w.Code, w.Body)
	}
	etag := w.Header().Get("ETag")
	if etag == "" || w.Header().Get("Cache-Control") != "private, no-cache" ||
		w.Header().Get("Vary") != "Cookie, Authorization" {
		t.Fatalf("headers = %v", w.Header())
	}
	req := httptest.NewRequest(http.MethodGet, "/cached", nil)
	req.Header.Set("If-None-Match", "W/"+etag)
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, req)
	if w2.Code != http.StatusNotModified || w2.Body.Len() != 0 {
		t.Fatalf("conditional response = %d body=%q", w2.Code, w2.Body)
	}

	// no-store is never turned into a cacheable response and gets no ETag.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/nostore", nil))
	if w.Code != http.StatusOK || w.Header().Get("ETag") != "" ||
		w.Header().Get("Cache-Control") != "no-store" || w.Body.Len() == 0 {
		t.Fatalf("no-store response = %d %v", w.Code, w.Header())
	}

	// An explicit Cache-Control and Vary from the handler are preserved.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/custom", nil))
	if w.Header().Get("Cache-Control") != "private, max-age=30" ||
		w.Header().Get("Vary") != "Accept-Encoding" || w.Header().Get("ETag") == "" {
		t.Fatalf("custom response headers = %v", w.Header())
	}

	// Unmarshalable payloads fall back without panicking or emitting an ETag.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/bad", nil))
	if w.Code != http.StatusOK || w.Header().Get("ETag") != "" {
		t.Fatalf("marshal failure = %d headers=%v", w.Code, w.Header())
	}

	// Unrelated routes are untouched (streaming/download/health responses do
	// not pass through this serializer).
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/health", nil))
	if w.Header().Get("ETag") != "" {
		t.Fatalf("health response unexpectedly cached: %v", w.Header())
	}

	// Direct HEAD still returns headers without a body.
	req = httptest.NewRequest(http.MethodHead, "/cached", nil)
	w3 := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w3)
	c.Request = req
	writeCachedJSON(c, http.StatusOK, gin.H{"a": "b"})
	if w3.Code != http.StatusOK || w3.Body.Len() != 0 || w3.Header().Get("ETag") == "" {
		t.Fatalf("HEAD = %d body=%q headers=%v", w3.Code, w3.Body, w3.Header())
	}
}

func TestEtagMatches(t *testing.T) {
	for _, tc := range []struct {
		header string
		etag   string
		want   bool
	}{
		{`"abc"`, `"abc"`, true},
		{`W/"abc"`, `"abc"`, true},
		{`"def", W/"abc"`, `"abc"`, true},
		{`*`, `"abc"`, true},
		{`"def"`, `"abc"`, false},
		{`"abcd"`, `"abc"`, false},
	} {
		if got := etagMatches(tc.header, tc.etag); got != tc.want {
			t.Errorf("etagMatches(%q,%q)=%v want %v", tc.header, tc.etag, got, tc.want)
		}
	}
	if etagMatches("", `"abc"`) {
		t.Fatal("empty header must not match")
	}
}
