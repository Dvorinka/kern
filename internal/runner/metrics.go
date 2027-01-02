package runner

import (
	"context"
	"encoding/json"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dvorinka/kern/internal/version"
)

// heartbeatMetrics is the utilization snapshot sent with each heartbeat.
// Nil fields mean "could not measure" — the server stores them as NULL.
type heartbeatMetrics struct {
	CPUPercent    *float64 `json:"cpu_percent,omitempty"`
	MemoryBytes   int64    `json:"memory_bytes,omitempty"`
	MemUsedBytes  *int64   `json:"mem_used_bytes,omitempty"`
	DiskFreeBytes *int64   `json:"disk_free_bytes,omitempty"`
	// DiskBytes is the work-root filesystem total — refresh on heartbeat so
	// a moved/resized work root stops reporting register-time capacity.
	DiskBytes *int64 `json:"disk_bytes,omitempty"`
	// ClaimsPaused reports the live claim-gate state — comma-joined engaged
	// gates (disk,memory,overload), '' while claiming — so a paused runner
	// stops reading as merely idle on the dashboard.
	ClaimsPaused string `json:"claims_paused,omitempty"`
	// Labels resyncs the runner's advertised label set every heartbeat —
	// token-mode runners never re-register, so without it a runner enrolled
	// before name-labels keeps a stale set forever and each_runner pinning
	// silently degrades to its one unpinned copy.
	Labels []string `json:"labels,omitempty"`
	// Version refreshes runners.version every heartbeat. Without it a
	// token-mode runner (no re-register on boot) reports its enroll-time
	// version forever, and the auto-update offer never converges.
	Version    string `json:"version,omitempty"`
	ActiveJobs int    `json:"active_jobs"`
	// MissingTools is the host executor's toolset drift report — nil until
	// a declared toolset has been swept, then the list of absent commands
	// (possibly empty, which clears recorded drift server-side).
	MissingTools *[]string `json:"missing_tools,omitempty"`
	SelfUpdate   bool      `json:"self_update,omitempty"`
	// Deregister asks the control plane to delete this runner's row — the
	// ephemeral-runner exit path, refused server-side while jobs are in flight.
	Deregister bool `json:"deregister,omitempty"`
	// Concurrency reports configured worker slots every heartbeat so the
	// claim query can schedule on free slots (#372).
	Concurrency        int           `json:"concurrency,omitempty"`
	HostGroup          string        `json:"host_group,omitempty"`
	HostCPUBudget      int           `json:"host_cpu_budget,omitempty"`
	HostMemBudgetBytes int64         `json:"host_mem_budget_bytes,omitempty"`
	Capabilities       *Capabilities `json:"capabilities,omitempty"`
}

// hostSampler derives utilization from OS counters. CPU is a delta
// between consecutive samples; the first sample reports no percentage.
// The probes themselves are per-GOOS (metrics_linux.go, metrics_darwin.go,
// metrics_windows.go) — a missing probe reports nil fields, which the
// server stores as NULL.
var cgroupCPUQuotaCountersFn = cgroupCPUQuotaCounters

type hostSampler struct {
	prevBusy, prevTotal uint64
	hasPrev             bool
	prevUsageUsec       uint64
	prevWall            time.Time
	hasCgroupPrev       bool
}

