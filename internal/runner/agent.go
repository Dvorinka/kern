// Package runner is the KERN runner agent. It pulls jobs from the control plane over
// outbound HTTPS, executes each job in an ephemeral container and streams logs back.
// No inbound connectivity to the runner host is required.
package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.uber.org/zap"

	"github.com/dvorinka/kern/internal/telemetry"
	"github.com/dvorinka/kern/internal/version"
)

type Config struct {
	ControlURL string
	JoinToken  string
	Name       string
	Labels     []string
	// LabelsOnly suppresses automatic OS/arch/docker labels so a dedicated
	// pool (for example a systemd-capable host runner) only matches explicit
	// runs-on labels plus self-hosted/kern and the runner name.
	LabelsOnly     bool
	WorkRoot       string
	Concurrency    int
	MaxConcurrency int
	JobCPUs        string
	JobMemory      string
	LeaseDuration  time.Duration
	// MaxLoadPerCPU pauses claiming while loadavg1 exceeds this multiple of
	// the host's CPU count (KERN_RUNNER_LOAD_GATE). Zero disables the gate.
	MaxLoadPerCPU float64
	// PsiGate, when >0, replaces the loadavg overload gate on Linux cgroup
	// v2: claiming pauses while the worst PSI "some avg10" across
	// cpu/memory/io exceeds this percent (KERN_RUNNER_PSI_GATE). PSI is
	// hierarchical per-cgroup, so an LXC runner measures its own container
	// instead of the hypervisor host's loadavg — a neighbour's meltdown no
	// longer pauses healthy runners. Unreadable PSI falls back to the
	// loadavg gate. Zero keeps the loadavg gate.
	PsiGate float64
	// IOPsiGate decouples IO PSI gating from CPU/memory avg10 by comparing
	// io.pressure "some avg60" against this threshold (KERN_RUNNER_IO_PSI_GATE).
	// Unset with PsiGate > 0 defaults to max(PsiGate*2, 50). Set
	// IOPsiGateDisabled (KERN_RUNNER_IO_PSI_GATE=0) to disable IO PSI gating.
	IOPsiGate         float64
	IOPsiGateDisabled bool
	// ImageMaxAge is how long a pulled job image may sit unused before the
	// GC removes it (KERN_RUNNER_IMAGE_MAX_AGE). Zero disables collection.
	ImageMaxAge time.Duration
	// JobImageMaxAge is how long an untagged or in-job-built image not in
	// the runner image ledger may sit unused before idle GC removes it
	// (KERN_RUNNER_JOB_IMAGE_MAX_AGE, default 72h). Zero disables collection.
	JobImageMaxAge time.Duration
	// ActionsGitBase overrides the git host remote actions are fetched from
	// (KERN_ACTIONS_GIT_BASE) — for GHES installs or action mirrors. Empty
	// derives the host from the run's repo URL, else github.com.
	ActionsGitBase string
	// SelfUpdate replaces this container when the control plane offers a
	// signed runner image (KERN_RUNNER_UPDATE=1). The compose runner on the
	// control-plane host leaves it unset; the host updater rebuilds that one.
	SelfUpdate bool
	// Ephemeral marks a JIT/scale-from-zero runner: after EphemeralIdle with
	// no active jobs it asks the control plane to delete its row and exits.
	// The runner token dies with the row, so it cannot rejoin.
	Ephemeral     bool
	EphemeralIdle time.Duration
	// EgressMode controls fork-tier egress: "" or "allowlist" confines fork
	// jobs to a per-job internal network plus a domain-allowlist proxy;
	// "off" disables the restriction (documented operator escape hatch).
	EgressMode string
	// EgressAllowlist replaces the default domain allowlist when set
	// (KERN_EGRESS_ALLOWLIST, comma-separated suffixes).
	EgressAllowlist string
	// Prepull lists images pulled at startup and hourly
	// (KERN_RUNNER_PREPULL, comma-separated) so job pulls hit the local
	// daemon instead of the registry.
	Prepull []string
	// PullPolicy controls when job and service images are pulled
	// (KERN_RUNNER_PULL_POLICY): always, if-not-present, or smart (default:
	// if-not-present for digest-pinned and semver refs, 15m TTL for mutable
	// tags).
	PullPolicy string
	// HostNet restores legacy --network host for privileged docker jobs
	// (KERN_RUNNER_HOST_NET=1). Default false runs each privileged job on its
	// own per-job bridge so service-backed jobs do not serialize on host ports.
	HostNet bool
	// WarmPool keeps up to this many idle containers of WarmPoolImage
	// pre-created for trusted jobs (KERN_RUNNER_WARM_POOL, default 0=off).
	WarmPool int
	// WarmPoolImage is the image pre-warmed by the pool (KERN_DEFAULT_IMAGE;
	// default ubuntu:24.04).
	WarmPoolImage string
	// ActionsPreseed lists owner/repo@ref remote actions warmed into the
	// persistent _actions cache at startup and hourly
	// (KERN_ACTIONS_PRESEED, comma-separated). Nil means the built-in
	// fleet set; an explicit list replaces it.
	ActionsPreseed []string
	// DiskMinFreePct triggers a Docker reclaim sweep and pauses job claims
	// when free space on the work-root filesystem drops below this percent
	// (KERN_RUNNER_DISK_MIN_FREE_PCT, default 10). Zero disables both;
	// the stale-workspace sweep always runs.
	DiskMinFreePct float64
	// MemMinFreeBytes pauses job claims while host MemAvailable drops
	// below this floor (KERN_RUNNER_MEM_MIN_FREE_BYTES, default 1 GiB).
	// A job claimed under memory pressure is a job the kernel may
	// OOM-kill mid-step — and on shared hosts it starves neighbours.
	// Zero disables the gate.
	MemMinFreeBytes int64
	// MemLimitBytes is the operator-declared memory budget for layouts
	// where every host probe lies: a runner container inside an LXC sees
	// host RAM in /proc/meminfo and an unbounded own cgroup, so neither
	// the host probe nor cgroupMemAvailable reflects the CT ceiling
	// (#458). When set, the gate measures limit - agent - running job
	// containers, and registration reports the limit as memory_bytes.
	// Zero (default) keeps the host/cgroup probes.
	MemLimitBytes int64
	// DiskCriticalFreePct and DiskCriticalFloorBytes mark the critical
	// reclaim tier — whichever trips first escalates beyond the docker
	// prune: ledger images unused >24h, workspaces >2h, and the _cache
	// floor halves (KERN_RUNNER_DISK_CRITICAL_FREE_PCT default 5,
	// KERN_RUNNER_DISK_CRITICAL_FLOOR_BYTES default 2 GiB). Zero disables
	// each bound. Idle-gated like the warn tier.
	DiskCriticalFreePct    float64
	DiskCriticalFloorBytes int64
	// Executor selects the job execution substrate: "docker" (default)
	// runs steps in ephemeral containers; "host" runs them as local
	// processes on the runner host. Host mode has no isolation and the
	// control plane only lets it claim trusted trust tiers. Empty means
	// docker.
	// Local marks an in-process `kern testbox` run on a developer machine:
	// disables host-wide orphan container reaping and /github symlink mutation.
	Local    bool
	Executor string
	// CacheMaxBytes caps the persistent _cache tree (language caches,
	// _toolcache, _actions). When the tree exceeds it, the oldest files are
	// evicted until it fits (KERN_RUNNER_CACHE_MAX_BYTES, default 20 GiB).
	// Zero disables the bound; eviction never runs while a job is active.
	CacheMaxBytes int64
	// JobDiskBytes is the runner-wide ceiling on a job's work-root usage
	// (KERN_JOB_DISK, e.g. "20g"). Breaching it aborts the job early with a
	// disk_quota diagnosis instead of letting it die on ENOSPC mid-write.
	// Zero falls back to half the free space on the work-root filesystem
	// at job start (#333).
	JobDiskBytes int64
	// BuildxKeepBytes bounds BuildKit cache retained when disk pressure
	// prunes the builder or during periodic BuildKit GC
	// (KERN_BUILDX_KEEP, e.g. "8g"; default 8 GiB).
	// Pruning to a budget keeps recent build layers warm instead of the
	// old wipe-everything -af (#333).
	BuildxKeepBytes int64
	// HostGroup identifies sibling runners sharing one physical host (for
	// example co-located LXC containers on one hypervisor) so the control
	// plane can enforce a combined HostCPUBudget/HostMemBudgetBytes cap
	// (KERN_HOST_GROUP, KERN_HOST_CPU_BUDGET, KERN_HOST_MEM_BUDGET).
	HostGroup          string
	HostCPUBudget      int
	HostMemBudgetBytes int64
	// LightSlots spawns extra fast-lane worker goroutines that only claim
	// resource_class='light' jobs while pressure gates are green
	// (KERN_RUNNER_LIGHT_SLOTS, default 0).
	LightSlots int
	// JobCPUsMax optionally raises a solo heavy/medium job's --cpus ceiling
	// above JobCPUs when no other job is active on this runner
	// (KERN_JOB_CPUS_MAX, e.g. "8"). Empty keeps JobCPUs.
	JobCPUsMax string
	// StepSilenceSeconds is the no-output watchdog interval
	// (KERN_STEP_SILENCE_TIMEOUT, default 600). After this many seconds
	// without step output the runner dumps process state into the log; at
	// twice the interval it kills the step, classifying the failure as a
	// hang rather than a wall-clock timeout. Zero disables the watchdog.
	StepSilenceSeconds int
	// HeartbeatTimeout bounds each POST /api/v1/runners/heartbeat request.
	// Zero uses defaultHeartbeatTimeout (20s).
	HeartbeatTimeout time.Duration
}

