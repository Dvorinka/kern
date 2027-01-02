package runner

import (
	"context"
	"math"
	"strconv"
	"strings"
	"testing"
)

func TestInspectContainerOOMAuthoritative(t *testing.T) {
	script := `#!/bin/sh
case "$1" in
  inspect)
    printf '%s' "$FAKE_OOM"
    exit 0 ;;
  exec)
    printf '%s' "$FAKE_EVENTS"
    exit 0 ;;
esac
exit 1
`
	cases := []struct {
		name   string
		oom    string
		events string
		want   bool
	}{
		{"docker inspect OOMKilled true", "true\n", "low 0\noom_kill 0\n", true},
		{"cgroup oom_kill > 0 despite swallowed SIGKILL", "false\n", "low 0\nhigh 0\noom 0\noom_kill 2\n", true},
		{"no OOM state", "false\n", "low 7\noom_kill 0\n", false},
		{"unreadable cgroup", "false\n", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FAKE_OOM", tc.oom)
			t.Setenv("FAKE_EVENTS", tc.events)
			installTestDocker(t, script)
			if got := inspectContainerOOM(context.Background(), "kern-job-test-1"); got != tc.want {
				t.Fatalf("inspectContainerOOM = %v, want %v", got, tc.want)
			}
		})
	}
	if got := parseOOMKillCount("low 0\noom_kill 3\n"); got != 3 {
		t.Fatalf("parseOOMKillCount = %d, want 3", got)
	}
	if got := parseOOMKillCount("low 0\n"); got != 0 {
		t.Fatalf("parseOOMKillCount missing line = %d, want 0", got)
	}
}

func TestApplyAuthoritativeOOMOverridesSwallowedSIGKILL(t *testing.T) {
	d := diagnose(StepSpec{}, 1, "AssertionError: expected true\n", "", "512m", "trusted", nil)
	if d.Kind != "script_failure" {
		t.Fatalf("setup kind = %q, want script_failure", d.Kind)
	}
	got := applyAuthoritativeOOM(d, true, "512m")
	if got.Kind != "oom" {
		t.Fatalf("authoritative OOM kind = %q, want oom", got.Kind)
	}
	if !strings.Contains(got.Summary, "512m") || !strings.Contains(got.Suggestion, "512m") {
		t.Fatalf("authoritative OOM lost ceiling: %+v", got)
	}
	if !strings.Contains(got.Detail, "AssertionError") {
		t.Fatalf("authoritative OOM dropped log tail: %+v", got)
	}
	if applyAuthoritativeOOM(d, false, "512m").Kind != "script_failure" {
		t.Fatal("non-authoritative override must preserve verdict")
	}
}

func TestClampAndBoostMemoryLimits(t *testing.T) {
	for _, tc := range []struct {
		in, want float64
	}{
		{math.NaN(), 1},
		{0.5, 1},
		{1, 1},
		{1.5, 1.5},
		{2, 2},
		{9, 2},
	} {
		if got := clampMemBoostFactor(tc.in); got != tc.want {
			t.Errorf("clampMemBoostFactor(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
	base := int64(1 << 30)
	if got := boostedMemoryBytes(base, 1.5, 4<<30); got != int64(1.5*float64(base)) {
		t.Fatalf("boost bytes = %d", got)
	}
	if got := boostedMemoryBytes(base, 1.5, int64(1.25*float64(base))); got != int64(1.25*float64(base)) {
		t.Fatalf("clamped boost bytes = %d", got)
	}
	if got := boostedMemoryBytes(base, 1.5, base); got != base {
		t.Fatalf("ceiling equal base = %d, want %d", got, base)
	}
	if got := boostedMemoryBytes(base, 1.5, 0); got != base {
		t.Fatalf("unknown ceiling must refuse boost, got %d", got)
	}
}

func TestJobMemoryLimitBoostHonorsTrustAndHostCap(t *testing.T) {
	newExec := func(trust string, factor float64, memLimit int64) *executor {
		e := &executor{cfg: Config{JobMemory: "1g", MemLimitBytes: memLimit}, claim: &Claim{}}
		e.claim.Run.TrustLevel = trust
		e.claim.Job.Env = map[string]string{"KERN_JOB_MEMORY": "1g"}
		e.claim.Job.MemBoostFactor = factor
		return e
	}

	e := newExec("trusted", 1.5, 4<<30)
	if got, err := strconv.ParseInt(e.jobMemoryLimit(), 10, 64); err != nil || got != int64(1.5*float64(1<<30)) {
		t.Fatalf("trusted boosted limit = %q (%v), want %d bytes", e.jobMemoryLimit(), err, int64(1.5*float64(1<<30)))
	}

	// The host/runner memory ceiling caps the boosted request.
	capped := newExec("trusted", 1.5, int64(1.25*float64(1<<30)))
	if got, err := strconv.ParseInt(capped.jobMemoryLimit(), 10, 64); err != nil || got != int64(1.25*float64(1<<30)) {
		t.Fatalf("capped boosted limit = %q (%v), want %d bytes", capped.jobMemoryLimit(), err, int64(1.25*float64(1<<30)))
	}

	// Untrusted fork/pull_request tiers ignore even a spoofed factor and env.
	for _, trust := range []string{"fork", "pull_request"} {
		untrusted := newExec(trust, 2, 8<<30)
		untrusted.cfg.JobMemory = "512m"
		if got := untrusted.jobMemoryLimit(); got != "512m" {
			t.Errorf("%s boosted limit = %q, want 512m", trust, got)
		}
	}

	// A boosted trusted job is warm-pool eligible because tryStartWarm
	// resizes the borrowed container via `docker update`. Untrusted jobs
	// remain refused.
	wc := &Claim{}
	wc.Run.TrustLevel = "trusted"
	wc.Job.MemBoostFactor = 1.5
	if !warmClaimEligible(wc) {
		t.Fatal("boosted trusted job should be warm-pool eligible with docker update")
	}
	wc.Run.TrustLevel = "fork"
	if warmClaimEligible(wc) {
		t.Fatal("boosted fork job must never borrow a warm container")
	}
}
