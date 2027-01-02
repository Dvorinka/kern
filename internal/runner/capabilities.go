package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Capabilities summarizes the hardware, kernel features, and preinstalled
// toolchains discovered automatically on a runner host.
type Capabilities struct {
	CPUs          int               `json:"cpus"`
	QuotaCPUs     float64           `json:"quota_cpus,omitempty"`
	MemoryBytes   int64             `json:"memory_bytes"`
	DiskFreeBytes int64             `json:"disk_free_bytes"`
	Docker        bool              `json:"docker"`
	BuildKit      bool              `json:"buildkit"`
	Podman        bool              `json:"podman"`
	Systemd       bool              `json:"systemd"`
	KVM           bool              `json:"kvm"`
	GPU           bool              `json:"gpu"`
	AndroidSDK    bool              `json:"android_sdk"`
	WarmPool      bool              `json:"warm_pool"`
	Tools         map[string]string `json:"tools,omitempty"`
	// SelfCheck carries runner-side health findings (broken warm pool slots,
	// stale workspaces, corrupt git mirrors, unwritable cache); nil/empty when
	// healthy.
	SelfCheck       []string `json:"self_check,omitempty"`
	StaleWorkspaces int      `json:"stale_workspaces,omitempty"`
	BrokenMirrors   int      `json:"broken_mirrors,omitempty"`
	WarmPoolIdle    int      `json:"warm_pool_idle,omitempty"`
}

// probeCapabilities detects host capabilities with short bounded timeouts so
// registration and startup never stall.
func probeCapabilities(cfg Config, hasDocker bool) Capabilities {
	caps := Capabilities{
		CPUs:        runtime.NumCPU(),
		MemoryBytes: probeMemBytes(cfg),
		Docker:      hasDocker,
		WarmPool:    cfg.WarmPool > 0,
		Tools:       map[string]string{},
	}
	free, _ := diskSpaceFn(cfg.WorkRoot)
	caps.DiskFreeBytes = free
	if quota, ok := probeQuotaCPUs(); ok {
		caps.QuotaCPUs = quota
	}
	if hasDocker {
		caps.BuildKit = probeCmdOK("docker", "buildx", "version")
	}
	caps.Podman = probeCmdOK("podman", "--version")
	if runtime.GOOS == "linux" {
		if _, err := os.Stat("/dev/kvm"); err == nil {
			caps.KVM = true
		}
		if hasGPUDevice() {
			caps.GPU = true
		}
		caps.Systemd = probeCmdOK("systemctl", "--user", "--version")
	}
	if cfg.WorkRoot != "" && pathExists(filepath.Join(cfg.WorkRoot, "_android-sdk", ".complete")) {
		caps.AndroidSDK = true
	}
	for _, bin := range []string{"go", "node", "pnpm", "cargo", "python3", "java"} {
		if p, err := exec.LookPath(bin); err == nil && p != "" {
			if ver := probeToolVersion(bin); ver != "" {
				caps.Tools[bin] = ver
			}
		}
	}
	if len(caps.Tools) == 0 {
		caps.Tools = nil
	}
	return caps
}

func probeMemBytes(cfg Config) int64 {
	if cfg.MemLimitBytes > 0 {
		return cfg.MemLimitBytes
	}
	if total, _, ok := memInfo(); ok && total > 0 {
		return total
	}
	return 0
}

func probeQuotaCPUs() (float64, bool) {
	_, quotaCores, ok := cgroupCPUQuotaCountersFn()
	if !ok || quotaCores <= 0 {
		return 0, false
	}
	return quotaCores, true
}

func hasGPUDevice() bool {
	if _, err := os.Stat("/dev/nvidia0"); err == nil {
		return true
	}
	matches, _ := filepath.Glob("/dev/dri/renderD*")
	return len(matches) > 0
}

func probeCmdOK(name string, args ...string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).Run() == nil
}

func probeToolVersion(bin string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	flag := "--version"
	if bin == "go" {
		flag = "version"
	} else if bin == "java" {
		flag = "-version"
	}
	out, err := exec.CommandContext(ctx, bin, flag).CombinedOutput()
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if len(line) > 80 {
		line = line[:80]
	}
	return strings.TrimSpace(line)
}

// autoCapabilityLabels turns safe detected capabilities into schedulable
// labels. Opt-in LabelsOnly runners suppress auto-labels.
func autoCapabilityLabels(caps Capabilities, labelsOnly bool) []string {
	if labelsOnly {
		return nil
	}
	var out []string
	if caps.KVM {
		out = append(out, "kern-kvm")
	}
	if caps.GPU {
		out = append(out, "kern-gpu")
	}
	if caps.AndroidSDK {
		out = append(out, "kern-android")
	}
	if caps.BuildKit {
		out = append(out, "kern-buildkit")
	}
	return out
}

// fastCapabilityLabels performs zero-subprocess filesystem probes so
// labelsFor stays instantaneous and OS-isolated in unit tests.
func fastCapabilityLabels(cfg Config, goos string) []string {
	if cfg.LabelsOnly || cfg.WorkRoot == "" {
		return nil
	}
	var out []string
	if goos == "linux" && runtime.GOOS == "linux" {
		if _, err := os.Stat("/dev/kvm"); err == nil {
			out = append(out, "kern-kvm")
		}
		if hasGPUDevice() {
			out = append(out, "kern-gpu")
		}
	}
	if pathExists(filepath.Join(cfg.WorkRoot, "_android-sdk", ".complete")) {
		out = append(out, "kern-android")
	}
	return out
}
