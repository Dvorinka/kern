package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dvorinka/kern/internal/oidc"
)

func TestAttestationEndpoint(t *testing.T) {
	got, err := attestationEndpoint("https://ci.example.com/api/v1/runners/jobs/abc/oidc-token?api-version=2.0")
	if err != nil {
		t.Fatal(err)
	}
	want := "https://ci.example.com/api/v1/runners/jobs/abc/attestations"
	if got != want {
		t.Fatalf("endpoint = %q, want %q", got, want)
	}
	if _, err := attestationEndpoint("https://ci.example.com/not-oidc"); err == nil {
		t.Fatal("unexpected endpoint path accepted")
	}
}

func TestAttestCreateAndVerify(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := oidc.New("https://ci.example.com", key)
	if err != nil {
		t.Fatal(err)
	}
	var gotToken string
	var gotSubjects []attestSubject
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/jwks.json" {
			_, _ = w.Write(issuer.JWKS())
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/attestations") {
			gotToken = r.Header.Get("Authorization")
			var body struct {
				Subjects []attestSubject `json:"subjects"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode body: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			gotSubjects = body.Subjects
			stmt := `{"_type":"https://in-toto.io/Statement/v1","subject":[{"name":"` +
				body.Subjects[0].Name + `","digest":{"sha256":"` + body.Subjects[0].Digest["sha256"] +
				`"}}],"predicateType":"https://slsa.dev/provenance/v1","predicate":{"buildDefinition":{}}}`
			env, err := issuer.SignDSSE("application/vnd.in-toto+json", []byte(stmt))
			if err != nil {
				t.Errorf("sign: %v", err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"bundle": env, "issuer": issuer.Issuer(), "key_id": issuer.KeyID(),
				"jwks_uri":       issuer.Issuer() + "/.well-known/jwks.json",
				"predicate_type": "https://slsa.dev/provenance/v1", "subjects": len(body.Subjects),
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", srv.URL+"/api/v1/runners/jobs/job-1/oidc-token?api-version=2.0")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "oidc1.job-1.secret")

	dir := t.TempDir()
	artifact := filepath.Join(dir, "app.tar.gz")
	payload := []byte("release artifact bytes")
	if err := os.WriteFile(artifact, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "provenance.intoto.dsse.json")
	c := &cli{json: true}
	if err := c.cmdAttest(context.Background(), []string{
		"create", "--subject-path", artifact, "--output", out,
	}); err != nil {
		t.Fatalf("attest create: %v", err)
	}
	if gotToken != "Bearer oidc1.job-1.secret" {
		t.Fatalf("Authorization = %q", gotToken)
	}
	sum := sha256.Sum256(payload)
	if len(gotSubjects) != 1 || gotSubjects[0].Digest["sha256"] != hex.EncodeToString(sum[:]) {
		t.Fatalf("subjects = %+v, want sha %x", gotSubjects, sum)
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatalf("bundle output missing: %v", err)
	}
	if err := c.cmdAttest(context.Background(), []string{
		"verify", out, "--issuer", srv.URL,
	}); err != nil {
		t.Fatalf("attest verify: %v", err)
	}
}

func TestAttestUnavailableHint(t *testing.T) {
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", "")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "")
	c := &cli{}
	err := c.cmdAttest(context.Background(), []string{"create", "--subject-path", "*.go"})
	if err == nil || !strings.Contains(err.Error(), "KERN_OIDC_ISSUER_KEY_FILE") ||
		!strings.Contains(err.Error(), "id-token: write") {
		t.Fatalf("err = %v, want actionable availability hint", err)
	}
}
