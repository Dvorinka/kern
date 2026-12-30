package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTopJSONActiveContext(t *testing.T) {
	for _, key := range []string{"KERN_CONTEXT", "KERN_SERVER", "KERN_URL", "KERN_TOKEN"} {
		t.Setenv(key, "")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Error("missing context credentials")
		}
		_, _ = w.Write([]byte(`{"overview":{},"runners":[],"runs":[]}`))
	}))
	defer srv.Close()
	c := &cli{json: true, cfg: configFile{CurrentContext: "active", Contexts: map[string]contextConfig{"active": {Server: srv.URL, Token: "test-token"}}}}
	out, err := captureStdout(t, func() error { return c.cmdTop(t.Context(), nil) })
	var result map[string]any
	if err != nil || json.Unmarshal([]byte(out), &result) != nil || result["overview"] == nil || result["runners"] == nil || result["runs"] == nil || result["queue"] == nil {
		t.Fatalf("top: %q, %v", out, err)
	}
}
