package runner

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.uber.org/zap"
)

func TestJobCAMount(t *testing.T) {
	got := jobCAMount()
	if _, err := os.Stat(hostCABundle); err != nil {
		if got != nil {
			t.Fatal(got)
		}
		return
	}
	if len(got) != 2 || got[1] != hostCABundle+":"+containerCABundle+":ro" {
		t.Fatal(got)
	}
	if env := caEnv(); len(env) == 0 || !strings.Contains(strings.Join(env, " "), containerCABundle) {
		t.Fatal(env)
	}
}

func TestImageValidation(t *testing.T) {
	for _, img := range []string{"ubuntu:24.04", "ghcr.io/dvorinka/kern-runner", "alpine", "node:22-bookworm@sha256:abc-_.0"} {
		if !imageRe.MatchString(img) {
			t.Errorf("valid image rejected: %q", img)
		}
	}
	for _, img := range []string{"ubuntu;rm -rf /", "img $(id)", "a b", "${VAR}", "img`id`"} {
		if imageRe.MatchString(img) {
			t.Errorf("unsafe image accepted: %q", img)
		}
	}
}

func TestParseKeyValue(t *testing.T) {
	got, err := parseKeyValue("# comment\nKEY=value\nEMPTY=\nspaced=1\n\n")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"KEY": "value", "EMPTY": "", "spaced": "1"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("key %q: want %q got %q", k, v, got[k])
		}
	}
	if len(got) != len(want) {
		t.Errorf("unexpected keys: %v", got)
	}
}

// @actions/core ≥1.11 emits every file command as `KEY<<ghadelimiter_<uuid>`
// heredoc blocks; both shapes must parse or node-action env/outputs vanish.
func TestParseKeyValueHeredoc(t *testing.T) {
	in := "ANDROID_HOME<<ghadelimiter_aaa\n/github/home/.android/sdk\nghadelimiter_aaa\n" +
		"MULTI<<ghadelimiter_bbb\nline1\nline2=x\nghadelimiter_bbb\n" +
		"PLAIN=still\n"
	got, err := parseKeyValue(in)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"ANDROID_HOME": "/github/home/.android/sdk",
		"MULTI":        "line1\nline2=x",
		"PLAIN":        "still",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("key %q: want %q got %q", k, v, got[k])
		}
	}
	if len(got) != len(want) {
		t.Errorf("unexpected keys: %v", got)
	}
}

func TestParsePathLines(t *testing.T) {
	in := "/kern/node/v20.18.1/bin\n" +
		"PATH<<ghadelimiter_x\n/kern/cache/_toolcache/go/1.26.10/x64/bin\nghadelimiter_x\n" +
		"/usr/local/custom/bin\n"
	got := parsePathLines(in)
	want := []string{
		"/kern/node/v20.18.1/bin",
		"/kern/cache/_toolcache/go/1.26.10/x64/bin",
		"/usr/local/custom/bin",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestPathLinesTrailingNewline(t *testing.T) {
	b := newEnvBuilder(&Claim{}, nil)
	if got := b.pathLines(); got != "" {
		t.Fatalf("empty: %q", got)
	}
	b.persistPaths([]string{"/kern/node/v20.18.1/bin"})
	got := b.pathLines()
	if got != "/kern/node/v20.18.1/bin\n" {
		t.Fatalf("%q", got)
	}
	// File commands append onto this file (bare lines or PATH<<delim blocks);
	// a missing trailing newline would glue the next entry onto this path.
	appended := got + "/kern/cache/_toolcache/go/1.26.10/x64/bin\n"
	lines := strings.Split(strings.TrimRight(appended, "\n"), "\n")
	if len(lines) != 2 || lines[0] != "/kern/node/v20.18.1/bin" || lines[1] != "/kern/cache/_toolcache/go/1.26.10/x64/bin" {
		t.Fatal(lines)
	}
}

func TestEnvBuilderRender(t *testing.T) {
	claim := &Claim{}
	claim.Job.Env = map[string]string{"V_JOB": "1"}
	e := newEnvBuilder(claim, map[string]string{"SECRET_TOKEN": "hunter2", "BAD KEY": "x"})
	e.persistKV("PERSISTED", "yes")
	e.persistPaths([]string{"/first", " ", "/second"})
	step := StepSpec{Env: map[string]string{"V_STEP": "2", "MULTI": "a\nb"}}
	content, extra := e.render(step)

	for _, want := range []string{"V_JOB=1", "PERSISTED=yes", "SECRET_TOKEN=hunter2", "V_STEP=2"} {
		if !strings.Contains(content, want) {
			t.Errorf("env file missing %q\n%s", want, content)
		}
	}
	if strings.Contains(content, "BAD KEY=") {
		t.Errorf("env key with space produced invalid line:\n%s", content)
	}
	if strings.Contains(content, "MULTI=") || extra["MULTI"] != "a\nb" {
		t.Errorf("multi-line values must ride -e args, not the env file: %q %v", content, extra)
	}
}

func TestEnvBuilderRenderWhitespaceAndPrecedence(t *testing.T) {
	// Single-line values with spaces (minified or inline JSON) are valid
	// env-file content — docker keeps everything after the first `=`.
	claim := &Claim{}
	claim.Job.Env = map[string]string{"JOB_MULTI": "j1\nj2", "SHARED": "job-env"}
	e := newEnvBuilder(claim, map[string]string{
		"SA_JSON": `{"type": "service_account", "project_id": "x"}`,
		"SHARED":  "sec1\nsec2",
	})
	step := StepSpec{Env: map[string]string{"SHARED": "step-wins", "PEM": "-----BEGIN KEY-----\nabc\n-----END KEY-----\n"}}
	content, extra := e.render(step)

	if !strings.Contains(content, `SA_JSON={"type": "service_account", "project_id": "x"}`) {
		t.Errorf("single-line spaced value must stay in the env file:\n%s", content)
	}
	if strings.Contains(content, "PEM=") || extra["PEM"] != "-----BEGIN KEY-----\nabc\n-----END KEY-----" {
		t.Errorf("PEM key must ride -e with newlines preserved: %q %v", content, extra["PEM"])
	}
	// SHARED resolves multi-line in secrets but single-line in step.Env:
	// the later layer wins, so the stale extra entry must be dropped.
	if !strings.Contains(content, "SHARED=step-wins") {
		t.Errorf("env file missing step-level SHARED:\n%s", content)
	}
	if _, ok := extra["SHARED"]; ok {
		t.Errorf("stale extra would override the newer file value: %v", extra)
	}
}

func TestSecondaryCheckoutFailsLoudlyWithoutGitWorkspace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{}"))
	}))
	defer srv.Close()
	cfg := Config{WorkRoot: t.TempDir(), Executor: "host"}
	claim := &Claim{}
	claim.Job.ID = "missing-git"
	claim.Job.Image = "ubuntu:24.04"
	claim.Run.TrustLevel = "trusted"
	e, err := newJobExecutor(cfg, newClient(srv.URL, "tok"), claim, nil, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	concl, code := e.secondaryCheckout(context.Background(), StepSpec{Number: 1, Uses: "actions/checkout@v4"})
	if concl != "failure" || code == 0 {
		t.Fatalf("secondaryCheckout = %q/%d, want failure when workspace has no .git", concl, code)
	}
}

