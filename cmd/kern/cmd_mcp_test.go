package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMCPInstallPreservesExistingConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))

	claudePath := filepath.Join(home, ".claude.json")
	existing := `{
  "theme": "dark",
  "mcpServers": {
    "other": { "command": "other-mcp", "args": ["serve"] }
  }
}
`
	if err := os.WriteFile(claudePath, []byte(existing), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &cli{json: true}
	if err := c.mcpInstall([]string{"claude", "--dry-run"}); err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	afterDry, _ := os.ReadFile(claudePath)
	if string(afterDry) != existing {
		t.Fatalf("dry-run modified existing config:\n%s", afterDry)
	}
	if err := c.mcpInstall([]string{"claude"}); err != nil {
		t.Fatalf("install claude: %v", err)
	}
	raw, _ := os.ReadFile(claudePath)
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("installed config invalid JSON: %v\n%s", err, raw)
	}
	if cfg["theme"] != "dark" {
		t.Fatalf("unrelated top-level field lost: %v", cfg)
	}
	servers, _ := cfg["mcpServers"].(map[string]any)
	if _, ok := servers["other"]; !ok {
		t.Fatalf("existing MCP server lost: %v", servers)
	}
	kernEntry, _ := servers["kern"].(map[string]any)
	if kernEntry["command"] != "kern" || len(kernEntry["args"].([]any)) != 2 {
		t.Fatalf("kern entry = %v", kernEntry)
	}
	// Idempotent second install keeps the same bytes.
	if err := c.mcpInstall([]string{"claude"}); err != nil {
		t.Fatalf("second install: %v", err)
	}
	again, _ := os.ReadFile(claudePath)
	if string(again) != string(raw) {
		t.Fatal("second install rewrote an already configured file")
	}

	// Invalid existing JSON is refused without overwriting.
	cursorPath := filepath.Join(home, ".cursor", "mcp.json")
	if err := os.MkdirAll(filepath.Dir(cursorPath), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cursorPath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.mcpInstall([]string{"cursor"}); err == nil {
		t.Fatal("invalid cursor config should fail")
	}
	bad, _ := os.ReadFile(cursorPath)
	if string(bad) != "{not json" {
		t.Fatalf("invalid config was overwritten: %q", bad)
	}

	// Codex TOML keeps existing tables and appends the KERN table.
	codexPath := filepath.Join(home, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(codexPath), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codexPath, []byte("[model]\nname = \"gpt\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.mcpInstall([]string{"codex"}); err != nil {
		t.Fatalf("install codex: %v", err)
	}
	toml, _ := os.ReadFile(codexPath)
	if !strings.Contains(string(toml), "[model]") || !strings.Contains(string(toml), "[mcp_servers.kern]") {
		t.Fatalf("codex config wrong:\n%s", toml)
	}
	if err := c.mcpInstall([]string{"codex"}); err != nil {
		t.Fatalf("second codex install: %v", err)
	}
	toml2, _ := os.ReadFile(codexPath)
	if strings.Count(string(toml2), "[mcp_servers.kern]") != 1 {
		t.Fatalf("codex config duplicated kern block:\n%s", toml2)
	}

	if err := c.mcpInstall([]string{"unknown-client"}); err == nil {
		t.Fatal("unknown client should fail")
	}
}
