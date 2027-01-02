package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadOIDCIssuerConfig(t *testing.T) {
	t.Setenv("KERN_ENV", "development")
	t.Setenv("KERN_OIDC_ISSUER_KEY_FILE", "/etc/kern/oidc.pem")
	t.Setenv("KERN_OIDC_ISSUER_URL", "https://issuer.example.com/")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.OIDCIssuerKeyFile != "/etc/kern/oidc.pem" {
		t.Fatalf("OIDCIssuerKeyFile = %q", cfg.OIDCIssuerKeyFile)
	}
	if cfg.OIDCIssuerURL != "https://issuer.example.com" {
		t.Fatalf("OIDCIssuerURL = %q, want trimmed URL", cfg.OIDCIssuerURL)
	}
}

func TestLoadOIDCSSOConfig(t *testing.T) {
	t.Setenv("KERN_ENV", "development")
	t.Setenv("KERN_OIDC_ISSUER", "https://idp.example.com/realms/kern/")
	t.Setenv("KERN_OIDC_CLIENT_ID", "kern")
	t.Setenv("KERN_OIDC_CLIENT_SECRET", "secret")
	t.Setenv("KERN_OIDC_REDIRECT_URL", "https://ci.example.com/api/v1/auth/oidc/callback")
	t.Setenv("KERN_OIDC_SCOPES", "openid profile email groups")
	t.Setenv("KERN_OIDC_ROLE_CLAIM", "roles")
	t.Setenv("KERN_OIDC_ROLE_MAP", "ci-admins:admin,ci-owners:owner")
	t.Setenv("KERN_OIDC_DEFAULT_ROLE", "member")
	t.Setenv("KERN_OIDC_JIT", "true")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.OIDCSSOIssuer != "https://idp.example.com/realms/kern" {
		t.Fatalf("OIDCSSOIssuer = %q", cfg.OIDCSSOIssuer)
	}
	if cfg.OIDCSSOClientID != "kern" || cfg.OIDCSSOClientSecret != "secret" ||
		cfg.OIDCSSORedirectURL != "https://ci.example.com/api/v1/auth/oidc/callback" {
		t.Fatalf("SSO client config = %q/%q/%q", cfg.OIDCSSOClientID, cfg.OIDCSSOClientSecret, cfg.OIDCSSORedirectURL)
	}
	if len(cfg.OIDCSSOScopes) != 4 || cfg.OIDCSSOScopes[3] != "groups" {
		t.Fatalf("OIDCSSOScopes = %v", cfg.OIDCSSOScopes)
	}
	if cfg.OIDCSSORoleClaim != "roles" || cfg.OIDCSSODefaultRole != "member" || !cfg.OIDCSSOJIT {
		t.Fatalf("SSO role config = claim:%q default:%q jit:%v",
			cfg.OIDCSSORoleClaim, cfg.OIDCSSODefaultRole, cfg.OIDCSSOJIT)
	}
	if cfg.OIDCSSORoleMap["ci-admins"] != "admin" || cfg.OIDCSSORoleMap["ci-owners"] != "owner" {
		t.Fatalf("OIDCSSORoleMap = %v", cfg.OIDCSSORoleMap)
	}
}

func TestLoadOIDCSSOValidation(t *testing.T) {
	t.Setenv("KERN_ENV", "development")
	t.Setenv("KERN_OIDC_ISSUER", "")
	t.Setenv("KERN_OIDC_CLIENT_ID", "")
	t.Setenv("KERN_OIDC_REDIRECT_URL", "")
	t.Setenv("KERN_OIDC_ROLE_MAP", "not-a-role-pair")
	// Empty issuer disables SSO and ignores SSO-only validation.
	if _, err := Load(); err != nil {
		t.Fatalf("disabled SSO Load: %v", err)
	}
	t.Setenv("KERN_OIDC_ISSUER", "https://idp.example.com")
	t.Setenv("KERN_OIDC_REDIRECT_URL", "")
	if _, err := Load(); err == nil {
		t.Fatal("missing redirect URL accepted")
	}
	t.Setenv("KERN_OIDC_CLIENT_ID", "kern")
	t.Setenv("KERN_OIDC_REDIRECT_URL", "https://ci.example.com/cb")
	t.Setenv("KERN_OIDC_DEFAULT_ROLE", "superuser")
	if _, err := Load(); err == nil {
		t.Fatal("invalid default role accepted")
	}
	t.Setenv("KERN_OIDC_DEFAULT_ROLE", "member")
	t.Setenv("KERN_OIDC_ROLE_MAP", "ci-admins:nope")
	if _, err := Load(); err == nil {
		t.Fatal("invalid mapped role accepted")
	}
}

