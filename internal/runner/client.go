package runner

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/dvorinka/kern/internal/update"
	"golang.org/x/net/websocket"
)

// ClaimService is one service container for a job.
type ClaimService struct {
	Name    string            `json:"name"`
	Image   string            `json:"image"`
	Env     map[string]string `json:"env,omitempty"`
	Options []string          `json:"options,omitempty"`
	// Credentials authenticates a private-registry image pull; the runner
	// uses a throwaway docker config dir and deletes it after the pull.
	Credentials *struct {
		Username string `json:"username"`
		Password string `json:"password"`
	} `json:"credentials,omitempty"`
	// Ports marks the service as localhost-mode: it shares the job
	// container's network namespace so localhost:<port> resolves.
	Ports []string `json:"ports,omitempty"`
}

// Claim mirrors the control plane's claim payload. It is the runner's only view of a job.
type Claim struct {
	Job struct {
		ID              string            `json:"id"`
		RunID           string            `json:"run_id"`
		Key             string            `json:"key"`
		Name            string            `json:"name"`
		Attempt         int               `json:"attempt"`
		Image           string            `json:"image"`
		Env             map[string]string `json:"env"`
		Matrix          map[string]any    `json:"matrix"`
		RunsOn          []string          `json:"runs_on"`
		TimeoutSeconds  int               `json:"timeout_seconds"`
		ContinueOnError bool              `json:"continue_on_error"`
		OutputsSpec     map[string]string `json:"outputs_spec"`
		Inputs          map[string]string `json:"inputs"`
		Services        []ClaimService    `json:"services"`
		Needs           map[string]any    `json:"needs"`
		// CacheToken is the job-scoped kc1 credential for the GitHub
		// cache-service endpoints; empty against pre-kc1 servers, where the
		// runner token is the fallback.
		CacheToken string `json:"cache_token"`
		// CASToken is the job-scoped HKDF-signed cas1.* token for the built-in
		// content-addressable remote build cache (R12.2).
		CASToken string `json:"cas_token,omitempty"`
		// ResourceClass and estimates drive work-conserving container sizing.
		ResourceClass string `json:"resource_class,omitempty"`
		EstCPUMilli   int    `json:"est_cpu_milli,omitempty"`
		EstMemBytes   int64  `json:"est_mem_bytes,omitempty"`
		// MemBoostFactor is the OOM-retry memory multiplier recorded by the
		// control plane (1 = none); ignored for untrusted fork/pull_request.
		MemBoostFactor float64 `json:"mem_boost_factor"`
		// OIDCToken is the short-lived job-scoped ACTIONS_ID_TOKEN_REQUEST_TOKEN,
		// present only when the issuer is enabled, the trust tier is eligible
		// and the job declares id-token: write.
		OIDCToken string `json:"oidc_token"`
		// Permissions is the job's workflow permissions ceiling, checked
		// together with the OIDC token before exporting the request env.
		Permissions map[string]string `json:"permissions,omitempty"`
		// FlakyQuarantine is true when the project opted into
		// flaky_quarantine=on; QuarantinedTests is exported as
		// KERN_QUARANTINED_TESTS for trusted/CI jobs only.
		FlakyQuarantine  bool     `json:"flaky_quarantine"`
		QuarantinedTests []string `json:"quarantined_tests"`
	} `json:"job"`
	Run     ClaimRun   `json:"run"`
	Steps   []StepSpec `json:"steps"`
	Secrets []string   `json:"secrets"`
	// ConfigWarnings lists secrets.*/vars.* references that resolved to
	// nothing at claim time; surfaced in the first step's env audit (#413).
	ConfigWarnings []string            `json:"config_warnings"`
	LeaseEnds      time.Time           `json:"lease_expires_at"`
	Remediations   map[string][]string `json:"remediations"`
	SelfHeal       string              `json:"self_heal"`
	// Traceparent continues the control plane's W3C trace as child spans.
	Traceparent string `json:"traceparent,omitempty"`
}

