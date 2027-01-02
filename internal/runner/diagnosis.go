package runner

import (
	"fmt"
	"regexp"
	"strings"
)

// diagnosis is the structured failure record every failed step reports. It is
// deterministic: same log tail and exit code always produce the same record.
type diagnosis struct {
	Kind        string `json:"kind"`
	Summary     string `json:"summary"`
	Detail      string `json:"detail,omitempty"`
	Suggestion  string `json:"suggestion"`
	AgentPrompt string `json:"agent_prompt"`
	// Runner names the host that produced this diagnosis — the missing
	// tool's blast radius is per-host, and the drift report keys on it.
	Runner  string `json:"runner,omitempty"`
	Fixable bool   `json:"fixable"`
	// Retryable marks a transient infrastructure/startup failure that a
	// bounded auto-requeue can resolve (for example a service startup crash).
	Retryable   bool         `json:"retryable,omitempty"`
	Remediation *remediation `json:"remediation,omitempty"`
}

// serviceDiagnosis builds the service_oom / service_crashed verdict from the
// authoritative Docker state captured during service startup. transient marks
// startup crashes eligible for one bounded recreate and auto-requeue; an exit
// during startup with code 0 is a deterministic image/command error.
func serviceDiagnosis(service string, oomKilled bool, exitCode int, detail string, transient bool) *diagnosis {
	d := &diagnosis{Retryable: transient}
	fail := func(kind, summary, suggestion string) *diagnosis {
		d.Kind, d.Summary, d.Suggestion = kind, summary, suggestion
		d.Detail = detail
		d.AgentPrompt = "A CI job's service container `" + service + "` failed during startup. " +
			summary + " Suggested fix: " + suggestion
		if detail != "" {
			d.AgentPrompt += "\n\nService detail:\n" + detail
		}
		return d
	}
	if oomKilled || exitCode == 137 {
		return fail("service_oom",
			fmt.Sprintf("Service container `%s` was OOM-killed during startup (exit code %d)", service, exitCode),
			"raise the service's memory limit or reduce its startup memory footprint")
	}
	return fail("service_crashed",
		fmt.Sprintf("Service container `%s` exited during startup (exit code %d)", service, exitCode),
		"inspect the service logs below and fix the image, command, environment, or healthcheck")
}

// remediation carries an allow-listed command plan. Commands are built from
// templates with a sanitized package name — never interpolated from logs.
type remediation struct {
	Fix      []string `json:"fix"`
	Applied  bool     `json:"applied,omitempty"`
	Approved bool     `json:"approved,omitempty"`
	Result   string   `json:"result,omitempty"`
}

var (
	// Matches both `bash: foo: command not found` and a script header form:
	// `/kern/scripts/step-6-9.body.sh: line 3: curl: command not found`.
	cmdNotFoundRe  = regexp.MustCompile(`(?m)(?:^|[\s:])([a-zA-Z0-9._+\-/]+): (?:command )?not found`)
	execNotFoundRe = regexp.MustCompile(`executable file not found`)
	sharedLibRe    = regexp.MustCompile(`error while loading shared libraries: ([a-zA-Z0-9._+\-]+\.so[0-9.]*)`)
	daemonSigRe    = regexp.MustCompile(`(?i)cannot connect to the docker daemon|is the docker daemon running|error during connect|docker\.sock: connect:`)
	pkgNameRe      = regexp.MustCompile(`^[a-zA-Z0-9._+-]{1,64}$`)
	urlHostRe      = regexp.MustCompile(`(?i)https?://([a-z0-9.\-]+(?::[0-9]+)?)`)
	forbiddenRe    = regexp.MustCompile(`(?i)\b403\b|forbidden|statuscode=403`)
	probeRefusalRe = regexp.MustCompile(`(?i)(?:\blocalhost|127\.0\.0\.1|\[::1\])(?::| port )1\b`)
	refusedRe      = regexp.MustCompile(`(?i)err_connection_refused|econnrefused|connection refused|connectionrefusederror`)
	loopbackHostRe = regexp.MustCompile(`(?i)\blocalhost\b|127\.0\.0\.1|\[::1\]|(?:^|[^0-9a-f])::1(?:[^0-9a-f]|$)`)
)

