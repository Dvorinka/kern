package api

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/store"
)

const (
	defaultDeploymentHealthTimeoutSeconds = 10
	maxDeploymentHealthTimeoutSeconds     = 120
)

// validateDeploymentHealthURL is the write-time half of the health-check SSRF
// guard. Empty is allowed (no health check). Unless allowPrivate is set, the
// URL must be http(s), carry no credentials, and its literal host must be a
// public address (not loopback, private, link-local or metadata). Hostnames
// that resolve privately are rejected at dial time by deploymentSafeDial.
func validateDeploymentHealthURL(raw string, allowPrivate bool) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	if len(v) > 2048 {
		return "", fmt.Errorf("health_url must be at most 2048 characters")
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", fmt.Errorf("health_url must be an http(s) URL")
	}
	if u.User != nil {
		return "", fmt.Errorf("health_url must not include credentials")
	}
	if allowPrivate {
		return v, nil
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		host == "metadata" || host == "metadata.google.internal" {
		return "", fmt.Errorf("health_url must not target a private or loopback address")
	}
	if ip := net.ParseIP(host); ip != nil && !publicNotifyIP(ip) {
		return "", fmt.Errorf("health_url must not target a private, loopback or metadata address")
	}
	return v, nil
}

// normalizeDeploymentHealth validates health check options with defaults.
func normalizeDeploymentHealth(rawURL string, timeoutSeconds, expectedStatus int, allowPrivate bool) (string, int, int, error) {
	u, err := validateDeploymentHealthURL(rawURL, allowPrivate)
	if err != nil {
		return "", 0, 0, err
	}
	if timeoutSeconds < 0 {
		return "", 0, 0, fmt.Errorf("health_timeout_seconds must be between 0 and %d", maxDeploymentHealthTimeoutSeconds)
	}
	if timeoutSeconds == 0 {
		timeoutSeconds = defaultDeploymentHealthTimeoutSeconds
	}
	if timeoutSeconds > maxDeploymentHealthTimeoutSeconds {
		return "", 0, 0, fmt.Errorf("health_timeout_seconds must be between 1 and %d", maxDeploymentHealthTimeoutSeconds)
	}
	if expectedStatus == 0 {
		expectedStatus = http.StatusOK
	}
	if expectedStatus < 100 || expectedStatus > 599 {
		return "", 0, 0, fmt.Errorf("health_expected_status must be between 100 and 599")
	}
	return u, timeoutSeconds, expectedStatus, nil
}

// deploymentSafeDial resolves the target once and dials a checked public IP
// unless allowPrivate is set, so DNS rebinding and redirects cannot swap in a
// loopback/private/metadata target after validation.
func deploymentSafeDial(allowPrivate bool) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if allowPrivate {
		return (&net.Dialer{}).DialContext
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if ip := net.ParseIP(host); ip != nil {
			if !publicNotifyIP(ip) {
				return nil, fmt.Errorf("health_url target %s is not a public address", host)
			}
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		}
		ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		for _, ip := range ips {
			if publicNotifyIP(ip) {
				var d net.Dialer
				return d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			}
		}
		return nil, fmt.Errorf("health_url host %s resolves only to non-public addresses", host)
	}
}

