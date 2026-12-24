package config

import "testing"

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