// oomDiagnosis is the single OOM verdict shared by log-derived and
// authoritative Docker/cgroup detections.
func oomDiagnosis(jobMemory string) *diagnosis {
	d := &diagnosis{
		Kind:       "oom",
		Summary:    "Process was killed — likely cgroup OOM or SIGKILL (job memory ceiling " + jobMemory + ")",
		Suggestion: "raise KERN_JOB_MEMORY on the runner (currently " + jobMemory + ") or reduce the step's memory footprint",
	}
	d.AgentPrompt = "A CI step failed. " + d.Summary + " Suggested fix: " + d.Suggestion
	return d
}

// applyAuthoritativeOOM promotes a non-OOM verdict to oom when Docker/cgroup
// state proves a memory kill, even if the tool swallowed SIGKILL and exited 1.
func applyAuthoritativeOOM(d *diagnosis, authoritative bool, jobMemory string) *diagnosis {
	if !authoritative {
		return d
	}
	out := oomDiagnosis(jobMemory)
	if d != nil && d.Detail != "" {
		out.Detail = d.Detail
		out.AgentPrompt += "\n\nLog tail:\n" + d.Detail
	}
	return out
}

// localAppConnectionRefused reports whether the log shows a loopback
// connection refusal (Playwright/Chrome ERR_CONNECTION_REFUSED, Node
// ECONNREFUSED, curl) to the step's own app server rather than an external
// network outage.
func localAppConnectionRefused(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		if !loopbackHostRe.MatchString(line) || probeRefusalRe.MatchString(line) {
			continue
		}
		if refusedRe.MatchString(line) || strings.Contains(strings.ToLower(line), "failed to connect to") {
			return true
		}
	}
	return false
}

// Ignore port 1 negative probes in the retryable network fallback too.
func externalConnectionRefused(text string) bool {
	for line := range strings.SplitSeq(text, "\n") {
		if refusedRe.MatchString(line) && !probeRefusalRe.MatchString(line) {
			return true
		}
	}
	return false
}

// unfixablePkg lists missing commands whose package install cannot fix the
// failure: they need a daemon, socket, or privileged service the job container
// does not have. Auto-remediation would burn a retry and fail identically.
var unfixablePkg = map[string]bool{
	"docker": true, "dockerd": true, "containerd": true, "buildkitd": true,
	"podman": true, "buildah": true, "nerdctl": true, "sudo": true,
	"systemctl": true, "service": true,
}

// libPackage maps the shared libraries job images most often lack onto their
// Debian package. Not derivable in general — kept deliberately small.
var libPackage = map[string]string{
	"libatomic.so.1":       "libatomic1",
	"libstdc++.so.6":       "libstdc++6",
	"libgcc_s.so.1":        "libgcc-s1",
	"libz.so.1":            "zlib1g",
	"libssl.so.3":          "libssl3",
	"libcrypto.so.3":       "libssl3",
	"libncursesw.so.6":     "libncursesw6",
	"libncurses.so.6":      "libncurses6",
	"libpython3.11.so.1.0": "libpython3.11",
	"libpython3.12.so.1.0": "libpython3.12",
}

