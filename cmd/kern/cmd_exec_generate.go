package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/dvorinka/kern/internal/offload"
)

// splitDoubleDash separates kern flags from the ad-hoc command after `--`.
func splitDoubleDash(args []string) (flagArgs, commandArgs []string) {
	for i, a := range args {
		if a == "--" {
			return args[:i], args[i+1:]
		}
	}
	return args, nil
}

// parseRepeatedFlag extracts a repeatable long flag before the single-value
// parser runs. Values may be `--name value` or `--name=value`.
func parseRepeatedFlag(args []string, name string) ([]string, []string, error) {
	prefix := "--" + name
	var values, rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == prefix:
			if i+1 >= len(args) {
				return nil, nil, fmt.Errorf("%s requires a value", prefix)
			}
			i++
			values = append(values, args[i])
		case strings.HasPrefix(a, prefix+"="):
			v := strings.TrimPrefix(a, prefix+"=")
			if v == "" {
				return nil, nil, fmt.Errorf("%s requires a value", prefix)
			}
			values = append(values, v)
		default:
			rest = append(rest, a)
		}
	}
	return values, rest, nil
}

func parseExecInputs(pairs []string, rawJSON string) (map[string]any, error) {
	inputs := map[string]any{}
	if strings.TrimSpace(rawJSON) != "" {
		if err := json.Unmarshal([]byte(rawJSON), &inputs); err != nil {
			return nil, fmt.Errorf("--inputs must be a JSON object: %w", err)
		}
		if inputs == nil {
			return nil, fmt.Errorf("--inputs must be a JSON object")
		}
	}
	for _, pair := range pairs {
		k, v, ok := strings.Cut(pair, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, fmt.Errorf("--input must be key=value, got %q", pair)
		}
		inputs[strings.TrimSpace(k)] = v
	}
	return inputs, nil
}

func parseTCPPort(raw, flag string) (int, error) {
	port, err := strconv.Atoi(raw)
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("%s must be a TCP port between 1 and 65535", flag)
	}
	return port, nil
}

func cleanServeDir(raw string) (string, error) {
	return offload.CleanServeDir(raw)
}

func shellJoin(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shellQuote(a)
	}
	return strings.Join(quoted, " ")
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if strings.IndexFunc(s, func(r rune) bool {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return false
		}
		return !strings.ContainsRune("_-./:=+,@", r)
	}) == -1 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func generatedExecWorkflow(command string, runsOn, artifacts []string, serveDir string, servePort, tunnelPort int, previewTTL time.Duration) string {
	return offload.GeneratedExecWorkflow(command, runsOn, artifacts, serveDir, servePort, tunnelPort, previewTTL)
}
