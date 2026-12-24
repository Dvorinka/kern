package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"
	"sort"
	"strings"

	"github.com/dvorinka/kern/internal/workflows"
)

// cmdOptimize scans the workflows under a directory and prints ranked
// suggestions for making CI faster and better fitted to this fleet — the
// agentic side of `kern lint`. Rules are conservative: only things the
// runner actually supports get suggested.
func (c *cli) cmdOptimize(args []string) error {
	if len(args) > 0 && args[0] == "--profile" {
		return c.cmdOptimizeProfile(context.Background(), args[1:])
	}
	dir := "."
	if len(args) > 0 {
		dir = args[0]
	}
	paths := findWorkflows(dir)
	if len(paths) == 0 {
		return fmt.Errorf("no workflows found under %s/.github/workflows", dir)
	}
	// Merge flag/env/config credentials; offline lint still works when no
	// server is configured — the fleet fetch below tolerates its error.
	_ = c.resolve()
	root := repoRootFor(dir)

	// fleet label inventory — a runs-on label no runner carries means the
	// job can never be claimed.
	fleet := map[string]bool{}
	var runnersResp struct {
		Runners []struct {
			Labels []string `json:"labels"`
			Status string   `json:"status"`
		} `json:"runners"`
	}
	if err := c.api().get(context.Background(), "/runners", nil, &runnersResp); err == nil {
		for _, r := range runnersResp.Runners {
			if r.Status != "online" {
				continue
			}
			for _, l := range r.Labels {
				fleet[l] = true
			}
		}
	}

	type suggestion struct {
		sev  string // high, med, low
		text string
	}
	var out []suggestion
	add := func(sev, format string, a ...any) {
		out = append(out, suggestion{sev, fmt.Sprintf(format, a...)})
	}

	for _, path := range paths {
		content, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		cc := workflows.Compiler{Resolve: makeResolver(root)}
		res, err := workflows.Compile(string(content), cc)
		if err != nil || res.Plan == nil {
			continue
		}
		short := path[strings.LastIndex(path, "/")+1:]
		isPR := false
		for _, e := range res.Events {
			if e == "pull_request" {
				isPR = true
			}
		}
		for _, j := range res.Plan.Jobs {
			// unclaimable: every label must exist on some online runner
			if len(fleet) > 0 {
				for _, l := range j.RunsOn {
					if !fleet[l] && !strings.Contains(l, "${{") {
						add("high", "%s: job %q wants label %q — no online runner carries it (job will wait forever)", short, j.JobID, l)
					}
				}
			}
			// priority: PR pipelines benefit most from queue-jumping
			if isPR && j.Priority == 0 {
				add("med", "%s: job %q has no priority — `priority: 60` under runs-on jumps the shared queue (kern extension, GitHub ignores it)", short, j.JobID)
			}
			// split: long serial test lanes parallelize for free
			if j.SplitN == 0 && !j.SplitAuto && len(j.Steps) >= 4 {
				names := strings.ToLower(j.Name + " " + j.JobID)
				if strings.Contains(names, "test") || strings.Contains(names, "e2e") {
					add("med", "%s: job %q (%d steps) is a serial test lane — `strategy: {split: N}` shards it across runners via KERN_SHARD", short, j.JobID, len(j.Steps))
				}
			}
			// services without health checks race the first step
			for _, svc := range j.Services {
				hasHealth := false
				for _, o := range svc.Options {
					if strings.HasPrefix(o, "--health-") {
						hasHealth = true
						break
					}
				}
				if !hasHealth {
					add("low", "%s: job %q service %q has no --health-* options in services.options — steps may race the service's first connection", short, j.JobID, svc.Name)
				}
			}
		}
	}

	sevOrder := map[string]int{"high": 0, "med": 1, "low": 2}
	sort.SliceStable(out, func(i, k int) bool { return sevOrder[out[i].sev] < sevOrder[out[k].sev] })
	if c.json {
		type jsonSuggestion struct {
			Severity string `json:"severity"`
			Text     string `json:"text"`
		}
		items := make([]jsonSuggestion, 0, len(out))
		for _, s := range out {
			items = append(items, jsonSuggestion{Severity: s.sev, Text: s.text})
		}
		printJSON(map[string]any{"suggestions": items})
		return nil
	}
	if len(out) == 0 {
		fmt.Println("no suggestions — the workflows already match the fleet well")
		return nil
	}
	for _, s := range out {
		fmt.Printf("[%s] %s\n", s.sev, s.text)
	}
	return nil
}

