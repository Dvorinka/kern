package api

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/net/websocket"
)

// startTestTunnel wires the same byte-stream contract the runner and control
// plane use, without needing a database-backed job: websocket client -> hub
// -> TCP backend.
func startTestTunnel(t *testing.T, backendBase *url.URL) (*previewHub, uuid.UUID) {
	t.Helper()
	hub := newPreviewHub()
	id := uuid.New()
	registered := make(chan struct{})
	server := httptest.NewServer(websocket.Server{Handler: func(ws *websocket.Conn) {
		tracked := &trackedPreviewConn{Conn: ws, done: make(chan struct{})}
		tracked.onClose = func(conn *trackedPreviewConn) { hub.remove(id, conn) }
		if !hub.add(id, tracked) {
			_ = ws.Close()
			return
		}
		close(registered)
		<-tracked.done
	}})
	t.Cleanup(server.Close)

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
	cfg, err := websocket.NewConfig(wsURL, "http://runner.test")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := cfg.DialContext(context.Background())
	if err != nil {
		t.Fatalf("dial tunnel websocket: %v", err)
	}
	select {
	case <-registered:
	case <-time.After(2 * time.Second):
		t.Fatal("tunnel websocket was not registered")
	}
	go func() {
		ctrl := []byte{0}
		if _, err := ws.Read(ctrl); err != nil || ctrl[0] != previewControlGo {
			return
		}
		target, err := net.DialTimeout("tcp", backendBase.Host, 2*time.Second)
		if err != nil {
			return
		}
		if _, err := ws.Write([]byte{previewControlOK}); err != nil {
			return
		}
		_ = spliceTestConns(ws, target)
	}()
	return hub, id
}

func spliceTestConns(a, b net.Conn) error {
	errs := make(chan error, 2)
	go func() {
		_, err := io.Copy(a, b)
		errs <- err
	}()
	go func() {
		_, err := io.Copy(b, a)
		errs <- err
	}()
	err := <-errs
	_ = a.Close()
	_ = b.Close()
	return err
}

func tunnelTransport(hub *previewHub, id uuid.UUID) *http.Transport {
	return &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn := hub.take(ctx, id)
			if conn == nil {
				return nil, fmt.Errorf("no tunnel")
			}
			return conn, nil
		},
	}
}

func TestPreviewJobStatusActive(t *testing.T) {
	for _, status := range []string{"waiting", "waiting_approval", "queued", "in_progress"} {
		if !previewJobStatusActive(status) {
			t.Fatalf("%s rejected", status)
		}
	}
	for _, status := range []string{"completed", "cancelled", "failed", "skipped"} {
		if previewJobStatusActive(status) {
			t.Fatalf("%s accepted", status)
		}
	}
}

func TestPreviewWildcardURLConfig(t *testing.T) {
	cfg, err := previewBaseURL("https://{token}.previews.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.hostToken {
		t.Fatal("host token mode not detected")
	}
	realToken, _, err := newPreviewToken()
	if err != nil {
		t.Fatal(err)
	}
	token, ok := cfg.tokenFromHost(realToken + ".previews.example.com")
	if !ok || token != realToken {
		t.Fatalf("tokenFromHost = %q,%v want %q", token, ok, realToken)
	}
	if _, ok := cfg.tokenFromHost("not-a-token.previews.example.com"); ok {
		t.Fatal("invalid token shape accepted")
	}
	if _, ok := cfg.hostTemplateMatch("not-a-token.previews.example.com"); !ok {
		t.Fatal("invalid-token wildcard host escaped the preview surface")
	}
	got := cfg.sharedURL(uuid.MustParse("11111111-1111-1111-1111-111111111111"), token)
	want := "https://" + token + ".previews.example.com/"
	if got != want {
		t.Fatalf("sharedURL = %q, want %q", got, want)
	}
}

func TestPreviewWildcardRequiresWholeFirstLabel(t *testing.T) {
	for _, raw := range []string{
		"https://preview-{token}.example.com",
		"https://{token}",
	} {
		if _, err := previewBaseURL(raw); err == nil {
			t.Fatalf("%s accepted", raw)
		}
	}
}

