package workflows

// Service containers (jobs.<id>.services). KERN runs each service on a shared
// per-job Docker network where its service name is the network alias — the
// same access model GitHub gives container jobs (servicename:port).
// credentials and ports are honoured; volumes are not (host bind mounts from
// workflow YAML would expose the runner filesystem to untrusted runs), and
// `options` accepts health checks and bounded in-memory storage.

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
)

var serviceNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// validateService checks one services.<name> entry and warns on unsupported keys.
func validateService(name string, raw any) error {
	if !serviceNameRe.MatchString(name) {
		return fmt.Errorf("service name %q must start alphanumeric and contain only letters, digits, '_', '-', '.'", name)
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return fmt.Errorf("service %q must be a mapping with an image", name)
	}
	img, _ := m["image"].(string)
	if strings.TrimSpace(img) == "" || strings.HasPrefix(strings.TrimSpace(img), "-") {
		return fmt.Errorf("service %q requires an image", name)
	}
	return nil
}

// serviceWarnings emits warnings for service keys KERN does not honour.
func serviceWarnings(d *diagnostics, path string, m map[string]any) {
	for k := range m {
		switch k {
		case "image", "env", "options", "ports", "credentials":
		case "volumes":
			d.warnf("services", path+".volumes", "service volumes are not implemented and are ignored")
		default:
			d.warnf("services", path+"."+k, fmt.Sprintf("service option %q is not implemented and is ignored", k))
		}
	}
}

var healthFlags = map[string]bool{
	"--health-cmd": true, "--health-interval": true, "--health-timeout": true,
	"--health-retries": true, "--health-start-period": true,
}

// compileService builds the runtime spec for one service. Call after
// validateService and serviceWarnings.
func compileService(d *diagnostics, path, name string, raw any) ServicePlan {
	m, _ := raw.(map[string]any)
	sp := ServicePlan{Name: name, Image: strings.TrimSpace(asString(m["image"]))}
	if env, ok := m["env"].(map[string]any); ok {
		sp.Env = map[string]string{}
		for k, v := range env {
			sp.Env[k] = asString(v)
		}
	}
	sp.Ports = compileServicePorts(d, path+".ports", m["ports"])
	sp.Credentials = compileCredentials(d, path+".credentials", m["credentials"])
	options, ignored, err := ServiceOptions(shellWords(asString(m["options"])))
	if err != nil {
		d.errorf("services", path+".options", err.Error())
	}
	for _, flag := range ignored {
		d.warnf("services", path+".options", fmt.Sprintf("unsupported service option %q ignored", flag))
	}
	sp.Options = options
	return sp
}

// ServiceOptions normalizes workflow tokens and revalidates persisted plans
// before Docker sees them. A service may request one mount and one shm size.
func ServiceOptions(tokens []string) (options, ignored []string, err error) {
	var tmpfs, shm bool
	for i := 0; i < len(tokens); i++ {
		flag, value, inline := strings.Cut(tokens[i], "=")
		if !healthFlags[flag] && flag != "--tmpfs" && flag != "--shm-size" {
			switch flag {
			case "--mount", "--volume", "--volumes-from", "-v":
				return nil, nil, fmt.Errorf("service host mounts are forbidden")
			}
			ignored = append(ignored, flag)
			continue
		}
		if !inline && i+1 < len(tokens) && !strings.HasPrefix(tokens[i+1], "-") {
			i++
			value = tokens[i]
		}
		if value == "" || strings.HasPrefix(value, "-") || strings.ContainsRune(value, 0) {
			return nil, nil, fmt.Errorf("invalid or missing %s value", flag)
		}
		switch flag {
		case "--shm-size":
			if shm || !boundedSize(value, 256<<20) {
				return nil, nil, fmt.Errorf("expected one positive --shm-size up to 256 MiB")
			}
			shm = true
		case "--tmpfs":
			target, opts, _ := strings.Cut(value, ":")
			if tmpfs || !tmpfsTarget.MatchString(target) || path.Clean(target) != target {
				return nil, nil, fmt.Errorf("expected one absolute, non-root --tmpfs container path")
			}
			tmpfs = true
			size := ""
			if opts != "" {
				for _, opt := range strings.Split(opts, ",") {
					switch opt {
					case "rw", "nosuid", "nodev", "noexec":
					default:
						v, ok := strings.CutPrefix(opt, "size=")
						if !ok || size != "" || !boundedSize(v, 1<<30) {
							return nil, nil, fmt.Errorf("invalid --tmpfs option: allow rw,nosuid,nodev,noexec and one positive size up to 1 GiB")
						}
						size = v
					}
				}
			}
			if size == "" {
				size = "256m"
			}
			value = target + ":rw,nosuid,nodev,noexec,size=" + size
		}
		options = append(options, flag, value)
	}
	return options, ignored, nil
}

