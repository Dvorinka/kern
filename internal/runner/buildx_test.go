package runner

import (
	"os"
	"path/filepath"
	"testing"

	"go.uber.org/zap"
)

func TestJobBuildxConfigIsolated(t *testing.T) {
	root := t.TempDir()
	shared := filepath.Join(cacheDir(root), "buildx", "instances")
	if err := os.MkdirAll(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	const builder = `{"Name":"kern","Driver":"docker-container"}`
	if err := os.WriteFile(filepath.Join(shared, "kern"), []byte(builder), 0o600); err != nil {
		t.Fatal(err)
	}
	exec := func(id, trust string, host bool) *executor {
		claim := &Claim{Run: ClaimRun{TrustLevel: trust}}
		claim.Job.Image = "ubuntu:24.04"
		claim.Job.ID = id
		e, err := newJobExecutor(Config{WorkRoot: root}, &client{}, claim, nil, nil, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		e.host = host
		return e
	}

	a := exec("job-a", "trusted", false)
	b := exec("job-b", "trusted", false)
	h := exec("job-h", "trusted", true)
	s := exec("job-s", "pull_request", false)

	envA := a.jobEnv()
	if got, want := envA["BUILDX_CONFIG"], containerActionHome+"/.docker/buildx"; got != want {
		t.Fatalf("docker BUILDX_CONFIG = %q, want %q", got, want)
	}
	if got, want := envA["BUILDX_BUILDER"], "kern"; got != want {
		t.Fatalf("BUILDX_BUILDER = %q, want %q", got, want)
	}
	if got := envA["BUILDX_CONFIG"]; got == cacheDir(root)+"/buildx" {
		t.Fatalf("privileged job still points at shared BUILDX_CONFIG %q", got)
	}
	if got, want := h.jobEnv()["BUILDX_CONFIG"], filepath.Join(root, "job-h", "home", ".docker", "buildx"); got != want {
		t.Fatalf("host BUILDX_CONFIG = %q, want %q", got, want)
	}
	if _, ok := s.jobEnv()["BUILDX_CONFIG"]; ok {
		t.Fatal("sandboxed job must not receive BUILDX_CONFIG")
	}

	a.prepareJobBuildxConfig()
	b.prepareJobBuildxConfig()
	h.prepareJobBuildxConfig()
	s.prepareJobBuildxConfig()

	hostA, hostB, hostH := a.jobBuildxConfigHostPath(), b.jobBuildxConfigHostPath(), h.jobBuildxConfigHostPath()
	if hostA == hostB || hostA == hostH || hostB == hostH {
		t.Fatalf("jobs share buildx config: %q %q %q", hostA, hostB, hostH)
	}
	for _, dir := range []string{hostA, hostB, hostH} {
		inst, err := os.ReadFile(filepath.Join(dir, "instances", "kern"))
		if err != nil {
			t.Fatalf("seed missing in %s: %v", dir, err)
		}
		if string(inst) != builder {
			t.Fatalf("%s builder seed = %q", dir, inst)
		}
		if cur, err := os.ReadFile(filepath.Join(dir, "current")); err != nil || string(cur) != `{"Name":"kern","Global":true}` {
			t.Fatalf("%s current = %q, err=%v", dir, cur, err)
		}
	}
	if _, err := os.Stat(filepath.Join(cacheDir(root), "buildx", "current")); !os.IsNotExist(err) {
		t.Fatalf("shared buildx current unexpectedly written: %v", err)
	}
	if entries, err := os.ReadDir(filepath.Dir(hostA)); err == nil {
		for _, ent := range entries {
			if ent.Name() != "buildx" {
				t.Fatalf("unexpected entry in job home .docker: %s", ent.Name())
			}
		}
	}
	if err := os.WriteFile(filepath.Join(hostA, "current"), []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cur, err := os.ReadFile(filepath.Join(hostB, "current")); err != nil || string(cur) != `{"Name":"kern","Global":true}` {
		t.Fatalf("job B current changed by job A: %q err=%v", cur, err)
	}
	if _, err := os.Stat(s.jobBuildxConfigHostPath()); !os.IsNotExist(err) {
		t.Fatalf("sandboxed job got buildx config: %v", err)
	}
}
