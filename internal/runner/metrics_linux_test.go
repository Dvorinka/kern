//go:build linux

package runner

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCgroupScopePath(t *testing.T) {
	cases := []struct {
		self, want string
	}{
		{"/", "/"},
		{"", "/"},
		{"/system.slice/kern-runner.service", "/"},
		{"/lxc.payload.903/system.slice/docker-abc.scope", "/lxc.payload.903"},
		{"/lxc/903/docker/abc", "/lxc/903"},
		{"/lxc.payload./docker/x", "/"},
	}
	for _, tc := range cases {
		if got := cgroupScopePath(tc.self); got != tc.want {
			t.Errorf("cgroupScopePath(%q) = %q, want %q", tc.self, got, tc.want)
		}
	}
}

func TestCgroupPressureAt(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("cpu.pressure", "some avg10=1.00 avg60=0.50 avg300=0.25 total=1\n")
	write("memory.pressure", "some avg10=12.50 avg60=1.00 avg300=0.50 total=2\n")
	write("io.pressure", "some avg10=3.00 avg60=2.00 avg300=1.00 total=3\n")
	if v, ok := cgroupPressureAt(dir); !ok || v != 12.5 {
		t.Fatalf("cgroupPressureAt = %v,%v want 12.5,true", v, ok)
	}
	p, ok := cgroupPressuresAt(dir)
	if !ok || p.CPU != 1 || p.Memory != 12.5 || p.IO != 3 || p.IOAvg60 != 2 {
		t.Fatalf("cgroupPressuresAt = %+v,%v want cpu=1 memory=12.5 io=3 io_avg60=2", p, ok)
	}
	if _, ok := cgroupPressureAt(t.TempDir()); ok {
		t.Fatal("missing pressure files reported readable")
	}
}

func TestPsiSomeAvg10(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "cpu.pressure")
	if err := os.WriteFile(p, []byte(
		"some avg10=1.50 avg60=0.75 avg300=0.25 total=12345\n"+
			"full avg10=0.00 avg60=0.00 avg300=0.00 total=678\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if v, ok := psiSomeAvg10(p); !ok || v != 1.5 {
		t.Fatalf("psiSomeAvg10 = %v,%v want 1.5,true", v, ok)
	}
	if _, ok := psiSomeAvg10(filepath.Join(dir, "missing")); ok {
		t.Fatal("missing file reported readable")
	}
	if err := os.WriteFile(p, []byte("garbage\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := psiSomeAvg10(p); ok {
		t.Fatal("unparseable file reported readable")
	}
}

func TestParseCPUQuotaCounters(t *testing.T) {
	usage, cores, ok := parseCPUQuotaCounters("600000 100000\n", "user_usec 10\nusage_usec 123456\n")
	if !ok || usage != 123456 || cores != 6 {
		t.Fatalf("parseCPUQuotaCounters bounded = %d, %v, %v; want 123456, 6, true", usage, cores, ok)
	}
	if _, _, ok := parseCPUQuotaCounters("max 100000\n", "usage_usec 123\n"); ok {
		t.Fatal("unbounded cpu.max should return ok=false")
	}
	if _, _, ok := parseCPUQuotaCounters("600000 0\n", "usage_usec 123\n"); ok {
		t.Fatal("zero period should return ok=false")
	}
	if _, _, ok := parseCPUQuotaCounters("600000 100000\n", "user_usec 10\n"); ok {
		t.Fatal("missing usage_usec should return ok=false")
	}
}