const defaultHeartbeatTimeout = 20 * time.Second

type Agent struct {
	cfg        Config
	log        *zap.Logger
	c          *client
	id         string
	token      string
	sampler    hostSampler
	active     atomic.Int32
	claiming   atomic.Int32 // in-flight claim() calls — part of busy() (#373)
	updating   atomic.Bool
	healing    atomic.Bool // toolset heal single-flight (#373)
	nextUpdate atomic.Int64
	// diskPaused latches while the work-root filesystem is under pressure so
	// the transition is logged once per episode, not once per worker tick.
	diskPaused atomic.Bool
	// pruneCh wakes diskGCLoop for reactive reclaim when the disk claim
	// gate latches (#373). Buffered 1; a pending signal is enough.
	pruneCh chan struct{}
	// memPaused latches while host memory is under the claim floor.
	memPaused atomic.Bool
	// loadPaused latches while the load gate is engaged, for the same
	// edge-triggered logging — overLoaded runs per heartbeat now that
	// claimsPaused reports it.
	loadPaused atomic.Bool
	// retire latches once the ephemeral idle timeout fires; heartbeats carry
	// it until the control plane confirms the row is gone. lastActivity is
	// the unixnano of the last job completion (boot time until then). A
	// parked claim long-poll counts as idle — the control plane refuses
	// deregistration while jobs are active and the lease requeues anything
	// claimed in the residual race.
	retire       atomic.Bool
	lastActivity atomic.Int64
	cancel       context.CancelFunc
	// activeJobs holds the IDs of jobs currently executing on this runner —
	// the orphan sweep uses it to tell live kern-svc-*/kern-job-* containers
	// from leaks left by crashed or restarted predecessors.
	activeJobs sync.Map
	// jobContainers maps an active job ID to its docker container name, set
	// once prepare brings the container up (empty for host executors).
	jobContainers sync.Map
	// jobMetrics maps an active job ID to its live container metrics sampler
	// so memAvailable can reuse recent readings without spawning docker stats.
	jobMetrics sync.Map
	// trashCh queues renamed job work roots for background removal off the
	// job completion critical path.
	trashCh chan string
	// gateWakeCh wakes waiting workers immediately when a claim gate clears.
	gateWakeCh chan struct{}
	// hbWakeCh triggers an immediate heartbeat when a claim gate clears.
	hbWakeCh chan struct{}
	// execSessions dedupes heartbeat-delivered exec offers by request ID.
	execSessions sync.Map
	// dockerFn stubs the daemon probe in tests; dockerOK caches the result —
	// `docker version` is an exec, and labels() is built per registration.
	dockerFn func() bool
	// envOverrides carries operator-managed env from heartbeats, merged
	// into unrestricted jobs' base env (app values win over container defaults).
	envMu        sync.RWMutex
	envOverrides map[string]string
	// toolsetMu guards the org-declared host toolset (#344): toolset is
	// the latest heartbeat-delivered list, toolsetHeal the self_heal=auto
	// mirror, and toolsetCache the last sweep's missing list (toolsetValid
	// once a sweep ran — the report distinguishes "no drift" from "not
	// checked").
	toolsetMu    sync.Mutex
	toolset      []string
	toolsetHeal  bool
	toolsetCache []string
	toolsetValid bool
	// toolsetHealMiss/toolsetHealAt record the last heal attempt so
	// an identical still-missing set backs off instead of re-downloading
	// every sweep — healToolset re-sweeps when it finishes, which would
	// otherwise hot-loop installs on a persistent failure.
	toolsetHealMiss []string
	toolsetHealAt   time.Time
	// toolsetTicks counts heartbeat beats between drift sweeps; LookPath
	// is cheap but the declared set changes rarely, so a per-beat sweep is
	// waste.
	toolsetTicks int
	dockerOnce   sync.Once
	dockerOKV    bool
	// warmPool is non-nil when KERN_RUNNER_WARM_POOL > 0; started and closed
	// by Run on docker-executor agents.
	warmPool     *warmPool
	capsOnce     sync.Once
	capsPtr      atomic.Pointer[Capabilities]
	selfCheckPtr atomic.Pointer[selfCheckReport]
	// cpuUtilMu guards the last host/cgroup CPU counters and cached sample
	// used by the PSI gate exemption and burst concurrency admission.
	cpuUtilMu        sync.Mutex
	cpuPrevBusy      uint64
	cpuPrevTotal     uint64
	cpuUtilHasPrev   bool
	cpuPrevUsageUsec uint64
	cpuPrevWall      time.Time
	cpuHasCgroupPrev bool
	cpuLastPct       float64
	cpuLastAt        time.Time
	cpuHasLast       bool
}

// cgroupPressureSample holds per-controller "some avg10" PSI readings plus
// io.pressure "some avg60" so transient IO bursts do not stall job claims.
type cgroupPressureSample struct {
	CPU     float64
	Memory  float64
	IO      float64
	IOAvg60 float64
}

func (p cgroupPressureSample) worst() float64 {
	return max(p.CPU, p.Memory, p.IO)
}

// psiCPUHostUtilGatePct is the host CPU utilization below which CPU PSI is
// treated as self-inflicted job-quota throttling when a free worker slot
// exists. Memory and IO pressure always apply.
const psiCPUHostUtilGatePct = 80.0

var (
	cpuSampleMinWindow = 2 * time.Second
	cpuNowFn           = time.Now
	burstCPUMaxPct     = 60.0
)

// toolsetHealCooldown bounds retries of an unchanged missing set. A sweep
// runs every 30 heartbeats (~5min); a failed install plan retries after
// this window rather than every sweep.
const toolsetHealCooldown = 30 * time.Minute

func New(cfg Config, log *zap.Logger) *Agent {
	if cfg.WorkRoot == "" {
		cfg.WorkRoot = os.TempDir() + "/kern-runner"
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 1
	}
	a := &Agent{
		cfg:        cfg,
		log:        log,
		pruneCh:    make(chan struct{}, 1),
		trashCh:    make(chan string, 64),
		gateWakeCh: make(chan struct{}, 1),
		hbWakeCh:   make(chan struct{}, 1),
	}
	a.lastActivity.Store(time.Now().UnixNano())
	if cfg.WarmPool > 0 {
		a.warmPool = newWarmPool(cfg, log)
	}
	return a
}