// ClaimRun carries run identity and checkout source. CloneToken is minted by
// the control plane per claim and never persisted.
type ClaimRun struct {
	ID           string `json:"id"`
	Number       int    `json:"number"`
	Event        string `json:"event"`
	Ref          string `json:"ref"`
	SHA          string `json:"sha"`
	Actor        string `json:"actor"`
	Workflow     string `json:"workflow"`
	Project      string `json:"project"`
	ProjectSlug  string `json:"project_slug"`
	TrustLevel   string `json:"trust_level"`
	RepoURL      string `json:"repo_url"`
	RepoFullName string `json:"repo_full_name"`
	CloneToken   string `json:"clone_token,omitempty"`
	// GitHubToken is the per-run GITHUB_TOKEN: a short-lived installation
	// token scoped to the repo and narrowed by the workflow's permissions:
	// ceiling. Empty for fork and pull_request trust.
	GitHubToken   string `json:"github_token,omitempty"`
	DefaultBranch string `json:"default_branch"`
	LocalPath     string `json:"local_path"`
	BundleRef     string `json:"bundle_ref"`
	HeadRef       string `json:"head_ref"`
	HeadSHA       string `json:"head_sha"`
	// Source carries the webhook extras (pr_number, before, base_ref, …) the
	// API merged into the run source; CommitMessage feeds head_commit.message.
	Source        map[string]any `json:"source"`
	CommitMessage string         `json:"commit_message"`
}

type StepSpec struct {
	Number           int               `json:"number"`
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	Run              string            `json:"run"`
	Uses             string            `json:"uses"`
	Shell            string            `json:"shell"`
	WorkingDirectory string            `json:"working_directory"`
	If               string            `json:"if"`
	Env              map[string]string `json:"env"`
	With             map[string]any    `json:"with"`
	ContinueOnError  bool              `json:"continue_on_error"`
	TimeoutSeconds   int               `json:"timeout_seconds"`
}

func (s StepSpec) contextID() string {
	if s.ID != "" {
		return s.ID
	}
	return "step" + strconv.Itoa(s.Number)
}

type client struct {
	base       string
	token      string
	http       *http.Client
	streamHTTP *http.Client
}

func newClient(base, token string) *client {
	// Large source/artifact bodies must not inherit the 60s API total timeout:
	// the deadline is response headers plus caller cancellation, not transfer size.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 30 * time.Second
	return &client{
		base:       strings.TrimRight(base, "/"),
		token:      token,
		http:       &http.Client{Timeout: 60 * time.Second},
		streamHTTP: &http.Client{Transport: transport},
	}
}

