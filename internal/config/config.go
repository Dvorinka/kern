// Package config loads runtime configuration from the environment.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the full control-plane configuration.
type Config struct {
	Env            string
	// EnvFile is the optional managed ENV file path for runtime settings
	// writeback (KERN_ENV_FILE). Empty disables writeback and reports unconfigured.
	EnvFile        string
	HTTPAddr       string
	TLSCert        string
	TLSKey         string
	DatabaseURL    string
	BlobDir        string
	SessionSecret         string
	SessionSecretPrevious string
	SecretKey             []byte
	SecretKeyPrevious     []byte
	BootstrapEmail string
	BootstrapPass  string
	BootstrapOrg   string
	PublicBaseURL  string
	PreviewBaseURL string

	// OIDCIssuerKeyFile is a PEM RSA/P-256 private key enabling job OIDC
	// token issuance. Empty disables the feature cleanly.
	OIDCIssuerKeyFile string
	// OIDCIssuerURL overrides the issuer value in discovery/JWTs. Empty uses
	// PublicBaseURL.
	OIDCIssuerURL string

	// Generic OIDC SSO sign-in (R7.1). OIDCSSOIssuer empty disables SSO;
	// local password login stays enabled as break-glass.
	OIDCSSOIssuer       string
	OIDCSSOClientID     string
	OIDCSSOClientSecret string
	OIDCSSORedirectURL  string
	OIDCSSOScopes       []string
	OIDCSSORoleClaim    string
	OIDCSSORoleMap      map[string]string
	OIDCSSODefaultRole  string
	OIDCSSOJIT          bool

	// AllowOrgCreate gates POST /orgs (existing org owners create a new org
	// and become its owner). Default true; KERN_ALLOW_ORG_CREATE=false hides
	// and refuses it for single-tenant deployments.
	AllowOrgCreate bool
	// OrgBlobQuotaMB caps total live artifact bytes per organization
	// (KERN_ORG_BLOB_QUOTA_MB, 0 = unlimited).
	OrgBlobQuotaMB int64
	// OrgMaxRunsPerHour caps new runs per organization per rolling hour
	// (KERN_ORG_MAX_RUNS_PER_HOUR, 0 = unlimited).
	OrgMaxRunsPerHour int

	GitHub          GitHubConfig
	RunnerJoinToken string
	RunnerTokenTTL  time.Duration
	SessionTTL      time.Duration
	SchedulerTick   time.Duration
	JobLease        time.Duration
	MaxJobAttempts  int
	LogRetention    time.Duration
	SourceRetention time.Duration
	// ArtifactRetentionDays is the default artifact expiry in days when uploads
	// omit retention_days (KERN_ARTIFACT_RETENTION_DAYS, default 30, 1..365).
	ArtifactRetentionDays int
	CacheMaxAge           time.Duration
	// CacheProjectMaxBytes caps the total actions/cache storage per project
	// (KERN_CACHE_PROJECT_MAX_BYTES). When a save pushes the project over the
	// cap, least-recently-used entries are evicted until it fits — GitHub's
	// 10 GiB per-repository policy. 0 disables the cap.
	CacheProjectMaxBytes int64
	// CacheMaxBytes caps a single actions/cache archive (KERN_CACHE_MAX_BYTES),
	// enforced at save time; oversized uploads are refused. The 10 GiB default
	// avoids rejecting legitimate large rust-cache saves (#290). 0 disables the cap.
	CacheMaxBytes int64
	// CASProjectMaxBytes caps built-in CAS remote build cache per project
	// (KERN_CAS_PROJECT_MAX_BYTES, default 10 GiB, 0 disables).
	CASProjectMaxBytes int64
	// CASRetention is the TTL for CAS entries (KERN_CAS_RETENTION, default 168h).
	CASRetention time.Duration
	// UnmatchedJobTTL optionally fails queued jobs that match zero eligible
	// online runners after this duration (KERN_UNMATCHED_JOB_TTL, default 0=off).
	UnmatchedJobTTL time.Duration
	// BlobMinFreePercent is the free-space floor for the blob filesystem
	// (KERN_BLOB_MIN_FREE_PERCENT). Below it the janitor evicts
	// least-recently-used cache entries across all projects until the floor
	// holds again. 0 disables it.
	BlobMinFreePercent int
	// SourceMaxBytes caps one kern exec workspace upload (KERN_SOURCE_MAX_BYTES).
	// The 100 MB decimal default matches the common Cloudflare edge upload
	// ceiling; 0 disables the server-side cap.
	SourceMaxBytes   int64
	WebhookRetention time.Duration
	// WebhookIgnoredRetention drops ignored webhook_deliveries rows
	// (KERN_WEBHOOK_IGNORED_RETENTION). 0 disables it.
	WebhookIgnoredRetention time.Duration
	// WebhookProcessedPayloadTTL trims full JSON payloads on processed
	// webhook_deliveries rows to a metadata stub after this age
	// (KERN_WEBHOOK_PROCESSED_PAYLOAD_TTL). Failed rows keep full payloads.
	WebhookProcessedPayloadTTL time.Duration
	AuditRetention             time.Duration
	NotifyRetention            time.Duration
	// WorkflowVersionRetention prunes unreferenced old workflow_versions rows
	// (KERN_WORKFLOW_VERSION_RETENTION). 0 disables pruning.
	WorkflowVersionRetention time.Duration
	// TestResultsRetention prunes test_results rows older than this
	// (KERN_TEST_RESULTS_RETENTION). 0 disables pruning.
	TestResultsRetention time.Duration
	// StepSpecRetention clears steps.spec on terminal runs older than this
	// (KERN_STEP_SPEC_RETENTION). 0 disables trimming.
	StepSpecRetention time.Duration
	// DeployAllowPrivate allows post-deploy health-check URLs to target
	// private, loopback or metadata addresses (KERN_DEPLOY_ALLOW_PRIVATE).
	// Default false keeps the notify_url-style SSRF guard active.
	DeployAllowPrivate bool
	AllowedOrigins     []string
	// TrustedProxies lists proxy IPs/CIDRs permitted to supply X-Forwarded-For
	// (KERN_TRUSTED_PROXIES, comma-separated). Empty trusts no proxy headers.
	TrustedProxies []string
	DefaultImage       string
	// Arm64Image substitutes DefaultImage for jobs claimed by arm64 runners
	// (KERN_ARM64_IMAGE). Empty disables substitution.
	Arm64Image string
	WebDir     string
	// ReleaseRepo is the "owner/name" slug checked for newer releases on the
	// settings page. Empty disables nothing — the endpoint just falls back.
	ReleaseRepo string
	// GeoIPURL is the opt-in lookup template resolving runner egress IPs to
	// coarse locations ("{ip}" placeholder; empty ip queries the control
	// plane's own egress). Empty, "off" or "none" leaves remote GeoIP off.
	GeoIPURL string
	// GeoIPMMDB is an optional local MaxMind City .mmdb database. It resolves
	// runner IPs without any third-party request.
	GeoIPMMDB string
	// GeocodeURL is the opt-in reverse-geocoding template for the runner map
	// editor ({lat}/{lon} placeholders). Empty leaves reverse geocoding off.
	GeocodeURL string
	// CSPCloudflareInsights adds static.cloudflareinsights.com to script-src.
	// Off by default so the console contacts no third party on its own.
	CSPCloudflareInsights bool
	// BlobS3, when Bucket is set, selects the S3/MinIO blob driver instead of
	// the filesystem. AccessKey/SecretKey may stay empty to use the ambient
	// AWS credential chain (env, IAM).
	BlobS3 struct {
		Endpoint  string
		Region    string
		Bucket    string
		Prefix    string
		AccessKey string
		SecretKey string
		Secure    bool
		PathStyle bool
	}
}

