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
