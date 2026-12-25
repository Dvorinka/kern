package runner

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

// fakeDockerScript responds to the handful of docker subcommands startServices
// uses. Services whose image contains "pull-fail" fail pull after 250ms,
// "start-fail" fail docker run after 250ms, and health inspect reports
// unhealthy after 250ms.
const fakeDockerScript = `#!/bin/sh
last=""
for a in "$@"; do last="$a"; done
case "$1" in
  image)
    exit 1
    ;;
  pull)
    case "$last" in
      *pull-fail*) sleep 0.25; echo "pull failed $last" >&2; exit 1 ;;
      *) exit 0 ;;
    esac
    ;;
  run)
    case "$last" in
      *start-fail*) sleep 0.25; echo "start failed $last" >&2; exit 1 ;;
      *) echo "fake-container-id"; exit 0 ;;
    esac
    ;;
  inspect)
    case "$*" in
      *Health.Status*) sleep 0.25; echo unhealthy; exit 0 ;;
      *Health.Log*) echo "healthcheck failed"; exit 0 ;;
      *) echo running; exit 0 ;;
    esac
    ;;
  logs)
    exit 0
    ;;
esac
exit 0
`

func installFakeDocker(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake docker script requires a POSIX shell")
	}
	bin := t.TempDir()
	path := filepath.Join(bin, "docker")
	if err := os.WriteFile(path, []byte(fakeDockerScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func newServicesTestExecutor(t *testing.T, services []ClaimService) *executor {
	t.Helper()
	cfg := Config{WorkRoot: t.TempDir(), PullPolicy: PullPolicySmart}
	claim := &Claim{}
	claim.Job.ID = "svc-boot-job"
	claim.Job.Image = "ubuntu:24.04"
	claim.Run.TrustLevel = "fork" // unprivileged: no host port locks
	claim.Job.Services = services
	e, err := newJobExecutor(cfg, &client{}, claim, nil, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	e.shell = "/bin/sh"
	return e
}

func TestStartServicesParallelFailures(t *testing.T) {
	installFakeDocker(t)
	ctx := context.Background()

	t.Run("pull error declaration order", func(t *testing.T) {
		e := newServicesTestExecutor(t, []ClaimService{
			{Name: "svc-a", Image: "pull-fail-a:1"},
			{Name: "svc-b", Image: "pull-fail-b:1"},
			{Name: "svc-c", Image: "pull-fail-c:1"},
		})
		start := time.Now()
		err := e.startServices(ctx)
		elapsed := time.Since(start)
		e.stopServiceLogs(context.Background())
		if err == nil {
			t.Fatal("expected pull failure")
		}
		if !strings.Contains(err.Error(), "service svc-a:") {
			t.Fatalf("error = %v, want first declared service svc-a", err)
		}
		if elapsed > 650*time.Millisecond {
			t.Fatalf("pulls took %v, expected parallel (< 650ms)", elapsed)
		}
	})

	t.Run("start error declaration order", func(t *testing.T) {
		e := newServicesTestExecutor(t, []ClaimService{
			{Name: "svc-a", Image: "start-fail-a:1"},
			{Name: "svc-b", Image: "start-fail-b:1"},
			{Name: "svc-c", Image: "start-fail-c:1"},
		})
		start := time.Now()
		err := e.startServices(ctx)
		elapsed := time.Since(start)
		e.stopServiceLogs(context.Background())
		if err == nil {
			t.Fatal("expected start failure")
		}
		if !strings.Contains(err.Error(), "service svc-a:") {
			t.Fatalf("error = %v, want first declared service svc-a", err)
		}
		if elapsed > 850*time.Millisecond {
			t.Fatalf("starts took %v, expected parallel (< 850ms)", elapsed)
		}
	})

	t.Run("health error declaration order", func(t *testing.T) {
		e := newServicesTestExecutor(t, []ClaimService{
			{Name: "svc-a", Image: "alpine:3.20"},
			{Name: "svc-b", Image: "alpine:3.20"},
			{Name: "svc-c", Image: "alpine:3.20"},
		})
		start := time.Now()
		err := e.startServices(ctx)
		elapsed := time.Since(start)
		e.stopServiceLogs(context.Background())
		if err == nil {
			t.Fatal("expected health failure")
		}
		if !strings.Contains(err.Error(), "service svc-a:") {
			t.Fatalf("error = %v, want first declared service svc-a", err)
		}
		if elapsed > 900*time.Millisecond {
			t.Fatalf("health waits took %v, expected parallel (< 900ms)", elapsed)
		}
	})
}
