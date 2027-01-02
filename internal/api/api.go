// Package api is the KERN control-plane HTTP surface.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/getsentry/sentry-go/gin"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/blobs"
	"github.com/dvorinka/kern/internal/config"
	"github.com/dvorinka/kern/internal/geoip"
	"github.com/dvorinka/kern/internal/github"
	"github.com/dvorinka/kern/internal/oidc"
	"github.com/dvorinka/kern/internal/orchestrator"
	"github.com/dvorinka/kern/internal/secrets"
	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/telemetry"
	"github.com/dvorinka/kern/internal/version"
	"github.com/dvorinka/kern/internal/workflows"
)

const webhookWorkerCount = 16

type Server struct {
	Cfg     *config.Config
	Store   *store.Store
	Orch    *orchestrator.Orchestrator
	Blobs   blobs.Store
	Cipher  *secrets.Cipher
	Log     *zap.Logger
	Started time.Time
	Engine  *gin.Engine
	GH      *github.Resolver
	Geo     *geoip.Resolver
	// OIDCIssuer signs job id-token JWTs; nil when KERN_OIDC_ISSUER_KEY_FILE
	// is unset or invalid, in which case the feature is off.
	OIDCIssuer *oidc.Issuer
	// OIDCSSO is the generic OIDC SSO client; nil when KERN_OIDC_ISSUER is
	// empty (SSO off, local password login unaffected).
	OIDCSSO *oidc.Client
	limiter      *loginLimiter
	emailLimiter *loginLimiter
	// inviteFlow overrides the GitHub device flow in tests.
	inviteFlow *github.DeviceFlow

	ghAppsMu  sync.Mutex
	ghApps    map[uuid.UUID]*github.App // github_apps.id -> lazily built app
	ghRepoApp map[string]uuid.UUID      // org|repo -> github_apps.id (probe cache)
	// ghAppStates holds single-use nonces for the manifest callback so a
	// forged GET cannot bind an attacker's app to a victim's org (#368).
	ghAppStates map[uuid.UUID]ghAppState // user id -> pending manifest state
	geoSelfMu   sync.Mutex               // serializes the control-plane self-lookup
	metrics     *kernMetrics
	agentHubMu  sync.Mutex
	agentEvents *eventHub
	// maskers caches each running job's log masker — building one costs 4-6
	// queries plus AES-GCM per secret, and log chunks arrive every second
	// (#374). Entries expire in 60s and are evicted on job finish.
	maskers sync.Map // jobID (uuid) -> maskerCacheEntry
	// logMasks holds a chunked masking stream per "jobID/stepN" so a secret
	// split across log POSTs cannot leak; claimMasks holds the clone,
	// GitHub and cache tokens minted at claim so they mask like secrets.
	logMasks    sync.Map
	claimMasks  sync.Map
	claimMaskMu sync.Mutex

	// webhookQueues shards background delivery workers by repository so
	// deliveries for one repo stay FIFO while distinct repos run concurrently.
	// Persisted rows are processed off-request (#374); the sweeper reclaims
	// anything dropped.
	webhookQueues    [webhookWorkerCount]chan webhookTask
	webhookShardMu   [webhookWorkerCount]sync.Mutex
	webhookSweepWake chan struct{}

	// stepLogBus fans kern_step_log notifications out to SSE followers (#374).
	stepLogBus *logBus

	// jobWakeBus fans kern_jobs_ready notifications out to parked claim
	// long-polls keyed by org ID.
	jobWakeBus *logBus

	// mcpSessions holds live streamable-HTTP sessions minted at initialize:
	// session id -> *mcpSession. In-process by design — a restart ends
	// sessions, which clients handle by re-initializing (#377).
	mcpSessions sync.Map

	// cliAuth holds short-lived browser-backed CLI authorization requests.
	cliAuth *cliAuthStore

	// previews pools reverse-tunnel byte connections by preview id. In-process,
	// like MCP sessions: a control-plane restart drops them and runners reconnect.
	previews *previewHub

	// jobCheckSem bounds background per-job check-run updates; jobCheckLocks
	// serializes updates for a single job so an older step update never
	// overwrites a terminal completed check.
	jobCheckSem     chan struct{}
	jobCheckLocksMu sync.Mutex
	jobCheckLocks   map[uuid.UUID]*jobCheckLock

	// ghSkipSHA remembers repos/SHAs that returned 422 (missing commit or
	// GitHub's 1000-status cap) so repeat ticks/steps stop spamming warnings.
	ghSkipMu  sync.Mutex
	ghSkipSHA map[string]time.Time

	// ghFailMu throttles repeated GitHub failure warnings to once per minute
	// per repo+error so an outage does not log once per job or tick.
	ghFailMu  sync.Mutex
	ghFailLog map[string]time.Time

	// orgSettingsCache keeps org settings for a short TTL so 10s runner
	// heartbeats do not reread the same row each time; settings writes
	// invalidate the org's entry.
	orgSettingsMu    sync.Mutex
	orgSettingsCache map[uuid.UUID]orgSettingsCacheEntry

	// quarantineAudit throttles the runner.quarantined_excluded audit event
	// to once per runner per hour while a version policy excludes its claims.
	quarantineAuditMu sync.Mutex
	quarantineAudit   map[uuid.UUID]time.Time

	// deployHealthSem bounds post-deploy HTTP health checks outside scheduler
	// ticks and job-finish requests. deployHealthOnce initializes it for test
	// servers built as struct literals as well as New.
	deployHealthSem  chan struct{}
	deployHealthOnce sync.Once
}

type orgSettingsCacheEntry struct {
	raw     json.RawMessage
	expires time.Time
}

var orgSettingsCacheTTL = 15 * time.Second

