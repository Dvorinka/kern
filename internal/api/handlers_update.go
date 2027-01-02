package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/update"
	"github.com/dvorinka/kern/internal/version"
)

// One upstream call per hour, cached in-process. A failed check is
// ok:false. It never becomes a banner that claims an update exists.

type updateInfo struct {
	OK            bool                     `json:"ok"`
	Current       string                   `json:"current"`
	Latest        string                   `json:"latest"`
	URL           string                   `json:"url"`
	PublishedAt   time.Time                `json:"published_at,omitempty"`
	Available     bool                     `json:"available"`
	CheckedAt     time.Time                `json:"checked_at"`
	Repo          string                   `json:"repo"`
	Err           string                   `json:"error,omitempty"`
	AutoUpdate    string                   `json:"auto_update"`
	ManifestOK    bool                     `json:"manifest_ok"`
	ManifestError string                   `json:"manifest_error,omitempty"`
	GitSHA        string                   `json:"git_sha,omitempty"`
	RunnerImage   string                   `json:"runner_image,omitempty"`
	RunnerBins    map[string]update.Binary `json:"-"`
	ApplyBlock    string                   `json:"apply_block,omitempty"`
	Updater       string                   `json:"updater"`
	UpdaterError  string                   `json:"updater_error,omitempty"`
	UpdaterAt     time.Time                `json:"updater_at,omitempty"`
}

var updateCache struct {
	mu         sync.Mutex
	info       updateInfo
	until      time.Time
	refreshing bool
	done       chan struct{}
}

// updaterStatus is what the host sidecar last posted. It is in-process
// and resets when the API container is replaced, which is the point of
// a successful apply.
var updaterStatus struct {
	mu      sync.Mutex
	state   string
	err     string
	version string
	at      time.Time
}

func (s *Server) updateCheck(c *gin.Context) {
	user, _ := currentUser(c)
	info := s.cachedRelease(c.Request.Context(), s.releaseRepo(), c.Query("refresh") == "1")
	s.decorateUpdate(c.Request.Context(), user.OrgID, &info)
	c.JSON(http.StatusOK, info)
}

// updatePlan is what the host updater polls. The join token is the
// credential it already holds. Apply stays false unless auto_update is
// on and the manifest verified against a comparable version.
//
// ponytail: FirstOrg drives the host plan, one control plane has one
// checkout. A second org would need its own updater.
func (s *Server) updatePlan(c *gin.Context) {
	if !s.joinTokenValid(bearer(c)) {
		fail(c, http.StatusUnauthorized, "unauthorized", "invalid join token")
		return
	}
	org, err := s.Store.FirstOrg(c.Request.Context())
	if err != nil {
		s.internalError(c, err)
		return
	}
	info := s.cachedRelease(c.Request.Context(), s.releaseRepo(), false)
	s.decorateUpdate(c.Request.Context(), org.ID, &info)
	c.JSON(http.StatusOK, gin.H{
		"apply":          info.AutoUpdate == "on" && info.ApplyBlock == "" && info.Available && info.ManifestOK,
		"version":        info.Latest,
		"git_sha":        info.GitSHA,
		"current":        info.Current,
		"manifest_ok":    info.ManifestOK,
		"manifest_error": info.ManifestError,
		"apply_block":    info.ApplyBlock,
	})
}

