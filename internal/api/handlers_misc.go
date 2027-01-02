package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/blobs"
	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/update"
)

// notificationDeliveryView is the operator-facing dead-letter log row. The
// destination URL is masked server-side so webhook tokens never leave the API.
type notificationDeliveryView struct {
	ID            uuid.UUID  `json:"id"`
	ProjectID     *uuid.UUID `json:"project_id"`
	RunID         *uuid.UUID `json:"run_id"`
	Event         string     `json:"event"`
	TargetURL     string     `json:"target_url"`
	Attempts      int        `json:"attempts"`
	NextAttemptAt time.Time  `json:"next_attempt_at"`
	LastError     string     `json:"last_error"`
	CreatedAt     time.Time  `json:"created_at"`
	DeliveredAt   *time.Time `json:"delivered_at"`
	DeadAt        *time.Time `json:"dead_at"`
}

func notifyURLSegmentSensitive(seg string) bool {
	if len(seg) >= 24 {
		return true
	}
	if len(seg) < 8 {
		return false
	}
	letters, digits := false, false
	for _, r := range seg {
		switch {
		case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z':
			letters = true
		case r >= '0' && r <= '9':
			digits = true
		default:
			return false
		}
	}
	return (letters && digits) || len(seg) >= 16
}

// maskNotifyTargetURL shows enough of the configured target to recognize it
// while masking credentials, query values and token-like path segments.
func maskNotifyTargetURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "(invalid url)"
	}
	u.Fragment = ""
	if u.User != nil {
		u.User = url.UserPassword("***", "***")
	}
	if u.RawQuery != "" {
		q := u.Query()
		for k := range q {
			q.Set(k, "***")
		}
		u.RawQuery = q.Encode()
	}
	trimmed := strings.Trim(u.Path, "/")
	if trimmed != "" {
		segs := strings.Split(trimmed, "/")
		for i, seg := range segs {
			if notifyURLSegmentSensitive(seg) {
				segs[i] = "***"
			}
		}
		u.Path = "/" + strings.Join(segs, "/")
	}
	return strings.ReplaceAll(u.String(), "%2A%2A%2A", "***")
}

// listNotificationDeliveries exposes the org's outbound notification queue
// (including dead letters) for inspection; payloads are never returned.
func (s *Server) listNotificationDeliveries(c *gin.Context) {
	user, _ := currentUser(c)
	rows, err := s.Store.NotifyDeliveries(c.Request.Context(), user.OrgID,
		parseInt(c.DefaultQuery("limit", "100"), 100))
	if err != nil {
		s.internalError(c, err)
		return
	}
	out := make([]notificationDeliveryView, 0, len(rows))
	for _, d := range rows {
		out = append(out, notificationDeliveryView{
			ID: d.ID, ProjectID: d.ProjectID, RunID: d.RunID, Event: d.Event,
			TargetURL: maskNotifyTargetURL(d.URL), Attempts: d.Attempts,
			NextAttemptAt: d.NextAttempt, LastError: d.LastError, CreatedAt: d.CreatedAt,
			DeliveredAt: d.DeliveredAt, DeadAt: d.DeadAt,
		})
	}
	c.JSON(http.StatusOK, gin.H{"deliveries": out})
}

func (s *Server) overview(c *gin.Context) {
	user, _ := currentUser(c)
	ctx, cancel := contextWithTimeout(c, 5*time.Second)
	defer cancel()
	o, err := s.Store.Overview(ctx, user.OrgID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	series, _ := s.Store.QueueSeries(ctx, user.OrgID)
	failures, _ := s.Store.RecentFailures(ctx, user.OrgID, 5)
	cacheEntries, cacheBytes, _ := s.Store.CacheStats(ctx, user.OrgID)
	whfCount, whfErr, _ := s.Store.WebhookFailureSummary(ctx, user.OrgID, 24*time.Hour)
	unmatched, _ := s.Store.UnmatchedQueuedJobs(ctx, user.OrgID)
	out := gin.H{
		"overview":         o,
		"series":           series,
		"failures":         failures,
		"cache":            gin.H{"entries": cacheEntries, "bytes": cacheBytes},
		"webhooks":         gin.H{"failed_24h": whfCount, "last_error": whfErr},
		"unmatched_queued": len(unmatched),
	}
	if free, total, ok := s.blobDisk(); ok {
		out["storage"] = gin.H{"free_bytes": free, "total_bytes": total, "min_free_percent": s.Cfg.BlobMinFreePercent}
	}
	c.JSON(http.StatusOK, out)
}

// blobDisk reports the blob filesystem's free and total bytes; ok is false
// for stores without a local disk (S3).
func (s *Server) blobDisk() (free, total uint64, ok bool) {
	u, isLocal := s.Blobs.(blobs.UsageReporter)
	if !isLocal {
		return 0, 0, false
	}
	free, total, err := u.Usage()
	return free, total, err == nil && total > 0
}

// prometheus renders Prometheus text 0.0.4 via client_golang, combining
// process-local metrics, telemetry.Default and the org's cached DB snapshot.
func (s *Server) prometheus(c *gin.Context) {
	user, _ := currentUser(c)
	s.prometheusHandler(user.OrgID).ServeHTTP(c.Writer, c.Request)
}

// githubWebhook verifies the HMAC, persists the delivery and acknowledges duplicates.
func (s *Server) githubWebhook(c *gin.Context) {
	secrets := s.webhookSecrets(c.Request.Context())
	if len(secrets) == 0 {
		fail(c, http.StatusNotImplemented, "github_not_configured", "no webhook secret is configured")
		return
	}
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, 25<<20))
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", "could not read webhook payload")
		return
	}
	signature := c.GetHeader("X-Hub-Signature-256")
	var matchedOrg *uuid.UUID
	valid := false
	for _, sec := range secrets {
		if validSignature(sec.value, body, signature) {
			valid = true
			if sec.orgID != uuid.Nil {
				matchedOrg = &sec.orgID
			}
			break
		}
	}
	if !valid {
		fail(c, http.StatusUnauthorized, "invalid_signature", "webhook signature does not match")
		return
	}
	delivery := c.GetHeader("X-GitHub-Delivery")
	event := c.GetHeader("X-GitHub-Event")
	if delivery == "" || event == "" {
		fail(c, http.StatusBadRequest, "missing_headers", "X-GitHub-Delivery and X-GitHub-Event are required")
		return
	}
	inserted, err := s.Store.SaveWebhookDelivery(c.Request.Context(), "github", delivery, event, body, matchedOrg)
	if err != nil {
		s.internalError(c, err)
		return
	}
	if !inserted {
		c.JSON(http.StatusOK, gin.H{"duplicate": true})
		return
	}
	// Process off-request: workflow matching and run creation make GitHub API
	// calls that can outlive GitHub's 10s ack deadline — and a disconnect cancels
	// the request context, which used to strand deliveries unprocessed (#374).
	// The sweeper reclaims deliveries whose worker never finishes.
	shard := webhookShard(body)
	if ch := s.webhookQueues[shard]; ch != nil {
		select {
		case ch <- webhookTask{delivery: delivery, event: event, body: body, matchedOrg: matchedOrg}:
		default:
			s.Log.Warn("webhook queue full; sweeper will process", zap.String("delivery", delivery))
			s.wakeWebhookSweep()
		}
	} else {
		s.Log.Warn("webhook queue uninitialized; sweeper will process", zap.String("delivery", delivery))
		s.wakeWebhookSweep()
	}
	s.Log.Info("github webhook received", zap.String("event", event), zap.String("delivery", delivery))
	c.JSON(http.StatusAccepted, gin.H{"delivery": delivery, "event": event, "status": "queued"})
}