// blobStore binds a request context to context-aware blob drivers so S3
// network operations honor caller cancellation and deadlines.
func (s *Server) blobStore(ctx context.Context) blobs.Store {
	return blobs.WithContext(ctx, s.Blobs)
}

func (s *Server) cachedOrgSettings(ctx context.Context, orgID uuid.UUID) (json.RawMessage, error) {
	now := time.Now()
	s.orgSettingsMu.Lock()
	if entry, ok := s.orgSettingsCache[orgID]; ok && now.Before(entry.expires) {
		raw := entry.raw
		s.orgSettingsMu.Unlock()
		return raw, nil
	}
	s.orgSettingsMu.Unlock()
	raw, err := s.Store.OrgSettings(ctx, orgID)
	if err != nil {
		return nil, err
	}
	rawCopy := append(json.RawMessage(nil), raw...)
	s.orgSettingsMu.Lock()
	if s.orgSettingsCache == nil {
		s.orgSettingsCache = map[uuid.UUID]orgSettingsCacheEntry{}
	}
	if len(s.orgSettingsCache) >= 256 {
		for id, entry := range s.orgSettingsCache {
			if now.After(entry.expires) {
				delete(s.orgSettingsCache, id)
			}
		}
		if len(s.orgSettingsCache) >= 256 {
			for id := range s.orgSettingsCache {
				delete(s.orgSettingsCache, id)
				break
			}
		}
	}
	s.orgSettingsCache[orgID] = orgSettingsCacheEntry{raw: rawCopy, expires: now.Add(orgSettingsCacheTTL)}
	s.orgSettingsMu.Unlock()
	return rawCopy, nil
}

func (s *Server) invalidateOrgSettings(orgID uuid.UUID) {
	s.orgSettingsMu.Lock()
	delete(s.orgSettingsCache, orgID)
	s.orgSettingsMu.Unlock()
}

const (
	githubCallTimeout  = 15 * time.Second
	githubFailCooldown = time.Minute
	githubFailMaxKeys  = 512
)

// githubRetryDelays bounds transient failure retries (3 attempts total,
// 250ms then 1s backoff). A var so tests can shorten the delays.
var githubRetryDelays = []time.Duration{250 * time.Millisecond, time.Second}

// githubCall runs one GitHub API call under a per-call 15s context and
// retries transient network/5xx/429 failures with bounded backoff.
func (s *Server) githubCall(ctx context.Context, fn func(context.Context) error) error {
	var err error
	for attempt := 0; attempt <= len(githubRetryDelays); attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(githubRetryDelays[attempt-1])
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
		callCtx, cancel := context.WithTimeout(ctx, githubCallTimeout)
		err = fn(callCtx)
		cancel()
		if err == nil || !transientGitHubError(err) {
			return err
		}
	}
	return err
}

func transientGitHubError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	var ne net.Error
	if errors.As(err, &ne) && (ne.Timeout() || ne.Temporary()) {
		return true
	}
	if code := githubErrorStatus(err); code == http.StatusTooManyRequests || code >= 500 {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, sig := range []string{
		"connection reset", "connection refused", "broken pipe",
		"no such host", "i/o timeout", "server misbehaving",
		"unexpected eof", "connection closed",
	} {
		if strings.Contains(msg, sig) {
			return true
		}
	}
	return false
}

func githubErrorStatus(err error) int {
	msg := err.Error()
	if !strings.HasPrefix(msg, "github ") {
		return 0
	}
	i := strings.Index(msg, ": ")
	if i < 0 {
		return 0
	}
	code := msg[i+2:]
	if j := strings.IndexByte(code, ' '); j >= 0 {
		code = code[:j]
	}
	n, _ := strconv.Atoi(code)
	return n
}

// noteGHFailure reports whether a warning should be logged for this repo and
// error. Repeats within the cooldown window are suppressed.
func (s *Server) noteGHFailure(kind, repo string, err error) bool {
	if err == nil {
		return false
	}
	now := time.Now()
	key := kind + "|" + repo + "|" + err.Error()
	s.ghFailMu.Lock()
	defer s.ghFailMu.Unlock()
	if s.ghFailLog == nil {
		s.ghFailLog = map[string]time.Time{}
	}
	if until, ok := s.ghFailLog[key]; ok && now.Before(until) {
		return false
	}
	if len(s.ghFailLog) >= githubFailMaxKeys {
		for k, until := range s.ghFailLog {
			if now.After(until) {
				delete(s.ghFailLog, k)
			}
		}
		if len(s.ghFailLog) >= githubFailMaxKeys {
			for k := range s.ghFailLog {
				delete(s.ghFailLog, k)
				break
			}
		}
	}
	s.ghFailLog[key] = now.Add(githubFailCooldown)
	return true
}

type jobCheckLock struct {
	mu   sync.Mutex
	refs int
}

const ghSkipTTL = 15 * time.Minute
const ghSkipMax = 512

func (s *Server) lockJobCheck(jobID uuid.UUID) func() {
	s.jobCheckLocksMu.Lock()
	if s.jobCheckLocks == nil {
		s.jobCheckLocks = make(map[uuid.UUID]*jobCheckLock)
	}
	entry := s.jobCheckLocks[jobID]
	if entry == nil {
		entry = &jobCheckLock{}
		s.jobCheckLocks[jobID] = entry
	}
	entry.refs++
	s.jobCheckLocksMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		s.jobCheckLocksMu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(s.jobCheckLocks, jobID)
		}
		s.jobCheckLocksMu.Unlock()
	}
}

func (s *Server) isGHSkipped(kind, repo, sha string) bool {
	key := kind + ":" + repo + ":" + sha
	now := time.Now()
	s.ghSkipMu.Lock()
	defer s.ghSkipMu.Unlock()
	exp, ok := s.ghSkipSHA[key]
	if !ok {
		return false
	}
	if now.After(exp) {
		delete(s.ghSkipSHA, key)
		return false
	}
	return true
}