// CheckDeploymentHealth performs one post-deploy HTTP GET and reports whether
// the response matched expectedStatus. It never bypasses the SSRF guard unless
// allowPrivate is explicitly set (KERN_DEPLOY_ALLOW_PRIVATE).
func CheckDeploymentHealth(ctx context.Context, rawURL string, timeout time.Duration, expectedStatus int, allowPrivate bool) (healthy bool, status, detail string) {
	u, err := validateDeploymentHealthURL(rawURL, allowPrivate)
	if err != nil {
		return false, "unhealthy", err.Error()
	}
	if u == "" {
		return false, "unhealthy", "health_url is empty"
	}
	if timeout <= 0 {
		timeout = defaultDeploymentHealthTimeoutSeconds * time.Second
	}
	if timeout > maxDeploymentHealthTimeoutSeconds*time.Second {
		timeout = maxDeploymentHealthTimeoutSeconds * time.Second
	}
	if expectedStatus == 0 {
		expectedStatus = http.StatusOK
	}
	client := &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext:         deploymentSafeDial(allowPrivate),
			TLSHandshakeTimeout: 10 * time.Second,
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return false, "unhealthy", "health check request failed: " + err.Error()
	}
	req.Header.Set("User-Agent", "kern-deploy-health/1")
	resp, err := client.Do(req)
	if err != nil {
		return false, "unhealthy", "health check request failed: " + err.Error()
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode == expectedStatus {
		return true, "healthy", fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	return false, "unhealthy", fmt.Sprintf("expected HTTP %d, got HTTP %d", expectedStatus, resp.StatusCode)
}

// scheduleDeploymentHealthCheck runs the optional health check asynchronously
// under a bounded worker pool so job-finish requests and scheduler ticks never
// wait on it.
func (s *Server) scheduleDeploymentHealthCheck(ctx context.Context, jobID uuid.UUID) {
	if s == nil || s.Store == nil {
		return
	}
	s.deployHealthOnce.Do(func() {
		if s.deployHealthSem == nil {
			s.deployHealthSem = make(chan struct{}, 4)
		}
	})
	select {
	case s.deployHealthSem <- struct{}{}:
		go func() {
			defer func() { <-s.deployHealthSem }()
			checkCtx, cancel := context.WithTimeout(context.Background(), (maxDeploymentHealthTimeoutSeconds+10)*time.Second)
			defer cancel()
			s.checkDeploymentHealthForJob(checkCtx, jobID)
		}()
	default:
		if s.Log != nil {
			s.Log.Debug("dropping deployment health check; worker pool full",
				zap.String("job", jobID.String()))
		}
	}
}

// checkDeploymentHealthForJob claims and runs the health check for the job's
// deployment when it succeeded and has a health_url. Safe to call repeatedly.
func (s *Server) checkDeploymentHealthForJob(ctx context.Context, jobID uuid.UUID) {
	dep, err := s.Store.DeploymentForJob(ctx, jobID)
	if err != nil || dep.Status != "success" || dep.HealthURL == "" {
		return
	}
	claimed, err := s.Store.BeginDeploymentHealthCheck(ctx, dep.ID)
	if err != nil || !claimed {
		return
	}
	allowPrivate := s.Cfg != nil && s.Cfg.DeployAllowPrivate
	timeout := time.Duration(dep.HealthTimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = defaultDeploymentHealthTimeoutSeconds * time.Second
	}
	_, status, detail := CheckDeploymentHealth(ctx, dep.HealthURL, timeout, dep.HealthExpectedStatus, allowPrivate)
	if err := s.Store.SetDeploymentHealth(ctx, dep.ID, status, detail); err != nil && s.Log != nil {
		s.Log.Warn("record deployment health failed",
			zap.String("deployment", dep.ID.String()), zap.String("status", status), zap.Error(err))
	}
}

// performDeploymentHealthCheck runs and records a check for a deployment that
// has already been claimed by BeginDeploymentHealthCheck. Tests and workers
// share this path.
func (s *Server) performDeploymentHealthCheck(ctx context.Context, dep store.Deployment) (string, string) {
	allowPrivate := s.Cfg != nil && s.Cfg.DeployAllowPrivate
	timeout := time.Duration(dep.HealthTimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = defaultDeploymentHealthTimeoutSeconds * time.Second
	}
	_, status, detail := CheckDeploymentHealth(ctx, dep.HealthURL, timeout, dep.HealthExpectedStatus, allowPrivate)
	if err := s.Store.SetDeploymentHealth(ctx, dep.ID, status, detail); err != nil && s.Log != nil {
		s.Log.Warn("record deployment health failed",
			zap.String("deployment", dep.ID.String()), zap.String("status", status), zap.Error(err))
	}
	return status, detail
}
