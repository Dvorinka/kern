package api

import (
	"testing"

	"github.com/dvorinka/kern/internal/agentdocs"
)

func TestMCPLegacyAliasesAllNormalize(t *testing.T) {
	seen := map[string]bool{}
	for _, tool := range agentdocs.Tools() {
		canonical, _, _, legacy, err := mcpNormalizeCall(tool.Name, nil)
		if err != nil {
			t.Fatalf("canonical %s failed to normalize: %v", tool.Name, err)
		}
		if canonical != tool.Name || legacy {
			t.Fatalf("canonical %s -> %s legacy=%v", tool.Name, canonical, legacy)
		}
		seen[tool.Name] = true
		for _, alias := range tool.Aliases {
			got, _, _, isAlias, err := mcpNormalizeCall(alias, nil)
			if err != nil {
				t.Fatalf("alias %s failed: %v", alias, err)
			}
			if got != tool.Name || !isAlias {
				t.Fatalf("alias %s -> %q legacy=%v, want %s", alias, got, isAlias, tool.Name)
			}
		}
	}
	if len(seen) != 30 {
		t.Fatalf("canonical tools = %d, want 30", len(seen))
	}
	if _, _, _, _, err := mcpNormalizeCall("kern_not_a_tool", nil); err == nil {
		t.Fatal("unknown tool should fail normalization")
	}
}

func TestMCPConfirmPolicyCoversRiskyWrites(t *testing.T) {
	mustConfirm := []struct{ tool, action string }{
		{"control_run", "cancel"},
		{"control_run", "approve"},
		{"control_run", "clear_cancelled"},
		{"control_run", "clear"},
		{"control_run", "prune"},
		{"control_run", "delete"},
		{"control_run", "cancel_bulk"},
		{"manage_project", "archive"},
		{"manage_project", "unarchive"},
		{"manage_project", "delete"},
		{"manage_project", "clear"},
		{"manage_artifacts", "prune"},
		{"manage_artifacts", "cache_prune"},
		{"manage_system", "queue_cleanup"},
		{"manage_system", "maintenance"},
		{"manage_system", "rekey"},
		{"manage_runners", "drain"},
		{"manage_runners", "delete"},
		{"manage_preview", "revoke"},
		{"manage_artifacts", "delete"},
		{"manage_artifacts", "cache_delete"},
		{"manage_secrets", "delete"},
		{"manage_secrets", "delete_var"},
		{"manage_tokens", "delete"},
		{"manage_tokens", "revoke_session"},
		{"manage_tokens", "revoke_others"},
		{"manage_org", "delete_member"},
		{"manage_org", "github_disconnect"},
		{"manage_invites", "revoke"},
		{"manage_deployments", "env_delete"},
		{"manage_deployments", "approve"},
		{"manage_deployments", "reject"},
		{"manage_deployments", "promote"},
		{"manage_deployments", "rollback"},
		{"manage_settings", "unset_runtime"},
		{"manage_settings", "sync_env"},
		{"exec_job", "cancel"},
	}
	for _, tc := range mustConfirm {
		p := mcpPolicyFor(tc.tool, tc.action)
		if !p.Confirm {
			t.Errorf("%s %s must require confirm", tc.tool, tc.action)
		}
		if p.Scope == "read" {
			t.Errorf("%s %s is a write but policy scope is read", tc.tool, tc.action)
		}
	}
	mustNotConfirm := []struct{ tool, action string }{
		{"control_run", "rerun"},
		{"control_run", "rerun_failed"},
		{"manage_runners", "list"},
		{"manage_runners", "undrain"},
		{"manage_preview", "list"},
		{"manage_preview", "create"},
		{"manage_artifacts", "list"},
		{"manage_project", "sync"},
		{"manage_secrets", "set"},
		{"manage_system", "queue_summary"},
		{"manage_system", "diagnostics"},
	}
	for _, tc := range mustNotConfirm {
		if mcpPolicyFor(tc.tool, tc.action).Confirm {
			t.Errorf("%s %s should not require confirm", tc.tool, tc.action)
		}
	}
	// Read-only tools never require confirm and never carry a write scope
	// (admin read tools such as list_audit keep the admin role/scope gate).
	for _, tool := range agentdocs.Tools() {
		if !tool.ReadOnly {
			continue
		}
		if p := mcpPolicyFor(tool.Name, ""); p.Confirm || p.Scope == "write" {
			t.Errorf("read-only tool %s has policy %+v", tool.Name, p)
		}
	}
	// Admin-only tools mirror the REST admin role gate.
	for _, tc := range []struct{ tool, action string }{
		{"manage_org", "list_members"}, {"list_audit", "list"}, {"exec_job", "run"},
		{"manage_runners", "drain"}, {"manage_settings", "set"}, {"manage_settings", "list_runtime"},
		{"manage_settings", "set_runtime"}, {"manage_settings", "unset_runtime"}, {"manage_settings", "sync_env"},
		{"manage_deployments", "env_set"},
		{"manage_system", "diagnostics"}, {"manage_system", "maintenance"}, {"manage_system", "rekey"},
		{"manage_project", "delete"},
	} {
		p := mcpPolicyFor(tc.tool, tc.action)
		if p.Scope != "admin" || p.Role != "admin" {
			t.Errorf("%s %s policy = %+v, want admin scope+role", tc.tool, tc.action, p)
		}
	}
}

func TestMCPOutputMarkersAndLinks(t *testing.T) {
	// mcpAddMeta must preserve existing fields and add metadata deterministically.
	out := mcpAddMeta(map[string]any{"run_id": "r1", "verdict": map[string]any{"class": "code"}}, map[string]any{
		"untrusted_data": true, "ui": "/runs/r1",
	})
	if out["run_id"] != "r1" || out["untrusted_data"] != true || out["ui"] != "/runs/r1" {
		t.Fatalf("mcpAddMeta = %v", out)
	}
	if got := mcpPreviewEnvelope("control_run", "cancel", map[string]any{"run_id": "r1"}); got["preview"] != true || got["confirm_argument"] != "confirm" {
		t.Fatalf("preview envelope = %v", got)
	}
}
