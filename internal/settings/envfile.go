package settings

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const maxEnvBackups = 5

// EnvSyncResult reports the outcome of reconciling persisted runtime settings
// into the managed ENV file (KERN_ENV_FILE).
type EnvSyncResult struct {
	Status  string   `json:"status"` // synced | unconfigured | error
	Path    string   `json:"path,omitempty"`
	Updated []string `json:"updated,omitempty"`
	Removed []string `json:"removed,omitempty"`
	Drifted []string `json:"drifted,omitempty"`
	Backup  string   `json:"backup,omitempty"`
	Error   string   `json:"error,omitempty"`
}

var (
	envFileMuMap sync.Map // clean absolute path -> *sync.Mutex
)

func pathMutex(path string) *sync.Mutex {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = filepath.Clean(path)
	}
	m, _ := envFileMuMap.LoadOrStore(abs, &sync.Mutex{})
	return m.(*sync.Mutex)
}

func checkNotSymlink(path string) (os.FileInfo, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fi, fmt.Errorf("refusing to touch symlink %s", path)
	}
	return fi, nil
}

func unquoteEnvValue(raw string) string {
	v := strings.TrimSpace(raw)
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		return v[1 : len(v)-1]
	}
	if len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'' {
		return v[1 : len(v)-1]
	}
	return v
}

func formatEnvValue(val string) string {
	v := strings.ReplaceAll(val, "\r\n", `\n`)
	v = strings.ReplaceAll(v, "\n", `\n`)
	if v == "" {
		return ""
	}
	if strings.ContainsAny(v, " \t#'\"$") {
		return `"` + strings.ReplaceAll(v, `"`, `\"`) + `"`
	}
	return v
}

func parseEnvLine(line string) (key, val string, ok bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return "", "", false
	}
	trimmed = strings.TrimPrefix(trimmed, "export ")
	k, v, found := strings.Cut(trimmed, "=")
	if !found {
		return "", "", false
	}
	k = strings.TrimSpace(k)
	if k == "" {
		return "", "", false
	}
	return k, unquoteEnvValue(v), true
}

// ReadEnvFile parses KEY=VALUE entries from path, refusing symlinks.
func ReadEnvFile(path string) (map[string]string, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	if _, err := checkNotSymlink(path); err != nil {
		if os.IsNotExist(err) {
			return map[string]string{}, nil
		}
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		if k, v, ok := parseEnvLine(line); ok {
			out[k] = v
		}
	}
	return out, nil
}

// DetectDrift returns sorted registry setting keys whose managed ENV value is
// missing or differs from desired (key -> plaintext value).
func DetectDrift(path string, desired map[string]string) ([]string, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	current, err := ReadEnvFile(path)
	if err != nil {
		return nil, err
	}
	var drifted []string
	for key, want := range desired {
		spec, ok := Lookup(key)
		if !ok || spec.BootstrapOnly {
			continue
		}
		wantFmt := strings.ReplaceAll(strings.ReplaceAll(want, "\r\n", `\n`), "\n", `\n`)
		got, exists := current[spec.EnvVar]
		if !exists || got != wantFmt {
			drifted = append(drifted, key)
		}
	}
	sort.Strings(drifted)
	return drifted, nil
}

// SyncEnvFile atomically updates only non-bootstrap registry entries inside
// path while preserving comments, order, unmanaged keys, and bootstrap keys.
func SyncEnvFile(path string, desired map[string]string, unsetKeys []string) EnvSyncResult {
	path = strings.TrimSpace(path)
	if path == "" {
		return EnvSyncResult{Status: "unconfigured"}
	}
	res := EnvSyncResult{Status: "synced", Path: path}

	mu := pathMutex(path)
	mu.Lock()
	defer mu.Unlock()

	if _, err := checkNotSymlink(path); err != nil && !os.IsNotExist(err) {
		res.Status = "error"
		res.Error = err.Error()
		return res
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		res.Status = "error"
		res.Error = err.Error()
		return res
	}
	unlock, err := lockEnvFile(path)
	if err != nil {
		res.Status = "error"
		res.Error = err.Error()
		return res
	}
	defer unlock()

	// Build allowed EnvVar maps (non-bootstrap registry keys only).
	wantEnv := map[string]string{}
	for key, val := range desired {
		if spec, ok := Lookup(key); ok && !spec.BootstrapOnly {
			wantEnv[spec.EnvVar] = formatEnvValue(val)
		}
	}
	removeEnv := map[string]bool{}
	for _, key := range unsetKeys {
		if spec, ok := Lookup(key); ok && !spec.BootstrapOnly {
			removeEnv[spec.EnvVar] = true
			delete(wantEnv, spec.EnvVar)
		}
	}

	existing := ""
	fileExists := false
	if fi, err := checkNotSymlink(path); err == nil {
		fileExists = true
		_ = fi
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			res.Status = "error"
			res.Error = rerr.Error()
			return res
		}
		existing = string(raw)
	} else if !os.IsNotExist(err) {
		res.Status = "error"
		res.Error = err.Error()
		return res
	}

	var outLines []string
	seen := map[string]bool{}
	if existing != "" {
		rawLines := strings.Split(strings.TrimSuffix(existing, "\n"), "\n")
		for _, line := range rawLines {
			k, _, ok := parseEnvLine(line)
			if !ok {
				outLines = append(outLines, line)
				continue
			}
			if removeEnv[k] {
				res.Removed = append(res.Removed, k)
				continue
			}
			if newVal, managed := wantEnv[k]; managed {
				seen[k] = true
				newLine := k + "=" + newVal
				if line != newLine {
					res.Updated = append(res.Updated, k)
				}
				outLines = append(outLines, newLine)
				continue
			}
			outLines = append(outLines, line)
		}
	}

	var appendKeys []string
	for k := range wantEnv {
		if !seen[k] {
			appendKeys = append(appendKeys, k)
		}
	}
	sort.Strings(appendKeys)
	for _, k := range appendKeys {
		outLines = append(outLines, k+"="+wantEnv[k])
		res.Updated = append(res.Updated, k)
	}
	sort.Strings(res.Updated)
	sort.Strings(res.Removed)

	next := ""
	if len(outLines) > 0 {
		next = strings.Join(outLines, "\n") + "\n"
	}
	if fileExists && next == existing {
		return res
	}
	if fileExists {
		backupName := fmt.Sprintf("%s.bak.%s", path, time.Now().UTC().Format("20060102T150405.000000Z"))
		if err := os.WriteFile(backupName, []byte(existing), 0o600); err == nil {
			res.Backup = backupName
			pruneEnvBackups(path)
		}
	}

	tmp, err := os.CreateTemp(dir, ".kern-env-*")
	if err != nil {
		res.Status = "error"
		res.Error = err.Error()
		return res
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		res.Status = "error"
		res.Error = err.Error()
		return res
	}
	if _, err := tmp.WriteString(next); err != nil {
		_ = tmp.Close()
		res.Status = "error"
		res.Error = err.Error()
		return res
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		res.Status = "error"
		res.Error = err.Error()
		return res
	}
	if err := tmp.Close(); err != nil {
		res.Status = "error"
		res.Error = err.Error()
		return res
	}
	if err := os.Rename(tmpName, path); err != nil {
		res.Status = "error"
		res.Error = err.Error()
		return res
	}
	cleanup = false
	return res
}

func pruneEnvBackups(path string) {
	matches, err := filepath.Glob(path + ".bak.*")
	if err != nil || len(matches) <= maxEnvBackups {
		return
	}
	sort.Strings(matches)
	for _, old := range matches[:len(matches)-maxEnvBackups] {
		_ = os.Remove(old)
	}
}
