package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCreateDeploymentAndStatus(t *testing.T) {
	var createBody map[string]any
	var statusBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("auth %q", r.Header.Get("Authorization"))
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/app/deployments":
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &createBody)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 42})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/app/deployments/42/statuses":
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &statusBody)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 7, "state": "success"})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := New(srv.URL, "tok")
	id, err := c.CreateDeployment(context.Background(), "acme/app", DeploymentRequest{
		Ref: "refs/heads/main", Environment: "production", Description: "deploy",
		TransientEnvironment: false,
	})
	if err != nil || id != 42 {
		t.Fatalf("CreateDeployment = %d, %v", id, err)
	}
	if createBody["environment"] != "production" || createBody["ref"] != "refs/heads/main" {
		t.Fatalf("create body = %v", createBody)
	}
	if ctxs, ok := createBody["required_contexts"].([]any); !ok || len(ctxs) != 0 {
		t.Fatalf("required_contexts = %#v, want empty array", createBody["required_contexts"])
	}
	if err := c.CreateDeploymentStatus(context.Background(), "acme/app", 42, DeploymentStatusRequest{
		State: "success", LogURL: "https://kern.example/runs/1",
		EnvironmentURL: "https://preview.example/", Description: "deployed",
	}); err != nil {
		t.Fatal(err)
	}
	if statusBody["state"] != "success" || statusBody["log_url"] != "https://kern.example/runs/1" ||
		statusBody["environment_url"] != "https://preview.example/" {
		t.Fatalf("status body = %v", statusBody)
	}
}

func TestDeploymentPermissionError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
	}))
	defer srv.Close()

	c := New(srv.URL, "tok")
	_, err := c.CreateDeployment(context.Background(), "acme/app", DeploymentRequest{Ref: "main", Environment: "prod"})
	if err == nil {
		t.Fatal("expected 403 error")
	}
	if StatusCode(err) != http.StatusForbidden {
		t.Fatalf("StatusCode = %d, want 403 (%v)", StatusCode(err), err)
	}
}
