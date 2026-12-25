package runner

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"go.uber.org/zap"
)

func TestMemClaimPaused(t *testing.T) {
	defer func(f func() (int64, bool)) { memAvailableFn = f }(memAvailableFn)
	avail := int64(4 << 30)
	memAvailableFn = func() (int64, bool) { return avail, true }
	a := &Agent{cfg: Config{MemMinFreeBytes: 1 << 30}, log: zap.NewNop()}
	if a.memClaimPaused() {
		t.Fatal("paused with 4 GiB available against a 1 GiB floor")
	}
	avail = 512 << 20
	if !a.memClaimPaused() {
		t.Fatal("not paused under the floor")
	}
	avail = 2 << 30
	if a.memClaimPaused() {
		t.Fatal("still paused after recovery")
	}
	memAvailableFn = func() (int64, bool) { return 0, false }
	if a.memClaimPaused() {
		t.Fatal("paused on an unreadable probe")
	}
	a.cfg.MemMinFreeBytes = 0
	avail = 1
	memAvailableFn = func() (int64, bool) { return 1, true }
	if a.memClaimPaused() {
		t.Fatal("gate disabled but still pausing")
	}
}

// With an explicit budget (container-in-LXC layout, #458) the gate measures
// limit - agent - running job containers instead of host MemAvailable:
// 12 GiB limit, 2 GiB agent, one 9 GiB job leaves 1 GiB — at the floor.
func TestMemClaimPausedWithLimit(t *testing.T) {
	defer func(f func() (int64, bool)) { memAvailableFn = f }(memAvailableFn)
	defer func(f func() (int64, bool)) { cgroupCurrentFn = f }(cgroupCurrentFn)
	defer func(f func(string) (int64, bool)) { dockerMemUsageFn = f }(dockerMemUsageFn)
	// Host probe would say plenty free; the limit path must ignore it.
	memAvailableFn = func() (int64, bool) { return 40 << 30, true }
	cgroupCurrentFn = func() (int64, bool) { return 2 << 30, true }
	jobMem := int64(8 << 30)
	dockerMemUsageFn = func(string) (int64, bool) { return jobMem, true }

	a := &Agent{cfg: Config{MemMinFreeBytes: 1 << 30, MemLimitBytes: 12 << 30}, log: zap.NewNop()}
	a.jobContainers.Store("job1", "kern-job-x")
	if a.memClaimPaused() {
		t.Fatal("paused with 12-2-8=2 GiB headroom against a 1 GiB floor")
	}
	jobMem = 10 << 30 // 12-2-10 = 0 GiB headroom
	if !a.memClaimPaused() {
		t.Fatal("not paused at the configured limit")
	}
	// Unreadable job stats fall back to the host probe rather than pausing
	// on a failed measurement.
	dockerMemUsageFn = func(string) (int64, bool) { return 0, false }
	if a.memClaimPaused() {
		t.Fatal("paused on an unreadable job probe")
	}
	// Registration reports the configured budget, not host RAM.
	if got := a.reportedMemoryBytes(); got != 12<<30 {
		t.Fatalf("reportedMemoryBytes = %d, want the 12 GiB limit", got)
	}
	a.cfg.MemLimitBytes = 0
	if got := a.reportedMemoryBytes(); got != totalMemory() {
		t.Fatalf("reportedMemoryBytes without limit = %d, want host probe %d", got, totalMemory())
	}
}