func webhookRepoKey(body []byte) string {
	var p struct {
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(body, &p); err == nil && p.Repository.FullName != "" {
		return strings.ToLower(p.Repository.FullName)
	}
	return "_default"
}

func webhookShard(body []byte) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(webhookRepoKey(body)))
	return int(h.Sum32() % webhookWorkerCount)
}

// webhookWorker drains its repository shard in FIFO order so same-repo pushes,
// PR updates, and cancellations apply in arrival order while distinct repos
// process concurrently.
func (s *Server) webhookWorker(shard int) {
	for t := range s.webhookQueues[shard] {
		s.processWebhookTask(t)
	}
}

// processWebhookTask runs one delivery with its own context — never the request
// context, which dies with the client connection.
func (s *Server) processWebhookTask(t webhookTask) {
	mu := &s.webhookShardMu[webhookShard(t.body)]
	mu.Lock()
	defer mu.Unlock()
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	status, detail := s.processGithubDelivery(ctx, t.delivery, t.event, t.body)
	if s.metrics != nil {
		s.metrics.observeWebhook(time.Since(start))
	}
	// Bind the delivery to the org that owns the payload's repository once
	// it resolves to a project — unmatched deliveries stay org-less rather
	// than leaking into every tenant's delivery views (#368).
	if orgID, ok := s.deliveryOrg(ctx, t.body, t.matchedOrg); ok {
		if err := s.Store.SetWebhookDeliveryOrg(ctx, t.delivery, orgID); err != nil {
			s.Log.Warn("webhook delivery org", zap.Error(err))
		}
	}
	if err := s.Store.MarkWebhookProcessed(ctx, t.delivery, status, detail); err != nil {
		s.Log.Error("mark webhook processed", zap.String("delivery", t.delivery), zap.Error(err))
	}
	s.Log.Info("github webhook processed", zap.String("event", t.event),
		zap.String("delivery", t.delivery), zap.String("status", status), zap.String("detail", detail))
}

func (s *Server) wakeWebhookSweep() {
	if s == nil || s.webhookSweepWake == nil {
		return
	}
	select {
	case s.webhookSweepWake <- struct{}{}:
	default:
	}
}

// sweepStaleWebhooks reclaims deliveries left unprocessed — a dropped queue
// item, or a replica that died between claim and mark.
func (s *Server) sweepStaleWebhooks() {
	tick := time.NewTicker(60 * time.Second)
	defer tick.Stop()
	runSweep := func() {
		if n, err := s.Store.AbandonExpiredGithubDeliveries(context.Background(), 24*time.Hour); err != nil {
			s.Log.Warn("webhook abandon", zap.Error(err))
		} else if n > 0 {
			s.Log.Info("abandoned stale github webhooks", zap.Int64("rows", n))
		}
		tasks, err := s.Store.ClaimStaleGithubDeliveries(context.Background(), 32)
		if err != nil {
			s.Log.Warn("webhook sweep", zap.Error(err))
			return
		}
		for _, t := range tasks {
			s.processWebhookTask(webhookTask{delivery: t.DeliveryID, event: t.Event, body: t.Payload})
		}
	}
	for {
		select {
		case <-tick.C:
			runSweep()
		case <-s.webhookSweepWake:
			time.Sleep(2 * time.Second)
			runSweep()
		}
	}
}

func validSignature(secret string, body []byte, header string) bool {
	const prefix = "sha256="
	if !strings.HasPrefix(header, prefix) {
		return false
	}
	want, err := hex.DecodeString(strings.TrimPrefix(header, prefix))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), want)
}