func (c *client) do(ctx context.Context, method, path string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		if raw, ok := body.([]byte); ok {
			reader = bytes.NewReader(raw)
		} else {
			data, err := json.Marshal(body)
			if err != nil {
				return err
			}
			reader = bytes.NewReader(data)
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if body != nil {
		if _, ok := body.([]byte); ok {
			req.Header.Set("Content-Type", "application/octet-stream")
		} else {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode == http.StatusNoContent {
		return nil
	}
	if resp.StatusCode >= 300 {
		return &APIError{Status: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

// putFileStream uploads large archive bodies without materialising them in
// runner memory or imposing the small API client's total-transfer timeout.
func (c *client) putFileStream(ctx context.Context, path string, fh *os.File) error {
	contentType := "application/octet-stream"
	if strings.HasSuffix(strings.ToLower(fh.Name()), ".zst") {
		contentType = "application/zstd"
	}
	return c.putFileStreamWithType(ctx, path, fh, contentType)
}

func (c *client) putFileStreamWithType(ctx context.Context, path string, fh *os.File, contentType string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.base+path, fh)
	if err != nil {
		return err
	}
	if fi, err := fh.Stat(); err == nil {
		req.ContentLength = fi.Size()
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", contentType)
	resp, err := c.streamHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		return &APIError{Status: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	return nil
}

type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("control plane returned %d: %s", e.Status, e.Body)
}

func (c *client) register(ctx context.Context, req map[string]any) (runnerID, token string, err error) {
	var out struct {
		RunnerID string `json:"runner_id"`
		Token    string `json:"token"`
	}
	if err := c.do(ctx, http.MethodPost, "/api/v1/runners/register", req, &out); err != nil {
		return "", "", err
	}
	return out.RunnerID, out.Token, nil
}

// updateOffer is the control plane's signed self-update offer: the pinned
// runner image for container runners and the signed per-platform binaries
// for host runners.
type updateOffer struct {
	Version  string                   `json:"version"`
	Image    string                   `json:"image"`
	Binaries map[string]update.Binary `json:"binaries"`
}

type heartbeatResponse struct {
	Update *updateOffer `json:"update"`
	// Env carries operator-managed env overrides merged into unrestricted jobs'
	// base env — app-set values win over container defaults.
	Env map[string]string `json:"env"`
	// Deregistered confirms the control plane deleted this runner's row; the
	// agent exits once it sees this.
	Deregistered bool `json:"deregistered"`
	// Exec lists pending live-exec requests for jobs leased to this runner
	// (#132). Each spawns one session; the map dedupes redelivery.
	Exec []execOffer `json:"exec"`
	// Toolset is the org's declared host toolset (#344) — the commands a
	// host executor must have on PATH. The agent diffs it periodically and
	// reports missing names on the next heartbeat. ToolsetHeal mirrors the
	// org's self_heal=auto policy: missing tools get the curated install.
	Toolset     []string `json:"toolset"`
	ToolsetHeal bool     `json:"toolset_heal"`
}

// execOffer is a live-exec request delivered on the heartbeat.
type execOffer struct {
	ID          string `json:"id"`
	JobID       string `json:"job_id"`
	Command     string `json:"command"`
	Interactive bool   `json:"interactive"`
	TTY         bool   `json:"tty"`
	TTYCols     int    `json:"tty_cols"`
	TTYRows     int    `json:"tty_rows"`
}

func (c *client) heartbeat(ctx context.Context, m heartbeatMetrics) (heartbeatResponse, error) {
	var out heartbeatResponse
	err := c.do(ctx, http.MethodPost, "/api/v1/runners/heartbeat", m, &out)
	return out, err
}

// reportUpdateStatus ships the apply outcome to the control plane. Best
// effort: older servers simply 404 and the local log remains the fallback.
func (c *client) reportUpdateStatus(ctx context.Context, state, ver, errmsg string) error {
	return c.do(ctx, http.MethodPost, "/api/v1/runners/update-status", map[string]string{
		"state": state, "version": ver, "error": errmsg,
	}, nil)
}

func (c *client) claim(ctx context.Context, wait int) (*Claim, error) {
	return c.claimWithClass(ctx, wait, "")
}

func (c *client) claimWithClass(ctx context.Context, wait int, class string) (*Claim, error) {
	u := c.base + "/api/v1/runners/claim?wait=" + strconv.Itoa(wait)
	if class != "" {
		u += "&class=" + url.QueryEscape(class)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		return nil, nil
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, &APIError{Status: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	var claim Claim
	if err := json.Unmarshal(data, &claim); err != nil {
		return nil, err
	}
	return &claim, nil
}

func (c *client) renew(ctx context.Context, jobID string) (cancelled bool, err error) {
	var out struct {
		Cancelled bool `json:"cancelled"`
	}
	path := "/api/v1/runners/jobs/" + url.PathEscape(jobID) + "/heartbeat"
	if err := c.do(ctx, http.MethodPost, path, map[string]any{}, &out); err != nil {
		return false, err
	}
	return out.Cancelled, nil
}

func (c *client) startStep(ctx context.Context, jobID string, n int) error {
	path := fmt.Sprintf("/api/v1/runners/jobs/%s/steps/%d/start", url.PathEscape(jobID), n)
	return c.do(ctx, http.MethodPost, path, map[string]any{}, nil)
}

func (c *client) appendLog(ctx context.Context, jobID string, n int, data []byte) error {
	path := fmt.Sprintf("/api/v1/runners/jobs/%s/steps/%d/logs", url.PathEscape(jobID), n)
	return c.do(ctx, http.MethodPost, path, data, nil)
}

func (c *client) finishStep(ctx context.Context, jobID string, n int, conclusion string, exitCode int, d *diagnosis, anns []annotation) error {
	body := map[string]any{"conclusion": conclusion, "exit_code": exitCode}
	if d != nil {
		body["diagnosis"] = d
	}
	if len(anns) > 0 {
		body["annotations"] = anns
	}
	path := fmt.Sprintf("/api/v1/runners/jobs/%s/steps/%d/finish", url.PathEscape(jobID), n)
	return c.do(ctx, http.MethodPost, path, body, nil)
}

// uploadSummary ships the step's GITHUB_STEP_SUMMARY markdown to the control
// plane, which stores it as a blob and marks the step.
func (c *client) uploadSummary(ctx context.Context, jobID string, n int, data []byte) error {
	path := fmt.Sprintf("/api/v1/runners/jobs/%s/steps/%d/summary", url.PathEscape(jobID), n)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.base+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return &APIError{Status: resp.StatusCode, Body: strings.TrimSpace(string(body))}
	}
	return nil
}

func (c *client) finishJob(ctx context.Context, jobID, conclusion string, outputs map[string]string, errMsg string, metrics json.RawMessage) error {
	path := "/api/v1/runners/jobs/" + url.PathEscape(jobID) + "/finish"
	return c.do(ctx, http.MethodPost, path, map[string]any{
		"conclusion": conclusion, "outputs": outputs, "error": errMsg, "metrics": metrics,
	}, nil)
}

func (c *client) postTests(ctx context.Context, jobID string, tests []TestResult) error {
	path := "/api/v1/runners/jobs/" + url.PathEscape(jobID) + "/tests"
	return c.do(ctx, http.MethodPost, path, map[string]any{"tests": tests}, nil)
}

func (c *client) execStart(ctx context.Context, execID string) error {
	return c.do(ctx, http.MethodPost, "/api/v1/runners/exec/"+url.PathEscape(execID)+"/start", map[string]any{}, nil)
}

// execOutput appends one output chunk to the session blob.
func (c *client) execOutput(ctx context.Context, execID string, data []byte) error {
	return c.do(ctx, http.MethodPost, "/api/v1/runners/exec/"+url.PathEscape(execID)+"/output", data, nil)
}

// execStdinState is one poll of the session's stdin pipe plus the live PTY
// dimensions (R8.2) the runner applies as a resize signal.
type execStdinState struct {
	Data      []byte
	Size      int64
	Closed    bool
	Cancelled bool
	TTY       bool
	Cols      int
	Rows      int
}

// execStdin returns stdin bytes after offset, the total size, whether
// the client closed the pipe, whether the session was cancelled, and the
// current PTY size.
func (c *client) execStdin(ctx context.Context, execID string, after int64) (execStdinState, error) {
	var out struct {
		Data      string `json:"data"`
		Size      int64  `json:"size"`
		Closed    bool   `json:"closed"`
		Cancelled bool   `json:"cancelled"`
		TTY       bool   `json:"tty"`
		Cols      int    `json:"cols"`
		Rows      int    `json:"rows"`
	}
	var st execStdinState
	path := fmt.Sprintf("/api/v1/runners/exec/%s/stdin?after=%d", url.PathEscape(execID), after)
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return st, err
	}
	data, err := base64.StdEncoding.DecodeString(out.Data)
	st.Data, st.Size, st.Closed, st.Cancelled = data, out.Size, out.Closed, out.Cancelled
	st.TTY, st.Cols, st.Rows = out.TTY, out.Cols, out.Rows
	return st, err
}

func (c *client) execFinish(ctx context.Context, execID string, exitCode *int, errText string) error {
	return c.do(ctx, http.MethodPost, "/api/v1/runners/exec/"+url.PathEscape(execID)+"/finish",
		map[string]any{"exit_code": exitCode, "error": errText}, nil)
}

type previewOffer struct {
	ID   string `json:"id"`
	Port int    `json:"port"`
}

func (c *client) cancelCheck(ctx context.Context, jobID string) (bool, []previewOffer, error) {
	var out struct {
		Cancelled bool           `json:"cancelled"`
		Previews  []previewOffer `json:"previews"`
	}
	path := "/api/v1/runners/jobs/" + url.PathEscape(jobID) + "/cancel-check"
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return false, nil, err
	}
	return out.Cancelled, out.Previews, nil
}

// previewTunnelDial opens one outbound byte tunnel. The control plane holds
// the websocket idle until a browser request is assigned to it.
func (c *client) previewTunnelDial(ctx context.Context, jobID, previewID string) (*websocket.Conn, error) {
	path := "/api/v1/runners/jobs/" + url.PathEscape(jobID) + "/previews/" + url.PathEscape(previewID) + "/tunnel"
	u, err := url.Parse(c.base + path)
	if err != nil {
		return nil, err
	}
	originScheme := u.Scheme
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	default:
		return nil, fmt.Errorf("unsupported control-plane scheme %q", u.Scheme)
	}
	origin := (&url.URL{Scheme: originScheme, Host: u.Host}).String()
	cfg, err := websocket.NewConfig(u.String(), origin)
	if err != nil {
		return nil, err
	}
	cfg.Header.Set("Authorization", "Bearer "+c.token)
	return cfg.DialContext(ctx)
}

func (c *client) uploadArtifact(ctx context.Context, jobID, name, path string, retentionDays int) error {
	fh, err := os.Open(path)
	if err != nil {
		return err
	}
	defer fh.Close()
	u := "/api/v1/runners/jobs/" + url.PathEscape(jobID) + "/artifacts/" + url.PathEscape(name)
	if retentionDays > 0 {
		u += "?retention_days=" + strconv.Itoa(retentionDays)
	}
	return c.putFileStream(ctx, u, fh)
}

func (c *client) downloadArtifact(ctx context.Context, jobID, name, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.base+"/api/v1/runners/jobs/"+url.PathEscape(jobID)+"/artifacts/"+url.PathEscape(name), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/zstd, application/gzip")
	resp, err := c.streamHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return &APIError{Status: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	fh, err := os.Create(path)
	if err != nil {
		return err
	}
	defer fh.Close()
	_, err = io.Copy(fh, resp.Body)
	return err
}

// downloadSource fetches the run's uploaded workspace bundle (kern exec) to path.
func (c *client) downloadSource(ctx context.Context, jobID, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.base+"/api/v1/runners/jobs/"+url.PathEscape(jobID)+"/source", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.streamHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return &APIError{Status: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	fh, err := os.Create(path)
	if err != nil {
		return err
	}
	defer fh.Close()
	_, err = io.Copy(fh, resp.Body)
	return err
}

func (c *client) listArtifacts(ctx context.Context, jobID string) ([]string, error) {
	var out struct {
		Artifacts []string `json:"artifacts"`
	}
	path := "/api/v1/runners/jobs/" + url.PathEscape(jobID) + "/artifacts"
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Artifacts, nil
}

// restoreCache downloads the best-matching archive to path and reports the
// matched key. found is false on a clean 404 cache miss.
func (c *client) restoreCache(ctx context.Context, jobID, key string, prefixes []string, path string) (string, bool, error) {
	if k, found, err := c.restoreCacheDirect(ctx, jobID, key, prefixes, path); err == nil {
		return k, found, nil
	}
	q := url.Values{"key": {key}}
	if len(prefixes) > 0 {
		q.Set("restore_keys", strings.Join(prefixes, ","))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.base+"/api/v1/runners/jobs/"+url.PathEscape(jobID)+"/cache/restore?"+q.Encode(), nil)
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.streamHTTP.Do(req)
	if err != nil {
		return "", false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", false, nil
	}
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return "", false, &APIError{Status: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	fh, err := os.Create(path)
	if err != nil {
		return "", false, err
	}
	defer fh.Close()
	if _, err := io.Copy(fh, resp.Body); err != nil {
		return "", false, err
	}
	return resp.Header.Get("X-Kern-Cache-Key"), true, nil
}

// restoreCacheDirect is the presigned-fetch half of restoreCache: one small
// API call trades the archive bytes for a signed object URL, then a plain
// unauthenticated GET streams it off the control plane entirely (#369).
func (c *client) restoreCacheDirect(ctx context.Context, jobID, key string, prefixes []string, path string) (string, bool, error) {
	q := url.Values{"key": {key}, "direct": {"1"}}
	if len(prefixes) > 0 {
		q.Set("restore_keys", strings.Join(prefixes, ","))
	}
	var loc struct {
		URL string `json:"url"`
		Key string `json:"key"`
	}
	err := c.do(ctx, http.MethodGet,
		"/api/v1/runners/jobs/"+url.PathEscape(jobID)+"/cache/restore?"+q.Encode(), nil, &loc)
	if err != nil {
		// A clean miss comes back as a miss — no wasted proxy retry.
		// presign_unavailable and friends fall through to the proxy path.
		if ae, ok := err.(*APIError); ok && strings.Contains(ae.Body, "cache_miss") {
			return "", false, nil
		}
		return "", false, err
	}
	if loc.URL == "" {
		return "", false, fmt.Errorf("empty presigned URL")
	}
	resp, err := c.streamHTTP.Get(loc.URL) // no auth — the signed URL is the credential
	if err != nil {
		return "", false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", false, fmt.Errorf("presigned GET: %s", resp.Status)
	}
	fh, err := os.Create(path)
	if err != nil {
		return "", false, err
	}
	defer fh.Close()
	if _, err := io.Copy(fh, resp.Body); err != nil {
		return "", false, err
	}
	return loc.Key, true, nil
}

// saveCache uploads an archive under key. A 409 means the key is taken;
// callers map that to a warning. When the blob backend can presign, the
// archive PUTs straight to object storage and the API only records the
// entry — cache traffic leaves the control plane's bandwidth budget
// (#369). Any presign-path failure falls back to the proxied PUT.
func (c *client) saveCache(ctx context.Context, jobID, key, path string) error {
	if err := c.saveCacheDirect(ctx, jobID, key, path); err == nil {
		return nil
	}
	fh, err := os.Open(path)
	if err != nil {
		return err
	}
	defer fh.Close()
	return c.putFileStream(ctx,
		"/api/v1/runners/jobs/"+url.PathEscape(jobID)+"/cache/"+url.PathEscape(key), fh)
}

// saveCacheDirect is the presigned-upload half of saveCache: prepare →
// unauthenticated PUT to the signed URL → commit. Errors are opaque on
// purpose — the caller retries through the proxy path.
func (c *client) saveCacheDirect(ctx context.Context, jobID, key, path string) error {
	var prep struct {
		URL     string `json:"upload_url"`
		BlobRef string `json:"blob_ref"`
	}
	base := "/api/v1/runners/jobs/" + url.PathEscape(jobID) + "/cache/" + url.PathEscape(key)
	if err := c.do(ctx, http.MethodPost, base+"/prepare", nil, &prep); err != nil || prep.URL == "" {
		return err
	}
	fh, err := os.Open(path)
	if err != nil {
		return err
	}
	defer fh.Close()
	put, err := http.NewRequestWithContext(ctx, http.MethodPut, prep.URL, fh)
	if err != nil {
		return err
	}
	if fi, err := fh.Stat(); err == nil {
		put.ContentLength = fi.Size()
	}
	resp, err := c.streamHTTP.Do(put) // no auth header — the signed URL is the credential
	if err != nil {
		return err
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("presigned PUT: %s", resp.Status)
	}
	return c.do(ctx, http.MethodPost, base+"/commit",
		map[string]string{"blob_ref": prep.BlobRef}, nil)
}

func (c *client) jobSecrets(ctx context.Context, jobID string) (map[string]string, map[string]string, bool, error) {
	var out struct {
		Secrets map[string]string `json:"secrets"`
		Vars    map[string]string `json:"vars"`
		Blocked bool              `json:"blocked"`
	}
	path := "/api/v1/runners/jobs/" + url.PathEscape(jobID) + "/secrets"
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, nil, false, err
	}
	return out.Secrets, out.Vars, out.Blocked, nil
}