func (s *Server) noteGHError(kind, repo, sha string, err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	if !strings.Contains(msg, "422") {
		return false
	}
	if !strings.Contains(msg, "No commit found for SHA") && !strings.Contains(msg, "maximum number of statuses") {
		return false
	}
	key := kind + ":" + repo + ":" + sha
	now := time.Now()
	s.ghSkipMu.Lock()
	if s.ghSkipSHA == nil {
		s.ghSkipSHA = make(map[string]time.Time)
	}
	if len(s.ghSkipSHA) >= ghSkipMax {
		for k, exp := range s.ghSkipSHA {
			if now.After(exp) {
				delete(s.ghSkipSHA, k)
			}
		}
		if len(s.ghSkipSHA) >= ghSkipMax {
			var oldestKey string
			var oldestExp time.Time
			for k, exp := range s.ghSkipSHA {
				if oldestKey == "" || exp.Before(oldestExp) {
					oldestKey, oldestExp = k, exp
				}
			}
			if oldestKey != "" {
				delete(s.ghSkipSHA, oldestKey)
			}
		}
	}
	s.ghSkipSHA[key] = now.Add(ghSkipTTL)
	s.ghSkipMu.Unlock()
	return true
}

func shouldSkipGitHubRun(run store.Run, src map[string]any) bool {
	if run.Event == "exec" {
		return true
	}
	if b, ok := src["bundle_ref"].(string); ok && b != "" {
		return true
	}
	return false
}

func (s *Server) scheduleJobCheck(run store.Run, job store.Job, state string) {
	if s.jobCheckSem == nil {
		return
	}
	select {
	case s.jobCheckSem <- struct{}{}:
		go func() {
			defer func() { <-s.jobCheckSem }()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			s.postJobCheck(ctx, run, job, state)
		}()
	default:
		if s.Log != nil {
			s.Log.Debug("dropping intermediate job check update; worker pool full",
				zap.String("job", job.ID.String()), zap.String("state", state))
		}
	}
}

// ghAppState is a pending GitHub App manifest conversion: the nonce the
// callback must echo plus its expiry.
type ghAppState struct {
	nonce  string
	expiry time.Time
}

type webhookTask struct {
	delivery, event string
	body            []byte
	matchedOrg      *uuid.UUID
}

type maskerCacheEntry struct {
	m   *secrets.Masker
	exp time.Time
}

func New(cfg *config.Config, st *store.Store, orch *orchestrator.Orchestrator, blobStore blobs.Store,
	cipher *secrets.Cipher, log *zap.Logger) *Server {
	// App credentials, when present and parseable, outrank the PAT: statuses
	// and repo reads then run as the GitHub App installation.
	var app *github.App
	if cfg.GitHub.AppID != "" && cfg.GitHub.PrivateKeyPEM != "" {
		a, err := github.NewApp(cfg.GitHub.AppID, cfg.GitHub.PrivateKeyPEM, cfg.GitHub.APIBaseURL)
		if err != nil {
			log.Error("github app credentials invalid; falling back to token auth", zap.Error(err))
		} else {
			app = a
		}
	}
	s := &Server{
		Cfg: cfg, Store: st, Orch: orch, Blobs: blobStore, Cipher: cipher,
		Log: log, Started: time.Now(), limiter: newLoginLimiterWithStore(st, 8, time.Minute),
		emailLimiter: newLoginLimiterWithStore(st, 24, 5*time.Minute),
		GH:     &github.Resolver{App: app, PAT: github.New(cfg.GitHub.APIBaseURL, cfg.GitHub.StatusToken)},
		Geo:    geoip.New(cfg.GeoIPURL),
		ghApps: make(map[uuid.UUID]*github.App), ghRepoApp: make(map[string]uuid.UUID),
		ghAppStates:     make(map[uuid.UUID]ghAppState),
		metrics:         newKernMetrics(),
		stepLogBus:      newLogBus(),
		jobWakeBus:      newLogBus(),
		cliAuth:         newCLIAuthStore(),
		previews:        newPreviewHub(),
		jobCheckSem:     make(chan struct{}, 8),
		jobCheckLocks:   make(map[uuid.UUID]*jobCheckLock),
		ghSkipSHA:       make(map[string]time.Time),
		deployHealthSem: make(chan struct{}, 4),
	}
	s.wireCommitStatus()
	s.wireDeployments()
	if s.Orch != nil {
		s.Orch.JobsReady = func(orgID uuid.UUID) {
			s.jobWakeBus.publish(orgID.String())
		}
	}
	for i := range webhookWorkerCount {
		s.webhookQueues[i] = make(chan webhookTask, 256)
	}
	s.webhookSweepWake = make(chan struct{}, 1)
	s.Engine = s.buildRouter()
	s.sweepGHCacheUploads()
	for i := range webhookWorkerCount {
		go s.webhookWorker(i)
	}
	go s.sweepStaleWebhooks()
	go s.listenStepLog()
	go s.listenJobsReady()

	go s.startMetricsCollector()
	go func() {
		// Running only at startup leaked handles and /tmp dirs for every
		// abandoned upload in long-lived processes (#369).
		for range time.Tick(10 * time.Minute) {
			s.sweepGHCacheUploads()
		}
	}()
	return s
}

