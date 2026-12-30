package runner

import (
	"strings"
	"testing"
)

func TestDiagnose(t *testing.T) {
	cases := []struct {
		name     string
		code     int
		tail     string
		stepErr  string
		wantKind string
		fixable  bool
	}{
		{"command not found bash", 127, "bash: line 2: jq: command not found\n", "", "missing_binary", true},
		{"command not found sh", 127, "sh: curl: not found\n", "", "missing_binary", true},
		{"command not found script header", 1, "/kern/scripts/step-6-9.body.sh: line 3: curl: command not found\n/kern/scripts/step-6-9.body.sh: line 3: curl: command not found\n", "", "missing_binary", true},
		{"shared lib", 127, "node: error while loading shared libraries: libatomic.so.1: cannot open shared object file\n", "", "missing_library", true},
		{"Go timeout after negative test", 1, "dial tcp 127.0.0.1:1: connect: connection refused\n--- PASS: TestNegative\npanic: test timed out after 10m0s", "", "test_timeout", false},
		{"Go timeout in step error", 1, "", "panic: test timed out after 1m0s", "test_timeout", false},
		{"panic after probe", 2, "connect ECONNREFUSED localhost:3000\npanic: nil pointer dereference", "", "panic", false},
		{"negative test only", 1, "dial tcp 127.0.0.1:1: connect: connection refused\n--- FAIL: TestOther", "", "script_failure", false},
		{"valid port starts with one", 1, "ECONNREFUSED localhost:1234", "", "local_connection_refused", false},
		{"timeout", 124, "", "step timed out after 30 seconds", "step_timeout", false},
		{"permission", 1, "touch: cannot touch '/etc/x': Permission denied\n", "", "permission_denied", false},
		{"ghcr install token", 1, "denied: permission_denied: installation not allowed to Write organization package\n", "", "ghcr_token", false},
		{"token scope", 1, "Error: Resource not accessible by integration - https://docs.github.com/rest/actions/workflows\n", "", "github_token_scope", false},
		{"network", 1, "curl: (6) Could not resolve host: api.example.com\n", "", "network", false},
		{"playwright localhost refused", 1, "Error: page.goto: net::ERR_CONNECTION_REFUSED at http://localhost:3000/login\n", "", "local_connection_refused", false},
		{"node loopback econnrefused", 1, "Error: connect ECONNREFUSED 127.0.0.1:4321\n", "", "local_connection_refused", false},
		{"ipv6 loopback refused", 1, "fetch failed: connect ECONNREFUSED [::1]:4173\n", "", "local_connection_refused", false},
		{"external playwright refused", 1, "Error: page.goto: net::ERR_CONNECTION_REFUSED at https://api.example.com/\n", "", "network", false},
		{"external curl refused", 1, "curl: (7) Failed to connect to api.example.com port 443: Connection refused\n", "", "network", false},
		{"playwright name not resolved", 1, "Error: page.goto: net::ERR_NAME_NOT_RESOLVED at https://missing.example.com/\n", "", "network", false},
		{"disk", 1, "write failed: No space left on device\n", "", "disk_full", false},
		{"disk in stepErr", 1, "", "prepare workspace: no space left on device", "disk_full", false},
		{"oom", 137, "", "", "oom", false},
		{"gradle daemon oom", 1, "Gradle build daemon disappeared unexpectedly (it may have been killed or may have crashed)\n", "", "oom", false},
		{"daemon exception", 1, "org.gradle.launcher.daemon.client.DaemonDisappearedException: Gradle build daemon disappeared\n", "", "oom", false},
		{"go compile killed", 1, "# github.com/ugorji/go/codec\ncompile: signal: killed\n", "", "oom", false},
		{"java oom", 1, "java.lang.OutOfMemoryError: Metaspace\n", "", "oom", false},
		{"maven 429", 1, "Could not GET 'https://repo.maven.apache.org/maven2/x/y.jar'. Received status code 429 from server: Too Many Requests\n", "", "network", false},
		{"registry 502", 1, "Get \"https://registry-1.docker.io/v2/\": received status code 502\n", "", "network", false},
		{"conn reset", 1, "read tcp 10.0.0.5:443: read: connection reset by peer\n", "", "network", false},
		{"npm socket timeout", 1, "npm ERR! network request to https://registry.npmjs.org failed, reason: ESOCKETTIMEDOUT\n", "", "network", false},
		{"kotlin compile beats network noise", 1, "Could not GET 'https://repo.maven.apache.org/maven2/x/y.pom'. Received status code 502 from server: Bad Gateway\ne: file:///workspace/engine-core/src/test/java/dev/example/SolarCalculatorTest.kt:8:12 Unresolved reference 'Assert'\ne: file:///workspace/engine-core/src/test/java/dev/example/SolarCalculatorTest.kt:21:4 Unresolved reference 'assertEquals'\norg.gradle.api.tasks.compile.CompilationErrorException: Compilation error. See log for more details\n", "", "compile_error", false},
		{"go conflict marker", 2, "internal/api/router.go:45: expected '}', found '<<'\n", "", "conflict_markers", false},
		{"generic", 2, "make: *** [all] Error 1\n", "", "script_failure", false},
		{"gh curated fix", 127, "bash: line 4: gh: command not found\n", "", "missing_binary", true},
		{"minisign curated fix", 127, "sh: minisign: not found\n", "", "missing_binary", true},
		{"tauri-driver hint", 127, "sh: tauri-driver: not found\n", "", "missing_binary", false},
		{"pnpm hint", 127, "sh: pnpm: not found\n", "", "missing_binary", false},
		{"ployz build kill", 1, "build resource cleanup could not be confirmed\n", "", "build_killed", false},
		{"ployz stale lock", 1, "quarantined: stale lock /var/tmp/ployz-build-1701 held by dead pid\n", "", "stale_lock", true},
		{"pnpm store corrupt", 1, "ENOENT: no such file or directory, open '/root/.local/share/pnpm/store/v3/files/ab/cdef'\n", "", "pnpm_store", true},
		{"npm cache eacces", 1, "npm error code EACCES\nnpm error syscall open\nnpm error path /kern/cache/npm/_cacache/tmp/xxx\nnpm error errno -13\nnpm error Your cache folder contains root-owned files\n", "", "cache_permissions", true},
		{"git index lock", 128, "fatal: Unable to create '/github/workspace/.git/index.lock': File exists.\nAnother git process seems to be running in this repository\n", "", "stale_lock", true},
		{"dpkg interrupted", 100, "E: dpkg was interrupted, you must manually run 'sudo dpkg --configure -a' to correct the problem.\n", "", "pkg_lock", true},
		{"npm integrity corrupt", 1, "npm ERR! code EINTEGRITY\nnpm ERR! sha512-abc integrity checksum failed\n", "", "npm_cache", true},
		{"windows archive lock", 1, "error: failed to build archive: failed to remove temporary directory: The process cannot access the file because it is being used by another process. (os error 32)\n", "", "windows_file_lock", false},
	}
	for _, tc := range cases {
		d := diagnose(StepSpec{}, tc.code, tc.tail, tc.stepErr, "6g", "trusted", func() bool { return true })
		if d.Kind != tc.wantKind {
			t.Errorf("%s: kind=%s want %s", tc.name, d.Kind, tc.wantKind)
		}
		if d.Fixable != tc.fixable {
			t.Errorf("%s: fixable=%v want %v", tc.name, d.Fixable, tc.fixable)
		}
		if d.AgentPrompt == "" || d.Suggestion == "" {
			t.Errorf("%s: diagnosis missing agent prompt or suggestion", tc.name)
		}
	}
}

