package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.uber.org/zap"
)

// Standard GitHub-compatible login vars and the explicit capability contract
// must both be present in the job container environment.
func stubHostSystemd(t *testing.T, enabled bool) {
	t.Helper()
	old := hostSystemdProbe
	hostSystemdProbe = func() bool { return enabled }
	t.Cleanup(func() { hostSystemdProbe = old })
}

func TestJobEnvStandardVarsAndCapabilities(t *testing.T) {
	stubHostSystemd(t, false)
	newExec := func(level string) *executor {
		t.Helper()
		cfg := Config{WorkRoot: t.TempDir(), Name: "cap-runner"}
		claim := &Claim{}
		claim.Job.Image = "ubuntu:24.04"
		claim.Job.ID = "cap-" + level
		claim.Run.TrustLevel = level
		e, err := newJobExecutor(cfg, &client{}, claim, nil, nil, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		e.shell = "/bin/bash"
		e.imagePath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
		return e
	}

	sandboxed := newExec("pull_request").jobEnv()
	for k, want := range map[string]string{
		"USER":                "runner",
		"LOGNAME":             "runner",
		"HOME":                containerActionHome,
		"SHELL":               "/bin/bash",
		"RUNNER_ENVIRONMENT":  "self-hosted",
		"KERN_TRUST_LEVEL":    "pull_request",
		"KERN_JOB_PRIVILEGED": "false",
	} {
		if got := sandboxed[k]; got != want {
			t.Errorf("sandboxed %s = %q, want %q", k, got, want)
		}
	}
	caps := sandboxed["KERN_JOB_CAPABILITIES"]
	for _, want := range []string{"sandboxed", "uid-1000", "no-new-privileges", "read-only-rootfs", "container"} {
		if !strings.Contains(caps, want) {
			t.Errorf("sandboxed capabilities %q missing %q", caps, want)
		}
	}
	if strings.Contains(caps, "docker-socket") || strings.Contains(caps, "privileged") {
		t.Errorf("sandboxed capabilities leaked privilege: %q", caps)
	}

	privileged := newExec("trusted").jobEnv()
	if privileged["USER"] != "root" || privileged["LOGNAME"] != "root" {
		t.Errorf("privileged user/logname = %q/%q, want root/root", privileged["USER"], privileged["LOGNAME"])
	}
	if privileged["KERN_JOB_PRIVILEGED"] != "true" || !strings.Contains(privileged["KERN_JOB_CAPABILITIES"], "privileged") {
		t.Errorf("privileged capability contract wrong: %q / %q",
			privileged["KERN_JOB_PRIVILEGED"], privileged["KERN_JOB_CAPABILITIES"])
	}
	for _, want := range []string{"root", "sudo", "container", "docker-socket", "writable-rootfs"} {
		if !strings.Contains(privileged["KERN_JOB_CAPABILITIES"], want) {
			t.Errorf("privileged capabilities %q missing %q", privileged["KERN_JOB_CAPABILITIES"], want)
		}
	}
	if strings.Contains(privileged["PATH"], containerSandboxBin) {
		t.Errorf("privileged PATH must not include sandbox shim dir: %q", privileged["PATH"])
	}
	if !strings.Contains(sandboxed["PATH"], containerSandboxBin) {
		t.Errorf("sandboxed PATH missing sandbox shim dir: %q", sandboxed["PATH"])
	}

	fork := newExec("fork").jobEnv()
	if !strings.Contains(fork["KERN_JOB_CAPABILITIES"], "egress-restricted") {
		t.Errorf("fork capabilities must advertise egress-restricted: %q", fork["KERN_JOB_CAPABILITIES"])
	}

	// Host steps inherit USER/LOGNAME from the runner process (with a
	// user.Current fallback for bare systemd units), never container values.
	host := newExec("trusted")
	host.host = true
	henv := host.jobEnv()
	if henv["USER"] == "" || henv["USER"] == "runner" {
		t.Errorf("host jobEnv USER = %q, want inherited/fallback host user", henv["USER"])
	}
	if henv["LOGNAME"] == "" || henv["LOGNAME"] == "runner" {
		t.Errorf("host jobEnv LOGNAME = %q, want inherited/fallback host user", henv["LOGNAME"])
	}
	if _, ok := henv["PATH"]; ok {
		t.Errorf("host jobEnv must not override PATH: %q", henv["PATH"])
	}
	if !strings.Contains(henv["KERN_JOB_CAPABILITIES"], "host-executor") {
		t.Errorf("host capabilities missing host-executor: %q", henv["KERN_JOB_CAPABILITIES"])
	}
	if strings.Contains(henv["KERN_JOB_CAPABILITIES"], ",root") ||
		strings.Contains(henv["KERN_JOB_CAPABILITIES"], "docker-socket") {
		t.Errorf("host capabilities falsely claimed container root/socket: %q", henv["KERN_JOB_CAPABILITIES"])
	}
	if henv["KERN_JOB_SYSTEMD"] != "false" || strings.Contains(henv["KERN_JOB_CAPABILITIES"], "systemd") {
		t.Errorf("non-systemd host claimed systemd: %q / %q", henv["KERN_JOB_SYSTEMD"], henv["KERN_JOB_CAPABILITIES"])
	}
}

func TestSystemdCapabilityPreflightAndLabels(t *testing.T) {
	stubHostSystemd(t, true)
	steps := []StepSpec{{Number: 1, Run: "sudo apt-get update\nsudo systemd-run --user --scope --quiet true\n"}}
	claim := &Claim{Run: ClaimRun{TrustLevel: "trusted"}}
	claim.Job.Image = "ubuntu:24.04"
	claim.Job.ID = "systemd-host"
	claim.Steps = steps
	e, err := newJobExecutor(Config{WorkRoot: t.TempDir(), Executor: "host"}, &client{}, claim, nil, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	e.host = true
	if !e.hasSystemd() || e.systemdPreflight() != nil {
		t.Fatalf("systemd host executor must pass preflight: has=%v preflight=%+v", e.hasSystemd(), e.systemdPreflight())
	}
	env := e.jobEnv()
	if env["KERN_JOB_SYSTEMD"] != "true" || !strings.Contains(env["KERN_JOB_CAPABILITIES"], "systemd") {
		t.Fatalf("systemd host capability contract wrong: %q / %q", env["KERN_JOB_SYSTEMD"], env["KERN_JOB_CAPABILITIES"])
	}

	// A Docker job container never has systemd pid 1, even on a systemd host.
	dockerClaim := &Claim{Run: ClaimRun{TrustLevel: "trusted"}}
	dockerClaim.Job.Image = "ubuntu:24.04"
	dockerClaim.Job.ID = "systemd-docker"
	dockerClaim.Steps = steps
	de, err := newJobExecutor(Config{WorkRoot: t.TempDir()}, &client{}, dockerClaim, nil, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if de.hasSystemd() {
		t.Fatal("docker job container must not claim systemd capability")
	}
	d := de.systemdPreflight()
	if d == nil || d.Kind != "systemd_unavailable" {
		t.Fatalf("docker systemd preflight = %+v, want systemd_unavailable", d)
	}
	if !strings.Contains(d.Suggestion, "kern-systemd") || !strings.Contains(d.Suggestion, "KERN_RUNNER_LABELS_ONLY") {
		t.Fatalf("systemd suggestion not actionable: %q", d.Suggestion)
	}

	stubHostSystemd(t, false)
	if got := e.systemdPreflight(); got == nil || got.Kind != "systemd_unavailable" {
		t.Fatalf("non-systemd host preflight = %+v, want systemd_unavailable", got)
	}

	// Label profile: a labels-only host runner exposes kern-systemd but none
	// of the generic OS/ubuntu/docker labels that would steal normal jobs.
	host := &Agent{cfg: Config{Executor: "host", LabelsOnly: true, Labels: []string{"kern-systemd"}, Name: "systemd-903"}}
	stubHostSystemd(t, true)
	ls := host.labelsFor("linux", "amd64")
	for _, want := range []string{"self-hosted", "kern", "kern-systemd", "systemd-903"} {
		if !hasLabel(ls, want) {
			t.Errorf("labels-only systemd runner %v missing %q", ls, want)
		}
	}
	for _, bad := range []string{"ubuntu-latest", "linux-x64", "x64", "docker", "kern-docker"} {
		if hasLabel(ls, bad) {
			t.Errorf("labels-only systemd runner %v leaked generic label %q", ls, bad)
		}
	}
	darwinHost := &Agent{cfg: Config{Executor: "host"}}
	if hasLabel(darwinHost.labelsFor("darwin", "amd64"), "kern-systemd") {
		t.Error("non-linux host must not advertise kern-systemd")
	}
	if got := jobRequiresSystemd([]StepSpec{{Run: "# systemd-run --user\n echo ok"}}); got {
		t.Error("commented systemd command must not trigger preflight")
	}
	if !jobRequiresSystemd([]StepSpec{{Run: "sudo loginctl enable-linger \"$USER\""}}) {
		t.Error("loginctl enable-linger must trigger systemd preflight")
	}
}

func TestPrivilegePreflight(t *testing.T) {
	mk := func(level string, runsOn []string, env map[string]string) *executor {
		claim := &Claim{}
		claim.Run.TrustLevel = level
		claim.Job.RunsOn = runsOn
		claim.Job.Env = env
		return &executor{claim: claim}
	}
	cases := []struct {
		name     string
		e        *executor
		wantKind bool
		contains string
	}{
		{"pull_request label", mk("pull_request", []string{"self-hosted", privilegedCapabilityLabel}, nil), true, "pr_trust=trusted"},
		{"pull_request env", mk("pull_request", []string{"self-hosted"}, map[string]string{"KERN_JOB_PRIVILEGED": "1"}), true, "pr_trust=trusted"},
		{"fork label", mk("fork", []string{privilegedCapabilityLabel}, nil), true, "never be promoted"},
		{"deployment label", mk("deployment", []string{privilegedCapabilityLabel}, nil), true, "deployment runs stay sandboxed"},
		{"trusted label", mk("trusted", []string{privilegedCapabilityLabel}, nil), false, ""},
		{"protected env", mk("protected", nil, map[string]string{"KERN_JOB_PRIVILEGED": "true"}), false, ""},
		{"pull_request without request", mk("pull_request", []string{"self-hosted"}, nil), false, ""},
		{"fork without request", mk("fork", []string{"self-hosted"}, map[string]string{"KERN_JOB_PRIVILEGED": "false"}), false, ""},
	}
	for _, tc := range cases {
		got := tc.e.privilegePreflight()
		if (got != nil) != tc.wantKind {
			t.Fatalf("%s: preflight = %+v, want failure=%v", tc.name, got, tc.wantKind)
		}
		if got == nil {
			continue
		}
		if got.Kind != "privilege_required" || got.Summary == "" || got.Suggestion == "" || got.AgentPrompt == "" {
			t.Fatalf("%s: incomplete diagnosis %+v", tc.name, got)
		}
		if !strings.Contains(got.Suggestion, tc.contains) {
			t.Fatalf("%s: suggestion %q missing %q", tc.name, got.Suggestion, tc.contains)
		}
	}
}

func TestWriteSandboxShimsActionableSudo(t *testing.T) {
	root := t.TempDir()
	e := &executor{}
	if err := e.writeSandboxShims(root); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(root, "sandbox-bin", "sudo")
	st, err := os.Stat(shim)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm()&0o111 == 0 {
		t.Fatalf("sudo shim not executable: %v", st.Mode())
	}
	data, err := os.ReadFile(shim)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		"sudo is unavailable in this sandboxed job",
		"no-new-privileges",
		"pr_trust=trusted",
		"fork PR runs can never be promoted",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("shim missing %q:\n%s", want, text)
		}
	}
	if _, err := exec.LookPath("sh"); err != nil {
		return
	}
	cmd := exec.Command("sh", shim)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("shim exited 0, want non-zero; output=%s", out)
	}
	if !strings.Contains(string(out), "KERN: sudo is unavailable") {
		t.Fatalf("shim output = %q", out)
	}
}

