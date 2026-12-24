package orchestrator

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

func TestParseDeploymentRunMeta(t *testing.T) {
	target := uuid.NewString()
	raw := json.RawMessage(`{
		"deployment_target_env": "prod",
		"promoted_from_env": "staging",
		"rollback_of": "` + target + `",
		"health_url": "https://status.example/health",
		"health_timeout_seconds": 15,
		"health_expected_status": 204
	}`)
	meta := parseDeploymentRunMeta(raw)
	opts, ok := meta.forEnvironment("prod")
	if !ok {
		t.Fatal("prod environment did not receive metadata")
	}
	if opts.PromotedFromEnv != "staging" || opts.HealthURL != "https://status.example/health" ||
		opts.HealthTimeoutSeconds != 15 || opts.HealthExpectedStatus != 204 {
		t.Fatalf("opts = %+v", opts)
	}
	if opts.RollbackOf == nil || opts.RollbackOf.String() != target {
		t.Fatalf("rollback_of = %v, want %s", opts.RollbackOf, target)
	}
	if _, ok := meta.forEnvironment("staging"); ok {
		t.Fatal("non-target environment received deployment metadata")
	}
	if _, ok := parseDeploymentRunMeta([]byte(`{"repo_full_name":"acme/repo"}`)).forEnvironment("prod"); ok {
		t.Fatal("plain trigger metadata should not tag deployments")
	}
}
