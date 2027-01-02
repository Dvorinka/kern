package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base32"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"go.uber.org/zap"
	"golang.org/x/net/websocket"

	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/store"
)

const (
	previewTTL         = 24 * time.Hour
	previewControlGo   = 'G'
	previewControlOK   = 'O'
	previewTakeTimeout = 20 * time.Second
)

// previewHub owns runner-initiated websocket conns until a browser request
// needs one. The conn is a byte-stream transport: after a tiny control
// handshake it is handed to httputil as if it were a TCP connection.
type previewHub struct {
	mu     sync.Mutex
	pools  map[uuid.UUID]*previewTunnelPool
	closed map[uuid.UUID]time.Time
}

type previewTunnelPool struct {
	idle []*trackedPreviewConn
	all  map[*trackedPreviewConn]struct{}
}

type trackedPreviewConn struct {
	net.Conn
	done    chan struct{}
	once    sync.Once
	onClose func(*trackedPreviewConn)
}

func (c *trackedPreviewConn) Close() error {
	var err error
	c.once.Do(func() {
		err = c.Conn.Close()
		close(c.done)
		if c.onClose != nil {
			c.onClose(c)
		}
	})
	return err
}

func newPreviewHub() *previewHub {
	return &previewHub{pools: map[uuid.UUID]*previewTunnelPool{}, closed: map[uuid.UUID]time.Time{}}
}

func (h *previewHub) add(id uuid.UUID, conn *trackedPreviewConn) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, closed := h.closed[id]; closed {
		return false
	}
	pool := h.pools[id]
	if pool == nil {
		pool = &previewTunnelPool{all: map[*trackedPreviewConn]struct{}{}}
		h.pools[id] = pool
	}
	pool.all[conn] = struct{}{}
	pool.idle = append(pool.idle, conn)
	return true
}

func (h *previewHub) remove(id uuid.UUID, conn *trackedPreviewConn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	pool := h.pools[id]
	if pool == nil {
		return
	}
	delete(pool.all, conn)
	for i, c := range pool.idle {
		if c == conn {
			pool.idle = append(pool.idle[:i], pool.idle[i+1:]...)
			break
		}
	}
	if len(pool.all) == 0 {
		delete(h.pools, id)
	}
}

func (h *previewHub) close(id uuid.UUID) {
	now := time.Now()
	h.mu.Lock()
	for cid, closedAt := range h.closed {
		if now.Sub(closedAt) > previewTTL {
			delete(h.closed, cid)
		}
	}
	if _, closed := h.closed[id]; closed {
		h.mu.Unlock()
		return
	}
	h.closed[id] = now
	pool := h.pools[id]
	conns := make([]*trackedPreviewConn, 0)
	if pool != nil {
		for conn := range pool.all {
			conns = append(conns, conn)
		}
		delete(h.pools, id)
	}
	h.mu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
	}
}

// closeAll drops every pooled tunnel during control-plane shutdown. Without
// this the websocket handlers look like in-flight requests and force the full
// HTTP graceful-shutdown timeout even when no browser is using them.
func (h *previewHub) closeAll() {
	h.mu.Lock()
	ids := make([]uuid.UUID, 0, len(h.pools))
	for id := range h.pools {
		ids = append(ids, id)
	}
	h.mu.Unlock()
	for _, id := range ids {
		h.close(id)
	}
}

// ClosePreviews releases pooled runner tunnels; used only at process shutdown.
func (s *Server) ClosePreviews() {
	if s != nil && s.previews != nil {
		s.previews.closeAll()
	}
}