func TestDiagnosePrivilegeRequired(t *testing.T) {
	cases := []string{
		`sudo: The "no new privileges" flag is set, which prevents sudo from running as root.`,
		"KERN: sudo is unavailable in this sandboxed job (uid 1000, --cap-drop ALL, no-new-privileges, read-only rootfs).",
	}
	for _, tail := range cases {
		d := diagnose(StepSpec{}, 1, tail, "", "1g", "pull_request", nil)
		if d.Kind != "privilege_required" {
			t.Fatalf("kind = %q, want privilege_required for %q", d.Kind, tail)
		}
		if !strings.Contains(d.Suggestion, "pr_trust=trusted") || !strings.Contains(d.Suggestion, "trusted") {
			t.Fatalf("suggestion not actionable: %q", d.Suggestion)
		}
		if d.Retryable || d.Fixable {
			t.Fatalf("privilege_required must not be auto-retried/fixed: %+v", d)
		}
	}
}

func TestDiagnoseSystemdUnavailable(t *testing.T) {
	for _, tail := range []string{
		"System has not been booted with systemd as init system (PID 1). Can't operate.",
		"Failed to connect to user scope bus via local transport: No such file or directory",
	} {
		d := diagnose(StepSpec{}, 1, tail, "", "1g", "trusted", nil)
		if d.Kind != "systemd_unavailable" {
			t.Fatalf("kind = %q, want systemd_unavailable for %q", d.Kind, tail)
		}
		if !strings.Contains(d.Suggestion, "kern-systemd") || !strings.Contains(d.Suggestion, "KERN_RUNNER_LABELS_ONLY") {
			t.Fatalf("suggestion not actionable: %q", d.Suggestion)
		}
		if d.Retryable || d.Fixable {
			t.Fatalf("systemd_unavailable must not auto-retry/fix: %+v", d)
		}
	}
}