// secretScope resolves the optional ?project=<slug> and ?environment=<name>
// scope into ids. Environment scope requires a project and must name an
// existing environment.
func (s *Server) secretScope(c *gin.Context) (*uuid.UUID, *uuid.UUID, bool) {
	user, _ := currentUser(c)
	var projectID *uuid.UUID
	if scope := c.Query("project"); scope != "" {
		p, err := s.Store.Project(c.Request.Context(), user.OrgID, scope)
		if err != nil {
			s.internalError(c, err)
			return nil, nil, false
		}
		projectID = &p.ID
	}
	var envID *uuid.UUID
	if envName := c.Query("environment"); envName != "" {
		if projectID == nil {
			fail(c, http.StatusBadRequest, "invalid_scope", "environment scope requires ?project=")
			return nil, nil, false
		}
		env, err := s.Store.Environment(c.Request.Context(), *projectID, envName)
		if err != nil {
			s.internalError(c, err)
			return nil, nil, false
		}
		envID = &env.ID
	}
	return projectID, envID, true
}

func (s *Server) listSecrets(c *gin.Context) {
	user, _ := currentUser(c)
	projectID, envID, ok := s.secretScope(c)
	if !ok {
		return
	}
	// Unscoped lists span org and project scopes (env secrets need an
	// explicit ?environment=). Scoped queries return exactly that scope —
	// a nil project_id means org-level rows only (#368).
	var rows []store.Secret
	var err error
	if projectID == nil && envID == nil {
		rows, err = s.Store.AllSecrets(c.Request.Context(), user.OrgID)
	} else {
		rows, err = s.Store.Secrets(c.Request.Context(), user.OrgID, projectID, envID)
	}
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"secrets": secretSummaries(rows)})
}

// validSelfHeal enumerates the remediation ladder rungs; "inherit" is
// project-only, meaning "use the org value".
func validSelfHeal(v string, allowInherit bool) bool {
	switch v {
	case "off", "auto", "approve":
		return true
	case "inherit":
		return allowInherit
	}
	return false
}