func TestLoadGeoAndCSPDefaultsAreOptIn(t *testing.T) {
	t.Setenv("KERN_ENV", "development")
	t.Setenv("KERN_GEOIP_URL", "")
	t.Setenv("KERN_GEOIP_MMDB", "")
	t.Setenv("KERN_GEOCODE_URL", "")
	t.Setenv("KERN_CSP_CLOUDFLARE_INSIGHTS", "")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.GeoIPURL != "" || cfg.GeoIPMMDB != "" || cfg.GeocodeURL != "" || cfg.CSPCloudflareInsights {
		t.Fatalf("geo/CSP must be off by default: url=%q mmdb=%q geocode=%q cf=%v",
			cfg.GeoIPURL, cfg.GeoIPMMDB, cfg.GeocodeURL, cfg.CSPCloudflareInsights)
	}
	dbPath := filepath.Join(t.TempDir(), "city.mmdb")
	if err := os.WriteFile(dbPath, []byte("placeholder"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KERN_GEOIP_MMDB", dbPath)
	t.Setenv("KERN_GEOCODE_URL", "https://geo.example/reverse?lat={lat}&lon={lon}")
	t.Setenv("KERN_CSP_CLOUDFLARE_INSIGHTS", "1")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load opt-in: %v", err)
	}
	if cfg.GeoIPMMDB != dbPath || cfg.GeocodeURL == "" || !cfg.CSPCloudflareInsights {
		t.Fatalf("opt-in settings not loaded: %+v", cfg)
	}
	t.Setenv("KERN_GEOIP_MMDB", filepath.Join(t.TempDir(), "missing.mmdb"))
	if _, err := Load(); err == nil {
		t.Fatal("missing KERN_GEOIP_MMDB should fail config load")
	}
}

func TestLoadDeployAllowPrivate(t *testing.T) {
	t.Setenv("KERN_ENV", "development")
	t.Setenv("KERN_DEPLOY_ALLOW_PRIVATE", "1")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.DeployAllowPrivate {
		t.Fatal("KERN_DEPLOY_ALLOW_PRIVATE=1 did not enable private health targets")
	}
	t.Setenv("KERN_DEPLOY_ALLOW_PRIVATE", "off")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DeployAllowPrivate {
		t.Fatal("KERN_DEPLOY_ALLOW_PRIVATE=off enabled private health targets")
	}
}

func TestLoadTLSConfigValidation(t *testing.T) {
	t.Setenv("KERN_ENV", "development")
	t.Setenv("KERN_TLS_CERT", "")
	t.Setenv("KERN_TLS_KEY", "")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("HTTP-only Load: %v", err)
	}
	if cfg.TLSCert != "" || cfg.TLSKey != "" {
		t.Fatalf("unexpected TLS config: %q %q", cfg.TLSCert, cfg.TLSKey)
	}

	dir := t.TempDir()
	cert := filepath.Join(dir, "cert.pem")
	key := filepath.Join(dir, "key.pem")
	if err := os.WriteFile(cert, []byte("cert"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KERN_TLS_CERT", cert)
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "set together") {
		t.Fatalf("cert-only Load error = %v, want pairing error", err)
	}
	t.Setenv("KERN_TLS_CERT", "")
	t.Setenv("KERN_TLS_KEY", key)
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "set together") {
		t.Fatalf("key-only Load error = %v, want pairing error", err)
	}
	t.Setenv("KERN_TLS_CERT", cert)
	cfg, err = Load()
	if err != nil {
		t.Fatalf("paired TLS Load: %v", err)
	}
	if cfg.TLSCert != cert || cfg.TLSKey != key {
		t.Fatalf("TLS fields = %q %q", cfg.TLSCert, cfg.TLSKey)
	}
	t.Setenv("KERN_TLS_CERT", filepath.Join(dir, "missing.pem"))
	if _, err := Load(); err == nil {
		t.Fatal("missing TLS cert accepted")
	}
}

