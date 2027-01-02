package orchestrator

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/store"
)

// classifyJobResource classifies one job as light, medium, or heavy based on
// container requirements, historical P90 resource peaks, and expected runtime.
// Brand-new jobs with no history default safely to "medium".
func classifyJobResource(seed store.JobSeed, prof store.JobResourceProfile, estSeconds float64) string {
	if seed.NeedsDocker || len(seed.Services) > 0 {
		return "heavy"
	}
	if prof.CPUMilli >= 2500 || prof.MemBytes >= 2<<30 || estSeconds >= 300 {
		return "heavy"
	}
	if estSeconds > 0 && estSeconds <= 90 &&
		prof.CPUMilli > 0 && prof.CPUMilli <= 1200 &&
		prof.MemBytes > 0 && prof.MemBytes <= 1<<30 {
		return "light"
	}
	return "medium"
}

// applySmartProfiles computes historical resource estimates, resource class,
// and DAG critical-path durations (cycle-safe reverse DP) across all seeds.
func applySmartProfiles(seeds []store.JobSeed, medians map[string]map[string]float64, profiles map[string]store.JobResourceProfile) {
	if len(seeds) == 0 {
		return
	}
	durByKey := make(map[string]float64, len(seeds))
	dependents := make(map[string][]string, len(seeds))
	for i := range seeds {
		s := &seeds[i]
		var stepEst float64
		for _, st := range s.Steps {
			stepEst += medians[s.JobKey][st.Name]
		}
		prof := profiles[s.JobKey]
		est := stepEst
		if prof.MedianDuration > est {
			est = prof.MedianDuration
		}
		if est > durByKey[s.JobKey] {
			durByKey[s.JobKey] = est
		}
		s.EstCPUMilli = prof.CPUMilli
		s.EstMemBytes = prof.MemBytes
		s.ResourceClass = classifyJobResource(*s, prof, est)
		for _, need := range s.Needs {
			dependents[need] = append(dependents[need], s.JobKey)
		}
	}
	memo := make(map[string]float64, len(durByKey))
	visiting := make(map[string]bool, len(durByKey))
	var cp func(key string) float64
	cp = func(key string) float64 {
		if v, ok := memo[key]; ok {
			return v
		}
		if visiting[key] {
			return durByKey[key]
		}
		visiting[key] = true
		var maxChild float64
		for _, dep := range dependents[key] {
			if c := cp(dep); c > maxChild {
				maxChild = c
			}
		}
		delete(visiting, key)
		total := durByKey[key] + maxChild
		memo[key] = total
		return total
	}
	for i := range seeds {
		seeds[i].CriticalPathSeconds = cp(seeds[i].JobKey)
	}
}

// seedUnmatchedWarning checks whether a newly seeded job matches any online,
// non-draining eligible runner right now and returns an actionable warning.
func seedUnmatchedWarning(seed store.JobSeed, trustLevel string, runners []store.Runner) string {
	hostBlocked := false
	var draining []string
	untrusted := trustLevel == "fork" || trustLevel == "pull_request"
	for _, r := range runners {
		if r.Status != "online" {
			continue
		}
		eff := append(append([]string(nil), r.Labels...), r.Name)
		if !runsOnCovered(seed.RunsOn, eff) {
			continue
		}
		if r.Executor == "host" && untrusted {
			hostBlocked = true
			continue
		}
		if r.Draining {
			label := r.Name
			if r.DrainReason != "" {
				label += "(" + r.DrainReason + ")"
			}
			draining = append(draining, label)
			continue
		}
		return ""
	}
	if hostBlocked {
		return "unmatched_runner: matching runners use host executor which cannot run untrusted pull_request/fork jobs (enable pr_trust or add a docker runner)"
	}
	if len(draining) > 0 {
		return "unmatched_runner: matching runner(s) draining [" + strings.Join(draining, ", ") +
			"] — undrain with `kern runners undrain <name>` (or `--label`/`--all`)"
	}
	return "unmatched_runner: no online eligible runner matches runs-on [" + strings.Join(seed.RunsOn, ", ") + "]"
}

func (o *Orchestrator) applyRunSmartProfiles(ctx context.Context, projectID, workflowID uuid.UUID, trustLevel string, seeds []store.JobSeed) {
	if len(seeds) == 0 {
		return
	}
	medians, _ := o.Store.StepMedians(ctx, workflowID)
	profiles, _ := o.Store.JobResourceProfiles(ctx, workflowID)
	applySmartProfiles(seeds, medians, profiles)
	if proj, err := o.Store.ProjectByID(ctx, projectID); err == nil {
		if runners, rerr := o.Store.Runners(ctx, proj.OrgID); rerr == nil && len(runners) > 0 {
			for i := range seeds {
				if w := seedUnmatchedWarning(seeds[i], trustLevel, runners); w != "" {
					o.Log.Warn("job queued with no matching eligible runner",
						zap.String("project_id", projectID.String()),
						zap.String("job", seeds[i].Key),
						zap.String("warning", w))
				}
			}
		}
	}
}
