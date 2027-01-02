package runner

import (
	"hash/fnv"
	"sort"
	"strconv"
	"strings"
)

// isSingleSimpleCommand rejects multi-line scripts, shell control structures,
// and commands that already reference KERN_SHARD or --shard.
func isSingleSimpleCommand(cmd string) bool {
	trim := strings.TrimSpace(cmd)
	if trim == "" || strings.ContainsAny(trim, "\n\r;") {
		return false
	}
	lower := strings.ToLower(trim)
	if strings.Contains(lower, "kern_shard") || strings.Contains(lower, "--shard") {
		return false
	}
	for _, op := range []string{"&&", "||", "|", "`", "$(", ">", "<"} {
		if strings.Contains(trim, op) {
			return false
		}
	}
	return true
}

// isAutoSplittableCommand reports whether a single command can be safely
// auto-sharded by KERN when auto_split=on is explicitly enabled on a project.
func isAutoSplittableCommand(cmd string) bool {
	if !isSingleSimpleCommand(cmd) {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(cmd))
	switch {
	case strings.Contains(lower, "vitest run"):
		return true
	case strings.Contains(lower, "playwright test"):
		return true
	case strings.HasPrefix(lower, "go test ") && strings.Contains(cmd, "./..."):
		return true
	default:
		return false
	}
}

// partitionPackagesLPT assigns Go packages deterministically to shards using
// longest-processing-time-first when timing weights are present, or stable
// FNV hash bucketing otherwise.
func partitionPackagesLPT(pkgs []string, timings map[string]float64, shards int) [][]string {
	if shards < 1 {
		shards = 1
	}
	out := make([][]string, shards)
	if len(pkgs) == 0 {
		return out
	}
	hasWeights := false
	for _, p := range pkgs {
		if timings[p] > 0 {
			hasWeights = true
			break
		}
	}
	if !hasWeights {
		sorted := append([]string(nil), pkgs...)
		sort.Strings(sorted)
		for _, p := range sorted {
			h := fnv.New32a()
			_, _ = h.Write([]byte(p))
			idx := int(h.Sum32() % uint32(shards))
			out[idx] = append(out[idx], p)
		}
		return out
	}
	type weighted struct {
		pkg string
		dur float64
	}
	items := make([]weighted, 0, len(pkgs))
	for _, p := range pkgs {
		items = append(items, weighted{pkg: p, dur: timings[p]})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].dur != items[j].dur {
			return items[i].dur > items[j].dur
		}
		return items[i].pkg < items[j].pkg
	})
	loads := make([]float64, shards)
	for _, it := range items {
		minIdx := 0
		for i := 1; i < shards; i++ {
			if loads[i] < loads[minIdx] {
				minIdx = i
			}
		}
		out[minIdx] = append(out[minIdx], it.pkg)
		loads[minIdx] += it.dur
	}
	for i := range out {
		sort.Strings(out[i])
	}
	return out
}

// rewriteAutoSplitCommand appends --shard=K/N for single-command vitest or
// playwright invocations, or replaces ./... with the shard's Go package slice.
// Returns (rewritten, note, changed). Never mutates commands when shard/total
// are invalid, already sharded, or multi-line scripts.
func rewriteAutoSplitCommand(cmd string, shard, total int, listGoPkgs func() ([]string, error), timings map[string]float64) (string, string, bool) {
	if shard < 1 || total < 2 || shard > total {
		return cmd, "", false
	}
	if !isAutoSplittableCommand(cmd) {
		return cmd, "", false
	}
	trim := strings.TrimSpace(cmd)
	lower := strings.ToLower(trim)
	shardSpec := strconv.Itoa(shard) + "/" + strconv.Itoa(total)
	if strings.Contains(lower, "vitest run") || strings.Contains(lower, "playwright test") {
		return trim + " --shard=" + shardSpec,
			"KERN: auto-split shard " + shardSpec + " (--shard=" + shardSpec + ")", true
	}
	if strings.HasPrefix(lower, "go test ") && strings.Contains(trim, "./...") && listGoPkgs != nil {
		pkgs, err := listGoPkgs()
		if err != nil || len(pkgs) == 0 {
			return cmd, "", false
		}
		buckets := partitionPackagesLPT(pkgs, timings, total)
		mine := buckets[shard-1]
		if len(mine) == 0 {
			return "true", "KERN: auto-split shard " + shardSpec + " (0 packages assigned)", true
		}
		rewritten := strings.Replace(trim, "./...", strings.Join(mine, " "), 1)
		return rewritten, "KERN: auto-split shard " + shardSpec + " (" + strconv.Itoa(len(mine)) + "/" + strconv.Itoa(len(pkgs)) + " packages)", true
	}
	return cmd, "", false
}