func (s *Server) getOrgSettings(c *gin.Context) {
	user, _ := currentUser(c)
	raw, err := s.Store.OrgSettings(c.Request.Context(), user.OrgID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	// notify_secret never leaves the server — not even its ciphertext.
	var settingsMap map[string]string
	_ = json.Unmarshal(raw, &settingsMap)
	delete(settingsMap, "notify_secret")
	delete(settingsMap, "agent_webhook_secret")
	c.JSON(http.StatusOK, gin.H{
		"settings":                 settingsMap,
		"self_heal":                settingsValue(raw, "self_heal", "off"),
		"public_ci":                settingsValue(raw, "public_ci", "off"),
		"auto_update":              settingsValue(raw, "auto_update", "off"),
		"auto_concurrency":         settingsValue(raw, "auto_concurrency", "on"),
		"runner_autostart":         settingsValue(raw, "runner_autostart", "on"),
		"notify_url":               settingsValue(raw, "notify_url", ""),
		"notify_secret_set":        settingsValue(raw, "notify_secret", "") != "",
		"notify_events":            settingsValue(raw, "notify_events", ""),
		"toolset":                  settingsValue(raw, "toolset", ""),
		"notify_format":            settingsValue(raw, "notify_format", "kern"),
		"disk_alert_pct":           settingsValue(raw, "disk_alert_pct", "10"),
		"max_transient_retries":    settingsValue(raw, "max_transient_retries", "1"),
		"min_runner_version":       settingsValue(raw, "min_runner_version", ""),
		"quarantine_dev_runners":   settingsValue(raw, "quarantine_dev_runners", "off"),
		"agent_webhook_url":        settingsValue(raw, "agent_webhook_url", ""),
		"agent_webhook_secret_set": settingsValue(raw, "agent_webhook_secret", "") != "",
		"agent_auto_token":         settingsValue(raw, "agent_auto_token", "off"),
		"auto_connect_repos":       settingsValue(raw, "auto_connect_repos", "off"),
	})
}

type settingsRequest struct {
	SelfHeal            string  `json:"self_heal"`
	ForkGate            string  `json:"fork_gate"`
	PrTrust             string  `json:"pr_trust"`
	FlakyQuarantine     string  `json:"flaky_quarantine"`
	AutoConcurrency     string  `json:"auto_concurrency"`
	AutoSplit           string  `json:"auto_split"`
	IconPath            *string `json:"icon_path"`
	NotifyURL           *string `json:"notify_url"`
	ArtifactQuotaMB     *int64  `json:"artifact_quota_mb"`
	MaxConcurrentJobs   *int64  `json:"max_concurrent_jobs"`
	MaxTransientRetries *string `json:"max_transient_retries"`
	PrimeWorkflow       *string `json:"prime_workflow"`
	PrimeAuto           string  `json:"prime_auto"`
	OnPRClose           *string `json:"on_pr_close"`
	AgentWebhookURL     *string `json:"agent_webhook_url"`
	AgentWebhookSecret  *string `json:"agent_webhook_secret"`
}

// orgSettingsRequest accepts either key. A self_heal-only body, which the
// runners page sends, must keep working.
type orgSettingsRequest struct {
	SelfHeal             *string `json:"self_heal"`
	PublicCI             *string `json:"public_ci"`
	AutoUpdate           *string `json:"auto_update"`
	AutoConcurrency      *string `json:"auto_concurrency"`
	RunnerAutostart      *string `json:"runner_autostart"`
	NotifyURL            *string `json:"notify_url"`
	NotifySecret         *string `json:"notify_secret"`
	NotifyEvents         *string `json:"notify_events"`
	NotifyFormat         *string `json:"notify_format"`
	DiskAlertPct         *string `json:"disk_alert_pct"`
	MaxTransientRetries  *string `json:"max_transient_retries"`
	Toolset              *string `json:"toolset"`
	MinRunnerVersion     *string `json:"min_runner_version"`
	QuarantineDevRunners *string `json:"quarantine_dev_runners"`
	AgentWebhookURL      *string `json:"agent_webhook_url"`
	AgentWebhookSecret   *string `json:"agent_webhook_secret"`
	AgentAutoToken       *string `json:"agent_auto_token"`
	AutoConnectRepos     *string `json:"auto_connect_repos"`
}

var notifyConclusions = map[string]bool{
	"success": true, "failure": true, "cancelled": true, "skipped": true,
}

// validNotifyEvents accepts a CSV of run conclusions, empty meaning all.
func validNotifyEvents(v string) bool {
	for _, tok := range strings.Split(v, ",") {
		tok = strings.TrimSpace(tok)
		if tok != "" && !notifyConclusions[tok] {
			return false
		}
	}
	return true
}

func validMaxTransientRetries(v string) bool {
	n, err := strconv.Atoi(v)
	return err == nil && n >= 0 && n <= 10
}

func orgSettingWrites(selfHeal, publicCI, autoUpdate, autoConcurrency, runnerAutostart, notifyURL, notifySecret, notifyEvents, notifyFormat, diskAlertPct, maxTransientRetries, toolset, minRunnerVersion, quarantineDevRunners, agentWebhookURL, agentWebhookSecret, agentAutoToken, autoConnectRepos *string) (map[string]string, string) {
	if selfHeal == nil && publicCI == nil && autoUpdate == nil && autoConcurrency == nil && runnerAutostart == nil && notifyURL == nil && notifySecret == nil && notifyEvents == nil && notifyFormat == nil && diskAlertPct == nil && maxTransientRetries == nil && toolset == nil && minRunnerVersion == nil && quarantineDevRunners == nil && agentWebhookURL == nil && agentWebhookSecret == nil && agentAutoToken == nil && autoConnectRepos == nil {
		return nil, "self_heal, public_ci, auto_update, auto_concurrency, runner_autostart, notify_url, notify_secret, notify_events, notify_format, disk_alert_pct, max_transient_retries, toolset, min_runner_version, quarantine_dev_runners, agent_webhook_url, agent_webhook_secret, agent_auto_token or auto_connect_repos is required"
	}
	out := map[string]string{}
	if selfHeal != nil {
		if !validSelfHeal(*selfHeal, false) {
			return nil, "self_heal must be off, auto or approve"
		}
		out["self_heal"] = *selfHeal
	}
	if publicCI != nil {
		if *publicCI != "on" && *publicCI != "off" {
			return nil, "public_ci must be on or off"
		}
		out["public_ci"] = *publicCI
	}
	if autoUpdate != nil {
		if *autoUpdate != "on" && *autoUpdate != "off" {
			return nil, "auto_update must be on or off"
		}
		out["auto_update"] = *autoUpdate
	}
	if autoConcurrency != nil {
		if *autoConcurrency != "on" && *autoConcurrency != "off" {
			return nil, "auto_concurrency must be on or off"
		}
		out["auto_concurrency"] = *autoConcurrency
	}
	if runnerAutostart != nil {
		if *runnerAutostart != "on" && *runnerAutostart != "off" {
			return nil, "runner_autostart must be on or off"
		}
		out["runner_autostart"] = *runnerAutostart
	}
	if notifyURL != nil {
		v := strings.TrimSpace(*notifyURL)
		if v != "" && !strings.HasPrefix(v, "https://") && !strings.HasPrefix(v, "http://") {
			return nil, "notify_url must be an http(s) URL or empty to disable"
		}
		if v != "" && !notifyURLHostSafe(v) {
			return nil, "notify_url must not target a private or loopback address"
		}
		out["notify_url"] = v
	}
	if notifySecret != nil {
		out["notify_secret"] = *notifySecret
	}
	if notifyEvents != nil {
		v := strings.TrimSpace(*notifyEvents)
		if !validNotifyEvents(v) {
			return nil, "notify_events must be a comma list of success, failure, cancelled, skipped"
		}
		out["notify_events"] = v
	}
	if notifyFormat != nil {
		if *notifyFormat != "kern" && *notifyFormat != "slack" {
			return nil, "notify_format must be kern or slack"
		}
		out["notify_format"] = *notifyFormat
	}
	if diskAlertPct != nil {
		pct, err := strconv.ParseFloat(*diskAlertPct, 64)
		if err != nil || pct < 0 || pct > 100 {
			return nil, "disk_alert_pct must be a number between 0 and 100"
		}
		out["disk_alert_pct"] = *diskAlertPct
	}
	if maxTransientRetries != nil {
		if !validMaxTransientRetries(*maxTransientRetries) {
			return nil, "max_transient_retries must be a number between 0 and 10"
		}
		out["max_transient_retries"] = *maxTransientRetries
	}
	if toolset != nil {
		v := strings.TrimSpace(*toolset)
		if !validToolset(v) {
			return nil, "toolset must be a comma list of command names (e.g. gh,minisign) or empty to clear"
		}
		out["toolset"] = v
	}
	if minRunnerVersion != nil {
		v := strings.TrimSpace(*minRunnerVersion)
		if v != "" && !update.Comparable(v) {
			return nil, "min_runner_version must be a dotted triple (e.g. v0.40.0) or empty to disable"
		}
		out["min_runner_version"] = v
	}
	if quarantineDevRunners != nil {
		if *quarantineDevRunners != "on" && *quarantineDevRunners != "off" {
			return nil, "quarantine_dev_runners must be on or off"
		}
		out["quarantine_dev_runners"] = *quarantineDevRunners
	}
	if agentWebhookURL != nil {
		v := strings.TrimSpace(*agentWebhookURL)
		if v != "" && !strings.HasPrefix(v, "https://") && !strings.HasPrefix(v, "http://") {
			return nil, "agent_webhook_url must be an http(s) URL or empty to disable"
		}
		if v != "" && !notifyURLHostSafe(v) {
			return nil, "agent_webhook_url must not target a private or loopback address"
		}
		out["agent_webhook_url"] = v
	}
	if agentWebhookSecret != nil {
		out["agent_webhook_secret"] = *agentWebhookSecret
	}
	if agentAutoToken != nil {
		if *agentAutoToken != "on" && *agentAutoToken != "off" {
			return nil, "agent_auto_token must be on or off"
		}
		out["agent_auto_token"] = *agentAutoToken
	}
	if autoConnectRepos != nil {
		if *autoConnectRepos != "on" && *autoConnectRepos != "off" {
			return nil, "auto_connect_repos must be on or off"
		}
		out["auto_connect_repos"] = *autoConnectRepos
	}
	return out, ""
}

// toolsetNameRe gates declared toolset entries — they cross the API into
// shell install plans, so only sane command names are allowed.
var toolsetNameRe = regexp.MustCompile(`^[a-zA-Z0-9._+-]{1,64}$`)

// validToolset accepts a CSV of command names, empty meaning "unset".
func validToolset(v string) bool {
	if v == "" {
		return true
	}
	for _, name := range strings.Split(v, ",") {
		if !toolsetNameRe.MatchString(strings.TrimSpace(name)) {
			return false
		}
	}
	return true
}

// declaredToolset parses the org's `toolset` setting into the command list
// heartbeats deliver to host executors.
func declaredToolset(raw json.RawMessage) []string {
	v := settingsValue(raw, "toolset", "")
	var out []string
	for _, name := range strings.Split(v, ",") {
		if name = strings.TrimSpace(name); name != "" {
			out = append(out, name)
		}
	}
	return out
}

func (s *Server) putOrgSettings(c *gin.Context) {
	user, _ := currentUser(c)
	var req orgSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", "at least one org setting field is required")
		return
	}
	writes, msg := orgSettingWrites(req.SelfHeal, req.PublicCI, req.AutoUpdate, req.AutoConcurrency, req.RunnerAutostart, req.NotifyURL, req.NotifySecret, req.NotifyEvents, req.NotifyFormat, req.DiskAlertPct, req.MaxTransientRetries, req.Toolset, req.MinRunnerVersion, req.QuarantineDevRunners, req.AgentWebhookURL, req.AgentWebhookSecret, req.AgentAutoToken, req.AutoConnectRepos)
	if msg != "" {
		fail(c, http.StatusBadRequest, "invalid_body", msg)
		return
	}
	s.invalidateOrgSettings(user.OrgID)
	for k, v := range writes {
		if (k == "notify_secret" || k == "agent_webhook_secret") && v != "" {
			// Encrypt at rest, bound to the org; the plaintext never
			// touches the settings table or the API response (#368).
			ct, nonce, err := s.Cipher.EncryptAAD(v, k+"|"+user.OrgID.String())
			if err != nil {
				s.internalError(c, err)
				return
			}
			v = "enc1:" + base64.StdEncoding.EncodeToString(ct) + ":" + base64.StdEncoding.EncodeToString(nonce)
		}
		if err := s.Store.PutOrgSetting(c.Request.Context(), user.OrgID, k, v); err != nil {
			s.internalError(c, err)
			return
		}
		v = auditSettingValue(k, v)
		s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "settings."+k, v)
	}
	delete(writes, "notify_secret") // never echo the credential back
	delete(writes, "agent_webhook_secret")
	c.JSON(http.StatusOK, writes)
}

