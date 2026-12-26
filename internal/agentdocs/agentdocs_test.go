package agentdocs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func openapiPath(t *testing.T) string {
	t.Helper()
	p := filepath.Join("..", "..", "openapi.yaml")
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("openapi.yaml not found: %v", err)
	}
	return p
}

func TestCoverageDecisionsComplete(t *testing.T) {
	ops, err := Operations(openapiPath(t))
	if err != nil {
		t.Fatalf("operations: %v", err)
	}
	if len(ops) < 100 {
		t.Fatalf("parsed only %d operations from openapi.yaml", len(ops))
	}
	cov := CoverageMap()
	seen := map[string]bool{}
	tools := map[string]bool{}
	for _, tool := range Tools() {
		tools[tool.Name] = true
	}
	for _, op := range ops {
		seen[op.Key] = true
		c, ok := cov[op.Key]
		if !ok {
			t.Errorf("API operation %s has no CLI, MCP, or exclusion decision", op.Key)
			continue
		}
		if c.CLI == "" && c.MCP == "" && !strings.HasPrefix(c.Note, "excluded:") {
			t.Errorf("API operation %s has no CLI command, MCP tool, or excluded: reason (note=%q)", op.Key, c.Note)
		}
		if c.MCP != "" && !strings.HasPrefix(c.MCP, "(") && !tools[c.MCP] {
			t.Errorf("API operation %s maps to unknown canonical MCP tool %q", op.Key, c.MCP)
		}
		if c.Note != "" && strings.Contains(strings.ToLower(c.Note), "todo") {
			t.Errorf("API operation %s has placeholder decision %q", op.Key, c.Note)
		}
	}
	for key := range cov {
		if !seen[key] {
			t.Errorf("coverage decision %q names an operation not present in openapi.yaml", key)
		}
	}
	if len(ops) == 0 || len(cov) != len(seen) {
		t.Fatalf("coverage rows=%d operations=%d", len(cov), len(ops))
	}
}

func TestGeneratedDocsFresh(t *testing.T) {
	root := filepath.Join("..", "..")
	files, err := AllFiles(filepath.Join(root, "openapi.yaml"))
	if err != nil {
		t.Fatalf("render docs: %v", err)
	}
	for rel, want := range files {
		got, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Errorf("read %s: %v (run `go run ./cmd/docgen`)", rel, err)
			continue
		}
		if string(got) != want {
			t.Errorf("%s is stale; run `go run ./cmd/docgen`", rel)
		}
	}
}

func TestToolCatalogShape(t *testing.T) {
	tools := Tools()
	if len(tools) < 20 || len(tools) > 40 {
		t.Fatalf("canonical tool count = %d, want 20-40", len(tools))
	}
	names := map[string]bool{}
	for _, tool := range tools {
		if tool.Name == "" || tool.Description == "" || tool.Title == "" || tool.Category == "" {
			t.Errorf("tool %q missing name/title/category/description", tool.Name)
		}
		if names[tool.Name] {
			t.Errorf("duplicate canonical tool %q", tool.Name)
		}
		names[tool.Name] = true
		if tool.InputSchema["type"] != "object" {
			t.Errorf("tool %s input schema is not an object", tool.Name)
		}
	}
	aliases := AliasMap()
	legacy := []string{
		"kern_list_projects", "kern_list_runs", "kern_get_run", "kern_step_log",
		"kern_list_runners", "kern_set_runner_drain", "kern_get_project", "kern_exec_command",
		"kern_exec_repro", "kern_trigger_run", "kern_rerun_run", "kern_list_secrets",
		"kern_approve_run", "kern_cancel_run", "kern_diagnose_run", "kern_search_logs",
		"kern_wait_run", "kern_list_artifacts", "kern_create_preview", "kern_list_previews",
		"kern_revoke_preview", "kern_sync_project", "kern_remediate_job", "kern_approve_deployment",
		"kern_doctor", "kern_predict_run", "kern_optimize_project", "kern_list_flakes",
		"kern_exec_job", "kern_mint_agent_token",
	}
	for _, old := range legacy {
		canonical, ok := aliases[old]
		if !ok {
			t.Errorf("legacy tool %s is not preserved as an alias", old)
			continue
		}
		if !names[canonical] {
			t.Errorf("legacy tool %s aliases unknown canonical %q", old, canonical)
		}
	}
	for alias := range aliases {
		if names[alias] {
			t.Errorf("alias %q collides with canonical tool name", alias)
		}
	}
}
