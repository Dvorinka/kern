package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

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
}
