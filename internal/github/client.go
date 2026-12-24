// Package github is a thin api.github.com client: commit statuses, check
// runs, and workflow file discovery. The GitHub App flow (installation
// tokens, private keys) is a separate path.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dvorinka/kern/internal/telemetry"
)

type Client struct {
	base  string
	token string
	http  *http.Client
}

func New(base, token string) *Client {
	if base == "" {
		base = "https://api.github.com"
	}
	return &Client{base: strings.TrimRight(base, "/"), token: token,
		http: &http.Client{Timeout: 15 * time.Second}}
}

func (c *Client) do(ctx context.Context, method, path, accept string, body any, out any) error {
	var payload []byte
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = data
	}
	const maxAttempts = 3
	for attempt := 0; ; attempt++ {
		var reader io.Reader
		if payload != nil {
			reader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
		if err != nil {
			return err
		}
		if accept == "" {
			accept = "application/vnd.github+json"
		}
		req.Header.Set("Accept", accept)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			telemetry.IncGitHubAPI("error")
			return err
		}
		if rem := resp.Header.Get("X-RateLimit-Remaining"); rem != "" {
			if n, err := strconv.Atoi(rem); err == nil {
				telemetry.SetGitHubRateLimit(n)
			}
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		// Secondary rate limits answer 429; retry twice with Retry-After or
		// exponential backoff so one throttled webhook call does not fail.
		if resp.StatusCode == http.StatusTooManyRequests && attempt+1 < maxAttempts {
			delay := retryAfter(resp, attempt)
			if delay > 0 {
				timer := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					timer.Stop()
					telemetry.IncGitHubAPI("error")
					return ctx.Err()
				case <-timer.C:
				}
			}
			continue
		}
		if resp.StatusCode >= 300 {
			telemetry.IncGitHubAPI("error")
			return &APIError{Method: method, Path: path, Status: resp.StatusCode, Body: strings.TrimSpace(string(data))}
		}
		telemetry.IncGitHubAPI("ok")
		if out != nil && len(data) > 0 {
			return json.Unmarshal(data, out)
		}
		return nil
	}
}

// retryAfter derives the wait for a 429 response from Retry-After (seconds
// or HTTP date), falling back to capped exponential backoff.
func retryAfter(resp *http.Response, attempt int) time.Duration {
	const maxWait = 30 * time.Second
	if raw := strings.TrimSpace(resp.Header.Get("Retry-After")); raw != "" {
		if secs, err := strconv.Atoi(raw); err == nil && secs >= 0 {
			d := time.Duration(secs) * time.Second
			if d > maxWait {
				return maxWait
			}
			return d
		}
		if at, err := http.ParseTime(raw); err == nil {
			d := time.Until(at)
			if d < 0 {
				return 0
			}
			if d > maxWait {
				return maxWait
			}
			return d
		}
	}
	return time.Duration(100*(1<<attempt)) * time.Millisecond
}

// maxPullRequestFiles is GitHub's API cap for a pull request's changed files.
const maxPullRequestFiles = 3000

// ListPullRequestFiles returns the changed file paths of a pull request,
// paginated 100 per page up to GitHub's 3000-file PR limit.
func (c *Client) ListPullRequestFiles(ctx context.Context, repo string, prNumber int) ([]string, error) {
	var files []string
	for page := 1; page <= maxPullRequestFiles/100 && len(files) < maxPullRequestFiles; page++ {
		var out []struct {
			Filename string `json:"filename"`
		}
		path := fmt.Sprintf("/repos/%s/pulls/%d/files?per_page=100&page=%d", repo, prNumber, page)
		if err := c.do(ctx, http.MethodGet, path, "", nil, &out); err != nil {
			return nil, err
		}
		for _, f := range out {
			files = append(files, f.Filename)
		}
		if len(out) < 100 || len(files) >= maxPullRequestFiles {
			break
		}
	}
	if len(files) > maxPullRequestFiles {
		files = files[:maxPullRequestFiles]
	}
	return files, nil
}

// PostCommitStatus creates a commit status (the coloured dot on a commit).
// state is one of error, failure, pending, success.
func (c *Client) PostCommitStatus(ctx context.Context, repo, sha, state, contextName, targetURL, description string) error {
	if len(description) > 140 {
		description = description[:140]
	}
	return c.do(ctx, http.MethodPost, "/repos/"+repo+"/statuses/"+sha, "", map[string]any{
		"state": state, "context": contextName,
		"target_url": targetURL, "description": description,
	}, nil)
}

// CompareFiles lists the paths changed between base and head via the compare
// API (three-dot: changes on head since the merge base). The API caps the
// files array, so very large diffs come back truncated — path filters then
// evaluate a subset, matching what GitHub itself can see.
func (c *Client) CompareFiles(ctx context.Context, repo, base, head string) ([]string, error) {
	var out struct {
		Files []struct {
			Filename string `json:"filename"`
		} `json:"files"`
	}
	if err := c.do(ctx, http.MethodGet,
		"/repos/"+repo+"/compare/"+base+"..."+head, "", nil, &out); err != nil {
		return nil, err
	}
	files := make([]string, 0, len(out.Files))
	for _, f := range out.Files {
		files = append(files, f.Filename)
	}
	return files, nil
}

