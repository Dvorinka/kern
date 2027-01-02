package main

// Runtime (instance-wide) settings surface: registry-driven kernel settings
// persisted in instance_settings and projected into the managed ENV file.
// Reached through `kern settings <sub> --scope runtime`, or directly via the
// `sync`/`diff`/`schema` subcommands, which only exist for this scope.

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/dvorinka/kern/internal/settings"
)

type runtimeSettingsView struct {
	Groups            []settings.GroupMeta       `json:"groups"`
	Settings          []settings.ResolvedSetting `json:"settings"`
	EnvSync           settings.EnvSyncResult     `json:"env_sync"`
	EnvFileConfigured bool                       `json:"env_file_configured"`
}

type runtimeSchemaView struct {
	Groups   []settings.GroupMeta       `json:"groups"`
	Settings []settings.ResolvedSetting `json:"settings"`
}

type runtimePatchView struct {
	DryRun          bool                   `json:"dry_run"`
	RestartRequired []string               `json:"restart_required"`
	EnvSync         settings.EnvSyncResult `json:"env_sync"`
	Changes         []map[string]any       `json:"changes"`
}

type runtimeUnsetView struct {
	Unset           string                 `json:"unset"`
	RestartRequired []string               `json:"restart_required"`
	EnvSync         settings.EnvSyncResult `json:"env_sync"`
}

type runtimeSyncView struct {
	EnvSync settings.EnvSyncResult `json:"env_sync"`
}

