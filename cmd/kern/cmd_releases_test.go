package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func captureCLIStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	fnErr := fn()
	_ = w.Close()
	os.Stdout = old
	out, _ := io.ReadAll(r)
	_ = r.Close()
	return string(out), fnErr
}

func clearCLIEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"KERN_SERVER", "KERN_URL", "KERN_TOKEN", "KERN_PROJECT", "KERN_CONTEXT"} {
		t.Setenv(k, "")
	}
}

func TestReleasesListCLIJSONAndTable(t *testing.T) {
	clearCLIEnv(t)
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		paths = append(paths, r.URL.Path)
		if r.URL.Path != "/api/v1/projects/demo/releases" && r.URL.Path != "/api/v1/releases" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"releases":[` +
			`{"id":"rel-1","org_id":"o-1","project_id":"p-1","tag":"v1.0.0","name":"First","sha":"abcdef1234567890","run_id":"run-1","run_number":7,"prerelease":false,"draft":false,"notes":"notes","published_at":"2026-12-20T10:00:00Z","created_at":"2026-12-20T10:00:00Z","updated_at":"2026-12-20T10:00:00Z","project_slug":"demo"},` +
			`{"id":"rel-2","org_id":"o-1","project_id":"p-1","tag":"v1.1.0-rc1","name":"RC","sha":"1234567890abcdef","run_id":null,"run_number":0,"prerelease":true,"draft":false,"notes":"","published_at":null,"created_at":"2026-12-21T10:00:00Z","updated_at":"2026-12-21T10:00:00Z","project_slug":"demo"}]}`))
	}))
	defer srv.Close()

	ctx := context.Background()
	c := &cli{server: srv.URL, token: "kern_test", project: "demo", json: true, cfg: loadConfig()}
	out, err := captureCLIStdout(t, func() error {
		return c.cmdReleases(ctx, []string{"list"})
	})
	if err != nil {
		t.Fatalf("releases list --json: %v", err)
	}
	var got []map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("releases JSON output: %v\n%s", err, out)
	}
	if len(got) != 2 || got[0]["tag"] != "v1.0.0" || got[1]["prerelease"] != true {
		t.Fatalf("releases JSON = %+v", got)
	}
	if len(paths) != 1 || paths[0] != "/api/v1/projects/demo/releases" {
		t.Fatalf("project-scoped paths = %v", paths)
	}

	c.project = ""
	if _, err := captureCLIStdout(t, func() error {
		return c.cmdReleases(ctx, []string{"list"})
	}); err != nil {
		t.Fatalf("org releases list --json: %v", err)
	}
	if len(paths) != 2 || paths[1] != "/api/v1/releases" {
		t.Fatalf("org paths = %v", paths)
	}

	c.json = false
	out, err = captureCLIStdout(t, func() error {
		return c.cmdReleases(ctx, []string{"list"})
	})
	if err != nil {
		t.Fatalf("releases table: %v", err)
	}
	for _, want := range []string{"TAG", "PROJECT", "STATUS", "v1.0.0", "published", "prerelease", "demo"} {
		if !strings.Contains(out, want) {
			t.Fatalf("releases table missing %q:\n%s", want, out)
		}
	}
}

func TestArtifactProvenanceCLIJSONAndSummary(t *testing.T) {
	clearCLIEnv(t)
	const body = `{
		"_type":"https://in-toto.io/Statement/v1",
		"subject":[{"name":"dist.tar.gz","digest":{"sha256":"deadbeefcafebabe"}}],
		"predicateType":"https://slsa.dev/provenance/v1",
		"predicate":{
			"buildDefinition":{
				"buildType":"https://kern.dev/build/v1",
				"externalParameters":{
					"artifact":"dist.tar.gz","artifact_size_bytes":123,"artifact_created_at":"2026-12-20T10:00:00Z",
					"repo":"acme/demo","ref":"refs/heads/main","sha":"abc123def456",
					"workflow_name":"CI","workflow_path":".github/workflows/ci.yml",
					"run_id":"run-1","run_number":7,"actor":"octocat","event":"push"
				},
				"internalParameters":{}
			},
			"runDetails":{
				"builder":{"id":"kern-runner:r-1","name":"runner-1","runner_id":"r-1","version":"v1.2.3"},
				"metadata":{"invocationId":"run-1","run_created_at":"2026-12-20T09:00:00Z","startedOn":"2026-12-20T09:01:00Z","finishedOn":"2026-12-20T09:05:00Z","artifact_created_at":"2026-12-20T09:04:00Z"}
			}
		},
		"attestation":"metadata","signed":false
	}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/artifacts/art-1/provenance" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	ctx := context.Background()
	c := &cli{server: srv.URL, token: "kern_test", json: true, cfg: loadConfig()}
	out, err := captureCLIStdout(t, func() error {
		return c.cmdArtifacts(ctx, []string{"provenance", "art-1"})
	})
	if err != nil {
		t.Fatalf("artifacts provenance --json: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("provenance JSON output: %v\n%s", err, out)
	}
	if doc["_type"] != "https://in-toto.io/Statement/v1" || doc["signed"] != false || doc["attestation"] != "metadata" {
		t.Fatalf("provenance JSON envelope = %+v", doc)
	}
	if !strings.Contains(out, `"sha256": "deadbeefcafebabe"`) && !strings.Contains(out, `"sha256":"deadbeefcafebabe"`) {
		t.Fatalf("provenance JSON missing subject digest:\n%s", out)
	}

	c.json = false
	out, err = captureCLIStdout(t, func() error {
		return c.cmdArtifacts(ctx, []string{"provenance", "art-1"})
	})
	if err != nil {
		t.Fatalf("artifacts provenance summary: %v", err)
	}
	for _, want := range []string{
		"attestation: metadata",
		"unsigned metadata attestation; not Sigstore/cosign signed",
		"subject: dist.tar.gz sha256:deadbeefcafebabe",
		"builder: kern-runner:r-1 name=runner-1 version=v1.2.3",
		"repo=acme/demo", "ref=refs/heads/main", "sha=abc123def456",
		"workflow=CI (.github/workflows/ci.yml) run=run-1 #7 actor=octocat event=push",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("provenance summary missing %q:\n%s", want, out)
		}
	}
}
