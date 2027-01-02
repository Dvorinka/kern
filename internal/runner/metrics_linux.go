//go:build linux

package runner

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const cgroupV2Root = "/sys/fs/cgroup"

// cgroupSelfPath returns this process's cgroup v2 path from /proc/self/cgroup.
// A private cgroup namespace reports "/", while a host namespace reports the
// full hierarchy path (for example "/lxc.payload.903/system.slice/docker-x").
func cgroupSelfPath() string {
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return "/"
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "0::") {
			p := strings.TrimPrefix(line, "0::")
			if p == "" {
				return "/"
			}
			return p
		}
	}
	return "/"
}

// cgroupScopePath returns the cgroup subtree whose PSI and limits describe the
// runner's own workload. A containerized agent on a host with --cgroupns host
// sees the host root in /sys/fs/cgroup; inside an LXC that would make a noisy
// neighbour pause every runner on the hypervisor. The LXC container cgroup
// (lxc.payload.<id> or lxc/<id>) is the widest subtree that contains every job
// container on that runner without crossing into other tenants.
func cgroupScopePath(self string) string {
	clean := filepath.Clean("/" + self)
	parts := strings.Split(strings.TrimPrefix(clean, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		return "/"
	}
	if strings.HasPrefix(parts[0], "lxc.payload.") && len(parts[0]) > len("lxc.payload.") {
		return "/" + parts[0]
	}
	if parts[0] == "lxc" && len(parts) >= 2 && parts[1] != "" {
		return "/lxc/" + parts[1]
	}
	return "/"
}

func cgroupSelfDir() string {
	p := cgroupSelfPath()
	if p == "/" {
		return cgroupV2Root
	}
	return filepath.Join(cgroupV2Root, strings.TrimPrefix(p, "/"))
}

func cgroupScopeDir() string {
	p := cgroupScopePath(cgroupSelfPath())
	if p == "/" {
		return cgroupV2Root
	}
	return filepath.Join(cgroupV2Root, strings.TrimPrefix(p, "/"))
}

// parseCPUQuotaCounters extracts cgroup v2 usage_usec and bounded CPU quota
// cores (quota/period) from cpu.max and cpu.stat contents. Unbounded ("max")
// quotas return ok=false so callers fall back to host /proc/stat.
func parseCPUQuotaCounters(maxBody, statBody string) (usageUsec uint64, quotaCores float64, ok bool) {
	maxFields := strings.Fields(maxBody)
	if len(maxFields) < 2 || maxFields[0] == "max" {
		return 0, 0, false
	}
	quota, err := strconv.ParseFloat(maxFields[0], 64)
	if err != nil || quota <= 0 {
		return 0, 0, false
	}
	period, err := strconv.ParseFloat(maxFields[1], 64)
	if err != nil || period <= 0 {
		return 0, 0, false
	}
	for _, line := range strings.Split(statBody, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "usage_usec" {
			v, err := strconv.ParseUint(fields[1], 10, 64)
			if err != nil {
				return 0, 0, false
			}
			return v, quota / period, true
		}
	}
	return 0, 0, false
}

// cgroupCPUQuotaCounters reads usage_usec and quota cores at the runner's
// workload cgroup scope. ok=false when unbounded or unreadable.
func cgroupCPUQuotaCounters() (usageUsec uint64, quotaCores float64, ok bool) {
	dir := cgroupScopeDir()
	maxData, err := os.ReadFile(filepath.Join(dir, "cpu.max"))
	if err != nil {
		return 0, 0, false
	}
	statData, err := os.ReadFile(filepath.Join(dir, "cpu.stat"))
	if err != nil {
		return 0, 0, false
	}
	return parseCPUQuotaCounters(string(maxData), string(statData))
}

// cpuCounters reads the aggregate "cpu" line of /proc/stat. busy is everything
// except idle+iowait.
func cpuCounters() (busy, total uint64, ok bool) {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		var user, nice, system, idle, iowait, irq, softirq, steal uint64
		fields := strings.Fields(line[4:])
		vals := []*uint64{&user, &nice, &system, &idle, &iowait, &irq, &softirq, &steal}
		for i, f := range fields {
			if i >= len(vals) {
				break
			}
			*vals[i], _ = strconv.ParseUint(f, 10, 64)
		}
		total = user + nice + system + idle + iowait + irq + softirq + steal
		busy = total - idle - iowait
		return busy, total, true
	}
	return 0, 0, false
}

// loadAvg1 reads the 1-minute load average, used by the optional claim gate.
func loadAvg1() (float64, bool) {
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.Fields(string(data))[0], 64)
	return v, err == nil
}