// take returns a conn that proved itself with the runner-side control
// handshake. Stale pooled connections are discarded and the next one tried.
// Browsers open assets in small parallel bursts, so brief saturation waits
// instead of turning every seventh request into a spurious 502.
func (h *previewHub) take(ctx context.Context, id uuid.UUID) net.Conn {
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	for {
		h.mu.Lock()
		if _, closed := h.closed[id]; closed {
			h.mu.Unlock()
			return nil
		}
		pool := h.pools[id]
		var conn *trackedPreviewConn
		if pool != nil && len(pool.idle) > 0 {
			conn = pool.idle[len(pool.idle)-1]
			pool.idle = pool.idle[:len(pool.idle)-1]
		}
		h.mu.Unlock()

		if conn != nil {
			if previewHandshake(conn) == nil {
				return conn
			}
			_ = conn.Close()
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-deadline.C:
			return nil
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func previewHandshake(conn net.Conn) error {
	_ = conn.SetDeadline(time.Now().Add(previewTakeTimeout))
	if _, err := conn.Write([]byte{previewControlGo}); err != nil {
		return err
	}
	buf := []byte{0}
	if _, err := conn.Read(buf); err != nil {
		return err
	}
	if buf[0] != previewControlOK {
		return fmt.Errorf("preview tunnel refused assignment")
	}
	return conn.SetDeadline(time.Time{})
}

type previewURLConfig struct {
	base         *url.URL
	hostTemplate string // hostname template without port; contains {token} in wildcard mode
	hostPort     string
	hostToken    bool
}

func rawURLHost(raw string) string {
	rest := raw
	if i := strings.Index(rest, "://"); i >= 0 {
		rest = rest[i+3:]
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	return rest
}

func previewBaseURL(raw string) (previewURLConfig, error) {
	var cfg previewURLConfig
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		return cfg, fmt.Errorf("KERN_PREVIEW_URL is not configured")
	}
	if strings.Count(raw, "{token}") > 1 || (strings.Contains(raw, "{token}") && !strings.Contains(rawURLHost(raw), "{token}")) {
		return cfg, fmt.Errorf("KERN_PREVIEW_URL may contain {token} once, in the hostname")
	}
	cfg.hostToken = strings.Contains(raw, "{token}")
	parseRaw := strings.Replace(raw, "{token}", "token", 1)
	u, err := url.Parse(parseRaw)
	if err != nil || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" {
		return cfg, fmt.Errorf("KERN_PREVIEW_URL must be an absolute http(s) URL")
	}
	if u.Path != "" && u.Path != "/" {
		return cfg, fmt.Errorf("KERN_PREVIEW_URL must not contain a path")
	}
	cfg.base = u
	if !cfg.hostToken {
		return cfg, nil
	}
	hostTemplate := strings.ToLower(rawURLHost(raw))
	cfg.hostPort = u.Port()
	if cfg.hostPort != "" {
		suffix := ":" + cfg.hostPort
		if !strings.HasSuffix(hostTemplate, suffix) {
			return cfg, fmt.Errorf("KERN_PREVIEW_URL host template is invalid")
		}
		hostTemplate = strings.TrimSuffix(hostTemplate, suffix)
	}
	if !strings.HasPrefix(hostTemplate, "{token}.") {
		return cfg, fmt.Errorf("KERN_PREVIEW_URL wildcard token must be the whole first DNS label")
	}
	parts := strings.Split(hostTemplate, "{token}")
	if len(parts) != 2 || strings.Contains(parts[0]+parts[1], "{") || strings.Contains(parts[0]+parts[1], "}") {
		return cfg, fmt.Errorf("KERN_PREVIEW_URL host template is invalid")
	}
	cfg.hostTemplate = hostTemplate
	return cfg, nil
}

func sameHost(a, b *url.URL) bool {
	return strings.EqualFold(a.Hostname(), b.Hostname())
}

func splitHostPortLoose(host string) (name, port string) {
	if h, p, err := net.SplitHostPort(host); err == nil {
		return h, p
	}
	if strings.Count(host, ":") == 1 {
		i := strings.LastIndex(host, ":")
		if p := host[i+1:]; p != "" {
			allDigits := true
			for _, r := range p {
				if r < '0' || r > '9' {
					allDigits = false
					break
				}
			}
			if allDigits {
				return host[:i], p
			}
		}
	}
	return host, ""
}

func requestHostMatches(host string, base *url.URL) bool {
	name, port := splitHostPortLoose(host)
	if base.Port() != "" && port != base.Port() {
		return false
	}
	return strings.EqualFold(name, base.Hostname())
}

func validPreviewToken(token string) bool {
	if len(token) != 32 && len(token) != 52 {
		return false
	}
	for _, r := range token {
		if (r < 'a' || r > 'z') && (r < '2' || r > '7') {
			return false
		}
	}
	return true
}

// tokenFromHost extracts the lowercase base32 capability token from a
// wildcard preview hostname. DNS is case-insensitive, so host tokens use
// base32 rather than KERN's mixed-case base64url API-token encoding.
func (cfg previewURLConfig) tokenFromHost(host string) (string, bool) {
	name, ok := cfg.hostTemplateMatch(host)
	if !ok {
		return "", false
	}
	parts := strings.SplitN(cfg.hostTemplate, "{token}", 2)
	token := strings.TrimSuffix(strings.TrimPrefix(name, parts[0]), parts[1])
	return token, validPreviewToken(token)
}

// hostTemplateMatch reports whether host sits under the configured wildcard
// surface, even when the middle is not a valid token. The middleware uses this
// broader test so foo.preview.example.com can never fall through to the API.
func (cfg previewURLConfig) hostTemplateMatch(host string) (string, bool) {
	if !cfg.hostToken {
		return "", false
	}
	name, port := splitHostPortLoose(strings.ToLower(host))
	if cfg.hostPort != "" && port != cfg.hostPort {
		return "", false
	}
	parts := strings.SplitN(cfg.hostTemplate, "{token}", 2)
	if len(parts) != 2 || !strings.HasPrefix(name, parts[0]) || !strings.HasSuffix(name, parts[1]) {
		return "", false
	}
	return name, true
}

func (cfg previewURLConfig) matchesHost(host string) bool {
	if cfg.hostToken {
		_, ok := cfg.tokenFromHost(host)
		return ok
	}
	return requestHostMatches(host, cfg.base)
}

func (cfg previewURLConfig) matchesPreviewSurface(host string) bool {
	if cfg.hostToken {
		_, ok := cfg.hostTemplateMatch(host)
		return ok
	}
	return requestHostMatches(host, cfg.base)
}

func (cfg previewURLConfig) sharedURL(id uuid.UUID, token string) string {
	if cfg.hostToken {
		host := strings.Replace(cfg.hostTemplate, "{token}", token, 1)
		if cfg.hostPort != "" {
			host += ":" + cfg.hostPort
		}
		return cfg.base.Scheme + "://" + host + "/"
	}
	return fmt.Sprintf("%s/p/%s/%s/", strings.TrimRight(cfg.base.String(), "/"), id, token)
}

func (s *Server) previewURLBase() (previewURLConfig, error) {
	preview, err := previewBaseURL(s.Cfg.PreviewBaseURL)
	if err != nil {
		return previewURLConfig{}, err
	}
	public, err := url.Parse(s.Cfg.PublicBaseURL)
	if err != nil {
		return previewURLConfig{}, fmt.Errorf("KERN_PUBLIC_URL is invalid")
	}
	if preview.hostToken {
		if _, overlaps := preview.hostTemplateMatch(public.Host); overlaps {
			return previewURLConfig{}, fmt.Errorf("KERN_PREVIEW_URL wildcard overlaps KERN_PUBLIC_URL")
		}
	} else if sameHost(preview.base, public) {
		return previewURLConfig{}, fmt.Errorf("KERN_PREVIEW_URL must use a different host from KERN_PUBLIC_URL")
	}
	return preview, nil
}

// newPreviewToken uses 256 bits in lowercase base32 (52 chars): strong enough
// for a capability credential and safe as one DNS label in wildcard preview mode.
func newPreviewToken() (token, hash string, err error) {
	raw := make([]byte, 32)
	if _, err = rand.Read(raw); err != nil {
		return "", "", err
	}
	token = strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw))
	return token, auth.HashToken(token), nil
}

