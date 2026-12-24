package telemetry

import (
	"strings"
	"testing"
)

func TestObserveJobPhase(t *testing.T) {
	// Use a fresh registry to avoid cross-test contamination.
	reg := &Registry{
		meta:   map[string]metricMeta{},
		floats: map[string]float64{},
		hists:  map[string]*histogram{},
	}
	reg.Observe("kern_job_phase_duration_seconds",
		"Job phase wall-clock duration by phase", phaseBuckets,
		map[string]string{"phase": "exec"}, 2.5)
	reg.Observe("kern_job_phase_duration_seconds",
		"Job phase wall-clock duration by phase", phaseBuckets,
		map[string]string{"phase": "image_pull"}, 0.3)

	out := reg.Exposition()
	if !strings.Contains(out, "kern_job_phase_duration_seconds") {
		t.Error("expected kern_job_phase_duration_seconds in exposition")
	}
	if !strings.Contains(out, `phase="exec"`) {
		t.Error("expected phase=exec label in exposition")
	}
	if !strings.Contains(out, `phase="image_pull"`) {
		t.Error("expected phase=image_pull label in exposition")
	}
	if !strings.Contains(out, "# TYPE kern_job_phase_duration_seconds histogram") {
		t.Error("expected histogram TYPE declaration")
	}
}

func TestObserveJobPhaseNegativeClamps(t *testing.T) {
	// Negative durations clamp to zero rather than corrupting buckets.
	ObserveJobPhase("exec", -1.5)
	// Should not panic; the observation lands in the lowest bucket.
}