// psiSomeField reads one "some" window field (avg10, avg60, avg300) from a
// cgroup v2 PSI file (cpu.pressure, memory.pressure, io.pressure). PSI is
// hierarchical — a cgroup's file covers its whole subtree — so inside an LXC
// the runner measures its own container's stalls, not the hypervisor host's.
func psiSomeField(path, field string) (float64, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	prefix := field + "="
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "some ") {
			continue
		}
		for _, f := range strings.Fields(line) {
			if strings.HasPrefix(f, prefix) {
				if v, err := strconv.ParseFloat(f[len(prefix):], 64); err == nil {
					return v, true
				}
			}
		}
	}
	return 0, false
}

func psiSomeAvg10(path string) (float64, bool) {
	return psiSomeField(path, "avg10")
}

// cgroupPressuresAt returns the per-controller "some avg10" PSI values
// (plus io avg60 for the decoupled IO gate) present in dir. ok=true when at
// least one file was readable.
func cgroupPressuresAt(dir string) (p cgroupPressureSample, ok bool) {
	for _, ctl := range []struct {
		name string
		dst  *float64
	}{
		{"cpu", &p.CPU},
		{"memory", &p.Memory},
		{"io", &p.IO},
	} {
		if v, readable := psiSomeAvg10(filepath.Join(dir, ctl.name+".pressure")); readable {
			*ctl.dst = v
			ok = true
		}
	}
	if v, readable := psiSomeField(filepath.Join(dir, "io.pressure"), "avg60"); readable {
		p.IOAvg60 = v
		ok = true
	}
	return p, ok
}

// cgroupPressureAt returns the worst "some avg10" across the cgroup v2 PSI
// files present in dir.
func cgroupPressureAt(dir string) (float64, bool) {
	p, ok := cgroupPressuresAt(dir)
	return p.worst(), ok
}

// cgroupPressures returns per-controller PSI at the runner's workload scope.
// ok=false when none are readable — cgroup v1, a runtime that does not
// delegate PSI, or a non-Linux build.
func cgroupPressures() (cgroupPressureSample, bool) {
	return cgroupPressuresAt(cgroupScopeDir())
}

// cpusVisible counts the processors the kernel reports via /proc/cpuinfo.
// That is the machine /proc/loadavg describes — inside an LXC or a cpuset
// docker container, runtime.NumCPU reflects the container's quota while
// loadavg stays host-wide, so normalizing by NumCPU over-fires the gate.
func cpusVisible() int {
	data, err := os.ReadFile("/proc/cpuinfo")
	if err == nil {
		n := strings.Count(string(data), "\nprocessor")
		if strings.HasPrefix(string(data), "processor") {
			n++
		}
		if n > 0 {
			return n
		}
	}
	return runtime.NumCPU()
}

// memInfo reports total and available bytes from /proc/meminfo — MemAvailable
// is the kernel's estimate of memory a new allocation can use without
// swapping.
func memInfo() (total, available int64, ok bool) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		kb, _ := strconv.ParseInt(fields[1], 10, 64)
		switch fields[0] {
		case "MemTotal:":
			total = kb
		case "MemAvailable:":
			available = kb
		}
	}
	return total * 1024, available * 1024, total > 0
}

// cgroupCurrent reports the runner's own cgroup v2 memory.current. Inside a
// container this is the agent container's usage only — sibling job
// containers sit in their own cgroups (see Agent.memAvailable).
func cgroupCurrent() (int64, bool) {
	raw, err := os.ReadFile(filepath.Join(cgroupSelfDir(), "memory.current"))
	if err != nil {
		return 0, false
	}
	cur, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || cur < 0 {
		return 0, false
	}
	return cur, true
}

// cgroupMemAvailable reports headroom under the runner's own cgroup v2 memory
// limit (memory.max - memory.current). ok=false without cgroup v2 or with an
// unbounded ("max") limit — /proc/meminfo stays the fallback.
func cgroupMemAvailable() (int64, bool) {
	dir := cgroupSelfDir()
	maxRaw, err := os.ReadFile(filepath.Join(dir, "memory.max"))
	if err != nil {
		return 0, false
	}
	max, err := strconv.ParseInt(strings.TrimSpace(string(maxRaw)), 10, 64)
	if err != nil || max <= 0 {
		return 0, false // "max" or unreadable — no cgroup cap
	}
	curRaw, err := os.ReadFile(filepath.Join(dir, "memory.current"))
	if err != nil {
		return 0, false
	}
	cur, err := strconv.ParseInt(strings.TrimSpace(string(curRaw)), 10, 64)
	if err != nil {
		return 0, false
	}
	if avail := max - cur; avail >= 0 {
		return avail, true
	}
	return 0, true // already over the ceiling
}
