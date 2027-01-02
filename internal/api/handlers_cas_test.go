package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/blobs"
	"github.com/dvorinka/kern/internal/config"
	"github.com/dvorinka/kern/internal/store"
)

func makeTarPayload(t *testing.T, name, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	body := []byte(content)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func compressZstd(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCASRoutesAuthTrustEvictionAndArtifacts(t *testing.T) {
	st, ctx, _ := openClaimTestStore(t)
	owner, err := st.Bootstrap(ctx, "it-cas", "IT CAS", "cas@kern.local", "CAS", "x")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	suffix := uuid.NewString()[:8]
	p, err := st.CreateProject(ctx, owner.OrgID, "cas-"+suffix, "CAS", "", "acme/cas", "", "main")
	if err != nil {
		t.Fatal(err)
	}
	wf, err := st.UpsertWorkflow(ctx, p.ID, ".github/workflows/ci.yml", "CI")
	if err != nil {
		t.Fatal(err)
	}
	wfv, err := st.PutWorkflowVersion(ctx, wf.ID, "sha-"+suffix, "name: CI", nil, true, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	label := "cas-" + suffix
	r1Tok := "kernr_cas_r1_" + suffix
	r2Tok := "kernr_cas_r2_" + suffix
	r1, err := st.RegisterRunner(ctx, store.RegisterRunnerParams{
		OrgID: owner.OrgID, Name: "r1-" + suffix, Hostname: "r1", OS: "linux", Arch: "amd64",
		Labels: []string{label}, Executor: "docker", Concurrency: 3, TokenHash: auth.HashToken(r1Tok),
	})
	if err != nil {
		t.Fatal(err)
	}

	seedAndClaim := func(trust string) (store.Run, store.Job) {
		t.Helper()
		run, err := st.CreateRun(ctx, store.CreateRunParams{
			ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: wfv.ID,
			Event: "push", Ref: "refs/heads/main", SHA: "abc", TrustLevel: trust,
		}, []store.JobSeed{{
			Key: "build", JobKey: "build", Name: "build", RunsOn: []string{label},
			Needs: []string{}, Image: "ubuntu:24.04", TimeoutSeconds: 600,
		}})
		if err != nil {
			t.Fatal(err)
		}
		jobs, err := st.JobsForRun(ctx, run.ID)
		if err != nil || len(jobs) != 1 {
			t.Fatalf("jobs: %v len=%d", err, len(jobs))
		}
		if err := st.SetJobQueued(ctx, jobs[0].ID); err != nil {
			t.Fatal(err)
		}
		if _, err := st.PromoteQueuedRuns(ctx); err != nil {
			t.Fatal(err)
		}
		claimed, err := st.ClaimJob(ctx, r1.ID, 60*time.Second)
		if err != nil || claimed == nil {
			t.Fatalf("claim (%s): %v %v", trust, claimed, err)
		}
		return run, claimed.Job
	}

	trustedRun, trustedJob := seedAndClaim("trusted")
	forkRun, forkJob := seedAndClaim("fork")
	prRun, prJob := seedAndClaim("pull_request")
	if _, err := st.RegisterRunner(ctx, store.RegisterRunnerParams{
		OrgID: owner.OrgID, Name: "r2-" + suffix, Hostname: "r2", OS: "linux", Arch: "amd64",
		Labels: []string{label}, Executor: "docker", TokenHash: auth.HashToken(r2Tok),
	}); err != nil {
		t.Fatal(err)
	}

	fs, err := blobs.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{
		Store: st,
		Blobs: fs,
		Cfg: &config.Config{
			SessionSecret:         "test-session-secret-0123456789abcdef",
			ArtifactRetentionDays: 30,
			CASRetention:          time.Hour,
			CASProjectMaxBytes:    0, // triggered synchronously below to avoid goroutine race on cleanup
		},
		Log: zap.NewNop(),
	}
	gin.SetMode(gin.TestMode)
	router := srv.buildRouter()

	trustedCAS := srv.mintCASToken(trustedJob, trustedRun, owner.OrgID, time.Hour)
	forkCAS := srv.mintCASToken(forkJob, forkRun, owner.OrgID, time.Hour)
	prCAS := srv.mintCASToken(prJob, prRun, owner.OrgID, time.Hour)

	payload := bytes.Repeat([]byte("cas-object-block-"), 32)
	sum := sha256.Sum256(payload)
	digest := hex.EncodeToString(sum[:])
	casPath := "/api/v1/runners/jobs/" + trustedJob.ID.String() + "/cas/build/" + digest

	do := func(method, path, tok string, body []byte, accept string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	// PUT + HEAD + GET with cas1.* token.
	if w := do(http.MethodPut, casPath, trustedCAS, payload, ""); w.Code != http.StatusCreated {
		t.Fatalf("cas PUT (cas1) = %d %s", w.Code, w.Body)
	}
	if w := do(http.MethodHead, casPath, trustedCAS, nil, ""); w.Code != http.StatusOK || w.Header().Get("X-Kern-CAS-Digest") != digest {
		t.Fatalf("cas HEAD = %d headers=%v", w.Code, w.Header())
	}
	if w := do(http.MethodGet, casPath, r1Tok, nil, ""); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), payload) {
		t.Fatalf("cas GET (runner token) = %d len=%d", w.Code, w.Body.Len())
	}

	// SHA-256 mismatch returns 400 and cleans up unused blob.
	badDigest := strings.Repeat("b", 64)
	badPath := "/api/v1/runners/jobs/" + trustedJob.ID.String() + "/cas/build/" + badDigest
	if w := do(http.MethodPut, badPath, trustedCAS, []byte("wrong-content"), ""); w.Code != http.StatusBadRequest {
		t.Fatalf("cas PUT mismatch = %d %s, want 400", w.Code, w.Body)
	}
	if keys, err := fs.List("cas/build/"); err != nil || len(keys) != 1 {
		t.Fatalf("mismatched blob leaked on disk: %v (err=%v)", keys, err)
	}

	// Fork and pull_request tokens get 403 on PUT, 200 on GET/HEAD.
	forkPath := "/api/v1/runners/jobs/" + forkJob.ID.String() + "/cas/build/" + digest
	if w := do(http.MethodPut, forkPath, forkCAS, payload, ""); w.Code != http.StatusForbidden {
		t.Fatalf("fork cas PUT = %d, want 403", w.Code)
	}
	if w := do(http.MethodGet, forkPath, forkCAS, nil, ""); w.Code != http.StatusOK {
		t.Fatalf("fork cas GET = %d, want 200", w.Code)
	}
	prPath := "/api/v1/runners/jobs/" + prJob.ID.String() + "/cas/build/" + digest
	if w := do(http.MethodPut, prPath, prCAS, payload, ""); w.Code != http.StatusForbidden {
		t.Fatalf("pr cas PUT = %d, want 403", w.Code)
	}
	if w := do(http.MethodHead, prPath, prCAS, nil, ""); w.Code != http.StatusOK {
		t.Fatalf("pr cas HEAD = %d, want 200", w.Code)
	}

	// Wrong-job cas1 token gets 401; wrong runner gets 404.
	if w := do(http.MethodGet, forkPath, trustedCAS, nil, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong-job cas1 token = %d, want 401", w.Code)
	}
	if w := do(http.MethodGet, casPath, r2Tok, nil, ""); w.Code != http.StatusNotFound {
		t.Fatalf("wrong runner token = %d, want 404", w.Code)
	}

	// Artifact zstd upload dedup + zstd vs gzip transcode download.
	rawTar := makeTarPayload(t, "hello.txt", "zstd-transcode-check")
	zstdTar := compressZstd(t, rawTar)
	artPath := "/api/v1/runners/jobs/" + trustedJob.ID.String() + "/artifacts/bundle"
	w1 := do(http.MethodPut, artPath, r1Tok, zstdTar, "")
	if w1.Code != http.StatusCreated {
		t.Fatalf("artifact PUT 1 = %d %s", w1.Code, w1.Body)
	}
	w2 := do(http.MethodPut, artPath+"-dup", r1Tok, zstdTar, "")
	if w2.Code != http.StatusCreated {
		t.Fatalf("artifact PUT 2 = %d %s", w2.Code, w2.Body)
	}
	var artResp struct {
		Artifact struct {
			Deduped bool `json:"deduped"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(w2.Body.Bytes(), &artResp); err != nil || !artResp.Artifact.Deduped {
		t.Fatalf("expected second identical artifact upload deduped=true, got %s (err=%v)", w2.Body, err)
	}
	if keys, err := fs.List("cas/artifacts/"); err != nil || len(keys) != 1 {
		t.Fatalf("expected 1 deduplicated artifact blob, got %v (err=%v)", keys, err)
	}

	// Client requesting zstd receives raw zstd payload directly.
	wz := do(http.MethodGet, artPath, r1Tok, nil, "application/zstd")
	if wz.Code != http.StatusOK || wz.Header().Get("Content-Type") != "application/zstd" || !bytes.Equal(wz.Body.Bytes(), zstdTar) {
		t.Fatalf("artifact GET zstd = (%d, %q, len=%d)", wz.Code, wz.Header().Get("Content-Type"), wz.Body.Len())
	}
	// Legacy client omitting Accept: application/zstd receives transcoded gzip.
	wg := do(http.MethodGet, artPath, r1Tok, nil, "")
	if wg.Code != http.StatusOK || wg.Header().Get("Content-Type") != "application/gzip" {
		t.Fatalf("artifact GET gzip = (%d, %q)", wg.Code, wg.Header().Get("Content-Type"))
	}
	gr, err := gzip.NewReader(bytes.NewReader(wg.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	gotTar, err := io.ReadAll(gr)
	gr.Close()
	if err != nil || !bytes.Equal(gotTar, rawTar) {
		t.Fatalf("transcoded gzip tar mismatch: err=%v len=%d want=%d", err, len(gotTar), len(rawTar))
	}

	// Synchronous LRU eviction: protect a blob shared with an artifact row.
	sharedPayload := bytes.Repeat([]byte("shared-between-cas-and-art-"), 16)
	sharedSum := sha256.Sum256(sharedPayload)
	sharedDigest := hex.EncodeToString(sharedSum[:])
	sharedCASPath := "/api/v1/runners/jobs/" + trustedJob.ID.String() + "/cas/build/" + sharedDigest
	if w := do(http.MethodPut, sharedCASPath, trustedCAS, sharedPayload, ""); w.Code != http.StatusCreated {
		t.Fatalf("shared CAS PUT = %d %s", w.Code, w.Body)
	}
	sharedBlobKey := blobs.CASKey("build", sharedDigest)
	if _, err := st.CreateArtifactIfQuotas(ctx, trustedRun.ID, trustedJob.ID, "shared-ref", sharedBlobKey, int64(len(sharedPayload)), sharedDigest, 0, 0, 30); err != nil {
		t.Fatalf("create artifact referencing shared CAS blob: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `UPDATE cas_entries SET last_used_at = now() - interval '2 hours' WHERE digest = $1`, sharedDigest); err != nil {
		t.Fatal(err)
	}
	srv.Cfg.CASProjectMaxBytes = int64(len(payload))
	srv.evictCASOverflow(p.ID)
	// Row was evicted, yet the underlying cas/ blob must stay because the artifact still references it.
	if w := do(http.MethodHead, sharedCASPath, trustedCAS, nil, ""); w.Code != http.StatusNotFound {
		t.Fatalf("expected evicted CAS entry 404, got %d", w.Code)
	}
	if rc, _, err := fs.Open(sharedBlobKey); err != nil || rc == nil {
		t.Fatalf("shared CAS blob was deleted while artifact still references it: err=%v rc=%v", err, rc != nil)
	} else {
		rc.Close()
	}
}