func TestLoadOrgQuotaConfig(t *testing.T) {
	t.Setenv("KERN_ENV", "development")
	t.Setenv("KERN_ORG_BLOB_QUOTA_MB", "512")
	t.Setenv("KERN_ORG_MAX_RUNS_PER_HOUR", "120")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.OrgBlobQuotaMB != 512 || cfg.OrgMaxRunsPerHour != 120 {
		t.Fatalf("quota config = %d MB, %d runs/h", cfg.OrgBlobQuotaMB, cfg.OrgMaxRunsPerHour)
	}
	t.Setenv("KERN_ORG_BLOB_QUOTA_MB", "-1")
	if _, err := Load(); err == nil {
		t.Fatal("negative blob quota accepted")
	}
	t.Setenv("KERN_ORG_BLOB_QUOTA_MB", "0")
	t.Setenv("KERN_ORG_MAX_RUNS_PER_HOUR", "-9")
	if _, err := Load(); err == nil {
		t.Fatal("negative run quota accepted")
	}
}

func TestLoadTrustedProxiesAndJoinTokenHardening(t *testing.T) {
	t.Setenv("KERN_ENV", "development")
	t.Setenv("KERN_RUNNER_JOIN_TOKEN", "")
	t.Setenv("KERN_TRUSTED_PROXIES", "")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("dev Load: %v", err)
	}
	if cfg.RunnerJoinToken != "kern-runner-join" {
		t.Fatalf("dev join token = %q, want dev default", cfg.RunnerJoinToken)
	}
	if len(cfg.TrustedProxies) != 0 {
		t.Fatalf("default TrustedProxies = %v, want empty", cfg.TrustedProxies)
	}

	t.Setenv("KERN_ENV", "production")
	t.Setenv("KERN_SESSION_SECRET", "0123456789abcdef0123456789abcdef")
	t.Setenv("KERN_SECRET_KEY", "0123456789abcdef0123456789abcdef")
	t.Setenv("KERN_RUNNER_JOIN_TOKEN", "")
	t.Setenv("KERN_TRUSTED_PROXIES", "127.0.0.1, 10.0.0.0/8")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("prod empty join token Load: %v", err)
	}
	if cfg.RunnerJoinToken != "" {
		t.Fatalf("prod unset join token = %q, want empty", cfg.RunnerJoinToken)
	}
	if len(cfg.TrustedProxies) != 2 || cfg.TrustedProxies[1] != "10.0.0.0/8" {
		t.Fatalf("TrustedProxies = %v", cfg.TrustedProxies)
	}

	t.Setenv("KERN_RUNNER_JOIN_TOKEN", "off")
	cfg, err = Load()
	if err != nil || cfg.RunnerJoinToken != "" {
		t.Fatalf("off join token: cfg=%v err=%v", cfg, err)
	}

	t.Setenv("KERN_RUNNER_JOIN_TOKEN", "kern-runner-join")
	if _, err := Load(); err == nil {
		t.Fatal("default dev join token must be rejected in production")
	}

	t.Setenv("KERN_RUNNER_JOIN_TOKEN", "strong-random-join-token-value")
	cfg, err = Load()
	if err != nil || cfg.RunnerJoinToken != "strong-random-join-token-value" {
		t.Fatalf("custom prod join token: cfg=%v err=%v", cfg, err)
	}
}
