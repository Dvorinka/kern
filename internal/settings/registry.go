// Package settings defines the single typed registry, precedence resolver,
// and atomic managed ENV file writer for KERN control-plane configuration.
package settings

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dvorinka/kern/internal/config"
)

type ValueType string

const (
	TypeString   ValueType = "string"
	TypeInt      ValueType = "int"
	TypeBool     ValueType = "bool"
	TypeDuration ValueType = "duration"
	TypeURL      ValueType = "url"
	TypeCSV      ValueType = "csv"
	TypeEnum     ValueType = "enum"
	TypeSecret   ValueType = "secret"
)

type Source string

const (
	SourceOverride Source = "override"
	SourceEnv      Source = "env"
	SourceDefault  Source = "default"
)

// SettingSpec describes one control-plane KERN_* configuration entry.
type SettingSpec struct {
	Key           string    `json:"key"`
	EnvVar        string    `json:"env_var"`
	Group         string    `json:"group"`
	Label         string    `json:"label"`
	Description   string    `json:"description"`
	Type          ValueType `json:"type"`
	Default       string    `json:"default"`
	Secret        bool      `json:"secret"`
	BootstrapOnly bool      `json:"bootstrap_only"`
	HotReload     bool      `json:"hot_reload"`
	Allowed       []string  `json:"allowed,omitempty"`
	Min           *int64    `json:"min,omitempty"`
	Max           *int64    `json:"max,omitempty"`
	Apply         func(cfg *config.Config, value string) error `json:"-"`
}

// GroupMeta gives stable display order and labels for UI/CLI grouping.
type GroupMeta struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

func int64Ptr(v int64) *int64 { return &v }

func Groups() []GroupMeta {
	return []GroupMeta{
		{ID: "general", Label: "General"},
		{ID: "auth_oidc", Label: "Auth & OIDC"},
		{ID: "github", Label: "GitHub"},
		{ID: "storage_blob", Label: "Storage & Cache"},
		{ID: "retention", Label: "Retention"},
		{ID: "quotas", Label: "Quotas"},
		{ID: "runners_scheduling", Label: "Runners & Scheduling"},
		{ID: "security_network", Label: "Security & Network"},
		{ID: "geo_ui", Label: "Geo & UI"},
		{ID: "bootstrap", Label: "Bootstrap (read-only)"},
	}
}

func parseBoolStrict(v string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("must be true or false")
	}
}