func TestCloneArgs(t *testing.T) {
	pub := cloneArgs(ClaimRun{RepoURL: "https://github.com/o/r.git"}, "/ws")
	if got := strings.Join(pub, " "); got != "clone --quiet --depth 1 -- https://github.com/o/r.git /ws" {
		t.Errorf("public: %q", got)
	}
	priv := cloneArgs(ClaimRun{RepoURL: "https://github.com/o/r.git", SHA: strings.Repeat("a", 40), CloneToken: "tok"}, "/ws")
	want := "http.extraHeader=Authorization: Basic " +
		base64.StdEncoding.EncodeToString([]byte("x-access-token:tok"))
	if priv[1] != want {
		t.Errorf("missing auth header: %v", priv)
	}
	for _, a := range priv {
		if a == "--depth" {
			t.Errorf("sha checkout must keep full history: %v", priv)
		}
	}
}

func TestPrivilegedExecUID(t *testing.T) {
	e := &executor{claim: &Claim{}}
	e.claim.Run.TrustLevel = "fork"
	if e.execUID() != jobUID {
		t.Error("untrusted runs must stay uid 1000")
	}
	e.claim.Run.TrustLevel = "trusted"
	if e.execUID() != 0 {
		t.Error("trusted runs must run as root")
	}
}

func TestSanitizeID(t *testing.T) {
	if got := sanitizeID("abc/def-123"); got != "abc-def-123" {
		t.Errorf("sanitizeID: got %q", got)
	}
}

func TestJobStatusSoFarAndContext(t *testing.T) {
	cfg := Config{WorkRoot: t.TempDir()}
	claim := &Claim{}
	claim.Job.Image = "ubuntu:24.04"
	claim.Job.ID = "test-job-1"
	e, err := newJobExecutor(cfg, &client{}, claim, nil, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if e.jobStatusSoFar() != "" {
		t.Errorf("fresh executor status = %q", e.jobStatusSoFar())
	}
	e.stepResults["s1"] = &stepOutcome{Conclusion: "success", Outcome: "success"}
	if got := e.jobStatusSoFar(); got != "" {
		t.Errorf("after success status = %q", got)
	}
	e.stepResults["s2"] = &stepOutcome{Conclusion: "failure", Outcome: "failure"}
	if got := e.jobStatusSoFar(); got != "failure" {
		t.Errorf("after failure status = %q", got)
	}
	ctx := e.runnerContext()
	if _, ok := ctx["github"]; !ok {
		t.Errorf("context missing github")
	}
	if _, ok := ctx["steps"]; !ok {
		t.Errorf("context missing steps")
	}
}

func TestOrphanedContainers(t *testing.T) {
	pre := map[string]bool{"aaa111": true, "bbb222": true}
	ps := "aaa111|kern-job-old-1\n" +
		"ccc333|cal\n" +
		"ddd444|workspace-postgres-1\n" +
		"eee555|buildx_buildkit_builder-abc0\n" +
		"fff666|kern-svc-123-postgres\n" +
		"ggg777|\n" + // anonymous spawn
		"hhh888|\n"
	got := orphanedContainers(pre, ps)
	want := map[string]bool{"ccc333": true, "ddd444": true, "ggg777": true, "hhh888": true}
	if len(got) != len(want) {
		t.Fatalf("orphanedContainers = %v, want %v", got, want)
	}
	for _, id := range got {
		if !want[id] {
			t.Errorf("unexpected id %s in %v", id, got)
		}
	}
}

func TestJobEnvComposeProjectNameIsJobScoped(t *testing.T) {
	e := &executor{cfg: Config{Name: "test"}, claim: &Claim{}, c: newClient("http://127.0.0.1:1", "tok"), log: zap.NewNop()}
	e.claim.Job.ID = "job-uuid-123"
	e.jobID = e.claim.Job.ID
	if got := e.jobEnv()["COMPOSE_PROJECT_NAME"]; got != "job-uuid-123" {
		t.Fatalf("COMPOSE_PROJECT_NAME = %q, want job UUID", got)
	}
}

func TestReapComposeResources(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake docker script requires a POSIX shell")
	}
	bin := t.TempDir()
	logPath := filepath.Join(bin, "calls.log")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$DOCKER_CALLS"
if [ "$1 $2" = "volume ls" ]; then printf 'vol1 vol2\n'; fi
if [ "$1 $2" = "network ls" ]; then printf 'net1\n'; fi
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKER_CALLS", logPath)
	e := &executor{cfg: Config{Name: "test"}, claim: &Claim{}, log: zap.NewNop()}
	e.claim.Job.ID = "job-123"
	e.reapComposeResources(context.Background())
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	calls := string(raw)
	for _, want := range []string{
		"volume ls -q --filter label=com.docker.compose.project=job-123",
		"volume rm vol1",
		"volume rm vol2",
		"network ls -q --filter label=com.docker.compose.project=job-123",
		"network rm net1",
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing docker call %q in:\n%s", want, calls)
		}
	}
}