func TestPreviewPathURLConfig(t *testing.T) {
	cfg, err := previewBaseURL("https://previews.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.hostToken {
		t.Fatal("path mode detected as host-token mode")
	}
	id := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	got := cfg.sharedURL(id, "abcvwxyz234567abcdefghijklmnopqrstuv")
	want := "https://previews.example.com/p/11111111-1111-1111-1111-111111111111/abcvwxyz234567abcdefghijklmnopqrstuv/"
	if got != want {
		t.Fatalf("sharedURL = %q, want %q", got, want)
	}
}

func TestNewPreviewTokenIsDNSLabelSafe(t *testing.T) {
	token, hash, err := newPreviewToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(token) != 52 {
		t.Fatalf("token length = %d, want 52 (256-bit base32)", len(token))
	}
	if !validPreviewToken(token) {
		t.Fatalf("invalid token shape %q", token)
	}
	if !validPreviewToken("abcvwxyz234567abcdefghijklmnopqr") {
		t.Fatal("legacy 32-char preview token should stay accepted")
	}
	if validPreviewToken("short") {
		t.Fatal("short token accepted")
	}
	if len(hash) != 64 || hash == token {
		t.Fatalf("bad hash shape %q", hash)
	}
}

func TestPreviewHubEvictsClosedAfterTTL(t *testing.T) {
	hub := newPreviewHub()
	stale := uuid.New()
	fresh := uuid.New()
	hub.closed[stale] = time.Now().Add(-(previewTTL + time.Minute))
	hub.close(fresh)
	if _, ok := hub.closed[stale]; ok {
		t.Fatal("expired closed preview entry was not evicted")
	}
	if _, ok := hub.closed[fresh]; !ok {
		t.Fatal("fresh closed preview entry missing")
	}
}

func TestPreviewTunnelCarriesHTTP(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Backend", "yes")
		fmt.Fprintf(w, "backend:%s", r.URL.Path)
	}))
	defer backend.Close()
	backendURL, _ := url.Parse(backend.URL)
	hub, id := startTestTunnel(t, backendURL)

	transport := tunnelTransport(hub, id)
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	resp, err := client.Get(backend.URL + "/hello")
	if err != nil {
		t.Fatalf("round trip through tunnel: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "backend:/hello" || resp.Header.Get("X-Backend") != "yes" {
		t.Fatalf("status=%d body=%q headers=%v", resp.StatusCode, body, resp.Header)
	}
}

func TestReverseProxyOverPreviewTunnelCarriesWebSocket(t *testing.T) {
	backend := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		_, _ = io.Copy(ws, ws)
	}))
	defer backend.Close()
	backendURL, _ := url.Parse(backend.URL)
	hub, id := startTestTunnel(t, backendURL)

	proxy := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = "http"
			req.URL.Host = backendURL.Host
			req.Host = backendURL.Host
		},
		Transport: tunnelTransport(hub, id),
	}
	front := httptest.NewServer(proxy)
	defer front.Close()

	wsURL := "ws" + strings.TrimPrefix(front.URL, "http")
	cfg, err := websocket.NewConfig(wsURL, "http://browser.test")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := cfg.DialContext(context.Background())
	if err != nil {
		t.Fatalf("dial proxied websocket: %v", err)
	}
	defer ws.Close()
	if _, err := ws.Write([]byte("ping")); err != nil {
		t.Fatalf("write proxied websocket: %v", err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(bufio.NewReader(ws), buf); err != nil {
		t.Fatalf("read proxied websocket: %v", err)
	}
	if string(buf) != "ping" {
		t.Fatalf("echo = %q", buf)
	}
}

func TestPreviewHubTakeWaitsForLane(t *testing.T) {
	hub := newPreviewHub()
	id := uuid.New()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	got := make(chan net.Conn, 1)
	go func() { got <- hub.take(ctx, id) }()
	select {
	case conn := <-got:
		if conn != nil {
			conn.Close()
		}
		t.Fatal("empty pool produced a tunnel")
	case <-time.After(40 * time.Millisecond):
	}

	server, client := net.Pipe()
	defer client.Close()
	go func() {
		buf := []byte{0}
		if _, err := client.Read(buf); err != nil || buf[0] != previewControlGo {
			return
		}
		_, _ = client.Write([]byte{previewControlOK})
	}()
	hub.add(id, &trackedPreviewConn{Conn: server, done: make(chan struct{})})
	select {
	case conn := <-got:
		if conn == nil {
			t.Fatal("lane added during wait was not returned")
		} else {
			conn.Close()
		}
	case <-time.After(time.Second):
		t.Fatal("take did not observe a newly connected lane")
	}
}
