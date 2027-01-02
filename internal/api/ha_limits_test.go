package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/blobs"
	"github.com/dvorinka/kern/internal/config"
	"github.com/dvorinka/kern/internal/github"
	"github.com/dvorinka/kern/internal/orchestrator"
	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/workflows"
)

func openHATestStore(t *testing.T) (*store.Store, context.Context, string) {
	t.Helper()
	dsn := os.Getenv("KERN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("KERN_TEST_DATABASE_URL not set")
	}
	if !strings.Contains(dsn, "kern_test") {
		t.Skip("refusing to run against a non-kern_test database")
	}
	ctx := context.Background()
	lockTestDB(t, ctx, dsn)
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx, dsn); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return st, ctx, dsn
}

func newHATestServer(t *testing.T, st *store.Store, bs blobs.Store, cfg *config.Config, orch *orchestrator.Orchestrator, limiter *loginLimiter) (*Server, *gin.Engine) {
	t.Helper()
	log := zap.NewNop()
	if cfg == nil {
		cfg = &config.Config{
			Env:            "development",
			SessionSecret:  "test-session-secret-0123456789abcdef",
			SessionTTL:     time.Hour,
			AllowedOrigins: []string{"http://localhost:5173"},
		}
	}
	if orch == nil {
		orch = orchestrator.New(st, log, workflows.Compiler{DefaultImage: "ubuntu:24.04"})
	}
	if limiter == nil {
		limiter = newLoginLimiterWithStore(st, 8, time.Minute)
	}
	srv := &Server{
		Cfg: cfg, Store: st, Orch: orch, Blobs: bs, Log: log,
		GH: &github.Resolver{}, limiter: limiter,
		emailLimiter: newLoginLimiterWithStore(st, 24, 5*time.Minute),
		cliAuth: newCLIAuthStore(), previews: newPreviewHub(),
		stepLogBus: newLogBus(), jobWakeBus: newLogBus(),
		ghApps: make(map[uuid.UUID]*github.App), ghRepoApp: map[string]uuid.UUID{},
		ghAppStates: map[uuid.UUID]ghAppState{}, ghSkipSHA: map[string]time.Time{},
		jobCheckLocks: map[uuid.UUID]*jobCheckLock{}, metrics: newKernMetrics(),
	}
	gin.SetMode(gin.TestMode)
	return srv, srv.buildRouter()
}

func bootstrapHAUser(t *testing.T, ctx context.Context, st *store.Store, prefix, password string) (store.User, string) {
	t.Helper()
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	email := prefix + "-" + suffix + "@example.test"
	hash, err := auth.HashPassword(password)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	user, err := st.Bootstrap(ctx, prefix+"-"+suffix, "HA Org "+suffix, email, "HA User", hash)
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	tok, thash, err := auth.NewToken(auth.APIPrefix)
	if err != nil {
		t.Fatalf("new token: %v", err)
	}
	if _, err := st.CreateAPIToken(ctx, user.ID, "ha-test", auth.TokenPrefix(tok), thash,
		[]string{"read", "write", "admin"}, nil, nil, nil, 0); err != nil {
		t.Fatalf("create token: %v", err)
	}
	orgID, userID := user.OrgID, user.ID
	t.Cleanup(func() {
		cleanCtx := context.Background()
		_, _ = st.Pool().Exec(cleanCtx, `DELETE FROM login_attempts WHERE bucket_key LIKE $1`, "%"+email)
		_, _ = st.Pool().Exec(cleanCtx, `DELETE FROM orgs WHERE id = $1`, orgID)
		_, _ = st.Pool().Exec(cleanCtx, `DELETE FROM users WHERE id = $1`, userID)
	})
	return user, tok
}