// wireCommitStatus reports each run's state back to GitHub as a commit status
// and a check run, posted as the App installation when configured, else the
// PAT. A check-run failure is logged and does not undo the status. Runs
// without a repo binding no-op before any client work.
func (s *Server) wireCommitStatus() {
	s.Orch.PostStatus = func(ctx context.Context, run store.Run, state string) {
		if state != "pending" {
			s.notifyRunCompleted(ctx, run)
			if run.Conclusion == "failure" || state == "failure" {
				s.dispatchActionableFailure(ctx, run, state)
			}
		}
		var src map[string]any
		_ = json.Unmarshal(run.Source, &src)
		repo, _ := src["repo_full_name"].(string)
		if repo == "" || run.SHA == "" || shouldSkipGitHubRun(run, src) {
			return
		}
		cl, err := s.githubClientForOrg(ctx, run.OrgID, repo)
		if err != nil {
			if s.noteGHFailure("github-client", repo, err) {
				s.Log.Warn("github client", zap.String("repo", repo), zap.Error(err))
			}
			return
		}
		jobs, jerr := s.Store.JobsForRun(ctx, run.ID)
		if jerr != nil {
			s.Log.Warn("jobs for github status", zap.Error(jerr))
			jobs = nil
		}
		target := s.runPageURL(ctx, run)
		// Commit statuses accept only error|failure|pending|success -
		// "cancelled" is a check-run conclusion, not a status state, and
		// GitHub 422s the post. Scheduled workflows use check runs only so
		// repeated cron runs on the same SHA never hit GitHub's 1000-status cap.
		if run.Event != "schedule" && !s.isGHSkipped("status", repo, run.SHA) {
			ghState := state
			if ghState == "cancelled" {
				ghState = "error"
			}
			desc := statusDescription(run, state, jobs)
			err := s.githubCall(ctx, func(callCtx context.Context) error {
				return cl.PostCommitStatus(callCtx, repo, run.SHA, ghState,
					"kern/"+run.WorkflowName, target, desc)
			})
			if err != nil {
				if s.noteGHError("status", repo, run.SHA, err) {
					s.Log.Info("commit status suppressed for 15m after GitHub 422", zap.String("repo", repo), zap.String("sha", run.SHA), zap.Error(err))
				} else if s.noteGHFailure("commit-status", repo, err) {
					s.Log.Warn("commit status failed", zap.String("repo", repo), zap.Error(err))
				}
			}
		}
		status, conclusion := githubCheck(state, run)
		// Annotations append across check-run updates, so they post only on
		// the terminal state - earlier posts would duplicate them.
		var anns []github.CheckAnnotation
		if status == "completed" {
			var skipped int
			anns, skipped = checkAnnotations(jobs)
			if skipped > 0 {
				s.Log.Info("step annotations not postable to github",
					zap.String("run", run.ID.String()), zap.Int("skipped", skipped))
			}
		}
		// A failed run's check quotes the failing steps' log tails and a
		// direct authenticated KERN log link so the cause is visible from the
		// Checks API (#324).
		var text string
		if conclusion == "failure" || conclusion == "timed_out" {
			text = s.checkLogExcerpt(ctx, run, jobs)
		}
		if !s.isGHSkipped("check", repo, run.SHA) {
			check := github.CheckRun{
				Name: "kern/" + run.WorkflowName, HeadSHA: run.SHA,
				Status: status, Conclusion: conclusion, DetailsURL: target,
				ExternalID: run.ID.String(), Title: checkTitle(run, state),
				Summary: checkSummaryWithLog(run, jobs, s.failureLogURL(run, jobs)), Text: text, Annotations: anns,
			}
			err := s.githubCall(ctx, func(callCtx context.Context) error {
				return cl.UpsertCheckRun(callCtx, repo, check)
			})
			if err != nil {
				if s.noteGHError("check", repo, run.SHA, err) {
					s.Log.Info("check run suppressed for 15m after GitHub 422", zap.String("repo", repo), zap.String("sha", run.SHA), zap.Error(err))
				} else if s.noteGHFailure("run-check", repo, err) {
					s.Log.Warn("check run failed", zap.String("repo", repo), zap.Error(err))
				}
			}
		}
		// Terminal sweep: post each job's final check so paths that never
		// reported mid-run (fail-fast sibling cancels, run-level cancels,
		// skips before seeding completed) still land a terminal per-job
		// check on the commit. Upsert makes re-posts idempotent.
		if status == "completed" {
			const maxConcurrentChecks = 4
			sem := make(chan struct{}, maxConcurrentChecks)
			var wg sync.WaitGroup
			for _, job := range jobs {
				job := job
				sem <- struct{}{}
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer func() { <-sem }()
					s.postJobCheck(ctx, run, job, job.Status)
				}()
			}
			wg.Wait()
		}
	}
	s.Orch.PostJobStatus = func(ctx context.Context, run store.Run, job store.Job, state string) {
		s.postJobCheck(ctx, run, job, state)
	}
}

// httpMetrics records per-route latency into the telemetry registry. Route
// patterns (not raw paths) keep label cardinality bounded.
func (s *Server) httpMetrics() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		route := c.FullPath()
		if route == "" {
			route = "unmatched"
		}
		status := fmt.Sprintf("%d", c.Writer.Status()/100)
		telemetry.ObserveHTTPRequest(c.Request.Method, route, status+"xx", time.Since(start).Seconds())
	}
}

