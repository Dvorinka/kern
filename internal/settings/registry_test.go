package settings

import (
	"os"
	"regexp"
	"testing"

	"github.com/dvorinka/kern/internal/config"
)

func TestRegistryCoversAllConfigEnvVars(t *testing.T) {
	data, err := os.ReadFile("../config/config.go")
	if err != nil {
		t.Fatalf("read config.go: %v", err)
	}
	re := regexp.MustCompile(`(?:env|duration|int64Env|boolEnv|integer|os\.Getenv|os\.LookupEnv)\("(KERN_[A-Z0-9_]+)"`)
	matches := re.FindAllStringSubmatch(string(data), -1)
	if len(matches) < 40 {
		t.Fatalf("expected >=40 KERN_* config keys, found %d", len(matches))
	}
	seenKeys := map[string]bool{}
	seenEnv := map[string]bool{}
	for _, spec := range Registry() {
		if seenKeys[spec.Key] {
			t.Fatalf("duplicate key %q", spec.Key)
		}
		if seenEnv[spec.EnvVar] {
			t.Fatalf("duplicate env var %q", spec.EnvVar)
		}
		seenKeys[spec.Key] = true
		seenEnv[spec.EnvVar] = true
	}
	for _, m := range matches {
		envVar := m[1]
		if _, ok := LookupEnv(envVar); !ok {
			t.Errorf("config.go references %s which is missing from settings.Registry()", envVar)
		}
	}
}

func TestValidateValueAndApplyToConfig(t *testing.T) {
	cases := []struct {
		key     string
		val     string
		wantErr bool
	}{
		{"database_url", "postgres://x", true}, // bootstrap-only
		{"allow_org_create", "true", false},
		{"allow_org_create", "maybe", true},
		{"blob_min_free_percent", "20", false},
		{"blob_min_free_percent", "101", true},
		{"blob_min_free_percent", "-1", true},
		{"log_retention", "48h", false},
		{"log_retention", "-1h", true},
		{"log_retention", "forever", true},
		{"public_url", "https://ci.example.test", false},
		{"public_url", "ftp://ci.example.test", true},
		{"oidc_default_role", "admin", false},
		{"oidc_default_role", "root", true},
		{"max_job_attempts", "5", false},
		{"max_job_attempts", "0", true},
	}
	for _, tc := range cases {
		spec, ok := Lookup(tc.key)
		if !ok {
			t.Fatalf("missing key %s", tc.key)
		}
		err := ValidateValue(spec, tc.val)
		if (err != nil) != tc.wantErr {
			t.Errorf("%s=%q: err=%v wantErr=%v", tc.key, tc.val, err, tc.wantErr)
		}
	}

	cfg := &config.Config{DefaultImage: "ubuntu:24.04", MaxJobAttempts: 3, AllowOrgCreate: true}
	if err := ApplyToConfig(cfg, map[string]string{
		"default_image":    "ghcr.io/example/ci:1",
		"max_job_attempts": "5",
		"allow_org_create": "false",
		"database_url":     "ignored-bootstrap",
	}); err != nil {
		t.Fatalf("ApplyToConfig: %v", err)
	}
	if cfg.DefaultImage != "ghcr.io/example/ci:1" || cfg.MaxJobAttempts != 5 || cfg.AllowOrgCreate {
		t.Fatalf("unexpected cfg after apply: %+v", cfg)
	}
}

func TestResolverPrecedenceRedactionAndDrift(t *testing.T) {
	env := map[string]string{
		"KERN_DEFAULT_IMAGE":       "env-image:1",
		"KERN_GITHUB_TOKEN":        "ghp_supersecret",
		"KERN_DATABASE_URL":        "postgres://secret",
		"KERN_LOG_RETENTION":       "24h",
		"KERN_BLOB_MIN_FREE_PERCENT": "20",
	}
	r := NewResolver(func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}, 15_000_000_000)

	overrides := map[string]Override{
		"default_image": {Value: "override-image:2", Revision: 3},
		"github_token":  {Value: "ghp_override_secret", SecretSet: true, Revision: 2},
	}
	envFile := map[string]string{
		"KERN_DEFAULT_IMAGE": "drifted-image:9",
	}
	items := r.Resolve(overrides, envFile, false)
	by := map[string]ResolvedSetting{}
	for _, it := range items {
		by[it.Key] = it
	}
	if by["default_image"].Source != SourceOverride || by["default_image"].Value != "override-image:2" || !by["default_image"].Drift || by["default_image"].Revision != 3 {
		t.Fatalf("default_image = %+v", by["default_image"])
	}
	if by["log_retention"].Source != SourceEnv || by["log_retention"].Value != "24h" {
		t.Fatalf("log_retention = %+v", by["log_retention"])
	}
	if by["audit_retention"].Source != SourceDefault || by["audit_retention"].Value != "8760h" {
		t.Fatalf("audit_retention = %+v", by["audit_retention"])
	}
	if !by["github_token"].Secret || !by["github_token"].SecretSet || by["github_token"].Value != "" {
		t.Fatalf("github_token leaked or wrong: %+v", by["github_token"])
	}
	if !by["database_url"].BootstrapOnly || by["database_url"].Value != "" || !by["database_url"].SecretSet {
		t.Fatalf("database_url leaked or wrong: %+v", by["database_url"])
	}
}
