package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/telemetry"
)

// agentEvent is one signed SSE event fanned out to connected agents.
type agentEvent struct {
	Event string
	Data  []byte
}

// eventHub is the in-process fan-out for GET /api/v1/events/stream, keyed by
// org. Subscribers get a bounded buffer; a slow client skips events rather
// than blocking the finishing runner request.
type eventHub struct {
	mu   sync.Mutex
	subs map[uuid.UUID]map[chan agentEvent]struct{}
}

func newEventHub() *eventHub {
	return &eventHub{subs: map[uuid.UUID]map[chan agentEvent]struct{}{}}
}

func (h *eventHub) subscribe(orgID uuid.UUID) (<-chan agentEvent, func()) {
	ch := make(chan agentEvent, 16)
	h.mu.Lock()
	if h.subs[orgID] == nil {
		h.subs[orgID] = map[chan agentEvent]struct{}{}
	}
	h.subs[orgID][ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs[orgID], ch)
		if len(h.subs[orgID]) == 0 {
			delete(h.subs, orgID)
		}
		h.mu.Unlock()
	}
}

func (h *eventHub) publish(orgID uuid.UUID, ev agentEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs[orgID] {
		select {
		case ch <- ev:
		default: // slow consumer: drop rather than stall the dispatcher
		}
	}
}

func (h *eventHub) subscriberCount(orgID uuid.UUID) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[orgID])
}

func (s *Server) agentEventHub() *eventHub {
	s.agentHubMu.Lock()
	defer s.agentHubMu.Unlock()
	if s.agentEvents == nil {
		s.agentEvents = newEventHub()
	}
	return s.agentEvents
}