// diagnose maps a step failure onto a rule. Order matters: runner-side errors
// first, then exit-code signatures, then log patterns, then generic.
// jobMemory is the job container's cgroup ceiling (KERN_JOB_MEMORY); it is
// surfaced in OOM diagnoses so the operator sees the limit that was hit.
// trustLevel distinguishes an intentionally socket-less untrusted job
// from a trusted job where docker should exist. daemonAlive probes the host
// docker daemon lazily — it runs only when the log carries a docker-daemon
// signature, to tell a dead daemon (infra) apart from a job image that lacks
// a working docker client (user).
func diagnose(step StepSpec, exitCode int, logTail, stepErr, jobMemory, trustLevel string, daemonAlive func() bool) *diagnosis {
	d := &diagnosis{}
	fail := func(kind, summary, suggestion string) *diagnosis {
		d.Kind, d.Summary, d.Suggestion = kind, summary, suggestion
		d.AgentPrompt = "A CI step failed. " + summary + " Suggested fix: " + suggestion
		if logTail != "" {
			d.Detail = logTail
			d.AgentPrompt += "\n\nLog tail:\n" + logTail
		}
		return d
	}
	// stepErr is scanned alongside the log tail: runner-side failures
	// (container create, workspace write, image pull) produce no log, so an
	// ENOSPC or daemon error would otherwise fall through to script_failure.
	text := logTail + "\n" + stepErr
	lower := strings.ToLower(text)
	untrusted := trustLevel == "fork" || trustLevel == "pull_request"
	switch {
	case strings.Contains(lower, "panic: test timed out after"):
		return fail("test_timeout", "Go test exceeded its timeout", "inspect the running tests and goroutine dump for blocked calls or slow dependencies before changing go test -timeout")
	case strings.Contains(stepErr, "timed out"):
		return fail("step_timeout", "Step exceeded timeout-minutes and was killed",
			"raise timeout-minutes or split the work in the step")
	case strings.Contains(lower, "service_oom"):
		d = fail("service_oom", "A service container was OOM-killed during startup",
			"raise the service's memory limit or reduce its startup memory footprint")
		d.Retryable = true
		return d
	case strings.Contains(lower, "service_crashed"):
		d = fail("service_crashed", "A service container exited during startup",
			"inspect the service logs and fix the image, command, environment, or healthcheck")
		d.Retryable = true
		return d
	case strings.Contains(stepErr, "not supported"):
		return fail("unsupported_action",
			"The step uses an action KERN does not support yet",
			"replace the uses: step with a run: equivalent; see docs/compatibility.md")
	case strings.Contains(lower, "no new privileges") ||
		strings.Contains(lower, "sudo is unavailable in this sandboxed job"):
		// The image's stock sudo (or our sandbox shim) explains the boundary
		// in plain terms; report the same actionable verdict to dashboards
		// and check metadata instead of a generic script_failure.
		return fail("privilege_required",
			"Step requires privileged runtime capabilities (sudo/root/package installation/systemd/podman) that sandboxed jobs do not have",
			"run this job on a trusted/protected tier: enable project setting pr_trust=trusted for same-repo pull_request runs, or trigger on push, workflow_dispatch or pull_request_target; fork PRs can never be promoted")
	case strings.Contains(lower, "system has not been booted with systemd as init system") ||
		strings.Contains(lower, "failed to connect to user scope bus") ||
		strings.Contains(lower, "failed to connect to system scope bus"):
		return fail("systemd_unavailable",
			"Step requires host systemd (PID 1 user/system scope bus) but this executor is not systemd-capable",
			"run this job on a systemd-capable privileged host runner: request runs-on: [self-hosted, kern-systemd] with KERN_RUNNER_EXECUTOR=host, KERN_RUNNER_LABELS_ONLY=1 and KERN_RUNNER_LABELS=kern-systemd; Docker job containers do not have systemd PID 1")
	case untrusted && (daemonSigRe.MatchString(lower) || missingBinary(logTail) == "docker"):
		return fail("docker_unavailable",
			"Docker is unavailable in untrusted pull-request jobs",
			"skip Docker-dependent jobs for untrusted PRs, run them on trusted refs, or use a rootless builder when support lands; installing the Docker CLI cannot create the missing socket")
	case trustLevel == "fork" && egressDenied(logTail+"\n"+stepErr) != "":
		// Fork jobs reach the network only through the allowlist proxy; a
		// 403 there is policy, not a flake, so retrying cannot help.
		host := egressDenied(logTail + "\n" + stepErr)
		return fail("egress_blocked",
			"Fork PR job was refused network access to "+host+" by the egress allowlist",
			"fork PR jobs may only reach allowlisted public registries; fetch from the public upstream (not a private mirror), or ask a maintainer to allowlist the host or run the job on a trusted ref")
	case daemonSigRe.MatchString(lower) && daemonAlive != nil && !daemonAlive():
		// The daemon probe is the discriminator: the same stderr text
		// appears when a job's own docker CLI has no socket, but then
		// dockerd still answers the runner.
		return fail("daemon_gone",
			"The host docker daemon stopped answering mid-step — infrastructure failure, not the script",
			"the job is requeued onto a healthy runner; check dockerd on the affected runner if this repeats")
	case exitCode == 137 || strings.Contains(lower, "killed\n") ||
		strings.Contains(lower, "out of memory") || strings.Contains(lower, "outofmemoryerror") ||
		strings.Contains(lower, "daemon disappeared") || strings.Contains(lower, "signal: killed"):
		// Gradle's "daemon disappeared unexpectedly" and the Go compiler's
		// "signal: killed" are the cgroup OOM-killer's calling cards — the
		// kernel kills the fattest process in the container's memory group.
		d = oomDiagnosis(jobMemory)
		if logTail != "" {
			d.Detail = logTail
			d.AgentPrompt += "\n\nLog tail:\n" + logTail
		}
		return d
	case strings.Contains(lower, "no space left on device"):
		return fail("disk_full", "The job container ran out of disk space",
			"free disk on the runner host or raise the work-root quota")
	case strings.Contains(lower, "not a git repository") ||
		strings.Contains(lower, "actions/checkout found no usable git worktree"):
		return fail("workspace_missing_git",
			"The job workspace has no usable .git worktree",
			"retry the job; if it repeats, check the runner logs for warm-pool/checkout setup errors and run `kern doctor` — this is a runner workspace provisioning failure, not a workflow bug")
	case strings.Contains(lower, "resource not accessible by integration"):
		// The per-run GITHUB_TOKEN hit an endpoint its installation lacks:
		// most often `gh workflow run` needing actions:write (#322). The
		// manifest grant exists only for apps created after it shipped.
		return fail("github_token_scope",
			"GITHUB_TOKEN lacks the permission this call needs — the GitHub App was installed without the required scope",
			"grant the app the missing permission (e.g. Actions: write for workflow dispatch) in its GitHub settings, or declare a narrower permissions: ceiling")
	case strings.Contains(lower, "installation not allowed to write"):
		// GHCR refuses GitHub App installation tokens outright — the only
		// GITHUB_TOKEN a KERN run can mint. The fix is a credential, not a
		// retry: a PAT with write:packages stored as a project secret.
		return fail("ghcr_token",
			"GHCR denied the push — GITHUB_TOKEN is a GitHub App installation token, which GHCR rejects for package writes",
			"create a classic PAT with write:packages, store it as a project secret (e.g. GHCR_TOKEN), and use it for docker login instead of GITHUB_TOKEN")
	case strings.Contains(lower, "eacces") &&
		(strings.Contains(lower, "/kern/cache") || strings.Contains(lower, "root-owned files")):
		// npm/pnpm EACCES under the shared cache: a root-run docker action
		// poisoned entries the uid-1000 job user cannot write (#411). Not a
		// missing binary — the command exists, the cache does not.
		d = fail("cache_permissions",
			"The shared runner cache contains root-owned files the job user cannot write",
			"restore ownership on /kern/cache so uid-1000 jobs can write to it")
		d.Fixable = true
		d.Remediation = &remediation{Fix: []string{"chmod -R a+rwX /kern/cache 2>/dev/null || true"}}
		return d
	case strings.Contains(lower, "index.lock") &&
		(strings.Contains(lower, "file exists") || strings.Contains(lower, "another git process")):
		// Crashed/killed git operations leave .git/index.lock behind and block
		// every subsequent checkout/status command in the workspace.
		d = fail("stale_lock",
			"A stale .git/index.lock file is blocking git operations",
			"remove .git/index.lock and retry the step")
		d.Fixable = true
		d.Remediation = &remediation{Fix: []string{"rm -f .git/index.lock"}}
		return d
	case strings.Contains(lower, "could not get lock /var/lib/dpkg/lock") ||
		strings.Contains(lower, "dpkg was interrupted"):
		d = fail("pkg_lock",
			"The Debian package manager state was interrupted or locked",
			"repair interrupted dpkg state with `dpkg --configure -a`")
		d.Fixable = true
		d.Remediation = &remediation{Fix: []string{"dpkg --configure -a"}}
		return d
	case (strings.Contains(lower, "eintegrity") || strings.Contains(lower, "integrity checksum failed")) &&
		strings.Contains(lower, "npm"):
		d = fail("npm_cache",
			"The npm cache failed an integrity check (corrupted tarball or index)",
			"clean the npm cache (`npm cache clean --force`) and retry")
		d.Fixable = true
		d.Remediation = &remediation{Fix: []string{"npm cache clean --force"}}
		return d
	case strings.Contains(lower, "os error 32") ||
		(strings.Contains(lower, "being used by another process") && strings.Contains(lower, "failed to remove temporary directory")):
		// Cargo/rustc briefly hold archive temp files on Windows while Defender
		// or the search indexer scans them. The same job often passes on rerun.
		return fail("windows_file_lock",
			"A Windows file lock interrupted cargo/rustc archive cleanup — transient AV/indexer contention",
			"retry usually resolves it; exclude the kern work root and cargo/rustup caches from Defender and Windows Search indexing if it repeats")
	case strings.Contains(lower, "permission denied"):
		return fail("permission_denied", "A file or operation returned permission denied",
			"check file ownership in the workspace or run the command with the right user")
	case strings.Contains(lower, "build resource cleanup could not be confirmed"):
		// getployz/build@v1 kills the build's internal execution after 60s on
		// cold runners; the cleanup it then cannot confirm is the tell. The
		// step itself did nothing wrong — kind is transient so the job
		// auto-requeues instead of dying with a bare "a build step failed".
		return fail("build_killed",
			"The build action's internal 60s execution kill fired — infra flake, not the script",
			"the job is auto-requeued; if this repeats, the runner is cold-starting the build runtime and needs a warm retry budget")
	case strings.Contains(lower, "ployz-build-") &&
		(strings.Contains(lower, "stale") || strings.Contains(lower, "lock") ||
			strings.Contains(lower, "quarantin") || strings.Contains(lower, "already")):
		// Stale /var/tmp/ployz-build-* locks quarantine later builds on the
		// host (getployz/ployz#4174); workflows carry rm -rf pre-steps as a
		// workaround. The fix is the same command, first-class.
		d = fail("stale_lock",
			"A stale ployz-build lock under /var/tmp is quarantining the build",
			"clear /var/tmp/ployz-build-* on the runner host; the workaround is fixed for self_heal=auto")
		d.Fixable = true
		d.Remediation = &remediation{Fix: []string{"rm -rf /var/tmp/ployz-build-*"}}
		return d
	case strings.Contains(lower, "pnpm") && strings.Contains(lower, "store") &&
		(strings.Contains(lower, "enoent") || strings.Contains(lower, "err_pnpm") ||
			strings.Contains(lower, "unexpected end of json")):
		// A missing content blob corrupts the pnpm content-addressable
		// store and breaks store imports for every job on that host until
		// the store is pruned.
		d = fail("pnpm_store",
			"The pnpm store is corrupted — a missing content blob breaks store imports",
			"prune the store (`pnpm store prune`) or recreate it on the runner host")
		d.Fixable = true
		d.Remediation = &remediation{Fix: []string{"pnpm store prune"}}
		return d
	case sharedLibRe.MatchString(logTail):
		lib := sharedLibRe.FindStringSubmatch(logTail)[1]
		d = fail("missing_library",
			"Shared library `"+lib+"` is missing in the job image",
			"install the package that provides it, or use an image that ships it")
		if pkg := libPackage[lib]; pkg != "" {
			d.Suggestion = "install `" + pkg + "` in a prior step or use an image that ships it"
			d.Fixable = true
			d.Remediation = &remediation{Fix: installCommands(pkg)}
		}
		return d
	case exitCode == 127 || cmdNotFoundRe.MatchString(logTail) || execNotFoundRe.MatchString(logTail):
		// Checked before the network signatures: a missing command makes every
		// downstream call fail, and the app log that follows it is noise.
		pkg := missingBinary(logTail)
		d = fail("missing_binary", "A required command is missing in the job image",
			"install it in a prior step or switch to an image that ships it")
		if pkg != "" && unfixablePkg[pkg] {
			// Daemon/socket tools: installing the CLI does not provide the
			// service, so an auto-fix would just fail again on the next run.
			d.Summary = "Command `" + pkg + "` needs a daemon or socket the job image does not have"
			d.Suggestion = "install it in a prior step or use an image that ships it"
			d.AgentPrompt = "CI step failed: `" + pkg + "` requires a daemon or socket unavailable in the job container. " +
				"Suggested fix: " + d.Suggestion
			return d
		}
		if plan, ok := toolInstalls[pkg]; ok {
			// Curated tools are not apt-named — `apt-get install gh` 404s.
			// The tarball plan works identically inside a job container and
			// on a host executor, where it persists for later jobs.
			d.Summary = "Command `" + pkg + "` is missing in the job environment"
			d.Suggestion = "install " + plan.Pkg + " — or bake it into the job image"
			d.AgentPrompt = "CI step failed: `" + pkg + "` is not installed. " +
				"Suggested fix: " + d.Suggestion
			d.Fixable = true
			d.Remediation = &remediation{Fix: plan.Fix}
			return d
		}
		if hint, ok := toolHints[pkg]; ok {
			d.Summary = "Command `" + pkg + "` is missing in the job image"
			d.Suggestion = hint
			d.AgentPrompt = "CI step failed: `" + pkg + "` is not installed. " +
				"Suggested fix: " + hint
			return d
		}
		if pkg != "" {
			d.Summary = "Command `" + pkg + "` is missing in the job image"
			d.Suggestion = "install `" + pkg + "` in a prior step or use an image that ships it"
			d.AgentPrompt = "CI step failed: `" + pkg + "` is not installed in the container. " +
				"Suggested fix: " + d.Suggestion
			d.Fixable = true
			d.Remediation = &remediation{Fix: installCommands(pkg)}
		}
		return d
	case strings.Contains(lower, "<<<<<<<") || strings.Contains(lower, "found '<<'") || strings.Contains(lower, "found '>>'"):
		return fail("conflict_markers",
			"Unresolved merge-conflict markers are present in the checked-out source",
			"finish or redo the rebase/merge, remove <<<<<<<, ======= and >>>>>>> markers, and push the resolved branch")
	case strings.Contains(lower, "compilationerrorexception") ||
		strings.Contains(lower, "compilation error. see log") ||
		strings.Contains(lower, "unresolved reference") ||
		strings.Contains(lower, "cannot find symbol") ||
		strings.Contains(lower, "compilation failed"):
		// Compiler and test-compile errors are deterministic source/config
		// failures. They must win even when the same Gradle log contains
		// registry/status noise, otherwise the user is told to retry a build
		// that cannot pass until the code or test dependencies change.
		return fail("compile_error",
			"Compilation failed in the step",
			"fix the compiler diagnostics or missing test dependencies; retry alone will not resolve this")
	case strings.Contains(lower, "panic:"):
		return fail("panic", "The step panicked", "inspect the panic and the first application frame in the stack trace")
	case localAppConnectionRefused(text):
		// Playwright/Chrome E2E and dev-server tests that fail with
		// ERR_CONNECTION_REFUSED to localhost mean the app server never
		// started (or crashed) — an app boot bug, not a transient external
		// network outage that an automatic retry can fix.
		return fail("local_connection_refused",
			"The step's local app server refused connections on loopback (localhost/127.0.0.1)",
			"start the app server before the test/browser step (or wait for its readiness probe); this is an app boot failure, not an external network outage")
	case strings.Contains(lower, "could not resolve host") ||
		externalConnectionRefused(text) ||
		strings.Contains(lower, "err_connection_reset") ||
		strings.Contains(lower, "err_name_not_resolved") ||
		strings.Contains(lower, "err_connection_timed_out") ||
		strings.Contains(lower, "err_timed_out") ||
		strings.Contains(lower, "err_internet_disconnected") ||
		strings.Contains(lower, "econnaborted") ||
		strings.Contains(lower, "ehostunreach") ||
		strings.Contains(lower, "enetunreach") ||
		strings.Contains(lower, "network is unreachable") ||
		strings.Contains(lower, "i/o timeout") ||
		strings.Contains(lower, "tls handshake timeout") ||
		strings.Contains(lower, "connection reset") ||
		strings.Contains(lower, "econnreset") ||
		strings.Contains(lower, "esockettimedout") ||
		strings.Contains(lower, "etimedout") ||
		strings.Contains(lower, "eai_again") ||
		strings.Contains(lower, "epipe") ||
		strings.Contains(lower, "socket hang up") ||
		strings.Contains(lower, "unexpected eof") ||
		strings.Contains(lower, "early eof") ||
		strings.Contains(lower, "remote end hung up") ||
		strings.Contains(lower, "hash sum mismatch") ||
		strings.Contains(lower, "rpc failed") ||
		strings.Contains(lower, "toomanyrequests") ||
		strings.Contains(lower, "read timed out") ||
		strings.Contains(lower, "connect timed out") ||
		strings.Contains(lower, "too many requests") ||
		strings.Contains(lower, "rate limit") ||
		strings.Contains(lower, "status code 408") ||
		strings.Contains(lower, "status code 409") ||
		strings.Contains(lower, "status code 425") ||
		strings.Contains(lower, "status code 429") ||
		strings.Contains(lower, "status code 500") ||
		strings.Contains(lower, "status code 502") ||
		strings.Contains(lower, "status code 503") ||
		strings.Contains(lower, "status code 504"):
		// Registry 429s, reset connections and gateway 5xx are the fleet's
		// dominant flake — external, transient, retryable (unlike 4xx
		// auth/not-found, which stay script_failure).
		return fail("network", "A network call failed in the step",
			"transient registry/network flake — retry usually resolves it; verify outbound connectivity from the runner host if persistent")
	default:
		return fail("script_failure",
			"Step exited with code "+itoa(exitCode),
			"inspect the failing command's output above for the root cause")
	}
}