func TestPersistGitPushAuth(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not in PATH")
	}
	ws := t.TempDir()
	if out, err := exec.Command("git", "-C", ws, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	e := &executor{claim: &Claim{Run: ClaimRun{
		RepoURL:     "https://github.com/o/r.git",
		GitHubToken: "ghs_testtoken",
	}}}
	e.persistGitPushAuth(context.Background(), ws)
	want := "AUTHORIZATION: basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:ghs_testtoken"))
	out, err := exec.Command("git", "-C", ws, "config", "--get", "http.https://github.com/.extraheader").Output()
	if err != nil {
		t.Fatalf("read extraheader: %v", err)
	}
	if strings.TrimSpace(string(out)) != want {
		t.Fatalf("extraheader = %q, want %q", strings.TrimSpace(string(out)), want)
	}

	// No token → nothing persisted.
	ws2 := t.TempDir()
	if out, err := exec.Command("git", "-C", ws2, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	e2 := &executor{claim: &Claim{Run: ClaimRun{RepoURL: "https://github.com/o/r.git"}}}
	e2.persistGitPushAuth(context.Background(), ws2)
	if _, err := exec.Command("git", "-C", ws2, "config", "--get", "http.https://github.com/.extraheader").Output(); err == nil {
		t.Fatal("extraheader persisted without a token")
	}
}