func runtimeKeyHint() string {
	keys := make([]string, 0, len(settings.Registry()))
	for _, s := range settings.Registry() {
		keys = append(keys, s.Key)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}

func findResolved(items []settings.ResolvedSetting, key string) (settings.ResolvedSetting, bool) {
	for _, s := range items {
		if s.Key == key {
			return s, true
		}
	}
	return settings.ResolvedSetting{}, false
}

func runtimeValueDisplay(s settings.ResolvedSetting) string {
	if s.Secret {
		if s.SecretSet {
			return "(set)"
		}
		return "(unset)"
	}
	if s.Value == "" {
		return "(empty)"
	}
	return s.Value
}

func runtimeNotes(s settings.ResolvedSetting) string {
	var notes []string
	if s.BootstrapOnly {
		notes = append(notes, "bootstrap")
	} else if !s.HotReload {
		notes = append(notes, "restart")
	}
	if s.Drift {
		notes = append(notes, "drift")
	}
	if s.EnvPresent && s.Source != settings.SourceEnv {
		notes = append(notes, "env-shadowed")
	}
	return strings.Join(notes, ",")
}

func printRuntimeSettingsView(v runtimeSettingsView) {
	rows := make([][]string, 0, len(v.Settings))
	for _, s := range v.Settings {
		rows = append(rows, []string{s.Key, string(s.Source), string(s.Type), runtimeValueDisplay(s), runtimeNotes(s)})
	}
	table([]string{"KEY", "SOURCE", "TYPE", "VALUE", "NOTES"}, rows)
	printEnvSyncStatus(v.EnvSync, v.EnvFileConfigured)
}

func printEnvSyncStatus(r settings.EnvSyncResult, configured bool) {
	switch {
	case !configured || r.Status == "unconfigured":
		fmt.Println("env file: unconfigured (set KERN_ENV_FILE to persist settings across restarts)")
	case r.Status == "error":
		fmt.Printf("env file: error (%s)\n", r.Error)
	default:
		line := fmt.Sprintf("env file: %s (%s)", r.Status, r.Path)
		if len(r.Drifted) > 0 {
			line += fmt.Sprintf(" - %d drifted: %s", len(r.Drifted), strings.Join(r.Drifted, ", "))
		}
		fmt.Println(line)
	}
}

func (c *cli) fetchRuntimeSettings(ctx context.Context) (runtimeSettingsView, error) {
	var out runtimeSettingsView
	err := c.api().get(ctx, "/settings/runtime", nil, &out)
	return out, err
}

func (c *cli) cmdRuntimeSettings(ctx context.Context, sub string, opts map[string]string, pos []string) error {
	switch sub {
	case "list", "keys":
		view, err := c.fetchRuntimeSettings(ctx)
		if err != nil {
			return err
		}
		if c.json {
			printJSON(view)
			return nil
		}
		printRuntimeSettingsView(view)
		return nil
	case "get":
		view, err := c.fetchRuntimeSettings(ctx)
		if err != nil {
			return err
		}
		if len(pos) > 0 {
			key := pos[0]
			s, ok := findResolved(view.Settings, key)
			if !ok {
				return fmt.Errorf("unknown runtime setting %s", key)
			}
			view.Settings = []settings.ResolvedSetting{s}
		}
		if c.json {
			printJSON(view)
			return nil
		}
		printRuntimeSettingsView(view)
		return nil
	case "schema":
		var out runtimeSchemaView
		if err := c.api().get(ctx, "/settings/schema", nil, &out); err != nil {
			return err
		}
		if c.json {
			printJSON(out)
			return nil
		}
		rows := make([][]string, 0, len(out.Settings))
		for _, s := range out.Settings {
			reload := "hot"
			if s.BootstrapOnly {
				reload = "bootstrap"
			} else if !s.HotReload {
				reload = "restart"
			}
			rows = append(rows, []string{s.Key, s.EnvVar, s.Group, string(s.Type), s.Default, reload})
		}
		table([]string{"KEY", "ENV", "GROUP", "TYPE", "DEFAULT", "RELOAD"}, rows)
		return nil
	case "diff":
		view, err := c.fetchRuntimeSettings(ctx)
		if err != nil {
			return err
		}
		drifted := make([]settings.ResolvedSetting, 0)
		for _, s := range view.Settings {
			if s.Drift {
				drifted = append(drifted, s)
			}
		}
		c.orJSON(map[string]any{"env_sync": view.EnvSync, "drifted": drifted, "configured": view.EnvFileConfigured}, func() {
			if len(drifted) == 0 {
				printEnvSyncStatus(view.EnvSync, view.EnvFileConfigured)
				fmt.Println("no drift: managed env file matches persisted settings")
				return
			}
			rows := make([][]string, 0, len(drifted))
			for _, s := range drifted {
				rows = append(rows, []string{s.Key, s.EnvVar, runtimeValueDisplay(s)})
			}
			table([]string{"KEY", "ENV", "DESIRED"}, rows)
			fmt.Printf("%d drifted key(s); run `kern settings sync --yes` to repair\n", len(drifted))
		})
		return nil
	case "set":
		return c.runtimeSettingsSet(ctx, opts, pos)
	case "unset", "reset":
		return c.runtimeSettingsUnset(ctx, opts, pos)
	case "sync":
		return c.runtimeSettingsSync(ctx, opts)
	}
	return fmt.Errorf("unknown runtime settings subcommand %q - try list|get|keys|set|unset|sync|diff|schema", sub)
}

func (c *cli) runtimeSettingSpec(key string) (settings.SettingSpec, error) {
	spec, ok := settings.Lookup(key)
	if !ok {
		return settings.SettingSpec{}, fmt.Errorf("unknown runtime setting %s - try one of: %s", key, runtimeKeyHint())
	}
	if spec.BootstrapOnly {
		return settings.SettingSpec{}, fmt.Errorf("%s is bootstrap-only and must be changed in the environment (%s)", key, spec.EnvVar)
	}
	return spec, nil
}

func (c *cli) runtimeSettingsSet(ctx context.Context, opts map[string]string, pos []string) error {
	if len(pos) < 1 {
		return fmt.Errorf("usage: kern settings set --scope runtime <key> <value>  (secret keys: omit value or pass `-` for stdin)")
	}
	key := pos[0]
	spec, err := c.runtimeSettingSpec(key)
	if err != nil {
		return err
	}
	var val, display string
	if spec.Secret {
		v, err := secretSettingValue(pos)
		if err != nil {
			return err
		}
		val, display = v, "(redacted)"
	} else {
		if len(pos) < 2 {
			return fmt.Errorf("usage: kern settings set --scope runtime %s <value>", key)
		}
		val, display = pos[1], pos[1]
	}
	body := map[string]any{"values": map[string]string{key: val}}
	if opts["dry-run"] == "true" {
		body["dry_run"] = true
	}
	var out runtimePatchView
	if err := c.api().patch(ctx, "/settings/runtime", body, &out); err != nil {
		return err
	}
	c.orJSON(out, func() {
		if out.DryRun {
			fmt.Printf("dry-run: would set %s = %s\n", key, display)
		} else {
			fmt.Printf("%s = %s\n", key, display)
		}
		if len(out.RestartRequired) > 0 {
			fmt.Printf("restart required for %s - persisted now, applied on next start\n", strings.Join(out.RestartRequired, ", "))
		}
		printEnvSyncStatus(out.EnvSync, true)
	})
	return nil
}

func (c *cli) runtimeSettingsUnset(ctx context.Context, opts map[string]string, pos []string) error {
	if len(pos) < 1 {
		return fmt.Errorf("usage: kern settings unset --scope runtime <key> [--dry-run|--yes]")
	}
	key := pos[0]
	spec, err := c.runtimeSettingSpec(key)
	if err != nil {
		return err
	}
	view, err := c.fetchRuntimeSettings(ctx)
	if err != nil {
		return err
	}
	current, resolved := findResolved(view.Settings, key)
	if opts["dry-run"] == "true" {
		preview := map[string]any{
			"action": "settings.unset", "key": key, "env_var": spec.EnvVar,
			"current_source": current.Source, "reverts_to_default": spec.Default,
		}
		c.orJSON(preview, func() {
			if resolved && current.Source != settings.SourceOverride {
				fmt.Printf("dry-run: %s has no override (source %s) - nothing to unset\n", key, current.Source)
				return
			}
			fmt.Printf("dry-run: would unset %s (%s) and remove it from the managed env file; reverts to default %q\n", key, spec.EnvVar, spec.Default)
		})
		return nil
	}
	if opts["yes"] != "true" {
		return fmt.Errorf("unsetting %s rewrites the managed env file and reverts it to %q - preview with --dry-run, then re-run with --yes", key, spec.Default)
	}
	var out runtimeUnsetView
	if err := c.api().do(ctx, http.MethodDelete, "/settings/runtime/"+url.PathEscape(key), nil, nil, &out); err != nil {
		return err
	}
	c.orJSON(out, func() {
		fmt.Printf("%s unset (reverts to default %q)\n", key, spec.Default)
		if len(out.RestartRequired) > 0 {
			fmt.Printf("restart required for %s\n", strings.Join(out.RestartRequired, ", "))
		}
		printEnvSyncStatus(out.EnvSync, true)
	})
	return nil
}

func (c *cli) runtimeSettingsSync(ctx context.Context, opts map[string]string) error {
	view, err := c.fetchRuntimeSettings(ctx)
	if err != nil {
		return err
	}
	if opts["dry-run"] == "true" {
		c.orJSON(map[string]any{"dry_run": true, "env_sync": view.EnvSync, "configured": view.EnvFileConfigured}, func() {
			if !view.EnvFileConfigured {
				fmt.Println("dry-run: env file unconfigured (set KERN_ENV_FILE) - nothing would be written")
				return
			}
			if len(view.EnvSync.Drifted) == 0 {
				fmt.Printf("dry-run: %s already matches persisted settings - nothing to write\n", view.EnvSync.Path)
				return
			}
			fmt.Printf("dry-run: would repair %d drifted key(s): %s\n", len(view.EnvSync.Drifted), strings.Join(view.EnvSync.Drifted, ", "))
		})
		return nil
	}
	if opts["yes"] != "true" {
		return fmt.Errorf("sync rewrites the managed env file (KERN_ENV_FILE) - preview with --dry-run, then re-run with --yes")
	}
	var out runtimeSyncView
	if err := c.api().post(ctx, "/settings/runtime/sync", nil, &out); err != nil {
		return err
	}
	c.orJSON(out, func() {
		printEnvSyncStatus(out.EnvSync, true)
		if len(out.EnvSync.Updated) > 0 {
			fmt.Printf("updated: %s\n", strings.Join(out.EnvSync.Updated, ", "))
		}
		if len(out.EnvSync.Removed) > 0 {
			fmt.Printf("removed: %s\n", strings.Join(out.EnvSync.Removed, ", "))
		}
		if out.EnvSync.Backup != "" {
			fmt.Printf("backup: %s\n", out.EnvSync.Backup)
		}
	})
	return nil
}