func TestDiagnoseServiceOOMAndCrashVerdicts(t *testing.T) {
	if d := serviceDiagnosis("postgres", true, 137, "OOMKilled=true ExitCode=137", true); d.Kind != "service_oom" || !d.Retryable || d.Summary == "" || d.Suggestion == "" || !strings.Contains(d.Detail, "OOMKilled=true") {
		t.Fatalf("oom service diagnosis = %+v", d)
	}
	if d := serviceDiagnosis("redis", false, 1, "OOMKilled=false ExitCode=1", true); d.Kind != "service_crashed" || !d.Retryable || !strings.Contains(d.Summary, "redis") {
		t.Fatalf("crash service diagnosis = %+v", d)
	}
	if d := serviceDiagnosis("redis", false, 0, "OOMKilled=false ExitCode=0", false); d.Kind != "service_crashed" || d.Retryable {
		t.Fatalf("non-transient exit-0 diagnosis = %+v", d)
	}
	// Generic step diagnosis also recognizes service verdict markers.
	if d := diagnose(StepSpec{}, 1, "", "service_crashed: OOMKilled=false ExitCode=1", "6g", "trusted", nil); d.Kind != "service_crashed" || !d.Retryable {
		t.Fatalf("diagnose service_crashed = %+v", d)
	}
	if d := diagnose(StepSpec{}, 137, "", "service_oom: OOMKilled=true ExitCode=137", "6g", "trusted", nil); d.Kind != "service_oom" || !d.Retryable {
		t.Fatalf("diagnose service_oom = %+v", d)
	}
}

func TestDiagnoseLocalRefusalIsNotTransientNetwork(t *testing.T) {
	d := diagnose(StepSpec{}, 1,
		"Error: page.goto: net::ERR_CONNECTION_REFUSED at http://127.0.0.1:5173/\n", "",
		"1g", "trusted", nil)
	if d.Kind == "network" {
		t.Fatalf("loopback ECONNREFUSED must not be external network: %+v", d)
	}
	if d.Kind != "local_connection_refused" || d.Retryable {
		t.Fatalf("loopback refusal diagnosis = %+v", d)
	}
}

