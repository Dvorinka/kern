package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRiskyEnvKeys(t *testing.T) {
	got := riskyEnvKeys(map[string]string{
		"PATH": "/x", "JAVA_HOME": "/jdk", "DOCKER_HOST": "tcp://bad",
		"GOPROXY": "https://proxy", "https_proxy": "http://p",
	})
	want := []string{"DOCKER_HOST", "PATH", "https_proxy"}
	if len(got) != len(want) {
		t.Fatalf("riskyEnvKeys = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("riskyEnvKeys = %v, want %v", got, want)
		}
	}
	if len(riskyEnvKeys(nil)) != 0 {
		t.Fatal("nil env should yield no keys")
	}
}

// A project-scoped token cannot read /overview or /runners (#502): doctor
// must skip the fleet-wide checks instead of failing, and verify the scoped
// project endpoints it is allowed to see.
func TestDoctorScopedTokenSkipsFleet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		failScoped := func() {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"token_scoped","message":"this token is limited to specific projects"}}`))
		}
		switch r.URL.Path {
		case "/api/v1/auth/me":
			_, _ = w.Write([]byte(`{"user":{"email":"@vestyxdev","name":"@vestyxdev","role":"member"},"grant":{"scopes":["read","write"],"projects":["herald"],"pull_request":0,"github_login":"vestyxdev"}}`))
		case "/api/v1/overview", "/api/v1/runners":
			failScoped()
		case "/api/v1/projects/herald":
			_, _ = w.Write([]byte(`{"project":{"slug":"herald"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := &cli{server: srv.URL, token: "kern_scoped"}
	var checks []doctorCheck
	add := func(name, status, detail string) {
		checks = append(checks, doctorCheck{Name: name, Status: status, Detail: detail})
	}
	c.doctorFleet(context.Background(), add)

	byName := map[string]doctorCheck{}
	for _, ch := range checks {
		byName[ch.Name] = ch
		if ch.Status == "fail" {
			t.Fatalf("scoped doctor must not fail, got %+v (all: %+v)", ch, checks)
		}
	}
	if ch, ok := byName["overview"]; !ok || ch.Status != "skip" || !strings.Contains(ch.Detail, "herald") {
		t.Fatalf("overview check = %+v, want skip mentioning the scoped project", ch)
	}
	if ch, ok := byName["fleet"]; !ok || ch.Status != "skip" || !strings.Contains(ch.Detail, "diagnose") {
		t.Fatalf("fleet check = %+v, want skip pointing at kern diagnose", ch)
	}
	if ch, ok := byName["project herald"]; !ok || ch.Status != "ok" {
		t.Fatalf("project check = %+v, want ok (scoped endpoints healthy)", ch)
	}
}

// The runners list error for a scoped token must say why and what to run
// instead, not a bare token_scoped line.
func TestRunnersListScopedHint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"token_scoped","message":"this token is limited to specific projects"}}`))
	}))
	defer srv.Close()
	c := &cli{server: srv.URL, token: "kern_scoped", cfg: loadConfig()}
	err := c.cmdRunners(context.Background(), []string{"list"})
	if err == nil || !strings.Contains(err.Error(), "diagnose") {
		t.Fatalf("runners list err = %v, want a diagnose hint", err)
	}
}

func TestJobOIDCCheck(t *testing.T) {
	if ch := jobOIDCCheck(nil, ""); ch.Status != "skip" {
		t.Fatalf("nil enabled = %+v, want skip", ch)
	}
	yes := true
	if ch := jobOIDCCheck(&yes, "https://ci.example.com"); ch.Status != "ok" || !strings.Contains(ch.Detail, "https://ci.example.com") {
		t.Fatalf("enabled = %+v", ch)
	}
	no := false
	if ch := jobOIDCCheck(&no, ""); ch.Status != "warn" || !strings.Contains(ch.Detail, "KERN_OIDC_ISSUER_KEY_FILE") {
		t.Fatalf("disabled = %+v, want warn with key hint", ch)
	}
}

func TestFleetNewestVersion(t *testing.T) {
	rows := []runnerRow{
		{Version: "v0.16.0"},
		{Version: "v0.11.0"},
		{Version: "dev"},                    // non-comparable: never sets the bar
		{Version: ""},                       // unreported
		{Version: "v9.9.9", Draining: true}, // draining still counts: must converge
	}
	if got := fleetNewestVersion(rows); got != "v9.9.9" {
		t.Fatalf("fleetNewestVersion = %q, want v9.9.9", got)
	}
	if got := fleetNewestVersion([]runnerRow{{Version: "dev"}, {Version: ""}}); got != "" {
		t.Fatalf("fleetNewestVersion with no comparable = %q, want empty", got)
	}
}

func TestDoctorIdleOffKeepsVersionWarning(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/overview":
			_, _ = w.Write([]byte(`{"overview":{"runners_online":1,"runners_total":2}}`))
		case "/api/v1/runners":
			_, _ = w.Write([]byte(`{"runners":[{"name":"awake","status":"online","version":"v2.0.0"},{"name":"asleep","status":"offline","wake_on_demand":true,"version":"v1.0.0"}]}`))
		default:
			_, _ = w.Write([]byte("{}"))
		}
	}))
	defer srv.Close()
	c := &cli{server: srv.URL, token: "test-token"}
	var stale, idle bool
	c.doctorFleet(t.Context(), func(name, status, detail string) {
		if name == "runners" && status != "ok" {
			t.Error(detail)
		}
		if name == "runner asleep" {
			switch {
			case status == "warn" && strings.Contains(detail, "behind fleet"):
				stale = true
			case status == "ok" && strings.Contains(detail, "idle-off"):
				idle = true
			default:
				t.Errorf("unexpected %s: %s", status, detail)
			}
		}
	})
	if !stale || !idle {
		t.Fatal("missing version warning or idle-off information")
	}
}
