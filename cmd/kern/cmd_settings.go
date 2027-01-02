package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

type settingSpec struct {
	key  string
	kind string // string | int | secret
	def  string
}

var orgSettingSpecs = []settingSpec{
	{"self_heal", "string", "off"},
	{"public_ci", "string", "off"},
	{"auto_update", "string", "off"},
	{"auto_concurrency", "string", "on"},
	{"runner_autostart", "string", "on"},
	{"notify_url", "string", ""},
	{"notify_secret", "secret", ""},
	{"notify_events", "string", ""},
	{"notify_format", "string", "kern"},
	{"disk_alert_pct", "string", "10"},
	{"max_transient_retries", "string", "1"},
	{"toolset", "string", ""},
	{"min_runner_version", "string", ""},
	{"quarantine_dev_runners", "string", "off"},
	{"agent_webhook_url", "string", ""},
	{"agent_webhook_secret", "secret", ""},
	{"agent_auto_token", "string", "off"},
	{"auto_connect_repos", "string", "off"},
}

var projectSettingSpecs = []settingSpec{
	{"self_heal", "string", "inherit"},
	{"fork_gate", "string", "off"},
	{"pr_trust", "string", "off"},
	{"flaky_quarantine", "string", "off"},
	{"auto_concurrency", "string", "inherit"},
	{"icon_path", "string", ""},
	{"notify_url", "string", ""},
	{"artifact_quota_mb", "int", "0"},
	{"max_concurrent_jobs", "int", "0"},
	{"max_transient_retries", "string", "inherit"},
	{"prime_workflow", "string", ""},
	{"prime_auto", "string", "off"},
	{"on_pr_close", "string", ""},
	{"agent_webhook_url", "string", ""},
	{"agent_webhook_secret", "secret", ""},
}

func settingSpecsByScope(project bool) ([]settingSpec, map[string]settingSpec) {
	specs := orgSettingSpecs
	if project {
		specs = projectSettingSpecs
	}
	m := make(map[string]settingSpec, len(specs))
	for _, s := range specs {
		m[s.key] = s
	}
	return specs, m
}

func findSettingKey(key string, project bool) (settingSpec, bool, string) {
	_, m := settingSpecsByScope(project)
	if s, ok := m[key]; ok {
		return s, true, ""
	}
	_, other := settingSpecsByScope(!project)
	if _, ok := other[key]; ok {
		if project {
			return settingSpec{}, false, key + " is an org setting - omit --project"
		}
		return settingSpec{}, false, key + " is a project setting - pass --project S"
	}
	return settingSpec{}, false, "unknown setting " + key + " - run `kern settings keys" + map[bool]string{true: " --project S", false: ""}[project] + "`"
}

func secretSettingValue(pos []string) (string, error) {
	if len(pos) > 2 {
		return "", fmt.Errorf("secret settings take no positional value - omit the value to prompt, or pass `-` to read stdin")
	}
	if len(pos) == 2 {
		if pos[1] != "-" {
			return "", fmt.Errorf("secret settings never accept a positional value (it leaks into shell history) - omit the value to prompt, or pass `-` to read stdin")
		}
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return "", fmt.Errorf("read secret from stdin: %w", err)
		}
		v := strings.TrimRight(string(data), "\r\n")
		if v == "" {
			return "", fmt.Errorf("empty secret on stdin")
		}
		return v, nil
	}
	v, err := readPassword("secret value: ")
	if err != nil {
		return "", err
	}
	return v, nil
}

