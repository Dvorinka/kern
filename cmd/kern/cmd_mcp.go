package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// cmdMCP implements `kern mcp serve` (stdio bridge) and
// `kern mcp install <client>`.
func (c *cli) cmdMCP(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: kern mcp serve [--transport stdio] | kern mcp install <claude|codex|cursor|opencode|vscode> [--dry-run]")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "serve":
		return c.mcpServe(ctx, rest)
	case "install":
		return c.mcpInstall(rest)
	default:
		return fmt.Errorf("unknown mcp subcommand %q - try serve or install <client>", sub)
	}
}

// mcpServe is a stdio transport bridge: each newline-delimited JSON-RPC
// message on stdin is POSTed to /api/v1/mcp with the active profile's token
// (or KERN_TOKEN); the response is written as one JSON line on stdout. The
// server-side MCP handler remains the single implementation of tools, auth,
// scopes, tenant isolation, confirmations and audit.
func (c *cli) mcpServe(ctx context.Context, args []string) error {
	opts, _ := parseFlags(args, "transport")
	if opts["transport"] != "" && opts["transport"] != "stdio" {
		return fmt.Errorf("--transport %q is not supported; stdio bridge only (use /api/v1/mcp for streamable HTTP)", opts["transport"])
	}
	if err := c.requireAuth(); err != nil {
		return err
	}
	endpoint := strings.TrimRight(c.server, "/") + "/api/v1/mcp"
	httpClient := &http.Client{}
	type rpcID struct {
		ID json.RawMessage `json:"id"`
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64<<10), 8<<20)
	sessionID := ""
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		// Keep our own copy: scanner reuses its buffer.
		msg := append([]byte(nil), line...)
		var meta rpcID
		_ = json.Unmarshal(msg, &meta)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(msg))
		if err != nil {
			fmt.Fprintln(os.Stderr, "kern mcp serve:", err)
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+c.token)
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			if len(meta.ID) == 0 || string(meta.ID) == "null" {
				continue
			}
			writeMCPError(os.Stdout, meta.ID, -32000, "bridge: "+err.Error())
			continue
		}
		if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
			sessionID = sid
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent || len(bytes.TrimSpace(body)) == 0 {
			if resp.StatusCode >= 400 {
				fmt.Fprintf(os.Stderr, "kern mcp serve: HTTP %d\n", resp.StatusCode)
			}
			continue
		}
		trimmed := bytes.TrimSpace(body)
		if json.Valid(trimmed) {
			var probe map[string]any
			if json.Unmarshal(trimmed, &probe) == nil {
				os.Stdout.Write(trimmed)
				os.Stdout.Write([]byte("\n"))
				continue
			}
		}
		// Server-level error envelope (e.g. 401/403): translate to JSON-RPC
		// error for request messages and keep stderr readable.
		msgText := strings.TrimSpace(string(body))
		var envelope struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(trimmed, &envelope) == nil && envelope.Error.Message != "" {
			msgText = envelope.Error.Code + ": " + envelope.Error.Message
		}
		if len(meta.ID) > 0 && string(meta.ID) != "null" {
			writeMCPError(os.Stdout, meta.ID, -32000, msgText)
		} else if resp.StatusCode >= 400 {
			fmt.Fprintf(os.Stderr, "kern mcp serve: HTTP %d: %s\n", resp.StatusCode, msgText)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read stdin: %w", err)
	}
	return nil
}

func writeMCPError(w io.Writer, id json.RawMessage, code int, msg string) {
	payload := map[string]any{
		"jsonrpc": "2.0", "id": json.RawMessage(id),
		"error": map[string]any{"code": code, "message": msg},
	}
	b, _ := json.Marshal(payload)
	fmt.Fprintln(w, string(b))
}

type mcpClientConfig struct {
	name      string
	path      string
	format    string // json | toml
	jsonPath  []string
	entry     func() map[string]any
	tomlBlock string
}

func xdgConfigHome(home string) string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Clean(xdg)
	}
	return filepath.Join(home, ".config")
}

