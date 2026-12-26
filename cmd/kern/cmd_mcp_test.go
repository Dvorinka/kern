package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func captureMCPInstall(t *testing.T, c *cli, args []string) (string, string, error) {
	t.Helper()
	dir := t.TempDir()
	outPath := filepath.Join(dir, "stdout")
	errPath := filepath.Join(dir, "stderr")
	outFile, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	errFile, err := os.Create(errPath)
	if err != nil {
		outFile.Close()
		t.Fatal(err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outFile, errFile
	defer func() {
		os.Stdout, os.Stderr = oldOut, oldErr
	}()
	runErr := c.mcpInstall(args)
	_ = outFile.Close()
	_ = errFile.Close()
	outBytes, _ := os.ReadFile(outPath)
	errBytes, _ := os.ReadFile(errPath)
	return string(outBytes), string(errBytes), runErr
}

func TestMCPInstallSanitizedPreviewAndXDGAllClients(t *testing.T) {
	home := t.TempDir()
	xdg := t.TempDir()
	cwd := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Chdir(cwd)

	specs, err := mcpClientSpecs(cwd)
	if err != nil {
		t.Fatalf("mcpClientSpecs: %v", err)
	}
	wantPaths := map[string]string{
		"claude":   filepath.Join(home, ".claude.json"),
		"cursor":   filepath.Join(home, ".cursor", "mcp.json"),
		"vscode":   filepath.Join(cwd, ".vscode", "mcp.json"),
		"opencode": filepath.Join(xdg, "opencode", "opencode.json"),
		"codex":    filepath.Join(home, ".codex", "config.toml"),
	}
	for id, want := range wantPaths {
		if got := specs[id].path; got != want {
			t.Fatalf("%s path = %q, want %q", id, got, want)
		}
	}
	// OpenCode honors XDG_CONFIG_HOME and falls back to ~/.config when unset,
	// empty or relative (XDG requires an absolute path).
	for _, raw := range []string{"", "relative/xdg"} {
		t.Setenv("XDG_CONFIG_HOME", raw)
		fallback, err := mcpClientSpecs(cwd)
		if err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(home, ".config", "opencode", "opencode.json")
		if got := fallback["opencode"].path; got != want {
			t.Fatalf("opencode path with XDG_CONFIG_HOME=%q = %q, want %q", raw, got, want)
		}
	}
	t.Setenv("XDG_CONFIG_HOME", xdg)

	const (
		unrelatedJSON     = "UNRELATED_JSON_SECRET_MARKER_9f3a"
		unrelatedTOML     = "UNRELATED_TOML_SECRET_MARKER_7c2d"
		oldKernSecret     = "OLD_KERN_SECRET_MARKER_4b1e"
		oldSubtableSecret = "OLD_SUBTABLE_SECRET_MARKER_8a6f"
	)
	for id, spec := range specs {
		id := id
		spec := spec
		t.Run(id, func(t *testing.T) {
			if err := os.MkdirAll(filepath.Dir(spec.path), 0o750); err != nil {
				t.Fatal(err)
			}
			var original string
			if spec.format == "toml" {
				original = "[model]\nname = \"gpt\"\napi_key = \"" + unrelatedTOML + "\"\n\n" +
					"[mcp_servers.kern]\ncommand = \"old-kern\"\nenv = { OLD = \"" + oldKernSecret + "\" }\n\n" +
					"[mcp_servers.kern.env]\nTOKEN = \"" + oldSubtableSecret + "\"\n\n" +
					"[unrelated]\ntoken = \"" + unrelatedTOML + "\"\n"
			} else {
				root := map[string]any{
					"theme": "dark", "unrelatedKey": unrelatedJSON,
				}
				// Seed each client's own container path with an unrelated server
				// and a previous KERN entry that must be replaced safely.
				parent := map[string]any{}
				parent["other"] = map[string]any{
					"command": "other-mcp", "env": map[string]any{"API_KEY": unrelatedJSON},
				}
				parent["kern"] = map[string]any{
					"command": "old-kern", "env": map[string]any{"OLD": oldKernSecret},
				}
				cur := root
				for i, key := range spec.jsonPath {
					if i == len(spec.jsonPath)-1 {
						cur[key] = parent["kern"]
						break
					}
					if _, ok := cur[key]; !ok {
						cur[key] = map[string]any{}
					}
					cur = cur[key].(map[string]any)
				}
				if len(spec.jsonPath) == 2 {
					root[spec.jsonPath[0]].(map[string]any)["other"] = parent["other"]
				}
				raw, _ := json.MarshalIndent(root, "", "  ")
				original = string(raw) + "\n"
			}
			if err := os.WriteFile(spec.path, []byte(original), 0o640); err != nil {
				t.Fatal(err)
			}
			leaks := []string{unrelatedJSON, unrelatedTOML, oldKernSecret, oldSubtableSecret}

			// Text dry-run: sanitized structural preview, no raw config.
			out, errOut, err := captureMCPInstall(t, &cli{}, []string{id, "--dry-run"})
			if err != nil {
				t.Fatalf("text dry-run: %v", err)
			}
			for _, leak := range leaks {
				if strings.Contains(out, leak) || strings.Contains(errOut, leak) {
					t.Fatalf("text dry-run leaked %q:\nout=%s\nerr=%s", leak, out, errOut)
				}
			}
			if !strings.Contains(out, "KERN MCP entry") || !strings.Contains(out, spec.name) {
				t.Fatalf("text dry-run preview missing structural header: %s", out)
			}
			if errOut != "" {
				t.Fatalf("text dry-run wrote stderr: %s", errOut)
			}
			afterDry, _ := os.ReadFile(spec.path)
			if string(afterDry) != original {
				t.Fatal("dry-run modified existing config")
			}
			if fi, _ := os.Stat(spec.path); fi.Mode().Perm() != 0o640 {
				t.Fatalf("dry-run changed mode to %o", fi.Mode().Perm())
			}

			// JSON dry-run: only the sanitized entry preview.
			out, errOut, err = captureMCPInstall(t, &cli{json: true}, []string{id, "--dry-run"})
			if err != nil {
				t.Fatalf("json dry-run: %v", err)
			}
			for _, leak := range leaks {
				if strings.Contains(out, leak) || strings.Contains(errOut, leak) {
					t.Fatalf("json dry-run leaked %q: %s %s", leak, out, errOut)
				}
			}
			var dry map[string]any
			if err := json.Unmarshal([]byte(out), &dry); err != nil {
				t.Fatalf("json dry-run invalid JSON: %v\n%s", err, out)
			}
			if dry["changed"] != true || dry["dry_run"] != true {
				t.Fatalf("json dry-run envelope = %v", dry)
			}
			preview, _ := dry["preview"].(map[string]any)
			if preview == nil || preview["action"] != "replace" {
				t.Fatalf("json dry-run preview = %v", dry["preview"])
			}
			afterDry, _ = os.ReadFile(spec.path)
			if string(afterDry) != original {
				t.Fatal("json dry-run modified existing config")
			}

			// Normal install: preserves unrelated values and mode, replaces KERN.
			out, errOut, err = captureMCPInstall(t, &cli{}, []string{id})
			if err != nil {
				t.Fatalf("install %s: %v", id, err)
			}
			for _, leak := range leaks {
				if strings.Contains(out, leak) || strings.Contains(errOut, leak) {
					t.Fatalf("install output leaked %q:\n%s\n%s", leak, out, errOut)
				}
			}
			updated := string(mustRead(t, spec.path))
			unrelated := unrelatedJSON
			if spec.format == "toml" {
				unrelated = unrelatedTOML
			}
			if !strings.Contains(updated, unrelated) {
				t.Fatalf("unrelated value %q lost from %s", unrelated, spec.path)
			}
			if strings.Contains(updated, oldKernSecret) || strings.Contains(updated, oldSubtableSecret) {
				t.Fatalf("old KERN secret survived replacement:\n%s", updated)
			}
			if spec.format == "json" {
				var cfg map[string]any
				if err := json.Unmarshal([]byte(updated), &cfg); err != nil {
					t.Fatalf("installed JSON invalid: %v\n%s", err, updated)
				}
				if cfg["unrelatedKey"] != unrelatedJSON {
					t.Fatalf("unrelated top-level value lost: %v", cfg)
				}
			} else {
				if !strings.Contains(updated, "[unrelated]") || !strings.Contains(updated, unrelatedTOML) {
					t.Fatalf("unrelated TOML table lost:\n%s", updated)
				}
				if strings.Contains(updated, "[mcp_servers.kern.env]") {
					t.Fatalf("old KERN subtable survived:\n%s", updated)
				}
			}
			if !strings.Contains(updated, "mcp") && !strings.Contains(updated, "mcp_servers.kern") {
				t.Fatalf("installed KERN entry missing:\n%s", updated)
			}
			if fi, _ := os.Stat(spec.path); fi.Mode().Perm() != 0o640 {
				t.Fatalf("install changed mode to %o, want 0640", fi.Mode().Perm())
			}
			if matches, _ := filepath.Glob(filepath.Join(filepath.Dir(spec.path), ".kern-mcp-*")); len(matches) != 0 {
				t.Fatalf("temporary files left behind: %v", matches)
			}

			// Repeat is a no-op and leaks nothing in text or JSON output.
			for _, c := range []*cli{{}, {json: true}} {
				out, errOut, err = captureMCPInstall(t, c, []string{id})
				if err != nil {
					t.Fatalf("repeat install: %v", err)
				}
				for _, leak := range leaks {
					if strings.Contains(out, leak) || strings.Contains(errOut, leak) {
						t.Fatalf("repeat output leaked %q: %s %s", leak, out, errOut)
					}
				}
				if c.json && (!strings.Contains(out, `"changed": false`) || !strings.Contains(out, `"already_configured": true`)) {
					t.Fatalf("repeat JSON no-op = %s", out)
				}
			}
			if again := string(mustRead(t, spec.path)); again != updated {
				t.Fatal("repeat install rewrote an already configured file")
			}
		})
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestMCPInstallNewFileMode0600(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	t.Chdir(t.TempDir())
	specs, err := mcpClientSpecs(".")
	if err != nil {
		t.Fatal(err)
	}
	out, errOut, err := captureMCPInstall(t, &cli{}, []string{"opencode"})
	if err != nil || errOut != "" {
		t.Fatalf("install opencode: err=%v stderr=%s", err, errOut)
	}
	if strings.Contains(out, "UNRELATED") {
		t.Fatalf("unexpected output: %s", out)
	}
	fi, err := os.Stat(specs["opencode"].path)
	if err != nil {
		t.Fatalf("stat installed config: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("new file mode = %o, want 0600", fi.Mode().Perm())
	}
}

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