// auditSettingValue redacts secret-bearing settings before they are written
// to the audit log — the audit trail (and its JSONL export) must not become
// a credential store.
func auditSettingValue(k, v string) string {
	lk := strings.ToLower(k)
	if strings.Contains(lk, "secret") || strings.Contains(lk, "token") || strings.Contains(lk, "password") {
		return "(redacted)"
	}
	return v
}

func (s *Server) getProjectSettings(c *gin.Context) {
	user, _ := currentUser(c)
	p, err := s.Store.Project(c.Request.Context(), user.OrgID, c.Param("project"))
	if err != nil {
		s.internalError(c, err)
		return
	}
	raw, err := s.Store.ProjectSettings(c.Request.Context(), p.ID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"settings":                 raw,
		"self_heal":                settingsValue(raw, "self_heal", "inherit"),
		"fork_gate":                settingsValue(raw, "fork_gate", "off"),
		"pr_trust":                 settingsValue(raw, "pr_trust", "off"),
		"flaky_quarantine":         settingsValue(raw, "flaky_quarantine", "off"),
		"auto_concurrency":         settingsValue(raw, "auto_concurrency", "inherit"),
		"auto_split":               settingsValue(raw, "auto_split", "off"),
		"icon_path":                settingsValue(raw, "icon_path", ""),
		"notify_url":               settingsValue(raw, "notify_url", ""),
		"artifact_quota_mb":        settingsValue(raw, "artifact_quota_mb", "0"),
		"artifact_bytes":           s.projectArtifactBytes(c, p.ID),
		"max_concurrent_jobs":      settingsValue(raw, "max_concurrent_jobs", "0"),
		"max_transient_retries":    settingsValue(raw, "max_transient_retries", "inherit"),
		"prime_workflow":           settingsValue(raw, "prime_workflow", ""),
		"prime_auto":               settingsValue(raw, "prime_auto", "off"),
		"on_pr_close":              settingsValue(raw, "on_pr_close", ""),
		"agent_webhook_url":        settingsValue(raw, "agent_webhook_url", ""),
		"agent_webhook_secret_set": settingsValue(raw, "agent_webhook_secret", "") != "",
	})
}