func (s *Server) isPreviewRequest(req *http.Request) bool {
	cfg, err := s.previewURLBase()
	if err != nil {
		return false
	}
	if cfg.hostToken {
		return cfg.matchesHost(req.Host)
	}
	return cfg.matchesHost(req.Host) && strings.HasPrefix(req.URL.Path, "/p/")
}

func previewJobStatusActive(status string) bool {
	switch status {
	case "waiting", "waiting_approval", "queued", "in_progress":
		return true
	default:
		return false
	}
}

// createPreviewWhenJobAppears waits briefly for run job rows. StartRun creates
// them synchronously in the normal path; the short poll covers transactional
// outbox/worker lag without making MCP callers understand that implementation.
func (s *Server) createPreviewWhenJobAppears(ctx context.Context, user store.User, runID uuid.UUID, port int) (string, error) {
	deadline := time.Now().Add(10 * time.Second)
	for {
		jobs, err := s.Store.JobsForRun(ctx, runID)
		if err != nil {
			return "", err
		}
		if len(jobs) == 1 {
			_, url, err := s.createPreviewForJob(ctx, user, jobs[0].ID, port)
			return url, err
		}
		if len(jobs) > 1 {
			return "", fmt.Errorf("run has %d jobs; expose is supported for the single-job generated workflow", len(jobs))
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("run has no job rows yet")
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

type createPreviewRequest struct {
	Port int `json:"port"`
}

// createPreviewForJob mints a capability URL for one port inside an active
// job. The URL is shown only to the creator; the database holds a hash.
func (s *Server) createPreviewForJob(ctx context.Context, user store.User, jobID uuid.UUID, port int) (store.Preview, string, error) {
	if port < 1 || port > 65535 {
		return store.Preview{}, "", &statusError{http.StatusBadRequest, "invalid_port", "port must be between 1 and 65535"}
	}
	base, err := s.previewURLBase()
	if err != nil {
		return store.Preview{}, "", &statusError{http.StatusServiceUnavailable, "previews_disabled", err.Error()}
	}
	job, err := s.Store.Job(ctx, jobID)
	if errors.Is(err, store.ErrNotFound) {
		return store.Preview{}, "", &statusError{http.StatusNotFound, "not_found", "job not found"}
	}
	if err != nil {
		return store.Preview{}, "", err
	}
	run, err := s.Store.Run(ctx, job.RunID)
	if err != nil {
		return store.Preview{}, "", err
	}
	if run.OrgID != user.OrgID {
		return store.Preview{}, "", &statusError{http.StatusNotFound, "not_found", "job not found"}
	}
	if !previewJobStatusActive(job.Status) {
		return store.Preview{}, "", &statusError{http.StatusConflict, "job_not_active", "previews require a waiting, queued or in-progress job"}
	}
	token, hash, err := newPreviewToken()
	if err != nil {
		return store.Preview{}, "", err
	}
	pv, err := s.Store.CreatePreview(ctx, user.OrgID, run.ProjectID, run.ID, job.ID, user.ID, port, hash, previewTTL)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return store.Preview{}, "", &statusError{http.StatusConflict, "preview_exists", "this job and port already have a preview"}
		}
		return store.Preview{}, "", err
	}
	sharedURL := base.sharedURL(pv.ID, token)
	if _, derr := s.Store.DeploymentForJob(ctx, job.ID); derr == nil {
		if err := s.Store.SetDeploymentPreviewURL(ctx, job.ID, sharedURL); err != nil && s.Log != nil {
			s.Log.Warn("record deployment preview url", zap.String("job", job.ID.String()), zap.Error(err))
		}
		s.reportDeployment(ctx, job.ID)
	}
	s.Store.AuditMeta(ctx, user.OrgID, &user.ID, "preview.create", job.ID.String(), map[string]any{
		"preview_id": pv.ID.String(), "port": port, "run_id": run.ID.String(),
	})
	return pv, sharedURL, nil
}

// createPreview is the REST form of createPreviewForJob.
func (s *Server) createPreview(c *gin.Context) {
	user, _ := currentUser(c)
	jobID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_id", "job id must be a uuid")
		return
	}
	var req createPreviewRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", "invalid preview body")
		return
	}
	ctx, cancel := contextWithTimeout(c, 10*time.Second)
	defer cancel()
	pv, url, err := s.createPreviewForJob(ctx, user, jobID, req.Port)
	if err != nil {
		s.writeErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{
		"preview": previewJSON(pv),
		"url":     url,
	})
}