func (s *Server) buildRouter() *gin.Engine {
	s.initOIDCIssuer()
	s.initOIDCSSO()
	if s.Cfg.Env == "production" {
		gin.SetMode(gin.ReleaseMode)
	}
	r := gin.New()
	var trustedProxies []string
	if s.Cfg != nil && len(s.Cfg.TrustedProxies) > 0 {
		trustedProxies = s.Cfg.TrustedProxies
	}
	if err := r.SetTrustedProxies(trustedProxies); err != nil {
		if s.Log != nil {
			s.Log.Warn("invalid KERN_TRUSTED_PROXIES; trusting none", zap.Error(err))
		}
		_ = r.SetTrustedProxies(nil)
	}
	r.Use(gin.Recovery(), otelgin.Middleware("kern"), sentrygin.New(sentrygin.Options{Repanic: true}), s.requestLogger(), s.securityHeaders(), s.cors(), s.httpMetrics(), s.previewHostMiddleware())
	r.MaxMultipartMemory = 8 << 20

	r.GET("/healthz", s.health)
	r.GET("/readyz", s.ready)
	// Job OIDC issuer documents: unauthenticated standard discovery/JWKS,
	// available only when KERN_OIDC_ISSUER_KEY_FILE is configured.
	r.GET("/.well-known/openid-configuration", s.oidcDiscovery)
	r.GET("/.well-known/jwks.json", s.oidcJWKS)
	r.GET("/api/v1/meta", s.meta)
	r.POST("/api/v1/auth/login", s.login)
	r.GET("/api/v1/auth/oidc/login", s.oidcLogin)
	r.GET("/api/v1/auth/oidc/callback", s.oidcCallback)
	r.POST("/api/v1/auth/token", s.cliToken)
	r.POST("/api/v1/auth/cli/start", s.cliAuthStart)
	r.POST("/api/v1/auth/cli/poll", s.cliAuthPoll)
	r.POST("/api/v1/webhooks/github", s.githubWebhook)
	r.GET("/api/v1/public/runs/:id", s.getPublicRun)
	// Contributor invite claim: unauthenticated, gated by the link secret
	// and a GitHub device-flow proof of the invited account.
	r.GET("/invite/:id", s.invitePage)
	r.POST("/api/v1/invites/:id/start", s.startInviteClaim)
	r.POST("/api/v1/invites/:id/claim", s.claimInvite)

	api := r.Group("/api/v1", s.auditTokenWrites())
	// auth: any org member; API tokens need the read scope.
	// write: member write operations; tokens need the write scope.
	// admin: org admin or owner role AND the admin token scope. Sessions
	// carry no scopes, so the role check is what constrains the dashboard.
	auth := api.Group("", s.requireAuth(), s.requireScope("read"), s.constrainGrant())
	write := api.Group("", s.requireAuth(), s.requireScope("write"), s.constrainGrant())
	admin := api.Group("", s.requireAuth(), s.requireRole("admin"), s.requireScope("admin"), s.constrainGrant())
	{
		auth.POST("/auth/logout", s.logout)
		auth.GET("/auth/me", s.me)
		auth.GET("/orgs", s.listOrgs)
		write.POST("/orgs", s.createOrg)
		write.POST("/auth/switch-org", s.switchOrg)
		auth.GET("/auth/cli/lookup", s.cliAuthLookup)
		auth.POST("/auth/cli/approve", s.cliAuthApprove)
		write.PUT("/auth/me/prefs", s.putPrefs)
		auth.GET("/auth/tokens", s.listTokens)
		write.POST("/auth/tokens", s.createToken)
		write.DELETE("/auth/tokens/:id", s.deleteToken)
		auth.GET("/auth/sessions", s.listSessions)
		write.DELETE("/auth/sessions/:id", s.revokeSession)
		write.POST("/auth/sessions/revoke-others", s.revokeOtherSessions)

		auth.GET("/overview", s.overview)
		auth.GET("/projects", s.listProjects)
		admin.POST("/projects", s.createProject)
		auth.GET("/projects/:project", s.getProject)
		admin.PATCH("/projects/:project", s.patchProject)
		admin.DELETE("/projects/:project", s.deleteProject)
		admin.GET("/projects/:project/delete-impact", s.projectDeleteImpact)
		admin.POST("/projects/:project/clear", s.clearProject)
		write.POST("/projects/:project/sync", s.syncProject)
		write.PUT("/projects/:project/source", s.uploadSource)
		auth.GET("/projects/:project/source/resolve", s.resolveSource)
		auth.GET("/projects/:project/workflows", s.listWorkflows)
		auth.GET("/projects/:project/workflows/:workflowID/readiness", s.workflowReadiness)
		write.POST("/projects/:project/workflows/:workflowID/runs", s.triggerRun)
		write.POST("/projects/:project/runs", s.triggerRunByPath)
		write.PATCH("/projects/:project/workflows/:workflowID", s.setWorkflowDisabled)
		auth.GET("/projects/:project/invites", s.listInvites)
		write.POST("/projects/:project/invites", s.createInvite)
		write.DELETE("/projects/:project/invites/:id", s.revokeInvite)
		admin.GET("/github-app/manifest", s.githubAppManifest)
		admin.GET("/github-app/callback", s.githubAppCallback)
		auth.GET("/github-app/status", s.githubAppStatus)
		admin.DELETE("/github-app/:id", s.deleteGitHubApp)

		auth.GET("/queue/summary", s.queueSummary)
		write.POST("/queue/cleanup", s.queueCleanup)
		auth.GET("/logs/search", s.searchLogs)
		auth.GET("/runs", s.listRuns)
		auth.GET("/runs/jobs", s.runsJobs)
		auth.GET("/runs/day-counts", s.dayCounts)
		write.POST("/runs/prune", s.pruneRuns)
		write.POST("/runs/clear", s.clearRuns)
		write.POST("/runs/cancel-bulk", s.cancelRunsBulk)
		auth.GET("/runs/:id", s.getRun)
		write.DELETE("/runs/:id", s.deleteRun)
		auth.GET("/jobs", s.queuedJobs)
		write.POST("/runs/:id/cancel", s.cancelRun)
		admin.POST("/runs/:id/approve", s.approveRun)
		write.POST("/runs/:id/rerun", s.rerunRun)
		write.POST("/runs/clear-cancelled", s.clearCancelledRuns)
		auth.GET("/runs/:id/stream", s.runStream)
		auth.GET("/runs/:id/diagnose", s.runDiagnose)
		auth.GET("/steps/:stepID/logs", s.stepLogs)
		auth.GET("/steps/:stepID/logs/stream", s.stepLogStream)
		auth.GET("/steps/:stepID/summary", s.stepSummary)

		auth.GET("/runners", s.listRunners)
		admin.POST("/enroll-tokens", s.createEnrollToken)
		admin.POST("/runners", s.jitRunner)
		admin.POST("/runners/:id/drain", s.drainRunner)
		admin.POST("/runners/:id/auto-update", s.autoUpdateRunner)
		admin.PATCH("/runners/:id", s.patchRunner)
		admin.PATCH("/runners/:id/geo", s.patchRunnerGeo)
		admin.DELETE("/runners/:id", s.deleteRunner)

		auth.GET("/instance/map", s.fleetMap)
		admin.PATCH("/instance/geo", s.patchControlGeo)

		auth.GET("/cache", s.listCache)
		write.POST("/cache/prune", s.pruneCache)
		write.DELETE("/cache/:id", s.deleteCache)

		admin.GET("/system/diagnostics", s.systemDiagnostics)
		admin.POST("/system/maintenance", s.systemMaintenance)
		admin.POST("/system/rekey", s.systemRekey)

		auth.GET("/webhooks/deliveries", s.listWebhookDeliveries)
		auth.GET("/webhooks/deliveries/:id", s.getWebhookDelivery)

		auth.GET("/projects/:project/environments", s.listEnvironments)
		admin.PUT("/projects/:project/environments/:name", s.putEnvironment)
		admin.DELETE("/projects/:project/environments/:name", s.deleteEnvironment)
		auth.GET("/deployments", s.listDeployments)
		write.POST("/jobs/:id/approve", s.approveDeployment)
		write.POST("/jobs/:id/reject", s.rejectDeployment)
		write.POST("/deployments/:id/rollback", s.rollbackDeployment)
		write.POST("/projects/:project/environments/:name/promote", s.promoteDeployment)

		admin.GET("/members", s.listMembers)
		admin.POST("/members", s.createMember)
		admin.PATCH("/members/:id", s.patchMember)
		admin.DELETE("/members/:id", s.deleteMember)

		auth.GET("/settings", s.getOrgSettings)
		auth.GET("/settings/schema", s.getSettingsSchema)
		admin.GET("/settings/runtime", s.getRuntimeSettings)
		admin.PATCH("/settings/runtime", s.patchRuntimeSettings)
		admin.DELETE("/settings/runtime/:key", s.deleteRuntimeSetting)
		admin.POST("/settings/runtime/sync", s.syncRuntimeSettings)
		admin.PUT("/settings", s.putOrgSettings)
		auth.GET("/usage", s.usage)
		auth.GET("/notifications", s.notifications)
		auth.GET("/notifications/deliveries", s.listNotificationDeliveries)
		admin.GET("/audit", s.listAudit)
		admin.GET("/audit/export", s.exportAudit)
		auth.GET("/instance/update", s.updateCheck)
		auth.GET("/geo/reverse", s.geoReverse)
		auth.GET("/metrics", s.prometheus)
		auth.GET("/events/stream", s.eventsStream)
		auth.POST("/mcp", s.mcp)
		// Streamable-HTTP session mounts (#377): GET opens the session's
		// server->client SSE channel, DELETE tears the session down.
		auth.GET("/mcp", s.mcpOpenStream)
		auth.DELETE("/mcp", s.mcpCloseSession)
		auth.GET("/projects/:project/settings", s.getProjectSettings)
		admin.PUT("/projects/:project/settings", s.putProjectSettings)
		auth.GET("/projects/:project/flakes", s.listProjectFlakes)
		auth.GET("/runs/:id/tests", s.listRunTests)
		auth.GET("/projects/:project/icon", s.projectIcon)
		auth.GET("/projects/:project/icons", s.listProjectIcons)
		write.POST("/jobs/:id/previews", s.createPreview)
		auth.GET("/jobs/:id/previews", s.listPreviews)
		write.DELETE("/previews/:id", s.revokePreview)
		write.POST("/jobs/:id/remediate", s.approveRemediation)
		write.POST("/jobs/:id/remediate-dismiss", s.dismissRemediation)

		admin.POST("/jobs/:id/exec", s.createExec)
		admin.GET("/exec/:id", s.getExec)
		admin.POST("/exec/:id/stdin", s.postExecStdin)
		admin.POST("/exec/:id/resize", s.resizeExec)
		admin.DELETE("/exec/:id", s.cancelExec)

		auth.GET("/secrets", s.listSecrets)
		admin.PUT("/secrets/:name", s.putSecret)
		admin.DELETE("/secrets/:name", s.deleteSecret)

		auth.GET("/vars", s.listVars)
		admin.PUT("/vars/:name", s.putVar)
		admin.DELETE("/vars/:name", s.deleteVar)
	}

	r.POST("/api/v1/runners/register", s.registerRunner)
	r.GET("/api/v1/update/plan", s.updatePlan)
	r.POST("/api/v1/update/status", s.updateStatusReport)
	runner := r.Group("/api/v1", s.requireRunner())
	{
		runner.POST("/runners/heartbeat", s.runnerHeartbeat)
		runner.POST("/runners/update-status", s.runnerUpdateStatusReport)
		runner.POST("/runners/claim", s.claimJob)
		runner.POST("/runners/jobs/:jobID/heartbeat", s.renewJobLease)
		runner.POST("/runners/jobs/:jobID/steps/:n/start", s.startStep)
		runner.POST("/runners/jobs/:jobID/steps/:n/logs", s.appendLog)
		runner.POST("/runners/jobs/:jobID/steps/:n/finish", s.finishStep)
		runner.PUT("/runners/jobs/:jobID/steps/:n/summary", s.uploadStepSummary)
		runner.POST("/runners/jobs/:jobID/finish", s.finishJob)
		runner.POST("/runners/jobs/:jobID/tests", s.ingestJobTests)
		runner.GET("/runners/jobs/:jobID/cancel-check", s.cancelCheck)
		runner.GET("/runners/jobs/:jobID/previews/:previewID/tunnel", s.previewTunnel)
		runner.GET("/runners/jobs/:jobID/secrets", s.jobSecrets)
		runner.GET("/runners/jobs/:jobID/source", s.jobSource)
		runner.GET("/runners/jobs/:jobID/artifacts", s.jobArtifacts)
		runner.PUT("/runners/jobs/:jobID/artifacts/:name", s.uploadArtifact)
		runner.GET("/runners/jobs/:jobID/artifacts/:name", s.downloadArtifact)
		runner.GET("/runners/jobs/:jobID/cache/restore", s.cacheRestore)
		runner.PUT("/runners/jobs/:jobID/cache/:key", s.cacheSave)
		// Direct-blob uploads (#369): presigned-PUT pair; runners fall back to
		// the proxied PUT when prepare answers presign_unavailable.
		runner.POST("/runners/jobs/:jobID/cache/:key/prepare", s.cachePrepareUpload)
		runner.POST("/runners/jobs/:jobID/cache/:key/commit", s.cacheCommitUpload)
		runner.POST("/runners/exec/:execID/start", s.execStart)
		runner.POST("/runners/exec/:execID/output", s.execOutput)
		runner.GET("/runners/exec/:execID/stdin", s.execStdinFeed)
		runner.POST("/runners/exec/:execID/finish", s.execFinish)
	}

	// Job OIDC token endpoint - accepts the job-scoped request token exposed
	// as ACTIONS_ID_TOKEN_REQUEST_TOKEN or the leased runner token.
	oidcAPI := api.Group("", s.requireOIDCClient())
	oidcAPI.GET("/runners/jobs/:jobID/oidc-token", s.issueJobOIDCToken)
	oidcAPI.POST("/runners/jobs/:jobID/attestations", s.issueJobAttestation)

	// GitHub cache-service v1 protocol — what @actions/cache (and the
	// cache: option of setup-node/setup-go) speaks when ACTIONS_CACHE_URL
	// points here. Auth accepts the runner token or the per-job kc1 token
	// minted at claim time.
	ghc := api.Group("", s.requireCacheClient())
	ghc.GET("/runners/jobs/:jobID/ghcache/_apis/artifactcache/cache", s.ghCacheLookup)
	ghc.GET("/runners/jobs/:jobID/ghcache/_apis/artifactcache/caches", s.ghCacheList)
	ghc.POST("/runners/jobs/:jobID/ghcache/_apis/artifactcache/caches", s.ghCacheReserve)
	ghc.PATCH("/runners/jobs/:jobID/ghcache/_apis/artifactcache/caches/:cacheID", s.ghCacheUpload)
	ghc.POST("/runners/jobs/:jobID/ghcache/_apis/artifactcache/caches/:cacheID", s.ghCacheCommit)

	// Built-in Content-Addressable Remote Build Cache (R12.2).
	// Auth accepts the job-scoped HKDF-signed cas1.* token or leased runner token.
	casAPI := api.Group("", s.requireCASClient())
	casAPI.HEAD("/runners/jobs/:jobID/cas/:namespace/:digest", s.casHead)
	casAPI.GET("/runners/jobs/:jobID/cas/:namespace/:digest", s.casGet)
	casAPI.PUT("/runners/jobs/:jobID/cas/:namespace/:digest", s.casPut)

	// Unauthenticated but HMAC-signed: archiveLocation downloads cannot carry
	// the runner bearer token.
	api.GET("/cache-dl/:token", s.ghCacheDownload)

	auth.GET("/artifacts", s.listArtifacts)
	write.POST("/artifacts/prune", s.pruneArtifacts)
	auth.GET("/artifacts/:id/download", s.getArtifact)
	auth.GET("/artifacts/:id/provenance", s.getArtifactProvenance)
	write.DELETE("/artifacts/:id", s.deleteArtifact)
	auth.GET("/releases", s.listReleases)
	auth.GET("/projects/:project/releases", s.listProjectReleases)
	r.NoRoute(s.previewOrStatic())
	return r
}

