package orchestrator

import (
	"context"
	"fmt"
	"hash/fnv"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/dvorinka/kern/internal/store"
	"github.com/dvorinka/kern/internal/workflows"
)

const (
	maxSplitExplicit = 32
	maxSplitAuto     = 16
	maxSplitJobs     = 256
)

// splitWidth chooses how many copies one matrix member becomes.
// requested > 0 is an explicit count. requested <= 0 sizes from available CPUs.
// siblings is the matrix width; the product stays within maxSplitJobs.
func splitWidth(requested, available, siblings int) int {
	return splitWidthForEstimate(requested, available, siblings, 0)
}

// splitWidthForEstimate caps auto-split width by estimated duration (roughly
// 1 shard per 60s of work) when estSeconds > 0 so short jobs do not pay
// redundant checkout overhead.
func splitWidthForEstimate(requested, available, siblings int, estSeconds float64) int {
	n := requested
	if requested <= 0 {
		n = available
		if estSeconds > 0 {
			durCap := int(math.Ceil(estSeconds / 60.0))
			if durCap < 1 {
				durCap = 1
			}
			if durCap < n {
				n = durCap
			}
		}
		if n < 1 {
			n = 1
		}
		if n > maxSplitAuto {
			n = maxSplitAuto
		}
	} else {
		if n > maxSplitExplicit {
			n = maxSplitExplicit
		}
	}
	if siblings < 1 {
		siblings = 1
	}
	if limit := maxSplitJobs / siblings; n > limit {
		n = limit
	}
	if n < 1 {
		n = 1
	}
	return n
}

// PartitionByTiming assigns items to shards using Longest-Processing-Time-first
// greedy packing when timings are present, falling back to stable FNV hash
// buckets when no weights exist.
func PartitionByTiming(items []string, timings map[string]float64, shards int) [][]string {
	if shards < 1 {
		shards = 1
	}
	out := make([][]string, shards)
	if len(items) == 0 {
		return out
	}
	hasWeights := false
	for _, it := range items {
		if timings[it] > 0 {
			hasWeights = true
			break
		}
	}
	if !hasWeights {
		sorted := append([]string(nil), items...)
		sort.Strings(sorted)
		for _, it := range sorted {
			h := fnv.New32a()
			_, _ = h.Write([]byte(it))
			idx := int(h.Sum32() % uint32(shards))
			out[idx] = append(out[idx], it)
		}
		return out
	}
	type weighted struct {
		item string
		dur  float64
	}
	list := make([]weighted, 0, len(items))
	for _, it := range items {
		list = append(list, weighted{item: it, dur: timings[it]})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].dur != list[j].dur {
			return list[i].dur > list[j].dur
		}
		return list[i].item < list[j].item
	})
	loads := make([]float64, shards)
	for _, w := range list {
		light := 0
		for i := 1; i < shards; i++ {
			if loads[i] < loads[light] {
				light = i
			}
		}
		out[light] = append(out[light], w.item)
		loads[light] += w.dur
	}
	for i := range out {
		sort.Strings(out[i])
	}
	return out
}

// isAutoSplittableSeed reports whether a job without an explicit strategy.split
// is eligible for opt-in auto_split=on (no docker/services, single simple
// vitest/playwright/go test command).
func isAutoSplittableSeed(s store.JobSeed) bool {
	if s.SplitN != 0 || s.SplitAuto || s.NeedsDocker || len(s.Services) > 0 {
		return false
	}
	count := 0
	for _, st := range s.Steps {
		var runStr string
		switch sp := st.Spec.(type) {
		case workflows.StepPlan:
			runStr = sp.Run
		case *workflows.StepPlan:
			if sp != nil {
				runStr = sp.Run
			}
		case map[string]any:
			runStr, _ = sp["run"].(string)
		default:
			continue
		}
		trim := strings.TrimSpace(runStr)
		if trim == "" || strings.ContainsAny(trim, "\n\r;") {
			continue
		}
		lower := strings.ToLower(trim)
		if strings.Contains(lower, "kern_shard") || strings.Contains(lower, "--shard") {
			continue
		}
		blocked := false
		for _, op := range []string{"&&", "||", "|", "`", "$(", ">", "<"} {
			if strings.Contains(trim, op) {
				blocked = true
				break
			}
		}
		if blocked {
			continue
		}
		if strings.Contains(lower, "vitest run") ||
			strings.Contains(lower, "playwright test") ||
			(strings.HasPrefix(lower, "go test ") && strings.Contains(trim, "./...")) {
			count++
		}
	}
	return count == 1
}