func previewJSON(pv store.Preview) gin.H {
	return gin.H{
		"id": pv.ID, "job_id": pv.JobID, "run_id": pv.RunID, "port": pv.Port,
		"state": pv.State, "expires_at": pv.ExpiresAt, "last_seen_at": pv.LastSeenAt,
		"revoked_at": pv.RevokedAt, "created_at": pv.CreatedAt,
	}
}

func (s *Server) listPreviews(c *gin.Context) {
	user, _ := currentUser(c)
	jobID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_id", "job id must be a uuid")
		return
	}
	ctx, cancel := contextWithTimeout(c, 10*time.Second)
	defer cancel()
	job, err := s.Store.Job(ctx, jobID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	run, err := s.Store.Run(ctx, job.RunID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	if run.OrgID != user.OrgID {
		fail(c, http.StatusNotFound, "not_found", "job not found")
		return
	}
	rows, err := s.Store.PreviewsForJob(ctx, jobID)
	if err != nil {
		s.internalError(c, err)
		return
	}
	out := make([]gin.H, len(rows))
	for i, pv := range rows {
		out[i] = previewJSON(pv)
	}
	c.JSON(http.StatusOK, gin.H{"previews": out})
}

func (s *Server) revokePreview(c *gin.Context) {
	user, _ := currentUser(c)
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_id", "preview id must be a uuid")
		return
	}
	ctx, cancel := contextWithTimeout(c, 10*time.Second)
	defer cancel()
	ok, err := s.Store.RevokePreview(ctx, user.OrgID, id)
	if err != nil {
		s.internalError(c, err)
		return
	}
	if !ok {
		fail(c, http.StatusNotFound, "not_found", "preview not found")
		return
	}
	s.previews.close(id)
	s.Store.Audit(ctx, user.OrgID, &user.ID, "preview.revoke", id.String())
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// previewTunnel is the runner-owned reverse channel. The runner stays behind
// NAT; every byte-carrying connection is outbound from the runner to here.
func (s *Server) previewTunnel(c *gin.Context) {
	job, runner, ok := s.runnerJob(c)
	if !ok {
		return
	}
	previewID, err := uuid.Parse(c.Param("previewID"))
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_id", "preview id must be a uuid")
		return
	}
	ctx, cancel := contextWithTimeout(c, 10*time.Second)
	pv, err := s.Store.PreviewForRunnerTunnel(ctx, previewID, job.ID, runner.ID)
	cancel()
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			fail(c, http.StatusNotFound, "not_found", "preview not found")
			return
		}
		s.internalError(c, err)
		return
	}
	server := websocket.Server{Handler: func(ws *websocket.Conn) {
		tracked := &trackedPreviewConn{Conn: ws, done: make(chan struct{})}
		tracked.onClose = func(conn *trackedPreviewConn) { s.previews.remove(pv.ID, conn) }
		if !s.previews.add(pv.ID, tracked) {
			_ = ws.Close()
			return
		}
		mctx, mcancel := context.WithTimeout(context.Background(), 3*time.Second)
		s.Store.MarkPreviewLive(mctx, pv.ID)
		mcancel()
		<-tracked.done
	}}
	server.ServeHTTP(c.Writer, c.Request)
}