// Register authenticates with the join token and receives a per-runner credential.
func (a *Agent) Register(ctx context.Context) error {
	a.c = newClient(a.cfg.ControlURL, "")
	hostname, _ := os.Hostname()
	name := a.cfg.Name
	if name == "" {
		name = hostname
	}
	req := map[string]any{
		"join_token":            a.cfg.JoinToken,
		"name":                  name,
		"hostname":              hostname,
		"os":                    runtime.GOOS,
		"arch":                  runtime.GOARCH,
		"cpus":                  runtime.NumCPU(),
		"memory_bytes":          a.reportedMemoryBytes(),
		"disk_bytes":            totalDisk(a.cfg.WorkRoot),
		"labels":                a.labels(),
		"version":               version.Version,
		"ephemeral":             a.cfg.Ephemeral,
		"executor":              a.executor(),
		"concurrency":           a.cfg.Concurrency,
		"host_group":            a.cfg.HostGroup,
		"host_cpu_budget":       a.cfg.HostCPUBudget,
		"host_mem_budget_bytes": a.cfg.HostMemBudgetBytes,
		"capabilities":          a.capabilities(),
	}
	runnerID, token, err := a.c.register(ctx, req)
	if err != nil {
		return fmt.Errorf("register runner: %w", err)
	}
	a.id, a.token = runnerID, token
	a.c = newClient(a.cfg.ControlURL, token)
	a.log.Info("registered with control plane", zap.String("runner_id", runnerID), zap.String("name", name))
	return nil
}

// SetToken skips registration: the agent runs with a previously issued runner
// credential (written by `kern-runner join`).
func (a *Agent) SetToken(token string) {
	a.token = token
	a.c = newClient(a.cfg.ControlURL, token)
}

// Token exposes the credential issued at registration for the join flow.
func (a *Agent) Token() string { return a.token }

// executor is the effective execution substrate; anything but "host" is docker.
func (a *Agent) executor() string {
	if a.cfg.Executor == "host" {
		return "host"
	}
	return "docker"
}

func (a *Agent) capabilities() Capabilities {
	a.capsOnce.Do(func() {
		caps := probeCapabilities(a.cfg, a.dockerOK())
		if rep := a.selfCheckPtr.Load(); rep != nil {
			applySelfCheck(&caps, *rep)
		}
		a.capsPtr.Store(&caps)
	})
	if p := a.capsPtr.Load(); p != nil {
		return *p
	}
	return Capabilities{}
}

func (a *Agent) labels() []string {
	return a.labelsFor(runtime.GOOS, runtime.GOARCH)
}

// noteToolset folds the heartbeat-delivered toolset into agent state; a
// changed declaration sweeps immediately so drift shows up on the next
// beat rather than at the next interval.
func (a *Agent) noteToolset(ctx context.Context, declared []string, heal bool) {
	a.toolsetMu.Lock()
	changed := !slices.Equal(a.toolset, declared)
	a.toolset = append([]string(nil), declared...)
	a.toolsetHeal = heal
	a.toolsetMu.Unlock()
	if changed {
		a.sweepToolset(ctx)
	}
}

// sweepToolset diffs the declared toolset against the host PATH. Docker
// executors skip it — inside the runner container, LookPath sees the
// container's PATH, not the host's, and would report phantom drift. With
// toolsetHeal set (org self_heal=auto) missing tools install in the
// background and the next sweep reports the healed state.
func (a *Agent) sweepToolset(ctx context.Context) {
	a.toolsetMu.Lock()
	declared := append([]string(nil), a.toolset...)
	heal := a.toolsetHeal
	a.toolsetMu.Unlock()
	if a.executor() != "host" || len(declared) == 0 {
		a.toolsetMu.Lock()
		a.toolsetCache, a.toolsetValid = nil, a.executor() == "host" && len(declared) == 0
		a.toolsetMu.Unlock()
		return
	}
	missing := missingTools(declared)
	a.toolsetMu.Lock()
	a.toolsetCache, a.toolsetValid = missing, true
	a.toolsetMu.Unlock()
	if len(missing) > 0 {
		a.log.Warn("host toolset drift", zap.Strings("missing", missing), zap.Bool("heal", heal))
		if heal && a.toolsetHealDue(missing) {
			go a.healToolset(ctx, missing)
		}
	}
}

// toolsetHealDue decides whether a missing set may start a heal pass. A
// set never attempted — or one that changed since the last attempt
// (partial heal, new org declaration) — heals immediately; an identical
// set inside the cooldown means the last pass failed, and retrying now
// would just re-download the same tarballs.
func (a *Agent) toolsetHealDue(missing []string) bool {
	a.toolsetMu.Lock()
	defer a.toolsetMu.Unlock()
	if slices.Equal(missing, a.toolsetHealMiss) && time.Since(a.toolsetHealAt) < toolsetHealCooldown {
		return false
	}
	a.toolsetHealMiss = append([]string(nil), missing...)
	a.toolsetHealAt = time.Now()
	return true
}

// healToolset runs the curated install plan for each missing tool, then
// re-sweeps so the report reflects the healed state. Installs can take
// minutes (apt update, tarball fetch), so this runs off the heartbeat
// goroutine; ctx is the agent's run context so shutdown cancels mid-install.
func (a *Agent) healToolset(ctx context.Context, missing []string) {
	// Single-flight: two sweeps reporting different missing sets could
	// otherwise run installs concurrently (#373).
	if !a.healing.CompareAndSwap(false, true) {
		return
	}
	defer a.healing.Store(false)
	for _, name := range missing {
		// The generic package-manager fallback is Linux-only; on Windows a
		// tool without a curated plan cannot self-heal — skip the doomed
		// apt/apk attempt and name the gap instead. The tool stays in the
		// missing_tools report either way.
		if runtime.GOOS == "windows" {
			if _, ok := toolInstalls[name]; !ok {
				a.log.Warn("toolset tool has no windows install plan", zap.String("tool", name))
				continue
			}
		}
		if err := installHostTool(ctx, name); err != nil {
			a.log.Warn("toolset heal failed", zap.String("tool", name), zap.Error(err))
		} else {
			a.log.Info("toolset healed", zap.String("tool", name))
		}
	}
	a.sweepToolset(ctx)
}

// missingToolsReport hands the heartbeat the last sweep result. nil means
// "not reporting" — the control plane leaves the stored list alone; a
// non-nil empty list actively clears recorded drift.
func (a *Agent) missingToolsReport() *[]string {
	a.toolsetMu.Lock()
	defer a.toolsetMu.Unlock()
	if !a.toolsetValid {
		return nil
	}
	// []string{} not nil: a nil slice marshals to JSON null, which the
	// server reads as "no report" — healed drift would never clear.
	m := append([]string{}, a.toolsetCache...)
	return &m
}

