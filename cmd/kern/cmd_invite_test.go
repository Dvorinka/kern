package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func fastInvitePolling(t *testing.T) {
	t.Helper()
	old := invitePollFloor
	invitePollFloor = 5 * time.Millisecond
	t.Cleanup(func() { invitePollFloor = old })
}

func TestParseInviteURL(t *testing.T) {
	server, id, secret, err := parseInviteURL("https://kern.example/invite/0b6d#kinv_abc")
	if err != nil || server != "https://kern.example" || id != "0b6d" || secret != "kinv_abc" {
		t.Fatalf("got %q %q %q %v", server, id, secret, err)
	}
	// A KERN served under a path prefix keeps it.
	if server, _, _, err := parseInviteURL("https://ci.example/kern/invite/x#s"); err != nil || server != "https://ci.example/kern" {
		t.Fatalf("prefixed server %q %v", server, err)
	}
	for _, bad := range []string{"https://kern.example/invite/x", "kern.example/invite/x#s", "https://kern.example/runs/x#s", ""} {
		if _, _, _, err := parseInviteURL(bad); err == nil {
			t.Errorf("%q: expected error", bad)
		}
	}
}

// acceptInvite drives start -> pending -> token against a fake KERN and
// saves the issued token as a context named after the project and PR.
func TestAcceptInviteSavesContext(t *testing.T) {
	fastInvitePolling(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	polls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["secret"] != "kinv_s" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.URL.Path {
		case "/api/v1/invites/inv1/start":
			_, _ = w.Write([]byte(`{"device_code":"dc","user_code":"AB-12","verification_uri":"https://github.com/login/device","interval":0,"expires_in":60,"github_login":"vestyxdev","project":"herald","pull_request":120,"profile":"contributor"}`))
		case "/api/v1/invites/inv1/claim":
			polls++
			if body["device_code"] != "dc" || polls == 1 {
				w.WriteHeader(http.StatusAccepted)
				_, _ = w.Write([]byte(`{"status":"authorization_pending"}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"kern_issued","record":{"id":"tok1","prefix":"kern_iss"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := &cli{json: true, cfg: loadConfig()}
	if err := c.acceptInvite(context.Background(), srv.URL+"/invite/inv1#kinv_s", ""); err != nil {
		t.Fatal(err)
	}
	saved := loadConfig().Contexts["herald-pr-120"]
	if saved.Token != "kern_issued" || saved.Server != srv.URL || saved.Project != "herald" || polls != 2 {
		t.Fatalf("saved context %+v after %d polls", saved, polls)
	}
	if _, err := os.Stat(invitePendingPath()); !os.IsNotExist(err) {
		t.Fatalf("pending state must be cleared on success, stat err = %v", err)
	}
}

// A --no-wait accept starts the device flow, persists it, and exits without
// polling; a later claim resumes with the same device code instead of
// starting a new one (the approved code stays valid).
func TestAcceptInviteNoWaitThenClaimResumes(t *testing.T) {
	fastInvitePolling(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	starts, polls := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch r.URL.Path {
		case "/api/v1/invites/inv1/start":
			starts++
			_, _ = w.Write([]byte(`{"device_code":"dc","user_code":"AB-12","verification_uri":"https://github.com/login/device","interval":0,"expires_in":600,"github_login":"vestyxdev","project":"herald","pull_request":120,"profile":"contributor"}`))
		case "/api/v1/invites/inv1/claim":
			polls++
			if body["device_code"] != "dc" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"kern_issued","record":{"id":"tok1","prefix":"kern_iss"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	raw := srv.URL + "/invite/inv1#kinv_s"
	c := &cli{json: true, cfg: loadConfig()}
	if err := c.acceptInviteMode(context.Background(), raw, "", true, false); err != nil {
		t.Fatal(err)
	}
	if starts != 1 || polls != 0 {
		t.Fatalf("no-wait: starts=%d polls=%d, want 1/0", starts, polls)
	}
	fi, err := os.Stat(invitePendingPath())
	if err != nil {
		t.Fatalf("pending state not saved: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("pending state mode = %o, want 600 (it carries the invite secret)", fi.Mode().Perm())
	}

	if err := c.acceptInviteMode(context.Background(), raw, "", false, true); err != nil {
		t.Fatal(err)
	}
	if starts != 1 {
		t.Fatalf("claim must resume, not restart: starts=%d", starts)
	}
	if saved := loadConfig().Contexts["herald-pr-120"]; saved.Token != "kern_issued" {
		t.Fatalf("saved context %+v", saved)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(invitePendingPath()), "invite-pending.json")); !os.IsNotExist(err) {
		t.Fatalf("pending state must be cleared after claim, stat err = %v", err)
	}
}

// An expired pending state is discarded and accept starts a fresh flow.
func TestAcceptInviteDiscardsExpiredPending(t *testing.T) {
	fastInvitePolling(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	starts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/invites/inv1/start":
			starts++
			_, _ = w.Write([]byte(`{"device_code":"dc2","user_code":"CD-34","verification_uri":"https://github.com/login/device","interval":0,"expires_in":600,"github_login":"vestyxdev","project":"herald","pull_request":0,"profile":"maintainer"}`))
		case "/api/v1/invites/inv1/claim":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"kern_new","record":{"id":"tok2","prefix":"kern_new"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	raw := srv.URL + "/invite/inv1#kinv_s"
	server, id, secret, err := parseInviteURL(raw)
	if err != nil {
		t.Fatal(err)
	}
	stale := invitePending{Server: server, ID: id, Secret: secret, DeviceCode: "dc-old",
		ExpiresAt: time.Now().Add(-time.Minute)}
	if err := saveInvitePending(stale); err != nil {
		t.Fatal(err)
	}
	c := &cli{json: true, cfg: loadConfig()}
	if err := c.acceptInvite(context.Background(), raw, ""); err != nil {
		t.Fatal(err)
	}
	if starts != 1 {
		t.Fatalf("expired pending must restart the flow: starts=%d", starts)
	}
	if saved := loadConfig().Contexts["herald"]; saved.Token != "kern_new" {
		t.Fatalf("saved context %+v", saved)
	}
}