func TestRunnerContextSecretsVarsAndEnvResolution(t *testing.T) {
	cfg := Config{WorkRoot: t.TempDir()}
	claim := &Claim{}
	claim.Job.Image = "ubuntu:24.04"
	claim.Job.ID = "test-job-1"
	claim.Job.Env = map[string]string{
		"KEYSTORE_BASE64": "${{ secrets.ANDROID_KEYSTORE_BASE64 }}",
		"GREETING":        "hello ${{ matrix.name }}",
		"PLAIN":           "static",
	}
	claim.Job.Matrix = map[string]any{"name": "world"}
	secretsMap := map[string]string{"ANDROID_KEYSTORE_BASE64": "c2VjcmV0MTIz"}
	e, err := newJobExecutor(cfg, &client{}, claim, secretsMap, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	ctx := e.runnerContext()

	sec, ok := ctx["secrets"].(map[string]any)
	if !ok {
		t.Fatalf("secrets context missing or wrong type: %T", ctx["secrets"])
	}
	if sec["ANDROID_KEYSTORE_BASE64"] != "c2VjcmV0MTIz" {
		t.Errorf("secrets context: %v", sec)
	}
	if vars, ok := ctx["vars"].(map[string]any); !ok || len(vars) != 0 {
		t.Errorf("vars context should be an empty map, got %v", ctx["vars"])
	}
	env, ok := ctx["env"].(map[string]any)
	if !ok {
		t.Fatalf("env context missing: %T", ctx["env"])
	}
	if env["KEYSTORE_BASE64"] != "c2VjcmV0MTIz" {
		t.Errorf("env.KEYSTORE_BASE64 = %v, want resolved secret", env["KEYSTORE_BASE64"])
	}
	if env["GREETING"] != "hello world" {
		t.Errorf("env.GREETING = %v, want matrix interpolation", env["GREETING"])
	}
	if env["PLAIN"] != "static" {
		t.Errorf("env.PLAIN = %v", env["PLAIN"])
	}
}

// $GITHUB_ENV writes persist into the env expression context for later
// steps, matching GitHub — the Nothing_Modes keystore decode incident was a
// persisted value resolving empty in the next step's env:.
func TestRunnerContextPersistedEnv(t *testing.T) {
	cfg := Config{WorkRoot: t.TempDir()}
	claim := &Claim{}
	claim.Job.Image = "ubuntu:24.04"
	claim.Job.ID = "test-job-env"
	claim.Job.Env = map[string]string{"MODE": "job"}
	e, err := newJobExecutor(cfg, &client{}, claim, nil, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	e.enc.persistKV("NOTHING_MODES_KEYSTORE", "/kern/home/keystore.jks")
	e.enc.persistKV("MODE", "persisted") // later writes win, like GitHub
	ctx := e.runnerContext()
	env := ctx["env"].(map[string]any)
	if env["NOTHING_MODES_KEYSTORE"] != "/kern/home/keystore.jks" {
		t.Errorf("persisted env missing: %v", env)
	}
	if env["MODE"] != "persisted" {
		t.Errorf("persisted value should override job env, got %v", env["MODE"])
	}
	// The step's own env: belongs to the env context for that step.
	e.stepEnvCtx = map[string]string{"STEP_ONLY": "yes"}
	env = e.runnerContext()["env"].(map[string]any)
	if env["STEP_ONLY"] != "yes" {
		t.Errorf("step env missing from context: %v", env)
	}
}

// Release run 92c54930 wrote NOTHING_MODES_KEYSTORE to $GITHUB_ENV in the
// Decode step; the next step's `env:` evaluated ${{ env.X }} as empty and
// failed "Cannot convert ” to File". Cover the whole chain: file write →
// harvestEnv → per-step env: interpolation → env-file render.
func TestGithubEnvParityPerStep(t *testing.T) {
	cfg := Config{WorkRoot: t.TempDir()}
	claim := &Claim{}
	claim.Job.Image = "ubuntu:24.04"
	claim.Job.ID = "test-env-parity"
	e, err := newJobExecutor(cfg, &client{}, claim, nil, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	cmdDir := filepath.Join(e.workRoot(), "cmd")
	if err := os.MkdirAll(cmdDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cmdDir, "GITHUB_ENV"),
		[]byte("NOTHING_MODES_KEYSTORE=/kern/home/keystore.jks\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.harvestEnv()

	step := StepSpec{Number: 2, Env: map[string]string{
		"KS":   "${{ env.NOTHING_MODES_KEYSTORE }}",
		"DER":  "${{ env.NOTHING_MODES_KEYSTORE }}.der",
		"LIT":  "plain",
		"MISS": "${{ env.NO_SUCH_VAR }}",
	}}
	step.Env = e.interpolateEnv(step.Env)
	if step.Env["KS"] != "/kern/home/keystore.jks" {
		t.Fatalf("env: interpolation of persisted var = %q", step.Env["KS"])
	}
	if step.Env["DER"] != "/kern/home/keystore.jks.der" {
		t.Fatalf("compound interpolation = %q", step.Env["DER"])
	}
	if step.Env["MISS"] != "" {
		t.Fatalf("missing var should interpolate empty, got %q", step.Env["MISS"])
	}

	content, _ := e.enc.render(step)
	if !strings.Contains(content, "KS=/kern/home/keystore.jks\n") {
		t.Fatalf("env file missing resolved step env:\n%s", content)
	}
	if !strings.Contains(content, "NOTHING_MODES_KEYSTORE=/kern/home/keystore.jks\n") {
		t.Fatalf("env file missing persisted var:\n%s", content)
	}
}

func TestRunnerContextSecretsEmptyWhenWithheld(t *testing.T) {
	cfg := Config{WorkRoot: t.TempDir()}
	claim := &Claim{}
	claim.Job.Image = "ubuntu:24.04"
	claim.Job.ID = "test-job-1"
	claim.Job.Env = map[string]string{"TOKEN": "${{ secrets.GITHUB_TOKEN }}"}
	// nil secretMap models an untrusted run: secrets withheld.
	e, err := newJobExecutor(cfg, &client{}, claim, nil, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	ctx := e.runnerContext()
	env := ctx["env"].(map[string]any)
	if env["TOKEN"] != "" {
		t.Errorf("withheld secret should resolve empty, got %v", env["TOKEN"])
	}
}

func TestWSContainerPerJobForPrivileged(t *testing.T) {
	cfg := Config{WorkRoot: t.TempDir()}
	claim := &Claim{}
	claim.Job.Image = "ubuntu:24.04"
	claim.Job.ID = "job-1"

	e, err := newJobExecutor(cfg, &client{}, claim, nil, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if got := e.wsContainer(); got != containerWorkspace {
		t.Errorf("untrusted wsContainer = %q, want %q", got, containerWorkspace)
	}

	claim.Run.TrustLevel = "trusted"
	e2, err := newJobExecutor(cfg, &client{}, claim, nil, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	want := "/github/workspaces/job-1"
	if got := e2.wsContainer(); got != want {
		t.Errorf("trusted wsContainer = %q, want %q", got, want)
	}
}

func TestRefNameAndType(t *testing.T) {
	cases := []struct{ ref, name, typ string }{
		{"refs/tags/v0.6.3", "v0.6.3", "tag"},
		{"refs/heads/master", "master", "branch"},
		{"refs/pull/242/head", "242/head", "branch"},
		{"v0.6.3", "v0.6.3", "branch"},
	}
	for _, c := range cases {
		if got := refName(c.ref); got != c.name {
			t.Errorf("refName(%q) = %q, want %q", c.ref, got, c.name)
		}
		if got := refType(c.ref); got != c.typ {
			t.Errorf("refType(%q) = %q, want %q", c.ref, got, c.typ)
		}
	}
}

// The job env carries the ready-made sibling mount arg (#459): the same
// source the job container mounts at /kern/cache, so appending
// $KERN_GIT_MOUNT to a sibling `docker run` makes the worktree .git
// resolve there too.
func TestJobEnvGitMount(t *testing.T) {
	e := &executor{
		cfg:   Config{WorkRoot: t.TempDir(), Name: "test"},
		c:     &client{},
		claim: &Claim{Run: ClaimRun{RepoFullName: "o/r"}},
	}
	want := "-v " + e.jobCacheDir() + ":" + containerCacheDir + ":ro"
	if got := e.jobEnv()["KERN_GIT_MOUNT"]; got != want {
		t.Fatalf("KERN_GIT_MOUNT = %q, want %q", got, want)
	}
}

// kern#247: the release pattern echo "version=${GITHUB_REF_NAME#v}" >>
// $GITHUB_OUTPUT wrote an empty output because ref_name was expression-only.
func TestJobEnvGitHubContract(t *testing.T) {
	e := &executor{
		cfg: Config{WorkRoot: t.TempDir(), Name: "test"},
		c:   &client{},
		claim: &Claim{Run: ClaimRun{
			Ref:          "refs/tags/v1.3.0",
			RepoFullName: "o/r",
			RepoURL:      "https://github.com/o/r.git",
			Actor:        "dvorak",
			HeadRef:      "feature/x",
			Source:       map[string]any{"base_ref": "main"},
		}},
	}
	env := e.jobEnv()
	for k, want := range map[string]string{
		"GITHUB_REF_NAME":         "v1.3.0",
		"GITHUB_REF_TYPE":         "tag",
		"GITHUB_HEAD_REF":         "feature/x",
		"GITHUB_BASE_REF":         "main",
		"GITHUB_REPOSITORY_OWNER": "o",
		"GITHUB_RUN_ATTEMPT":      "0",
		"GITHUB_TRIGGERING_ACTOR": "dvorak",
		"GITHUB_GRAPHQL_URL":      "https://api.github.com/graphql",
	} {
		if env[k] != want {
			t.Errorf("jobEnv[%s] = %q, want %q", k, env[k], want)
		}
	}
	// No base_ref in Source → key absent (GitHub only sets it on PR runs).
	e.claim.Run.Source = nil
	if _, ok := e.jobEnv()["GITHUB_BASE_REF"]; ok {
		t.Error("GITHUB_BASE_REF set without a PR base")
	}
}

func TestPathExists(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "marker")
	if err := os.WriteFile(f, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if !pathExists(f) {
		t.Error("pathExists(file) = false, want true")
	}
	if !pathExists(dir) {
		t.Error("pathExists(dir) = false, want true")
	}
	if pathExists(filepath.Join(dir, "missing")) {
		t.Error("pathExists(missing) = true, want false")
	}
}

// The audit line carries names only — a secret VALUE in the log header would
// defeat the masker. Assert names appear and no value does.
func TestEnvAuditLine(t *testing.T) {
	e := &executor{
		cfg: Config{WorkRoot: t.TempDir(), Name: "test"},
		c:   &client{},
		claim: &Claim{Run: ClaimRun{
			Ref: "refs/heads/main", RepoFullName: "o/r",
		}},
		secrets: map[string]string{"NPM_TOKEN": "s3cr3t-value", "GITHUB_TOKEN": "ghp_x"},
		vars:    map[string]string{"REGISTRY": "npm.example"},
	}
	e.claim.Job.Env = map[string]string{"MY_FLAG": "on"}
	line := e.envAuditLine()
	for _, name := range []string{"MY_FLAG", "NPM_TOKEN", "GITHUB_TOKEN", "REGISTRY", "GITHUB_SHA"} {
		if !strings.Contains(line, name) {
			t.Errorf("audit line missing %s: %s", name, line)
		}
	}
	for _, val := range []string{"s3cr3t-value", "ghp_x", "npm.example"} {
		if strings.Contains(line, val) {
			t.Errorf("audit line leaked value %q: %s", val, line)
		}
	}
	if !strings.HasPrefix(line, "KERN: env: ") {
		t.Errorf("bad prefix: %q", line)
	}
}

// jobEnv PATH must lead with the provisioned node bin dir but keep the
// image's own PATH tail — docker -e replaces PATH wholesale, and a fixed
// base list once dropped golang:'s /usr/local/go/bin (#283 regression).
// On the host executor PATH stays untouched: steps inherit os.Environ.
func TestJobEnvPathComposition(t *testing.T) {
	cfg := Config{WorkRoot: t.TempDir()}
	claim := &Claim{}
	claim.Job.Image = "golang:1.27"
	claim.Job.ID = "test-job-path"
	e, err := newJobExecutor(cfg, &client{}, claim, nil, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	nodeBin := e.nodeBinDir("node20")
	imgPath := "/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	base := "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

	e.imagePath = imgPath
	// Default (empty trust level) is the sandboxed profile, which prepends the
	// actionable sudo shim directory before the node bin dir.
	wantPrefix := containerSandboxBin + ":"
	if got := e.jobEnv()["PATH"]; got != wantPrefix+nodeBin+":"+imgPath {
		t.Fatalf("sandboxed PATH = %q, want shim + node bin + image PATH", got)
	}
	e.imagePath = ""
	if got := e.jobEnv()["PATH"]; got != wantPrefix+nodeBin+":"+base {
		t.Fatalf("sandboxed PATH = %q, want shim + node bin + base fallback", got)
	}
	e.claim.Run.TrustLevel = "trusted"
	e.imagePath = imgPath
	if got := e.jobEnv()["PATH"]; got != nodeBin+":"+imgPath {
		t.Fatalf("privileged PATH = %q, want node bin + image PATH", got)
	}
	e.host = true
	if got, ok := e.jobEnv()["PATH"]; ok {
		t.Fatalf("host executor must not override PATH, got %q", got)
	}
}

// $GITHUB_ENV writes must reach later steps on the host executor too — the
// same file-command lifecycle the container path uses (#314). A two-step
// run proves clear→append→harvest→env-file round-trips end to end.
func TestGithubEnvPropagatesAcrossHostSteps(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not in PATH")
	}
	cfg := Config{WorkRoot: t.TempDir(), Executor: "host"}
	claim := &Claim{}
	claim.Job.Image = "ubuntu:24.04"
	claim.Job.ID = "env-propagation"
	e, err := newJobExecutor(cfg, &client{http: &http.Client{}}, claim, nil, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	step1 := StepSpec{Number: 1, Run: `echo "KERN_PROPAGATED=works-123" >> "$GITHUB_ENV"`}
	step2 := StepSpec{Number: 2, Run: `test "$KERN_PROPAGATED" = "works-123"`}

	concl, _, err := e.runStepBody(ctx, step1)
	if err != nil || concl != "success" {
		t.Fatalf("step1: concl=%q err=%v", concl, err)
	}
	concl, _, err = e.runStepBody(ctx, step2)
	if err != nil || concl != "success" {
		t.Fatalf("step2: concl=%q err=%v — GITHUB_ENV did not propagate", concl, err)
	}
	if got := e.enc.persisted()["KERN_PROPAGATED"]; got != "works-123" {
		t.Fatalf("persisted KERN_PROPAGATED = %q", got)
	}
}

// Native docker-executor runners need /kern/cache to resolve into the
// mounted work cache: checkoutViaMirror records container paths into
// worktree .git files, so a stale real directory breaks every in-job git
// command. linkCachePath links, moves stale dirs aside, and no-ops when
// the link already resolves to the target.
func TestLinkCachePath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ")
	}
	root := t.TempDir()
	target := filepath.Join(root, "work", "_cache")
	link := filepath.Join(root, "kern", "cache")

	// Fresh link.
	if err := linkCachePath(link, target, nil); err != nil {
		t.Fatal(err)
	}
	if resolved, err := filepath.EvalSymlinks(link); err != nil || resolved != target {
		t.Fatalf("link resolves to %q, err=%v", resolved, err)
	}

	// Idempotent: second call is a no-op.
	if err := linkCachePath(link, target, nil); err != nil {
		t.Fatal(err)
	}

	// A real directory that is not the target moves aside, content kept.
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(link, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(link, "warm"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := linkCachePath(link, target, nil); err != nil {
		t.Fatal(err)
	}
	if resolved, _ := filepath.EvalSymlinks(link); resolved != target {
		t.Fatalf("link resolves to %q after stale dir", resolved)
	}
	matches, _ := filepath.Glob(link + ".legacy-*")
	if len(matches) != 1 {
		t.Fatalf("expected one .legacy dir, got %v", matches)
	}
	if _, err := os.Stat(filepath.Join(matches[0], "warm")); err != nil {
		t.Error("stale cache dir should be preserved, not deleted")
	}
}

// git records the mirror's realpath into the worktree .git file; when
// /kern/cache is a symlink that path is invisible inside the job
// container. rewriteWorktreeGitdir swaps the resolved prefix for the
// container path and leaves already-correct or unrelated pointers alone.
func TestRewriteWorktreeGitdir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ")
	}
	root := t.TempDir()
	realCache := filepath.Join(root, "opt", "kern", "work", "_cache")
	mirror := filepath.Join(realCache, "_repos", "abc123.git")
	if err := os.MkdirAll(mirror, 0o755); err != nil {
		t.Fatal(err)
	}
	// /kern/cache stands in for the container path; link it to the real
	// cache so EvalSymlinks resolves like a containerized agent sees.
	containerCache := filepath.Join(root, "kern", "cache")
	if err := os.MkdirAll(filepath.Dir(containerCache), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realCache, containerCache); err != nil {
		t.Fatal(err)
	}

	ws := filepath.Join(root, "ws")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	gitdirFile := filepath.Join(ws, ".git")

	// gitdir as git would write it through the symlink: resolved path.
	recorded := filepath.Join(mirror, "worktrees", "workspace")
	if err := os.WriteFile(gitdirFile, []byte("gitdir: "+recorded+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rewriteWorktreeGitdir(gitdirFile, filepath.Join(containerCache, "_repos", "abc123.git"), containerCache, nil)
	got, err := os.ReadFile(gitdirFile)
	if err != nil {
		t.Fatal(err)
	}
	want := "gitdir: " + filepath.Join(containerCache, "_repos", "abc123.git", "worktrees", "workspace") + "\n"
	if string(got) != want {
		t.Fatalf("gitdir = %q, want %q", got, want)
	}

	// Second run is a no-op.
	rewriteWorktreeGitdir(gitdirFile, filepath.Join(containerCache, "_repos", "abc123.git"), containerCache, nil)
	got2, _ := os.ReadFile(gitdirFile)
	if string(got2) != want {
		t.Fatalf("gitdir changed on second run: %q", got2)
	}

	// A gitdir outside the mirror is left untouched.
	outside := "gitdir: /elsewhere/repo.git\n"
	if err := os.WriteFile(gitdirFile, []byte(outside), 0o644); err != nil {
		t.Fatal(err)
	}
	rewriteWorktreeGitdir(gitdirFile, filepath.Join(containerCache, "_repos", "abc123.git"), containerCache, nil)
	got3, _ := os.ReadFile(gitdirFile)
	if string(got3) != outside {
		t.Fatalf("unrelated gitdir rewritten: %q", got3)
	}
}

func TestEnsureWorkspaceLinkCreatesAndUpdatesLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ")
	}
	root := t.TempDir()
	links := filepath.Join(root, "github", "workspaces")
	workRoot := filepath.Join(root, "jobs", "job-1")
	if err := os.MkdirAll(filepath.Join(workRoot, "workspace"), 0o755); err != nil {
		t.Fatal(err)
	}
	ensureWorkspaceLink(links, "job-1", workRoot)
	link := filepath.Join(links, "job-1")
	target, err := os.Readlink(link)
	if err != nil {
		t.Fatal(err)
	}
	if target != filepath.Join(workRoot, "workspace") {
		t.Fatalf("target = %q, want %q", target, filepath.Join(workRoot, "workspace"))
	}
	// Re-running with a different root updates the existing link.
	nextRoot := filepath.Join(root, "jobs", "job-1-warm")
	ensureWorkspaceLink(links, "job-1", nextRoot)
	target, err = os.Readlink(link)
	if err != nil {
		t.Fatal(err)
	}
	if target != filepath.Join(nextRoot, "workspace") {
		t.Fatalf("updated target = %q, want %q", target, filepath.Join(nextRoot, "workspace"))
	}
}

// checkoutViaMirror fetches by SHA on tag runs too; without --tags --force,
// release tools like GoReleaser see zero tags in the worktree or fail on a
// moved tag.
func TestCheckoutViaMirrorFetchesTags(t *testing.T) {
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	src := filepath.Join(root, "src")

	gitRun := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(root, "init", "--bare", "--quiet", origin)
	gitRun(src, "init", "--quiet")
	gitRun(src, "remote", "add", "origin", origin)
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(src, "add", "a.txt")
	gitRun(src, "commit", "-q", "-m", "first")
	sha1 := gitRun(src, "rev-parse", "HEAD")
	gitRun(src, "tag", "v1.0.0")
	gitRun(src, "push", "-q", "origin", "HEAD:refs/heads/master", "--tags")

	workDir := filepath.Join(root, "work")
	e := &executor{
		cfg:  Config{WorkRoot: workDir},
		host: true,
		log:  zap.NewNop(),
	}
	ws1 := filepath.Join(root, "ws1")
	if err := e.checkoutViaMirror(context.Background(), ClaimRun{
		RepoURL: origin,
		Ref:     "refs/tags/v1.0.0",
		SHA:     sha1,
	}, ws1); err != nil {
		t.Fatalf("first checkoutViaMirror: %v", err)
	}
	if got := gitRun(ws1, "describe", "--tags", "--exact-match"); got != "v1.0.0" {
		t.Fatalf("tag = %q, want v1.0.0", got)
	}
	if got := gitRun(ws1, "rev-parse", "--is-inside-work-tree"); got != "true" {
		t.Fatalf("worktree = %q, want true", got)
	}

	// Moving an existing tag on origin must update cleanly (--force) rather
	// than failing with "would clobber existing tag".
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(src, "commit", "-aq", "-m", "second")
	sha2 := gitRun(src, "rev-parse", "HEAD")
	gitRun(src, "tag", "-f", "v1.0.0")
	gitRun(src, "push", "-q", "-f", "origin", "HEAD:refs/heads/master", "refs/tags/v1.0.0")

	ws2 := filepath.Join(root, "ws2")
	if err := e.checkoutViaMirror(context.Background(), ClaimRun{
		RepoURL: origin,
		Ref:     "refs/tags/v1.0.0",
		SHA:     sha2,
	}, ws2); err != nil {
		t.Fatalf("second checkoutViaMirror after re-tag: %v", err)
	}
	if got := gitRun(ws2, "describe", "--tags", "--exact-match"); got != "v1.0.0" {
		t.Fatalf("re-tagged describe = %q, want v1.0.0", got)
	}

	// Same-SHA non-tag checkout hits the local mirror without needing a fetch
	// from origin (proven by pointing RepoURL at a non-existent path while
	// reusing the mirror keyed by the original RepoURL - here we delete origin
	// after fetching sha2 onto refs/heads/master).
	ws3 := filepath.Join(root, "ws3")
	if err := e.checkoutViaMirror(context.Background(), ClaimRun{
		RepoURL: origin,
		Ref:     "refs/heads/master",
		SHA:     sha2,
	}, ws3); err != nil {
		t.Fatalf("seed sha2 on master ref: %v", err)
	}
	if err := os.RemoveAll(origin); err != nil {
		t.Fatal(err)
	}
	ws4 := filepath.Join(root, "ws4")
	if err := e.checkoutViaMirror(context.Background(), ClaimRun{
		RepoURL: origin,
		Ref:     "refs/heads/master",
		SHA:     sha2,
	}, ws4); err != nil {
		t.Fatalf("same-SHA mirror fast path failed after origin removal: %v", err)
	}
	if got := gitRun(ws4, "rev-parse", "HEAD"); got != sha2 {
		t.Fatalf("fast-path HEAD = %q, want %q", got, sha2)
	}
}

func TestClearMirrorAuth(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not in PATH")
	}
	mirror := t.TempDir()
	if out, err := exec.Command("git", "init", "--bare", "--quiet", mirror).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	for _, key := range []string{"http.extraheader", "http.https://github.com/.extraheader"} {
		if out, err := exec.Command("git", "-C", mirror, "config", key, "AUTHORIZATION: basic stale").CombinedOutput(); err != nil {
			t.Fatalf("seed %s: %v %s", key, err, out)
		}
	}
	clearMirrorAuth(context.Background(), mirror)
	out, _ := exec.Command("git", "-C", mirror, "config", "--get-regexp", `^http\..*extraheader$`).Output()
	if strings.TrimSpace(string(out)) != "" {
		t.Fatalf("extraheader keys survived: %q", out)
	}
}

func TestMirrorWorktreeArgsIncludesAuth(t *testing.T) {
	withTok := mirrorWorktreeArgs("/tmp/mirror.git", "ghs_secret", "/tmp/ws")
	wantHeader := "http.extraHeader=Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:ghs_secret"))
	joined := strings.Join(withTok, " ")
	if !strings.Contains(joined, wantHeader) {
		t.Fatalf("mirrorWorktreeArgs missing auth header: %v", withTok)
	}

	noTok := mirrorWorktreeArgs("/tmp/mirror.git", "", "/tmp/ws")
	if strings.Contains(strings.Join(noTok, " "), "extraHeader") {
		t.Fatalf("mirrorWorktreeArgs unexpectedly added auth header: %v", noTok)
	}
}

func TestPersistGitPushAuthWorktreeIsolation(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not in PATH")
	}
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	src := filepath.Join(root, "src")

	gitRun := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(root, "init", "--bare", "--quiet", origin)
	gitRun(src, "init", "--quiet")
	gitRun(src, "remote", "add", "origin", origin)
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(src, "add", "a.txt")
	gitRun(src, "commit", "-q", "-m", "first")
	sha := gitRun(src, "rev-parse", "HEAD")
	gitRun(src, "push", "-q", "origin", "HEAD:refs/heads/master")

	workDir := filepath.Join(root, "work")
	e := &executor{
		cfg:  Config{WorkRoot: workDir},
		host: true,
		log:  zap.NewNop(),
	}
	ws1 := filepath.Join(root, "ws1")
	if err := e.checkoutViaMirror(context.Background(), ClaimRun{RepoURL: origin, Ref: "refs/heads/master", SHA: sha}, ws1); err != nil {
		t.Fatalf("checkoutViaMirror ws1: %v", err)
	}
	ws2 := filepath.Join(root, "ws2")
	if err := e.checkoutViaMirror(context.Background(), ClaimRun{RepoURL: origin, Ref: "refs/heads/master", SHA: sha}, ws2); err != nil {
		t.Fatalf("checkoutViaMirror ws2: %v", err)
	}

	e.claim = &Claim{Run: ClaimRun{RepoURL: "https://github.com/o/r.git", GitHubToken: "ghs_tok1"}}
	e.persistGitPushAuth(context.Background(), ws1)

	e.claim = &Claim{Run: ClaimRun{RepoURL: "https://github.com/o/r.git", GitHubToken: "ghs_tok2"}}
	e.persistGitPushAuth(context.Background(), ws2)

	sum := sha256.Sum256([]byte(origin))
	mirror := filepath.Join(cacheDir(workDir), "_repos", hex.EncodeToString(sum[:8])+".git")
	if out, _ := exec.Command("git", "-C", mirror, "config", "--get-regexp", `^http\..*extraheader$`).Output(); strings.TrimSpace(string(out)) != "" {
		t.Fatalf("shared mirror config polluted with extraheader: %q", out)
	}

	want1 := "AUTHORIZATION: basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:ghs_tok1"))
	want2 := "AUTHORIZATION: basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:ghs_tok2"))
	got1 := gitRun(ws1, "config", "--get", "http.https://github.com/.extraheader")
	got2 := gitRun(ws2, "config", "--get", "http.https://github.com/.extraheader")
	if got1 != want1 {
		t.Fatalf("ws1 extraheader = %q, want %q", got1, want1)
	}
	if got2 != want2 {
		t.Fatalf("ws2 extraheader = %q, want %q", got2, want2)
	}
}

