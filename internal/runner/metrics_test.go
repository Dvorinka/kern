package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseNetIO(t *testing.T) {
	rx, tx := parseNetIO("1.5MiB / 2GiB")
	if rx != 1572864 || tx != 2147483648 {
		t.Fatalf("parseNetIO = %d, %d", rx, tx)
	}
	rx, tx = parseNetIO("0B / 0B")
	if rx != 0 || tx != 0 {
		t.Fatalf("zero parse = %d, %d", rx, tx)
	}
	if rx, tx := parseNetIO("garbage"); rx != 0 || tx != 0 {
		t.Fatalf("bad parse = %d, %d", rx, tx)
	}
}

func TestJobMetricsEgress(t *testing.T) {
	m := &jobMetrics{}
	m.observeEgress(100, 250)
	m.observeEgress(90, 200) // stale sample must not shrink the total
	if m.EgressBytes != 250 {
		t.Fatalf("egress = %d, want 250", m.EgressBytes)
	}
	raw := m.json()
	if raw == nil || !strings.Contains(string(raw), `"egress_bytes":250`) {
		t.Fatalf("json = %s", raw)
	}
	// Egress alone — no cpu/mem sample — still emits a document.
	e := &jobMetrics{}
	e.observeEgress(0, 42)
	if e.json() == nil {
		t.Fatal("egress-only metrics should serialize")
	}
}

func TestMetricsSamplerStopCancelsInFlightProbe(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "started")
	bin := filepath.Join(dir, "docker")
	script := "#!/bin/sh\ntouch '" + marker + "'\nexec sleep 30\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	e := &executor{
		cfg:       Config{WorkRoot: t.TempDir()},
		claim:     &Claim{},
		container: "kern-job-test",
		stop:      make(chan struct{}),
	}
	e.startMetricsSampler(context.Background())
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fake docker stats never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(e.stop)
	done := make(chan struct{})
	go func() {
		e.stopped.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("cleanup waited on an in-flight docker stats probe after stop")
	}
}