type GitHubConfig struct {
	AppID         string
	PrivateKeyPEM string
	WebhookSecret string
	APIBaseURL    string
	// StatusToken is a PAT used for the token-based (M4-lite) integration:
	// commit statuses and, for private repos, workflow discovery.
	StatusToken string
	// ClientID is a GitHub App (or OAuth App) client id with device flow
	// enabled. Contributor invites use it to prove the claimant's account.
	ClientID string
}

// Load reads configuration and validates the required values.
func Load() (*Config, error) {
	cfg := &Config{
		Env:                        env("KERN_ENV", "development"),
		EnvFile:                    env("KERN_ENV_FILE", ""),
		HTTPAddr:                   env("KERN_HTTP_ADDR", ":8080"),
		TLSCert:             env("KERN_TLS_CERT", ""),
		TLSKey:              env("KERN_TLS_KEY", ""),
		DatabaseURL:         env("KERN_DATABASE_URL", "postgres://kern:kern@localhost:5432/kern?sslmode=disable"),
		BlobDir:             env("KERN_BLOB_DIR", "/var/lib/kern/blobs"),
		SessionSecret:              env("KERN_SESSION_SECRET", ""),
		SessionSecretPrevious:      env("KERN_SESSION_SECRET_PREVIOUS", ""),
		SecretKey:                  []byte(env("KERN_SECRET_KEY", "")),
		SecretKeyPrevious:          []byte(env("KERN_SECRET_KEY_PREVIOUS", "")),
		BootstrapEmail:      env("KERN_BOOTSTRAP_EMAIL", ""),
		BootstrapPass:       env("KERN_BOOTSTRAP_PASSWORD", ""),
		BootstrapOrg:        env("KERN_BOOTSTRAP_ORG", "kern"),
		PublicBaseURL:       strings.TrimRight(env("KERN_PUBLIC_URL", "http://localhost:8080"), "/"),
		PreviewBaseURL:      strings.TrimRight(env("KERN_PREVIEW_URL", ""), "/"),
		OIDCIssuerKeyFile:   env("KERN_OIDC_ISSUER_KEY_FILE", ""),
		OIDCIssuerURL:       strings.TrimRight(env("KERN_OIDC_ISSUER_URL", ""), "/"),
		OIDCSSOIssuer:       strings.TrimRight(env("KERN_OIDC_ISSUER", ""), "/"),
		OIDCSSOClientID:     env("KERN_OIDC_CLIENT_ID", ""),
		OIDCSSOClientSecret: env("KERN_OIDC_CLIENT_SECRET", ""),
		OIDCSSORedirectURL:  env("KERN_OIDC_REDIRECT_URL", ""),
		OIDCSSOScopes:       splitScopes(env("KERN_OIDC_SCOPES", "openid profile email")),
		OIDCSSORoleClaim:    env("KERN_OIDC_ROLE_CLAIM", "groups"),
		OIDCSSODefaultRole:  strings.ToLower(env("KERN_OIDC_DEFAULT_ROLE", "member")),
		OIDCSSOJIT:          boolEnv("KERN_OIDC_JIT", false),
		AllowOrgCreate:      boolEnv("KERN_ALLOW_ORG_CREATE", true),
		OrgBlobQuotaMB:      int64Env("KERN_ORG_BLOB_QUOTA_MB", 0),
		OrgMaxRunsPerHour:   integer("KERN_ORG_MAX_RUNS_PER_HOUR", 0),
		GitHub: GitHubConfig{
			AppID:         env("KERN_GITHUB_APP_ID", ""),
			PrivateKeyPEM: strings.ReplaceAll(env("KERN_GITHUB_APP_PRIVATE_KEY", ""), `\n`, "\n"),
			WebhookSecret: env("KERN_GITHUB_WEBHOOK_SECRET", ""),
			APIBaseURL:    env("KERN_GITHUB_API_URL", "https://api.github.com"),
			StatusToken:   env("KERN_GITHUB_TOKEN", ""),
			ClientID:      env("KERN_GITHUB_CLIENT_ID", ""),
		},
		RunnerJoinToken:          "",
		RunnerTokenTTL:           duration("KERN_RUNNER_TOKEN_TTL", 24*time.Hour),
		SessionTTL:               duration("KERN_SESSION_TTL", 14*24*time.Hour),
		SchedulerTick:            duration("KERN_SCHEDULER_TICK", 2*time.Second),
		JobLease:                 duration("KERN_JOB_LEASE", 90*time.Second),
		MaxJobAttempts:           integer("KERN_MAX_JOB_ATTEMPTS", 3),
		LogRetention:             duration("KERN_LOG_RETENTION", 30*24*time.Hour),
		SourceRetention:          duration("KERN_SOURCE_RETENTION", 30*24*time.Hour),
		ArtifactRetentionDays:    min(max(integer("KERN_ARTIFACT_RETENTION_DAYS", 30), 1), 365),
		CacheMaxAge:              duration("KERN_CACHE_MAX_AGE", 7*24*time.Hour),
		CacheProjectMaxBytes:     int64Env("KERN_CACHE_PROJECT_MAX_BYTES", 10<<30),
		CacheMaxBytes:            int64Env("KERN_CACHE_MAX_BYTES", 10<<30),
		CASProjectMaxBytes:       int64Env("KERN_CAS_PROJECT_MAX_BYTES", 10<<30),
		CASRetention:             duration("KERN_CAS_RETENTION", 7*24*time.Hour),
		UnmatchedJobTTL:          duration("KERN_UNMATCHED_JOB_TTL", 0),
		BlobMinFreePercent:       integer("KERN_BLOB_MIN_FREE_PERCENT", 15),
		SourceMaxBytes:           int64Env("KERN_SOURCE_MAX_BYTES", 100_000_000),
		WebhookRetention:           duration("KERN_WEBHOOK_RETENTION", 30*24*time.Hour),
		WebhookIgnoredRetention:    duration("KERN_WEBHOOK_IGNORED_RETENTION", 72*time.Hour),
		WebhookProcessedPayloadTTL: duration("KERN_WEBHOOK_PROCESSED_PAYLOAD_TTL", 24*time.Hour),
		AuditRetention:             duration("KERN_AUDIT_RETENTION", 365*24*time.Hour),
		NotifyRetention:            duration("KERN_NOTIFY_RETENTION", 30*24*time.Hour),
		WorkflowVersionRetention:   duration("KERN_WORKFLOW_VERSION_RETENTION", 90*24*time.Hour),
		TestResultsRetention:       duration("KERN_TEST_RESULTS_RETENTION", 30*24*time.Hour),
		StepSpecRetention:          duration("KERN_STEP_SPEC_RETENTION", 168*time.Hour),
		DeployAllowPrivate:       boolEnv("KERN_DEPLOY_ALLOW_PRIVATE", false),
		AllowedOrigins:           splitList(env("KERN_ALLOWED_ORIGINS", "http://localhost:5173,http://localhost:8081")),
		TrustedProxies:           splitList(env("KERN_TRUSTED_PROXIES", "")),
		DefaultImage:             env("KERN_DEFAULT_IMAGE", "ubuntu:24.04"),
		Arm64Image:               env("KERN_ARM64_IMAGE", ""),
		WebDir:                   env("KERN_WEB_DIR", ""),
		ReleaseRepo:              env("KERN_RELEASE_REPO", "Dvorinka/kern"),
		GeoIPURL:                 env("KERN_GEOIP_URL", ""),
		GeoIPMMDB:                env("KERN_GEOIP_MMDB", ""),
		GeocodeURL:               env("KERN_GEOCODE_URL", ""),
		CSPCloudflareInsights:    boolEnv("KERN_CSP_CLOUDFLARE_INSIGHTS", false),
	}
	if cfg.GeoIPMMDB != "" {
		if _, err := os.Stat(cfg.GeoIPMMDB); err != nil {
			return nil, fmt.Errorf("KERN_GEOIP_MMDB: %w", err)
		}
	}
	cfg.BlobS3.Endpoint = env("KERN_BLOB_S3_ENDPOINT", "")
	cfg.BlobS3.Region = env("KERN_BLOB_S3_REGION", "us-east-1")
	cfg.BlobS3.Bucket = env("KERN_BLOB_S3_BUCKET", "")
	cfg.BlobS3.Prefix = env("KERN_BLOB_S3_PREFIX", "")
	cfg.BlobS3.AccessKey = env("KERN_BLOB_S3_ACCESS_KEY", "")
	cfg.BlobS3.SecretKey = env("KERN_BLOB_S3_SECRET_KEY", "")
	cfg.BlobS3.Secure = env("KERN_BLOB_S3_SECURE", "true") != "false"
	// Path-style is required by MinIO and most S3-compatible services; AWS
	// virtual-hosted style is implied when the endpoint is left at AWS.
	cfg.BlobS3.PathStyle = env("KERN_BLOB_S3_PATH_STYLE",
		strconv.FormatBool(cfg.BlobS3.Endpoint != "" && !strings.HasSuffix(cfg.BlobS3.Endpoint, "amazonaws.com"))) == "true"

	if f := env("KERN_GITHUB_APP_PRIVATE_KEY_FILE", ""); f != "" {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("KERN_GITHUB_APP_PRIVATE_KEY_FILE: %w", err)
		}
		cfg.GitHub.PrivateKeyPEM = string(data)
	}
	if rawJoin, ok := os.LookupEnv("KERN_RUNNER_JOIN_TOKEN"); !ok || strings.TrimSpace(rawJoin) == "" {
		if cfg.Env == "development" {
			cfg.RunnerJoinToken = "kern-runner-join"
		} else {
			cfg.RunnerJoinToken = ""
		}
	} else {
		trimmed := strings.TrimSpace(rawJoin)
		if strings.EqualFold(trimmed, "off") || strings.EqualFold(trimmed, "disabled") {
			cfg.RunnerJoinToken = ""
		} else {
			cfg.RunnerJoinToken = trimmed
		}
	}
	if cfg.Env != "development" && cfg.RunnerJoinToken == "kern-runner-join" {
		return nil, fmt.Errorf("KERN_RUNNER_JOIN_TOKEN must not use the default development token in %s (set a random secret or 'off')", cfg.Env)
	}
	if len(cfg.SessionSecret) < 32 {
		if cfg.Env == "development" {
			cfg.SessionSecret = "dev-only-session-secret-please-change-0123456789"
		} else {
			return nil, fmt.Errorf("KERN_SESSION_SECRET must be at least 32 characters")
		}
	}
	if len(cfg.SecretKey) != 32 {
		if cfg.Env == "development" {
			// Deterministic development key; production requires a real 32-byte key.
			cfg.SecretKey = []byte("kern-development-secret-key-0001")
		} else {
			return nil, fmt.Errorf("KERN_SECRET_KEY must be exactly 32 bytes (AES-256)")
		}
	}
	if len(cfg.SecretKeyPrevious) > 0 && len(cfg.SecretKeyPrevious) != 32 {
		return nil, fmt.Errorf("KERN_SECRET_KEY_PREVIOUS must be empty or exactly 32 bytes (AES-256)")
	}
	if (cfg.TLSCert == "") != (cfg.TLSKey == "") {
		return nil, fmt.Errorf("KERN_TLS_CERT and KERN_TLS_KEY must be set together")
	}
	if cfg.TLSCert != "" {
		for key, path := range map[string]string{"KERN_TLS_CERT": cfg.TLSCert, "KERN_TLS_KEY": cfg.TLSKey} {
			if _, err := os.Stat(path); err != nil {
				return nil, fmt.Errorf("%s: %w", key, err)
			}
		}
	}
	if cfg.OrgBlobQuotaMB < 0 {
		return nil, fmt.Errorf("KERN_ORG_BLOB_QUOTA_MB must be >= 0")
	}
	if cfg.OrgMaxRunsPerHour < 0 {
		return nil, fmt.Errorf("KERN_ORG_MAX_RUNS_PER_HOUR must be >= 0")
	}
	if cfg.BootstrapEmail == "" {
		cfg.BootstrapEmail = "admin@kern.local"
	}
	if cfg.BootstrapPass == "" {
		cfg.BootstrapPass = "kern-admin-password"
	}
	if err := validateOIDCSSO(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

func validRole(role string) bool {
	switch role {
	case "owner", "admin", "member":
		return true
	}
	return false
}

// validateOIDCSSO validates generic OIDC SSO settings. An empty issuer keeps
// the feature off and skips validation; a configured issuer requires the
// client, redirect URL, a valid default role and a valid group:role map.
func validateOIDCSSO(cfg *Config) error {
	if strings.TrimSpace(cfg.OIDCSSOIssuer) == "" {
		return nil
	}
	if strings.TrimSpace(cfg.OIDCSSOClientID) == "" {
		return fmt.Errorf("KERN_OIDC_CLIENT_ID is required when KERN_OIDC_ISSUER is set")
	}
	if strings.TrimSpace(cfg.OIDCSSORedirectURL) == "" {
		return fmt.Errorf("KERN_OIDC_REDIRECT_URL is required when KERN_OIDC_ISSUER is set")
	}
	if !validRole(cfg.OIDCSSODefaultRole) {
		return fmt.Errorf("KERN_OIDC_DEFAULT_ROLE must be owner, admin or member")
	}
	roleMap, err := parseRoleMap(os.Getenv("KERN_OIDC_ROLE_MAP"))
	if err != nil {
		return fmt.Errorf("KERN_OIDC_ROLE_MAP: %w", err)
	}
	cfg.OIDCSSORoleMap = roleMap
	if strings.TrimSpace(cfg.OIDCSSORoleClaim) == "" {
		cfg.OIDCSSORoleClaim = "groups"
	}
	return nil
}

func parseRoleMap(raw string) (map[string]string, error) {
	out := map[string]string{}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		i := strings.LastIndex(entry, ":")
		if i <= 0 || i == len(entry)-1 {
			return nil, fmt.Errorf("entry %q must be group:role", entry)
		}
		group := strings.TrimSpace(entry[:i])
		role := strings.ToLower(strings.TrimSpace(entry[i+1:]))
		if group == "" {
			return nil, fmt.Errorf("entry %q has an empty group", entry)
		}
		if !validRole(role) {
			return nil, fmt.Errorf("entry %q has invalid role %q (want owner, admin or member)", entry, role)
		}
		out[group] = role
	}
	return out, nil
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func duration(key string, def time.Duration) time.Duration {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}

func int64Env(key string, def int64) int64 {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n
		}
	}
	return def
}

func boolEnv(key string, def bool) bool {
	if v, ok := os.LookupEnv(key); !ok || v == "" {
		return def
	} else {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		}
	}
	return def
}

func integer(key string, def int) int {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func splitList(v string) []string {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// splitScopes accepts OIDC scope strings in the standard space-separated
// form (also tolerating commas) and deduplicates entries in order.
func splitScopes(v string) []string {
	fields := strings.FieldsFunc(v, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == ','
	})
	seen := map[string]bool{}
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f == "" || seen[f] {
			continue
		}
		seen[f] = true
		out = append(out, f)
	}
	return out
}
