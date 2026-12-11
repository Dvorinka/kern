package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DeviceFlow proves which GitHub account a person controls without KERN
// ever handling their password: GitHub's OAuth device flow, driven with a
// GitHub App's (or OAuth App's) public client id. Device flow must be
// enabled in the app's settings. No client secret is involved.
type DeviceFlow struct {
	ClientID string
	// WebURL hosts /login/device (https://github.com or a GHES host);
	// APIURL serves GET /user.
	WebURL, APIURL string
	HTTP           *http.Client
}

// DeviceCode is what the person types at VerificationURI.
type DeviceCode struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

// ErrAuthorizationPending means the person has not approved yet; poll again
// after the interval. ErrSlowDown asks for a longer interval.
var (
	ErrAuthorizationPending = errors.New("authorization_pending")
	ErrSlowDown             = errors.New("slow_down")
)

// WebURLFor derives the device-flow host from the REST API base:
// api.github.com -> github.com, https://ghes/api/v3 -> https://ghes.
func WebURLFor(apiBase string) string {
	apiBase = strings.TrimRight(apiBase, "/")
	if apiBase == "" || apiBase == "https://api.github.com" {
		return "https://github.com"
	}
	return strings.TrimSuffix(apiBase, "/api/v3")
}

func (d DeviceFlow) client() *http.Client {
	if d.HTTP != nil {
		return d.HTTP
	}
	return &http.Client{Timeout: 15 * time.Second}
}

func (d DeviceFlow) postForm(ctx context.Context, path string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(d.WebURL, "/")+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := d.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("github %s: %d %s", path, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	return json.Unmarshal(data, out)
}

// Start opens a device authorization.
func (d DeviceFlow) Start(ctx context.Context) (DeviceCode, error) {
	var out struct {
		DeviceCode
		Error string `json:"error"`
	}
	if err := d.postForm(ctx, "/login/device/code", url.Values{"client_id": {d.ClientID}}, &out); err != nil {
		return DeviceCode{}, err
	}
	if out.Error != "" || out.DeviceCode.DeviceCode == "" {
		return DeviceCode{}, fmt.Errorf("github device flow: %s (is device flow enabled for this app?)", first(out.Error, "no device code"))
	}
	return out.DeviceCode, nil
}

// Poll exchanges an approved device code for a user access token.
func (d DeviceFlow) Poll(ctx context.Context, deviceCode string) (string, error) {
	var out struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	err := d.postForm(ctx, "/login/oauth/access_token", url.Values{
		"client_id":   {d.ClientID},
		"device_code": {deviceCode},
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
	}, &out)
	if err != nil {
		return "", err
	}
	switch out.Error {
	case "":
		if out.AccessToken == "" {
			return "", errors.New("github returned no access token")
		}
		return out.AccessToken, nil
	case "authorization_pending":
		return "", ErrAuthorizationPending
	case "slow_down":
		return "", ErrSlowDown
	default:
		return "", fmt.Errorf("github device flow: %s", out.Error)
	}
}

// User resolves a user access token to the account that approved it.
func (d DeviceFlow) User(ctx context.Context, token string) (login string, id int64, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(d.APIURL, "/")+"/user", nil)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := d.client().Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("github /user: %s", resp.Status)
	}
	var u struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&u); err != nil {
		return "", 0, err
	}
	if u.Login == "" || u.ID == 0 {
		return "", 0, errors.New("github /user returned no account")
	}
	return u.Login, u.ID, nil
}

func first(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
