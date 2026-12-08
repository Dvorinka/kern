package runner

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/dvorinka/kern/internal/actions"
)

func TestContainerNodeDir(t *testing.T) {
	e := &executor{}
	if got := e.nodeBinDir("node20"); got != "/kern/node/v20.18.1/bin" {
		t.Fatal(got)
	}
	if got := e.nodeBinDir("node24"); got != "/kern/node/v24.22.2/bin" {
		t.Fatal(got)
	}
	// Deprecated runtimes retarget onto the node20 pin, matching GitHub.
	if got := e.nodeBinDir("node16"); got != "/kern/node/v20.18.1/bin" {
		t.Fatal(got)
	}
}

func TestInputKey(t *testing.T) {
	for in, want := range map[string]string{
		"who":          "INPUT_WHO",
		"node-version": "INPUT_NODE-VERSION",
		"some input":   "INPUT_SOME_INPUT",
	} {
		if got := inputKey(in); got != want {
			t.Errorf("inputKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestInputEnv(t *testing.T) {
	m, err := actions.ParseMeta([]byte(`
inputs:
  who:
    default: world
  token:
    required: true
runs:
  using: node20
`))
	if err != nil {
		t.Fatal(err)
	}
	env := inputEnv(m, map[string]any{"WHO": "kern", "extra": true}, nil)
	if env["INPUT_WHO"] != "kern" {
		t.Errorf("declared input: %v", env)
	}
	if env["INPUT_TOKEN"] != "" {
		t.Errorf("missing declared input should default to empty: %v", env)
	}
	if env["INPUT_EXTRA"] != "true" {
		t.Errorf("undeclared with key should map to INPUT_*: %v", env)
	}
}

func TestNodeArchive(t *testing.T) {
	archive, err := nodeArchive("v20.18.1")
	if err != nil {
		t.Skipf("unsupported host: %v", err)
	}
	want := "node-v20.18.1-" + runtime.GOOS + "-x64.tar.gz"
	if runtime.GOARCH == "arm64" {
		want = "node-v20.18.1-" + runtime.GOOS + "-arm64.tar.gz"
	}
	if archive != want {
		t.Errorf("archive = %q, want %q", archive, want)
	}
}

func TestShimProbe(t *testing.T) {
	dir := t.TempDir()
	if shimProbe(dir) {
		t.Fatal("empty dir reported shims")
	}
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "yarn"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !shimProbe(dir) {
		t.Fatal("bin/yarn not detected")
	}
}

func TestSetupCacheOverride(t *testing.T) {
	e := &executor{claim: &Claim{}}
	got := e.setupCacheOverride(StepSpec{Uses: "actions/setup-go@v6"})
	if got["INPUT_CACHE"] != "false" {
		t.Fatalf("setup-go cache should be off: %v", got)
	}
	got = e.setupCacheOverride(StepSpec{Uses: "Actions/Setup-Node@v5", With: map[string]any{"cache": "pnpm"}})
	if v, ok := got["INPUT_CACHE"]; !ok || v != "" || got["INPUT_PACKAGE-MANAGER-CACHE"] != "false" {
		t.Fatalf("setup-node cache should be off: %v", got)
	}
	if got := e.setupCacheOverride(StepSpec{Uses: "actions/setup-java@v4"}); got != nil {
		t.Fatalf("unlisted action must keep its inputs: %v", got)
	}
	// A repointed cache dir means the job manages its own cache.
	if got := e.setupCacheOverride(StepSpec{Uses: "actions/setup-go@v6", Env: map[string]string{"GOCACHE": "/tmp/x"}}); got != nil {
		t.Fatalf("step-level GOCACHE must keep the action cache: %v", got)
	}
	e.claim.Job.Env = map[string]string{"GOMODCACHE": "/tmp/m"}
	if got := e.setupCacheOverride(StepSpec{Uses: "actions/setup-go@v6"}); got != nil {
		t.Fatalf("job-level GOMODCACHE must keep the action cache: %v", got)
	}
	e.claim.Job.Env = map[string]string{"KERN_SETUP_CACHE": "1"}
	if got := e.setupCacheOverride(StepSpec{Uses: "actions/setup-node@v5"}); got != nil {
		t.Fatalf("KERN_SETUP_CACHE=1 must keep the action cache: %v", got)
	}
}

func TestNodeActionEnvDisablesSetupCache(t *testing.T) {
	m, err := actions.ParseMeta([]byte(`
inputs:
  cache:
    default: true
runs:
  using: node20
`))
	if err != nil {
		t.Fatal(err)
	}
	claim := &Claim{}
	e := &executor{claim: claim, enc: newEnvBuilder(claim, nil)}
	env := e.nodeActionEnv(StepSpec{Uses: "actions/setup-go@v6", With: map[string]any{"cache": true}}, m, "/a", nil)
	if env["INPUT_CACHE"] != "false" {
		t.Fatalf("explicit cache: true should be overridden: %v", env["INPUT_CACHE"])
	}
}
