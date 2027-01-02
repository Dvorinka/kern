package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dvorinka/kern/internal/auth"
	"github.com/dvorinka/kern/internal/secrets"
	"github.com/dvorinka/kern/internal/settings"
)

func TestRuntimeSettingsAPIPrecedenceWritebackAndRBAC(t *testing.T) {
	st, ctx, _ := openHATestStore(t)
	user, adminTok := bootstrapHAUser(t, ctx, st, "rt-settings", "rt-pass-123456")
	t.Cleanup(func() {
		_, _ = st.Pool().Exec(ctx, `DELETE FROM instance_settings WHERE key IN ('default_image', 'github_token', 'oidc_issuer')`)
	})

	envFile := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(envFile, []byte("# unmanaged\nKERN_DEFAULT_IMAGE=ubuntu:22.04\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cipher, err := secrets.New([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}

	srv, router := newHATestServer(t, st, nil, nil, nil, nil)
	srv.Cipher = cipher
	srv.Cfg.EnvFile = envFile
	srv.Cfg.DefaultImage = "ubuntu:22.04"

	// Non-admin member cannot read/write runtime settings.
	mem, err := st.CreateMember(ctx, user.OrgID, "m-"+user.Email, "Member", "x", "member")
	if err != nil {
		t.Fatal(err)
	}
	memTok, memHash, err := auth.NewToken(auth.APIPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAPIToken(ctx, mem.ID, "mem-rt", auth.TokenPrefix(memTok), memHash,
		[]string{"read", "write"}, nil, nil, nil, 0); err != nil {
		t.Fatal(err)
	}
	if w := haRequest(router, http.MethodGet, "/api/v1/settings/runtime", memTok, nil); w.Code != http.StatusForbidden {
		t.Fatalf("member GET /settings/runtime = %d, want 403", w.Code)
	}
	if w := haRequest(router, http.MethodGet, "/api/v1/settings/runtime", "", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauth GET /settings/runtime = %d, want 401", w.Code)
	}

	// Bootstrap-only keys rejected.
	if w := haRequest(router, http.MethodPatch, "/api/v1/settings/runtime", adminTok,
		[]byte(`{"values":{"database_url":"postgres://nope"}}`)); w.Code != http.StatusBadRequest {
		t.Fatalf("bootstrap PATCH = %d body=%s, want 400", w.Code, w.Body.String())
	}

	// Dry-run previews without persisting or mutating ENV file.
	w := haRequest(router, http.MethodPatch, "/api/v1/settings/runtime", adminTok,
		[]byte(`{"values":{"default_image":"ghcr.io/example/ci:1"},"dry_run":true}`))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"dry_run":true`) {
		t.Fatalf("dry-run PATCH = %d %s", w.Code, w.Body.String())
	}
	if srv.Cfg.DefaultImage != "ubuntu:22.04" {
		t.Fatalf("dry-run mutated cfg: %s", srv.Cfg.DefaultImage)
	}

	// Real PATCH applies hot setting, seals secret, writes ENV file mode 0600, and redacts response/audit.
	w = haRequest(router, http.MethodPatch, "/api/v1/settings/runtime", adminTok,
		[]byte(`{"values":{"default_image":"ghcr.io/example/ci:1","github_token":"ghp_topsecret_val","oidc_issuer":"https://idp.example.test"}}`))
	if w.Code != http.StatusOK {
		t.Fatalf("PATCH = %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "ghp_topsecret_val") {
		t.Fatal("PATCH response leaked plaintext secret")
	}
	var resp struct {
		RestartRequired []string               `json:"restart_required"`
		EnvSync         settings.EnvSyncResult `json:"env_sync"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.EnvSync.Status != "synced" {
		t.Fatalf("env_sync = %+v, want synced", resp.EnvSync)
	}
	if srv.Cfg.DefaultImage != "ghcr.io/example/ci:1" {
		t.Fatalf("hot setting not applied: %s", srv.Cfg.DefaultImage)
	}
	if len(resp.RestartRequired) != 2 || resp.RestartRequired[0] != "github_token" || resp.RestartRequired[1] != "oidc_issuer" {
		t.Fatalf("restart_required = %v, want [github_token oidc_issuer]", resp.RestartRequired)
	}

	// ENV file reflects overrides with mode 0600.
	m, err := settings.ReadEnvFile(envFile)
	if err != nil || m["KERN_DEFAULT_IMAGE"] != "ghcr.io/example/ci:1" {
		t.Fatalf("env file = %v err=%v", m, err)
	}

	// Optimistic revision conflict returns 409.
	if w = haRequest(router, http.MethodPatch, "/api/v1/settings/runtime", adminTok,
		[]byte(`{"values":{"default_image":"conflict"},"expected_revisions":{"default_image":99}}`)); w.Code != http.StatusConflict {
		t.Fatalf("stale revision PATCH = %d body=%s, want 409", w.Code, w.Body.String())
	}

	// Audit rows never leak secret plaintext.
	var leakCount int
	if err := st.Pool().QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE metadata::text LIKE '%ghp_topsecret_val%'`).Scan(&leakCount); err != nil || leakCount != 0 {
		t.Fatalf("audit leaked secret: count=%d err=%v", leakCount, err)
	}

	// Drift detected after external edit, repaired by POST /settings/runtime/sync.
	if err := os.WriteFile(envFile, []byte("KERN_DEFAULT_IMAGE=drifted\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w = haRequest(router, http.MethodGet, "/api/v1/settings/runtime", adminTok, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"default_image"`) || !strings.Contains(w.Body.String(), `"drift":true`) {
		t.Fatalf("GET runtime did not flag drift: %d %s", w.Code, w.Body.String())
	}
	if w = haRequest(router, http.MethodPost, "/api/v1/settings/runtime/sync", adminTok, nil); w.Code != http.StatusOK {
		t.Fatalf("POST sync = %d %s", w.Code, w.Body.String())
	}
	m, _ = settings.ReadEnvFile(envFile)
	if m["KERN_DEFAULT_IMAGE"] != "ghcr.io/example/ci:1" {
		t.Fatalf("sync did not repair drift: %v", m)
	}

	// DELETE unsets override and removes managed ENV key.
	if w = haRequest(router, http.MethodDelete, "/api/v1/settings/runtime/default_image", adminTok, nil); w.Code != http.StatusOK {
		t.Fatalf("DELETE default_image = %d %s", w.Code, w.Body.String())
	}
	m, _ = settings.ReadEnvFile(envFile)
	if _, exists := m["KERN_DEFAULT_IMAGE"]; exists {
		t.Fatalf("DELETE did not remove ENV entry: %v", m)
	}
}

// TestRuntimeSettingsMCPToolsAndResource drives the same runtime surface over
// MCP: schema read, set/list, the confirm gate on unset and sync, the legacy
// aliases, the admin scope gate, and the kern://settings/schema resource.
func TestRuntimeSettingsMCPToolsAndResource(t *testing.T) {
	st, ctx, _ := openHATestStore(t)
	user, adminTok := bootstrapHAUser(t, ctx, st, "rt-mcp", "rt-pass-123456")
	envFile := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(envFile, []byte("# managed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cipher, err := secrets.New([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	srv, router := newHATestServer(t, st, nil, nil, nil, nil)
	srv.Cipher = cipher
	srv.Cfg.EnvFile = envFile
	t.Cleanup(func() {
		_, _ = st.Pool().Exec(ctx, `DELETE FROM instance_settings WHERE key = 'default_image'`)
	})

	// schema is a read action.
	if isErr, text := mcpToolCall(t, router, adminTok, "manage_settings", map[string]any{"action": "schema"}); isErr || !strings.Contains(text, "default_image") {
		t.Fatalf("manage_settings schema: err=%v text=%s", isErr, text)
	}

	// set_runtime persists, applies hot, and writes the managed env file.
	if isErr, text := mcpToolCall(t, router, adminTok, "manage_settings", map[string]any{
		"action": "set_runtime", "key": "default_image", "value": "ghcr.io/mcp/ci:2",
	}); isErr {
		t.Fatalf("set_runtime: %s", text)
	}
	if srv.Cfg.DefaultImage != "ghcr.io/mcp/ci:2" {
		t.Fatalf("hot apply missing: %q", srv.Cfg.DefaultImage)
	}
	if m, _ := settings.ReadEnvFile(envFile); m["KERN_DEFAULT_IMAGE"] != "ghcr.io/mcp/ci:2" {
		t.Fatalf("env file = %v", m)
	}

	if isErr, text := mcpToolCall(t, router, adminTok, "manage_settings", map[string]any{"action": "list_runtime"}); isErr || !strings.Contains(text, "ghcr.io/mcp/ci:2") {
		t.Fatalf("list_runtime: err=%v %s", isErr, text)
	}

	// Bootstrap-only keys are refused.
	if isErr, text := mcpToolCall(t, router, adminTok, "manage_settings", map[string]any{
		"action": "set_runtime", "key": "database_url", "value": "postgres://nope",
	}); !isErr || !strings.Contains(text, "bootstrap") {
		t.Fatalf("bootstrap-only set_runtime allowed: err=%v %s", isErr, text)
	}

	// unset_runtime previews without confirm, then performs it.
	if isErr, text := mcpToolCall(t, router, adminTok, "manage_settings", map[string]any{"action": "unset_runtime", "key": "default_image"}); isErr || !strings.Contains(text, "requires_confirmation") {
		t.Fatalf("unset preview: err=%v %s", isErr, text)
	}
	if srv.Cfg.DefaultImage != "ghcr.io/mcp/ci:2" {
		t.Fatal("unset preview mutated state")
	}
	if isErr, text := mcpToolCall(t, router, adminTok, "manage_settings", map[string]any{"action": "unset_runtime", "key": "default_image", "confirm": true}); isErr {
		t.Fatalf("unset confirm: %s", text)
	}
	if m, _ := settings.ReadEnvFile(envFile); m["KERN_DEFAULT_IMAGE"] != "" {
		t.Fatalf("unset left env entry: %v", m)
	}

	// sync_env previews without confirm, then repairs.
	if isErr, text := mcpToolCall(t, router, adminTok, "manage_settings", map[string]any{"action": "sync_env"}); isErr || !strings.Contains(text, "requires_confirmation") {
		t.Fatalf("sync preview: err=%v %s", isErr, text)
	}
	if isErr, text := mcpToolCall(t, router, adminTok, "manage_settings", map[string]any{"action": "sync_env", "confirm": true}); isErr {
		t.Fatalf("sync confirm: %s", text)
	}

	// Legacy aliases route to the runtime actions.
	if isErr, text := mcpToolCall(t, router, adminTok, "kern_get_settings", map[string]any{}); isErr || !strings.Contains(text, "default_image") {
		t.Fatalf("kern_get_settings: err=%v %s", isErr, text)
	}
	if isErr, text := mcpToolCall(t, router, adminTok, "kern_set_settings", map[string]any{"key": "default_image", "value": "ubuntu:26.04"}); isErr {
		t.Fatalf("kern_set_settings: %s", text)
	}
	if isErr, text := mcpToolCall(t, router, adminTok, "kern_unset_setting", map[string]any{"key": "default_image", "confirm": true}); isErr {
		t.Fatalf("kern_unset_setting: %s", text)
	}
	if isErr, text := mcpToolCall(t, router, adminTok, "kern_sync_settings_env", map[string]any{"confirm": true}); isErr {
		t.Fatalf("kern_sync_settings_env: %s", text)
	}

	// A read-only token cannot reach the instance runtime surface.
	ro, roHash, err := auth.NewToken(auth.APIPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAPIToken(ctx, user.ID, "ro-rt", auth.TokenPrefix(ro), roHash, []string{"read"}, nil, nil, nil, 0); err != nil {
		t.Fatal(err)
	}
	if isErr, text := mcpToolCall(t, router, ro, "manage_settings", map[string]any{"action": "list_runtime"}); !isErr || !strings.Contains(text, "admin scope") {
		t.Fatalf("read-only list_runtime allowed: err=%v %s", isErr, text)
	}

	// The kern://settings/schema resource serves the typed registry.
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "resources/read",
		"params": map[string]any{"uri": "kern://settings/schema"},
	})
	w := haRequest(router, http.MethodPost, "/api/v1/mcp", adminTok, body)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "default_image") || !strings.Contains(w.Body.String(), "bootstrap") {
		t.Fatalf("resource read = %d %s", w.Code, w.Body.String())
	}
}