// expandSplits turns each opted-in seed into N jobs that share JobKey.
// Width 1 leaves the seed alone. width reports an error from fleet lookup.
// shortcut: shards are whole jobs with their own checkout. The script must
// partition on KERN_SHARD; KERN does not rewrite commands or share a workspace.
func expandSplits(seeds []store.JobSeed, width func(store.JobSeed, int) (int, error)) ([]store.JobSeed, error) {
	counts := map[string]int{}
	for _, s := range seeds {
		counts[s.JobKey]++
	}
	out := make([]store.JobSeed, 0, len(seeds))
	for _, s := range seeds {
		if s.SplitN == 0 && !s.SplitAuto {
			out = append(out, s)
			continue
		}
		n, err := width(s, counts[s.JobKey])
		if err != nil {
			return nil, err
		}
		s.SplitN, s.SplitAuto = 0, false
		if n < 2 {
			out = append(out, s)
			continue
		}
		for i := 1; i <= n; i++ {
			shard := s
			shard.Key = s.Key + " (shard " + strconv.Itoa(i) + "/" + strconv.Itoa(n) + ")"
			shard.Name = s.Name + " (shard " + strconv.Itoa(i) + "/" + strconv.Itoa(n) + ")"
			shard.Matrix = copyAny(s.Matrix)
			shard.Matrix["shard"] = i
			shard.Env = copyEnv(s.Env)
			shard.Env["KERN_SHARD"] = strconv.Itoa(i)
			shard.Env["KERN_SHARD_INDEX"] = strconv.Itoa(i - 1)
			shard.Env["KERN_SHARDS"] = strconv.Itoa(n)
			shard.Env["KERN_SHARD_TOTAL"] = strconv.Itoa(n)
			shard.Steps = append([]store.StepSeed(nil), s.Steps...)
			out = append(out, shard)
		}
	}
	return out, nil
}

func copyAny(in map[string]any) map[string]any {
	out := make(map[string]any, len(in)+1)
	for k, v := range in {
		out[k] = v
	}
	return out
}

// expandRunSplits fans opted-in jobs across the fleet. auto reads live runner
// CPUs, which compile time does not know. Run-level overrideN/overrideAuto apply
// to jobs that did not declare an explicit workflow split.
func (o *Orchestrator) expandRunSplits(ctx context.Context, projectID uuid.UUID, seeds []store.JobSeed, overrideN int, overrideAuto bool) ([]store.JobSeed, error) {
	if overrideN > 1 || overrideAuto {
		patched := make([]store.JobSeed, len(seeds))
		copy(patched, seeds)
		for i := range patched {
			if patched[i].SplitN == 0 && !patched[i].SplitAuto {
				if overrideAuto {
					patched[i].SplitAuto = true
				} else if overrideN > 1 {
					patched[i].SplitN = overrideN
				}
			}
		}
		seeds = patched
	}
	autoSplitOpt := false
	if raw, err := o.Store.ProjectSettings(ctx, projectID); err == nil {
		if strings.Contains(string(raw), `"auto_split":"on"`) || strings.Contains(string(raw), `"auto_split": "on"`) {
			autoSplitOpt = true
		}
	}
	if autoSplitOpt {
		patched := make([]store.JobSeed, len(seeds))
		copy(patched, seeds)
		for i := range patched {
			if patched[i].CriticalPathSeconds >= 120 && isAutoSplittableSeed(patched[i]) {
				patched[i].SplitAuto = true
				patched[i].Env = copyEnv(patched[i].Env)
				patched[i].Env["KERN_AUTO_SPLIT"] = "1"
			}
		}
		seeds = patched
	}
	auto := false
	for _, s := range seeds {
		if s.SplitAuto {
			auto = true
			break
		}
	}
	var orgID uuid.UUID
	if auto {
		proj, err := o.Store.ProjectByID(ctx, projectID)
		if err != nil {
			return nil, err
		}
		orgID = proj.OrgID
	}
	cache := map[string]int{}
	return expandSplits(seeds, func(s store.JobSeed, siblings int) (int, error) {
		available := 0
		requested := s.SplitN
		if s.SplitAuto {
			requested = 0
			key := strings.Join(s.RunsOn, "\x00")
			if n, ok := cache[key]; ok {
				available = n
			} else {
				n, err := o.Store.FleetSlots(ctx, orgID, s.RunsOn)
				if err != nil {
					return 0, fmt.Errorf("fleet slots: %w", err)
				}
				cache[key] = n
				available = n
			}
			if s.Env["KERN_AUTO_SPLIT"] == "1" && available > 4 {
				available = 4
			}
		}
		var est float64
		if s.CriticalPathSeconds > 0 {
			est = s.CriticalPathSeconds
		}
		return splitWidthForEstimate(requested, available, siblings, est), nil
	})
}

