package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/config"
	"github.com/dvorinka/kern/internal/store"
)

func TestLogBusFanOutAndUnsubscribe(t *testing.T) {
	b := newLogBus()
	a, unlockA := b.subscribe("org-1")
	c, unlockC := b.subscribe("org-1")
	other, unlockOther := b.subscribe("org-2")
	defer unlockOther()

	b.publish("org-1")
	for i, ch := range []<-chan struct{}{a, c} {
		select {
		case <-ch:
		case <-time.After(time.Second):
			t.Fatalf("subscriber %d was not woken", i)
		}
	}
	select {
	case <-other:
		t.Fatal("other key must not be woken")
	default:
	}

	unlockA()
	b.publish("org-1")
	select {
	case <-c:
	case <-time.After(time.Second):
		t.Fatal("remaining subscriber was not woken after peer unsubscribe")
	}
	select {
	case <-a:
		t.Fatal("unsubscribed channel received a wake")
	default:
	}
	unlockC()
	b.mu.Lock()
	n := len(b.subs["org-1"])
	_, hasKey := b.subs["org-1"]
	b.mu.Unlock()
	if n != 0 || hasKey {
		t.Fatalf("empty key left behind: n=%d hasKey=%v", n, hasKey)
	}
}

func TestRunJobListenerReconnectsAndCancels(t *testing.T) {
	s := &Server{Log: zap.NewNop(), jobWakeBus: newLogBus()}
	wake, unlock := s.jobWakeBus.subscribe("org-reconnect")
	defer unlock()

	var attempts atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.runJobListener(ctx, 5*time.Millisecond, func(ctx context.Context) error {
			switch attempts.Add(1) {
			case 1:
				return errors.New("listener dropped")
			case 2:
				s.jobWakeBus.publish("org-reconnect")
				return errors.New("listener dropped again")
			default:
				<-ctx.Done()
				return ctx.Err()
			}
		})
	}()

	select {
	case <-wake:
	case <-time.After(time.Second):
		t.Fatal("publish after reconnect was not delivered")
	}
	deadline := time.Now().Add(time.Second)
	for attempts.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if attempts.Load() < 3 {
		t.Fatalf("listener did not reconnect after failures: attempts=%d", attempts.Load())
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("listener loop did not stop on context cancel")
	}
}

