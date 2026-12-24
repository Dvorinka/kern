package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestApplyBlock(t *testing.T) {
	if got := applyBlock(updateInfo{AutoUpdate: "off", OK: true, ManifestOK: true, Current: "v0.3.0"}); got != "auto_update is off" {
		t.Fatal(got)
	}
	if got := applyBlock(updateInfo{AutoUpdate: "on", OK: true, ManifestOK: true, Current: "dev", Available: true}); got == "" {
		t.Fatal("dev must not apply")
	}
	if got := applyBlock(updateInfo{AutoUpdate: "on", OK: true, ManifestOK: true, Current: "v0.3.0", Available: true}); got != "" {
		t.Fatal(got)
	}
	if got := applyBlock(updateInfo{AutoUpdate: "on", OK: true, ManifestOK: false, ManifestError: "release has no signed manifest", Current: "v0.3.0"}); got != "release has no signed manifest" {
		t.Fatal(got)
	}
	if got := applyBlock(updateInfo{AutoUpdate: "on", OK: true, ManifestOK: true, Current: "v0.4.0", Available: false}); got != "" {
		t.Fatal(got)
	}
}

func TestAssetBytesFallsBackToAssetAPI(t *testing.T) {
	var sawOctetStream bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dl/asset":
			w.WriteHeader(http.StatusBadGateway)
		case "/api/asset":
			sawOctetStream = r.Header.Get("Accept") == "application/octet-stream"
			w.Write([]byte("payload"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	body, err := assetBytes(context.Background(), ghAsset{
		Name:               "kern-update.json",
		URL:                srv.URL + "/api/asset",
		BrowserDownloadURL: srv.URL + "/dl/asset",
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "payload" {
		t.Fatalf("body = %q", body)
	}
	if !sawOctetStream {
		t.Fatal("asset api fallback did not send Accept: application/octet-stream")
	}
}

func TestAssetBytesKeepsPrimaryError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	_, err := assetBytes(context.Background(), ghAsset{
		Name:               "kern-update.json",
		URL:                srv.URL + "/api/asset",
		BrowserDownloadURL: srv.URL + "/dl/asset",
	}, "")
	if err == nil || !strings.Contains(err.Error(), "asset api fallback") {
		t.Fatalf("err = %v", err)
	}
}

func TestAutoUpdateEnabled(t *testing.T) {
	on, _ := json.Marshal(map[string]string{"auto_update": "on"})
	off, _ := json.Marshal(map[string]string{})
	if !autoUpdateEnabled(on) {
		t.Fatal("setting on should enable")
	}
	if autoUpdateEnabled(off) {
		t.Fatal("missing setting defaults off")
	}
	t.Setenv("KERN_AUTO_UPDATE", "on")
	if !autoUpdateEnabled(off) {
		t.Fatal("env on should override missing setting")
	}
	t.Setenv("KERN_AUTO_UPDATE", "off")
	if autoUpdateEnabled(on) {
		t.Fatal("env off should override setting on")
	}
}

func TestTailError(t *testing.T) {
	if got := tailError("short failure", 300); got != "short failure" {
		t.Fatalf("short string mutated: %q", got)
	}
	long := strings.Repeat("Pulling fs layer\n", 30) + "failed commit: no such file or directory"
	got := tailError(long, 300)
	if len(got) > 300 || !strings.HasPrefix(got, "...") || !strings.HasSuffix(got, "failed commit: no such file or directory") {
		t.Fatalf("unexpected tail truncation len=%d: %q", len(got), got)
	}
	multiByte := strings.Repeat("é", 200)
	gotMB := tailError(multiByte, 300)
	if len(gotMB) > 300 || !utf8.ValidString(gotMB) || !strings.HasPrefix(gotMB, "...") {
		t.Fatalf("invalid utf-8 tail truncation len=%d valid=%v", len(gotMB), utf8.ValidString(gotMB))
	}
}

func TestReleaseWebhookExpiresReleaseCache(t *testing.T) {
	s := &Server{}
	reset := func() {
		updateCache.mu.Lock()
		updateCache.until = time.Now().Add(time.Hour)
		updateCache.mu.Unlock()
	}
	expired := func() bool {
		updateCache.mu.Lock()
		defer updateCache.mu.Unlock()
		return updateCache.until.IsZero()
	}
	defer func() {
		updateCache.mu.Lock()
		updateCache.until = time.Time{}
		updateCache.mu.Unlock()
	}()
	for _, tc := range []struct {
		body string
		want bool
	}{
		{`{"action":"published","repository":{"full_name":"dvorinka/KERN"}}`, true},
		{`{"action":"released","repository":{"full_name":"Dvorinka/kern"}}`, true},
		{`{"action":"created","repository":{"full_name":"Dvorinka/kern"}}`, false},
		{`{"action":"published","repository":{"full_name":"someone/else"}}`, false},
		{`not json`, false},
	} {
		reset()
		s.expireReleaseCacheFor([]byte(tc.body))
		if got := expired(); got != tc.want {
			t.Fatalf("%s: expired=%v want %v", tc.body, got, tc.want)
		}
	}
}

func TestRunnerPolicySettingWrites(t *testing.T) {
	min := "v0.40.0"
	badMin := "latest"
	q := "on"
	badQ := "maybe"
	off := "off"
	writes, msg := orgSettingWrites(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, &min, nil, nil, nil, nil, nil)
	if msg != "" || writes["min_runner_version"] != min || len(writes) != 1 {
		t.Fatalf("min_runner_version: %v %q", writes, msg)
	}
	if _, msg = orgSettingWrites(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, &badMin, nil, nil, nil, nil, nil); msg == "" {
		t.Fatal("non dotted-triple min_runner_version must fail")
	}
	writes, msg = orgSettingWrites(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, &q, nil, nil, nil, nil)
	if msg != "" || writes["quarantine_dev_runners"] != "on" {
		t.Fatalf("quarantine_dev_runners: %v %q", writes, msg)
	}
	if _, msg = orgSettingWrites(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, &badQ, nil, nil, nil, nil); msg == "" {
		t.Fatal("bad quarantine_dev_runners must fail")
	}
	writes, msg = orgSettingWrites(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, &off, nil, nil, nil, nil)
	if msg != "" || writes["quarantine_dev_runners"] != "off" {
		t.Fatalf("quarantine_dev_runners off: %v %q", writes, msg)
	}
}
