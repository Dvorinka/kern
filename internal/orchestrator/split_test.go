package orchestrator

import (
	"errors"
	"testing"

	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/workflows"
)

func TestSplitWidth(t *testing.T) {
	cases := []struct {
		requested, available, siblings, want int
	}{
		{4, 0, 1, 4},
		{1, 99, 1, 1},
		{40, 0, 1, 32},
		{0, 0, 1, 1},
		{0, 3, 1, 3},
		{0, 100, 1, 16},
		{20, 0, 20, 12},
		{4, 0, 100, 2},
		{4, 0, 300, 1},
	}
	for _, c := range cases {
		got := splitWidth(c.requested, c.available, c.siblings)
		if got != c.want {
			t.Errorf("splitWidth(%d, %d, %d) = %d, want %d", c.requested, c.available, c.siblings, got, c.want)
		}
	}
}

func TestExpandSplits(t *testing.T) {
	seeds := []store.JobSeed{
		{Key: "build", JobKey: "build", Name: "Build", Env: map[string]string{"A": "1"}, SplitN: 2,
			Steps: []store.StepSeed{{Key: "run", Name: "run"}}},
		{Key: "lint", JobKey: "lint", Name: "Lint"},
		{Key: "test (go: 1.23)", JobKey: "test", Name: "Test", Matrix: map[string]any{"go": "1.23"}, SplitAuto: true},
		{Key: "test (go: 1.24)", JobKey: "test", Name: "Test", Matrix: map[string]any{"go": "1.24"}, SplitAuto: true},
	}
	out, err := expandSplits(seeds, func(s store.JobSeed, siblings int) (int, error) {
		if s.SplitAuto {
			if siblings != 2 {
				t.Errorf("siblings = %d, want 2", siblings)
			}
			return splitWidth(0, 4, siblings), nil
		}
		return splitWidth(s.SplitN, 0, siblings), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// build × 2, lint × 1, each test member × 4 (auto width 4, under the 256 cap).
	if len(out) != 2+1+8 {
		t.Fatalf("jobs = %d, want 11", len(out))
	}
	if out[0].Key != "build (shard 1/2)" || out[0].JobKey != "build" ||
		out[0].Env["KERN_SHARD"] != "1" || out[0].Env["KERN_SHARD_INDEX"] != "0" ||
		out[0].Env["KERN_SHARDS"] != "2" || out[0].Env["KERN_SHARD_TOTAL"] != "2" {
		t.Fatalf("first shard: %+v", out[0])
	}
	if out[1].Env["KERN_SHARD"] != "2" || out[1].Env["KERN_SHARD_INDEX"] != "1" {
		t.Fatalf("second shard index: %+v", out[1].Env)
	}
	if out[0].Matrix["shard"] != 1 || out[1].Name != "Build (shard 2/2)" {
		t.Fatalf("shard identity: %+v %+v", out[0].Matrix, out[1])
	}
	out[0].Env["A"] = "mutated"
	if out[1].Env["A"] != "1" {
		t.Fatal("shard env maps are aliased")
	}
	if out[2].Key != "lint" || out[2].Env != nil {
		t.Fatalf("unsplittable job changed: %+v", out[2])
	}
	if out[3].Matrix["go"] != "1.23" || out[3].Matrix["shard"] != 1 || out[3].Env["KERN_SHARDS"] != "4" {
		t.Fatalf("matrix shard: %+v env %+v", out[3].Matrix, out[3].Env)
	}
	if len(out[0].Steps) != 1 || out[0].Steps[0].Key != "run" {
		t.Fatalf("steps: %+v", out[0].Steps)
	}

	_, err = expandSplits([]store.JobSeed{{JobKey: "a", SplitN: 2}}, func(store.JobSeed, int) (int, error) {
		return 0, errors.New("fleet down")
	})
	if err == nil {
		t.Fatal("width error was swallowed")
	}
}

func TestExpandSeedsForRunnersPinsEvenWithoutNameLabel(t *testing.T) {
	seeds := []store.JobSeed{{
		Key: "test", JobKey: "test", Name: "test",
		RunsOn: []string{"linux"},
		Steps:  []store.StepSeed{{Key: "s1", Name: "echo"}},
	}}
	runners := []store.Runner{
		{Name: "ci-runner-901", Labels: []string{"linux", "x64"}},
		{Name: "de-oracle-a1", Labels: []string{"linux", "arm64"}},
	}
	got, err := expandSeedsForRunners(seeds, runners)
	if err != nil {
		t.Fatalf("expandSeedsForRunners: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	if got[0].Key != "test @ ci-runner-901" || got[1].Key != "test @ de-oracle-a1" {
		t.Fatalf("keys = %q, %q", got[0].Key, got[1].Key)
	}
	if !runsOnCovered(got[0].RunsOn, append(runners[0].Labels, runners[0].Name)) {
		t.Fatalf("runner 0 cannot claim pinned runs_on %v", got[0].RunsOn)
	}
	if runsOnCovered(got[0].RunsOn, append(runners[1].Labels, runners[1].Name)) {
		t.Fatalf("runner 1 should not claim job pinned to runner 0: %v", got[0].RunsOn)
	}
}

func TestPartitionByTimingAndAutoSplit(t *testing.T) {
	if got := splitWidthForEstimate(0, 8, 1, 90); got != 2 {
		t.Fatalf("splitWidthForEstimate(90s, avail=8) = %d, want 2", got)
	}
	if got := splitWidthForEstimate(0, 8, 1, 600); got != 8 {
		t.Fatalf("splitWidthForEstimate(600s, avail=8) = %d, want 8", got)
	}
	if got := splitWidthForEstimate(4, 2, 1, 30); got != 4 {
		t.Fatalf("explicit split width must win over duration estimate, got %d", got)
	}

	items := []string{"pkg/a", "pkg/b", "pkg/c", "pkg/d"}
	timings := map[string]float64{"pkg/a": 100, "pkg/b": 90, "pkg/c": 20, "pkg/d": 10}
	buckets := PartitionByTiming(items, timings, 2)
	if len(buckets) != 2 {
		t.Fatalf("buckets = %v", buckets)
	}
	sum := func(xs []string) float64 {
		var s float64
		for _, x := range xs {
			s += timings[x]
		}
		return s
	}
	if sum(buckets[0]) != 110 || sum(buckets[1]) != 110 {
		t.Fatalf("LPT imbalance: %v (sums %.0f / %.0f)", buckets, sum(buckets[0]), sum(buckets[1]))
	}
	// Hash fallback with zero timings must still cover all items deterministically.
	fb := PartitionByTiming(items, nil, 2)
	if len(fb[0])+len(fb[1]) != len(items) {
		t.Fatalf("hash fallback dropped items: %v", fb)
	}

	// isAutoSplittableSeed handles workflows.StepPlan structs and rejects unsafe/multi-line commands.
	pos := store.JobSeed{
		Key: "test", JobKey: "test", Name: "Test",
		Steps: []store.StepSeed{{Key: "s1", Name: "run", Spec: workflows.StepPlan{Run: "go test -count=1 ./..."}}},
	}
	if !isAutoSplittableSeed(pos) {
		t.Fatalf("expected simple go test StepPlan to be auto-splittable")
	}
	posVitest := store.JobSeed{
		Key: "web", JobKey: "web", Name: "Web",
		Steps: []store.StepSeed{{Key: "s1", Name: "run", Spec: &workflows.StepPlan{Run: "pnpm exec vitest run"}}},
	}
	if !isAutoSplittableSeed(posVitest) {
		t.Fatalf("expected vitest *StepPlan to be auto-splittable")
	}
	negs := []store.JobSeed{
		{Key: "multi", Steps: []store.StepSeed{{Spec: workflows.StepPlan{Run: "go test ./...\necho done"}}}},
		{Key: "compound", Steps: []store.StepSeed{{Spec: workflows.StepPlan{Run: "vitest run && echo ok"}}}},
		{Key: "sharded", Steps: []store.StepSeed{{Spec: workflows.StepPlan{Run: "playwright test --shard=1/2"}}}},
		{Key: "docker", NeedsDocker: true, Steps: []store.StepSeed{{Spec: workflows.StepPlan{Run: "go test ./..."}}}},
		{Key: "explicit", SplitN: 2, Steps: []store.StepSeed{{Spec: workflows.StepPlan{Run: "go test ./..."}}}},
	}
	for _, n := range negs {
		if isAutoSplittableSeed(n) {
			t.Errorf("seed %q must not be auto-splittable", n.Key)
		}
	}

	// applySmartProfiles computes class + reverse-DP DAG critical path safely even with a cycle.
	seeds := []store.JobSeed{
		{Key: "lint", JobKey: "lint", Steps: []store.StepSeed{{Name: "lint"}}},
		{Key: "build", JobKey: "build", Steps: []store.StepSeed{{Name: "build"}}},
		{Key: "e2e", JobKey: "e2e", Needs: []string{"build"}, Steps: []store.StepSeed{{Name: "e2e"}}},
	}
	medians := map[string]map[string]float64{
		"lint":  {"lint": 20},
		"build": {"build": 100},
		"e2e":   {"e2e": 240},
	}
	profiles := map[string]store.JobResourceProfile{
		"lint":  {CPUMilli: 500, MemBytes: 256 << 20, MedianDuration: 20},
		"build": {CPUMilli: 2000, MemBytes: 1536 << 20, MedianDuration: 100},
		"e2e":   {CPUMilli: 3000, MemBytes: 3 << 30, MedianDuration: 240},
	}
	applySmartProfiles(seeds, medians, profiles)
	if seeds[0].ResourceClass != "light" || seeds[1].ResourceClass != "medium" || seeds[2].ResourceClass != "heavy" {
		t.Fatalf("classes = (%s, %s, %s)", seeds[0].ResourceClass, seeds[1].ResourceClass, seeds[2].ResourceClass)
	}
	if seeds[1].CriticalPathSeconds != 340 || seeds[2].CriticalPathSeconds != 240 || seeds[0].CriticalPathSeconds != 20 {
		t.Fatalf("critical paths = (%.0f, %.0f, %.0f), want (20, 340, 240)",
			seeds[0].CriticalPathSeconds, seeds[1].CriticalPathSeconds, seeds[2].CriticalPathSeconds)
	}

	// seedUnmatchedWarning distinguishes host-executor trust mismatch from missing labels.
	hostRunner := []store.Runner{{Name: "win", Status: "online", Executor: "host", Labels: []string{"windows", "x64"}}}
	w1 := seedUnmatchedWarning(store.JobSeed{RunsOn: []string{"self-hosted", "windows", "x64"}}, "pull_request", hostRunner)
	if w1 == "" || w1[:16] != "unmatched_runner" {
		t.Fatalf("expected unmatched host trust warning, got %q", w1)
	}
	if w2 := seedUnmatchedWarning(store.JobSeed{RunsOn: []string{"self-hosted", "windows", "x64"}}, "trusted", hostRunner); w2 != "" {
		t.Fatalf("trusted job should match host runner, got %q", w2)
	}
}