func (s *Server) projectArtifactBytes(c *gin.Context, projectID uuid.UUID) int64 {
	total, err := s.Store.ArtifactBytesForProject(c.Request.Context(), projectID)
	if err != nil {
		return 0
	}
	return total
}

// projectIcon serves the project's configured icon from its local checkout.
// GitHub-connected projects resolve their icon client-side via
// raw.githubusercontent.com; this endpoint only covers local_path sources.
func (s *Server) projectIcon(c *gin.Context) {
	user, _ := currentUser(c)
	p, err := s.Store.Project(c.Request.Context(), user.OrgID, c.Param("project"))
	if err != nil {
		s.internalError(c, err)
		return
	}
	raw, err := s.Store.ProjectSettings(c.Request.Context(), p.ID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	rel := settingsValue(raw, "icon_path", "")
	if rel == "" || p.LocalPath == "" {
		c.Status(http.StatusNotFound)
		return
	}
	full := filepath.Join(p.LocalPath, filepath.Clean("/"+rel))
	if !strings.HasPrefix(full, filepath.Clean(p.LocalPath)+string(os.PathSeparator)) {
		fail(c, http.StatusBadRequest, "invalid_body", "icon escapes the project path")
		return
	}
	switch strings.ToLower(filepath.Ext(full)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".ico", ".avif":
	default:
		fail(c, http.StatusBadRequest, "invalid_body", "icon must be an image file")
		return
	}
	c.Header("Cache-Control", "private, max-age=300")
	c.File(full)
}

func validForkGate(v string) bool {
	switch v {
	case "off", "all", "first-time":
		return true
	}
	return false
}

func (s *Server) putProjectSettings(c *gin.Context) {
	user, _ := currentUser(c)
	p, err := s.Store.Project(c.Request.Context(), user.OrgID, c.Param("project"))
	if err != nil {
		s.internalError(c, err)
		return
	}
	var req settingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", "invalid JSON body")
		return
	}
	if req.SelfHeal == "" && req.ForkGate == "" && req.PrTrust == "" && req.FlakyQuarantine == "" && req.AutoConcurrency == "" && req.AutoSplit == "" && req.IconPath == nil && req.NotifyURL == nil && req.ArtifactQuotaMB == nil && req.MaxConcurrentJobs == nil && req.MaxTransientRetries == nil && req.PrimeWorkflow == nil && req.PrimeAuto == "" && req.OnPRClose == nil && req.AgentWebhookURL == nil && req.AgentWebhookSecret == nil {
		fail(c, http.StatusBadRequest, "invalid_body", "self_heal, fork_gate, pr_trust, flaky_quarantine, auto_concurrency, auto_split, icon_path, notify_url, artifact_quota_mb, max_concurrent_jobs, max_transient_retries, prime_workflow, prime_auto or on_pr_close is required")
		return
	}
	writes := map[string]string{}
	if req.SelfHeal != "" {
		if !validSelfHeal(req.SelfHeal, true) {
			fail(c, http.StatusBadRequest, "invalid_body", "self_heal must be off, auto, approve or inherit")
			return
		}
		value := req.SelfHeal
		if value == "inherit" {
			value = "" // deleting the key falls back to the org setting
		}
		writes["self_heal"] = value
	}
	if req.ForkGate != "" {
		if !validForkGate(req.ForkGate) {
			fail(c, http.StatusBadRequest, "invalid_body", "fork_gate must be off, all or first-time")
			return
		}
		if req.ForkGate == "off" {
			writes["fork_gate"] = "" // deleting the key restores the default
		} else {
			writes["fork_gate"] = req.ForkGate
		}
	}
	if req.PrTrust != "" {
		if req.PrTrust != "off" && req.PrTrust != "trusted" {
			fail(c, http.StatusBadRequest, "invalid_body", "pr_trust must be off or trusted")
			return
		}
		writes["pr_trust"] = req.PrTrust // "off" restores the sandboxed default
	}
	if req.FlakyQuarantine != "" {
		if req.FlakyQuarantine != "off" && req.FlakyQuarantine != "on" {
			fail(c, http.StatusBadRequest, "invalid_body", "flaky_quarantine must be off or on")
			return
		}
		if req.FlakyQuarantine == "off" {
			writes["flaky_quarantine"] = "" // opt-in default is off; clear the key
		} else {
			writes["flaky_quarantine"] = "on"
		}
	}
	if req.AutoSplit != "" {
		if req.AutoSplit != "off" && req.AutoSplit != "on" {
			fail(c, http.StatusBadRequest, "invalid_body", "auto_split must be off or on")
			return
		}
		if req.AutoSplit == "off" {
			writes["auto_split"] = ""
		} else {
			writes["auto_split"] = "on"
		}
	}
	if req.AutoConcurrency != "" {
		if req.AutoConcurrency != "inherit" && req.AutoConcurrency != "on" && req.AutoConcurrency != "off" {
			fail(c, http.StatusBadRequest, "invalid_body", "auto_concurrency must be inherit, on or off")
			return
		}
		v := req.AutoConcurrency
		if v == "inherit" {
			v = ""
		}
		writes["auto_concurrency"] = v
	}
	if req.IconPath != nil {
		v := *req.IconPath
		if len(v) > 200 || strings.Contains(v, "..") || strings.HasPrefix(v, "/") || strings.ContainsAny(v, "\x00\\") {
			fail(c, http.StatusBadRequest, "invalid_body", "icon_path must be a repo-relative path")
			return
		}
		writes["icon_path"] = v // empty string clears the icon
	}
	if req.NotifyURL != nil {
		v := strings.TrimSpace(*req.NotifyURL)
		if v != "" && v != "off" && !strings.HasPrefix(v, "https://") && !strings.HasPrefix(v, "http://") {
			fail(c, http.StatusBadRequest, "invalid_body", "notify_url must be an http(s) URL, off, or empty to inherit the org webhook")
			return
		}
		if v != "" && v != "off" && !notifyURLHostSafe(v) {
			fail(c, http.StatusBadRequest, "invalid_body", "notify_url must not target a private or loopback address")
			return
		}
		writes["notify_url"] = v
	}
	if req.AgentWebhookURL != nil {
		v := strings.TrimSpace(*req.AgentWebhookURL)
		if v != "" && v != "off" && !strings.HasPrefix(v, "https://") && !strings.HasPrefix(v, "http://") {
			fail(c, http.StatusBadRequest, "invalid_body", "agent_webhook_url must be an http(s) URL, off, or empty to inherit the org webhook")
			return
		}
		if v != "" && v != "off" && !notifyURLHostSafe(v) {
			fail(c, http.StatusBadRequest, "invalid_body", "agent_webhook_url must not target a private or loopback address")
			return
		}
		writes["agent_webhook_url"] = v
	}
	if req.AgentWebhookSecret != nil {
		writes["agent_webhook_secret"] = *req.AgentWebhookSecret
	}
	if req.ArtifactQuotaMB != nil {
		if *req.ArtifactQuotaMB < 0 {
			fail(c, http.StatusBadRequest, "invalid_body", "artifact_quota_mb must be >= 0 (0 disables the quota)")
			return
		}
		writes["artifact_quota_mb"] = strconv.FormatInt(*req.ArtifactQuotaMB, 10)
	}
	if req.MaxConcurrentJobs != nil {
		if *req.MaxConcurrentJobs < 0 {
			fail(c, http.StatusBadRequest, "invalid_body", "max_concurrent_jobs must be >= 0 (0 disables the quota)")
			return
		}
		writes["max_concurrent_jobs"] = strconv.FormatInt(*req.MaxConcurrentJobs, 10)
	}
	if req.MaxTransientRetries != nil {
		v := *req.MaxTransientRetries
		if v != "inherit" && !validMaxTransientRetries(v) {
			fail(c, http.StatusBadRequest, "invalid_body", "max_transient_retries must be a number between 0 and 10, or inherit")
			return
		}
		if v == "inherit" {
			v = "" // deleting the key falls back to the org setting
		}
		writes["max_transient_retries"] = v
	}
	if req.PrimeWorkflow != nil {
		v := strings.TrimSpace(*req.PrimeWorkflow)
		if v != "" {
			wfs, werr := s.Store.Workflows(c.Request.Context(), p.ID)
			if werr != nil {
				s.internalError(c, werr)
				return
			}
			found := false
			for _, w := range wfs {
				if w.Path == v {
					found = true
					break
				}
			}
			if !found {
				fail(c, http.StatusBadRequest, "invalid_body", "prime_workflow must be a synced workflow path in this project")
				return
			}
		}
		writes["prime_workflow"] = v // empty string clears the prime workflow
	}
	if req.PrimeAuto != "" {
		if req.PrimeAuto != "on" && req.PrimeAuto != "off" {
			fail(c, http.StatusBadRequest, "invalid_body", "prime_auto must be on or off")
			return
		}
		writes["prime_auto"] = req.PrimeAuto
	}
	if req.OnPRClose != nil {
		v := strings.TrimSpace(*req.OnPRClose)
		if v != "" {
			wfs, werr := s.Store.Workflows(c.Request.Context(), p.ID)
			if werr != nil {
				s.internalError(c, werr)
				return
			}
			found := false
			for _, w := range wfs {
				if w.Path == v || w.Name == v {
					found = true
					break
				}
			}
			if !found {
				fail(c, http.StatusBadRequest, "invalid_body", "on_pr_close must be a synced workflow path or name in this project")
				return
			}
		}
		writes["on_pr_close"] = v
	}
	for k, v := range writes {
		if k == "agent_webhook_secret" && v != "" {
			ct, nonce, err := s.Cipher.EncryptAAD(v, "agent_webhook_secret|project|"+p.ID.String())
			if err != nil {
				s.internalError(c, err)
				return
			}
			v = "enc1:" + base64.StdEncoding.EncodeToString(ct) + ":" + base64.StdEncoding.EncodeToString(nonce)
		}
		if err := s.Store.PutProjectSetting(c.Request.Context(), p.ID, k, v); err != nil {
			s.internalError(c, err)
			return
		}
		v = auditSettingValue(k, v)
		s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "settings."+k, p.Slug+"="+v)
	}
	resp := map[string]string{}
	if _, ok := writes["self_heal"]; ok {
		resp["self_heal"] = req.SelfHeal
	}
	if _, ok := writes["fork_gate"]; ok {
		resp["fork_gate"] = req.ForkGate
	}
	if _, ok := writes["pr_trust"]; ok {
		resp["pr_trust"] = req.PrTrust
	}
	if _, ok := writes["flaky_quarantine"]; ok {
		resp["flaky_quarantine"] = req.FlakyQuarantine
	}
	if _, ok := writes["auto_concurrency"]; ok {
		resp["auto_concurrency"] = req.AutoConcurrency
	}
	if _, ok := writes["auto_split"]; ok {
		resp["auto_split"] = req.AutoSplit
	}
	if _, ok := writes["max_concurrent_jobs"]; ok {
		resp["max_concurrent_jobs"] = strconv.FormatInt(*req.MaxConcurrentJobs, 10)
	}
	if _, ok := writes["max_transient_retries"]; ok {
		resp["max_transient_retries"] = *req.MaxTransientRetries
	}
	if _, ok := writes["prime_workflow"]; ok {
		resp["prime_workflow"] = *req.PrimeWorkflow
	}
	if _, ok := writes["prime_auto"]; ok {
		resp["prime_auto"] = req.PrimeAuto
	}
	if _, ok := writes["on_pr_close"]; ok {
		resp["on_pr_close"] = strings.TrimSpace(*req.OnPRClose)
	}
	c.JSON(http.StatusOK, resp)
}