func openClaimTestStore(t *testing.T) (*store.Store, context.Context, string) {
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

func waitJobListenerReady(t *testing.T, ctx context.Context, s *Server) {
	t.Helper()
	probe, unlock := s.jobWakeBus.subscribe("__listener_probe__")
	defer unlock()
	for range 100 {
		if _, err := s.Store.Pool().Exec(ctx, `SELECT pg_notify($1, $2)`, jobsReadyChannel, "__listener_probe__"); err != nil {
			t.Fatalf("probe notify: %v", err)
		}
		select {
		case <-probe:
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
	t.Fatal("job wake listener did not start")
}

func wakeFixture(t *testing.T, ctx context.Context, st *store.Store, label string) (store.Runner, store.Run) {
	t.Helper()
	owner, err := st.Bootstrap(ctx, "it-org", "IT Org", "it@kern.local", "IT", "x")
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	suffix := uuid.NewString()[:8]
	p, err := st.CreateProject(ctx, owner.OrgID, "wake-"+suffix, "Wake", "", "", "", "main")
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	wf, err := st.UpsertWorkflow(ctx, p.ID, ".github/workflows/wake.yml", "Wake")
	if err != nil {
		t.Fatalf("workflow: %v", err)
	}
	v, err := st.PutWorkflowVersion(ctx, wf.ID, "deadbeef", "name: Wake", nil, true, nil, nil, true)
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	run, err := st.CreateRun(ctx, store.CreateRunParams{
		ProjectID: p.ID, WorkflowID: wf.ID, WorkflowVersionID: v.ID,
		Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted", SHA: "deadbeef",
	}, []store.JobSeed{{
		Key: "wake", JobKey: "wake", Name: "wake", Needs: []string{},
		RunsOn: []string{label}, Image: "ubuntu:24.04", TimeoutSeconds: 3600,
	}})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if _, err := st.PromoteQueuedRuns(ctx); err != nil {
		t.Fatalf("promote run: %v", err)
	}
	r, err := st.RegisterRunner(ctx, store.RegisterRunnerParams{
		OrgID: owner.OrgID, Name: "wake-runner-" + suffix, Hostname: "wake-runner",
		OS: "linux", Arch: "amd64", Labels: []string{label}, TokenHash: "h-" + suffix,
	})
	if err != nil {
		t.Fatalf("runner: %v", err)
	}
	return r, run
}

func TestClaimJobWakesOnEnqueue(t *testing.T) {
	st, ctx, _ := openClaimTestStore(t)
	gin.SetMode(gin.TestMode)
	label := "wake-" + uuid.NewString()[:8]
	runner, run := wakeFixture(t, ctx, st, label)
	jobs, err := st.JobsForRun(ctx, run.ID)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs: %v n=%d", err, len(jobs))
	}

	s := &Server{
		Cfg: &config.Config{
			JobLease:      time.Minute,
			SessionSecret: "test-session-secret-0123456789abcdef",
		},
		Store:      st,
		Log:        zap.NewNop(),
		metrics:    newKernMetrics(),
		jobWakeBus: newLogBus(),
	}
	lctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go s.runJobListener(lctx, 20*time.Millisecond, s.listenJobsReadyOnce)
	waitJobListenerReady(t, ctx, s)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/runners/claim?wait=25", nil).WithContext(ctx)
	c.Set(ctxRunner, runner)

	done := make(chan struct{})
	go func() {
		defer close(done)
		s.claimJob(c)
	}()

	subscribed := time.Now().Add(time.Second)
	for {
		s.jobWakeBus.mu.Lock()
		n := len(s.jobWakeBus.subs[runner.OrgID.String()])
		s.jobWakeBus.mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(subscribed) {
			t.Fatal("claimJob did not subscribe to org wake channel")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Give the initial empty ClaimJob a moment to park before enqueueing.
	time.Sleep(50 * time.Millisecond)

	enqueued := time.Now()
	if err := st.SetJobQueued(ctx, jobs[0].ID); err != nil {
		t.Fatalf("set job queued: %v", err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("claimJob did not wake after enqueue")
	}
	// Still far below the 15s fallback, but leaves room for -race scheduling
	// and Postgres work under parallel package test load.
	if elapsed := time.Since(enqueued); elapsed >= 2*time.Second {
		t.Fatalf("claimJob woke in %v; want < 2s", elapsed)
	}
	if w.Code != http.StatusOK {
		t.Fatalf("claim status = %d body=%s", w.Code, w.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode claim response: %v", err)
	}
	job, _ := out["job"].(map[string]any)
	if job == nil || job["id"] != jobs[0].ID.String() {
		t.Fatalf("claimed wrong job: %s", w.Body.String())
	}
}

func TestClaimJobIdleWaitQueries(t *testing.T) {
	st, ctx, _ := openClaimTestStore(t)
	gin.SetMode(gin.TestMode)
	if _, err := st.Pool().Exec(ctx, `
		DELETE FROM steps;
		DELETE FROM job_leases;
		DELETE FROM deployments;
		DELETE FROM jobs;`); err != nil {
		t.Fatalf("clean jobs: %v", err)
	}
	owner, err := st.FirstOrg(ctx)
	if err != nil {
		t.Fatalf("org: %v", err)
	}
	runner, err := st.RegisterRunner(ctx, store.RegisterRunnerParams{
		OrgID: owner.ID, Name: "idle-runner-" + uuid.NewString()[:8], Hostname: "idle",
		OS: "linux", Arch: "amd64", Labels: []string{"idle-only-" + uuid.NewString()[:8]},
		TokenHash: "h-idle-" + uuid.NewString()[:8],
	})
	if err != nil {
		t.Fatalf("runner: %v", err)
	}
	s := &Server{
		Cfg: &config.Config{
			JobLease:      time.Minute,
			SessionSecret: "test-session-secret-0123456789abcdef",
		},
		Store:      st,
		Log:        zap.NewNop(),
		metrics:    newKernMetrics(),
		jobWakeBus: newLogBus(),
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/runners/claim?wait=25", nil).WithContext(ctx)
	c.Set(ctxRunner, runner)

	start := time.Now()
	s.claimJob(c)
	elapsed := time.Since(start)
	if elapsed < 24*time.Second {
		t.Fatalf("idle claim returned early after %v", elapsed)
	}
	if c.Writer.Status() != http.StatusNoContent {
		t.Fatalf("idle claim status = %d body=%s", c.Writer.Status(), w.Body.String())
	}
	mfs, err := s.metrics.registry.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	var queries uint64
	for _, mf := range mfs {
		if mf.GetName() == "kern_claim_query_seconds" && len(mf.GetMetric()) > 0 {
			queries = mf.GetMetric()[0].GetHistogram().GetSampleCount()
		}
	}
	if queries < 2 || queries > 3 {
		t.Fatalf("idle claim during 25s wait ran %d ClaimJob queries; want 2-3", queries)
	}
}