var tmpfsTarget = regexp.MustCompile(`^/[a-zA-Z0-9._/-]+$`)
var serviceSize = regexp.MustCompile(`(?i)^([1-9][0-9]*)([kmg]?)b?$`)

func boundedSize(value string, limit uint64) bool {
	m := serviceSize.FindStringSubmatch(value)
	if m == nil {
		return false
	}
	n, err := strconv.ParseUint(m[1], 10, 64)
	switch strings.ToLower(m[2]) {
	case "k":
		limit >>= 10
	case "m":
		limit >>= 20
	case "g":
		limit >>= 30
	}
	return err == nil && n <= limit
}

// compileServicePorts normalises services.<name>.ports to "host:container"
// or "container" entries (with any /proto suffix preserved on the last
// number). GitHub maps the host side onto the runner's localhost; KERN
// honours the remap — a loopback forwarder inside the job's netns on
// bridge jobs, a real 127.0.0.1 publish on host-net jobs — so a portable
// workflow keeps working unmodified. A leading IP part (1.2.3.4:host:cont)
// is dropped: KERN always binds loopback inside the job's namespace.
func compileServicePorts(d *diagnostics, path string, raw any) []string {
	var entries []string
	switch v := raw.(type) {
	case string:
		entries = []string{v}
	case []any:
		for _, e := range v {
			entries = append(entries, asString(e))
		}
	case nil:
		return nil
	default:
		d.warnf("services", path, "service ports must be a string or list of strings")
		return nil
	}
	validPort := func(s string) bool {
		if n, err := strconv.Atoi(s); err != nil || n < 1 || n > 65535 {
			return false
		}
		return true
	}
	var ports []string
	for _, e := range entries {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		proto := ""
		if i := strings.LastIndex(e, "/"); i >= 0 {
			proto, e = e[i:], e[:i]
		}
		parts := strings.Split(e, ":")
		switch len(parts) {
		case 1:
			if !validPort(parts[0]) {
				d.warnf("services", path, fmt.Sprintf("service port %q is not a plain port mapping and is ignored", e+proto))
				continue
			}
			ports = append(ports, parts[0]+proto)
		case 2:
			if !validPort(parts[0]) || !validPort(parts[1]) {
				d.warnf("services", path, fmt.Sprintf("service port %q is not a plain port mapping and is ignored", e+proto))
				continue
			}
			if parts[0] == parts[1] {
				ports = append(ports, parts[0]+proto)
			} else {
				ports = append(ports, parts[0]+":"+parts[1]+proto)
			}
		case 3:
			// ip:host:container — the host-side IP is dropped; KERN binds
			// the job's loopback either way.
			if !validPort(parts[1]) || !validPort(parts[2]) {
				d.warnf("services", path, fmt.Sprintf("service port %q is not a plain port mapping and is ignored", e+proto))
				continue
			}
			if parts[1] == parts[2] {
				ports = append(ports, parts[1]+proto)
			} else {
				ports = append(ports, parts[1]+":"+parts[2]+proto)
			}
		default:
			d.warnf("services", path, fmt.Sprintf("service port %q is not a plain port mapping and is ignored", e+proto))
		}
	}
	return ports
}

// compileCredentials reads a credentials: {username, password} mapping.
// Both fields are required for a login; a partial map warns and is dropped
// rather than silently pulling unauthenticated.
func compileCredentials(d *diagnostics, path string, raw any) *RegistryCredentials {
	m, ok := raw.(map[string]any)
	if !ok {
		if raw != nil {
			d.warnf("services", path, "service credentials must be a mapping with username and password")
		}
		return nil
	}
	user, pass := asString(m["username"]), asString(m["password"])
	if strings.TrimSpace(user) == "" || strings.TrimSpace(pass) == "" {
		d.warnf("services", path, "service credentials require both username and password; ignored")
		return nil
	}
	return &RegistryCredentials{Username: user, Password: pass}
}

// shellWords splits a docker --options string honouring quotes — enough for
// --health-cmd "pg_isready -U x" style values.
func shellWords(s string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}
