package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCheckDrainCapacityRefusesLastRunner(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/runners":
			_, _ = w.Write([]byte(`{"runners":[{"id":"r1","name":"ci-1","status":"online","draining":false}]}`))
		case "/api/v1/queue/summary":
			_, _ = w.Write([]byte(`{"totals":{"queued_jobs":2}}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	c := &cli{server: srv.URL, token: "tok"}
	sel := []runnerRow{{ID: "r1", Name: "ci-1", Status: "online"}}
	err := c.checkDrainCapacity(context.Background(), sel, map[string]string{})
	if err == nil || !strings.Contains(err.Error(), "leaves 0 online non-draining runners") || !strings.Contains(err.Error(), "2 queued") {
		t.Fatalf("drain guard err = %v", err)
	}
	if err := c.checkDrainCapacity(context.Background(), sel, map[string]string{"force": "true"}); err != nil {
		t.Fatalf("forced drain rejected: %v", err)
	}
}

func TestVersionDrift(t *testing.T) {
	v := func(s string) runnerRow { return runnerRow{Version: s} }

	if got := versionDrift(nil); got != "" {
		t.Fatalf("empty fleet: %q", got)
	}
	if got := versionDrift([]runnerRow{v("v0.7.3"), v("v0.7.3")}); got != "" {
		t.Fatalf("uniform fleet: %q", got)
	}
	got := versionDrift([]runnerRow{v("v0.7.3"), v("v0.7.3"), v("v0.7.1"), v("")})
	want := "versions: unknown×1 v0.7.1×1 v0.7.3×2 — fleet is split, check 'kern runners self-update'"
	if got != want {
		t.Fatalf("drift = %q, want %q", got, want)
	}
}