// cmdOptimizeProfile renders a run's critical-path waterfall and, with
// --flamegraph, a speedscope JSON the browser speedscope.app can open.
// Jobs carry queued_at/started_at/completed_at; needs edges rebuild the
// longest chain the same way the web gantt does. When the runner submitted
// per-phase timings (R4.5), the profile breaks exec into prepare vs run
// segments and prints right-sizing recommendations.
func (c *cli) cmdOptimizeProfile(ctx context.Context, args []string) error {
	opts, pos := parseFlags(args, "flamegraph")
	if len(pos) == 0 {
		return fmt.Errorf("kern optimize --profile <run-id> [--flamegraph out.json]")
	}
	var out runDetail
	if err := c.api().get(ctx, "/runs/"+pos[0], nil, &out); err != nil {
		return err
	}
	jobs := out.Jobs
	if len(jobs) == 0 {
		return fmt.Errorf("run %s has no jobs", pos[0])
	}
	t0 := jobs[0].QueuedAt
	for _, j := range jobs {
		if j.QueuedAt != nil && (t0 == nil || j.QueuedAt.Before(*t0)) {
			t0 = j.QueuedAt
		}
	}
	if t0 == nil {
		return fmt.Errorf("run has no queued_at timestamps")
	}
	span := func(a, b *time.Time) time.Duration {
		if a == nil || b == nil {
			return 0
		}
		return b.Sub(*a)
	}

	// Parse per-phase timings from job metrics (R4.5). Absent on runners
	// predating phase instrumentation; the profile falls back to timestamps.
	type phaseData struct {
		queue, pull, checkout, services, cache, exec, total int64
		has                                                  bool
	}
	phasesOf := func(j job) phaseData {
		var p phaseData
		if len(j.Metrics) == 0 {
			return p
		}
		var doc struct {
			Phases struct {
				QueueMs        int64 `json:"queue_ms"`
				ImagePullMs    int64 `json:"image_pull_ms"`
				CheckoutMs     int64 `json:"checkout_ms"`
				ServicesMs     int64 `json:"services_ms"`
				CacheRestoreMs int64 `json:"cache_restore_ms"`
				ExecMs         int64 `json:"exec_ms"`
				TotalMs        int64 `json:"total_ms"`
			} `json:"phases"`
			CPUPeakPct   float64 `json:"cpu_pct_peak"`
			MemPeakBytes int64   `json:"mem_bytes_peak"`
		}
		if err := json.Unmarshal(j.Metrics, &doc); err != nil {
			return p
		}
		p.queue = doc.Phases.QueueMs
		p.pull = doc.Phases.ImagePullMs
		p.checkout = doc.Phases.CheckoutMs
		p.services = doc.Phases.ServicesMs
		p.cache = doc.Phases.CacheRestoreMs
		p.exec = doc.Phases.ExecMs
		p.total = doc.Phases.TotalMs
		p.has = p.total > 0 || p.exec > 0
		return p
	}

	fmt.Printf("%-28s %8s %8s %8s %8s  %s\n", "job", "queue", "prepare", "exec", "end", "note")
	depIdx := map[string]int{}
	for i, j := range jobs {
		depIdx[j.JobKey], depIdx[j.Name], depIdx[j.Key] = i, i, i
	}
	// longest needs-chain by finish time — the critical path.
	memo := map[int]struct {
		t time.Duration
		n []int
	}{}
	var chain func(i int) (time.Duration, []int)
	chain = func(i int) (time.Duration, []int) {
		if hit, ok := memo[i]; ok {
			return hit.t, hit.n
		}
		memo[i] = struct {
			t time.Duration
			n []int
		}{}
		var bestT time.Duration
		var bestN []int
		for _, k := range jobs[i].Needs {
			d, ok := depIdx[k]
			if !ok || d == i {
				continue
			}
			ct, cn := chain(d)
			if ct > bestT {
				bestT, bestN = ct, cn
			}
		}
		j := jobs[i]
		end := j.CompletedAt
		if end == nil {
			end = j.StartedAt
		}
		var dur time.Duration
		if j.QueuedAt != nil && end != nil {
			dur = end.Sub(*j.QueuedAt)
		}
		r := struct {
			t time.Duration
			n []int
		}{bestT + dur, append(append([]int{}, bestN...), i)}
		memo[i] = r
		return r.t, r.n
	}
	critSet := map[int]bool{}
	bi, bt := -1, time.Duration(0)
	for i := range jobs {
		if ct, _ := chain(i); ct > bt {
			bi, bt = i, ct
		}
	}
	if bi >= 0 {
		_, path := chain(bi)
		for _, i := range path {
			critSet[i] = true
		}
	}
	var totalWait, totalExec time.Duration
	var recommendations []string
	for i, j := range jobs {
		wait := span(j.QueuedAt, j.StartedAt)
		execDur := span(j.StartedAt, j.CompletedAt)
		totalWait += wait
		totalExec += execDur
		p := phasesOf(j)
		// Prepare = everything between start and exec when phases exist.
		prepare := execDur
		execSegment := execDur
		if p.has {
			prepareMs := p.pull + p.checkout + p.services + p.cache
			prepare = time.Duration(prepareMs) * time.Millisecond
			execSegment = time.Duration(p.exec) * time.Millisecond
		}
		end := "-"
		if j.CompletedAt != nil && j.QueuedAt != nil {
			end = fmtDur(j.CompletedAt.Sub(*t0))
		}
		note := ""
		if critSet[i] {
			note = "critical path"
		}
		if j.Conclusion == "failure" {
			note = strings.TrimSpace(note + " FAILED")
		}
		fmt.Printf("%-28s %8s %8s %8s %8s  %s\n",
			trunc(j.Name, 28), fmtDur(wait), fmtDur(prepare), fmtDur(execSegment), end, note)

		// Right-sizing recommendations from phase + resource data (R4.5).
		if p.has {
			// Image pull dominating exec: suggest a warmer base image.
			if p.pull > 0 && p.exec > 0 && p.pull > p.exec/2 {
				recommendations = append(recommendations, fmt.Sprintf(
					"%s: image pull (%s) exceeds half of exec (%s) — use a pre-warmed runner pool or a smaller base image",
					trunc(j.Name, 28), fmtDur(time.Duration(p.pull)*time.Millisecond), fmtDur(time.Duration(p.exec)*time.Millisecond)))
			}
			// No cache restore recorded on a test/build job: suggest actions/cache.
			if p.cache == 0 && p.exec > 30_000 {
				lower := strings.ToLower(j.Name + " " + j.JobKey)
				if strings.Contains(lower, "test") || strings.Contains(lower, "build") {
					recommendations = append(recommendations, fmt.Sprintf(
						"%s: no cache restore recorded on a %s job — add actions/cache for dependencies to cut exec time",
						trunc(j.Name, 28), j.Name))
				}
			}
			// Queue wait dominating: suggest priority or more runners.
			if wait > 5*time.Minute && wait > execDur {
				recommendations = append(recommendations, fmt.Sprintf(
					"%s: queue wait (%s) exceeds exec (%s) — raise job priority or add runner capacity for label %v",
					trunc(j.Name, 28), fmtDur(wait), fmtDur(execDur), j.RunsOn))
			}
		}
		// Memory right-sizing from metrics peak.
		var memDoc struct {
			MemPeakBytes int64   `json:"mem_bytes_peak"`
			CPUPeakPct   float64 `json:"cpu_pct_peak"`
		}
		if len(j.Metrics) > 0 && json.Unmarshal(j.Metrics, &memDoc) == nil {
			if memDoc.MemPeakBytes > 0 && memDoc.MemPeakBytes < 512*1024*1024 {
				recommendations = append(recommendations, fmt.Sprintf(
					"%s: memory peak %.0f MiB is low — set KERN_JOB_MEMORY=512m to reduce over-provisioning",
					trunc(j.Name, 28), float64(memDoc.MemPeakBytes)/(1024*1024)))
			}
			if memDoc.CPUPeakPct > 0 && memDoc.CPUPeakPct < 25 {
				recommendations = append(recommendations, fmt.Sprintf(
					"%s: CPU peak %.0f%% is low — set KERN_JOB_CPUS=1 to reduce over-provisioning",
					trunc(j.Name, 28), memDoc.CPUPeakPct))
			}
		}
	}
	if len(critSet) > 0 {
		var names []string
		for i := range critSet {
			names = append(names, jobs[i].Name)
		}
		sort.Strings(names)
		fmt.Printf("critical path: %s\n", strings.Join(names, " → "))
	}
	if len(recommendations) > 0 {
		fmt.Println("\nright-sizing recommendations:")
		seen := map[string]bool{}
		for _, r := range recommendations {
			if seen[r] {
				continue
			}
			seen[r] = true
			fmt.Printf("  - %s\n", r)
		}
	}
	if fg := opts["flamegraph"]; fg != "" {
		return writeSpeedscope(fg, out.Run.WorkflowName+" #"+itoa(out.Run.RunNumber), jobs, *t0)
	}
	return nil
}

