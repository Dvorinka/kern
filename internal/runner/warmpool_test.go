package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"
)

type warmDockerRecorder struct {
	mu    sync.Mutex
	calls [][]string
}

func (f *warmDockerRecorder) run(ctx context.Context, args ...string) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string(nil), args...))
	f.mu.Unlock()
	switch args[0] {
	case "run":
		name := ""
		for i := 1; i+1 < len(args); i++ {
			if args[i] == "--name" {
				name = args[i+1]
				break
			}
		}
		return []byte(name + "-id\n"), nil
	case "start", "rm":
		return nil, nil
	default:
		return nil, fmt.Errorf("unexpected docker args: %v", args)
	}
}

func (f *warmDockerRecorder) callsWith(prefix ...string) [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out [][]string
	for _, c := range f.calls {
		if len(c) < len(prefix) {
			continue
		}
		match := true
		for i := range prefix {
			if c[i] != prefix[i] {
				match = false
				break
			}
		}
		if match {
			out = append(out, c)
		}
	}
	return out
}

func TestWarmPoolNeverServesUntrusted(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	cfg := Config{
		WorkRoot:      t.TempDir(),
		WarmPool:      1,
		WarmPoolImage: "ghcr.io/dvorinka/kern-ubuntu:26.04",
		JobMemory:     "1g",
		JobCPUs:       "1",
	}
	p := newWarmPool(cfg, zap.NewNop())
	rec := &warmDockerRecorder{}
	p.docker = rec.run
	ctx := context.Background()

	if err := p.fill(ctx); err != nil {
		t.Fatalf("fill: %v", err)
	}
	if len(p.idle) != 1 {
		t.Fatalf("idle = %d, want 1", len(p.idle))
	}
	created := rec.callsWith("run")
	if len(created) != 1 {
		t.Fatalf("docker run calls = %d, want 1", len(created))
	}
	joined := strings.Join(created[0], " ")
	if !strings.Contains(joined, privilegedKeepaliveCmd) || !strings.Contains(joined, cfg.WarmPoolImage) {
		t.Fatalf("warm container args missing keepalive/image: %s", joined)
	}

	c := p.idle[0]
	staleWorkspace := filepath.Join(c.workRoot, "workspace", "stale.txt")
	staleEnv := filepath.Join(c.workRoot, "cmd", "GITHUB_ENV")
	if err := os.WriteFile(staleWorkspace, []byte("from previous job"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleEnv, []byte("STALE=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.workRoot, "event.json"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, trust := range []string{"fork", "pull_request", "deployment"} {
		claim := &Claim{}
		claim.Run.TrustLevel = trust
		claim.Job.Image = cfg.WarmPoolImage
		if got := p.borrow(ctx, claim); got != nil {
			t.Fatalf("%s job borrowed a warm container: %+v", trust, got)
		}
		if len(p.idle) != 1 {
			t.Fatalf("%s borrow consumed an idle container", trust)
		}
	}

	// A mismatched image must also fall back to a fresh container.
	claim := &Claim{}
	claim.Run.TrustLevel = "trusted"
	claim.Job.Image = "golang:1.27"
	if got := p.borrow(ctx, claim); got != nil {
		t.Fatalf("image-mismatched job borrowed a warm container: %+v", got)
	}

	claim.Job.Image = cfg.WarmPoolImage
	got := p.borrow(ctx, claim)
	if got == nil {
		t.Fatal("trusted job did not borrow the warm container")
	}
	if got.name != c.name {
		t.Fatalf("borrowed %q, want %q", got.name, c.name)
	}
	if len(p.idle) != 0 {
		t.Fatalf("idle after borrow = %d, want 0", len(p.idle))
	}
	if _, err := os.Stat(staleWorkspace); !os.IsNotExist(err) {
		t.Fatalf("workspace was not reset on borrow: err=%v", err)
	}
	if data, err := os.ReadFile(staleEnv); err != nil || len(data) != 0 {
		t.Fatalf("GITHUB_ENV was not reset on borrow: data=%q err=%v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(c.workRoot, "event.json")); err != nil || len(data) != 0 {
		t.Fatalf("event.json was not reset on borrow: data=%q err=%v", data, err)
	}
	if len(rec.callsWith("start")) != 1 {
		t.Fatalf("borrow did not ensure container started: %v", rec.calls)
	}

	// The borrowed container stays single-use: the executor destroys it.
	p.destroy(got)
	if len(rec.callsWith("rm", "-f", got.name)) != 1 {
		t.Fatalf("destroy did not remove container: %v", rec.calls)
	}
	if _, err := os.Stat(got.workRoot); !os.IsNotExist(err) {
		t.Fatalf("destroy left slot work root: err=%v", err)
	}
	p.close()
}

func TestWarmPoolShutdownCleansUp(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	cfg := Config{
		WorkRoot:      t.TempDir(),
		WarmPool:      2,
		WarmPoolImage: "ghcr.io/dvorinka/kern-ubuntu:26.04",
		JobMemory:     "1g",
		JobCPUs:       "1",
	}
	p := newWarmPool(cfg, zap.NewNop())
	rec := &warmDockerRecorder{}
	p.docker = rec.run

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.start(ctx)

	deadline := time.Now().Add(15 * time.Second)
	for {
		p.mu.Lock()
		n := len(p.idle)
		p.mu.Unlock()
		if n == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("warm pool did not fill: idle=%d", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
	p.mu.Lock()
	idle := append([]*warmContainer(nil), p.idle...)
	p.mu.Unlock()
	for _, c := range idle {
		if _, err := os.Stat(c.workRoot); err != nil {
			t.Fatalf("slot dir missing before shutdown: %v", err)
		}
	}

	p.close()

	p.mu.Lock()
	remaining := len(p.idle)
	closed := p.closed
	p.mu.Unlock()
	if remaining != 0 || !closed {
		t.Fatalf("after close: idle=%d closed=%v", remaining, closed)
	}
	for _, c := range idle {
		if len(rec.callsWith("rm", "-f", c.name)) != 1 {
			t.Fatalf("shutdown did not remove %s: %v", c.name, rec.calls)
		}
		if _, err := os.Stat(c.workRoot); !os.IsNotExist(err) {
			t.Fatalf("shutdown left slot dir %s: err=%v", c.workRoot, err)
		}
	}
	// Second close and post-shutdown borrow are safe no-ops.
	p.close()
	claim := &Claim{}
	claim.Run.TrustLevel = "trusted"
	claim.Job.Image = cfg.WarmPoolImage
	if got := p.borrow(ctx, claim); got != nil {
		t.Fatalf("closed pool served a container: %+v", got)
	}
}

func TestWarmClaimEligible(t *testing.T) {
	for _, trust := range []string{"trusted", "protected"} {
		claim := &Claim{}
		claim.Run.TrustLevel = trust
		if !warmClaimEligible(claim) {
			t.Errorf("%s claim should be warm-pool eligible", trust)
		}
	}
	for _, trust := range []string{"fork", "pull_request", "deployment", ""} {
		claim := &Claim{}
		claim.Run.TrustLevel = trust
		if warmClaimEligible(claim) {
			t.Errorf("%s claim must never be warm-pool eligible", trust)
		}
	}
}