// previewHostMiddleware isolates the dedicated preview host before the API
// router can answer on it. Wildcard preview subdomains carry tenant-controlled
// applications; they must never become another path to the control-plane API.
func (s *Server) previewHostMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		cfg, err := s.previewURLBase()
		if err != nil || !cfg.matchesPreviewSurface(c.Request.Host) {
			c.Next()
			return
		}
		if cfg.hostToken || strings.HasPrefix(c.Request.URL.Path, "/p/") {
			s.proxyPreview(c)
		} else {
			http.NotFound(c.Writer, c.Request)
		}
		c.Abort()
	}
}

// previewOrStatic keeps opaque preview content outside the OpenAPI surface:
// /p/... is a proxied user application, not a control-plane API. Everything
// else falls through to the SPA (or a plain 404 when no web build is embedded).
func (s *Server) previewOrStatic() gin.HandlerFunc {
	return func(c *gin.Context) {
		if s.isPreviewRequest(c.Request) {
			s.proxyPreview(c)
			return
		}
		if s.Cfg.WebDir != "" {
			spaHandler(s.Cfg.WebDir)(c)
			return
		}
		http.NotFound(c.Writer, c.Request)
	}
}

// spaHandler serves a built single-page app: real files verbatim, everything
// else falls back to index.html so client-side routes survive reloads.
func spaHandler(root string) gin.HandlerFunc {
	fs := http.Dir(root)
	index := filepath.Join(root, "index.html")
	return func(c *gin.Context) {
		p := path.Clean("/" + c.Request.URL.Path)
		if strings.HasPrefix(p, "/api/") {
			c.Status(http.StatusNotFound)
			return
		}
		if f, err := fs.Open(p); err == nil {
			st, serr := f.Stat()
			if serr == nil && !st.IsDir() {
				defer f.Close()
				http.ServeContent(c.Writer, c.Request, st.Name(), st.ModTime(), f)
				return
			}
			f.Close()
		}
		c.File(index)
	}
}