func haRequest(router *gin.Engine, method, path, bearer string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if len(body) > 0 && strings.HasPrefix(path, "/api/v1/auth/login") {
		req.Header.Set("Content-Type", "application/json")
	} else if len(body) > 0 && (method == http.MethodPost || method == http.MethodPut) && strings.Contains(path, "/artifacts/") {
		req.Header.Set("Content-Type", "application/octet-stream")
	} else if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func loginBody(email, password string) []byte {
	raw, _ := json.Marshal(map[string]string{"email": email, "password": password})
	return raw
}

// Two API Server instances sharing Postgres must enforce one login-failure
// limit across both replicas, and a successful login on either resets it.
func TestDistributedLoginLimiterAcrossReplicas(t *testing.T) {
	st, ctx, _ := openHATestStore(t)
	user, _ := bootstrapHAUser(t, ctx, st, "ha-login", "correct-password")
	user2, _ := bootstrapHAUser(t, ctx, st, "ha-login-reset", "correct-password")
	cfg := &config.Config{
		Env: "development", SessionSecret: "test-session-secret-0123456789abcdef",
		SessionTTL: time.Hour, AllowedOrigins: []string{"http://localhost:5173"},
	}
	_, r1 := newHATestServer(t, st, nil, cfg, nil, newLoginLimiterWithStore(st, 3, time.Minute))
	_, r2 := newHATestServer(t, st, nil, cfg, nil, newLoginLimiterWithStore(st, 3, time.Minute))

	// Two failures on replica 1 plus one on replica 2 fill the shared bucket.
	for i, router := range []*gin.Engine{r1, r1, r2} {
		w := haRequest(router, http.MethodPost, "/api/v1/auth/login", "", loginBody(user.Email, "wrong-password"))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d = %d body=%s, want 401", i, w.Code, w.Body.String())
		}
	}
	for i, router := range []*gin.Engine{r1, r2} {
		w := haRequest(router, http.MethodPost, "/api/v1/auth/login", "", loginBody(user.Email, "wrong-password"))
		if w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), "rate_limited") {
			t.Fatalf("replica %d after shared limit = %d body=%s, want 429 rate_limited", i, w.Code, w.Body.String())
		}
	}

	// A successful login on replica 2 clears the shared bucket for replica 1.
	for i := 0; i < 2; i++ {
		w := haRequest(r1, http.MethodPost, "/api/v1/auth/login", "", loginBody(user2.Email, "wrong-password"))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("pre-reset failure %d = %d body=%s, want 401", i, w.Code, w.Body.String())
		}
	}
	if w := haRequest(r2, http.MethodPost, "/api/v1/auth/login", "", loginBody(user2.Email, "correct-password")); w.Code != http.StatusOK {
		t.Fatalf("successful login = %d body=%s, want 200", w.Code, w.Body.String())
	}
	for i := 0; i < 2; i++ {
		w := haRequest(r2, http.MethodPost, "/api/v1/auth/login", "", loginBody(user2.Email, "wrong-password"))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("post-reset failure %d = %d body=%s, want 401", i, w.Code, w.Body.String())
		}
	}
}

// Org run-rate quotas return 429 and are scoped per org.
func TestOrgRunQuotaAPI(t *testing.T) {
	st, ctx, _ := openHATestStore(t)
	userA, tokA := bootstrapHAUser(t, ctx, st, "ha-run-a", "password123")
	userB, tokB := bootstrapHAUser(t, ctx, st, "ha-run-b", "password123")
	cfg := &config.Config{Env: "development", SessionSecret: "test-session-secret-0123456789abcdef",
		SessionTTL: time.Hour, AllowedOrigins: []string{"http://localhost:5173"}}
	log := zap.NewNop()
	orch := orchestrator.New(st, log, workflows.Compiler{DefaultImage: "ubuntu:24.04"})
	orch.OrgMaxRunsPerHour = 1
	_, router := newHATestServer(t, st, nil, cfg, orch, nil)

	const wfYAML = "name: Quota\non: workflow_dispatch\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo hi\n"
	trigger := func(user store.User, tok string) *httptest.ResponseRecorder {
		t.Helper()
		p, err := st.CreateProject(ctx, user.OrgID, "runq-"+uuid.NewString()[:8], "Run Quota", "", "acme/q", "", "main")
		if err != nil {
			t.Fatalf("project: %v", err)
		}
		body, _ := json.Marshal(map[string]any{"workflow_path": "ci.yml", "workflow_yaml": wfYAML})
		return haRequest(router, http.MethodPost, "/api/v1/projects/"+p.Slug+"/runs", tok, body)
	}

	if w := trigger(userA, tokA); w.Code != http.StatusCreated {
		t.Fatalf("first run = %d body=%s, want 201", w.Code, w.Body.String())
	}
	if w := trigger(userA, tokA); w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), "org_run_quota_exceeded") {
		t.Fatalf("second run = %d body=%s, want 429 org_run_quota_exceeded", w.Code, w.Body.String())
	}
	// Another org has its own hourly bucket.
	if w := trigger(userB, tokB); w.Code != http.StatusCreated {
		t.Fatalf("other org run = %d body=%s, want 201", w.Code, w.Body.String())
	}
}

