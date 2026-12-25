package store

import (
	"testing"
	"time"
)

func TestHeartbeatPreservesMetricsWhenOmitted(t *testing.T) {
	s, ctx := testStore(t)
	r := runner(t, ctx, s, "hb-metrics")
	oldMetrics := time.Now().Add(-2 * time.Minute).Truncate(time.Microsecond)
	if _, err := s.Pool().Exec(ctx, `
		UPDATE runners SET cpu_percent = 12.5, mem_used_bytes = 345, disk_free_bytes = 678,
			metrics_at = $2, last_heartbeat_at = $2
		WHERE id = $1`, r.ID, oldMetrics); err != nil {
		t.Fatalf("seed metrics: %v", err)
	}
	if err := s.Heartbeat(ctx, r.ID, HostMetrics{}); err != nil {
		t.Fatalf("empty heartbeat: %v", err)
	}
	got, err := s.Runner(ctx, r.ID)
	if err != nil {
		t.Fatalf("load runner: %v", err)
	}
	if got.CPUPercent == nil || *got.CPUPercent != 12.5 || got.MemUsedBytes == nil || *got.MemUsedBytes != 345 ||
		got.DiskFreeBytes == nil || *got.DiskFreeBytes != 678 {
		t.Fatalf("empty heartbeat clobbered metrics: cpu=%v mem=%v disk=%v",
			got.CPUPercent, got.MemUsedBytes, got.DiskFreeBytes)
	}
	if got.MetricsAt == nil || !got.MetricsAt.Equal(oldMetrics) {
		t.Fatalf("metrics_at = %v, want unchanged %v", got.MetricsAt, oldMetrics)
	}
	if got.LastHeartbeatAt == nil || !got.LastHeartbeatAt.After(oldMetrics) {
		t.Fatalf("last_heartbeat_at = %v, want refreshed past %v", got.LastHeartbeatAt, oldMetrics)
	}

	cpu := 77.5
	if err := s.Heartbeat(ctx, r.ID, HostMetrics{CPUPercent: &cpu}); err != nil {
		t.Fatalf("metric heartbeat: %v", err)
	}
	got, err = s.Runner(ctx, r.ID)
	if err != nil {
		t.Fatalf("reload runner: %v", err)
	}
	if got.CPUPercent == nil || *got.CPUPercent != 77.5 {
		t.Fatalf("cpu_percent = %v, want 77.5", got.CPUPercent)
	}
	if got.MetricsAt == nil || !got.MetricsAt.After(oldMetrics) {
		t.Fatalf("metrics_at = %v, want refreshed after %v", got.MetricsAt, oldMetrics)
	}
}