func (a *Agent) sampleHeartbeat() heartbeatMetrics {
	h := &a.sampler
	var m heartbeatMetrics
	m.ActiveJobs = int(a.active.Load())
	if usage, quotaCores, ok := cgroupCPUQuotaCountersFn(); ok && quotaCores > 0 {
		now := time.Now()
		if h.hasCgroupPrev && usage >= h.prevUsageUsec && now.After(h.prevWall) {
			deltaWallUsec := float64(now.Sub(h.prevWall)) / float64(time.Microsecond)
			if deltaWallUsec > 0 {
				v := float64(usage-h.prevUsageUsec) / (deltaWallUsec * quotaCores) * 100
				v = max(0, min(100, v))
				m.CPUPercent = &v
			}
		}
		h.prevUsageUsec, h.prevWall, h.hasCgroupPrev = usage, now, true
	} else if busy, total, ok := cpuCounters(); ok {
		if h.hasPrev && total > h.prevTotal && busy >= h.prevBusy {
			v := float64(busy-h.prevBusy) / float64(total-h.prevTotal) * 100
			m.CPUPercent = &v
		}
		h.prevBusy, h.prevTotal, h.hasPrev = busy, total, true
	}
	// Token-mode agents skip registration. Refresh capacity and usage together.
	var total, available int64
	var ok bool
	if a.cfg.MemLimitBytes > 0 {
		total = a.cfg.MemLimitBytes
		available, ok = a.memAvailable()
	} else {
		total, available, ok = memInfo()
	}
	if ok && total > 0 {
		m.MemoryBytes = total
		used := total - min(total, max(0, available))
		m.MemUsedBytes = &used
	}
	// Report when the stat succeeded (total > 0) — gating on free > 0 meant a
	// 100%-full disk emitted no metric and suppressed the disk alert (#373).
	if free, total := diskSpace(a.cfg.WorkRoot); total > 0 {
		m.DiskFreeBytes = &free
		m.DiskBytes = &total
	}
	m.Version = version.Version
	return m
}

// dockerMemUsageFn stubs the per-container usage probe in tests.
var dockerMemUsageFn = dockerMemUsage

// dockerMemUsage reads one container's current memory from `docker stats`,
// the same probe the per-job sampler uses. ok=false when docker is
// unreachable or the container is gone.
func dockerMemUsage(container string) (int64, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "stats", "--no-stream",
		"--format", "{{.MemUsage}}", container).Output()
	if err != nil {
		return 0, false
	}
	_, mem := parseDockerStats("0% " + strings.TrimSpace(string(out)))
	if mem <= 0 {
		return 0, false
	}
	return mem, true
}

// memAvailable reports the memory a new allocation can use without swapping
// or tripping an OOM kill. Inside a cgroup v2 container that is memory.max
// minus memory.current — the runner's own ceiling, not the host's (#373).
func memAvailable() (int64, bool) {
	if avail, ok := cgroupMemAvailable(); ok {
		return avail, true
	}
	_, available, ok := memInfo()
	return available, ok
}

// --- per-job container metrics (#134) ---------------------------------------
//
// While a docker job runs, a goroutine polls `docker stats --no-stream`
// every 15s and keeps the peaks; the JSON lands on jobs.metrics via the
// finishJob payload. Host executors have no container — the field stays empty.

// PhaseTimings records wall-clock milliseconds for each job phase. Keys are
// additive inside jobs.metrics; missing keys mean the phase did not apply
// (host executor skips image pull, for example). All values are non-negative.
type PhaseTimings struct {
	QueueMs        int64 `json:"queue_ms,omitempty"`
	ImagePullMs    int64 `json:"image_pull_ms,omitempty"`
	CheckoutMs     int64 `json:"checkout_ms,omitempty"`
	ServicesMs     int64 `json:"services_ms,omitempty"`
	CacheRestoreMs int64 `json:"cache_restore_ms,omitempty"`
	ExecMs         int64 `json:"exec_ms,omitempty"`
	TotalMs        int64 `json:"total_ms,omitempty"`
}

// phaseTimer accumulates phase durations with minimal overhead. Each phase
// is bracketed by start/stop calls; the executor owns one timer per job.
type phaseTimer struct {
	mu     sync.Mutex
	phases PhaseTimings
	marks  map[string]time.Time
}

func newPhaseTimer() *phaseTimer {
	return &phaseTimer{marks: map[string]time.Time{}}
}

// start opens a phase bracket. Nested or repeated starts for the same phase
// replace the previous mark; stop always pairs with the latest start.
func (t *phaseTimer) start(phase string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.marks[phase] = time.Now()
}