// proxyPreview authenticates the capability token and reverse-proxies one
// request through one pooled runner tunnel. Cookies are deliberately not
// forwarded or accepted: all previews share one host, and preview HTML is
// untrusted tenant-controlled content.
func parsePreviewPath(path string) (id uuid.UUID, token, suffix string, ok bool) {
	rest := strings.TrimPrefix(path, "/p/")
	parts := strings.SplitN(rest, "/", 3)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return uuid.Nil, "", "/", false
	}
	id, err := uuid.Parse(parts[0])
	if err != nil {
		return uuid.Nil, "", "/", false
	}
	suffix = "/"
	if len(parts) == 3 && parts[2] != "" {
		suffix += parts[2]
	}
	return id, parts[1], suffix, true
}

func parsePreviewRequest(req *http.Request, cfg previewURLConfig) (id uuid.UUID, token, suffix string, hostMode, ok bool) {
	if cfg.hostToken {
		token, ok = cfg.tokenFromHost(req.Host)
		suffix = req.URL.Path
		if suffix == "" {
			suffix = "/"
		}
		return uuid.Nil, token, suffix, true, ok
	}
	if !cfg.matchesHost(req.Host) {
		return uuid.Nil, "", "/", false, false
	}
	id, token, suffix, ok = parsePreviewPath(req.URL.Path)
	return id, token, suffix, false, ok
}

