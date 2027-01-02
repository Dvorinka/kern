package runner

// Optional warm standby container pool (KERN_RUNNER_WARM_POOL). Idle
// containers of the runner's default job image are started ahead of time
// with `sleep infinity` and single-use host work directories mounted in the
// same layout a privileged job expects. A trusted job borrows one, the work
// directories are reset, and cleanup destroys the container after the job:
// a pre-warmed container is never reused across jobs. Untrusted trust tiers
// (fork, pull_request) never borrow from the pool.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"
)

// warmContainer is one idle or borrowed pre-warmed container. It is always
// single-use: Borrow hands ownership to the executor, which removes it at
// job cleanup instead of returning it to the pool.
type warmContainer struct {
	name     string
	id       string
	workRoot string
	ws       string // container-side per-slot workspace path
}

type warmPool struct {
	cfg     Config
	log     *zap.Logger
	image   string
	docker  func(ctx context.Context, args ...string) ([]byte, error)
	mu      sync.Mutex
	idle    []*warmContainer
	started bool
	closed  bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	wake    chan struct{}
	seq     atomic.Uint64
	lastErr string
}

func newWarmPool(cfg Config, log *zap.Logger) *warmPool {
	if cfg.WarmPoolImage == "" {
		cfg.WarmPoolImage = "ubuntu:24.04"
	}
	p := &warmPool{
		cfg:   cfg,
		log:   log,
		image: cfg.WarmPoolImage,
		wake:  make(chan struct{}, 1),
	}
	p.docker = p.runDocker
	return p
}