// labelsFor computes the advertised label set for a platform. Split from
// labels() so tests can exercise the darwin mapping on a linux host.
func (a *Agent) labelsFor(goos, arch string) []string {
	base := []string{"self-hosted", "kern", goos + "-" + arch}
	switch arch {
	case "amd64":
		base = append(base, "x64")
	case "arm64":
		base = append(base, "arm64")
	}
	// OS-specific labels: linux runners also answer ubuntu-* workflow
	// selectors; darwin runners answer macos. Neither may leak onto the
	// other platform — a darwin runner claiming linux-* jobs was a real
	// scheduling hazard before this fix.
	switch goos {
	case "linux":
		base = append(base, "linux", "linux-"+arch)
		switch arch {
		case "amd64":
			base = append(base, "linux-x64", "ubuntu-latest", "ubuntu-24.04")
		case "arm64":
			base = append(base, "linux-arm64")
		}
	case "darwin":
		base = append(base, "macos")
	case "windows":
		// GitHub's windows-latest tracks the newest client/Server image;
		// versioned labels (windows-2022 etc.) stay opt-in via KERN_RUNNER_LABELS.
		base = append(base, "windows", "windows-latest")
	}
	// The docker label advertises container execution; a host-mode runner
	// must never carry it even if a daemon happens to be installed.
	if a.executor() == "docker" && a.dockerOK() {
		base = append(base, "docker")
	}
	// Security-profile capability labels: docker runners can execute both
	// the privileged profile (trusted/protected: root, writable rootfs,
	// docker socket) and the hardened sandbox profile (pull_request,
	// deployment, fork). Host executors never claim untrusted tiers, so they
	// advertise neither container profile.
	if a.executor() == "docker" {
		base = append(base, privilegedCapabilityLabel, sandboxedCapabilityLabel)
	}
	// kern-docker is the inverse capability: a usable docker CLI+daemon
	// inside host-executed jobs (image builds). Host executors only — the
	// docker label already means container execution, not CLI access.
	if a.executor() == "host" && a.dockerOK() {
		base = append(base, "kern-docker")
	}
	// Dedicated-pool runners keep only the implicit identity labels and any
	// capability labels below, so a systemd/privileged pool never claims
	// generic ubuntu-latest work meant for the main docker fleet.
	if a.cfg.LabelsOnly {
		filtered := make([]string, 0, 2)
		for _, l := range base {
			if l == "self-hosted" || l == "kern" {
				filtered = append(filtered, l)
			}
		}
		base = filtered
	}
	// A Linux host executor on a systemd host can run trusted jobs that need
	// systemd user scopes and the system bus.
	if goos == "linux" && a.executor() == "host" && hostSystemdProbe() {
		base = append(base, systemdCapabilityLabel)
	}
	// The runner's own name rides as a label so runs can pin a job to a
	// specific host — prime/cache-warming fan-outs and operator drills.
	seen := map[string]bool{}
	out := make([]string, 0, len(base)+len(a.cfg.Labels)+1)
	for _, l := range append(base, a.cfg.Name) {
		l = strings.TrimSpace(l)
		if l == "" || seen[l] {
			continue
		}
		seen[l] = true
		out = append(out, l)
	}
	for _, l := range fastCapabilityLabels(a.cfg, goos) {
		l = strings.TrimSpace(l)
		if l == "" || seen[l] {
			continue
		}
		seen[l] = true
		out = append(out, l)
	}
	for _, l := range a.cfg.Labels {
		l = strings.TrimSpace(l)
		if l == "" || seen[l] {
			continue
		}
		seen[l] = true
		out = append(out, l)
	}
	return out
}

// Run starts the heartbeat and worker loops and blocks until ctx is cancelled.
func (a *Agent) Run(ctx context.Context) error {
	if a.token == "" {
		if err := a.Register(ctx); err != nil {
			return err
		}
	}
	ctx, a.cancel = context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		a.heartbeatLoop(ctx)
	}()
	if a.cfg.Ephemeral {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.ephemeralLoop(ctx)
		}()
	}
	if a.executor() == "docker" {
		a.ensureCacheMountLink()
		if a.warmPool != nil {
			a.warmPool.start(ctx)
			defer a.warmPool.close()
		}
		if a.cfg.ImageMaxAge > 0 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				a.imageGCLoop(ctx)
			}()
		}
		if len(a.cfg.Prepull) > 0 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				a.prepullLoop(ctx)
			}()
		}
	}
	if seeds := a.cfg.ActionsPreseed; len(seeds) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.preseedActionsLoop(ctx, seeds)
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		a.diskGCLoop(ctx)
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		a.trashLoop(ctx)
	}()

	// Probe capabilities asynchronously on startup so heartbeats stay
	// sub-millisecond and never block on tool version subprocesses.
	go a.capabilities()
	wg.Add(1)
	go func() {
		defer wg.Done()
		a.selfCheckLoop(ctx)
	}()

	// Seed the first CPU delta baseline so the initial PSI check already has a
	// previous sample window once jobs begin.
	_, _ = a.hostCPUUtil()

	workers := max(a.cfg.Concurrency, a.cfg.MaxConcurrency)
	a.log.Info("runner ready",
		zap.Int("concurrency", a.cfg.Concurrency),
		zap.Int("max_concurrency", workers),
		zap.Strings("labels", a.labels()))
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			a.workerLoop(ctx, n)
		}(i)
	}
	for i := 0; i < a.cfg.LightSlots; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			a.lightWorkerLoop(ctx, n)
		}(i)
	}
	wg.Wait()
	return nil
}

func (a *Agent) wakeGates() {
	select {
	case a.gateWakeCh <- struct{}{}:
	default:
	}
	select {
	case a.hbWakeCh <- struct{}{}:
	default:
	}
}

func (a *Agent) trashWorkDir(dir string) {
	if a.trashCh != nil {
		select {
		case a.trashCh <- dir:
			return
		default:
		}
	}
	_ = os.RemoveAll(dir)
}

func (a *Agent) trashLoop(ctx context.Context) {
	if a.trashCh == nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case dir := <-a.trashCh:
			if err := os.RemoveAll(dir); err != nil {
				a.log.Warn("trash sweep: remove failed", zap.String("path", dir), zap.Error(err))
			}
		}
	}
}

// heartbeatInterval returns 10s jittered by +-15% (8.5s..11.5s) so fleet
// heartbeats do not synchronize into periodic thundering herds.
func heartbeatInterval() time.Duration {
	const base = 10 * time.Second
	const spread = int64(3 * time.Second) // -1.5s .. +1.5s
	return base - time.Duration(spread/2) + time.Duration(rand.Int64N(spread+1))
}

func (a *Agent) heartbeatLoop(ctx context.Context) {
	timer := time.NewTimer(heartbeatInterval())
	defer timer.Stop()
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-a.hbWakeCh:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		}
		timer.Reset(heartbeatInterval())
		resp, err := a.sendHeartbeat(ctx)
		if err != nil {
			failures++
			if failures%6 == 1 {
				a.log.Warn("heartbeat failed", zap.Error(err))
			}
			continue
		}
		failures = 0
		a.envMu.Lock()
		a.envOverrides = resp.Env
		a.envMu.Unlock()
		a.noteToolset(ctx, resp.Toolset, resp.ToolsetHeal)
		if resp.Deregistered {
			a.log.Info("runner deregistered; exiting")
			if a.cancel != nil {
				a.cancel()
			}
			return
		}
		// The server only offers an update when the runner opted in
		// (env self-update or the operator auto_update toggle), so an
		// offer alone is sufficient license to self-replace.
		if resp.Update != nil && !a.updating.Load() {
			go a.maybeSelfUpdate(ctx, resp.Update)
		}
		// Live-exec offers ride the heartbeat; one session per request,
		// only for jobs this runner is actively executing (#132).
		for _, offer := range resp.Exec {
			if _, dup := a.execSessions.LoadOrStore(offer.ID, struct{}{}); dup {
				continue
			}
			if _, active := a.activeJobs.Load(offer.JobID); !active {
				a.execSessions.Delete(offer.ID)
				continue
			}
			go a.execSession(ctx, offer)
		}
	}
}

func (a *Agent) heartbeatTimeout() time.Duration {
	if a.cfg.HeartbeatTimeout > 0 {
		return a.cfg.HeartbeatTimeout
	}
	return defaultHeartbeatTimeout
}

func (a *Agent) sendHeartbeat(ctx context.Context) (heartbeatResponse, error) {
	hctx, cancel := context.WithTimeout(ctx, a.heartbeatTimeout())
	defer cancel()
	sample := a.sampleHeartbeat()
	sample.SelfUpdate = a.cfg.SelfUpdate
	sample.Deregister = a.retire.Load()
	sample.ClaimsPaused = a.claimsPaused()
	sample.Labels = a.labels()
	sample.Concurrency = a.effectiveConcurrency()
	sample.HostGroup = a.cfg.HostGroup
	sample.HostCPUBudget = a.cfg.HostCPUBudget
	sample.HostMemBudgetBytes = a.cfg.HostMemBudgetBytes
	// Never block heartbeats on subprocess capability probes; send only the
	// cached snapshot populated during Register/Run startup.
	if caps := a.capsPtr.Load(); caps != nil {
		sample.Capabilities = caps
	}
	a.toolsetTicks++
	if a.toolsetTicks >= 30 {
		a.toolsetTicks = 0
		a.sweepToolset(ctx)
	}
	sample.MissingTools = a.missingToolsReport()
	return a.c.heartbeat(hctx, sample)
}