func TestDiagnoseKotlinCompileDoesNotRecommendRetry(t *testing.T) {
	tail := "Could not GET 'https://repo.maven.apache.org/maven2/x/y.pom'. Received status code 502 from server: Bad Gateway\n" +
		"e: file:///workspace/engine-core/src/test/java/dev/example/SolarCalculatorTest.kt:8:12 Unresolved reference 'Assert'\n" +
		"org.gradle.api.tasks.compile.CompilationErrorException: Compilation error. See log for more details\n"
	d := diagnose(StepSpec{}, 1, tail, "", "6g", "trusted", func() bool { return true })
	if d.Kind != "compile_error" {
		t.Fatalf("kind = %q, want compile_error", d.Kind)
	}
	if strings.Contains(strings.ToLower(d.Suggestion), "retry usually") || strings.Contains(strings.ToLower(d.AgentPrompt), "retry usually") {
		t.Fatalf("compile_error must not prescribe a transient retry: %+v", d)
	}
}

func TestDiagnoseDaemonGone(t *testing.T) {
	tail := "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?\n"
	dead := func() bool { return false }
	live := func() bool { return true }

	if d := diagnose(StepSpec{}, 1, tail, "", "6g", "trusted", dead); d.Kind != "daemon_gone" {
		t.Fatalf("dead daemon = %q, want daemon_gone", d.Kind)
	}
	// The same stderr text from a job's own docker client is user error:
	// the host daemon still answers the probe, so it must not claim infra.
	if d := diagnose(StepSpec{}, 1, tail, "", "6g", "trusted", live); d.Kind == "daemon_gone" {
		t.Fatalf("live daemon must not classify daemon_gone, got %q", d.Kind)
	}
	// A live probe also keeps docker-daemon text from stealing real classes.
	if d := diagnose(StepSpec{}, 137, tail, "", "6g", "trusted", live); d.Kind != "oom" {
		t.Fatalf("137 with live daemon = %q, want oom", d.Kind)
	}
}

func TestDiagnoseOOMSurfacesCeiling(t *testing.T) {
	d := diagnose(StepSpec{}, 137, "", "", "6g", "trusted", func() bool { return true })
	if !strings.Contains(d.Summary, "6g") || !strings.Contains(d.Suggestion, "6g") {
		t.Fatalf("oom diagnosis must name the memory ceiling: %+v", d)
	}
}

func TestMissingBinaryName(t *testing.T) {
	if got := missingBinary("bash: line 1: /usr/bin/jq: command not found"); got != "jq" {
		t.Fatalf("got %q", got)
	}
	if got := missingBinary("some other failure"); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}
	cmds := installCommands("jq")
	if len(cmds) != 1 || !strings.Contains(cmds[0], "apt-get") || !strings.Contains(cmds[0], "apk") {
		t.Fatalf("unexpected fix plan: %v", cmds)
	}
}

func TestDiagnoseDockerUnavailableInUntrustedJob(t *testing.T) {
	for _, tc := range []struct {
		name string
		tail string
	}{
		{"missing socket", "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?\n"},
		{"missing cli", "bash: line 2: docker: command not found\n"},
		{"kern step script", "/kern/scripts/step-2-2.body.sh: line 1: docker: command not found\n"},
	} {
		d := diagnose(StepSpec{}, 1, tc.tail, "", "6g", "fork", func() bool { return true })
		if d.Kind != "docker_unavailable" {
			t.Fatalf("%s: kind=%q want docker_unavailable", tc.name, d.Kind)
		}
		if !strings.Contains(d.Suggestion, "trusted refs") || strings.Contains(d.Suggestion, "install it in a prior step") {
			t.Fatalf("%s: misleading suggestion: %q", tc.name, d.Suggestion)
		}
	}
}

func TestDiagnoseForkEgressBlocked(t *testing.T) {
	for _, tc := range []struct {
		name, tail, host string
	}{
		// Shapes of the herald PR #120 failures (mirror address replaced).
		{"pnpm", " ERR_PNPM_FETCH_403  GET http://192.0.2.10/npm/pnpm: Forbidden - 403\n", "192.0.2.10"},
		{"go", "go: github.com/jackc/pgx/v5@v5.7.1: reading http://192.0.2.10/gomod/github.com/jackc/pgx/v5/@v/v5.7.1.mod: 403 Forbidden\n", "192.0.2.10"},
		{"curl connect", "curl: (56) CONNECT tunnel failed, response 403\n", "a non-allowlisted host"},
		{"npm connect", "npm error request to https://registry.example.com/x failed, reason: tunneling socket could not be established, statusCode=403\n", "registry.example.com"},
		{"proxy body", "kern egress: destination not in allowlist\n", "a non-allowlisted host"},
	} {
		d := diagnose(StepSpec{}, 1, tc.tail, "", "6g", "fork", func() bool { return true })
		if d.Kind != "egress_blocked" || !strings.Contains(d.Summary, tc.host) {
			t.Fatalf("%s: got %q / %q", tc.name, d.Kind, d.Summary)
		}
	}
	// Trusted jobs have no proxy: a 403 there is the script's own problem.
	if d := diagnose(StepSpec{}, 1, " ERR_PNPM_FETCH_403  GET http://192.0.2.10/npm/pnpm: Forbidden - 403\n", "", "6g", "trusted", nil); d.Kind == "egress_blocked" {
		t.Fatal("trusted job must not be diagnosed as egress_blocked")
	}
}