// HeadSHA resolves a branch (or ref) to its head commit sha.
func (c *Client) HeadSHA(ctx context.Context, repo, ref string) (string, error) {
	var out struct {
		SHA string `json:"sha"`
	}
	if err := c.do(ctx, http.MethodGet, "/repos/"+repo+"/commits/"+ref, "", nil, &out); err != nil {
		return "", err
	}
	return out.SHA, nil
}

// PullRequestInfo is the subset of GET /repos/{repo}/pulls/{n} needed to
// rebuild a webhook-shaped event payload for a manually dispatched run.
type PullRequestInfo struct {
	Number    int
	Title     string
	UserLogin string
	Head      struct {
		Ref          string
		SHA          string
		RepoFullName string
		RepoFork     bool
	}
	Base struct {
		Ref string
		SHA string
	}
}

// PullRequest fetches pull request metadata; repo may be deleted on the head
// side, in which case RepoFullName comes back empty.
func (c *Client) PullRequest(ctx context.Context, repo string, number int) (*PullRequestInfo, error) {
	var raw struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
		User   struct {
			Login string `json:"login"`
		} `json:"user"`
		Head struct {
			Ref  string `json:"ref"`
			SHA  string `json:"sha"`
			Repo *struct {
				FullName string `json:"full_name"`
				Fork     bool   `json:"fork"`
			} `json:"repo"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"base"`
	}
	if err := c.do(ctx, http.MethodGet, "/repos/"+repo+"/pulls/"+strconv.Itoa(number), "", nil, &raw); err != nil {
		return nil, err
	}
	pr := &PullRequestInfo{Number: raw.Number, Title: raw.Title, UserLogin: raw.User.Login}
	pr.Head.Ref, pr.Head.SHA = raw.Head.Ref, raw.Head.SHA
	if raw.Head.Repo != nil {
		pr.Head.RepoFullName = raw.Head.Repo.FullName
		pr.Head.RepoFork = raw.Head.Repo.Fork
	}
	pr.Base.Ref, pr.Base.SHA = raw.Base.Ref, raw.Base.SHA
	return pr, nil
}

// WorkflowFile is a workflow discovered under .github/workflows.
type WorkflowFile struct {
	Path string
	Name string
}

// TreeEntry is one node from a recursive git-tree listing.
type TreeEntry struct {
	Path string
	Type string
}

// TreeEntries lists every blob/tree path under the repo at ref via the git
// trees API — one call covers the whole checkout.
func (c *Client) TreeEntries(ctx context.Context, repo, ref string) ([]TreeEntry, error) {
	var out struct {
		Tree []struct {
			Path string `json:"path"`
			Type string `json:"type"`
		} `json:"tree"`
	}
	if err := c.do(ctx, http.MethodGet, "/repos/"+repo+"/git/trees/"+ref+"?recursive=1", "", nil, &out); err != nil {
		return nil, err
	}
	entries := make([]TreeEntry, 0, len(out.Tree))
	for _, e := range out.Tree {
		entries = append(entries, TreeEntry{Path: e.Path, Type: e.Type})
	}
	return entries, nil
}

// ListWorkflowFiles returns workflow file paths under .github/workflows at ref.
func (c *Client) ListWorkflowFiles(ctx context.Context, repo, ref string) ([]WorkflowFile, error) {
	entries, err := c.TreeEntries(ctx, repo, ref)
	if err != nil {
		return nil, err
	}
	var files []WorkflowFile
	for _, e := range entries {
		if e.Type != "blob" || !strings.HasPrefix(e.Path, ".github/workflows/") {
			continue
		}
		name := strings.TrimPrefix(e.Path, ".github/workflows/")
		if strings.Contains(name, "/") ||
			(!strings.HasSuffix(name, ".yml") && !strings.HasSuffix(name, ".yaml")) {
			continue
		}
		files = append(files, WorkflowFile{Path: e.Path, Name: name})
	}
	return files, nil
}

// ManifestConversion is the credential bundle GitHub returns when a
// manifest-flow code is converted into a registered app.
type ManifestConversion struct {
	ID            int64  `json:"id"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	PEM           string `json:"pem"`
	WebhookSecret string `json:"webhook_secret"`
	HTMLURL       string `json:"html_url"`
}

// ConvertManifestCode exchanges the code GitHub appends to the manifest
// redirect URL for the new app's credentials. Unauthenticated by design.
func (c *Client) ConvertManifestCode(ctx context.Context, code string) (ManifestConversion, error) {
	var out ManifestConversion
	err := c.do(ctx, http.MethodPost, "/app-manifests/"+code+"/conversions", "", nil, &out)
	return out, err
}

// FileContent downloads a file's raw content at ref.
func (c *Client) FileContent(ctx context.Context, repo, path, ref string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.base+"/repos/"+repo+"/contents/"+path+"?ref="+ref, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github.raw")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		telemetry.IncGitHubAPI("error")
		return "", err
	}
	defer resp.Body.Close()
	if rem := resp.Header.Get("X-RateLimit-Remaining"); rem != "" {
		if n, err := strconv.Atoi(rem); err == nil {
			telemetry.SetGitHubRateLimit(n)
		}
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		telemetry.IncGitHubAPI("error")
		return "", fmt.Errorf("github contents %s: %d %s", path, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	telemetry.IncGitHubAPI("ok")
	return string(data), nil
}