func (a *Agent) maybeSelfUpdate(ctx context.Context, offer *updateOffer) {
	if offer.Image == "" || time.Now().Unix() < a.nextUpdate.Load() {
		return
	}
	// Already at the offered version: skip the swap. Guards token-mode
	// runners against a stale runners.version server-side re-offering the
	// same release every hold window.
	if strings.TrimPrefix(offer.Version, "v") == strings.TrimPrefix(version.Version, "v") {
		return
	}
	if !a.updating.CompareAndSwap(false, true) {
		return
	}
	defer a.updating.Store(false)
	a.log.Info("runner self-update", zap.String("version", offer.Version), zap.String("image", offer.Image))
	uctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	busy := func() bool { return a.active.Load() != 0 || a.claiming.Load() != 0 }
	// The offer only arrives while the server sees this runner idle, but a
	// claim long-poll or job teardown can still be in flight here. Wait
	// briefly for busy() to clear instead of burning the attempt on a
	// transient — the 15-minute failure backoff otherwise stalls the whole
	// fleet's rollout (#412). updating stays set during the wait, which
	// also pauses new claims so the runner can actually go idle.
	if busy() {
		deadline := time.Now().Add(4 * time.Minute)
		for busy() && time.Now().Before(deadline) && ctx.Err() == nil {
			time.Sleep(5 * time.Second)
		}
	}
	var err error
	if inContainer() {
		err = applySelfUpdate(uctx, offer.Image, busy)
	} else {
		err = applyBinaryUpdate(uctx, offer.Version, offer.Binaries, busy)
	}
	if err != nil {
		a.log.Warn("self-update failed", zap.Error(err))
		reportCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_ = a.c.reportUpdateStatus(reportCtx, "failed", offer.Version, err.Error())
		cancel()
		a.nextUpdate.Store(time.Now().Add(selfUpdateHold).Unix())
	}
}

func (a *Agent) workerLoop(ctx context.Context, n int) {
	backoff := time.Second
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		if a.updating.Load() {
			sleepCtx(ctx, time.Second)
			continue
		}
		if a.overLoaded() {
			sleepOrWake(ctx, 5*time.Second, a.gateWakeCh)
			continue
		}
		if a.retire.Load() {
			// Ephemeral runner is draining: stop claiming so the
			// deregistration heartbeat is not racing fresh leases.
			sleepCtx(ctx, 5*time.Second)
			continue
		}
		if a.diskClaimPaused() {
			// The work-root filesystem is too full to write job workspaces —
			// claiming now would just fail later in prepare or mid-step.
			sleepOrWake(ctx, 30*time.Second, a.gateWakeCh)
			continue
		}
		if a.memClaimPaused() {
			// Host memory is at the floor — a claimed job would swap or
			// OOM-kill. Wait for headroom rather than take doomed work.
			sleepOrWake(ctx, 15*time.Second, a.gateWakeCh)
			continue
		}
		if n >= a.cfg.Concurrency {
			// Burst workers only claim when resources have clear headroom, and
			// ramp one slot above active load to avoid thundering bursts. The
			// reservation is atomic so two burst workers cannot both pass the
			// check and exceed the ramp ceiling.
			if !a.reserveBurstSlot() {
				sleepOrWake(ctx, 3*time.Second, a.gateWakeCh)
				continue
			}
		} else {
			// Mark the claim in flight: a 25s poll inside the busy() check let
			// self-update re-exec the runner mid-claim and burn the lease (#373).
			a.claiming.Add(1)
		}
		claim, err := a.c.claim(ctx, 25)
		if err != nil {
			a.claiming.Add(-1)
			if ctx.Err() != nil {
				return
			}
			a.log.Warn("claim failed", zap.Int("worker", n), zap.Error(err), zap.Duration("retry_in", backoff))
			sleepCtx(ctx, backoff)
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = time.Second
		if claim == nil {
			a.claiming.Add(-1)
			continue
		}
		// Promote to active before releasing the claiming mark so busy()
		// never reads both counters at zero with a job in hand.
		a.active.Add(1)
		a.claiming.Add(-1)
		a.executeJob(ctx, claim)
		a.active.Add(-1)
		a.lastActivity.Store(time.Now().UnixNano())
	}
}

// lightWorkerLoop drives fast-lane workers that only claim light jobs when
// pressure gates are green, keeping short checks moving behind heavy builds.
func (a *Agent) lightWorkerLoop(ctx context.Context, n int) {
	backoff := time.Second
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		if a.updating.Load() || a.retire.Load() {
			sleepCtx(ctx, 2*time.Second)
			continue
		}
		if a.overLoaded() || a.diskClaimPaused() || a.memClaimPaused() {
			sleepOrWake(ctx, 5*time.Second, a.gateWakeCh)
			continue
		}
		a.claiming.Add(1)
		claim, err := a.c.claimWithClass(ctx, 25, "light")
		if err != nil {
			a.claiming.Add(-1)
			if ctx.Err() != nil {
				return
			}
			a.log.Warn("light claim failed", zap.Int("light_worker", n), zap.Error(err), zap.Duration("retry_in", backoff))
			sleepCtx(ctx, backoff)
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = time.Second
		if claim == nil {
			a.claiming.Add(-1)
			continue
		}
		a.active.Add(1)
		a.claiming.Add(-1)
		a.executeJob(ctx, claim)
		a.active.Add(-1)
		a.lastActivity.Store(time.Now().UnixNano())
	}
}

// ephemeralLoop latches the retire flag once the runner has been continuously
// idle (no active jobs, no claim in flight) for EphemeralIdle. Heartbeats then
// carry the deregister request until the control plane confirms deletion.
func (a *Agent) ephemeralLoop(ctx context.Context) {
	idle := a.cfg.EphemeralIdle
	if idle <= 0 {
		idle = 2 * time.Minute
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if a.active.Load() != 0 || a.claiming.Load() != 0 || a.retire.Load() {
			continue
		}
		if time.Since(time.Unix(0, a.lastActivity.Load())) < idle {
			continue
		}
		a.retire.Store(true)
		a.log.Info("ephemeral idle timeout; requesting deregistration", zap.Duration("idle", idle))
	}
}

// claimsPaused renders the engaged claim gates as a comma-joined reason for
// the heartbeat, in the same order the worker loop consults them. The
// disk/memory latches are written by the gate probes themselves so the
// heartbeat reports the last decision, not a fresh probe.
func (a *Agent) claimsPaused() string {
	var gates []string
	if a.updating.Load() {
		gates = append(gates, "updating")
	}
	if a.retire.Load() {
		gates = append(gates, "retire")
	}
	if a.overLoaded() {
		gates = append(gates, "overload")
	}
	if a.diskPaused.Load() {
		gates = append(gates, "disk")
	}
	if a.memPaused.Load() {
		gates = append(gates, "memory")
	}
	return strings.Join(gates, ",")
}

// diskSpaceFn stubs the filesystem probe in tests.
var diskSpaceFn = diskSpace

// diskClaimResumeMarginPct is the hysteresis band above DiskMinFreePct the
// filesystem must recover to before claims resume. Without it a volume
// hovering at the threshold flaps claims on and off every probe.
const diskClaimResumeMarginPct = 3.0