// eventsStream is the authenticated SSE bus for agent events (R8.1). The
// connection stays open until the client disconnects, emitting a keepalive
// comment every 15s so proxies do not time it out.
func (s *Server) eventsStream(c *gin.Context) {
	user, _ := currentUser(c)
	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		fail(c, http.StatusInternalServerError, "streaming_unsupported", "streaming is not supported by this server")
		return
	}
	h := c.Writer.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	if c.Query("once") == "1" {
		// Connectivity/preflight probe: headers + one SSE comment, then close.
		// Still authenticated and still org-scoped (no events are leaked).
		c.Status(http.StatusOK)
		_, _ = fmt.Fprint(c.Writer, ": connected\n\n")
		flusher.Flush()
		return
	}
	ch, unsub := s.agentEventHub().subscribe(user.OrgID)
	defer unsub()
	c.Status(http.StatusOK)
	flusher.Flush()

	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	ctx := c.Request.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if _, err := fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", ev.Event, ev.Data); err != nil {
				return
			}
			flusher.Flush()
		case <-ping.C:
			if _, err := fmt.Fprint(c.Writer, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// decryptSettingValue decrypts an "enc1:<ct>:<nonce>" settings value bound to
// aad. Plaintext legacy values pass through unchanged.
func (s *Server) decryptSettingValue(raw, aad string) string {
	v := strings.TrimSpace(raw)
	if !strings.HasPrefix(v, "enc1:") {
		return v
	}
	if s.Cipher == nil {
		return ""
	}
	parts := strings.SplitN(v, ":", 3)
	if len(parts) != 3 {
		return ""
	}
	ct, err1 := base64.StdEncoding.DecodeString(parts[1])
	nonce, err2 := base64.StdEncoding.DecodeString(parts[2])
	if err1 != nil || err2 != nil {
		return ""
	}
	dec, err := s.Cipher.DecryptAAD(ct, nonce, aad)
	if err != nil {
		return ""
	}
	return dec
}

// agentWebhookConfig resolves the live agent_webhook_url/secret: project
// override first, then the org setting. Empty or "off" disables the webhook.
func (s *Server) agentWebhookConfig(ctx context.Context, p store.Project, orgRaw json.RawMessage) (url, secret string) {
	projRaw, _ := s.Store.ProjectSettings(ctx, p.ID)
	url = strings.TrimSpace(settingsValue(projRaw, "agent_webhook_url", ""))
	if url == "off" {
		return "", ""
	}
	if url != "" {
		secret = s.decryptSettingValue(settingsValue(projRaw, "agent_webhook_secret", ""),
			"agent_webhook_secret|project|"+p.ID.String())
		if secret == "" {
			secret = s.decryptSettingValue(settingsValue(orgRaw, "agent_webhook_secret", ""),
				"agent_webhook_secret|"+p.OrgID.String())
		}
		return url, secret
	}
	url = strings.TrimSpace(settingsValue(orgRaw, "agent_webhook_url", ""))
	if url == "" || url == "off" {
		return "", ""
	}
	secret = s.decryptSettingValue(settingsValue(orgRaw, "agent_webhook_secret", ""),
		"agent_webhook_secret|"+p.OrgID.String())
	return url, secret
}

// dispatchActionableFailure emits ci.failure.actionable for failures that a
// coding agent can actually fix: a non-retryable code/config verdict. Transient
// flake/infra failures and still-retrying jobs are suppressed. The event is
// published on the org's SSE bus and, when configured, POSTed to the signed
// agent webhook.
func (s *Server) dispatchActionableFailure(ctx context.Context, run store.Run, state string) {
	if run.Conclusion != "failure" && state != "failure" {
		return
	}
	project, err := s.Store.ProjectByID(ctx, run.ProjectID)
	if err != nil {
		return
	}
	jobs, err := s.Store.JobsForRun(ctx, run.ID)
	if err != nil {
		return
	}
	verdict := mcpVerdict(jobs, run.Classification)
	class, _ := verdict["class"].(string)
	retryable, _ := verdict["retryable"].(bool)
	if retryable || (class != "code" && class != "config") {
		return
	}
	orgRaw, err := s.Store.OrgSettings(ctx, project.OrgID)
	if err != nil {
		return
	}
	bundle, err := s.mcpDiagnoseRun(ctx, store.User{OrgID: project.OrgID}, run.ID, 4096, 5, 16384)
	if err != nil {
		return
	}
	payload := map[string]any{
		"event":        "ci.failure.actionable",
		"run_id":       run.ID,
		"project":      project.Slug,
		"project_id":   project.ID,
		"verdict":      verdict,
		"bundle":       bundle,
		"generated_at": time.Now().UTC().Format(time.RFC3339),
	}
	sseData, err := json.Marshal(payload)
	if err != nil {
		return
	}
	s.agentEventHub().publish(project.OrgID, agentEvent{Event: "ci.failure.actionable", Data: sseData})
	url, secret := s.agentWebhookConfig(ctx, project, orgRaw)
	if url == "" {
		return
	}
	webhookData := sseData
	if settingsValue(orgRaw, "agent_auto_token", "off") == "on" {
		if token := s.mintCIFixerToken(ctx, project, run); token != "" {
			payload["agent_token"] = token
			payload["agent_token_expires_in_minutes"] = 60
			payload["agent_token_profile"] = "ci-fixer"
			if b, merr := json.Marshal(payload); merr == nil {
				webhookData = b
			}
		}
	}
	if err := s.sendAgentWebhook(ctx, url, secret, webhookData); err != nil && s.Log != nil {
		s.Log.Warn("agent webhook delivery failed", zap.String("run", run.ID.String()), zap.Error(err))
	}
}

// mintCIFixerToken auto-mints a short-TTL PR-scoped MCP token owned by an org
// member. It only fires for pull-request failures (a PR-scoped token has no
// meaning without a PR number).
func (s *Server) mintCIFixerToken(ctx context.Context, p store.Project, run store.Run) string {
	pr := runPR(run)
	if pr <= 0 {
		return ""
	}
	owner, err := s.Store.OrgOwnerUserID(ctx, p.OrgID)
	if err != nil {
		return ""
	}
	token, hash, err := auth.NewToken(auth.APIPrefix)
	if err != nil {
		return ""
	}
	expires := time.Now().Add(60 * time.Minute)
	name := "ci-fixer-" + run.ID.String()[:8]
	if _, err := s.Store.CreatePRToken(ctx, owner, name, auth.TokenPrefix(token), hash,
		[]string{"read", "write"}, &expires, []string{p.Slug}, pr); err != nil {
		if s.Log != nil {
			s.Log.Warn("mint ci-fixer token", zap.Error(err))
		}
		return ""
	}
	s.Store.AuditMeta(ctx, p.OrgID, &owner, "token.create", name, map[string]any{
		"profile": "ci-fixer", "projects": []string{p.Slug}, "pull_request": pr, "run_id": run.ID.String(),
	})
	return token
}

// sendAgentWebhook signs and POSTs one agent event. A non-empty secret adds
// X-Kern-Signature: sha256=<hmac> over the raw JSON body.
func (s *Server) sendAgentWebhook(ctx context.Context, url, secret string, payload []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Kern-Event", "ci.failure.actionable")
	if secret != "" {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(payload)
		req.Header.Set("X-Kern-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	resp, err := notifyHTTPClient.Do(req)
	if err != nil {
		telemetry.IncNotify("error")
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		telemetry.IncNotify("error")
		return fmt.Errorf("agent webhook http %d", resp.StatusCode)
	}
	telemetry.IncNotify("sent")
	return nil
}
