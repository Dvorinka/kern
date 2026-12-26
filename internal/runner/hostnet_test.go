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

func TestContainerNetworkArgsPrivilegedBridge(t *testing.T) {
	for _, tier := range []string{"trusted", "protected"} {
		e := &executor{claim: &Claim{}, log: zap.NewNop()}
		e.claim.Run.TrustLevel = tier
		e.claim.Job.ID = "job-1"
		args, hostNet := e.containerNetworkArgs()
		joined := strings.Join(args, " ")
		wantNoSvc := "--add-host host.docker.internal:host-gateway"
		if hostNet || joined != wantNoSvc {
			t.Errorf("%s serviceless default network args = %q (hostNet=%v), want %q", tier, joined, hostNet, wantNoSvc)
		}
		if e.needsServiceNet() {
			t.Errorf("%s serviceless job should not create a per-job bridge", tier)
		}
		e.claim.Job.Services = []ClaimService{{Name: "pg", Image: "postgres:16"}}
		args, hostNet = e.containerNetworkArgs()
		joined = strings.Join(args, " ")
		wantSvc := "--network kern-svc-job-1 --add-host host.docker.internal:host-gateway"
		if hostNet || joined != wantSvc {
			t.Errorf("%s service-backed network args = %q (hostNet=%v), want %q", tier, joined, hostNet, wantSvc)
		}
		if !e.needsServiceNet() {
			t.Errorf("%s service-backed job must create a per-job bridge", tier)
		}
	}
}

func TestContainerNetworkArgsLegacyHostNet(t *testing.T) {
	e := &executor{cfg: Config{HostNet: true}, claim: &Claim{}, log: zap.NewNop()}
	e.claim.Run.TrustLevel = "trusted"
	e.claim.Job.ID = "job-1"
	args, hostNet := e.containerNetworkArgs()
	joined := strings.Join(args, " ")
	if !hostNet || joined != "--network host" {
		t.Fatalf("legacy host-net args = %q (hostNet=%v), want --network host", joined, hostNet)
	}
	if strings.Contains(joined, "host.docker.internal") {
		t.Fatalf("legacy host-net args must not add host-gateway: %s", joined)
	}
}

func TestContainerNetworkArgsSandboxNeverHostGateway(t *testing.T) {
	for _, tier := range []string{"fork", "pull_request", "deployment"} {
		e := &executor{claim: &Claim{}, log: zap.NewNop()}
		e.claim.Run.TrustLevel = tier
		e.claim.Job.ID = "job-1"
		e.claim.Job.Services = []ClaimService{{Name: "redis", Image: "redis:7"}}
		args, hostNet := e.containerNetworkArgs()
		joined := strings.Join(args, " ")
		if hostNet || strings.Contains(joined, "host.docker.internal") {
			t.Errorf("%s network args leaked host gateway: %s", tier, joined)
		}
		for _, a := range args {
			if a == "host" {
				t.Errorf("%s network args leaked host netns: %s", tier, joined)
			}
		}
		if e.privileged() {
			t.Errorf("%s must not be privileged or mount docker.sock", tier)
		}
	}
}

// Two privileged jobs declaring the same service port must both enter docker
// run concurrently in bridge mode. The fake docker script makes each service
// run wait for the sibling's marker, so any hostPortLocks serialization stalls
// the first job and fails the barrier instead of passing by timing luck.
func TestBridgePrivilegedServicesPort5432DoNotSerialize(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake docker script requires a POSIX shell")
	}
	barrier := t.TempDir()
	t.Setenv("KERN_SVC_BARRIER", barrier)
	const script = `#!/bin/sh
case "$1" in
  image) exit 1 ;;
  pull) exit 0 ;;
  run)
    name=""
    prev=""
    for a in "$@"; do
      if [ "$prev" = "--name" ]; then name="$a"; fi
      prev="$a"
    done
    : > "$KERN_SVC_BARRIER/$name"
    i=0
    while [ "$i" -lt 20 ]; do
      n=$(ls "$KERN_SVC_BARRIER" 2>/dev/null | wc -l | tr -d ' ')
      [ "$n" -ge 2 ] && exit 0
      sleep 0.05
      i=$((i + 1))
    done
    echo "barrier timeout: sibling service run never started" >&2
    exit 1
    ;;
  inspect)
    case "$*" in
      *NetworkSettings.IPAddress*) exit 0 ;;
      *Health.Status*) echo running; exit 0 ;;
      *) echo running; exit 0 ;;
    esac
    ;;
  logs) exit 0 ;;
esac
exit 0
`
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	newExecutor := func(id string) *executor {
		cfg := Config{WorkRoot: t.TempDir(), PullPolicy: PullPolicySmart}
		claim := &Claim{}
		claim.Job.ID = id
		claim.Job.Image = "ubuntu:24.04"
		claim.Run.TrustLevel = "trusted"
		claim.Job.Services = []ClaimService{{Name: "pg", Image: "postgres:16", Ports: []string{"5432:5432"}}}
		e, err := newJobExecutor(cfg, &client{}, claim, nil, nil, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		e.shell = "/bin/sh"
		return e
	}
	e1 := newExecutor("job-a")
	e2 := newExecutor("job-b")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := make(chan struct{})
	errs := make(chan error, 2)
	for _, e := range []*executor{e1, e2} {
		e := e
		go func() {
			<-start
			err := e.startServices(ctx)
			e.stopServiceLogs(context.Background())
			errs <- err
		}()
	}
	begin := time.Now()
	close(start)
	for i := 0; i < 2; i++ {
		select {
		case err := <-errs:
			if err != nil {
				t.Fatalf("concurrent bridge services failed: %v", err)
			}
		case <-ctx.Done():
			t.Fatal("concurrent bridge services timed out; hostPortLocks serialized them")
		}
	}
	if time.Since(begin) > 2*time.Second {
		t.Fatalf("concurrent bridge services took %v, expected barrier overlap", time.Since(begin))
	}
}