// writeSpeedscope emits a speedscope "evented" profile: each job is a frame
// opened at queued_at and closed at completed_at, so queue wait shows inside
// the job's span. When per-phase timings are present (R4.5), prepare phases
// (image pull, checkout, services, cache restore) appear as child frames
// nested inside the job's exec span.
func writeSpeedscope(path, name string, jobs []job, t0 time.Time) error {
	type frame struct{ Name string }
	var frames []frame
	frameIdx := map[string]int{}
	addFrame := func(name string) int {
		if i, ok := frameIdx[name]; ok {
			return i
		}
		i := len(frames)
		frames = append(frames, frame{Name: name})
		frameIdx[name] = i
		return i
	}
	type event struct {
		Type  string  `json:"type"`
		At    float64 `json:"at"`
		Frame int     `json:"frame"`
	}
	var evs []event
	end := 0.0
	for _, j := range jobs {
		jobFrame := addFrame(j.Name + " (" + j.Status + ")")
		if j.QueuedAt != nil {
			evs = append(evs, event{"O", j.QueuedAt.Sub(t0).Seconds(), jobFrame})
		}
		cl := j.CompletedAt
		if cl == nil {
			cl = j.StartedAt
		}
		// Phase sub-frames inside the exec span (R4.5).
		if len(j.Metrics) > 0 && j.StartedAt != nil {
			var doc struct {
				Phases struct {
					ImagePullMs    int64 `json:"image_pull_ms"`
					CheckoutMs     int64 `json:"checkout_ms"`
					ServicesMs     int64 `json:"services_ms"`
					CacheRestoreMs int64 `json:"cache_restore_ms"`
					ExecMs         int64 `json:"exec_ms"`
				} `json:"phases"`
			}
			if json.Unmarshal(j.Metrics, &doc) == nil {
				cursor := *j.StartedAt
				phaseFrames := []struct {
					name string
					ms   int64
				}{
					{"checkout", doc.Phases.CheckoutMs},
					{"image_pull", doc.Phases.ImagePullMs},
					{"services", doc.Phases.ServicesMs},
					{"cache_restore", doc.Phases.CacheRestoreMs},
					{"exec", doc.Phases.ExecMs},
				}
				for _, pf := range phaseFrames {
					if pf.ms <= 0 {
						continue
					}
					fn := addFrame(j.Name + " / " + pf.name)
					open := cursor.Sub(t0).Seconds()
					cursor = cursor.Add(time.Duration(pf.ms) * time.Millisecond)
					close := cursor.Sub(t0).Seconds()
					evs = append(evs, event{"O", open, fn})
					evs = append(evs, event{"C", close, fn})
				}
			}
		}
		if cl != nil {
			at := cl.Sub(t0).Seconds()
			evs = append(evs, event{"C", at, jobFrame})
			if at > end {
				end = at
			}
		}
	}
	profile := map[string]any{
		"$schema": "https://www.speedscope.app/file-format-schema.json",
		"shared":  map[string]any{"frames": frames},
		"profiles": []any{map[string]any{
			"type": "evented", "name": name, "unit": "seconds",
			"startValue": 0, "endValue": end, "events": evs,
		}},
	}
	data, err := json.MarshalIndent(profile, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return err
	}
	fmt.Printf("flamegraph: %s (open in https://www.speedscope.app)\n", path)
	return nil
}

func fmtDur(d time.Duration) string {
	if d <= 0 {
		return "-"
	}
	if d < time.Minute {
		return fmt.Sprintf("%.0fs", d.Seconds())
	}
	return fmt.Sprintf("%.0fm%02ds", d.Minutes(), int(d.Seconds())%60)
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

func itoa(i int) string { return fmt.Sprintf("%d", i) }