// diskClaimPaused reports whether claims should pause because the work-root
// filesystem has less than Config.DiskMinFreePct free (#210). The same
// threshold drives the docker reclaim sweep in diskGCLoop — a runner that
// cannot write cannot execute jobs, and every claimed-then-failed job just
// requeues on a fleet that may be equally full.
func (a *Agent) diskClaimPaused() bool {
	free, total := diskSpaceFn(a.cfg.WorkRoot)
	// While latched, demand the higher resume threshold so boundary noise
	// cannot oscillate the gate. DiskMinFreePct <= 0 never latches, so the
	// Load() branch cannot resurrect a disabled check.
	pct := a.cfg.DiskMinFreePct
	if a.diskPaused.Load() {
		pct += diskClaimResumeMarginPct
	}
	if !diskUnderPressure(free, total, pct) {
		if a.diskPaused.CompareAndSwap(true, false) {
			a.log.Info("disk pressure cleared: resuming claims")
			a.wakeGates()
		}
		return false
	}
	if a.diskPaused.CompareAndSwap(false, true) {
		a.log.Warn("disk pressure: pausing job claims",
			zap.Int64("free_bytes", free), zap.Int64("total_bytes", total),
			zap.Float64("min_free_pct", a.cfg.DiskMinFreePct))
	}
	// Wake the GC loop on every pressure probe, not only on the latch edge:
	// a sweep that ran while a job was active defers cache/image reclaim, so
	// the next probe after the last job finishes must trigger the deep pass
	// rather than waiting up to 15 minutes for the periodic tick.
	select {
	case a.pruneCh <- struct{}{}:
	default:
	}
	return true
}

// memAvailableFn stubs the memory probe in tests.
var memAvailableFn = memAvailable

// cgroupCurrentFn stubs the agent's own cgroup usage probe in tests.
var cgroupCurrentFn = cgroupCurrent

// reportedMemoryBytes is the memory_bytes sent at registration: the
// declared budget when set (#458), else the host probe.
func (a *Agent) reportedMemoryBytes() int64 {
	if a.cfg.MemLimitBytes > 0 {
		return a.cfg.MemLimitBytes
	}
	return totalMemory()
}

// memAvailable resolves claim-gate headroom. With a declared budget it is
// limit - agent cgroup current - running job containers' current usage;
// any unreadable leg falls back to the host probe rather than pausing (or
// admitting) on a guessed number.
func (a *Agent) memAvailable() (int64, bool) {
	limit := a.cfg.MemLimitBytes
	if limit <= 0 {
		return memAvailableFn()
	}
	own, ok := cgroupCurrentFn()
	if !ok {
		return memAvailableFn()
	}
	used := own
	failed := false
	a.jobContainers.Range(func(k, v any) bool {
		name, _ := v.(string)
		if name == "" {
			return true
		}
		if mv, ok := a.jobMetrics.Load(k); ok {
			if jm, ok := mv.(*jobMetrics); ok {
				if mem, ok := jm.recentMem(30 * time.Second); ok {
					used += mem
					return used < limit
				}
			}
		}
		mem, ok := dockerMemUsageFn(name)
		if !ok {
			failed = true
			return false
		}
		used += mem
		return used < limit
	})
	if failed {
		return memAvailableFn()
	}
	if used >= limit {
		return 0, true
	}
	return limit - used, true
}

// memClaimPaused reports whether claims should pause because
// MemAvailable is under Config.MemMinFreeBytes. The load gate covers CPU
// saturation; this covers the other half of the incident shape — a heavy
// build (Gradle-class) that pushes the host into swap and OOM-kills
// whatever hits its cgroup ceiling first, job or neighbour.
func (a *Agent) memClaimPaused() bool {
	floor := a.cfg.MemMinFreeBytes
	if floor <= 0 {
		return false
	}
	avail, ok := a.memAvailable()
	if !ok || avail >= floor {
		if a.memPaused.CompareAndSwap(true, false) {
			a.log.Info("memory pressure cleared: resuming claims")
			a.wakeGates()
		}
		return false
	}
	if a.memPaused.CompareAndSwap(false, true) {
		a.log.Warn("memory pressure: pausing job claims",
			zap.Int64("available_bytes", avail), zap.Int64("floor_bytes", floor))
	}
	return true
}

// jobErrorHint annotates runner-side failure signatures that never reach a
// step — prepare, checkout and image-pull errors land in the job error as
// raw text (#209). ENOSPC gets the live free-space reading so the operator
// can tell real exhaustion from a stale report.
func jobErrorHint(msg, workRoot string) string {
	if !strings.Contains(strings.ToLower(msg), "no space left on device") {
		return msg
	}
	free, total := diskSpaceFn(workRoot)
	return fmt.Sprintf("%s — runner disk full: %d MiB free of %d MiB on the work-root filesystem",
		msg, free/(1<<20), total/(1<<20))
}

// loadAvg1Fn and cpusVisibleFn stub the host probes in tests.
var (
	loadAvg1Fn        = loadAvg1
	cpusVisibleFn     = cpusVisible
	cpuCountersFn     = cpuCounters
	cgroupPressuresFn = cgroupPressures
	hostCPUUtilFn     = func(a *Agent) (float64, bool) { return a.hostCPUUtil() }
)

// hostCPUUtil returns cgroup-scoped (when cpu.max is bounded) or host CPU busy
// percentage. Samples are cached for cpuSampleMinWindow so concurrent workers
// and heartbeats do not collapse the delta window to milliseconds.
func (a *Agent) hostCPUUtil() (float64, bool) {
	a.cpuUtilMu.Lock()
	defer a.cpuUtilMu.Unlock()
	now := cpuNowFn()
	if a.cpuHasLast && cpuSampleMinWindow > 0 && now.Sub(a.cpuLastAt) < cpuSampleMinWindow {
		return a.cpuLastPct, true
	}
	if usage, quotaCores, ok := cgroupCPUQuotaCountersFn(); ok && quotaCores > 0 {
		if !a.cpuHasCgroupPrev || usage < a.cpuPrevUsageUsec || !now.After(a.cpuPrevWall) {
			a.cpuPrevUsageUsec, a.cpuPrevWall, a.cpuHasCgroupPrev = usage, now, true
			return a.cpuLastPct, a.cpuHasLast
		}
		deltaWallUsec := float64(now.Sub(a.cpuPrevWall)) / float64(time.Microsecond)
		deltaUsage := float64(usage - a.cpuPrevUsageUsec)
		a.cpuPrevUsageUsec, a.cpuPrevWall = usage, now
		if deltaWallUsec <= 0 {
			return a.cpuLastPct, a.cpuHasLast
		}
		pct := max(0, min(100, deltaUsage/(deltaWallUsec*quotaCores)*100))
		a.cpuLastPct, a.cpuLastAt, a.cpuHasLast = pct, now, true
		return pct, true
	}
	busy, total, ok := cpuCountersFn()
	if !ok {
		return a.cpuLastPct, a.cpuHasLast
	}
	if !a.cpuUtilHasPrev || busy < a.cpuPrevBusy {
		a.cpuPrevBusy, a.cpuPrevTotal, a.cpuUtilHasPrev = busy, total, true
		return a.cpuLastPct, a.cpuHasLast
	}
	if total <= a.cpuPrevTotal {
		return a.cpuLastPct, a.cpuHasLast
	}
	busyDelta := busy - a.cpuPrevBusy
	totalDelta := total - a.cpuPrevTotal
	a.cpuPrevBusy, a.cpuPrevTotal = busy, total
	pct := float64(busyDelta) / float64(totalDelta) * 100
	a.cpuLastPct, a.cpuLastAt, a.cpuHasLast = pct, now, true
	return pct, true
}

// burstSlotAllowed reports whether an elastic burst slot above Concurrency may
// claim work without pushing the runner into contention. Unknown CPU or
// memory readings deny burst capacity rather than granting it blindly.
func (a *Agent) burstSlotAllowed() bool {
	if a.updating.Load() || a.retire.Load() || a.diskPaused.Load() || a.memPaused.Load() || a.overLoaded() {
		return false
	}
	if util, ok := hostCPUUtilFn(a); !ok || util >= burstCPUMaxPct {
		return false
	}
	if a.cfg.PsiGate > 0 {
		if p, ok := cgroupPressuresFn(); ok {
			ioGate := a.ioPsiGate()
			if p.Memory >= a.cfg.PsiGate/2 || (ioGate > 0 && p.IOAvg60 >= ioGate/2) {
				return false
			}
		}
	}
	if a.cfg.MemMinFreeBytes > 0 {
		if avail, ok := a.memAvailable(); !ok || avail < 2*a.cfg.MemMinFreeBytes {
			return false
		}
	}
	return true
}