func (c *cli) cmdSettings(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: kern settings get|list|keys|set|unset|sync|diff|schema [key] [value] [--scope runtime] [--project S]")
	}
	if err := c.requireAuth(); err != nil {
		return err
	}
	opts, pos := parseFlagsEx(args[1:], []string{"yes", "dry-run"}, "project", "scope")
	switch scope := strings.TrimSpace(opts["scope"]); scope {
	case "runtime", "instance":
		return c.cmdRuntimeSettings(ctx, args[0], opts, pos)
	case "":
		switch args[0] {
		case "sync", "diff", "schema":
			return c.cmdRuntimeSettings(ctx, args[0], opts, pos)
		}
	case "org", "project":
		// Explicit org/project scope uses the policy flow below.
	default:
		return fmt.Errorf("unknown --scope %q (want org, project or runtime)", scope)
	}
	projectSlug := first(opts["project"], c.project)
	isProject := projectSlug != ""
	path := "/settings"
	if isProject {
		path = "/projects/" + projectSlug + "/settings"
	}
	switch args[0] {
	case "get", "list":
		var out map[string]any
		if err := c.api().get(ctx, path, nil, &out); err != nil {
			return err
		}
		if c.json {
			printJSON(out)
			return nil
		}
		specs, _ := settingSpecsByScope(isProject)
		for _, spec := range specs {
			if spec.kind == "secret" {
				set := false
				if v, ok := out[spec.key+"_set"].(bool); ok {
					set = v
				} else if v, ok := out["settings"].(map[string]any); ok {
					if sv, ok := v[spec.key].(string); ok && sv != "" {
						set = true
					}
				}
				state := "unset"
				if set {
					state = "set"
				}
				fmt.Printf("%s: %s\n", spec.key, state)
				continue
			}
			v := out[spec.key]
			if v == nil || fmt.Sprint(v) == "" {
				v = spec.def
			}
			fmt.Printf("%s: %v\n", spec.key, v)
		}
		if isProject {
			if v, ok := out["artifact_bytes"]; ok {
				fmt.Printf("artifact_bytes: %v (%s)\n", v, humanBytes(toInt64(v)))
			}
		}
	case "keys":
		specs, _ := settingSpecsByScope(isProject)
		rows := make([][]string, 0, len(specs))
		view := make([]map[string]string, 0, len(specs))
		scope := "org"
		if isProject {
			scope = "project"
		}
		for _, spec := range specs {
			rows = append(rows, []string{spec.key, scope, spec.kind, spec.def})
			view = append(view, map[string]string{
				"key": spec.key, "scope": scope, "type": spec.kind, "default": spec.def,
			})
		}
		c.orJSON(view, func() { table([]string{"KEY", "SCOPE", "TYPE", "DEFAULT"}, rows) })
	case "set":
		if len(pos) < 1 {
			return fmt.Errorf("usage: kern settings set <key> <value> [--project S]  (secret keys: omit value or pass `-` for stdin)")
		}
		key := pos[0]
		spec, ok, msg := findSettingKey(key, isProject)
		if !ok {
			return fmt.Errorf("%s", msg)
		}
		body := map[string]any{}
		display := ""
		if spec.kind == "secret" {
			v, err := secretSettingValue(pos)
			if err != nil {
				return err
			}
			body[key] = v
			display = "(redacted)"
		} else {
			if len(pos) < 2 {
				return fmt.Errorf("usage: kern settings set %s <value>%s", key, map[bool]string{true: " --project S", false: ""}[isProject])
			}
			v := pos[1]
			if spec.kind == "int" {
				n, err := strconv.ParseInt(v, 10, 64)
				if err != nil || n < 0 {
					return fmt.Errorf("%s must be a non-negative integer", key)
				}
				body[key] = n
				display = strconv.FormatInt(n, 10)
			} else {
				body[key] = v
				display = v
			}
		}
		var out map[string]any
		if err := c.api().put(ctx, path, body, &out); err != nil {
			return err
		}
		c.orJSON(map[string]any{"key": key, "value": display}, func() {
			fmt.Println(key, "=", display)
		})
	case "unset", "reset":
		if len(pos) < 1 {
			return fmt.Errorf("usage: kern settings unset <key> [--project S]")
		}
		key := pos[0]
		spec, ok, msg := findSettingKey(key, isProject)
		if !ok {
			return fmt.Errorf("%s", msg)
		}
		body := map[string]any{}
		if spec.kind == "int" {
			n, _ := strconv.ParseInt(spec.def, 10, 64)
			body[key] = n
		} else {
			body[key] = spec.def
		}
		var out map[string]any
		if err := c.api().put(ctx, path, body, &out); err != nil {
			return err
		}
		c.orJSON(map[string]any{"key": key, "value": spec.def, "reset": true}, func() {
			fmt.Printf("%s reset to default (%s) [%s]\n", key, spec.def, map[bool]string{true: "project", false: "org"}[isProject])
		})
	default:
		return fmt.Errorf("unknown settings subcommand %q - try get|list|keys|set|unset|sync|diff|schema", args[0])
	}
	return nil
}