// stop closes a phase bracket and adds the elapsed time to the phase total.
// Unknown phases are ignored so a mismatched stop is a no-op, not a panic.
func (t *phaseTimer) stop(phase string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	start, ok := t.marks[phase]
	if !ok {
		return
	}
	delete(t.marks, phase)
	ms := time.Since(start).Milliseconds()
	switch phase {
	case "queue":
		t.phases.QueueMs += ms
	case "image_pull":
		t.phases.ImagePullMs += ms
	case "checkout":
		t.phases.CheckoutMs += ms
	case "services":
		t.phases.ServicesMs += ms
	case "cache_restore":
		t.phases.CacheRestoreMs += ms
	case "exec":
		t.phases.ExecMs += ms
	case "total":
		t.phases.TotalMs += ms
	}
}

// set assigns an absolute value for a phase (used for queue_ms which is
// measured outside the executor, and total_ms which spans the whole job).
func (t *phaseTimer) set(phase string, ms int64) {
	if ms < 0 {
		ms = 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch phase {
	case "queue":
		t.phases.QueueMs = ms
	case "total":
		t.phases.TotalMs = ms
	}
}

// snapshot returns a copy of the accumulated phase timings.
func (t *phaseTimer) snapshot() PhaseTimings {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.phases
}

type jobMetrics struct {
	mu            sync.Mutex
	CPUPeakPct    float64 `json:"cpu_pct_peak,omitempty"`
	MemPeakBytes  int64   `json:"mem_bytes_peak,omitempty"`
	DiskPeakBytes int64   `json:"disk_bytes_peak,omitempty"`
	// EgressBytes totals the fork-tier proxy's NetIO. Every proxied byte
	// crosses the proxy twice (job leg + internet leg), so RX and TX both
	// approximate the real total; the larger wins. Untrusted traffic is the
	// only traffic metered — trusted jobs have no proxy.
	EgressBytes int64 `json:"egress_bytes,omitempty"`
	// Phases carries per-phase wall-clock timings (R4.5). Additive inside
	// jobs.metrics; omitted when the executor recorded no phase data.
	Phases *PhaseTimings `json:"phases,omitempty"`

	// lastMem caches the latest container memory sample so Agent.memAvailable
	// avoids spawning blocking `docker stats` calls on every worker loop tick.
	lastMem   atomic.Int64
	lastMemAt atomic.Int64
}

func (m *jobMetrics) recentMem(maxAge time.Duration) (int64, bool) {
	mem := m.lastMem.Load()
	at := m.lastMemAt.Load()
	if mem <= 0 || at <= 0 {
		return 0, false
	}
	if time.Since(time.Unix(0, at)) > maxAge {
		return 0, false
	}
	return mem, true
}

func (m *jobMetrics) observeDisk(b int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if b > m.DiskPeakBytes {
		m.DiskPeakBytes = b
	}
}

func (m *jobMetrics) observeEgress(rx, tx int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if v := max(rx, tx); v > m.EgressBytes {
		m.EgressBytes = v
	}
}

func (m *jobMetrics) observe(cpu float64, mem int64) {
	if mem > 0 {
		m.lastMem.Store(mem)
		m.lastMemAt.Store(time.Now().UnixNano())
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if cpu > m.CPUPeakPct {
		m.CPUPeakPct = cpu
	}
	if mem > m.MemPeakBytes {
		m.MemPeakBytes = mem
	}
}

// json returns the metrics document, or nil when nothing was sampled.
func (m *jobMetrics) json() json.RawMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.CPUPeakPct == 0 && m.MemPeakBytes == 0 && m.EgressBytes == 0 && m.Phases == nil {
		return nil
	}
	b, _ := json.Marshal(m)
	return b
}

// startMetricsSampler polls docker stats for the job container until ctx
// ends. The initial sample runs asynchronously so prepare() never blocks on
// `docker stats --no-stream`.
func (e *executor) startMetricsSampler(ctx context.Context) {
	if e.host {
		return
	}
	m := &jobMetrics{}
	e.metrics = m
	if e.onMetrics != nil {
		e.onMetrics(m)
	}
	proxy := ""
	if e.egressRestricted() {
		proxy = e.egressProxyName()
	}
	// Cancel in-flight docker stats as soon as the job stops. Otherwise
	// cleanup's stopped.Wait blocks up to the 8s sample deadline and delays
	// job completion and slot release even though the container is done.
	sampleCtx, sampleCancel := context.WithCancel(ctx)
	if e.stop != nil {
		go func() {
			select {
			case <-e.stop:
				sampleCancel()
			case <-sampleCtx.Done():
			}
		}()
	}
	sample := func() {
		// Own deadline: a docker stats that blocks in disk wait must not
		// pin the job context, while stop still cancels it immediately.
		sctx, cancel := context.WithTimeout(sampleCtx, 8*time.Second)
		defer cancel()
		out, err := exec.CommandContext(sctx, "docker", "stats", "--no-stream",
			"--format", "{{.CPUPerc}} {{.MemUsage}}", e.container).Output()
		if err != nil {
			return
		}
		cpu, mem := parseDockerStats(string(out))
		m.observe(cpu, mem)
		if proxy != "" {
			if pout, perr := exec.CommandContext(sctx, "docker", "stats", "--no-stream",
				"--format", "{{.NetIO}}", proxy).Output(); perr == nil {
				m.observeEgress(parseNetIO(string(pout)))
			}
		}
	}
	e.stopped.Add(1)
	go func() {
		defer e.stopped.Done()
		defer sampleCancel()
		sample()
		t := time.NewTicker(15 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-e.stop:
				return
			case <-t.C:
				sample()
			}
		}
	}()
}