func mcpClientSpecs(cwd string) (map[string]mcpClientConfig, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	configHome := xdgConfigHome(home)
	stdio := func() map[string]any {
		return map[string]any{"command": "kern", "args": []string{"mcp", "serve"}}
	}
	return map[string]mcpClientConfig{
		"claude": {name: "claude", path: filepath.Join(home, ".claude.json"), format: "json",
			jsonPath: []string{"mcpServers", "kern"}, entry: stdio},
		"cursor": {name: "cursor", path: filepath.Join(home, ".cursor", "mcp.json"), format: "json",
			jsonPath: []string{"mcpServers", "kern"}, entry: stdio},
		"opencode": {name: "opencode", path: filepath.Join(configHome, "opencode", "opencode.json"), format: "json",
			jsonPath: []string{"mcp", "kern"}, entry: func() map[string]any {
				return map[string]any{"type": "local", "command": []string{"kern", "mcp", "serve"}, "enabled": true}
			}},
		"vscode": {name: "vscode", path: filepath.Join(cwd, ".vscode", "mcp.json"), format: "json",
			jsonPath: []string{"servers", "kern"}, entry: func() map[string]any {
				return map[string]any{"type": "stdio", "command": "kern", "args": []string{"mcp", "serve"}}
			}},
		"codex": {name: "codex", path: filepath.Join(home, ".codex", "config.toml"), format: "toml",
			tomlBlock: "[mcp_servers.kern]\ncommand = \"kern\"\nargs = [\"mcp\", \"serve\"]\n"},
	}, nil
}

func (c *cli) mcpInstall(args []string) error {
	opts, pos := parseFlagsEx(args, []string{"dry-run"})
	if len(pos) != 1 {
		return fmt.Errorf("usage: kern mcp install <claude|codex|cursor|opencode|vscode> [--dry-run]")
	}
	cwd, _ := os.Getwd()
	specs, err := mcpClientSpecs(cwd)
	if err != nil {
		return err
	}
	spec, ok := specs[strings.ToLower(pos[0])]
	if !ok {
		return fmt.Errorf("unknown MCP client %q - supported: claude, codex, cursor, opencode, vscode", pos[0])
	}
	oldBytes, readErr := os.ReadFile(spec.path)
	exists := readErr == nil
	if readErr != nil && !os.IsNotExist(readErr) {
		return fmt.Errorf("read %s: %w", spec.path, readErr)
	}
	old := string(oldBytes)
	var updated string
	switch spec.format {
	case "json":
		updated, err = mergeMCPJSON(old, spec.jsonPath, spec.entry())
	case "toml":
		updated, err = mergeMCPTOML(old, spec.tomlBlock)
	default:
		return fmt.Errorf("unsupported config format %q", spec.format)
	}
	if err != nil {
		return fmt.Errorf("%s: %w (existing config left untouched)", spec.path, err)
	}
	if exists && updated == old {
		c.orJSON(map[string]any{"client": spec.name, "path": spec.path, "changed": false, "already_configured": true}, func() {
			fmt.Printf("%s is already configured for KERN at %s\n", spec.name, spec.path)
		})
		return nil
	}
	preview := mcpInstallPreview(spec, old, exists)
	previewText := renderMCPInstallPreview(preview)
	if opts["dry-run"] == "true" {
		if c.json {
			c.orJSON(map[string]any{"client": spec.name, "path": spec.path, "changed": true, "dry_run": true, "preview": preview}, nil)
		} else {
			fmt.Print(previewText)
			fmt.Printf("dry-run: would write %s (no change made)\n", spec.path)
		}
		return nil
	}
	if err := writeFileAtomic(spec.path, []byte(updated), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", spec.path, err)
	}
	c.orJSON(map[string]any{"client": spec.name, "path": spec.path, "changed": true, "written": true, "preview": preview}, func() {
		fmt.Print(previewText)
		fmt.Printf("installed KERN MCP server for %s in %s\n", spec.name, spec.path)
		fmt.Println("Start a new client session; `kern mcp serve` uses the active profile or KERN_TOKEN.")
	})
	return nil
}

