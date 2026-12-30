package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"
)

func setServiceTimings(t *testing.T, timeout, poll, dial time.Duration) {
	t.Helper()
	oldTimeout, oldPoll, oldDial := serviceHealthTimeout, serviceHealthPoll, serviceProbeDialTimeout
	serviceHealthTimeout, serviceHealthPoll, serviceProbeDialTimeout = timeout, poll, dial
	t.Cleanup(func() {
		serviceHealthTimeout, serviceHealthPoll, serviceProbeDialTimeout = oldTimeout, oldPoll, oldDial
	})
}

func installTestDocker(t *testing.T, script string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake docker script requires a POSIX shell")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func readinessExecutor() *executor {
	e := &executor{cfg: Config{Name: "test"}, claim: &Claim{}, log: zap.NewNop(), host: true}
	e.claim.Job.ID = "svc-ready-job"
	e.claim.Run.TrustLevel = "trusted"
	return e
}

// A service without a Docker HEALTHCHECK must wait until its declared TCP
// port actually accepts connections; the probe uses the published host port
// and polls until a delayed listener appears.
func TestServiceTCPProbeRetriesUntilListening(t *testing.T) {
	installTestDocker(t, `#!/bin/sh
case "$1" in
  image) exit 1 ;;
  pull) exit 0 ;;
  inspect) echo running; exit 0 ;;
  *) exit 0 ;;
esac
`)
	setServiceTimings(t, 2*time.Second, 15*time.Millisecond, 100*time.Millisecond)

	// Reserve a port, close it, then start the listener after the first
	// probes have already failed.
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()
	addr := fmt.Sprintf("127.0.0.1:%d", port)

	var listener net.Listener
	ready := make(chan struct{})
	go func() {
		time.Sleep(80 * time.Millisecond)
		l, err := net.Listen("tcp", addr)
		if err != nil {
			close(ready)
			return
		}
		listener = l
		close(ready)
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	defer func() {
		<-ready
		if listener != nil {
			_ = listener.Close()
		}
	}()

	e := readinessExecutor()
	// Host port differs from the container port to prove probing uses the
	// declared published port the job will dial.
	svc := ClaimService{Name: "db", Image: "postgres:16", Ports: []string{fmt.Sprintf("%d:59999", port)}}
	start := time.Now()
	if err := e.waitServiceHealthy(context.Background(), svc); err != nil {
		t.Fatalf("waitServiceHealthy: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 50*time.Millisecond || elapsed > time.Second {
		t.Fatalf("probe retry took %v, want bounded retry wait", elapsed)
	}
}

func TestServiceHealthCommandProbesWithoutWaitingForDockerInterval(t *testing.T) {
	installTestDocker(t, `#!/bin/sh
case "$1" in
  image) exit 1 ;;
  pull) exit 0 ;;
  inspect) echo starting; exit 0 ;;
  exec)
    [ "$2" = "kern-svc-svc-ready-job-db" ] || exit 1
    [ "$3" = "/bin/sh" ] || exit 1
    [ "$4" = "-c" ] || exit 1
    [ "$5" = "pg_isready -U postgres" ] || exit 1
    exit 0
    ;;
  *) exit 0 ;;
esac
`)
	setServiceTimings(t, 2*time.Second, 10*time.Millisecond, 100*time.Millisecond)
	e := readinessExecutor()
	svc := ClaimService{
		Name:  "db",
		Image: "postgres:17",
		Options: []string{
			"--health-cmd", "pg_isready -U postgres",
			"--health-interval", "5s",
		},
	}
	start := time.Now()
	if err := e.waitServiceHealthy(context.Background(), svc); err != nil {
		t.Fatalf("waitServiceHealthy: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("health command probe took %v, want immediate readiness", elapsed)
	}
}

// IPv6-only listeners are reachable through the loopback candidate list.
func TestServiceTCPProbeIPv6Loopback(t *testing.T) {
	installTestDocker(t, `#!/bin/sh
case "$1" in
  inspect) echo running; exit 0 ;;
  *) exit 0 ;;
esac
`)
	setServiceTimings(t, 500*time.Millisecond, 10*time.Millisecond, 100*time.Millisecond)
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	e := readinessExecutor()
	svc := ClaimService{Name: "db", Image: "postgres:16", Ports: []string{fmt.Sprintf("%d:59999", port)}}
	if err := e.waitServiceHealthy(context.Background(), svc); err != nil {
		t.Fatalf("IPv6 probe failed: %v", err)
	}
}

func TestServiceTCPProbeTimeoutAndCancellation(t *testing.T) {
	installTestDocker(t, `#!/bin/sh
case "$1" in
  inspect) echo running; exit 0 ;;
  *) exit 0 ;;
esac
`)
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()
	svc := ClaimService{Name: "db", Image: "postgres:16", Ports: []string{fmt.Sprintf("%d:5432", port)}}

	t.Run("timeout", func(t *testing.T) {
		setServiceTimings(t, 80*time.Millisecond, 10*time.Millisecond, 20*time.Millisecond)
		e := readinessExecutor()
		start := time.Now()
		err := e.waitServiceHealthy(context.Background(), svc)
		if err == nil || !strings.Contains(err.Error(), "timed out waiting for service port") {
			t.Fatalf("err = %v, want port timeout", err)
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("probe timeout took %v, want bounded", elapsed)
		}
	})

	t.Run("cancelled", func(t *testing.T) {
		setServiceTimings(t, 5*time.Second, 10*time.Millisecond, 20*time.Millisecond)
		e := readinessExecutor()
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer cancel()
		start := time.Now()
		err := e.waitServiceHealthy(ctx, svc)
		if err == nil || !strings.Contains(err.Error(), "context deadline exceeded") {
			t.Fatalf("err = %v, want context deadline exceeded", err)
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("cancelled probe took %v, want prompt return", elapsed)
		}
	})
}

func TestServiceProbeTargetsInspectNetworksIPv4AndIPv6(t *testing.T) {
	installTestDocker(t, `#!/bin/sh
if [ "$1" = "inspect" ]; then
  printf '172.18.0.5\nfd00::5\n172.18.0.5\n\n'
  exit 0
fi
exit 0
`)
	e := &executor{cfg: Config{Name: "test"}, claim: &Claim{}, log: zap.NewNop(), container: "kern-job-1-0"}
	e.claim.Run.TrustLevel = "trusted" // bridge job, not host-net
	targets, err := e.serviceProbeTargets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"172.18.0.5", "fd00::5"}
	if len(targets) != len(want) {
		t.Fatalf("targets = %v, want %v", targets, want)
	}
	for i := range want {
		if targets[i] != want[i] {
			t.Fatalf("targets = %v, want %v", targets, want)
		}
	}
}

const serviceLifecycleDocker = `#!/bin/sh
state="@STATE@"
mode="@MODE@"
case "$1" in
  image)
    exit 1
    ;;
  pull)
    exit 0
    ;;
  run)
    n=0
    [ -f "$state/runs" ] && n=$(cat "$state/runs")
    n=$((n + 1))
    echo "$n" > "$state/runs"
    echo "$*" >> "$state/calls"
    echo "container-$n"
    exit 0
    ;;
  ps)
    echo "cid-1"
    exit 0
    ;;
  rm)
    echo "$*" >> "$state/calls"
    exit 0
    ;;
  inspect)
    n=0
    [ -f "$state/runs" ] && n=$(cat "$state/runs")
    case "$*" in
      *Health.Status*|*State.Status*)
        if [ "$mode" = "recover" ] && [ "$n" -ge 2 ]; then
          echo "healthy"
        else
          echo "exited"
        fi
        exit 0
        ;;
      *Health.Log*)
        echo "healthcheck log line"
        exit 0
        ;;
      *OOMKilled=*)
        if [ "$mode" = "oom" ]; then
          echo "OOMKilled=true ExitCode=137"
        else
          echo "OOMKilled=false ExitCode=1"
        fi
        exit 0
        ;;
      *)
        exit 0
        ;;
    esac
    ;;
  logs)
    case "$*" in
      *" -f "*)
        exit 0
        ;;
      *)
        echo "$*" >> "$state/calls"
        echo "service log line 1"
        echo "password=supersecret"
        exit 0
        ;;
    esac
    ;;
  *)
    exit 0
    ;;
esac
`

func newLifecycleExecutor(t *testing.T, c *client, svc ClaimService, steps []StepSpec, mode string) (*executor, string) {
	t.Helper()
	state := t.TempDir()
	script := strings.ReplaceAll(serviceLifecycleDocker, "@STATE@", state)
	script = strings.ReplaceAll(script, "@MODE@", mode)
	installTestDocker(t, script)
	cfg := Config{WorkRoot: t.TempDir(), PullPolicy: PullPolicySmart, Name: "test", Executor: "host"}
	claim := &Claim{Steps: steps}
	claim.Job.ID = "svc-lifecycle-job"
	claim.Job.Image = "ubuntu:24.04"
	claim.Run.TrustLevel = "trusted"
	claim.Job.Services = []ClaimService{svc}
	e, err := newJobExecutor(cfg, c, claim, nil, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	e.shell = "/bin/sh"
	return e, state
}

func serviceRunCount(t *testing.T, stateDir string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(stateDir, "runs"))
	if err != nil {
		return 0
	}
	var n int
	_, _ = fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &n)
	return n
}

func TestServiceTransientCrashRecreatesOnce(t *testing.T) {
	svc := ClaimService{Name: "db", Image: "postgres:16"}
	e, state := newLifecycleExecutor(t, &client{}, svc, nil, "recover")

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := e.startServices(ctx); err != nil {
		t.Fatalf("recover startServices: %v", err)
	}
	e.stopServiceLogs(context.Background())
	if runs := serviceRunCount(t, state); runs != 2 {
		t.Fatalf("service runs = %d, want initial + single recreate (2)", runs)
	}
	calls, _ := os.ReadFile(filepath.Join(state, "calls"))
	if !strings.Contains(string(calls), "rm -f -v cid-1") {
		t.Fatalf("recreate did not remove crashed container: %s", calls)
	}
	if strings.Contains(string(calls), "--rm ") {
		t.Fatalf("service run must not use --rm so exit state/logs survive: %s", calls)
	}
}

func TestServiceCrashRecreateIsBounded(t *testing.T) {
	for _, mode := range []string{"crash", "oom"} {
		t.Run(mode, func(t *testing.T) {
			svc := ClaimService{Name: "db", Image: "postgres:16"}
			e, state := newLifecycleExecutor(t, &client{}, svc, nil, mode)

			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			err := e.startServices(ctx)
			e.stopServiceLogs(context.Background())
			if err == nil {
				t.Fatal("expected persistent startup crash to fail")
			}
			wantKind := "service_crashed"
			if mode == "oom" {
				wantKind = "service_oom"
			}
			if !strings.Contains(err.Error(), wantKind) {
				t.Fatalf("err = %v, want %s", err, wantKind)
			}
			if runs := serviceRunCount(t, state); runs != 2 {
				t.Fatalf("service runs = %d, want bounded 2 (no infinite recreate)", runs)
			}
		})
	}
}

func TestServiceFailureCapturesMaskedDetailIntoStepDiagnostic(t *testing.T) {
	svc := ClaimService{
		Name:  "db",
		Image: "postgres:16",
		Credentials: &struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}{Username: "runner", Password: "supersecret"},
	}
	var mu sync.Mutex
	var logBodies []string
	var finish map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/logs"):
			logBodies = append(logBodies, string(body))
		case strings.HasSuffix(r.URL.Path, "/finish"):
			_ = json.Unmarshal(body, &finish)
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	e, state := newLifecycleExecutor(t, newClient(srv.URL, "runner-token"), svc, []StepSpec{{Number: 1}}, "crash")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := e.startServices(ctx)
	e.stopServiceLogs(context.Background())
	if err == nil || !strings.Contains(err.Error(), "service_crashed") {
		t.Fatalf("startServices err = %v, want service_crashed", err)
	}
	if strings.Contains(err.Error(), "supersecret") {
		t.Fatalf("job error exposed service credential: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(logBodies) == 0 {
		t.Fatal("service failure was not written to step log")
	}
	logs := strings.Join(logBodies, "")
	for _, want := range []string{"KERN: service db failed (service_crashed)", "OOMKilled=false ExitCode=1", "State.Health.Log:", "healthcheck log line", "service log line 1", "***"} {
		if !strings.Contains(logs, want) {
			t.Errorf("step log missing %q:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, "supersecret") {
		t.Fatalf("step log exposed service credential:\n%s", logs)
	}
	if finish == nil {
		t.Fatal("service failure did not finish first step with diagnosis")
	}
	if finish["conclusion"] != "failure" {
		t.Fatalf("finish conclusion = %v, want failure", finish["conclusion"])
	}
	diag, _ := finish["diagnosis"].(map[string]any)
	if diag == nil || diag["kind"] != "service_crashed" {
		t.Fatalf("diagnosis = %v, want service_crashed", finish["diagnosis"])
	}
	detail, _ := diag["detail"].(string)
	for _, want := range []string{"OOMKilled=false ExitCode=1", "State.Health.Log:", "healthcheck log line", "service log line 1", "***"} {
		if !strings.Contains(detail, want) {
			t.Errorf("diagnosis detail missing %q: %s", want, detail)
		}
	}
	if strings.Contains(detail, "supersecret") {
		t.Fatalf("diagnosis exposed service credential: %s", detail)
	}
	calls, _ := os.ReadFile(filepath.Join(state, "calls"))
	if !strings.Contains(string(calls), "--tail 30") {
		t.Fatalf("service logs not captured with --tail 30: %s", calls)
	}
}