func splitCSVList(v string) []string {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func splitOIDCScopes(v string) []string {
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

var registryEntries = []SettingSpec{
	// Bootstrap-only (never persisted to DB or written by settings sync).
	{Key: "env", EnvVar: "KERN_ENV", Group: "bootstrap", Label: "Environment", Description: "Runtime mode (development or production).", Type: TypeEnum, Default: "development", BootstrapOnly: true, Allowed: []string{"development", "production"}},
	{Key: "env_file", EnvVar: "KERN_ENV_FILE", Group: "bootstrap", Label: "Managed ENV file", Description: "Path updated atomically on runtime setting writes.", Type: TypeString, Default: "", BootstrapOnly: true},
	{Key: "http_addr", EnvVar: "KERN_HTTP_ADDR", Group: "bootstrap", Label: "HTTP listen address", Description: "Listen socket for kern-api.", Type: TypeString, Default: ":8080", BootstrapOnly: true},
	{Key: "database_url", EnvVar: "KERN_DATABASE_URL", Group: "bootstrap", Label: "Database URL", Description: "PostgreSQL connection string.", Type: TypeSecret, Secret: true, BootstrapOnly: true},
	{Key: "session_secret", EnvVar: "KERN_SESSION_SECRET", Group: "bootstrap", Label: "Session secret", Description: "Primary HMAC secret for sessions and tokens.", Type: TypeSecret, Secret: true, BootstrapOnly: true},
	{Key: "session_secret_previous", EnvVar: "KERN_SESSION_SECRET_PREVIOUS", Group: "bootstrap", Label: "Previous session secret", Description: "Optional previous secret accepted during HMAC rotation.", Type: TypeSecret, Secret: true, BootstrapOnly: true},
	{Key: "secret_key", EnvVar: "KERN_SECRET_KEY", Group: "bootstrap", Label: "Secret encryption key", Description: "Primary 32-byte AES-256 master key.", Type: TypeSecret, Secret: true, BootstrapOnly: true},
	{Key: "secret_key_previous", EnvVar: "KERN_SECRET_KEY_PREVIOUS", Group: "bootstrap", Label: "Previous secret key", Description: "Optional previous 32-byte AES-256 key during rekey rotation.", Type: TypeSecret, Secret: true, BootstrapOnly: true},
	{Key: "bootstrap_email", EnvVar: "KERN_BOOTSTRAP_EMAIL", Group: "bootstrap", Label: "Bootstrap admin email", Description: "Initial admin email created on first boot.", Type: TypeString, Default: "admin@kern.local", BootstrapOnly: true},
	{Key: "bootstrap_password", EnvVar: "KERN_BOOTSTRAP_PASSWORD", Group: "bootstrap", Label: "Bootstrap admin password", Description: "Initial admin password created on first boot.", Type: TypeSecret, Secret: true, BootstrapOnly: true},
	{Key: "bootstrap_org", EnvVar: "KERN_BOOTSTRAP_ORG", Group: "bootstrap", Label: "Bootstrap org slug", Description: "Initial organization slug created on first boot.", Type: TypeString, Default: "kern", BootstrapOnly: true},
	{Key: "web_dir", EnvVar: "KERN_WEB_DIR", Group: "bootstrap", Label: "Web assets directory", Description: "Directory serving the built SPA.", Type: TypeString, Default: "", BootstrapOnly: true},
	{Key: "release_repo", EnvVar: "KERN_RELEASE_REPO", Group: "bootstrap", Label: "Release repository", Description: "GitHub owner/repo checked for newer KERN releases.", Type: TypeString, Default: "Dvorinka/kern", BootstrapOnly: true},
	{Key: "runner_join_token", EnvVar: "KERN_RUNNER_JOIN_TOKEN", Group: "bootstrap", Label: "Static runner join token", Description: "Optional static join token (prefer one-time enroll tokens).", Type: TypeSecret, Secret: true, BootstrapOnly: true},
	{Key: "tls_cert", EnvVar: "KERN_TLS_CERT", Group: "bootstrap", Label: "TLS certificate path", Description: "PEM certificate path for native TLS.", Type: TypeString, Default: "", BootstrapOnly: true},
	{Key: "tls_key", EnvVar: "KERN_TLS_KEY", Group: "bootstrap", Label: "TLS private key path", Description: "PEM private key path for native TLS.", Type: TypeString, Default: "", BootstrapOnly: true},

	// General.
	{Key: "public_url", EnvVar: "KERN_PUBLIC_URL", Group: "general", Label: "Public URL", Description: "Canonical external base URL of the console.", Type: TypeURL, Default: "http://localhost:8080", HotReload: false,
		Apply: func(c *config.Config, v string) error { c.PublicBaseURL = strings.TrimRight(v, "/"); return nil }},
	{Key: "preview_url", EnvVar: "KERN_PREVIEW_URL", Group: "general", Label: "Preview base URL", Description: "Dedicated origin or wildcard template ({token}.host) for live previews.", Type: TypeURL, Default: "", HotReload: true,
		Apply: func(c *config.Config, v string) error { c.PreviewBaseURL = strings.TrimRight(v, "/"); return nil }},
	{Key: "default_image", EnvVar: "KERN_DEFAULT_IMAGE", Group: "general", Label: "Default job image", Description: "Default container image for ubuntu-latest jobs.", Type: TypeString, Default: "ubuntu:24.04", HotReload: true,
		Apply: func(c *config.Config, v string) error { c.DefaultImage = v; return nil }},
	{Key: "arm64_image", EnvVar: "KERN_ARM64_IMAGE", Group: "general", Label: "ARM64 image override", Description: "Optional image substituting DefaultImage on arm64 runners.", Type: TypeString, Default: "", HotReload: true,
		Apply: func(c *config.Config, v string) error { c.Arm64Image = v; return nil }},
	{Key: "allow_org_create", EnvVar: "KERN_ALLOW_ORG_CREATE", Group: "general", Label: "Allow org creation", Description: "Allow org owners to create additional organizations.", Type: TypeBool, Default: "true", HotReload: true,
		Apply: func(c *config.Config, v string) error { b, err := parseBoolStrict(v); c.AllowOrgCreate = b; return err }},
	{Key: "session_ttl", EnvVar: "KERN_SESSION_TTL", Group: "general", Label: "Session TTL", Description: "Lifetime of web login session cookies.", Type: TypeDuration, Default: "336h", HotReload: true,
		Apply: func(c *config.Config, v string) error { d, err := time.ParseDuration(v); c.SessionTTL = d; return err }},

	// Auth & OIDC.
	{Key: "oidc_issuer_key_file", EnvVar: "KERN_OIDC_ISSUER_KEY_FILE", Group: "auth_oidc", Label: "Job OIDC signing key file", Description: "PEM RSA/EC key enabling id-token: write JWT issuance.", Type: TypeString, Default: "", HotReload: false,
		Apply: func(c *config.Config, v string) error { c.OIDCIssuerKeyFile = v; return nil }},
	{Key: "oidc_issuer_url", EnvVar: "KERN_OIDC_ISSUER_URL", Group: "auth_oidc", Label: "Job OIDC issuer URL", Description: "Overrides issuer claim in job JWTs (defaults to Public URL).", Type: TypeURL, Default: "", HotReload: false,
		Apply: func(c *config.Config, v string) error { c.OIDCIssuerURL = strings.TrimRight(v, "/"); return nil }},
	{Key: "oidc_issuer", EnvVar: "KERN_OIDC_ISSUER", Group: "auth_oidc", Label: "SSO OIDC issuer", Description: "Generic OIDC discovery issuer URL for user sign-in.", Type: TypeURL, Default: "", HotReload: false,
		Apply: func(c *config.Config, v string) error { c.OIDCSSOIssuer = strings.TrimRight(v, "/"); return nil }},
	{Key: "oidc_client_id", EnvVar: "KERN_OIDC_CLIENT_ID", Group: "auth_oidc", Label: "SSO client ID", Description: "OAuth2 client ID for OIDC SSO.", Type: TypeString, Default: "", HotReload: false,
		Apply: func(c *config.Config, v string) error { c.OIDCSSOClientID = v; return nil }},
	{Key: "oidc_client_secret", EnvVar: "KERN_OIDC_CLIENT_SECRET", Group: "auth_oidc", Label: "SSO client secret", Description: "OAuth2 client secret for OIDC SSO.", Type: TypeSecret, Secret: true, HotReload: false,
		Apply: func(c *config.Config, v string) error { c.OIDCSSOClientSecret = v; return nil }},
	{Key: "oidc_redirect_url", EnvVar: "KERN_OIDC_REDIRECT_URL", Group: "auth_oidc", Label: "SSO redirect URL", Description: "Callback URL registered at the OIDC provider.", Type: TypeURL, Default: "", HotReload: false,
		Apply: func(c *config.Config, v string) error { c.OIDCSSORedirectURL = v; return nil }},
	{Key: "oidc_scopes", EnvVar: "KERN_OIDC_SCOPES", Group: "auth_oidc", Label: "SSO scopes", Description: "Space- or comma-separated OIDC scopes.", Type: TypeString, Default: "openid profile email", HotReload: false,
		Apply: func(c *config.Config, v string) error { c.OIDCSSOScopes = splitOIDCScopes(v); return nil }},
	{Key: "oidc_role_claim", EnvVar: "KERN_OIDC_ROLE_CLAIM", Group: "auth_oidc", Label: "SSO role claim", Description: "JWT claim containing user groups.", Type: TypeString, Default: "groups", HotReload: false,
		Apply: func(c *config.Config, v string) error { c.OIDCSSORoleClaim = v; return nil }},
	{Key: "oidc_role_map", EnvVar: "KERN_OIDC_ROLE_MAP", Group: "auth_oidc", Label: "SSO role map", Description: "Comma-separated group:role mappings.", Type: TypeString, Default: "", HotReload: false,
		Apply: func(c *config.Config, v string) error {
			m := map[string]string{}
			for _, entry := range strings.Split(v, ",") {
				entry = strings.TrimSpace(entry)
				if entry == "" {
					continue
				}
				i := strings.LastIndex(entry, ":")
				if i <= 0 || i == len(entry)-1 {
					return fmt.Errorf("entry %q must be group:role", entry)
				}
				role := strings.ToLower(strings.TrimSpace(entry[i+1:]))
				if role != "owner" && role != "admin" && role != "member" {
					return fmt.Errorf("invalid role %q in %q", role, entry)
				}
				m[strings.TrimSpace(entry[:i])] = role
			}
			c.OIDCSSORoleMap = m
			return nil
		}},
	{Key: "oidc_default_role", EnvVar: "KERN_OIDC_DEFAULT_ROLE", Group: "auth_oidc", Label: "SSO default role", Description: "Role assigned when no mapped group matches.", Type: TypeEnum, Default: "member", HotReload: false, Allowed: []string{"member", "admin", "owner"},
		Apply: func(c *config.Config, v string) error { c.OIDCSSODefaultRole = strings.ToLower(v); return nil }},
	{Key: "oidc_jit", EnvVar: "KERN_OIDC_JIT", Group: "auth_oidc", Label: "SSO JIT provisioning", Description: "Auto-create verified OIDC users on first sign-in.", Type: TypeBool, Default: "false", HotReload: false,
		Apply: func(c *config.Config, v string) error { b, err := parseBoolStrict(v); c.OIDCSSOJIT = b; return err }},

	// GitHub.
	{Key: "github_app_id", EnvVar: "KERN_GITHUB_APP_ID", Group: "github", Label: "GitHub App ID", Description: "Numeric GitHub App ID for checks and token minting.", Type: TypeString, Default: "", HotReload: false,
		Apply: func(c *config.Config, v string) error { c.GitHub.AppID = v; return nil }},
	{Key: "github_app_private_key", EnvVar: "KERN_GITHUB_APP_PRIVATE_KEY", Group: "github", Label: "GitHub App private key", Description: "PEM private key contents (sealed at rest).", Type: TypeSecret, Secret: true, HotReload: false,
		Apply: func(c *config.Config, v string) error { c.GitHub.PrivateKeyPEM = strings.ReplaceAll(v, `\n`, "\n"); return nil }},
	{Key: "github_app_private_key_file", EnvVar: "KERN_GITHUB_APP_PRIVATE_KEY_FILE", Group: "github", Label: "GitHub App key file", Description: "Path inside container to GitHub App PEM key.", Type: TypeString, Default: "", HotReload: false},
	{Key: "github_webhook_secret", EnvVar: "KERN_GITHUB_WEBHOOK_SECRET", Group: "github", Label: "GitHub webhook secret", Description: "HMAC secret verifying GitHub webhook deliveries.", Type: TypeSecret, Secret: true, HotReload: true,
		Apply: func(c *config.Config, v string) error { c.GitHub.WebhookSecret = v; return nil }},
	{Key: "github_api_url", EnvVar: "KERN_GITHUB_API_URL", Group: "github", Label: "GitHub API base URL", Description: "Override for GitHub Enterprise Server.", Type: TypeURL, Default: "https://api.github.com", HotReload: false,
		Apply: func(c *config.Config, v string) error { c.GitHub.APIBaseURL = v; return nil }},
	{Key: "github_token", EnvVar: "KERN_GITHUB_TOKEN", Group: "github", Label: "GitHub status PAT", Description: "Optional fallback PAT when App creds are unset.", Type: TypeSecret, Secret: true, HotReload: false,
		Apply: func(c *config.Config, v string) error { c.GitHub.StatusToken = v; return nil }},
	{Key: "github_client_id", EnvVar: "KERN_GITHUB_CLIENT_ID", Group: "github", Label: "GitHub Device Flow Client ID", Description: "Client ID used for contributor invite verification.", Type: TypeString, Default: "", HotReload: true,
		Apply: func(c *config.Config, v string) error { c.GitHub.ClientID = v; return nil }},

	// Storage & Cache.
	{Key: "blob_dir", EnvVar: "KERN_BLOB_DIR", Group: "storage_blob", Label: "Filesystem blob dir", Description: "Directory holding artifacts, logs, and caches.", Type: TypeString, Default: "/var/lib/kern/blobs", HotReload: false,
		Apply: func(c *config.Config, v string) error { c.BlobDir = v; return nil }},
	{Key: "blob_s3_endpoint", EnvVar: "KERN_BLOB_S3_ENDPOINT", Group: "storage_blob", Label: "S3 endpoint", Description: "Optional S3/MinIO endpoint.", Type: TypeString, Default: "", HotReload: false,
		Apply: func(c *config.Config, v string) error { c.BlobS3.Endpoint = v; return nil }},
	{Key: "blob_s3_region", EnvVar: "KERN_BLOB_S3_REGION", Group: "storage_blob", Label: "S3 region", Description: "Region for S3-compatible storage.", Type: TypeString, Default: "us-east-1", HotReload: false,
		Apply: func(c *config.Config, v string) error { c.BlobS3.Region = v; return nil }},
	{Key: "blob_s3_bucket", EnvVar: "KERN_BLOB_S3_BUCKET", Group: "storage_blob", Label: "S3 bucket", Description: "Setting a bucket switches blob storage from disk to S3.", Type: TypeString, Default: "", HotReload: false,
		Apply: func(c *config.Config, v string) error { c.BlobS3.Bucket = v; return nil }},
	{Key: "blob_s3_prefix", EnvVar: "KERN_BLOB_S3_PREFIX", Group: "storage_blob", Label: "S3 key prefix", Description: "Optional object prefix inside the bucket.", Type: TypeString, Default: "", HotReload: false,
		Apply: func(c *config.Config, v string) error { c.BlobS3.Prefix = v; return nil }},
	{Key: "blob_s3_access_key", EnvVar: "KERN_BLOB_S3_ACCESS_KEY", Group: "storage_blob", Label: "S3 access key", Description: "Optional static S3 access key.", Type: TypeSecret, Secret: true, HotReload: false,
		Apply: func(c *config.Config, v string) error { c.BlobS3.AccessKey = v; return nil }},
	{Key: "blob_s3_secret_key", EnvVar: "KERN_BLOB_S3_SECRET_KEY", Group: "storage_blob", Label: "S3 secret key", Description: "Optional static S3 secret key.", Type: TypeSecret, Secret: true, HotReload: false,
		Apply: func(c *config.Config, v string) error { c.BlobS3.SecretKey = v; return nil }},
	{Key: "blob_s3_secure", EnvVar: "KERN_BLOB_S3_SECURE", Group: "storage_blob", Label: "S3 TLS", Description: "Use HTTPS for S3 transfers.", Type: TypeBool, Default: "true", HotReload: false,
		Apply: func(c *config.Config, v string) error { b, err := parseBoolStrict(v); c.BlobS3.Secure = b; return err }},
	{Key: "blob_s3_path_style", EnvVar: "KERN_BLOB_S3_PATH_STYLE", Group: "storage_blob", Label: "S3 path-style addressing", Description: "Required for MinIO and most non-AWS endpoints.", Type: TypeBool, Default: "false", HotReload: false,
		Apply: func(c *config.Config, v string) error { b, err := parseBoolStrict(v); c.BlobS3.PathStyle = b; return err }},
	{Key: "blob_min_free_percent", EnvVar: "KERN_BLOB_MIN_FREE_PERCENT", Group: "storage_blob", Label: "Blob disk free floor (%)", Description: "Evict LRU cache entries when disk free drops below this percent.", Type: TypeInt, Default: "15", HotReload: true, Min: int64Ptr(0), Max: int64Ptr(99),
		Apply: func(c *config.Config, v string) error { n, err := strconv.Atoi(v); c.BlobMinFreePercent = n; return err }},
	{Key: "cache_project_max_bytes", EnvVar: "KERN_CACHE_PROJECT_MAX_BYTES", Group: "storage_blob", Label: "Per-project cache cap (bytes)", Description: "Total actions/cache cap per project (0 disables).", Type: TypeInt, Default: strconv.FormatInt(10<<30, 10), HotReload: true, Min: int64Ptr(0),
		Apply: func(c *config.Config, v string) error { n, err := strconv.ParseInt(v, 10, 64); c.CacheProjectMaxBytes = n; return err }},
	{Key: "cache_max_bytes", EnvVar: "KERN_CACHE_MAX_BYTES", Group: "storage_blob", Label: "Single cache archive cap (bytes)", Description: "Maximum single actions/cache upload size (0 disables).", Type: TypeInt, Default: strconv.FormatInt(10<<30, 10), HotReload: true, Min: int64Ptr(0),
		Apply: func(c *config.Config, v string) error { n, err := strconv.ParseInt(v, 10, 64); c.CacheMaxBytes = n; return err }},
	{Key: "cas_project_max_bytes", EnvVar: "KERN_CAS_PROJECT_MAX_BYTES", Group: "storage_blob", Label: "Per-project CAS cache cap (bytes)", Description: "Total built-in CAS remote build cache cap per project (0 disables).", Type: TypeInt, Default: strconv.FormatInt(10<<30, 10), HotReload: true, Min: int64Ptr(0),
		Apply: func(c *config.Config, v string) error { n, err := strconv.ParseInt(v, 10, 64); c.CASProjectMaxBytes = n; return err }},
	{Key: "source_max_bytes", EnvVar: "KERN_SOURCE_MAX_BYTES", Group: "storage_blob", Label: "Source upload cap (bytes)", Description: "Maximum kern exec workspace upload size (0 disables).", Type: TypeInt, Default: "100000000", HotReload: true, Min: int64Ptr(0),
		Apply: func(c *config.Config, v string) error { n, err := strconv.ParseInt(v, 10, 64); c.SourceMaxBytes = n; return err }},

	// Retention.
	{Key: "artifact_retention_days", EnvVar: "KERN_ARTIFACT_RETENTION_DAYS", Group: "retention", Label: "Default artifact retention (days)", Description: "Default expiry for uploaded artifacts when retention-days is omitted.", Type: TypeInt, Default: "30", HotReload: true, Min: int64Ptr(1), Max: int64Ptr(365),
		Apply: func(c *config.Config, v string) error { n, err := strconv.Atoi(v); c.ArtifactRetentionDays = n; return err }},
	{Key: "cas_retention", EnvVar: "KERN_CAS_RETENTION", Group: "retention", Label: "CAS cache retention", Description: "TTL for built-in CAS remote build cache entries.", Type: TypeDuration, Default: "168h", HotReload: true,
		Apply: func(c *config.Config, v string) error { d, err := time.ParseDuration(v); c.CASRetention = d; return err }},
	{Key: "log_retention", EnvVar: "KERN_LOG_RETENTION", Group: "retention", Label: "Step log retention", Description: "Age after which step log/summary blobs are pruned.", Type: TypeDuration, Default: "720h", HotReload: true,
		Apply: func(c *config.Config, v string) error { d, err := time.ParseDuration(v); c.LogRetention = d; return err }},
	{Key: "source_retention", EnvVar: "KERN_SOURCE_RETENTION", Group: "retention", Label: "Source bundle retention", Description: "Age after which unreferenced exec source bundles are pruned.", Type: TypeDuration, Default: "720h", HotReload: true,
		Apply: func(c *config.Config, v string) error { d, err := time.ParseDuration(v); c.SourceRetention = d; return err }},
	{Key: "cache_max_age", EnvVar: "KERN_CACHE_MAX_AGE", Group: "retention", Label: "Cache max idle age", Description: "Evict actions/cache entries untouched for this duration.", Type: TypeDuration, Default: "168h", HotReload: true,
		Apply: func(c *config.Config, v string) error { d, err := time.ParseDuration(v); c.CacheMaxAge = d; return err }},
	{Key: "webhook_retention", EnvVar: "KERN_WEBHOOK_RETENTION", Group: "retention", Label: "Webhook retention", Description: "Delete webhook_deliveries rows older than this.", Type: TypeDuration, Default: "720h", HotReload: true,
		Apply: func(c *config.Config, v string) error { d, err := time.ParseDuration(v); c.WebhookRetention = d; return err }},
	{Key: "webhook_ignored_retention", EnvVar: "KERN_WEBHOOK_IGNORED_RETENTION", Group: "retention", Label: "Ignored webhook retention", Description: "Delete ignored webhook_deliveries rows older than this.", Type: TypeDuration, Default: "72h", HotReload: true,
		Apply: func(c *config.Config, v string) error { d, err := time.ParseDuration(v); c.WebhookIgnoredRetention = d; return err }},
	{Key: "webhook_processed_payload_ttl", EnvVar: "KERN_WEBHOOK_PROCESSED_PAYLOAD_TTL", Group: "retention", Label: "Processed webhook payload TTL", Description: "Trim full payloads on processed webhooks to metadata stubs after this age.", Type: TypeDuration, Default: "24h", HotReload: true,
		Apply: func(c *config.Config, v string) error { d, err := time.ParseDuration(v); c.WebhookProcessedPayloadTTL = d; return err }},
	{Key: "audit_retention", EnvVar: "KERN_AUDIT_RETENTION", Group: "retention", Label: "Audit retention", Description: "Delete audit_events rows older than this.", Type: TypeDuration, Default: "8760h", HotReload: true,
		Apply: func(c *config.Config, v string) error { d, err := time.ParseDuration(v); c.AuditRetention = d; return err }},
	{Key: "notify_retention", EnvVar: "KERN_NOTIFY_RETENTION", Group: "retention", Label: "Notification retention", Description: "Delete notify_deliveries rows older than this.", Type: TypeDuration, Default: "720h", HotReload: true,
		Apply: func(c *config.Config, v string) error { d, err := time.ParseDuration(v); c.NotifyRetention = d; return err }},
	{Key: "workflow_version_retention", EnvVar: "KERN_WORKFLOW_VERSION_RETENTION", Group: "retention", Label: "Workflow version retention", Description: "Prune unreferenced workflow_versions rows older than this.", Type: TypeDuration, Default: "2160h", HotReload: true,
		Apply: func(c *config.Config, v string) error { d, err := time.ParseDuration(v); c.WorkflowVersionRetention = d; return err }},
	{Key: "test_results_retention", EnvVar: "KERN_TEST_RESULTS_RETENTION", Group: "retention", Label: "Test results retention", Description: "Delete test_results rows older than this.", Type: TypeDuration, Default: "720h", HotReload: true,
		Apply: func(c *config.Config, v string) error { d, err := time.ParseDuration(v); c.TestResultsRetention = d; return err }},
	{Key: "step_spec_retention", EnvVar: "KERN_STEP_SPEC_RETENTION", Group: "retention", Label: "Step spec retention", Description: "Clear steps.spec on terminal runs older than this.", Type: TypeDuration, Default: "168h", HotReload: true,
		Apply: func(c *config.Config, v string) error { d, err := time.ParseDuration(v); c.StepSpecRetention = d; return err }},

	// Quotas.
	{Key: "org_blob_quota_mb", EnvVar: "KERN_ORG_BLOB_QUOTA_MB", Group: "quotas", Label: "Org artifact quota (MiB)", Description: "Per-org live artifact blob cap (0 = unlimited).", Type: TypeInt, Default: "0", HotReload: true, Min: int64Ptr(0),
		Apply: func(c *config.Config, v string) error { n, err := strconv.ParseInt(v, 10, 64); c.OrgBlobQuotaMB = n; return err }},
	{Key: "org_max_runs_per_hour", EnvVar: "KERN_ORG_MAX_RUNS_PER_HOUR", Group: "quotas", Label: "Org max runs per hour", Description: "Per-org new runs cap per rolling hour (0 = unlimited).", Type: TypeInt, Default: "0", HotReload: true, Min: int64Ptr(0),
		Apply: func(c *config.Config, v string) error { n, err := strconv.Atoi(v); c.OrgMaxRunsPerHour = n; return err }},

	// Runners & Scheduling.
	{Key: "runner_token_ttl", EnvVar: "KERN_RUNNER_TOKEN_TTL", Group: "runners_scheduling", Label: "Enroll token TTL", Description: "Default lifetime for one-time runner enrollment tokens.", Type: TypeDuration, Default: "24h", HotReload: true,
		Apply: func(c *config.Config, v string) error { d, err := time.ParseDuration(v); c.RunnerTokenTTL = d; return err }},
	{Key: "scheduler_tick", EnvVar: "KERN_SCHEDULER_TICK", Group: "runners_scheduling", Label: "Scheduler tick interval", Description: "Background scheduler loop cadence.", Type: TypeDuration, Default: "2s", HotReload: false,
		Apply: func(c *config.Config, v string) error { d, err := time.ParseDuration(v); c.SchedulerTick = d; return err }},
	{Key: "job_lease", EnvVar: "KERN_JOB_LEASE", Group: "runners_scheduling", Label: "Job lease duration", Description: "Lease duration granted when a runner claims a job.", Type: TypeDuration, Default: "90s", HotReload: true,
		Apply: func(c *config.Config, v string) error { d, err := time.ParseDuration(v); c.JobLease = d; return err }},
	{Key: "max_job_attempts", EnvVar: "KERN_MAX_JOB_ATTEMPTS", Group: "runners_scheduling", Label: "Max job attempts", Description: "Maximum retries after expired leases.", Type: TypeInt, Default: "3", HotReload: true, Min: int64Ptr(1), Max: int64Ptr(20),
		Apply: func(c *config.Config, v string) error { n, err := strconv.Atoi(v); c.MaxJobAttempts = n; return err }},
	{Key: "unmatched_job_ttl", EnvVar: "KERN_UNMATCHED_JOB_TTL", Group: "runners_scheduling", Label: "Unmatched job expiry TTL", Description: "Fail queued jobs matching zero eligible online runners after this duration (0 disables).", Type: TypeDuration, Default: "0s", HotReload: true,
		Apply: func(c *config.Config, v string) error { d, err := time.ParseDuration(v); c.UnmatchedJobTTL = d; return err }},

	// Security & Network.
	{Key: "allowed_origins", EnvVar: "KERN_ALLOWED_ORIGINS", Group: "security_network", Label: "CORS allowed origins", Description: "Comma-separated browser origins allowed for CSRF/CORS.", Type: TypeCSV, Default: "http://localhost:5173,http://localhost:8081", HotReload: true,
		Apply: func(c *config.Config, v string) error { c.AllowedOrigins = splitCSVList(v); return nil }},
	{Key: "trusted_proxies", EnvVar: "KERN_TRUSTED_PROXIES", Group: "security_network", Label: "Trusted proxy CIDRs", Description: "Comma-separated proxy IPs/CIDRs permitted to supply X-Forwarded-For.", Type: TypeCSV, Default: "", HotReload: false,
		Apply: func(c *config.Config, v string) error { c.TrustedProxies = splitCSVList(v); return nil }},
	{Key: "deploy_allow_private", EnvVar: "KERN_DEPLOY_ALLOW_PRIVATE", Group: "security_network", Label: "Allow private deploy health URLs", Description: "Disable SSRF guard on post-deploy health_url probes.", Type: TypeBool, Default: "false", HotReload: true,
		Apply: func(c *config.Config, v string) error { b, err := parseBoolStrict(v); c.DeployAllowPrivate = b; return err }},
	{Key: "csp_cloudflare_insights", EnvVar: "KERN_CSP_CLOUDFLARE_INSIGHTS", Group: "security_network", Label: "Allow Cloudflare Insights CSP", Description: "Include static.cloudflareinsights.com in script-src.", Type: TypeBool, Default: "false", HotReload: true,
		Apply: func(c *config.Config, v string) error { b, err := parseBoolStrict(v); c.CSPCloudflareInsights = b; return err }},

	// Geo & UI.
	{Key: "geoip_url", EnvVar: "KERN_GEOIP_URL", Group: "geo_ui", Label: "GeoIP lookup template", Description: "Opt-in HTTP template ({ip}) for runner location lookup.", Type: TypeURL, Default: "", HotReload: false,
		Apply: func(c *config.Config, v string) error { c.GeoIPURL = v; return nil }},
	{Key: "geoip_mmdb", EnvVar: "KERN_GEOIP_MMDB", Group: "geo_ui", Label: "Local GeoIP MMDB path", Description: "Local MaxMind City database for offline lookup.", Type: TypeString, Default: "", HotReload: false,
		Apply: func(c *config.Config, v string) error { c.GeoIPMMDB = v; return nil }},
	{Key: "geocode_url", EnvVar: "KERN_GEOCODE_URL", Group: "geo_ui", Label: "Reverse geocode template", Description: "Opt-in reverse-geocoding template ({lat}/{lon}).", Type: TypeURL, Default: "", HotReload: false,
		Apply: func(c *config.Config, v string) error { c.GeocodeURL = v; return nil }},
}

var (
	byKey map[string]SettingSpec
	byEnv map[string]SettingSpec
)

func init() {
	byKey = make(map[string]SettingSpec, len(registryEntries))
	byEnv = make(map[string]SettingSpec, len(registryEntries))
	for _, s := range registryEntries {
		byKey[s.Key] = s
		byEnv[s.EnvVar] = s
	}
}

// Registry returns a copy of all registered control-plane settings.
func Registry() []SettingSpec {
	out := make([]SettingSpec, len(registryEntries))
	copy(out, registryEntries)
	return out
}

func Lookup(key string) (SettingSpec, bool) {
	s, ok := byKey[strings.TrimSpace(key)]
	return s, ok
}

func LookupEnv(envVar string) (SettingSpec, bool) {
	s, ok := byEnv[strings.TrimSpace(envVar)]
	return s, ok
}

// ValidateValue validates value against spec's type, enum, and numeric bounds.
func ValidateValue(spec SettingSpec, value string) error {
	if spec.BootstrapOnly {
		return fmt.Errorf("setting %q (%s) is bootstrap-only and cannot be changed at runtime", spec.Key, spec.EnvVar)
	}
	v := strings.TrimSpace(value)
	if v == "" {
		return nil
	}
	switch spec.Type {
	case TypeString, TypeSecret, TypeCSV:
		return nil
	case TypeBool:
		_, err := parseBoolStrict(v)
		return err
	case TypeInt:
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return fmt.Errorf("must be an integer")
		}
		if spec.Min != nil && n < *spec.Min {
			return fmt.Errorf("must be >= %d", *spec.Min)
		}
		if spec.Max != nil && n > *spec.Max {
			return fmt.Errorf("must be <= %d", *spec.Max)
		}
		return nil
	case TypeDuration:
		d, err := time.ParseDuration(v)
		if err != nil {
			return fmt.Errorf("must be a Go duration (e.g. 24h, 90s)")
		}
		if d < 0 {
			return fmt.Errorf("duration must be >= 0")
		}
		return nil
	case TypeURL:
		parseTarget := strings.ReplaceAll(v, "{token}", "token")
		parseTarget = strings.ReplaceAll(parseTarget, "{ip}", "127.0.0.1")
		parseTarget = strings.ReplaceAll(parseTarget, "{lat}", "0")
		parseTarget = strings.ReplaceAll(parseTarget, "{lon}", "0")
		u, err := url.Parse(parseTarget)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			return fmt.Errorf("must be an absolute http(s) URL")
		}
		return nil
	case TypeEnum:
		for _, a := range spec.Allowed {
			if strings.EqualFold(v, a) {
				return nil
			}
		}
		return fmt.Errorf("must be one of %s", strings.Join(spec.Allowed, ", "))
	default:
		return fmt.Errorf("unsupported setting type %q", spec.Type)
	}
}

// ApplyToConfig applies validated non-bootstrap overrides onto cfg.
func ApplyToConfig(cfg *config.Config, overrides map[string]string) error {
	for key, val := range overrides {
		spec, ok := Lookup(key)
		if !ok || spec.BootstrapOnly {
			continue
		}
		if err := ValidateValue(spec, val); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		if spec.Apply != nil {
			if err := spec.Apply(cfg, val); err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
		}
	}
	return nil
}