func (p *warmPool) runDocker(ctx context.Context, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, "docker", args...).Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
			return out, fmt.Errorf("docker %s: %s", strings.Join(args, " "), strings.TrimSpace(string(ee.Stderr)))
		}
		return out, fmt.Errorf("docker %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

// warmClaimEligible is the policy gate: only privileged trusted/protected
// jobs without service sidecars may borrow. Custom CPU/memory hints, resource
// classes, and OOM boosts are applied via `docker update` on borrow.
// fork and pull_request runs are always refused.
func warmClaimEligible(claim *Claim) bool {
	if claim == nil {
		return false
	}
	if claim.Run.TrustLevel != "trusted" && claim.Run.TrustLevel != "protected" {
		return false
	}
	if len(claim.Job.Services) > 0 {
		return false
	}
	return true
}

// start launches the refill loop. Idempotent; close stops it.
func (p *warmPool) start(ctx context.Context) {
	if p == nil || p.cfg.WarmPool <= 0 {
		return
	}
	p.mu.Lock()
	if p.started || p.closed {
		p.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	p.started = true
	p.cancel = cancel
	p.mu.Unlock()
	p.wg.Add(1)
	go p.loop(runCtx)
}

func (p *warmPool) wakeUp() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *warmPool) loop(ctx context.Context) {
	defer p.wg.Done()
	delay := 5 * time.Second
	for {
		err := p.fill(ctx)
		p.mu.Lock()
		if err != nil {
			p.lastErr = err.Error()
		} else {
			p.lastErr = ""
		}
		p.mu.Unlock()
		if err != nil && ctx.Err() == nil && p.log != nil {
			p.log.Warn("warm pool refill failed", zap.Error(err))
		}
		if err != nil {
			delay = 30 * time.Second
		} else {
			delay = 5 * time.Second
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-p.wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// fill tops the idle list up to WarmPool, creating containers sequentially.
func (p *warmPool) fill(ctx context.Context) error {
	for {
		p.mu.Lock()
		n := len(p.idle)
		closed := p.closed
		p.mu.Unlock()
		if closed || n >= p.cfg.WarmPool {
			return nil
		}
		c, err := p.create(ctx)
		if err != nil {
			return err
		}
		p.mu.Lock()
		if p.closed || ctx.Err() != nil {
			p.mu.Unlock()
			p.destroy(c)
			return ctx.Err()
		}
		p.idle = append(p.idle, c)
		p.mu.Unlock()
	}
}

func (p *warmPool) create(ctx context.Context) (*warmContainer, error) {
	tag := fmt.Sprintf("%d-%d-%d", os.Getpid(), time.Now().UnixNano(), p.seq.Add(1))
	name := "kern-warm-" + tag
	workRoot := filepath.Join(p.cfg.WorkRoot, "_warm", tag)
	if err := os.MkdirAll(filepath.Join(p.cfg.WorkRoot, "_node"), 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cacheDir(p.cfg.WorkRoot), 0o777); err != nil {
		return nil, err
	}
	if err := initExecutorWorkRoot(workRoot); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(workRoot, "event.json"), nil, 0o644); err != nil {
		_ = os.RemoveAll(workRoot)
		return nil, err
	}
	ws := "/github/workspaces/" + tag
	out, err := p.docker(ctx, p.containerArgs(name, workRoot, ws)...)
	if err != nil {
		_ = os.RemoveAll(workRoot)
		return nil, err
	}
	id := strings.TrimSpace(string(out))
	if i := strings.IndexByte(id, '\n'); i >= 0 {
		id = id[:i]
	}
	if id == "" {
		id = name
	}
	return &warmContainer{name: name, id: id, workRoot: workRoot, ws: ws}, nil
}

// containerArgs builds the privileged container shape for a warm slot. The
// mounts point at per-slot work directories, cleared in place on borrow so
// /github/cmd, /github/workspace and the slot work root start every job
// empty. Job env is not baked into container config; each step receives a
// fresh env file at docker exec time.
func (p *warmPool) containerArgs(name, workRoot, ws string) []string {
	args := []string{
		"run", "-d", "--name", name,
		"--add-host", "host.docker.internal:host-gateway",
		"-v", "/var/run/docker.sock:/var/run/docker.sock",
	}
	cliDir := filepath.Join(p.cfg.WorkRoot, "_cli")
	if seeded, err := seedDockerCLI(cliDir); err == nil {
		args = append(args, "-v", filepath.Join(seeded, "docker")+":/usr/bin/docker:ro")
		if plugins := filepath.Join(seeded, "cli-plugins"); dirExists(plugins) {
			args = append(args, "-v", plugins+":/usr/libexec/docker/cli-plugins:ro")
		}
	} else if p.log != nil {
		p.log.Warn("docker cli seed failed; warm container lacks docker client", zap.Error(err))
	}
	args = append(args,
		"--memory", valueOr(p.cfg.JobMemory, "1g"),
		"--cpus", valueOr(p.cfg.JobCPUs, "1"),
		"-v", filepath.Join(workRoot, "workspace")+":"+ws,
		"-v", filepath.Join(workRoot, "cmd")+":"+containerCmdDir,
		"-v", filepath.Join(workRoot, "scripts")+":"+containerScriptDir+":ro",
		"-v", filepath.Join(workRoot, "actions")+":"+containerActionsDir,
		"-v", filepath.Join(p.cfg.WorkRoot, "_node")+":"+containerNodeRoot+":ro",
		"-v", cacheDir(p.cfg.WorkRoot)+":"+containerCacheDir,
		"-v", filepath.Join(workRoot, "home")+":"+containerActionHome,
	)
	if sdk := filepath.Join(p.cfg.WorkRoot, "_android-sdk"); pathExists(filepath.Join(sdk, ".complete")) {
		args = append(args,
			"-v", sdk+":/opt/android-sdk",
			"-e", "ANDROID_HOME=/opt/android-sdk",
			"-e", "ANDROID_SDK_ROOT=/opt/android-sdk",
		)
	}
	args = append(args, jobCAMount()...)
	args = append(args, caEnv()...)
	args = append(args,
		"-v", filepath.Join(workRoot, "tmp")+":"+containerTmpDir,
		"-v", filepath.Join(workRoot, "event.json")+":"+containerEventPath+":ro",
		"--entrypoint", "/bin/sh",
		p.image, "-c", privilegedKeepaliveCmd,
	)
	return args
}

// borrow pops one idle container for an eligible claim, resets its slot work
// root and ensures it is running. Returns nil when the pool is empty or the
// claim is not eligible (the caller then starts a fresh container).
func (p *warmPool) borrow(ctx context.Context, claim *Claim) *warmContainer {
	if p == nil || claim == nil || !warmClaimEligible(claim) || claim.Job.Image != p.image {
		return nil
	}
	p.mu.Lock()
	if p.closed || len(p.idle) == 0 {
		p.mu.Unlock()
		return nil
	}
	c := p.idle[0]
	p.idle = p.idle[1:]
	p.mu.Unlock()
	if err := resetExecutorWorkRoot(c.workRoot); err != nil {
		if p.log != nil {
			p.log.Warn("warm container work-root reset failed; destroying", zap.String("container", c.name), zap.Error(err))
		}
		p.destroy(c)
		p.wakeUp()
		return nil
	}
	if _, err := p.docker(ctx, "start", c.name); err != nil {
		if p.log != nil {
			p.log.Warn("warm container start failed; destroying", zap.String("container", c.name), zap.Error(err))
		}
		p.destroy(c)
		p.wakeUp()
		return nil
	}
	p.wakeUp()
	return c
}

func (p *warmPool) destroy(c *warmContainer) {
	if c == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, _ = p.docker(ctx, "rm", "-f", c.name)
	_ = os.RemoveAll(c.workRoot)
}

// close stops the refill loop and removes every idle container and its slot
// work directory. Borrowed containers are removed by their executor cleanup.
func (p *warmPool) close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	cancel := p.cancel
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	p.wg.Wait()
	p.mu.Lock()
	idle := p.idle
	p.idle = nil
	p.mu.Unlock()
	for _, c := range idle {
		p.destroy(c)
	}
	_ = os.Remove(filepath.Join(p.cfg.WorkRoot, "_warm"))
}