func TestOverLoadedPSIGate(t *testing.T) {
	defer func(p func() (cgroupPressureSample, bool), l func() (float64, bool), c func() int, h func(*Agent) (float64, bool)) {
		cgroupPressuresFn, loadAvg1Fn, cpusVisibleFn, hostCPUUtilFn = p, l, c, h
	}(cgroupPressuresFn, loadAvg1Fn, cpusVisibleFn, hostCPUUtilFn)
	loadAvg1Fn = func() (float64, bool) { return 999, true }
	cpusVisibleFn = func() int { return 1 }
	hostCPUUtilFn = func(*Agent) (float64, bool) { return 50, true }
	a := &Agent{cfg: Config{PsiGate: 25, MaxLoadPerCPU: 2, Concurrency: 2}, log: zap.NewNop()}

	// PSI readable replaces loadavg: huge host load, quiet container, no pause.
	cgroupPressuresFn = func() (cgroupPressureSample, bool) {
		return cgroupPressureSample{CPU: 5}, true
	}
	if a.overLoaded() {
		t.Fatal("psi 5 under gate 25 should not pause despite saturated loadavg")
	}
	// Memory pressure never gets the CPU-quota exemption.
	cgroupPressuresFn = func() (cgroupPressureSample, bool) {
		return cgroupPressureSample{Memory: 40}, true
	}
	if !a.overLoaded() {
		t.Fatal("psi memory 40 over gate 25 should pause")
	}
	// CPU pressure on an idle runner pauses (could be contention from other processes).
	cgroupPressuresFn = func() (cgroupPressureSample, bool) {
		return cgroupPressureSample{CPU: 90}, true
	}
	if !a.overLoaded() {
		t.Fatal("cpu psi 90 with no active job should pause")
	}
	// One job saturating its own --cpus quota while the host has headroom:
	// do not block the remaining free slot.
	a.active.Store(1)
	if a.overLoaded() {
		t.Fatal("cpu psi from a quota-throttled job should not block a free slot on a host 50 percent busy")
	}
	// A genuinely busy host still honors CPU PSI.
	hostCPUUtilFn = func(*Agent) (float64, bool) { return 92, true }
	if !a.overLoaded() {
		t.Fatal("cpu psi 90 with host 92 percent busy must pause")
	}
	hostCPUUtilFn = func(*Agent) (float64, bool) { return 50, true }
	// Memory/IO pressure still gates even under the CPU exemption.
	cgroupPressuresFn = func() (cgroupPressureSample, bool) {
		return cgroupPressureSample{CPU: 90, IO: 30}, true
	}
	if !a.overLoaded() {
		t.Fatal("IO pressure 30 over gate 25 must pause")
	}
	cgroupPressuresFn = func() (cgroupPressureSample, bool) {
		return cgroupPressureSample{CPU: 90}, true
	}
	if a.overLoaded() {
		t.Fatal("CPU-only quota pressure should not pause with one free slot and host headroom")
	}
	// PSI unreadable falls back to the loadavg gate.
	a.active.Store(0)
	cgroupPressuresFn = func() (cgroupPressureSample, bool) {
		return cgroupPressureSample{}, false
	}
	if !a.overLoaded() {
		t.Fatal("psi unavailable should fall back to loadavg gate")
	}
}

func TestHostCPUUtilSampling(t *testing.T) {
	samples := [][2]uint64{{50, 100}, {60, 200}, {80, 300}}
	n := 0
	old := cpuCountersFn
	cpuCountersFn = func() (uint64, uint64, bool) {
		if n >= len(samples) {
			return samples[len(samples)-1][0], samples[len(samples)-1][1], true
		}
		v := samples[n]
		n++
		return v[0], v[1], true
	}
	defer func() { cpuCountersFn = old }()
	a := &Agent{log: zap.NewNop()}
	if _, ok := a.hostCPUUtil(); ok {
		t.Fatal("first host CPU sample should be unusable")
	}
	if pct, ok := a.hostCPUUtil(); !ok || pct != 10 {
		t.Fatalf("hostCPUUtil = %v,%v want 10,true", pct, ok)
	}
	if pct, ok := a.hostCPUUtil(); !ok || pct != 20 {
		t.Fatalf("hostCPUUtil = %v,%v want 20,true", pct, ok)
	}
}