// mcpInstallPreview describes only the intended KERN entry: never the raw
// previous config, which may hold unrelated credentials and private settings.
func mcpInstallPreview(spec mcpClientConfig, old string, exists bool) map[string]any {
	action := "add"
	if exists && mcpEntryPresent(spec, old) {
		action = "replace"
	}
	entryPath := spec.jsonPath
	var entry any
	if spec.format == "toml" {
		entryPath = []string{"mcp_servers", "kern"}
		entry = strings.TrimRight(spec.tomlBlock, "\n")
	} else {
		entry = spec.entry()
	}
	if len(entryPath) == 0 {
		entryPath = []string{"kern"}
	}
	return map[string]any{
		"client": spec.name, "path": spec.path, "format": spec.format,
		"action": action, "entry_path": entryPath, "entry": entry,
	}
}

func mcpEntryPresent(spec mcpClientConfig, old string) bool {
	if strings.TrimSpace(old) == "" {
		return false
	}
	if spec.format == "toml" {
		for _, line := range strings.Split(old, "\n") {
			if strings.TrimSpace(line) == "[mcp_servers.kern]" {
				return true
			}
		}
		return false
	}
	var root map[string]any
	if json.Unmarshal([]byte(old), &root) != nil {
		return false
	}
	var cur any = root
	for _, key := range spec.jsonPath {
		m, ok := cur.(map[string]any)
		if !ok {
			return false
		}
		next, ok := m[key]
		if !ok {
			return false
		}
		cur = next
	}
	return true
}

func renderMCPInstallPreview(preview map[string]any) string {
	var b strings.Builder
	fmt.Fprintf(&b, "KERN MCP entry for %s (%s) in %s:\n", preview["client"], preview["action"], preview["path"])
	entryPath, _ := preview["entry_path"].([]string)
	fmt.Fprintf(&b, "  entry: %s\n", strings.Join(entryPath, "."))
	if spec, ok := preview["entry"].(string); ok {
		for _, line := range strings.Split(spec, "\n") {
			b.WriteString("  " + line + "\n")
		}
	} else if raw, err := json.MarshalIndent(preview["entry"], "  ", "  "); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			b.WriteString("  " + line + "\n")
		}
	}
	b.WriteString("Only the KERN entry is shown; other config values are preserved and never printed.\n")
	return b.String()
}

func mergeMCPJSON(old string, path []string, entry map[string]any) (string, error) {
	root := map[string]any{}
	if strings.TrimSpace(old) != "" {
		if err := json.Unmarshal([]byte(old), &root); err != nil {
			return "", fmt.Errorf("existing JSON config is invalid: %w", err)
		}
	}
	cur := root
	for i, key := range path {
		if i == len(path)-1 {
			cur[key] = entry
			break
		}
		next, ok := cur[key].(map[string]any)
		if !ok {
			if existing, exists := cur[key]; exists && existing != nil {
				return "", fmt.Errorf("existing key %q is not an object", strings.Join(path[:i+1], "."))
			}
			next = map[string]any{}
			cur[key] = next
		}
		cur = next
	}
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return "", err
	}
	return string(out) + "\n", nil
}

func mergeMCPTOML(old, block string) (string, error) {
	const header = "[mcp_servers.kern]"
	const subtable = "[mcp_servers.kern."
	lines := strings.Split(old, "\n")
	start := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == header {
			start = i
			break
		}
	}
	if start < 0 {
		if strings.TrimSpace(old) == "" {
			return block, nil
		}
		base := strings.TrimRight(old, "\n")
		return base + "\n\n" + block, nil
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if strings.HasPrefix(t, "[") && !strings.HasPrefix(t, subtable) {
			end = i
			break
		}
	}
	// Preserve the rest of the file; replace only the KERN table (and any
	// old mcp_servers.kern.* subtables that belonged to it).
	prefix := strings.Join(lines[:start], "\n")
	if prefix != "" {
		prefix += "\n"
	}
	suffix := strings.Join(lines[end:], "\n")
	if suffix != "" && !strings.HasPrefix(suffix, "[") {
		// keep trailing content as-is
	}
	return prefix + strings.TrimRight(block, "\n") + "\n" + suffix, nil
}

func writeFileAtomic(path string, data []byte, defaultMode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	mode := defaultMode
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	tmp, err := os.CreateTemp(dir, ".kern-mcp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