func TestReservedCapabilityKeysCannotBeOverriddenByWorkflowEnv(t *testing.T) {
	b := newEnvBuilder(&Claim{}, nil)
	b.jobEnv = map[string]string{"KERN_JOB_PRIVILEGED": "1", "KERN_TRUST_LEVEL": "trusted", "NORMAL": "ok"}
	step := StepSpec{Env: map[string]string{
		"KERN_JOB_CAPABILITIES": "privileged",
		"KERN_JOB_SYSTEMD":      "true",
		"RUNNER_ENVIRONMENT":    "github-hosted",
		"STEP_KEY":              "keep",
	}}
	content, extra := b.render(step)
	for _, bad := range []string{"KERN_JOB_PRIVILEGED=1", "KERN_TRUST_LEVEL=trusted",
		"KERN_JOB_CAPABILITIES=privileged", "KERN_JOB_SYSTEMD=true", "RUNNER_ENVIRONMENT=github-hosted"} {
		if strings.Contains(content, bad) {
			t.Errorf("reserved capability key leaked into step env file: %q\n%s", bad, content)
		}
	}
	for _, key := range []string{"KERN_JOB_PRIVILEGED", "KERN_TRUST_LEVEL", "KERN_JOB_CAPABILITIES", "KERN_JOB_SYSTEMD", "RUNNER_ENVIRONMENT"} {
		if _, ok := extra[key]; ok {
			t.Errorf("reserved capability key rode extra -e args: %s", key)
		}
	}
	if !strings.Contains(content, "NORMAL=ok") || !strings.Contains(content, "STEP_KEY=keep") {
		t.Fatalf("normal env values dropped:\n%s", content)
	}
}

func TestLabelsSecurityCapabilities(t *testing.T) {
	stubHostSystemd(t, false)
	docker := &Agent{cfg: Config{Executor: "docker"}}
	ls := docker.labelsFor("linux", "amd64")
	for _, want := range []string{privilegedCapabilityLabel, sandboxedCapabilityLabel} {
		if !hasLabel(ls, want) {
			t.Errorf("docker labels %v missing %q", ls, want)
		}
	}
	host := &Agent{cfg: Config{Executor: "host"}}
	hs := host.labelsFor("linux", "amd64")
	for _, bad := range []string{privilegedCapabilityLabel, sandboxedCapabilityLabel} {
		if hasLabel(hs, bad) {
			t.Errorf("host labels %v must not advertise %q", hs, bad)
		}
	}
}