// parseDockerStats reads "12.34% 123.4MiB / 1GiB" into (12.34, 129394278).
func parseDockerStats(s string) (float64, int64) {
	fields := strings.Fields(s)
	if len(fields) < 2 {
		return 0, 0
	}
	cpu, _ := strconv.ParseFloat(strings.TrimSuffix(fields[0], "%"), 64)
	return cpu, parseHumanBytes(fields[1])
}

// parseNetIO reads docker's "1.23MiB / 4.56MiB" cumulative network counters
// into (rx, tx) bytes.
func parseNetIO(s string) (int64, int64) {
	parts := strings.Split(s, "/")
	if len(parts) != 2 {
		return 0, 0
	}
	return parseHumanBytes(strings.TrimSpace(parts[0])),
		parseHumanBytes(strings.TrimSpace(parts[1]))
}

var humanScale = map[string]float64{
	"B": 1, "KiB": 1 << 10, "MiB": 1 << 20, "GiB": 1 << 30, "TiB": 1 << 40,
	"kB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12,
	// Shorthand forms used by KERN_JOB_DISK et al ("20g", "512m") — binary,
	// matching the CLI parser in cmd/runner/main.go (#373).
	"k": 1 << 10, "m": 1 << 20, "g": 1 << 30, "t": 1 << 40,
	"kb": 1e3, "mb": 1e6, "gb": 1e9, "tb": 1e12,
	"kib": 1 << 10, "mib": 1 << 20, "gib": 1 << 30, "tib": 1 << 40,
}

func parseHumanBytes(s string) int64 {
	s = strings.TrimSpace(s)
	i := 0
	for i < len(s) && (s[i] == '.' || (s[i] >= '0' && s[i] <= '9')) {
		i++
	}
	v, _ := strconv.ParseFloat(s[:i], 64)
	if m, ok := humanScale[s[i:]]; ok {
		return int64(v * m)
	}
	// Case-insensitive retry covers "20G", "512MB" and friends.
	if m, ok := humanScale[strings.ToLower(s[i:])]; ok {
		return int64(v * m)
	}
	return 0
}