func TestRenderScriptInterpolatesWorkingDirectory(t *testing.T) {
	cfg := Config{WorkRoot: t.TempDir()}
	claim := &Claim{}
	claim.Job.Image = "ubuntu:24.04"
	claim.Job.ID = "test-workdir-interpolation"
	claim.Job.Matrix = map[string]any{"app": "apps/backend"}
	e, err := newJobExecutor(cfg, &client{}, claim, nil, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.renderScript(StepSpec{Number: 1, Run: "go test ./...", WorkingDirectory: "${{ matrix.app }}"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(e.workRoot(), "scripts", "step-1-1.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "cd 'apps/backend'\n") {
		t.Fatalf("working directory not interpolated:\n%s", data)
	}
	if strings.Contains(string(data), "${{ matrix.app }}") {
		t.Fatalf("raw expression remained in wrapper:\n%s", data)
	}
}

func TestJobCacheDirUntrustedIsWritableByJobUser(t *testing.T) {
	cfg := Config{WorkRoot: t.TempDir()}
	claim := &Claim{}
	claim.Job.Image = "ubuntu:24.04"
	claim.Job.ID = "test-untrusted-cache"
	claim.Run.TrustLevel = "fork"
	e, err := newJobExecutor(cfg, &client{}, claim, nil, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	dir := e.jobCacheDir()
	st, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Mode().Perm(); got != 0o777 {
		t.Fatalf("untrusted job cache mode = %o, want 777", got)
	}
}

// Fork jobs are hostile and sit behind the egress-allowlist proxy. Operator
// runner env (private mirrors, internal endpoints, credentials) must not
// cross into that sandbox; trusted jobs keep the documented env overrides.
func TestJobEnvRunnerEnvTrustBoundary(t *testing.T) {
	e := &executor{
		cfg:       Config{WorkRoot: t.TempDir(), Name: "test"},
		c:         &client{},
		claim:     &Claim{Run: ClaimRun{TrustLevel: "fork"}},
		runnerEnv: map[string]string{"GOPROXY": "https://goproxy.internal", "AOSP_HOME": "/opt/android"},
	}
	for _, key := range []string{"GOPROXY", "AOSP_HOME"} {
		if got, ok := e.jobEnv()[key]; ok {
			t.Fatalf("fork job inherited runner env %s=%q", key, got)
		}
	}
	e.claim.Run.TrustLevel = "trusted"
	if got := e.jobEnv()["GOPROXY"]; got != "https://goproxy.internal" {
		t.Fatalf("trusted job lost runner env, GOPROXY=%q", got)
	}
}

func TestJobNeedsTagsAndSmartSizing(t *testing.T) {
	if jobNeedsTags(nil, ClaimRun{Ref: "refs/heads/main", Event: "push"}) {
		t.Fatal("branch push must not fetch tags")
	}
	if !jobNeedsTags(nil, ClaimRun{Ref: "refs/tags/v1.0.0", Event: "push"}) {
		t.Fatal("tag ref must fetch tags")
	}
	if !jobNeedsTags(nil, ClaimRun{Ref: "refs/heads/main", Event: "release"}) {
		t.Fatal("release event must fetch tags")
	}
	if !jobNeedsTags(&Claim{Steps: []StepSpec{{Uses: "actions/checkout@v4", With: map[string]any{"fetch-depth": 0}}}}, ClaimRun{Ref: "refs/heads/main"}) {
		t.Fatal("fetch-depth: 0 must fetch tags")
	}
	if !jobNeedsTags(&Claim{Steps: []StepSpec{{Uses: "actions/checkout@v4", With: map[string]any{"fetch-tags": "true"}}}}, ClaimRun{Ref: "refs/heads/main"}) {
		t.Fatal("fetch-tags: true must fetch tags")
	}

	makeExec := func(trust, class, jobCPUs, jobCPUsMax, jobMem, casTok string, solo, overloaded bool) *executor {
		claim := &Claim{}
		claim.Job.ID = "job-size-1"
		claim.Job.ResourceClass = class
		claim.Job.CASToken = casTok
		claim.Run.TrustLevel = trust
		return &executor{
			cfg: Config{
				WorkRoot:   t.TempDir(),
				Name:       "test",
				JobCPUs:    jobCPUs,
				JobCPUsMax: jobCPUsMax,
				JobMemory:  jobMem,
			},
			c:                &client{base: "https://ci.example.com/"},
			jobID:            "job-size-1",
			claim:            claim,
			soloRunnerActive: func() bool { return solo },
			overloadActive:   func() bool { return overloaded },
		}
	}

	light := makeExec("trusted", "light", "4", "8", "6g", "cas1.tok", true, false)
	if got := light.jobCPUShares(); got != 256 {
		t.Fatalf("light shares = %d, want 256", got)
	}
	if got := light.jobCPUsLimit(); got != "2" {
		t.Fatalf("light cpus = %q, want 2", got)
	}
	if got := light.jobMemoryLimit(); got != "1536m" {
		t.Fatalf("light mem = %q, want 1536m", got)
	}

	heavySolo := makeExec("trusted", "heavy", "4", "8", "6g", "cas1.tok", true, false)
	if got := heavySolo.jobCPUShares(); got != 2048 {
		t.Fatalf("heavy shares = %d, want 2048", got)
	}
	if got := heavySolo.jobCPUsLimit(); got != "8" {
		t.Fatalf("solo heavy cpus = %q, want 8", got)
	}

	heavyBusy := makeExec("trusted", "heavy", "4", "8", "6g", "cas1.tok", false, false)
	if got := heavyBusy.jobCPUsLimit(); got != "4" {
		t.Fatalf("non-solo heavy cpus = %q, want 4", got)
	}

	heavyHot := makeExec("trusted", "heavy", "4", "8", "6g", "cas1.tok", true, true)
	if got := heavyHot.jobCPUsLimit(); got != "4" {
		t.Fatalf("overloaded heavy cpus = %q, want 4", got)
	}

	// Medium defaults to 1024 shares and receives KERN_CAS_URL/KERN_CAS_TOKEN when non-egress-restricted.
	med := makeExec("trusted", "medium", "4", "", "4g", "cas1.abc", false, false)
	if got := med.jobCPUShares(); got != 1024 {
		t.Fatalf("medium shares = %d, want 1024", got)
	}
	env := med.jobEnv()
	if env["KERN_CAS_URL"] != "https://ci.example.com/api/v1/runners/jobs/job-size-1/cas" || env["KERN_CAS_TOKEN"] != "cas1.abc" {
		t.Fatalf("trusted CAS env missing: %v", env)
	}

	// Fork jobs are egress-restricted and must not receive CAS env.
	fork := makeExec("fork", "medium", "4", "8", "2g", "cas1.abc", true, false)
	fenv := fork.jobEnv()
	if _, ok := fenv["KERN_CAS_URL"]; ok {
		t.Fatalf("fork job must not receive KERN_CAS_URL")
	}
	if _, ok := fenv["KERN_CAS_TOKEN"]; ok {
		t.Fatalf("fork job must not receive KERN_CAS_TOKEN")
	}
	if got := fork.jobCPUsLimit(); got != "4" {
		t.Fatalf("fork job must not expand to JobCPUsMax, got %q", got)
	}
}
