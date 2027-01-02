package api

// Exhaustive two-org tenant isolation suite (R7.2): both orgs are seeded with
// the full resource graph and Org B's credentials are driven against Org A's
// ids/slugs on every registered REST route, every MCP tool, and MCP resources.
// Every probe asserts no Org A marker leaks and that blocked mutations leave
// Org A untouched.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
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
	"github.com/dvorinka/kern/internal/secrets"
	"github.com/dvorinka/kern/internal/store"
)

type isoFixture struct {
	marker      string
	org         store.Org
	user        store.User
	cookie      *http.Cookie
	apiToken    string
	apiTokenID  uuid.UUID
	project     store.Project
	workflow    store.Workflow
	version     store.WorkflowVersion
	env         store.Environment
	runner      store.Runner
	runnerToken string
	run         store.Run
	job         store.Job
	step        store.Step
	queuedRun   store.Run
	queuedJob   store.Job
	heldRun     store.Run
	heldJob     store.Job
	deployRun   store.Run
	deployJob   store.Job
	deployment  store.Deployment
	artifact    store.Artifact
	cache       store.CacheEntry
	secretName  string
	varName     string
	invite      store.AccessInvite
	delivery    store.WebhookDelivery
	release     store.Release
	exec        store.ExecRequest
	preview     store.Preview
	ghApp       store.GitHubApp
	sessionID   uuid.UUID
	queuedKey   string
}

type isoEnv struct {
	t        *testing.T
	st       *store.Store
	cfg      *config.Config
	srv      *Server
	router   *gin.Engine
	blobs    blobs.Store
	ctx      context.Context
	a        isoFixture
	b        isoFixture
	extraB   *http.Cookie
	badExtra []string
}

func newIsolationEnv(t *testing.T) *isoEnv {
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
	bs, err := blobs.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatalf("blobs: %v", err)
	}
	cipher, err := secrets.New([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("cipher: %v", err)
	}
	// Configure a job OIDC issuer so the runner OIDC route exercises its
	// org check instead of short-circuiting on a disabled feature.
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(ecKey)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Env:                  "development",
		SessionSecret:        "test-session-secret-0123456789abcdef",
		SessionTTL:           time.Hour,
		AllowOrgCreate:       true,
		PublicBaseURL:        "https://kern.example.test",
		PreviewBaseURL:       "http://preview.example.test",
		SourceMaxBytes:       1 << 20,
		OIDCIssuerKeyFile:    writeTestKey(t, "EC PRIVATE KEY", der),
		GitHub:               config.GitHubConfig{APIBaseURL: "http://127.0.0.1:1"},
		ReleaseRepo:          "test/kern",
		DefaultImage:         "ubuntu:24.04",
		SchedulerTick:        time.Second,
		JobLease:             90 * time.Second,
		CacheMaxBytes:        1 << 30,
		CacheProjectMaxBytes: 1 << 30,
	}
	gin.SetMode(gin.TestMode)
	srv := &Server{
		Cfg:           cfg,
		Store:         st,
		Blobs:         bs,
		Cipher:        cipher,
		Log:           zap.NewNop(),
		GH:            &github.Resolver{},
		limiter:       newLoginLimiter(8, time.Minute),
		cliAuth:       newCLIAuthStore(),
		previews:      newPreviewHub(),
		stepLogBus:    newLogBus(),
		jobWakeBus:    newLogBus(),
		ghApps:        make(map[uuid.UUID]*github.App),
		ghRepoApp:     make(map[string]uuid.UUID),
		ghAppStates:   make(map[uuid.UUID]ghAppState),
		ghSkipSHA:     make(map[string]time.Time),
		jobCheckLocks: make(map[uuid.UUID]*jobCheckLock),
	}
	env := &isoEnv{t: t, st: st, cfg: cfg, srv: srv, router: srv.buildRouter(), blobs: bs, ctx: ctx}
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	env.a = seedIsolationOrg(t, env, "a", suffix, true)
	env.b = seedIsolationOrg(t, env, "b", suffix, false)
	env.extraB = env.newSession(env.b.user.ID)
	// Capture A's session id so the sessions-list probe can assert it never
	// appears in B's response.
	sessionsA, err := st.ListSessions(ctx, env.a.user.ID)
	if err != nil || len(sessionsA) == 0 {
		t.Fatalf("sessions A: %v (len=%d)", err, len(sessionsA))
	}
	env.a.sessionID = sessionsA[0].ID
	env.badExtra = []string{env.a.sessionID.String()}
	t.Cleanup(func() {
		// Remove the seeded tenants so later tests in this package (which share
		// the throwaway database) see a clean table again. Deleting the users'
		// orgs cascades projects, runs, jobs, runners, apps, settings, etc.
		cleanCtx := context.Background()
		var orgIDs []uuid.UUID
		rows, err := st.Pool().Query(cleanCtx, `
			SELECT DISTINCT org_id FROM org_members WHERE user_id = ANY($1)`,
			[]uuid.UUID{env.a.user.ID, env.b.user.ID})
		if err == nil {
			for rows.Next() {
				var id uuid.UUID
				if rows.Scan(&id) == nil {
					orgIDs = append(orgIDs, id)
				}
			}
			rows.Close()
		}
		for _, id := range orgIDs {
			_, _ = st.Pool().Exec(cleanCtx, `DELETE FROM webhook_deliveries WHERE org_id = $1`, id)
			_, _ = st.Pool().Exec(cleanCtx, `DELETE FROM notify_deliveries WHERE org_id = $1`, id)
		}
		if len(orgIDs) > 0 {
			_, _ = st.Pool().Exec(cleanCtx, `DELETE FROM orgs WHERE id = ANY($1)`, orgIDs)
		}
		_, _ = st.Pool().Exec(cleanCtx, `DELETE FROM users WHERE id = ANY($1)`,
			[]uuid.UUID{env.a.user.ID, env.b.user.ID})
	})
	return env
}