func (s *Server) proxyPreview(c *gin.Context) {
	base, err := s.previewURLBase()
	if err != nil {
		http.NotFound(c.Writer, c.Request)
		return
	}
	id, token, suffix, hostMode, ok := parsePreviewRequest(c.Request, base)
	if !ok {
		http.NotFound(c.Writer, c.Request)
		return
	}
	if !hostMode && suffix == "/" && !strings.HasSuffix(c.Request.URL.Path, "/") {
		target := c.Request.URL.Path + "/"
		if c.Request.URL.RawQuery != "" {
			target += "?" + c.Request.URL.RawQuery
		}
		http.Redirect(c.Writer, c.Request, target, http.StatusTemporaryRedirect)
		return
	}
	ctx, cancel := contextWithTimeout(c, 10*time.Second)
	hash := auth.HashToken(token)
	var pv store.Preview
	if hostMode {
		pv, err = s.Store.PreviewByTokenHash(ctx, hash)
	} else {
		pv, err = s.Store.PreviewByToken(ctx, id, hash)
	}
	cancel()
	if err != nil || subtle.ConstantTimeCompare([]byte(pv.TokenHash), []byte(hash)) != 1 {
		http.NotFound(c.Writer, c.Request)
		return
	}
	if pv.State == "revoked" || pv.RevokedAt != nil {
		http.Error(c.Writer, "preview revoked", http.StatusGone)
		return
	}
	if pv.State == "ended" || time.Now().After(pv.ExpiresAt) {
		http.Error(c.Writer, "preview ended", http.StatusGone)
		return
	}

	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn := s.previews.take(ctx, pv.ID)
			if conn == nil {
				return nil, fmt.Errorf("preview runner tunnel is not connected")
			}
			return conn, nil
		},
	}
	targetHost := net.JoinHostPort("127.0.0.1", fmt.Sprint(pv.Port))
	proxy := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = "http"
			req.URL.Host = targetHost
			req.Host = targetHost
			req.URL.Path = suffix
			req.URL.RawPath = ""
			req.Header.Del("Cookie")
			req.Header.Del("Authorization")
			req.Header.Del("Proxy-Authorization")
		},
		Transport: transport,
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del("Set-Cookie")
			// A tenant-controlled backend must not widen a service worker beyond
			// its own capability-path scope on the shared preview host.
			resp.Header.Del("Service-Worker-Allowed")
			resp.Header.Set("Referrer-Policy", "no-referrer")
			resp.Header.Set("X-Content-Type-Options", "nosniff")
			resp.Header.Set("X-Robots-Tag", "noindex")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, req *http.Request, err error) {
			http.Error(w, "preview backend unavailable", http.StatusBadGateway)
		},
	}
	// The control plane's dashboard CSP would strangle tenant-built assets.
	// Drop the middleware copies of headers ModifyResponse owns so they do
	// not duplicate when ReverseProxy copies the backend response.
	for _, h := range []string{"Content-Security-Policy", "Referrer-Policy", "X-Content-Type-Options", "X-Robots-Tag"} {
		c.Writer.Header().Del(h)
	}
	proxy.ServeHTTP(c.Writer, c.Request)
}