func (s *Server) updateStatusReport(c *gin.Context) {
	if !s.joinTokenValid(bearer(c)) {
		fail(c, http.StatusUnauthorized, "unauthorized", "invalid join token")
		return
	}
	var body struct {
		State   string `json:"state"`
		Error   string `json:"error"`
		Version string `json:"version"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", "invalid status body")
		return
	}
	switch body.State {
	case "idle", "applying", "error":
	default:
		fail(c, http.StatusBadRequest, "invalid_body", "state must be idle, applying or error")
		return
	}
	if len(body.Error) > 300 {
		body.Error = body.Error[:300]
	}
	updaterStatus.mu.Lock()
	updaterStatus.state = body.State
	updaterStatus.err = body.Error
	updaterStatus.version = body.Version
	updaterStatus.at = time.Now()
	updaterStatus.mu.Unlock()
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (s *Server) releaseRepo() string {
	if s.Cfg != nil && s.Cfg.ReleaseRepo != "" {
		return s.Cfg.ReleaseRepo
	}
	return "Dvorinka/kern"
}

func (s *Server) decorateUpdate(ctx context.Context, orgID uuid.UUID, info *updateInfo) {
	info.AutoUpdate = "off"
	if orgID != uuid.Nil {
		if raw, err := s.Store.OrgSettings(ctx, orgID); err == nil {
			info.AutoUpdate = settingsValue(raw, "auto_update", "off")
		}
	}
	updaterStatus.mu.Lock()
	info.Updater = updaterStatus.state
	info.UpdaterError = updaterStatus.err
	info.UpdaterAt = updaterStatus.at
	updaterStatus.mu.Unlock()
	if info.Updater == "" {
		info.Updater = "not_seen"
	}
	info.ApplyBlock = applyBlock(*info)
}

func applyBlock(info updateInfo) string {
	if info.AutoUpdate != "on" {
		return "auto_update is off"
	}
	if !info.OK {
		if info.Err != "" {
			return "release check failed: " + info.Err
		}
		return "release check failed"
	}
	if !info.ManifestOK {
		if info.ManifestError != "" {
			return info.ManifestError
		}
		return "release has no signed manifest"
	}
	if !update.Comparable(info.Current) {
		return "running version " + info.Current + " is not a dotted triple, so nothing is applied"
	}
	if !info.Available {
		return ""
	}
	return ""
}

func (s *Server) cachedRelease(ctx context.Context, repo string, force bool) updateInfo {
	const maxStaleAge = 24 * time.Hour
	for {
		updateCache.mu.Lock()
		fresh := !force && time.Now().Before(updateCache.until) && updateCache.info.Repo == repo && !updateCache.info.CheckedAt.IsZero()
		if fresh {
			info := updateCache.info
			updateCache.mu.Unlock()
			return info
		}
		hasStale := !force && updateCache.info.Repo == repo && !updateCache.info.CheckedAt.IsZero() && time.Since(updateCache.info.CheckedAt) < maxStaleAge
		if hasStale {
			info := updateCache.info
			if !updateCache.refreshing {
				updateCache.refreshing = true
				updateCache.done = make(chan struct{})
				go s.refreshReleaseAsync(repo)
			}
			updateCache.mu.Unlock()
			return info
		}
		if updateCache.refreshing {
			done := updateCache.done
			updateCache.mu.Unlock()
			select {
			case <-done:
				continue
			case <-ctx.Done():
				updateCache.mu.Lock()
				info := updateCache.info
				updateCache.mu.Unlock()
				return info
			}
		}
		updateCache.refreshing = true
		done := make(chan struct{})
		updateCache.done = done
		updateCache.mu.Unlock()

		info := s.fetchRelease(context.WithoutCancel(ctx), repo)
		updateCache.mu.Lock()
		updateCache.info = info
		ttl := time.Hour
		if !info.OK || !info.ManifestOK {
			ttl = 5 * time.Minute
		}
		updateCache.until = time.Now().Add(ttl)
		updateCache.refreshing = false
		close(done)
		updateCache.mu.Unlock()
		return info
	}
}

func (s *Server) refreshReleaseAsync(repo string) {
	info := s.fetchRelease(context.Background(), repo)
	updateCache.mu.Lock()
	updateCache.info = info
	ttl := time.Hour
	if !info.OK || !info.ManifestOK {
		ttl = 5 * time.Minute
	}
	updateCache.until = time.Now().Add(ttl)
	updateCache.refreshing = false
	if updateCache.done != nil {
		close(updateCache.done)
		updateCache.done = nil
	}
	updateCache.mu.Unlock()
}

func (s *Server) fetchRelease(ctx context.Context, repo string) updateInfo {
	info := updateInfo{Current: version.Version, Repo: repo, CheckedAt: time.Now()}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	rel, err := s.latestRelease(ctx, repo)
	if err != nil {
		info.Err = err.Error()
		return info
	}
	info.OK = true
	info.Latest = rel.TagName
	info.URL = rel.HTMLURL
	info.PublishedAt = rel.PublishedAt
	info.Available = update.Newer(info.Current, rel.TagName)
	manifest, sig, merr := releaseAssets(ctx, rel, s.githubToken())
	if merr != nil {
		info.ManifestError = merr.Error()
		return info
	}
	parsed, err := update.Verify(manifest, sig)
	if err != nil {
		info.ManifestError = err.Error()
		return info
	}
	if parsed.Version != strings.TrimSpace(rel.TagName) && parsed.Version != strings.TrimPrefix(strings.TrimSpace(rel.TagName), "v") &&
		"v"+parsed.Version != strings.TrimSpace(rel.TagName) {
		info.ManifestError = "manifest version does not match the release tag"
		return info
	}
	ref, err := update.PullRef(parsed.RunnerImage, parsed.RunnerDigest)
	if err != nil {
		info.ManifestError = err.Error()
		return info
	}
	info.ManifestOK = true
	info.GitSHA = parsed.GitSHA
	info.RunnerImage = ref
	info.RunnerBins = parsed.Binaries
	return info
}

func (s *Server) githubToken() string {
	if s.Cfg == nil {
		return ""
	}
	return s.Cfg.GitHub.StatusToken
}

type ghAsset struct {
	Name               string `json:"name"`
	URL                string `json:"url"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

type ghRelease struct {
	TagName     string    `json:"tag_name"`
	HTMLURL     string    `json:"html_url"`
	PublishedAt time.Time `json:"published_at"`
	Assets      []ghAsset `json:"assets"`
}

func (s *Server) latestRelease(ctx context.Context, repo string) (ghRelease, error) {
	var rel ghRelease
	base := "https://api.github.com"
	if s.Cfg != nil && s.Cfg.GitHub.APIBaseURL != "" {
		base = strings.TrimRight(s.Cfg.GitHub.APIBaseURL, "/")
	}
	endpoint := fmt.Sprintf("%s/repos/%s/releases/latest", base, repo)
	body, err := githubGet(ctx, endpoint, s.githubToken(), 2<<20)
	if err != nil {
		return rel, err
	}
	if err := json.Unmarshal(body, &rel); err != nil {
		return rel, err
	}
	if rel.TagName == "" {
		return rel, fmt.Errorf("release has no tag")
	}
	return rel, nil
}

func releaseAssets(ctx context.Context, rel ghRelease, token string) (manifest, sig []byte, err error) {
	var manifestAsset, sigAsset *ghAsset
	for i := range rel.Assets {
		switch rel.Assets[i].Name {
		case "kern-update.json":
			manifestAsset = &rel.Assets[i]
		case "kern-update.json.sig":
			sigAsset = &rel.Assets[i]
		}
	}
	if manifestAsset == nil || sigAsset == nil {
		return nil, nil, fmt.Errorf("release has no signed manifest")
	}
	manifest, err = assetBytes(ctx, *manifestAsset, token)
	if err != nil {
		return nil, nil, fmt.Errorf("manifest download: %w", err)
	}
	sig, err = assetBytes(ctx, *sigAsset, token)
	if err != nil {
		return nil, nil, fmt.Errorf("signature download: %w", err)
	}
	return manifest, sig, nil
}

// assetBytes prefers the browser download URL and falls back to the
// asset API endpoint: the release CDN 504s in bursts while api.github.com
// keeps serving. Same fallback as deployments/runner.Dockerfile.
func assetBytes(ctx context.Context, a ghAsset, token string) ([]byte, error) {
	body, err := githubGet(ctx, a.BrowserDownloadURL, token, 64<<10)
	if err == nil {
		return body, nil
	}
	if a.URL == "" {
		return nil, err
	}
	body, ferr := githubGetAccept(ctx, a.URL, "application/octet-stream", token, 64<<10)
	if ferr != nil {
		return nil, fmt.Errorf("%w (asset api fallback: %v)", err, ferr)
	}
	return body, nil
}

func githubGet(ctx context.Context, endpoint, token string, limit int64) ([]byte, error) {
	return githubGetAccept(ctx, endpoint, "", token, limit)
}

func githubGetAccept(ctx context.Context, endpoint, accept, token string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	} else if strings.Contains(endpoint, "://api.github.com/") || strings.Contains(endpoint, "/api/v3/") {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	req.Header.Set("User-Agent", "kern/"+version.Version)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("response exceeds %d bytes", limit)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github api %d", resp.StatusCode)
	}
	return body, nil
}

// runnerUpdateStatusReport is the runner-side apply outcome. The audit row is
// the durable fleet signal: offers are otherwise invisible once the heartbeat
// response leaves the API, and a failed replace used to exist only in local
// docker logs.
func (s *Server) runnerUpdateStatusReport(c *gin.Context) {
	runner, _ := currentRunner(c)
	var body struct {
		State   string `json:"state"`
		Version string `json:"version"`
		Error   string `json:"error"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		fail(c, http.StatusBadRequest, "invalid_body", "invalid update status body")
		return
	}
	if body.State != "failed" && body.State != "applied" {
		fail(c, http.StatusBadRequest, "invalid_body", "state must be failed or applied")
		return
	}
	body.Error = tailError(body.Error, 300)
	if err := s.Store.ReportRunnerUpdate(c.Request.Context(), runner.ID, body.State, body.Version, body.Error); err != nil {
		s.internalError(c, err)
		return
	}
	s.Store.AuditMeta(c.Request.Context(), runner.OrgID, nil, "runner.update_"+body.State, runner.Name, map[string]any{
		"runner_id": runner.ID.String(), "version": body.Version, "error": body.Error,
		"os": runner.OS, "arch": runner.Arch, "executor": runner.Executor,
	})
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// tailError trims long multi-line error messages from the front so the actual
// failure line at the end survives audit truncation in kern doctor.
func tailError(s string, max int) string {
	if len(s) <= max || max <= 0 {
		return s
	}
	if max <= 3 {
		return s[len(s)-max:]
	}
	tail := s[len(s)-(max-3):]
	for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	return "..." + tail
}

// autoUpdateEnabled resolves the org auto_update setting, with KERN_AUTO_UPDATE
// env as an operator override ("1", "true", "on") for installs that manage the
// control plane declaratively.
func autoUpdateEnabled(raw json.RawMessage) bool {
	switch os.Getenv("KERN_AUTO_UPDATE") {
	case "1", "true", "on":
		return true
	case "0", "false", "off":
		return false
	}
	return settingsValue(raw, "auto_update", "off") == "on"
}

// offerRunnerUpdate advances the DB-backed rolling rollout and returns the
// pinned image when this runner should replace itself now. At most one runner
// per self-hosted OS/arch label pool is in flight; the pool lock releases on
// the first healthy heartbeat reporting the target version or a timeout
// rollback (R5.1).
func (s *Server) offerRunnerUpdate(ctx context.Context, runner store.Runner, optedIn bool, active int, orgRaw json.RawMessage) (image, ver string, bins map[string]update.Binary, ok bool) {
	if !autoUpdateEnabled(orgRaw) {
		return "", "", nil, false
	}
	info := s.cachedRelease(ctx, s.releaseRepo(), false)
	if !info.ManifestOK || info.RunnerImage == "" || info.Latest == "" {
		return "", "", nil, false
	}
	// An operator-drained runner still converges: the update flow preserves
	// its manual drain reason and leaves it drained after the swap.
	allowStart := optedIn
	res, err := s.Store.AdvanceRunnerUpdate(ctx, runner.ID, info.Latest, allowStart, store.RunnerUpdateTimeout)
	if err != nil {
		s.Log.Warn("advance runner update", zap.String("runner", runner.Name), zap.Error(err))
		return "", "", nil, false
	}
	for _, ev := range res.Expired {
		s.Store.AuditMeta(ctx, ev.OrgID, nil, "runner.update_rollback", ev.Name, map[string]any{
			"runner_id": ev.ID.String(), "version": ev.TargetVersion, "error": ev.Error,
		})
		s.Log.Warn("runner update timed out; flagged rollback",
			zap.String("runner", ev.Name), zap.String("version", ev.TargetVersion))
	}
	if !res.Offer {
		return "", "", nil, false
	}
	s.Store.AuditMeta(ctx, runner.OrgID, nil, "runner.update_offered", runner.Name, map[string]any{
		"runner_id": runner.ID.String(), "version": info.Latest, "image": info.RunnerImage,
		"os": runner.OS, "arch": runner.Arch, "executor": runner.Executor,
	})
	return info.RunnerImage, info.Latest, info.RunnerBins, true
}

// expireReleaseCacheFor drops the cached release check when GitHub reports a
// published release on KERN's own release repo, so the updaters see it on
// their next 30s poll instead of up to an hour later.
func (s *Server) expireReleaseCacheFor(body []byte) {
	var ev struct {
		Action     string `json:"action"`
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
	}
	if json.Unmarshal(body, &ev) != nil || !strings.EqualFold(ev.Repository.FullName, s.releaseRepo()) {
		return
	}
	switch ev.Action {
	case "published", "released":
		updateCache.mu.Lock()
		updateCache.until = time.Time{}
		updateCache.mu.Unlock()
	}
}