func seedIsolationOrg(t *testing.T, env *isoEnv, label, suffix string, withQueued bool) isoFixture {
	t.Helper()
	ctx, st := env.ctx, env.st
	marker := "iso-" + label + "-marker-" + suffix
	user, err := st.Bootstrap(ctx,
		"iso-"+label+"-"+suffix,
		"Org "+label+" "+marker,
		"iso-"+label+"-"+suffix+"@kern.local",
		"User "+marker,
		"x")
	if err != nil {
		t.Fatalf("bootstrap %s: %v", label, err)
	}
	var org store.Org
	if err := st.Pool().QueryRow(ctx,
		`SELECT id, slug, name, created_at FROM orgs WHERE id = $1`, user.OrgID).
		Scan(&org.ID, &org.Slug, &org.Name, &org.CreatedAt); err != nil {
		t.Fatalf("org %s: %v", label, err)
	}
	f := isoFixture{marker: marker, org: org, user: user}
	f.cookie = env.newSession(user.ID)
	tok, hash, err := auth.NewToken(auth.APIPrefix)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := st.CreateAPIToken(ctx, user.ID, "token-"+marker, auth.TokenPrefix(tok), hash,
		[]string{"read", "write", "admin"}, nil, nil, nil, 0)
	if err != nil {
		t.Fatalf("token %s: %v", label, err)
	}
	f.apiToken, f.apiTokenID = tok, rec.ID

	if err := st.PutOrgSetting(ctx, org.ID, "marker_key", marker); err != nil {
		t.Fatalf("org setting %s: %v", label, err)
	}
	for k, v := range map[string]string{
		"map.lat": "1", "map.lng": "2", "map.city": "City " + marker,
		"map.country": "US", "map.source": "manual",
	} {
		if err := st.PutOrgSetting(ctx, org.ID, k, v); err != nil {
			t.Fatal(err)
		}
	}
	f.project, err = st.CreateProject(ctx, org.ID, "proj-"+label+"-"+suffix,
		"Project "+marker, "", "acme-"+label+"/repo-"+suffix, "", "main")
	if err != nil {
		t.Fatalf("project %s: %v", label, err)
	}
	if err := st.PutProjectSetting(ctx, f.project.ID, "marker_key", marker); err != nil {
		t.Fatalf("project setting %s: %v", label, err)
	}
	f.workflow, err = st.UpsertWorkflow(ctx, f.project.ID, ".github/workflows/ci-"+suffix+".yml", "CI "+marker)
	if err != nil {
		t.Fatalf("workflow %s: %v", label, err)
	}
	f.version, err = st.PutWorkflowVersion(ctx, f.workflow.ID, "sha-"+suffix,
		"name: CI "+marker, map[string]any{"jobs": []any{}}, true, nil, nil, true)
	if err != nil {
		t.Fatalf("version %s: %v", label, err)
	}
	f.env, err = st.PutEnvironment(ctx, f.project.ID, "env-"+marker,
		store.EnvironmentInput{Protected: true, RequiredApprovals: 1})
	if err != nil {
		t.Fatalf("env %s: %v", label, err)
	}
	runnerTok, runnerHash, err := auth.NewToken(auth.RunnerPrefix)
	if err != nil {
		t.Fatal(err)
	}
	f.runner, err = st.RegisterRunner(ctx, store.RegisterRunnerParams{
		OrgID: org.ID, Name: "runner-" + marker, Hostname: "runner-" + label,
		OS: "linux", Arch: "amd64", Labels: []string{"ubuntu-latest"},
		TokenHash: runnerHash,
	})
	if err != nil {
		t.Fatalf("runner %s: %v", label, err)
	}
	f.runnerToken = runnerTok

	f.run, err = st.CreateRun(ctx, store.CreateRunParams{
		ProjectID: f.project.ID, WorkflowID: f.workflow.ID, WorkflowVersionID: f.version.ID,
		Event: "push", Ref: "refs/heads/" + marker, SHA: "sha-" + suffix,
		CommitMessage: marker, Actor: marker, TrustLevel: "trusted",
		Source: map[string]any{
			"repo_full_name": "acme-" + label + "/repo-" + suffix,
			"default_branch": "main",
		},
	}, []store.JobSeed{{
		Key: "j1", JobKey: "build", Name: "job " + marker,
		Needs: []string{}, RunsOn: []string{"ubuntu-latest"},
		Image: "ubuntu:24.04", TimeoutSeconds: 3600,
		Steps: []store.StepSeed{{Key: "step1", Name: "step " + marker,
			Spec: map[string]any{"run": "echo " + marker}}},
	}})
	if err != nil {
		t.Fatalf("run %s: %v", label, err)
	}
	jobs, err := st.JobsForRun(ctx, f.run.ID)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs %s: %v len=%d", label, err, len(jobs))
	}
	f.job = jobs[0]
	if err := st.SetJobQueued(ctx, f.job.ID); err != nil {
		t.Fatalf("queue %s: %v", label, err)
	}
	if _, err := st.PromoteQueuedRuns(ctx); err != nil {
		t.Fatalf("promote %s: %v", label, err)
	}
	claimed, err := st.ClaimJob(ctx, f.runner.ID, time.Minute)
	if err != nil || claimed == nil {
		t.Fatalf("claim %s: claimed=%v err=%v", label, claimed, err)
	}
	steps, err := st.StepsForJob(ctx, f.job.ID)
	if err != nil || len(steps) == 0 {
		t.Fatalf("steps %s: %v len=%d", label, err, len(steps))
	}
	f.step = steps[0]
	logKey := blobs.LogKey(f.run.ID.String(), f.job.ID.String(), f.step.Number)
	payload := []byte(marker + " log line\n")
	size, err := env.blobs.Append(logKey, payload)
	if err != nil {
		t.Fatalf("log blob %s: %v", label, err)
	}
	if err := st.AppendStepLog(ctx, f.job.ID, f.step.Number, logKey, int(size)); err != nil {
		t.Fatalf("step log %s: %v", label, err)
	}
	sumKey := blobs.SummaryKey(f.job.ID.String(), f.step.Number)
	if _, _, err := env.blobs.Put(sumKey, strings.NewReader(marker+" summary\n")); err != nil {
		t.Fatal(err)
	}
	if err := st.SetStepSummary(ctx, f.job.ID, f.step.Number, sumKey); err != nil {
		t.Fatalf("summary %s: %v", label, err)
	}

	if withQueued {
		f.queuedRun, err = st.CreateRun(ctx, store.CreateRunParams{
			ProjectID: f.project.ID, WorkflowID: f.workflow.ID, WorkflowVersionID: f.version.ID,
			Event: "push", Ref: "refs/heads/queued-" + marker, SHA: "sha-" + suffix,
			CommitMessage: marker, Actor: marker, TrustLevel: "trusted",
		}, []store.JobSeed{{
			Key: "q1", JobKey: "queued", Name: "queued " + marker,
			Needs: []string{}, RunsOn: []string{"ubuntu-latest"},
			Image: "ubuntu:24.04", TimeoutSeconds: 3600,
		}})
		if err != nil {
			t.Fatalf("queued run %s: %v", label, err)
		}
		qjobs, err := st.JobsForRun(ctx, f.queuedRun.ID)
		if err != nil || len(qjobs) != 1 {
			t.Fatalf("queued jobs %s: %v", label, err)
		}
		f.queuedJob = qjobs[0]
		if err := st.SetJobQueued(ctx, f.queuedJob.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := st.PromoteQueuedRuns(ctx); err != nil {
			t.Fatal(err)
		}
		f.queuedKey = f.queuedJob.ID.String()
	}

	f.heldRun, err = st.CreateRun(ctx, store.CreateRunParams{
		ProjectID: f.project.ID, WorkflowID: f.workflow.ID, WorkflowVersionID: f.version.ID,
		Event: "pull_request", Ref: "refs/pull/1/head", SHA: "sha-" + suffix,
		CommitMessage: marker, Actor: marker, TrustLevel: "fork", HoldForApproval: true,
	}, []store.JobSeed{{
		Key: "h1", JobKey: "held", Name: "held " + marker,
		Needs: []string{}, RunsOn: []string{"ubuntu-latest"},
		Image: "ubuntu:24.04", TimeoutSeconds: 3600,
	}})
	if err != nil {
		t.Fatalf("held run %s: %v", label, err)
	}
	hjobs, err := st.JobsForRun(ctx, f.heldRun.ID)
	if err != nil || len(hjobs) != 1 {
		t.Fatalf("held jobs %s: %v", label, err)
	}
	f.heldJob = hjobs[0]

	f.deployRun, err = st.CreateRun(ctx, store.CreateRunParams{
		ProjectID: f.project.ID, WorkflowID: f.workflow.ID, WorkflowVersionID: f.version.ID,
		Event: "workflow_dispatch", Ref: "refs/heads/main", SHA: "sha-" + suffix,
		CommitMessage: marker, Actor: marker, TrustLevel: "trusted",
	}, []store.JobSeed{{
		Key: "d1", JobKey: "deploy", Name: "deploy " + marker,
		Needs: []string{}, RunsOn: []string{"ubuntu-latest"},
		Image: "ubuntu:24.04", TimeoutSeconds: 3600, Environment: f.env.Name,
	}})
	if err != nil {
		t.Fatalf("deploy run %s: %v", label, err)
	}
	kjobs, err := st.JobsForRun(ctx, f.deployRun.ID)
	if err != nil || len(kjobs) != 1 {
		t.Fatalf("deploy jobs %s: %v", label, err)
	}
	f.deployJob = kjobs[0]
	f.deployment, err = st.CreateDeployment(ctx, f.project.ID, f.env.ID, f.deployRun.ID,
		f.deployJob.ID, "refs/heads/"+marker, "sha-"+suffix, "https://deploy-"+marker+".example.test", nil)
	if err != nil {
		t.Fatalf("deployment %s: %v", label, err)
	}
	if err := st.SetJobWaitingApproval(ctx, f.deployJob.ID); err != nil {
		t.Fatalf("park deployment %s: %v", label, err)
	}

	artKey := "artifacts/" + f.run.ID.String() + "/" + marker + ".tar.gz"
	artSize, artSHA, err := env.blobs.Put(artKey, strings.NewReader(marker+" artifact"))
	if err != nil {
		t.Fatal(err)
	}
	f.artifact, err = st.CreateArtifactIfQuota(ctx, f.run.ID, f.job.ID, "art-"+marker,
		artKey, artSize, artSHA, 0, 0)
	if err != nil {
		t.Fatalf("artifact %s: %v", label, err)
	}
	cacheKey := "cache-" + marker + "-" + suffix
	cacheRef := "cache/" + f.project.ID.String() + "/trusted/" + cacheKey
	cacheSize, _, err := env.blobs.Put(cacheRef, strings.NewReader(marker+" cache"))
	if err != nil {
		t.Fatal(err)
	}
	f.cache, err = st.SaveCacheEntry(ctx, f.project.ID, cacheKey, "", "trusted", cacheRef, cacheSize)
	if err != nil {
		t.Fatalf("cache %s: %v", label, err)
	}
	f.secretName = "secret-" + marker
	secAAD := fmt.Sprintf("secret|%s|-|-|%s", org.ID, f.secretName)
	secCT, secNonce, err := env.srv.Cipher.EncryptAAD("val-"+marker, secAAD)
	if err != nil {
		t.Fatalf("encrypt secret %s: %v", label, err)
	}
	if err := st.UpsertSecret(ctx, org.ID, nil, nil, f.secretName, secCT, secNonce); err != nil {
		t.Fatalf("secret %s: %v", label, err)
	}
	f.varName = "var-" + marker
	if err := st.UpsertVar(ctx, f.project.ID, f.varName, "value-"+marker); err != nil {
		t.Fatalf("var %s: %v", label, err)
	}
	f.invite, err = st.CreateInvite(ctx, store.AccessInvite{
		OrgID: org.ID, ProjectID: f.project.ID, CreatedBy: user.ID,
		Profile: "viewer", GitHubLogin: "user-" + label + "-" + suffix,
		SecretHash:      auth.HashToken("invite-secret-" + label + "-" + suffix),
		TokenTTLSeconds: 3600, MaxConcurrentJobs: 1, ExpiresAt: time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("invite %s: %v", label, err)
	}
	deliveryID := "delivery-" + label + "-" + suffix
	fresh, err := st.SaveWebhookDelivery(ctx, "github", deliveryID, "push",
		[]byte(`{"marker":"`+marker+`"}`), &org.ID)
	if err != nil || !fresh {
		t.Fatalf("webhook %s: fresh=%v err=%v", label, fresh, err)
	}
	if err := st.MarkWebhookProcessed(ctx, deliveryID, "processed", "error-"+marker); err != nil {
		t.Fatalf("mark webhook %s: %v", label, err)
	}
	rows, err := st.WebhookDeliveries(ctx, org.ID, "", "", 10)
	if err != nil {
		t.Fatalf("list webhook %s: %v", label, err)
	}
	for _, row := range rows {
		if row.DeliveryID == deliveryID {
			f.delivery = row
			break
		}
	}
	if f.delivery.ID == uuid.Nil {
		t.Fatalf("webhook %s not listed", label)
	}
	now := time.Now()
	f.release, err = st.UpsertRelease(ctx, store.ReleaseParams{
		OrgID: org.ID, ProjectID: f.project.ID, Tag: "v-" + marker,
		Name: "Release " + marker, SHA: "sha-" + suffix, RunID: &f.run.ID,
		Notes: marker, PublishedAt: &now,
	})
	if err != nil {
		t.Fatalf("release %s: %v", label, err)
	}
	st.AuditMeta(ctx, org.ID, &user.ID, "isolation.audit."+label, marker,
		map[string]any{"marker": marker})
	if _, err := st.InsertTestResults(ctx, f.job.ID, []store.TestResultInput{
		{Name: "test-" + marker, Status: "fail", DurationMS: 5, Message: marker},
	}); err != nil {
		t.Fatalf("test results %s: %v", label, err)
	}
	f.exec, err = st.CreateExec(ctx, f.job.ID, "echo "+marker, false, &user.ID)
	if err != nil {
		t.Fatalf("exec %s: %v", label, err)
	}
	f.preview, err = st.CreatePreview(ctx, org.ID, f.project.ID, f.run.ID, f.job.ID,
		user.ID, 8080, auth.HashToken("preview-token-"+label+"-"+suffix), time.Hour)
	if err != nil {
		t.Fatalf("preview %s: %v", label, err)
	}
	appSlug := "ghapp-" + label + "-" + suffix
	appAAD := fmt.Sprintf("ghapp|%s|%s", org.ID, appSlug)
	pemCT, pemN, err := env.srv.Cipher.EncryptAAD("pem-"+marker, appAAD)
	if err != nil {
		t.Fatalf("encrypt app pem: %v", err)
	}
	secCT, secN, err := env.srv.Cipher.EncryptAAD("webhook-secret-"+marker, appAAD)
	if err != nil {
		t.Fatalf("encrypt app secret: %v", err)
	}
	f.ghApp, err = st.PutGitHubApp(ctx, store.GitHubApp{
		OrgID: org.ID, AppID: int64(len(label)) + int64(len(suffix)) + time.Now().UnixNano()%1000000,
		Slug: appSlug, Name: "GitHub App " + marker,
		PEMCiphertext: pemCT, PEMNonce: pemN,
		SecretCiphertext: secCT, SecretNonce: secN,
		HTMLURL: "https://github.com/apps/" + appSlug, CreatedBy: user.ID,
	})
	if err != nil {
		t.Fatalf("github app %s: %v", label, err)
	}
	if err := st.EnqueueNotify(ctx, org.ID, f.project.ID, f.run.ID,
		"https://hooks.example.test/"+marker, []byte(`{"marker":"`+marker+`"}`)); err != nil {
		t.Fatalf("notify %s: %v", label, err)
	}
	return f
}

func (e *isoEnv) newSession(userID uuid.UUID) *http.Cookie {
	e.t.Helper()
	raw, hash, err := auth.NewToken("")
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.st.CreateSession(e.ctx, userID, hash, time.Now().Add(time.Hour)); err != nil {
		e.t.Fatalf("create session: %v", err)
	}
	return &http.Cookie{Name: auth.SessionCookie, Value: raw}
}

type isoProbe struct {
	route  string // exact "METHOD /api/v1/pattern" as registered by Gin
	path   string // concrete path (with query string)
	body   any
	auth   string // "session" | "token" | "runner" | "none" | "extra"
	want   int    // expected HTTP status
	bad    []string
	stream bool
}

func (e *isoEnv) do(p isoProbe) *httptest.ResponseRecorder {
	e.t.Helper()
	method := strings.SplitN(p.route, " ", 2)[0]
	var body io.Reader = http.NoBody
	if p.body != nil {
		var raw []byte
		switch v := p.body.(type) {
		case string:
			raw = []byte(v)
		case []byte:
			raw = v
		default:
			b, err := json.Marshal(v)
			if err != nil {
				e.t.Fatal(err)
			}
			raw = b
		}
		body = bytes.NewReader(raw)
	}
	ctx := context.Background()
	var cancel context.CancelFunc
	if p.stream {
		ctx, cancel = context.WithTimeout(ctx, time.Second)
		defer cancel()
	}
	req := httptest.NewRequest(method, p.path, body).WithContext(ctx)
	if p.body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	switch p.auth {
	case "session":
		req.AddCookie(e.b.cookie)
	case "extra":
		req.AddCookie(e.extraB)
	case "token":
		req.Header.Set("Authorization", "Bearer "+e.b.apiToken)
	case "runner":
		req.Header.Set("Authorization", "Bearer "+e.b.runnerToken)
	}
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	return w
}

func (e *isoEnv) checkProbes(probes []isoProbe, extraBad ...string) {
	e.t.Helper()
	for _, p := range probes {
		w := e.do(p)
		body := w.Body.String()
		if w.Code != p.want {
			e.t.Errorf("%s (%s): status=%d want=%d body=%s", p.route, p.path, w.Code, p.want, body)
		}
		for _, bad := range append([]string{e.a.marker}, append(extraBad, p.bad...)...) {
			if bad != "" && strings.Contains(body, bad) {
				e.t.Errorf("%s (%s): leaked %q in response: %s", p.route, p.path, bad, body)
			}
		}
	}
}

func TestTenantIsolationExhaustiveREST(t *testing.T) {
	e := newIsolationEnv(t)
	A := e.a
	api := "/api/v1"

	probes := []isoProbe{
		// Public/meta routes.
		{route: "GET /healthz", path: "/healthz", auth: "none", want: 200},
		{route: "GET /readyz", path: "/readyz", auth: "none", want: 200},
		{route: "GET /api/v1/meta", path: api + "/meta", auth: "none", want: 200},
		{route: "GET /.well-known/openid-configuration", path: "/.well-known/openid-configuration", auth: "none", want: 200},
		{route: "GET /.well-known/jwks.json", path: "/.well-known/jwks.json", auth: "none", want: 200},
		{route: "POST /api/v1/auth/login", path: api + "/auth/login", auth: "none", want: 401,
			body: map[string]any{"email": "nobody@kern.local", "password": "wrong"}},
		{route: "GET /api/v1/auth/oidc/login", path: api + "/auth/oidc/login", auth: "none", want: 404},
		{route: "GET /api/v1/auth/oidc/callback", path: api + "/auth/oidc/callback", auth: "none", want: 404},
		{route: "POST /api/v1/auth/token", path: api + "/auth/token", auth: "none", want: 401,
			body: map[string]any{"email": "nobody@kern.local", "password": "wrong"}},
		{route: "POST /api/v1/auth/cli/start", path: api + "/auth/cli/start", auth: "none", want: 201,
			body: map[string]any{}},
		{route: "POST /api/v1/auth/cli/poll", path: api + "/auth/cli/poll", auth: "none", want: 410,
			body: map[string]any{"device_code": "bogus"}},
		{route: "POST /api/v1/webhooks/github", path: api + "/webhooks/github", auth: "none", want: 401,
			body: map[string]any{}},
		{route: "GET /api/v1/public/runs/:id", path: api + "/public/runs/" + A.run.ID.String(), auth: "none", want: 404},
		{route: "GET /invite/:id", path: "/invite/" + A.invite.ID.String(), auth: "none", want: 200},
		{route: "POST /api/v1/invites/:id/start", path: api + "/invites/" + A.invite.ID.String() + "/start",
			auth: "none", want: 404, body: map[string]any{"secret": "wrong"}},
		{route: "POST /api/v1/invites/:id/claim", path: api + "/invites/" + A.invite.ID.String() + "/claim",
			auth: "none", want: 404, body: map[string]any{"secret": "wrong", "device_code": "x"}},
		{route: "POST /api/v1/runners/register", path: api + "/runners/register", auth: "none", want: 401,
			body: map[string]any{"join_token": "bogus"}},
		{route: "GET /api/v1/update/plan", path: api + "/update/plan", auth: "none", want: 401},
		{route: "POST /api/v1/update/status", path: api + "/update/status", auth: "none", want: 401,
			body: map[string]any{"state": "idle"}},
		{route: "GET /api/v1/cache-dl/:token", path: api + "/cache-dl/bogus", auth: "none", want: 404},

		// Auth / org management.
		{route: "POST /api/v1/auth/logout", path: api + "/auth/logout", auth: "extra", want: 204},
		{route: "GET /api/v1/auth/me", path: api + "/auth/me", auth: "session", want: 200},
		{route: "GET /api/v1/orgs", path: api + "/orgs", auth: "session", want: 200},
		{route: "POST /api/v1/orgs", path: api + "/orgs", auth: "session", want: 201,
			body: map[string]any{"name": "New Org " + strings.ReplaceAll(uuid.NewString(), "-", "")[:8],
				"slug": "new-org-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]}},
		{route: "POST /api/v1/auth/switch-org", path: api + "/auth/switch-org", auth: "session", want: 404,
			body: map[string]any{"org_id": A.org.ID.String()}},
		{route: "GET /api/v1/auth/cli/lookup", path: api + "/auth/cli/lookup?code=AAAA-2222", auth: "session", want: 404},
		{route: "POST /api/v1/auth/cli/approve", path: api + "/auth/cli/approve", auth: "session", want: 404,
			body: map[string]any{"user_code": "AAAA-2222"}},
		{route: "PUT /api/v1/auth/me/prefs", path: api + "/auth/me/prefs", auth: "session", want: 200,
			body: map[string]any{"prefs": map[string]any{"theme": "paper"}}},
		{route: "GET /api/v1/auth/tokens", path: api + "/auth/tokens", auth: "session", want: 200},
		{route: "POST /api/v1/auth/tokens", path: api + "/auth/tokens", auth: "session", want: 201,
			body: map[string]any{"name": "iso-b-read", "scopes": []string{"read"}}},
		{route: "DELETE /api/v1/auth/tokens/:id", path: api + "/auth/tokens/" + A.apiTokenID.String(),
			auth: "session", want: 404},
		{route: "GET /api/v1/auth/sessions", path: api + "/auth/sessions", auth: "session", want: 200},
		{route: "DELETE /api/v1/auth/sessions/:id", path: api + "/auth/sessions/" + A.sessionID.String(),
			auth: "session", want: 404},
		{route: "POST /api/v1/auth/sessions/revoke-others", path: api + "/auth/sessions/revoke-others",
			auth: "session", want: 200},

		// Dashboard/collection reads.
		{route: "GET /api/v1/overview", path: api + "/overview", auth: "session", want: 200},
		{route: "GET /api/v1/queue/summary", path: api + "/queue/summary", auth: "session", want: 200},
		{route: "GET /api/v1/queue/summary", path: api + "/queue/summary?project=" + A.project.Slug,
			auth: "session", want: 404},
		{route: "POST /api/v1/queue/cleanup", path: api + "/queue/cleanup", auth: "session", want: 200,
			body: map[string]any{"dry_run": true}},
		{route: "GET /api/v1/projects", path: api + "/projects", auth: "session", want: 200},
		{route: "GET /api/v1/projects", path: api + "/projects?summary=1", auth: "session", want: 200},
		{route: "POST /api/v1/projects", path: api + "/projects", auth: "session", want: 201,
			body: map[string]any{"slug": "b-new-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8],
				"name": "B New", "repo_url": "https://example.test/b/new"}},
		{route: "GET /api/v1/logs/search", path: api + "/logs/search?q=" + A.marker, auth: "session", want: 200},
		{route: "GET /api/v1/logs/search", path: api + "/logs/search?q=" + A.marker + "&project=" + A.project.Slug,
			auth: "session", want: 200},
		{route: "GET /api/v1/logs/search", path: api + "/logs/search?q=" + A.marker + "&run=" + A.run.ID.String(),
			auth: "session", want: 200},
		{route: "GET /api/v1/runs", path: api + "/runs", auth: "session", want: 200},
		{route: "GET /api/v1/runs", path: api + "/runs?project=" + A.project.Slug, auth: "session", want: 404},
		{route: "GET /api/v1/runs/jobs", path: api + "/runs/jobs?ids=" + A.run.ID.String(), auth: "session", want: 200},
		{route: "GET /api/v1/runs/day-counts", path: api + "/runs/day-counts", auth: "session", want: 200},
		{route: "GET /api/v1/runs/day-counts", path: api + "/runs/day-counts?project=" + A.project.Slug,
			auth: "session", want: 404},
		{route: "GET /api/v1/jobs", path: api + "/jobs", auth: "session", want: 200},
		{route: "POST /api/v1/runs/clear-cancelled", path: api + "/runs/clear-cancelled?project=" + A.project.Slug,
			auth: "session", want: 404},
		{route: "POST /api/v1/runs/prune", path: api + "/runs/prune", auth: "session", want: 404,
			body: map[string]any{"project": A.project.Slug, "status": "cancelled", "older_than_seconds": 0, "dry_run": true}},
		{route: "POST /api/v1/runs/clear", path: api + "/runs/clear", auth: "session", want: 404,
			body: map[string]any{"project": A.project.Slug, "status": "cancelled", "older_than_seconds": 0, "dry_run": true}},
		{route: "POST /api/v1/runs/cancel-bulk", path: api + "/runs/cancel-bulk", auth: "session", want: 404,
			body: map[string]any{"project": A.project.Slug, "pr": 1, "dry_run": true}},
		{route: "GET /api/v1/runs/:id", path: api + "/runs/" + A.run.ID.String(), auth: "session", want: 404},
		{route: "DELETE /api/v1/runs/:id", path: api + "/runs/" + A.run.ID.String(), auth: "session", want: 404},
		{route: "GET /api/v1/runs/:id", path: api + "/runs/" + A.run.ID.String()[:8], auth: "session", want: 404},
		{route: "POST /api/v1/runs/:id/cancel", path: api + "/runs/" + A.run.ID.String() + "/cancel",
			auth: "session", want: 404},
		{route: "POST /api/v1/runs/:id/approve", path: api + "/runs/" + A.heldRun.ID.String() + "/approve",
			auth: "session", want: 404},
		{route: "POST /api/v1/runs/:id/rerun", path: api + "/runs/" + A.run.ID.String() + "/rerun",
			auth: "session", want: 404},
		{route: "GET /api/v1/runs/:id/stream", path: api + "/runs/" + A.run.ID.String() + "/stream",
			auth: "session", want: 404, stream: true},
		{route: "GET /api/v1/runs/:id/diagnose", path: api + "/runs/" + A.run.ID.String() + "/diagnose",
			auth: "session", want: 404},
		{route: "GET /api/v1/steps/:stepID/logs", path: api + "/steps/" + A.step.ID.String() + "/logs",
			auth: "session", want: 404},
		{route: "GET /api/v1/steps/:stepID/logs/stream", path: api + "/steps/" + A.step.ID.String() + "/logs/stream",
			auth: "session", want: 404, stream: true},
		{route: "GET /api/v1/steps/:stepID/summary", path: api + "/steps/" + A.step.ID.String() + "/summary",
			auth: "session", want: 404},
		{route: "GET /api/v1/runs/:id/tests", path: api + "/runs/" + A.run.ID.String() + "/tests",
			auth: "session", want: 404},

		// Projects and project-scoped surfaces.
		{route: "GET /api/v1/projects/:project", path: api + "/projects/" + A.project.Slug, auth: "session", want: 404},
		{route: "GET /api/v1/projects/:project/delete-impact", path: api + "/projects/" + A.project.Slug +
			"/delete-impact", auth: "session", want: 404},
		{route: "PATCH /api/v1/projects/:project", path: api + "/projects/" + A.project.Slug,
			auth: "session", want: 404, body: map[string]any{"archived": true}},
		{route: "DELETE /api/v1/projects/:project", path: api + "/projects/" + A.project.Slug,
			auth: "session", want: 404},
		{route: "POST /api/v1/projects/:project/clear", path: api + "/projects/" + A.project.Slug + "/clear",
			auth: "session", want: 404, body: map[string]any{"dry_run": true}},
		{route: "POST /api/v1/projects/:project/sync", path: api + "/projects/" + A.project.Slug + "/sync",
			auth: "session", want: 404},
		{route: "PUT /api/v1/projects/:project/source", path: api + "/projects/" + A.project.Slug + "/source",
			auth: "session", want: 404, body: "bundle"},
		{route: "GET /api/v1/projects/:project/source/resolve", path: api + "/projects/" + A.project.Slug +
			"/source/resolve?sha256=" + strings.Repeat("a", 64), auth: "session", want: 404},
		{route: "GET /api/v1/projects/:project/workflows", path: api + "/projects/" + A.project.Slug + "/workflows",
			auth: "session", want: 404},
		{route: "GET /api/v1/projects/:project/workflows/:workflowID/readiness", path: api + "/projects/" +
			A.project.Slug + "/workflows/" + A.workflow.ID.String() + "/readiness", auth: "session", want: 404},
		{route: "POST /api/v1/projects/:project/workflows/:workflowID/runs", path: api + "/projects/" +
			A.project.Slug + "/workflows/" + A.workflow.ID.String() + "/runs", auth: "session", want: 404,
			body: map[string]any{}},
		{route: "POST /api/v1/projects/:project/runs", path: api + "/projects/" + A.project.Slug + "/runs",
			auth: "session", want: 404, body: map[string]any{}},
		{route: "PATCH /api/v1/projects/:project/workflows/:workflowID", path: api + "/projects/" +
			A.project.Slug + "/workflows/" + A.workflow.ID.String(), auth: "session", want: 404,
			body: map[string]any{"disabled": true}},
		{route: "GET /api/v1/projects/:project/invites", path: api + "/projects/" + A.project.Slug + "/invites",
			auth: "session", want: 404},
		{route: "POST /api/v1/projects/:project/invites", path: api + "/projects/" + A.project.Slug + "/invites",
			auth: "session", want: 404, body: map[string]any{"github_login": "someone", "profile": "viewer"}},
		{route: "DELETE /api/v1/projects/:project/invites/:id", path: api + "/projects/" + A.project.Slug +
			"/invites/" + A.invite.ID.String(), auth: "session", want: 404},
		{route: "GET /api/v1/projects/:project/environments", path: api + "/projects/" + A.project.Slug +
			"/environments", auth: "session", want: 404},
		{route: "PUT /api/v1/projects/:project/environments/:name", path: api + "/projects/" + A.project.Slug +
			"/environments/" + A.env.Name, auth: "session", want: 404, body: map[string]any{}},
		{route: "DELETE /api/v1/projects/:project/environments/:name", path: api + "/projects/" + A.project.Slug +
			"/environments/" + A.env.Name, auth: "session", want: 404},
		{route: "POST /api/v1/projects/:project/environments/:name/promote", path: api + "/projects/" +
			A.project.Slug + "/environments/" + A.env.Name + "/promote", auth: "session", want: 404,
			body: map[string]any{"from_env": "other"}},
		{route: "GET /api/v1/projects/:project/settings", path: api + "/projects/" + A.project.Slug + "/settings",
			auth: "session", want: 404},
		{route: "PUT /api/v1/projects/:project/settings", path: api + "/projects/" + A.project.Slug + "/settings",
			auth: "session", want: 404, body: map[string]any{"self_heal": "auto"}},
		{route: "GET /api/v1/projects/:project/flakes", path: api + "/projects/" + A.project.Slug + "/flakes",
			auth: "session", want: 404},
		{route: "GET /api/v1/projects/:project/icon", path: api + "/projects/" + A.project.Slug + "/icon",
			auth: "session", want: 404},
		{route: "GET /api/v1/projects/:project/icons", path: api + "/projects/" + A.project.Slug + "/icons",
			auth: "session", want: 404},
		{route: "GET /api/v1/projects/:project/releases", path: api + "/projects/" + A.project.Slug + "/releases",
			auth: "session", want: 404},
		{route: "GET /api/v1/releases", path: api + "/releases", auth: "session", want: 200},
		{route: "GET /api/v1/releases", path: api + "/releases?project=" + A.project.Slug, auth: "session", want: 404},

		// GitHub App org surfaces.
		{route: "GET /api/v1/github-app/manifest", path: api + "/github-app/manifest", auth: "session", want: 200},
		{route: "GET /api/v1/github-app/callback", path: api + "/github-app/callback", auth: "session", want: 403},
		{route: "GET /api/v1/github-app/status", path: api + "/github-app/status", auth: "session", want: 200},
		{route: "DELETE /api/v1/github-app/:id", path: api + "/github-app/" + A.ghApp.ID.String(),
			auth: "session", want: 404},

		// Runners and fleet.
		{route: "GET /api/v1/runners", path: api + "/runners", auth: "session", want: 200},
		{route: "POST /api/v1/enroll-tokens", path: api + "/enroll-tokens", auth: "session", want: 201,
			body: map[string]any{"name": "iso-enroll"}},
		{route: "POST /api/v1/runners", path: api + "/runners", auth: "session", want: 201,
			body: map[string]any{"name": "iso-jit-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]}},
		{route: "POST /api/v1/runners/:id/drain", path: api + "/runners/" + A.runner.ID.String() + "/drain",
			auth: "session", want: 404, body: map[string]any{"draining": true}},
		{route: "POST /api/v1/runners/:id/auto-update", path: api + "/runners/" + A.runner.ID.String() + "/auto-update",
			auth: "session", want: 404, body: map[string]any{"enabled": true}},
		{route: "PATCH /api/v1/runners/:id", path: api + "/runners/" + A.runner.ID.String(),
			auth: "session", want: 404, body: map[string]any{"icon": "b-icon", "wake_on_demand": false}},
		{route: "PATCH /api/v1/runners/:id/geo", path: api + "/runners/" + A.runner.ID.String() + "/geo",
			auth: "session", want: 404, body: map[string]any{"lat": 1, "lng": 2, "city": "x"}},
		{route: "DELETE /api/v1/runners/:id", path: api + "/runners/" + A.runner.ID.String(),
			auth: "session", want: 404},
		{route: "GET /api/v1/instance/map", path: api + "/instance/map", auth: "session", want: 200},
		{route: "PATCH /api/v1/instance/geo", path: api + "/instance/geo", auth: "session", want: 200,
			body: map[string]any{"lat": 3, "lng": 4, "city": "B City", "country": "US"}},

		// Cache, webhooks, deployments, members, settings, usage, audit.
		{route: "GET /api/v1/cache", path: api + "/cache", auth: "session", want: 200},
		{route: "POST /api/v1/cache/prune", path: api + "/cache/prune", auth: "session", want: 404,
			body: map[string]any{"project": A.project.Slug, "older_than_seconds": 0, "dry_run": true}},
		{route: "DELETE /api/v1/cache/:id", path: api + "/cache/" + A.cache.ID.String(),
			auth: "session", want: 404},
		{route: "GET /api/v1/webhooks/deliveries", path: api + "/webhooks/deliveries", auth: "session", want: 200},
		{route: "GET /api/v1/webhooks/deliveries/:id", path: api + "/webhooks/deliveries/" + A.delivery.ID.String(),
			auth: "session", want: 404},
		{route: "GET /api/v1/deployments", path: api + "/deployments", auth: "session", want: 200},
		{route: "GET /api/v1/deployments", path: api + "/deployments?project=" + A.project.Slug,
			auth: "session", want: 404},
		{route: "POST /api/v1/jobs/:id/approve", path: api + "/jobs/" + A.deployJob.ID.String() + "/approve",
			auth: "session", want: 404},
		{route: "POST /api/v1/jobs/:id/reject", path: api + "/jobs/" + A.deployJob.ID.String() + "/reject",
			auth: "session", want: 404},
		{route: "POST /api/v1/deployments/:id/rollback", path: api + "/deployments/" + A.deployment.ID.String() +
			"/rollback", auth: "session", want: 404},
		{route: "GET /api/v1/members", path: api + "/members", auth: "session", want: 200},
		{route: "POST /api/v1/members", path: api + "/members", auth: "session", want: 201,
			body: map[string]any{"email": "member-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8] + "@kern.local",
				"name": "New Member", "password": "password123", "role": "member"}},
		{route: "PATCH /api/v1/members/:id", path: api + "/members/" + A.user.ID.String(),
			auth: "session", want: 404, body: map[string]any{"role": "member"}},
		{route: "DELETE /api/v1/members/:id", path: api + "/members/" + A.user.ID.String(),
			auth: "session", want: 404},
		{route: "GET /api/v1/settings", path: api + "/settings", auth: "session", want: 200},
		{route: "GET /api/v1/settings/schema", path: api + "/settings/schema", auth: "session", want: 200},
		{route: "GET /api/v1/settings/runtime", path: api + "/settings/runtime", auth: "session", want: 200},
		{route: "PATCH /api/v1/settings/runtime", path: api + "/settings/runtime", auth: "session", want: 200,
			body: map[string]any{"values": map[string]string{"default_image": "ubuntu:24.04"}, "dry_run": true}},
		{route: "DELETE /api/v1/settings/runtime/:key", path: api + "/settings/runtime/default_image", auth: "session", want: 404},
		{route: "POST /api/v1/settings/runtime/sync", path: api + "/settings/runtime/sync", auth: "session", want: 200},
		{route: "PUT /api/v1/settings", path: api + "/settings", auth: "session", want: 200,
			body: map[string]any{"self_heal": "approve"}},
		{route: "GET /api/v1/usage", path: api + "/usage", auth: "session", want: 200},
		{route: "GET /api/v1/notifications", path: api + "/notifications", auth: "session", want: 200},
		{route: "GET /api/v1/notifications/deliveries", path: api + "/notifications/deliveries",
			auth: "session", want: 200},
		{route: "GET /api/v1/audit", path: api + "/audit", auth: "session", want: 200},
		{route: "GET /api/v1/audit/export", path: api + "/audit/export", auth: "session", want: 200},
		{route: "GET /api/v1/instance/update", path: api + "/instance/update", auth: "session", want: 200},
		{route: "GET /api/v1/geo/reverse", path: api + "/geo/reverse?lat=999&lon=0", auth: "session", want: 400},
		{route: "GET /api/v1/metrics", path: api + "/metrics", auth: "session", want: 200},
		{route: "GET /api/v1/system/diagnostics", path: api + "/system/diagnostics", auth: "session", want: 200},
		{route: "POST /api/v1/system/maintenance", path: api + "/system/maintenance", auth: "session", want: 200,
			body: map[string]any{"action": "vacuum", "tables": []string{"jobs"}, "dry_run": true}},
		{route: "POST /api/v1/system/rekey", path: api + "/system/rekey", auth: "session", want: 200,
			body: map[string]any{"dry_run": true}},
		{route: "GET /api/v1/events/stream", path: api + "/events/stream?once=1", auth: "session", want: 200},
		{route: "POST /api/v1/mcp", path: api + "/mcp", auth: "session", want: 200,
			body: map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}},
		{route: "GET /api/v1/mcp", path: api + "/mcp", auth: "session", want: 400},
		{route: "DELETE /api/v1/mcp", path: api + "/mcp", auth: "session", want: 400},

		// Previews, remediation, exec.
		{route: "POST /api/v1/jobs/:id/previews", path: api + "/jobs/" + A.job.ID.String() + "/previews",
			auth: "session", want: 404, body: map[string]any{"port": 8080}},
		{route: "GET /api/v1/jobs/:id/previews", path: api + "/jobs/" + A.job.ID.String() + "/previews",
			auth: "session", want: 404},
		{route: "DELETE /api/v1/previews/:id", path: api + "/previews/" + A.preview.ID.String(),
			auth: "session", want: 404},
		{route: "POST /api/v1/jobs/:id/remediate", path: api + "/jobs/" + A.job.ID.String() + "/remediate",
			auth: "session", want: 404, body: map[string]any{"step": 1}},
		{route: "POST /api/v1/jobs/:id/remediate-dismiss", path: api + "/jobs/" + A.job.ID.String() +
			"/remediate-dismiss", auth: "session", want: 404, body: map[string]any{"step": 1}},
		{route: "POST /api/v1/jobs/:id/exec", path: api + "/jobs/" + A.job.ID.String() + "/exec",
			auth: "session", want: 404, body: map[string]any{"command": "id"}},
		{route: "GET /api/v1/exec/:id", path: api + "/exec/" + A.exec.ID.String(), auth: "session", want: 404},
		{route: "POST /api/v1/exec/:id/stdin", path: api + "/exec/" + A.exec.ID.String() + "/stdin?eof=1",
			auth: "session", want: 404},
		{route: "POST /api/v1/exec/:id/resize", path: api + "/exec/" + A.exec.ID.String() + "/resize",
			auth: "session", want: 404, body: map[string]any{"cols": 120, "rows": 40}},
		{route: "DELETE /api/v1/exec/:id", path: api + "/exec/" + A.exec.ID.String(), auth: "session", want: 404},

		// Secrets, vars, artifacts.
		{route: "GET /api/v1/secrets", path: api + "/secrets", auth: "session", want: 200},
		{route: "GET /api/v1/secrets", path: api + "/secrets?project=" + A.project.Slug, auth: "session", want: 404},
		{route: "PUT /api/v1/secrets/:name", path: api + "/secrets/" + A.secretName + "?project=" + A.project.Slug,
			auth: "session", want: 404, body: map[string]any{"value": "x"}},
		{route: "DELETE /api/v1/secrets/:name", path: api + "/secrets/" + A.secretName + "?project=" + A.project.Slug,
			auth: "session", want: 404},
		{route: "GET /api/v1/vars", path: api + "/vars?project=" + A.project.Slug, auth: "session", want: 404},
		{route: "PUT /api/v1/vars/:name", path: api + "/vars/" + A.varName + "?project=" + A.project.Slug,
			auth: "session", want: 404, body: map[string]any{"value": "x"}},
		{route: "DELETE /api/v1/vars/:name", path: api + "/vars/" + A.varName + "?project=" + A.project.Slug,
			auth: "session", want: 404},
		{route: "GET /api/v1/artifacts", path: api + "/artifacts", auth: "session", want: 200},
		{route: "GET /api/v1/artifacts", path: api + "/artifacts?run_id=" + A.run.ID.String(), auth: "session", want: 200},
		{route: "POST /api/v1/artifacts/prune", path: api + "/artifacts/prune", auth: "session", want: 404,
			body: map[string]any{"project": A.project.Slug, "older_than_seconds": 0, "dry_run": true}},
		{route: "GET /api/v1/artifacts/:id/download", path: api + "/artifacts/" + A.artifact.ID.String() + "/download",
			auth: "session", want: 404},
		{route: "GET /api/v1/artifacts/:id/provenance", path: api + "/artifacts/" + A.artifact.ID.String() + "/provenance",
			auth: "session", want: 404},
		{route: "DELETE /api/v1/artifacts/:id", path: api + "/artifacts/" + A.artifact.ID.String(),
			auth: "session", want: 404},

		// Runner protocol: Org B's runner token against Org A's job/exec/preview.
		{route: "POST /api/v1/runners/heartbeat", path: api + "/runners/heartbeat", auth: "runner", want: 200,
			body: map[string]any{}},
		{route: "POST /api/v1/runners/update-status", path: api + "/runners/update-status", auth: "runner", want: 200,
			body: map[string]any{"state": "applied", "version": "v0.0.1"}},
		{route: "POST /api/v1/runners/claim", path: api + "/runners/claim?wait=0", auth: "runner", want: 204},
		{route: "POST /api/v1/runners/jobs/:jobID/heartbeat", path: api + "/runners/jobs/" + A.job.ID.String() + "/heartbeat",
			auth: "runner", want: 404, body: map[string]any{}},
		{route: "POST /api/v1/runners/jobs/:jobID/steps/:n/start", path: api + "/runners/jobs/" + A.job.ID.String() + "/steps/1/start",
			auth: "runner", want: 404},
		{route: "POST /api/v1/runners/jobs/:jobID/steps/:n/logs", path: api + "/runners/jobs/" + A.job.ID.String() + "/steps/1/logs",
			auth: "runner", want: 404, body: "leak"},
		{route: "POST /api/v1/runners/jobs/:jobID/steps/:n/finish", path: api + "/runners/jobs/" + A.job.ID.String() + "/steps/1/finish",
			auth: "runner", want: 404, body: map[string]any{"conclusion": "success"}},
		{route: "PUT /api/v1/runners/jobs/:jobID/steps/:n/summary", path: api + "/runners/jobs/" + A.job.ID.String() + "/steps/1/summary",
			auth: "runner", want: 404, body: "leak"},
		{route: "POST /api/v1/runners/jobs/:jobID/finish", path: api + "/runners/jobs/" + A.job.ID.String() + "/finish",
			auth: "runner", want: 404, body: map[string]any{"conclusion": "success"}},
		{route: "POST /api/v1/runners/jobs/:jobID/tests", path: api + "/runners/jobs/" + A.job.ID.String() + "/tests",
			auth: "runner", want: 404, body: map[string]any{"tests": []map[string]any{{"name": "x", "status": "pass"}}}},
		{route: "GET /api/v1/runners/jobs/:jobID/cancel-check", path: api + "/runners/jobs/" + A.job.ID.String() + "/cancel-check",
			auth: "runner", want: 404},
		{route: "GET /api/v1/runners/jobs/:jobID/previews/:previewID/tunnel", path: api + "/runners/jobs/" +
			A.job.ID.String() + "/previews/" + A.preview.ID.String() + "/tunnel", auth: "runner", want: 404},
		{route: "GET /api/v1/runners/jobs/:jobID/secrets", path: api + "/runners/jobs/" + A.job.ID.String() + "/secrets",
			auth: "runner", want: 404},
		{route: "GET /api/v1/runners/jobs/:jobID/source", path: api + "/runners/jobs/" + A.job.ID.String() + "/source",
			auth: "runner", want: 404},
		{route: "GET /api/v1/runners/jobs/:jobID/artifacts", path: api + "/runners/jobs/" + A.job.ID.String() + "/artifacts",
			auth: "runner", want: 404},
		{route: "PUT /api/v1/runners/jobs/:jobID/artifacts/:name", path: api + "/runners/jobs/" + A.job.ID.String() +
			"/artifacts/" + A.artifact.Name, auth: "runner", want: 404, body: "leak"},
		{route: "GET /api/v1/runners/jobs/:jobID/artifacts/:name", path: api + "/runners/jobs/" + A.job.ID.String() +
			"/artifacts/" + A.artifact.Name, auth: "runner", want: 404},
		{route: "GET /api/v1/runners/jobs/:jobID/cache/restore", path: api + "/runners/jobs/" + A.job.ID.String() +
			"/cache/restore?key=" + A.cache.Key, auth: "runner", want: 404},
		{route: "PUT /api/v1/runners/jobs/:jobID/cache/:key", path: api + "/runners/jobs/" + A.job.ID.String() +
			"/cache/" + A.cache.Key, auth: "runner", want: 404, body: "leak"},
		{route: "POST /api/v1/runners/jobs/:jobID/cache/:key/prepare", path: api + "/runners/jobs/" + A.job.ID.String() +
			"/cache/" + A.cache.Key + "/prepare", auth: "runner", want: 404},
		{route: "POST /api/v1/runners/jobs/:jobID/cache/:key/commit", path: api + "/runners/jobs/" + A.job.ID.String() +
			"/cache/" + A.cache.Key + "/commit", auth: "runner", want: 404, body: map[string]any{"blob_ref": "x"}},
		{route: "GET /api/v1/runners/jobs/:jobID/oidc-token", path: api + "/runners/jobs/" + A.job.ID.String() +
			"/oidc-token?audience=aud", auth: "runner", want: 404},
		{route: "POST /api/v1/runners/jobs/:jobID/attestations", path: api + "/runners/jobs/" + A.job.ID.String() +
			"/attestations", auth: "runner", want: 404, body: map[string]any{"subjects": []any{
			map[string]any{"name": "dist/app.tar.gz", "digest": map[string]string{"sha256": strings.Repeat("a", 64)}},
		}}},
		{route: "HEAD /api/v1/runners/jobs/:jobID/cas/:namespace/:digest", path: api + "/runners/jobs/" +
			A.job.ID.String() + "/cas/build/" + strings.Repeat("a", 64), auth: "runner", want: 404},
		{route: "GET /api/v1/runners/jobs/:jobID/cas/:namespace/:digest", path: api + "/runners/jobs/" +
			A.job.ID.String() + "/cas/build/" + strings.Repeat("a", 64), auth: "runner", want: 404},
		{route: "PUT /api/v1/runners/jobs/:jobID/cas/:namespace/:digest", path: api + "/runners/jobs/" +
			A.job.ID.String() + "/cas/build/" + strings.Repeat("a", 64), auth: "runner", want: 404, body: []byte("leak")},
		{route: "GET /api/v1/runners/jobs/:jobID/ghcache/_apis/artifactcache/cache", path: api + "/runners/jobs/" +
			A.job.ID.String() + "/ghcache/_apis/artifactcache/cache?keys=" + A.cache.Key, auth: "runner", want: 404},
		{route: "GET /api/v1/runners/jobs/:jobID/ghcache/_apis/artifactcache/caches", path: api + "/runners/jobs/" +
			A.job.ID.String() + "/ghcache/_apis/artifactcache/caches?key=" + A.cache.Key, auth: "runner", want: 404},
		{route: "POST /api/v1/runners/jobs/:jobID/ghcache/_apis/artifactcache/caches", path: api + "/runners/jobs/" +
			A.job.ID.String() + "/ghcache/_apis/artifactcache/caches", auth: "runner", want: 404,
			body: map[string]any{"key": A.cache.Key, "version": "", "cacheSize": 10}},
		{route: "PATCH /api/v1/runners/jobs/:jobID/ghcache/_apis/artifactcache/caches/:cacheID", path: api +
			"/runners/jobs/" + A.job.ID.String() + "/ghcache/_apis/artifactcache/caches/1", auth: "runner",
			want: 404, body: []byte("leak")},
		{route: "POST /api/v1/runners/jobs/:jobID/ghcache/_apis/artifactcache/caches/:cacheID", path: api +
			"/runners/jobs/" + A.job.ID.String() + "/ghcache/_apis/artifactcache/caches/1", auth: "runner",
			want: 404, body: map[string]any{"size": 4}},
		{route: "POST /api/v1/runners/exec/:execID/start", path: api + "/runners/exec/" + A.exec.ID.String() + "/start",
			auth: "runner", want: 404},
		{route: "POST /api/v1/runners/exec/:execID/output", path: api + "/runners/exec/" + A.exec.ID.String() + "/output",
			auth: "runner", want: 404, body: "leak"},
		{route: "GET /api/v1/runners/exec/:execID/stdin", path: api + "/runners/exec/" + A.exec.ID.String() + "/stdin",
			auth: "runner", want: 404},
		{route: "POST /api/v1/runners/exec/:execID/finish", path: api + "/runners/exec/" + A.exec.ID.String() + "/finish",
			auth: "runner", want: 404, body: map[string]any{}},
	}
	e.checkProbes(probes, e.badExtra...)

	// The exhaustive coverage gate: every route registered by Gin must appear
	// in the probe table above.
	covered := map[string]bool{}
	for _, p := range probes {
		covered[p.route] = true
	}
	for _, rt := range e.router.Routes() {
		key := rt.Method + " " + rt.Path
		if !covered[key] {
			t.Errorf("registered route not exercised by isolation suite: %s", key)
		}
	}

	// Org A must be untouched by every blocked mutation.
	assertOrgAIntact(t, e)
}

func assertOrgAIntact(t *testing.T, e *isoEnv) {
	t.Helper()
	A := e.a
	st, ctx := e.st, e.ctx
	if p, err := st.Project(ctx, A.org.ID, A.project.Slug); err != nil || p.ID != A.project.ID {
		t.Fatalf("project A missing/changed: %v", err)
	}
	if wf, err := st.WorkflowByID(ctx, A.workflow.ID); err != nil || wf.Disabled {
		t.Fatalf("workflow A changed/disabled: %+v err=%v", wf, err)
	}
	if env, err := st.Environment(ctx, A.project.ID, A.env.Name); err != nil || env.Name != A.env.Name {
		t.Fatalf("environment A missing: %v", err)
	}
	run, err := st.Run(ctx, A.run.ID)
	if err != nil || run.Status != "in_progress" || run.Conclusion != "" {
		t.Fatalf("run A mutated: %+v err=%v", run, err)
	}
	job, err := st.Job(ctx, A.job.ID)
	if err != nil || job.Status != "in_progress" {
		t.Fatalf("job A mutated: %+v err=%v", job, err)
	}
	if step, _, _, err := st.StepByID(ctx, A.step.ID); err != nil || step.LogRef == "" {
		t.Fatalf("step A mutated: %v", err)
	}
	logData, _, err := e.blobs.ReadFrom(blobs.LogKey(A.run.ID.String(), A.job.ID.String(), A.step.Number), 0, 4096)
	if err != nil || !strings.Contains(string(logData), A.marker) {
		t.Fatalf("step log A missing marker: %q err=%v", logData, err)
	}
	if held, err := st.Run(ctx, A.heldRun.ID); err != nil || held.Status != "awaiting_approval" {
		t.Fatalf("held run A mutated: %+v err=%v", held, err)
	}
	if hj, err := st.Job(ctx, A.heldJob.ID); err != nil || hj.Status != "waiting" {
		t.Fatalf("held job A mutated: %+v err=%v", hj, err)
	}
	if qj, err := st.Job(ctx, A.queuedJob.ID); err != nil || qj.Status != "queued" || qj.RunnerID != nil {
		t.Fatalf("queued job A claimed/mutated by org B runner: %+v err=%v", qj, err)
	}
	if runA, err := st.Run(ctx, A.run.ID); err != nil || runA.ID != A.run.ID {
		t.Fatalf("run A vanished: %v", err)
	}
	// Rerun attempts must not create a new run under project A.
	runsA, totalA, err := st.Runs(ctx, store.RunFilter{OrgID: A.org.ID, Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range runsA {
		if r.ProjectID == A.project.ID && r.ID != A.run.ID && r.ID != A.queuedRun.ID &&
			r.ID != A.heldRun.ID && r.ID != A.deployRun.ID {
			t.Fatalf("unexpected run created in org A: %s", r.ID)
		}
	}
	if totalA < 4 {
		t.Fatalf("org A run count shrank: %d", totalA)
	}
	dep, err := st.DeploymentInOrg(ctx, A.org.ID, A.deployment.ID)
	if err != nil || dep.Status != "queued" {
		t.Fatalf("deployment A mutated: %+v err=%v", dep, err)
	}
	if dj, err := st.Job(ctx, A.deployJob.ID); err != nil || dj.Status != "waiting_approval" {
		t.Fatalf("deployment job A mutated: %+v err=%v", dj, err)
	}
	if r, err := st.Runner(ctx, A.runner.ID); err != nil || r.Draining || r.AutoUpdate || !r.WakeOnDemand || r.Icon != "" || r.Status == "offline" {
		t.Fatalf("runner A mutated: %+v err=%v", r, err)
	}
	if _, err := st.RunnerByToken(ctx, auth.HashToken(A.runnerToken)); err != nil {
		t.Fatalf("runner token A missing: %v", err)
	}
	if ex, err := st.Exec(ctx, A.exec.ID); err != nil || ex.State != "pending" {
		t.Fatalf("exec A mutated: %+v err=%v", ex, err)
	}
	if pv, err := st.Preview(ctx, A.preview.ID); err != nil || pv.RevokedAt != nil || pv.State == "revoked" {
		t.Fatalf("preview A mutated: %+v err=%v", pv, err)
	}
	if inv, err := st.Invite(ctx, A.invite.ID); err != nil || inv.RevokedAt != nil {
		t.Fatalf("invite A mutated: %+v err=%v", inv, err)
	}
	if art, err := st.Artifact(ctx, A.org.ID, A.artifact.ID); err != nil || art.ID != A.artifact.ID {
		t.Fatalf("artifact A mutated: %v", err)
	}
	entries, err := st.CacheEntries(ctx, A.org.ID, 200)
	if err != nil {
		t.Fatal(err)
	}
	foundCache := false
	for _, c := range entries {
		if c.ID == A.cache.ID {
			foundCache = true
		}
	}
	if !foundCache {
		t.Fatal("cache A deleted")
	}
	secRows, err := st.AllSecrets(ctx, A.org.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundSecret := false
	for _, s := range secRows {
		if s.Name == A.secretName {
			foundSecret = true
		}
	}
	if !foundSecret {
		t.Fatal("secret A deleted")
	}
	vars, err := st.VarsForProject(ctx, A.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundVar := false
	for _, v := range vars {
		if v.Name == A.varName && v.Value == "value-"+A.marker {
			foundVar = true
		}
	}
	if !foundVar {
		t.Fatal("var A mutated/deleted")
	}
	if rels, err := st.Releases(ctx, A.org.ID, &A.project.ID, 10); err != nil || len(rels) == 0 || rels[0].Tag != "v-"+A.marker {
		t.Fatalf("release A mutated: %v %v", rels, err)
	}
	if del, err := st.WebhookDelivery(ctx, A.org.ID, A.delivery.ID); err != nil || del.ID != A.delivery.ID {
		t.Fatalf("webhook delivery A mutated: %v", err)
	}
	tests, err := st.TestsForRun(ctx, A.org.ID, A.run.ID)
	if err != nil || len(tests) == 0 || tests[0].TestName != "test-"+A.marker {
		t.Fatalf("test results A mutated: %v %v", tests, err)
	}
	apps, err := st.GitHubApps(ctx, A.org.ID)
	if err != nil || len(apps) == 0 || apps[0].ID != A.ghApp.ID {
		t.Fatalf("github app A mutated: %v %v", apps, err)
	}
	if members, err := st.Members(ctx, A.org.ID); err != nil || len(members) == 0 {
		t.Fatalf("members A mutated: %v", err)
	} else {
		foundOwner := false
		for _, m := range members {
			if m.ID == A.user.ID && m.Role == "owner" {
				foundOwner = true
			}
		}
		if !foundOwner {
			t.Fatal("org A owner membership changed")
		}
	}
	if tokens, err := st.ListAPITokens(ctx, A.user.ID); err != nil || len(tokens) == 0 || tokens[0].ID != A.apiTokenID {
		t.Fatalf("api token A revoked: %v %v", tokens, err)
	}
	if raw, err := st.OrgSettings(ctx, A.org.ID); err != nil || !strings.Contains(string(raw), A.marker) {
		t.Fatalf("org settings A changed: %s err=%v", raw, err)
	}
	if raw, err := st.ProjectSettings(ctx, A.project.ID); err != nil || !strings.Contains(string(raw), A.marker) {
		t.Fatalf("project settings A changed: %s err=%v", raw, err)
	}
	audit, err := st.ListAuditEvents(ctx, A.org.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	foundAudit := false
	for _, ev := range audit {
		if ev.Target == A.marker {
			foundAudit = true
		}
	}
	if !foundAudit {
		t.Fatal("audit event A vanished")
	}
}

func (e *isoEnv) mcp(token, method string, params any) (string, string, bool) {
	e.t.Helper()
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": method, "params": params,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/mcp", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	raw := w.Body.String()
	var resp struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			Contents []struct {
				Text string `json:"text"`
			} `json:"contents"`
		} `json:"result"`
		Error any `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	text := ""
	for _, c := range resp.Result.Content {
		text += c.Text
	}
	for _, c := range resp.Result.Contents {
		text += c.Text
	}
	if text == "" && resp.Error != nil {
		text = fmt.Sprint(resp.Error)
	}
	return raw, text, resp.Result.IsError
}

func TestTenantIsolationExhaustiveMCP(t *testing.T) {
	e := newIsolationEnv(t)
	A := e.a
	toolsCalled := map[string]bool{}
	type toolProbe struct {
		name      string
		args      map[string]any
		wantError bool
	}
	probes := []toolProbe{
		{"kern_list_projects", map[string]any{}, false},
		{"kern_list_runs", map[string]any{"project": A.project.Slug}, true},
		{"kern_list_runs", map[string]any{"limit": 100}, false},
		{"kern_get_run", map[string]any{"run_id": A.run.ID.String()}, true},
		{"kern_step_log", map[string]any{"job_id": A.job.ID.String(), "step": 1}, true},
		{"kern_list_runners", map[string]any{}, false},
		{"kern_set_runner_drain", map[string]any{"runner": A.runner.ID.String(), "draining": true}, true},
		{"kern_get_project", map[string]any{"project": A.project.Slug}, true},
		{"kern_exec_command", map[string]any{"project": A.project.Slug, "command": "id", "bundle_ref": "x"}, true},
		{"kern_trigger_run", map[string]any{"project": A.project.Slug}, true},
		{"kern_rerun_run", map[string]any{"run_id": A.run.ID.String()}, true},
		{"kern_list_secrets", map[string]any{"project": A.project.Slug}, true},
		{"kern_list_secrets", map[string]any{}, false},
		{"kern_approve_run", map[string]any{"run_id": A.heldRun.ID.String()}, true},
		{"kern_cancel_run", map[string]any{"run_id": A.run.ID.String()}, true},
		{"kern_diagnose_run", map[string]any{"run_id": A.run.ID.String()}, true},
		{"kern_search_logs", map[string]any{"q": A.marker, "run": A.run.ID.String()}, false},
		{"kern_wait_run", map[string]any{"run_id": A.run.ID.String(), "timeout": 1}, true},
		{"kern_list_artifacts", map[string]any{"run_id": A.run.ID.String()}, false},
		{"kern_create_preview", map[string]any{"job_id": A.job.ID.String(), "port": 8080}, true},
		{"kern_list_previews", map[string]any{"job_id": A.job.ID.String()}, true},
		{"kern_revoke_preview", map[string]any{"preview_id": A.preview.ID.String()}, true},
		{"kern_sync_project", map[string]any{"project": A.project.Slug}, true},
		{"kern_remediate_job", map[string]any{"job_id": A.job.ID.String(), "step": 1}, true},
		{"kern_approve_deployment", map[string]any{"job_id": A.deployJob.ID.String()}, true},
		{"kern_doctor", map[string]any{"project": A.project.Slug}, true},
		{"kern_predict_run", map[string]any{"project": A.project.Slug}, true},
		{"kern_optimize_project", map[string]any{"project": A.project.Slug}, true},
		{"kern_list_flakes", map[string]any{"project": A.project.Slug}, true},
		{"kern_exec_job", map[string]any{"job_id": A.job.ID.String(), "command": "id"}, true},
		{"kern_exec_repro", map[string]any{"project": A.project.Slug, "patch_diff": "--- a/x\n+++ b/x\n@@ -1 +1 @@\n-a\n+b\n", "command": "true"}, true},
		{"kern_mint_agent_token", map[string]any{"name": "iso-agent-token"}, false},
		{"whoami", map[string]any{}, false},
		{"manage_settings", map[string]any{"action": "get"}, false},
		{"manage_invites", map[string]any{"action": "list", "project": A.project.Slug}, true},
		{"list_webhooks", map[string]any{"view": "webhook_deliveries"}, false},
		{"get_usage", map[string]any{}, false},
		{"list_audit", map[string]any{"action": "list"}, false},
		{"manage_org", map[string]any{"action": "list_orgs"}, false},
		{"manage_system", map[string]any{"action": "diagnostics"}, false},
		{"manage_system", map[string]any{"action": "queue_summary"}, false},
	}
	for _, p := range probes {
		toolsCalled[p.name] = true
		if canonical, _, _, _, nerr := mcpNormalizeCall(p.name, nil); nerr == nil {
			toolsCalled[canonical] = true
		}
		raw, text, isErr := e.mcp(e.b.apiToken, "tools/call",
			map[string]any{"name": p.name, "arguments": p.args})
		if strings.Contains(raw, A.marker) {
			t.Errorf("MCP %s leaked org A marker: %s", p.name, raw)
		}
		if p.wantError && !isErr {
			t.Errorf("MCP %s targeting org A did not error: text=%s raw=%s", p.name, text, raw)
		}
		if !p.wantError && isErr {
			t.Errorf("MCP %s unexpectedly errored: text=%s", p.name, text)
		}
	}
	// Every advertised tool (currently 28) must be covered.
	for _, tool := range mcpTools() {
		if !toolsCalled[tool.Name] {
			t.Errorf("MCP tool not exercised by isolation suite: %s", tool.Name)
		}
	}
	// Resources: foreign run diagnose/step-log/project reads must fail cleanly.
	resources := []struct {
		uri       string
		wantError bool
	}{
		{"kern://fleet/status", false},
		{"kern://projects/" + A.project.Slug + "/workflows", true},
		{"kern://runs/" + A.run.ID.String() + "/diagnose", true},
		{"kern://runs/" + A.run.ID.String() + "/jobs/" + A.job.ID.String() + "/steps/1/log", true},
	}
	for _, r := range resources {
		raw, text, isErr := e.mcp(e.b.apiToken, "resources/read", map[string]any{"uri": r.uri})
		if strings.Contains(raw, A.marker) {
			t.Errorf("MCP resource %s leaked marker: %s", r.uri, raw)
		}
		hasStreamError := strings.Contains(raw, `"error"`) && !strings.Contains(raw, `"contents"`)
		if r.wantError && !isErr && !hasStreamError {
			t.Errorf("MCP resource %s should fail: text=%s", r.uri, text)
		}
	}
	// The tools and resources probes used read-only targets only; B's runner,
	// deployment, preview and run must not have been mutated.
	assertOrgAIntact(t, e)
}