// burstRampAt caps elastic concurrency at one slot above active load.
func (a *Agent) burstRampAt(active int) int {
	base := a.cfg.Concurrency
	if base <= 0 {
		base = 1
	}
	if a.cfg.MaxConcurrency <= base {
		return base
	}
	return max(base, min(a.cfg.MaxConcurrency, active+1))
}

// effectiveConcurrency reports the slot count advertised on heartbeats and
// enforced by burst workers. It ramps at most +1 above active load while
// burstSlotAllowed holds.
func (a *Agent) effectiveConcurrency() int {
	base := a.cfg.Concurrency
	if base <= 0 {
		base = 1
	}
	if a.cfg.MaxConcurrency <= base || !a.burstSlotAllowed() {
		return base
	}
	return a.burstRampAt(int(a.active.Load()))
}

// reserveBurstSlot atomically reserves one in-flight claim mark for a burst
// worker when active load plus in-flight claims is below the ramp ceiling.
func (a *Agent) reserveBurstSlot() bool {
	if a.cfg.MaxConcurrency <= max(a.cfg.Concurrency, 1) || !a.burstSlotAllowed() {
		return false
	}
	for {
		active := int(a.active.Load())
		claiming := a.claiming.Load()
		if active+int(claiming) >= a.burstRampAt(active) {
			return false
		}
		if a.claiming.CompareAndSwap(claiming, claiming+1) {
			return true
		}
	}
}

// overLoaded reports whether the claim gate is engaged: loadavg1 above
// MaxLoadPerCPU per CPU means the host is saturated and new work would only
// slow the jobs already running. The CPU count comes from /proc/cpuinfo —
// the same kernel that publishes loadavg — not the container's cpuset.
// With PsiGate >0 and readable cgroup v2 PSI files the probe switches to
// per-cgroup pressure instead: loadavg is host-wide inside an LXC, so a
// saturated neighbour used to pause every runner on the hypervisor.
//
// CPU PSI at the container root also counts job containers throttled by
// their own --cpus quota. When a slot is free and the host still has CPU
// headroom, that self-inflicted pressure must not block the free slot;
// memory/IO pressure and CPU pressure on a busy host still gate claims.
func (a *Agent) ioPsiGate() float64 {
	if a.cfg.IOPsiGateDisabled {
		return 0
	}
	if a.cfg.IOPsiGate > 0 {
		return a.cfg.IOPsiGate
	}
	if a.cfg.PsiGate > 0 {
		return max(a.cfg.PsiGate*2, 50)
	}
	return 0
}

func (a *Agent) overLoaded() bool {
	if a.cfg.PsiGate > 0 {
		if p, ok := cgroupPressuresFn(); ok {
			cpuOrMem := max(p.CPU, p.Memory)
			util, utilOK := hostCPUUtilFn(a)
			if p.CPU > a.cfg.PsiGate && p.CPU >= p.Memory {
				active := int(a.active.Load())
				if a.cfg.Concurrency > 0 && active > 0 && active < a.cfg.Concurrency &&
					utilOK && util < psiCPUHostUtilGatePct {
					cpuOrMem = p.Memory
				}
			}
			ioGate := a.ioPsiGate()
			ioOver := ioGate > 0 && p.IOAvg60 > ioGate
			if cpuOrMem <= a.cfg.PsiGate && !ioOver {
				if a.loadPaused.CompareAndSwap(true, false) {
					a.log.Info("psi pressure cleared: resuming claims")
					a.wakeGates()
				}
				return false
			}
			if a.loadPaused.CompareAndSwap(false, true) {
				a.log.Warn("psi pressure: pausing claims",
					zap.Float64("pressure_avg10", cpuOrMem),
					zap.Float64("cpu_pressure", p.CPU),
					zap.Float64("memory_pressure", p.Memory),
					zap.Float64("io_pressure", p.IO),
					zap.Float64("io_pressure_avg60", p.IOAvg60),
					zap.Float64("io_gate", ioGate),
					zap.Float64("host_cpu_pct", util),
					zap.Bool("host_cpu_known", utilOK),
					zap.Float64("gate", a.cfg.PsiGate))
			}
			return true
		}
	}
	if a.cfg.MaxLoadPerCPU <= 0 {
		return false
	}
	load, ok := loadAvg1Fn()
	gate := a.cfg.MaxLoadPerCPU * float64(cpusVisibleFn())
	if !ok || load <= gate {
		if a.loadPaused.CompareAndSwap(true, false) {
			a.log.Info("load cleared: resuming claims")
			a.wakeGates()
		}
		return false
	}
	if a.loadPaused.CompareAndSwap(false, true) {
		a.log.Warn("load gate: host saturated, pausing claims",
			zap.Float64("loadavg1", load), zap.Float64("gate", gate))
	}
	return true
}

func (a *Agent) executeJob(ctx context.Context, claim *Claim) {
	log := a.log.With(zap.String("job_id", claim.Job.ID), zap.String("job", claim.Job.Name),
		zap.String("run_id", claim.Run.ID), zap.Int("worker", 0))
	log.Info("job claimed", zap.String("image", claim.Job.Image))
	a.activeJobs.Store(claim.Job.ID, struct{}{})
	defer a.activeJobs.Delete(claim.Job.ID)

	jobCtx := ctx
	var cancel context.CancelFunc
	if claim.Job.TimeoutSeconds > 0 {
		jobCtx, cancel = context.WithTimeout(ctx, time.Duration(claim.Job.TimeoutSeconds)*time.Second)
	} else {
		jobCtx, cancel = context.WithCancel(ctx)
	}
	defer cancel()
	// Continue the control plane's trace as a child span when the claim
	// carried a traceparent and a tracer provider is configured (R7.4).
	jobCtx = telemetry.ExtractTraceparent(jobCtx, claim.Traceparent)
	jobCtx, jobSpan := telemetry.StartSpan(jobCtx, "kern.job",
		attribute.String("kern.job.id", claim.Job.ID),
		attribute.String("kern.job.name", claim.Job.Name),
		attribute.String("kern.run.id", claim.Run.ID))
	defer jobSpan.End()

	conclusion := "failure"
	errMsg := ""
	var outputs map[string]string
	var metrics json.RawMessage
	defer func() {
		if r := recover(); r != nil {
			errMsg = fmt.Sprintf("runner panic: %v", r)
			conclusion = "failure"
			log.Error("panic while executing job", zap.Any("panic", r))
		}
		if err := finishJobWithRetry(3, 30*time.Second, 2*time.Second, time.Sleep, log, func(fctx context.Context) error {
			return a.c.finishJob(fctx, claim.Job.ID, conclusion, outputs, errMsg, metrics)
		}); err != nil {
			log.Error("finish job", zap.Error(err))
		}
	}()

	result, outs, met, err := a.runSteps(jobCtx, log, claim)
	outputs = outs
	metrics = met
	if err != nil {
		errMsg = jobErrorHint(err.Error(), a.cfg.WorkRoot)
		if jobCtx.Err() == context.DeadlineExceeded {
			errMsg = "job timed out"
		}
		if jobCtx.Err() == context.Canceled && !strings.Contains(errMsg, "cancelled") {
			errMsg = "job cancelled"
		}
		log.Warn("job failed", zap.String("error", errMsg))
		if strings.Contains(errMsg, "cancelled") || jobCtx.Err() == context.Canceled {
			conclusion = "cancelled"
		}
		return
	}
	conclusion = result
}