func TestOverLoadedUsesVisibleCPUs(t *testing.T) {
	defer func(l func() (float64, bool), c func() int) {
		loadAvg1Fn, cpusVisibleFn = l, c
	}(loadAvg1Fn, cpusVisibleFn)
	loadAvg1Fn = func() (float64, bool) { return 30, true }
	a := &Agent{cfg: Config{MaxLoadPerCPU: 2}, log: zap.NewNop()}
	cpusVisibleFn = func() int { return 6 } // LXC cpuset — old behaviour, gated
	if !a.overLoaded() {
		t.Fatal("load 30 over 2x6=12 should gate")
	}
	cpusVisibleFn = func() int { return 20 } // host view from /proc/cpuinfo
	if a.overLoaded() {
		t.Fatal("load 30 under 2x20=40 should not gate")
	}
}

func TestFinishJobWithRetry(t *testing.T) {
	t.Run("transient errors succeed on third attempt with backoff", func(t *testing.T) {
		var calls int
		var delays []time.Duration
		err := finishJobWithRetry(3, time.Second, 2*time.Second, func(d time.Duration) {
			delays = append(delays, d)
		}, zap.NewNop(), func(ctx context.Context) error {
			calls++
			switch calls {
			case 1:
				return &APIError{Status: http.StatusInternalServerError, Body: "boom"}
			case 2:
				return context.DeadlineExceeded
			default:
				return nil
			}
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if calls != 3 {
			t.Fatalf("calls = %d, want 3", calls)
		}
		wantDelays := []time.Duration{2 * time.Second, 4 * time.Second}
		if !slices.Equal(delays, wantDelays) {
			t.Fatalf("delays = %v, want %v", delays, wantDelays)
		}
	})

	t.Run("409 on first attempt fails immediately", func(t *testing.T) {
		var calls int
		err := finishJobWithRetry(3, time.Second, 2*time.Second, func(time.Duration) {
			t.Fatal("should not sleep on non-retryable 409")
		}, zap.NewNop(), func(context.Context) error {
			calls++
			return &APIError{Status: http.StatusConflict, Body: "lease_lost"}
		})
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict {
			t.Fatalf("got err=%v, want 409 APIError", err)
		}
		if calls != 1 {
			t.Fatalf("calls = %d, want 1", calls)
		}
	})

	t.Run("timeout followed by 409 treats prior attempt as committed", func(t *testing.T) {
		var calls int
		err := finishJobWithRetry(3, time.Second, 2*time.Second, func(time.Duration) {}, zap.NewNop(), func(context.Context) error {
			calls++
			if calls == 1 {
				return context.DeadlineExceeded
			}
			return &APIError{Status: http.StatusConflict, Body: "lease_lost"}
		})
		if err != nil {
			t.Fatalf("expected idempotent success on retry 409, got %v", err)
		}
		if calls != 2 {
			t.Fatalf("calls = %d, want 2", calls)
		}
	})

	t.Run("400 fails immediately without retry", func(t *testing.T) {
		var calls int
		err := finishJobWithRetry(3, time.Second, 2*time.Second, func(time.Duration) {
			t.Fatal("should not sleep on 400")
		}, zap.NewNop(), func(context.Context) error {
			calls++
			return &APIError{Status: http.StatusBadRequest, Body: "bad request"}
		})
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest {
			t.Fatalf("got err=%v, want 400 APIError", err)
		}
		if calls != 1 {
			t.Fatalf("calls = %d, want 1", calls)
		}
	})

	t.Run("exhausted 503 returns last error after 3 attempts", func(t *testing.T) {
		var calls int
		err := finishJobWithRetry(3, time.Second, 2*time.Second, func(time.Duration) {}, zap.NewNop(), func(context.Context) error {
			calls++
			return &APIError{Status: http.StatusServiceUnavailable, Body: "unavailable"}
		})
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusServiceUnavailable {
			t.Fatalf("got err=%v, want 503 APIError", err)
		}
		if calls != 3 {
			t.Fatalf("calls = %d, want 3", calls)
		}
	})
}
