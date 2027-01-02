package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.uber.org/zap"
)

// Warm-pool containers are created before the job exists, so the runner
// contract normally baked in via `docker run -e` must ride the per-step env
// file. Without RUNNER_TEMP, composite actions such as parcelot-scan abort on
// `set -u`; without GITHUB_WORKSPACE, actions/checkout becomes a no-op.
func TestWarmStepEnvCarriesJobEnvContract(t *testing.T) {
	cfg := Config{WorkRoot: t.TempDir(), Name: "warm-test"}
	claim := &Claim{}
	claim.Job.ID = "job-warm-1"
	claim.Job.Image = "ghcr.io/dvorinka/kern-ubuntu:26.04"
	claim.Run.TrustLevel = "trusted"
	claim.Job.Env = map[string]string{
		"KERN_TRUST_LEVEL": "spoofed",
		"WORKFLOW_FLAG":    "from-job",
	}
	e, err := newJobExecutor(cfg, &client{}, claim, nil, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	e.shell = "/bin/bash"
	warmRoot := t.TempDir()
	if err := initExecutorWorkRoot(warmRoot); err != nil {
		t.Fatal(err)
	}
	e.warmWorkRoot = warmRoot
	e.warmWS = "/github/workspaces/warm-slot"
	if p := e.writeStepEnv(StepSpec{Number: 1}); p == "" {
		t.Fatal("writeStepEnv failed")
	}
	data, err := os.ReadFile(filepath.Join(warmRoot, "scripts", "step-1.env"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		"RUNNER_TEMP=" + containerTmpDir,
		"GITHUB_WORKSPACE=" + e.warmWS,
		"KERN_TRUST_LEVEL=trusted",
		"WORKFLOW_FLAG=from-job",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("warm step env missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "KERN_TRUST_LEVEL=spoofed") {
		t.Errorf("workflow job env overrode reserved capability key:\n%s", text)
	}
}
