package runner

import (
	"context"
	"fmt"
	"io"
	"net"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

const (
	previewControlGo   = 'G'
	previewControlOK   = 'O'
	previewTunnelLanes = 12
)

// syncPreviewTunnels starts one small pool of reverse tunnels per active
// preview and cancels pools the control plane no longer advertises.
func (e *executor) syncPreviewTunnels(offers []previewOffer) {
	e.previewMu.Lock()
	defer e.previewMu.Unlock()
	if e.previewsStopped {
		return
	}
	active := map[string]previewOffer{}
	for _, offer := range offers {
		if offer.ID != "" && offer.Port > 0 {
			active[offer.ID] = offer
		}
	}
	for id, cancel := range e.previewTunnels {
		if _, ok := active[id]; !ok {
			cancel()
			delete(e.previewTunnels, id)
		}
	}
	helperWarm := false
	for id, offer := range active {
		if _, ok := e.previewTunnels[id]; ok {
			continue
		}
		if !helperWarm && e.usePreviewHelper() {
			helperWarm = true
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
				defer cancel()
				if _, err := e.ensureEgressImage(ctx); err != nil {
					e.log.Warn("preview helper image warmup failed", zap.Error(err))
				}
			}()
		}
		ctx, cancel := context.WithCancel(context.Background())
		e.previewTunnels[id] = cancel
		for lane := 0; lane < previewTunnelLanes; lane++ {
			e.previewWG.Add(1)
			go func() {
				defer e.previewWG.Done()
				e.previewTunnelLoop(ctx, id, offer.Port)
			}()
		}
	}
}

func (e *executor) stopPreviewTunnels() {
	e.previewMu.Lock()
	if e.previewsStopped {
		e.previewMu.Unlock()
		return
	}
	e.previewsStopped = true
	for id, cancel := range e.previewTunnels {
		cancel()
		delete(e.previewTunnels, id)
	}
	e.previewMu.Unlock()
}

func (e *executor) previewTunnelLoop(ctx context.Context, previewID string, port int) {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		started := time.Now()
		err := e.runPreviewTunnel(ctx, previewID, port)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			e.log.Debug("preview tunnel reconnecting", zap.String("preview", previewID), zap.Error(err))
		}
		if time.Since(started) > 30*time.Second {
			backoff = time.Second
		} else if backoff < 15*time.Second {
			backoff *= 2
			if backoff > 15*time.Second {
				backoff = 15 * time.Second
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
	}
}

// runPreviewTunnel waits for the control plane's assignment byte, connects to
// the declared job-container port, acknowledges, then splices bytes until
// either side closes. One tunnel carries one HTTP request/upgrade at a time.
func (e *executor) runPreviewTunnel(ctx context.Context, previewID string, port int) error {
	ws, err := e.c.previewTunnelDial(ctx, e.jobID, previewID)
	if err != nil {
		return err
	}
	closed := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = ws.Close()
		case <-closed:
		}
	}()
	defer func() {
		close(closed)
		_ = ws.Close()
	}()

	ctrl := []byte{0}
	if _, err := ws.Read(ctrl); err != nil {
		return err
	}
	if ctrl[0] != previewControlGo {
		return fmt.Errorf("unexpected preview control byte %q", ctrl[0])
	}
	target, err := e.dialPreviewTarget(ctx, port)
	if err != nil {
		return fmt.Errorf("connect preview target port %d: %w", port, err)
	}
	defer target.Close()
	if _, err := ws.Write([]byte{previewControlOK}); err != nil {
		return err
	}
	return splicePreviewConns(ws, target)
}

func splicePreviewConns(a, b io.ReadWriteCloser) error {
	errs := make(chan error, 2)
	go func() {
		_, err := io.Copy(a, b)
		errs <- err
	}()
	go func() {
		_, err := io.Copy(b, a)
		errs <- err
	}()
	err := <-errs
	_ = a.Close()
	_ = b.Close()
	return err
}

// previewTargetHost resolves the job container's network address. Trusted
// jobs normally share the host network namespace; bridge jobs need the
// container IP. Host executors have no container boundary and the control
// plane treats them like any other loopback-listening job. Localhost is the
// correct local-mode fallback when the shim exercises this path.
func (e *executor) previewTargetHost() string {
	if e.host || (e.privileged() && !e.serviceBridgeJob()) {
		return "127.0.0.1"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "inspect", "-f",
		`{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}`, e.container).Output()
	if err == nil {
		for _, field := range strings.Fields(string(out)) {
			if ip := net.ParseIP(field); ip != nil && !ip.IsUnspecified() {
				return field
			}
		}
	}
	return "127.0.0.1"
}

// dialPreviewTarget reaches the declared port inside the job's network
// namespace. Host-executor jobs are already in the runner's namespace and use
// a direct loopback dial. Docker jobs use a one-shot helper in the job netns:
// loopback-only servers are unreachable through the container IP, and the
// runner itself is normally containerized without the host network namespace.
// Joining the job container also handles host-network jobs because that
// container's namespace *is* the host namespace.
func (e *executor) dialPreviewTarget(ctx context.Context, port int) (io.ReadWriteCloser, error) {
	if e.usePreviewHelper() {
		return e.dockerPreviewConn(ctx, port)
	}
	return net.DialTimeout("tcp", net.JoinHostPort(e.previewTargetHost(), strconv.Itoa(port)), 5*time.Second)
}

func (e *executor) usePreviewHelper() bool {
	return !e.host && runtime.GOOS == "linux"
}

type dockerStdioConn struct {
	cmd    *exec.Cmd
	name   string
	stdin  io.WriteCloser
	stdout io.ReadCloser
	once   sync.Once
}

func (c *dockerStdioConn) Read(p []byte) (int, error)  { return c.stdout.Read(p) }
func (c *dockerStdioConn) Write(p []byte) (int, error) { return c.stdin.Write(p) }
func (c *dockerStdioConn) Close() error {
	c.once.Do(func() {
		_ = c.stdin.Close()
		if c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
		// Killing the docker CLI does not reliably kill the helper: stdio-close
		// is half of an HTTP conversation, and an idle dev-server connection can
		// otherwise keep the one-shot container alive past --rm.
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = exec.CommandContext(ctx, "docker", "rm", "-f", c.name).Run()
	})
	return nil
}

func (e *executor) dockerPreviewConn(ctx context.Context, port int) (io.ReadWriteCloser, error) {
	image, err := e.ensureEgressImage(ctx)
	if err != nil {
		return nil, fmt.Errorf("preview helper image: %w", err)
	}
	name := fmt.Sprintf("kern-preview-%s-%d", sanitizeID(e.jobID), time.Now().UnixNano())
	args := []string{
		"run", "--rm", "-i", "--name", name,
		"--network", "container:" + e.container,
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--memory", "64m", "--cpus", "0.1",
		image, "stdio-connect", "--to", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)),
	}
	cmd := exec.CommandContext(ctx, "docker", args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go func() { _ = cmd.Wait() }()
	return &dockerStdioConn{cmd: cmd, name: name, stdin: stdin, stdout: stdout}, nil
}