// finishJobWithRetry retries transient /finish failures with exponential backoff
// and treats a 409 Conflict on retries as idempotent success when an earlier
// timed-out request committed on the control plane.
func finishJobWithRetry(attempts int, perAttempt, baseDelay time.Duration, sleep func(time.Duration), log *zap.Logger, fn func(context.Context) error) error {
	if attempts < 1 {
		attempts = 1
	}
	if sleep == nil {
		sleep = time.Sleep
	}
	var err error
	for attempt := 1; attempt <= attempts; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), perAttempt)
		err = fn(ctx)
		cancel()
		if err == nil {
			return nil
		}
		var apiErr *APIError
		if errors.As(err, &apiErr) {
			if attempt > 1 && apiErr.Status == http.StatusConflict {
				if log != nil {
					log.Info("finish job retry saw 409; previous attempt likely committed", zap.Int("attempt", attempt))
				}
				return nil
			}
			if apiErr.Status >= 400 && apiErr.Status < 500 && apiErr.Status != http.StatusTooManyRequests {
				return err
			}
		}
		if attempt == attempts {
			return err
		}
		delay := baseDelay << (attempt - 1)
		if log != nil {
			log.Warn("finish job attempt failed; retrying", zap.Int("attempt", attempt), zap.Duration("delay", delay), zap.Error(err))
		}
		sleep(delay)
	}
	return err
}

// runSteps executes the compiled step list and returns the conclusion plus job outputs.
func (a *Agent) runSteps(ctx context.Context, log *zap.Logger, claim *Claim) (status string, outs map[string]string, met json.RawMessage, err error) {
	jobStart := time.Now()
	secrets, vars, blocked, err := a.c.jobSecrets(ctx, claim.Job.ID)
	if err != nil {
		return "", nil, nil, fmt.Errorf("fetch secrets: %w", err)
	}
	if blocked {
		log.Info("run is untrusted; secrets withheld")
	}

	exec, err := newJobExecutor(a.cfg, a.c, claim, secrets, vars, log)
	if err != nil {
		return "", nil, nil, err
	}
	exec.sweepOrphans = func(ctx context.Context) { a.sweepOrphanServices(ctx) }
	exec.warm = a.warmPool
	exec.onMetrics = func(m *jobMetrics) { a.jobMetrics.Store(claim.Job.ID, m) }
	defer a.jobMetrics.Delete(claim.Job.ID)
	exec.trashFn = a.trashWorkDir
	exec.soloRunnerActive = func() bool { return a.active.Load() <= 1 }
	exec.overloadActive = func() bool { return a.overLoaded() }
	a.envMu.RLock()
	exec.runnerEnv = a.envOverrides
	a.envMu.RUnlock()
	// Refuse an explicit privileged-runtime request on a sandboxed trust
	// tier before pulling an image or starting a container: a clear
	// privilege_required diagnosis, never a silent downgrade.
	if d := exec.privilegePreflight(); d != nil {
		exec.failPreflight(ctx, d)
		return "", nil, nil, fmt.Errorf("%s: %s", d.Kind, d.Summary)
	}
	if d := exec.systemdPreflight(); d != nil {
		exec.failPreflight(ctx, d)
		return "", nil, nil, fmt.Errorf("%s: %s", d.Kind, d.Summary)
	}
	// queue_ms covers claim-to-prepare overhead on the runner side: secrets
	// fetch, executor construction, work-root init. The server-side queue
	// wait (queued_at -> started_at) is already on the job row.
	exec.phases.set("queue", time.Since(jobStart).Milliseconds())
	defer exec.cleanup()
	defer func() {
		exec.phases.set("total", time.Since(jobStart).Milliseconds())
		phases := exec.phases.snapshot()
		if exec.metrics != nil {
			exec.metrics.mu.Lock()
			exec.metrics.Phases = &phases
			exec.metrics.mu.Unlock()
			met = exec.metrics.json()
		} else {
			// Host executor: no docker sampler, but phases still matter.
			met, _ = json.Marshal(map[string]any{"phases": phases})
		}
	}()

	if err := exec.prepare(ctx); err != nil {
		return "", nil, nil, err
	}
	if len(claim.Steps) > 0 {
		exec.logEnvAudit(claim.Steps[0])
	}

	// The container is up: publish its name so heartbeat-delivered exec
	// requests can docker exec into it. Host executors store "" — their
	// sessions are refused (no container boundary to enter).
	container := ""
	if !exec.host {
		container = exec.container
	}
	a.jobContainers.Store(claim.Job.ID, container)
	defer a.jobContainers.Delete(claim.Job.ID)

	// GitHub's job-setup phase: every declared pre hook runs before the first
	// step. Remote actions download now — the "prepare required actions" pass.
	exec.runPreHooks(ctx)

	jobStatus := "success"
	exec.phases.start("exec")
	for _, step := range claim.Steps {
		if ctx.Err() != nil {
			exec.phases.stop("exec")
			_ = a.c.finishStep(context.Background(), claim.Job.ID, step.Number, "cancelled", 0, nil, nil)
			return "cancelled", nil, nil, ctx.Err()
		}
		stepCtx, stepSpan := telemetry.StartSpan(ctx, "kern.step",
			attribute.String("kern.step.name", step.Name),
			attribute.Int("kern.step.number", step.Number))
		conclusion, stepErr := exec.runStep(stepCtx, step)
		stepSpan.End()
		if stepErr != nil {
			exec.phases.stop("exec")
			return "", nil, nil, stepErr
		}
		switch conclusion {
		case "failure":
			jobStatus = "failure"
		case "cancelled":
			jobStatus = "cancelled"
		}
		// On failure, keep walking the list: remaining steps go through
		// stepCondition, which records them as skipped unless their `if:`
		// (e.g. always(), failure()) lets them run. Cancellation hard-stops.
		if conclusion == "cancelled" {
			break
		}
	}
	exec.phases.stop("exec")

	// Deferred actions/cache saves run at job end (GitHub's post-job phase) so
	// every step has contributed to the workspace. Cancellation skips them.
	if jobStatus != "cancelled" {
		// Registered post hooks pop LIFO first — a failed post fails the job
		// but never stops the remaining hooks.
		if !exec.runPostHooks(ctx) {
			jobStatus = "failure"
		}
		exec.saveCaches()
	}

	var outputs map[string]string
	if len(claim.Job.OutputsSpec) > 0 {
		outputs = exec.evaluateOutputs(jobStatus)
	}
	// Ingest recognized workspace test reports before the job leaves the
	// leased state; this is best-effort and never changes the conclusion.
	if jobStatus != "cancelled" {
		if ierr := exec.ingestTestReports(ctx); ierr != nil {
			log.Warn("ingest test reports", zap.Error(ierr))
		}
	}
	// Stop lease/cancel watchers before executeJob posts finishJob so no
	// cancel-check races a completed job into a 404.
	exec.goStop()
	return jobStatus, outputs, nil, nil
}

func sleepCtx(ctx context.Context, d time.Duration) {

	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func sleepOrWake(ctx context.Context, d time.Duration, wake <-chan struct{}) {
	if wake == nil {
		sleepCtx(ctx, d)
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-wake:
	case <-t.C:
	}
}

func dockerAvailable() bool {
	return exec.Command("docker", "version", "--format", "{{.Server.Version}}").Run() == nil
}

// hostDaemonAlive backs the daemon_gone diagnosis: true while dockerd
// answers, and — critically — true when no docker client exists at all.
// A host without the binary never promised a daemon, so daemon-looking
// errors in a step's tail there are the job's own tooling, not dead infra.
func hostDaemonAlive() bool {
	if _, err := exec.LookPath("docker"); err != nil {
		return true
	}
	return dockerAvailable()
}

// dockerOK reports whether a docker daemon answers on this host, probed once.
func (a *Agent) dockerOK() bool {
	a.dockerOnce.Do(func() {
		a.dockerOKV = dockerAvailable()
		if a.dockerFn != nil {
			a.dockerOKV = a.dockerFn()
		}
	})
	return a.dockerOKV
}

func totalMemory() int64 {
	total, _, _ := memInfo()
	return total
}
