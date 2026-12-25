package runner

import (
	"encoding/json"
	"testing"
	"time"
)

func TestPhaseTimerStartStop(t *testing.T) {
	timer := newPhaseTimer()

	timer.start("checkout")
	time.Sleep(5 * time.Millisecond)
	timer.stop("checkout")

	timer.start("image_pull")
	time.Sleep(5 * time.Millisecond)
	timer.stop("image_pull")

	snap := timer.snapshot()
	if snap.CheckoutMs <= 0 {
		t.Errorf("expected checkout_ms > 0, got %d", snap.CheckoutMs)
	}
	if snap.ImagePullMs <= 0 {
		t.Errorf("expected image_pull_ms > 0, got %d", snap.ImagePullMs)
	}
}

func TestPhaseTimerStopWithoutStart(t *testing.T) {
	timer := newPhaseTimer()
	// Stop without start must be a no-op, not a panic.
	timer.stop("checkout")
	snap := timer.snapshot()
	if snap.CheckoutMs != 0 {
		t.Errorf("expected checkout_ms == 0 after unmatched stop, got %d", snap.CheckoutMs)
	}
}

func TestPhaseTimerSet(t *testing.T) {
	timer := newPhaseTimer()
	timer.set("queue", 1500)
	timer.set("total", 45000)
	// Negative values clamp to zero.
	timer.set("queue", -100)

	snap := timer.snapshot()
	if snap.QueueMs != 0 {
		t.Errorf("expected queue_ms clamped to 0, got %d", snap.QueueMs)
	}
	if snap.TotalMs != 45000 {
		t.Errorf("expected total_ms == 45000, got %d", snap.TotalMs)
	}
}

func TestPhaseTimerAccumulates(t *testing.T) {
	timer := newPhaseTimer()
	// Multiple start/stop cycles for the same phase accumulate.
	timer.start("exec")
	time.Sleep(2 * time.Millisecond)
	timer.stop("exec")
	timer.start("exec")
	time.Sleep(2 * time.Millisecond)
	timer.stop("exec")

	snap := timer.snapshot()
	if snap.ExecMs < 4 {
		t.Errorf("expected exec_ms >= 4 after two cycles, got %d", snap.ExecMs)
	}
}

func TestPhaseTimingsJSONSerialization(t *testing.T) {
	phases := PhaseTimings{
		QueueMs:        1200,
		ImagePullMs:    3400,
		CheckoutMs:     560,
		ServicesMs:     890,
		CacheRestoreMs: 230,
		ExecMs:         45000,
		TotalMs:        51280,
	}
	data, err := json.Marshal(phases)
	if err != nil {
		t.Fatalf("marshal phases: %v", err)
	}
	var decoded map[string]int64
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal phases: %v", err)
	}
	want := map[string]int64{
		"queue_ms": 1200, "image_pull_ms": 3400, "checkout_ms": 560,
		"services_ms": 890, "cache_restore_ms": 230, "exec_ms": 45000, "total_ms": 51280,
	}
	for k, v := range want {
		if decoded[k] != v {
			t.Errorf("key %s: expected %d, got %d", k, v, decoded[k])
		}
	}
}

func TestPhaseTimingsOmitEmpty(t *testing.T) {
	// Zero-value phases are omitted from JSON (omitempty).
	phases := PhaseTimings{ExecMs: 5000, TotalMs: 8000}
	data, err := json.Marshal(phases)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded map[string]int64
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := decoded["queue_ms"]; ok {
		t.Error("queue_ms should be omitted when zero")
	}
	if _, ok := decoded["image_pull_ms"]; ok {
		t.Error("image_pull_ms should be omitted when zero")
	}
	if decoded["exec_ms"] != 5000 {
		t.Errorf("expected exec_ms == 5000, got %d", decoded["exec_ms"])
	}
}

func TestJobMetricsJSONWithPhases(t *testing.T) {
	m := &jobMetrics{}
	phases := PhaseTimings{ExecMs: 3000, TotalMs: 5000}
	m.Phases = &phases

	raw := m.json()
	if raw == nil {
		t.Fatal("expected non-nil metrics JSON when phases are set")
	}
	var doc struct {
		Phases *PhaseTimings `json:"phases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal metrics: %v", err)
	}
	if doc.Phases == nil {
		t.Fatal("expected phases in metrics JSON")
	}
	if doc.Phases.ExecMs != 3000 {
		t.Errorf("expected exec_ms == 3000, got %d", doc.Phases.ExecMs)
	}
}

func TestJobMetricsJSONNilWhenEmpty(t *testing.T) {
	m := &jobMetrics{}
	if raw := m.json(); raw != nil {
		t.Errorf("expected nil JSON for empty metrics, got %s", string(raw))
	}
}

func TestJobMetricsJSONPreservesEgressBytes(t *testing.T) {
	// Guardrail: additive phases must not break existing egress_bytes queries.
	m := &jobMetrics{EgressBytes: 12345}
	phases := PhaseTimings{ExecMs: 1000}
	m.Phases = &phases

	raw := m.json()
	var doc struct {
		EgressBytes int64         `json:"egress_bytes"`
		Phases      *PhaseTimings `json:"phases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if doc.EgressBytes != 12345 {
		t.Errorf("egress_bytes changed: expected 12345, got %d", doc.EgressBytes)
	}
	if doc.Phases == nil || doc.Phases.ExecMs != 1000 {
		t.Error("phases missing or wrong")
	}
}