// egressDenied returns the host a fork job's egress proxy refused, "" when the
// log shows no refusal. The proxy's own body is the strong signal; clients that
// drop it (pnpm, go) still print a 403 next to the URL they fetched.
func egressDenied(text string) string {
	lower := strings.ToLower(text)
	sentinel := strings.Contains(lower, "kern egress: destination not in allowlist") ||
		strings.Contains(lower, "connect tunnel failed, response 403") ||
		strings.Contains(lower, "tunneling socket could not be established, statuscode=403")
	for _, line := range strings.Split(text, "\n") {
		if !sentinel && !forbiddenRe.MatchString(line) {
			continue
		}
		if m := urlHostRe.FindStringSubmatch(line); m != nil {
			return m[1]
		}
	}
	if sentinel {
		return "a non-allowlisted host"
	}
	return ""
}

// missingBinary extracts the command name from shell "not found" messages.
func missingBinary(tail string) string {
	if m := cmdNotFoundRe.FindStringSubmatch(tail); len(m) == 2 {
		name := m[1]
		if i := strings.LastIndex(name, "/"); i >= 0 {
			name = name[i+1:]
		}
		if pkgNameRe.MatchString(name) {
			return name
		}
	}
	return ""
}

// installCommands is the only remediation plan the runner may execute. The
// package manager is resolved at apply time inside the container; each command
// is a fixed template — the package name is the only variable and is regex-gated.
func installCommands(pkg string) []string {
	if pkg == "java" {
		// `java` is a binary name, not a package on any distro — each manager
		// ships the JDK under a different name. Headless variants suffice:
		// steps need the runtime, not the demos or src.zip.
		return []string{
			"if command -v apt-get >/dev/null; then apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq default-jdk-headless" +
				"; elif command -v apk >/dev/null; then apk add --no-cache openjdk21" +
				"; elif command -v microdnf >/dev/null; then microdnf install -y java-21-openjdk-headless" +
				"; else echo 'no supported package manager' >&2; exit 1; fi",
		}
	}
	return []string{
		"if command -v apt-get >/dev/null; then apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq " + pkg +
			"; elif command -v apk >/dev/null; then apk add --no-cache " + pkg +
			"; elif command -v microdnf >/dev/null; then microdnf install -y " + pkg +
			"; else echo 'no supported package manager' >&2; exit 1; fi",
	}
}