// expandEachRunner fans every seed into one copy per online, non-draining
// runner whose labels cover its runs-on, pinning each copy by the runner's
// name label — prime/cache-warming runs warm the whole fleet in one trigger.
// runnerNames, when set, limits the fan-out (auto-prime pins just the freshly
// registered runner). A runner whose stored labels predate name-labels gets
// an unpinned copy — best effort during rollout. A seed no online runner
// matches stays unpinned so it can queue for runners that come up later.
func (o *Orchestrator) expandEachRunner(ctx context.Context, projectID uuid.UUID, seeds []store.JobSeed, runnerNames []string) ([]store.JobSeed, error) {
	proj, err := o.Store.ProjectByID(ctx, projectID)
	if err != nil {
		return nil, err
	}
	runners, err := o.Store.Runners(ctx, proj.OrgID)
	if err != nil {
		return nil, err
	}
	only := map[string]bool{}
	for _, n := range runnerNames {
		only[n] = true
	}
	var online []store.Runner
	for _, r := range runners {
		if r.Status != "online" || r.Draining {
			continue
		}
		if len(only) > 0 && !only[r.Name] {
			continue
		}
		online = append(online, r)
	}
	return expandSeedsForRunners(seeds, online)
}

func expandSeedsForRunners(seeds []store.JobSeed, online []store.Runner) ([]store.JobSeed, error) {
	out := make([]store.JobSeed, 0, len(seeds))
	for _, s := range seeds {
		matched := false
		for _, r := range online {
			effLabels := append(append([]string{}, r.Labels...), r.Name)
			if !runsOnCovered(s.RunsOn, effLabels) {
				continue
			}
			matched = true
			c := s
			c.RunsOn = appendUniqueLabel(s.RunsOn, r.Name)
			c.Key = s.Key + " @ " + r.Name
			c.Name = s.Name + " @ " + r.Name
			c.Env = copyEnv(s.Env)
			c.Steps = append([]store.StepSeed(nil), s.Steps...)
			out = append(out, c)
		}
		if !matched {
			out = append(out, s)
		}
	}
	if len(out) > maxSplitJobs {
		return nil, fmt.Errorf("each-runner expansion would create %d jobs (max %d)", len(out), maxSplitJobs)
	}
	return out, nil
}

func appendUniqueLabel(in []string, label string) []string {
	out := make([]string, 0, len(in)+1)
	seen := false
	for _, v := range in {
		out = append(out, v)
		if v == label {
			seen = true
		}
	}
	if !seen && label != "" {
		out = append(out, label)
	}
	return out
}

// runsOnCovered reports whether a runner's advertised labels satisfy a job's
// runs-on set — the Go mirror of the claim query's
// `j.runs_on <@ (labels || '{self-hosted,kern}')`.
func runsOnCovered(runsOn, labels []string) bool {
	have := map[string]bool{"self-hosted": true, "kern": true}
	for _, l := range labels {
		have[l] = true
	}
	for _, l := range runsOn {
		if !have[l] {
			return false
		}
	}
	return true
}

func copyEnv(in map[string]string) map[string]string {
	out := make(map[string]string, len(in)+2)
	for k, v := range in {
		out[k] = v
	}
	return out
}