func (s *Server) requestLogger() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		path := c.FullPath()
		if path == "" {
			path = c.Request.URL.Path
		}
		if strings.HasSuffix(path, "/logs") && c.Request.Method == http.MethodPost {
			// Log body ingestion is high volume; record only the byte count.
			s.Log.Debug("request", zap.String("method", c.Request.Method),
				zap.String("path", path), zap.Int("status", c.Writer.Status()),
				zap.Duration("took", time.Since(start)))
			return
		}
		s.Log.Info("request",
			zap.String("method", c.Request.Method),
			zap.String("path", path),
			zap.Int("status", c.Writer.Status()),
			zap.Duration("took", time.Since(start)))
	}
}

func (s *Server) cors() gin.HandlerFunc {
	allowed := map[string]bool{}
	for _, o := range s.Cfg.AllowedOrigins {
		allowed[o] = true
	}
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin != "" && (allowed[origin] || s.Cfg.Env == "development") {
			c.Header("Access-Control-Allow-Origin", origin)
			c.Header("Access-Control-Allow-Credentials", "true")
			c.Header("Vary", "Origin")
			c.Header("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Requested-With, Mcp-Session-Id, MCP-Protocol-Version")
			c.Header("Access-Control-Expose-Headers", "Mcp-Session-Id")
			c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		}
		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Detail  string `json:"detail,omitempty"`
}