func settingsValue(raw json.RawMessage, key, def string) string {
	var m map[string]string
	if json.Unmarshal(raw, &m) != nil {
		return def
	}
	if m[key] == "" {
		return def
	}
	return m[key]
}

// approveRemediation flips a step's proposal to approved and requeues the job.
// The retried job receives the fix commands in its claim payload; the runner
// applies them before the step. Audit-logged; no secrets are involved.
func (s *Server) approveRemediation(c *gin.Context) {
	user, _ := currentUser(c)
	jobID, ok := s.jobIDParam(c)
	if !ok {
		return
	}
	var req struct {
		Step int `json:"step"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Step <= 0 {
		fail(c, http.StatusBadRequest, "invalid_body", "step number is required")
		return
	}
	fix, err := s.Store.ApproveRemediation(c.Request.Context(), user.OrgID, jobID, req.Step)
	if err != nil {
		if strings.Contains(err.Error(), "no remediation proposal") {
			fail(c, http.StatusNotFound, "no_proposal", err.Error())
			return
		}
		if strings.Contains(err.Error(), "in progress") || strings.Contains(err.Error(), "already finished") {
			fail(c, http.StatusConflict, "job_running", err.Error())
			return
		}
		s.internalError(c, err)
		return
	}
	s.Store.AuditMeta(c.Request.Context(), user.OrgID, &user.ID, "remediation.approve",
		fmt.Sprintf("job %s step %d", jobID, req.Step), map[string]any{"fix": fix})
	c.JSON(http.StatusOK, gin.H{"ok": true, "requeued": true})
}

// dismissRemediation withdraws a fix proposal without approving it — the row
// leaves the attention feed and the diagnosis stays on the step.
func (s *Server) dismissRemediation(c *gin.Context) {
	user, _ := currentUser(c)
	jobID, ok := s.jobIDParam(c)
	if !ok {
		return
	}
	var req struct {
		Step int `json:"step"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Step <= 0 {
		fail(c, http.StatusBadRequest, "invalid_body", "step number is required")
		return
	}
	if err := s.Store.DismissRemediation(c.Request.Context(), user.OrgID, jobID, req.Step); err != nil {
		if strings.Contains(err.Error(), "no remediation proposal") {
			fail(c, http.StatusNotFound, "no_proposal", err.Error())
			return
		}
		s.internalError(c, err)
		return
	}
	s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "remediation.dismiss",
		fmt.Sprintf("job %s step %d", jobID, req.Step))
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// uuidPtr renders a scope id for AAD context; nil scopes become "-".
func uuidPtr(id *uuid.UUID) string {
	if id == nil {
		return "-"
	}
	return id.String()
}

// secretAAD is the authenticated-data string putSecret binds each secret
// ciphertext to; decryption recomputes it from the row's own scope fields.
func secretAAD(sec store.Secret) string {
	return fmt.Sprintf("secret|%s|%s|%s|%s", sec.OrgID,
		uuidPtr(sec.ProjectID), uuidPtr(sec.EnvironmentID), sec.Name)
}

func secretSummaries(rows []store.Secret) []gin.H {
	out := make([]gin.H, 0, len(rows))
	for _, r := range rows {
		out = append(out, gin.H{
			"id": r.ID, "name": r.Name, "project_id": r.ProjectID, "environment_id": r.EnvironmentID,
			"created_at": r.CreatedAt, "updated_at": r.UpdatedAt,
		})
	}
	return out
}

func (s *Server) putSecret(c *gin.Context) {
	user, _ := currentUser(c)
	name := strings.TrimSpace(c.Param("name"))
	if name == "" || strings.ContainsAny(name, " =") {
		fail(c, http.StatusBadRequest, "invalid_name", "secret name must not contain spaces or '='")
		return
	}
	projectID, envID, ok := s.secretScope(c)
	if !ok {
		return
	}
	var req struct {
		Value string `json:"value"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Value == "" {
		fail(c, http.StatusBadRequest, "invalid_body", "secret value is required")
		return
	}
	// AAD binds the ciphertext to this org/project/environment/name so a
	// row copied between scopes fails to decrypt (#368).
	aad := fmt.Sprintf("secret|%s|%s|%s|%s", user.OrgID,
		uuidPtr(projectID), uuidPtr(envID), name)
	ct, nonce, err := s.Cipher.EncryptAAD(req.Value, aad)
	if err != nil {
		s.internalError(c, err)
		return
	}
	if err := s.Store.UpsertSecret(c.Request.Context(), user.OrgID, projectID, envID, name, ct, nonce); err != nil {
		s.internalError(c, err)
		return
	}
	s.invalidateMaskers()
	s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "secret.write", name)
	c.Status(http.StatusNoContent)
}

func (s *Server) deleteSecret(c *gin.Context) {
	user, _ := currentUser(c)
	name := c.Param("name")
	projectID, envID, ok := s.secretScope(c)
	if !ok {
		return
	}
	rows, err := s.Store.Secrets(c.Request.Context(), user.OrgID, projectID, envID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	for _, r := range rows {
		if r.Name == name {
			if err := s.Store.DeleteSecret(c.Request.Context(), user.OrgID, r.ID); err != nil {
				s.internalError(c, err)
				return
			}
			s.invalidateMaskers()
			s.Store.Audit(c.Request.Context(), user.OrgID, &user.ID, "secret.delete", name)
			c.Status(http.StatusNoContent)
			return
		}
	}
	fail(c, http.StatusNotFound, "not_found", "secret not found")
}