// Org blob quotas return 413 with a clear error code and delete the rejected blob.
func TestOrgBlobQuotaAPI(t *testing.T) {
	st, ctx, _ := openHATestStore(t)
	user, _ := bootstrapHAUser(t, ctx, st, "ha-blob", "password123")
	bs, err := blobs.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatalf("blobs: %v", err)
	}
	cfg := &config.Config{Env: "development", SessionSecret: "test-session-secret-0123456789abcdef",
		SessionTTL: time.Hour, AllowedOrigins: []string{"http://localhost:5173"}, OrgBlobQuotaMB: 1}
	_, router := newHATestServer(t, st, bs, cfg, nil, nil)

	p, err := st.CreateProject(ctx, user.OrgID, "blobq-"+uuid.NewString()[:8], "Blob Quota", "", "acme/blob", "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, err := st.UpsertWorkflow(ctx, p.ID, ".github/workflows/q.yml", "Quota")
	if err != nil {
		t.Fatalf("workflow: %v", err)
	}
	v, err := st.PutWorkflowVersion(ctx, wf.ID, "sha-"+uuid.NewString()[:8], "name: Q", map[string]any{}, true, nil, nil, true)
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	run, err := st.CreateRun(ctx, store.CreateRunParams{
		ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: v.ID,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
	}, []store.JobSeed{{
		Key: "build", JobKey: "build", Name: "Build", Needs: []string{},
		RunsOn: []string{"ubuntu-latest"}, Image: "ubuntu:24.04", TimeoutSeconds: 3600,
	}})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	jobs, err := st.JobsForRun(ctx, run.ID)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs: %v len=%d", err, len(jobs))
	}
	if err := st.SetJobQueued(ctx, jobs[0].ID); err != nil {
		t.Fatalf("queue: %v", err)
	}
	if _, err := st.PromoteQueuedRuns(ctx); err != nil {
		t.Fatalf("promote: %v", err)
	}
	runnerTok, runnerHash, err := auth.NewToken(auth.RunnerPrefix)
	if err != nil {
		t.Fatalf("runner token: %v", err)
	}
	runner, err := st.RegisterRunner(ctx, store.RegisterRunnerParams{
		OrgID: user.OrgID, Name: "ha-runner-" + uuid.NewString()[:8], Hostname: "ha-runner",
		OS: "linux", Arch: "amd64", Labels: []string{"ubuntu-latest"}, TokenHash: runnerHash,
	})
	if err != nil {
		t.Fatalf("runner: %v", err)
	}
	if claimed, err := st.ClaimJob(ctx, runner.ID, time.Minute); err != nil || claimed == nil {
		t.Fatalf("claim: claimed=%v err=%v", claimed, err)
	}

	body := bytes.Repeat([]byte("a"), 600_000)
	path := func(name string) string {
		return fmt.Sprintf("/api/v1/runners/jobs/%s/artifacts/%s", jobs[0].ID, name)
	}
	if w := haRequest(router, http.MethodPut, path("a.tar.gz"), runnerTok, body); w.Code != http.StatusCreated {
		t.Fatalf("first artifact = %d body=%s, want 201", w.Code, w.Body.String())
	}
	w := haRequest(router, http.MethodPut, path("b.tar.gz"), runnerTok, body)
	if w.Code != http.StatusRequestEntityTooLarge || !strings.Contains(w.Body.String(), "org_blob_quota_exceeded") {
		t.Fatalf("second artifact = %d body=%s, want 413 org_blob_quota_exceeded", w.Code, w.Body.String())
	}
}