// statusError carries an HTTP status through ctx-based helpers shared by
// HTTP handlers and MCP tools — the tool gets the message, the handler
// gets the code back.
type statusError struct {
	status int
	code   string
	msg    string
}

func (e *statusError) Error() string { return e.msg }

// writeErr maps a statusError back onto the wire; anything else is a 500.
func (s *Server) writeErr(c *gin.Context, err error) {
	var se *statusError
	if errors.As(err, &se) {
		fail(c, se.status, se.code, se.msg)
		return
	}
	s.internalError(c, err)
}

func fail(c *gin.Context, status int, code, message string) {
	c.AbortWithStatusJSON(status, gin.H{"error": apiError{Code: code, Message: message}})
}

func (s *Server) internalError(c *gin.Context, err error) {
	if errors.Is(err, store.ErrNotFound) {
		fail(c, http.StatusNotFound, "not_found", "resource not found")
		return
	}
	if errors.Is(err, orchestrator.ErrWorkflowDisabled) {
		fail(c, http.StatusConflict, "workflow_disabled", err.Error())
		return
	}
	if errors.Is(err, orchestrator.ErrProjectArchived) {
		fail(c, http.StatusConflict, "project_archived", err.Error())
		return
	}
	if errors.Is(err, store.ErrOrgRunQuota) {
		fail(c, http.StatusTooManyRequests, "org_run_quota_exceeded", "organization hourly run quota exceeded")
		return
	}
	var inputErr *workflows.DispatchInputError
	if errors.As(err, &inputErr) {
		fail(c, http.StatusBadRequest, "missing_input", err.Error())
		return
	}
	// A canceled or timed-out request context means the caller went away —
	// routine for runner long-polls and heartbeat clients on a 5s budget.
	// Nothing to report to and nothing broken; log at debug, not error.
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		s.Log.Debug("request context ended", zap.String("path", c.FullPath()), zap.Error(err))
		return
	}
	s.Log.Error("request failed", zap.String("path", c.FullPath()), zap.Error(err))
	fail(c, http.StatusInternalServerError, "internal", "internal server error")
}

func (s *Server) health(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "ok", "uptime_seconds": int(time.Since(s.Started).Seconds())})
}

func (s *Server) ready(c *gin.Context) {
	ctx, cancel := contextWithTimeout(c, 2*time.Second)
	defer cancel()
	if err := s.Store.Pool().Ping(ctx); err != nil {
		fail(c, http.StatusServiceUnavailable, "database_unavailable", "database is not reachable")
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ready"})
}

func (s *Server) meta(c *gin.Context) {
	ssoEnabled := s.OIDCSSO != nil && s.Cfg != nil && strings.TrimSpace(s.Cfg.OIDCSSOIssuer) != ""
	oidcIssuer, oidcDefaultRole := "", ""
	oidcJIT := false
	if ssoEnabled {
		oidcIssuer = s.Cfg.OIDCSSOIssuer
		oidcDefaultRole = s.Cfg.OIDCSSODefaultRole
		oidcJIT = s.Cfg.OIDCSSOJIT
	}
	jobOIDCEnabled := s.OIDCIssuer != nil
	jobOIDCIssuer := ""
	if jobOIDCEnabled {
		jobOIDCIssuer = s.OIDCIssuer.Issuer()
	}
	c.JSON(http.StatusOK, gin.H{
		"name":             "KERN",
		"version":          version.Version,
		"env":              s.Cfg.Env,
		"source_max_bytes": s.Cfg.SourceMaxBytes,
		// previews=false tells exec clients to fall back to quick tunnels.
		"previews":          s.Cfg.PreviewBaseURL != "",
		"oidc_enabled":      ssoEnabled,
		"oidc_issuer":       oidcIssuer,
		"oidc_default_role": oidcDefaultRole,
		"oidc_jit":          oidcJIT,
		"job_oidc_enabled":  jobOIDCEnabled,
		"job_oidc_issuer":   jobOIDCIssuer,
		"allow_org_create":  s.Cfg != nil && s.Cfg.AllowOrgCreate,
	})
}
