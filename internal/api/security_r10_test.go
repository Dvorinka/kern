package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dvorinka/kern/internal/config"
	"github.com/dvorinka/kern/internal/store"
)

func TestLoginEmailRateLimitAcrossRotatedXFF(t *testing.T) {
	st, ctx, _ := openHATestStore(t)
	user, _ := bootstrapHAUser(t, ctx, st, "xff-limit", "correct-pass-1234")
	cfg := &config.Config{
		Env:            "production",
		SessionSecret:  "test-session-secret-0123456789abcdef",
		SessionTTL:     time.Hour,
		AllowedOrigins: []string{"https://ci.example.test"},
		TrustedProxies: []string{"192.0.2.1"},
	}
	_, router := newHATestServer(t, st, nil, cfg, nil, nil)

	body, _ := json.Marshal(map[string]string{"email": user.Email, "password": "wrong"})
	for i := 0; i < 24; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "192.0.2.1:12345"
		req.Header.Set("X-Forwarded-For", fmt.Sprintf("198.51.100.%d", i+1))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: got %d want 401 (%s)", i+1, w.Code, w.Body.String())
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "192.0.2.1:12345"
	req.Header.Set("X-Forwarded-For", "198.51.100.250")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("25th attempt across rotated XFF: got %d want 429 (%s)", w.Code, w.Body.String())
	}
}

func TestUntrustedProxyIgnoresSpoofedXFF(t *testing.T) {
	st, ctx, _ := openHATestStore(t)
	user, _ := bootstrapHAUser(t, ctx, st, "untrusted-xff", "correct-pass-1234")
	cfg := &config.Config{
		Env:            "production",
		SessionSecret:  "test-session-secret-0123456789abcdef",
		SessionTTL:     time.Hour,
		AllowedOrigins: []string{"https://ci.example.test"},
	}
	_, router := newHATestServer(t, st, nil, cfg, nil, nil)

	body, _ := json.Marshal(map[string]string{"email": user.Email, "password": "wrong"})
	for i := 0; i < 8; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "198.51.100.9:12345"
		req.Header.Set("X-Forwarded-For", fmt.Sprintf("203.0.113.%d", i+1))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: got %d want 401", i+1, w.Code)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "198.51.100.9:12345"
	req.Header.Set("X-Forwarded-For", "203.0.113.200")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("9th attempt with spoofed XFF: got %d want 429", w.Code)
	}
}

func TestStaticJoinTokenRefusesOnlineRunnerOverwriteAndRateLimits(t *testing.T) {
	st, ctx, _ := openHATestStore(t)
	firstOrg, err := st.FirstOrg(ctx)
	if err != nil {
		bootstrapHAUser(t, ctx, st, "join-org", "correct-pass-1234")
		firstOrg, err = st.FirstOrg(ctx)
		if err != nil {
			t.Fatalf("first org: %v", err)
		}
	}
	name := "live-runner-" + fmt.Sprint(time.Now().UnixNano())
	r, err := st.RegisterRunner(ctx, store.RegisterRunnerParams{
		OrgID: firstOrg.ID, Name: name, TokenHash: "hash-" + name,
	})
	if err != nil {
		t.Fatalf("seed runner: %v", err)
	}
	t.Cleanup(func() {
		_ = st.DeleteRunner(ctx, firstOrg.ID, r.ID)
		_, _ = st.Pool().Exec(ctx, `DELETE FROM login_attempts WHERE bucket_key LIKE 'register|%'`)
	})

	cfg := &config.Config{
		Env:             "production",
		SessionSecret:   "test-session-secret-0123456789abcdef",
		SessionTTL:      time.Hour,
		RunnerJoinToken: "static-test-token-123456",
	}
	_, router := newHATestServer(t, st, nil, cfg, nil, nil)

	collision, _ := json.Marshal(map[string]any{"join_token": cfg.RunnerJoinToken, "name": name})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/runners/register", bytes.NewReader(collision))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "198.51.100.77:1111"
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("online collision status = %d, want 409 (%s)", w.Code, w.Body.String())
	}

	bad, _ := json.Marshal(map[string]any{"join_token": "wrong-token", "name": "attacker"})
	for i := 0; i < 8; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/runners/register", bytes.NewReader(bad))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "198.51.100.88:1111"
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("bad join %d: got %d want 401", i+1, w.Code)
		}
	}
	req = httptest.NewRequest(http.MethodPost, "/api/v1/runners/register", bytes.NewReader(bad))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "198.51.100.88:1111"
	w = httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("9th bad join: got %d want 429", w.Code)
	}
}
