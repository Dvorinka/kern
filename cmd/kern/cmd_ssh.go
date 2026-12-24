package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/term"
)

// cmdSSH opens a live-exec session into a running job's container (#133):
// `kern ssh <job-id|run-id> [--job KEY] [-c CMD] [--tty]`. Without -c the
// session is interactive — line mode by default; pass --tty for a PTY so
// full-screen programs (vim, top, colors) render and resize events forward.
func (c *cli) cmdSSH(ctx context.Context, args []string) error {
	if err := c.requireAuth(); err != nil {
		return err
	}
	opts, err := parseSSHArgs(args)
	if err != nil {
		return err
	}
	id, err := uuid.Parse(opts.target)
	if err != nil {
		return fmt.Errorf("job or run id must be a uuid — got %q", opts.target)
	}
	var execID string
	if opts.jobKey == "" {
		// Try the id as a job first; a 404 means it names a run instead.
		execID, err = c.openExec(ctx, id.String(), opts.cmd, opts.tty)
		if err != nil {
			if ae, ok := err.(*apiError); !ok || ae.Status != http.StatusNotFound {
				return err
			}
		}
	}
	if execID == "" {
		jobID, err := c.liveJobForRun(ctx, id.String(), opts.jobKey)
		if err != nil {
			return err
		}
		execID, err = c.openExec(ctx, jobID, opts.cmd, opts.tty)
		if err != nil {
			return err
		}
	}
	return c.streamSSH(ctx, execID, opts.cmd == "", opts.tty)
}

type sshOptions struct {
	target string
	jobKey string
	cmd    string
	tty    bool
}

// parseSSHArgs parses `kern ssh <job-id|run-id> [--job KEY] [-c CMD] [--tty] [-- CMD...]`.
// Handled directly instead of parseFlags so single-dash `-c` works as documented
// and `--` preserves remote flags verbatim.
func parseSSHArgs(args []string) (sshOptions, error) {
	var opts sshOptions
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		switch {
		case a == "--tty" || a == "-t":
			opts.tty = true
		case a == "-c" || a == "--c":
			if i+1 >= len(args) {
				return opts, fmt.Errorf("%s requires a command", a)
			}
			i++
			opts.cmd = args[i]
		case strings.HasPrefix(a, "-c="):
			opts.cmd = strings.TrimPrefix(a, "-c=")
		case strings.HasPrefix(a, "--c="):
			opts.cmd = strings.TrimPrefix(a, "--c=")
		case a == "--job":
			if i+1 >= len(args) {
				return opts, fmt.Errorf("--job requires a value")
			}
			i++
			opts.jobKey = args[i]
		case strings.HasPrefix(a, "--job="):
			opts.jobKey = strings.TrimPrefix(a, "--job=")
		case strings.HasPrefix(a, "--"):
			return opts, fmt.Errorf("unknown flag %s", a)
		default:
			pos = append(pos, a)
		}
	}
	if len(pos) == 0 {
		return opts, fmt.Errorf("usage: kern ssh <job-id|run-id> [--job KEY] [-c CMD] [--tty]")
	}
	opts.target = pos[0]
	if opts.cmd == "" && len(pos) > 1 {
		opts.cmd = strings.Join(pos[1:], " ")
	}
	return opts, nil
}

// openExec requests a session on a job and returns its exec ID.
func (c *cli) openExec(ctx context.Context, jobID, cmd string, tty bool) (string, error) {
	var out struct {
		Exec struct {
			ID string `json:"id"`
		} `json:"exec"`
	}
	body := map[string]any{"command": cmd, "interactive": cmd == "", "tty": tty}
	if err := c.api().post(ctx, "/jobs/"+jobID+"/exec", body, &out); err != nil {
		return "", err
	}
	return out.Exec.ID, nil
}

// streamSSH wraps streamExec with optional raw-terminal mode and resize
// forwarding. Raw mode is restored on every exit path (return, error, panic)
// before the deferred restore returns to main.
func (c *cli) streamSSH(ctx context.Context, execID string, interactive, tty bool) error {
	fd := int(os.Stdin.Fd())
	isTTY := tty && term.IsTerminal(fd)
	return runWithTerminalRaw(isTTY, fd, term.MakeRaw, term.Restore, func() error {
		if tty {
			stop := watchTerminalResize(ctx, func(cols, rows int) {
				_ = c.postExecResize(ctx, execID, cols, rows)
			})
			defer stop()
		}
		return c.streamExec(ctx, execID, interactive)
	})
}

// runWithTerminalRaw enables raw mode only for a terminal and guarantees the
// restore call runs before returning — including when fn panics. If restore
// itself fails on a clean path, that error is surfaced.
func runWithTerminalRaw(isTTY bool, fd int, makeRaw func(int) (*term.State, error),
	restore func(int, *term.State) error, fn func() error) (err error) {
	if !isTTY {
		return fn()
	}
	state, err := makeRaw(fd)
	if err != nil {
		return fmt.Errorf("set raw terminal: %w", err)
	}
	defer func() {
		if rerr := restore(fd, state); rerr != nil && err == nil {
			err = rerr
		}
		if r := recover(); r != nil {
			panic(r)
		}
	}()
	return fn()
}

// postExecResize forwards the local terminal dimensions to the exec session.
func (c *cli) postExecResize(ctx context.Context, execID string, cols, rows int) error {
	return c.api().post(ctx, "/exec/"+execID+"/resize", map[string]int{"cols": cols, "rows": rows}, nil)
}

// liveJobForRun picks the single in_progress job on a run, or the one --job
// names when several are live.
func (c *cli) liveJobForRun(ctx context.Context, runID, jobKey string) (string, error) {
	var run struct {
		Jobs []struct {
			ID     string `json:"id"`
			Key    string `json:"key"`
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"jobs"`
	}
	if err := c.api().get(ctx, "/runs/"+runID, nil, &run); err != nil {
		return "", fmt.Errorf("resolve %s: %w", runID, err)
	}
	var live []string
	for _, j := range run.Jobs {
		if j.Status != "in_progress" {
			continue
		}
		if jobKey != "" && j.Key != jobKey && j.Name != jobKey {
			continue
		}
		live = append(live, j.ID)
	}
	switch len(live) {
	case 0:
		return "", fmt.Errorf("no in_progress job on run %s matching --job %q", runID, jobKey)
	case 1:
		return live[0], nil
	default:
		return "", fmt.Errorf("run %s has %d in_progress jobs — pass --job <key>", runID, len(live))
	}
}

// streamExec pumps session output to stdout and local stdin to the remote
// pipe until the session reaches a terminal state. Exit code follows the
// remote command.
func (c *cli) streamExec(ctx context.Context, execID string, interactive bool) error {
	stdinDone := make(chan struct{})
	if interactive || !term.IsTerminal(int(os.Stdin.Fd())) {
		go c.pumpSSHStdin(ctx, execID, stdinDone)
	} else {
		close(stdinDone)
	}
	var off int64
	for {
		var out struct {
			Exec struct {
				State    string `json:"state"`
				ExitCode *int   `json:"exit_code"`
				Error    string `json:"error"`
			} `json:"exec"`
			Data string `json:"data"`
			Size int64  `json:"size"`
		}
		q := url.Values{"after": {fmt.Sprint(off)}}
		if err := c.api().get(ctx, "/exec/"+execID, q, &out); err != nil {
			if ctx.Err() != nil {
				c.cancelExec(execID)
				return exitCodeError{code: 130}
			}
			return err
		}
		if out.Data != "" {
			chunk, _ := base64.StdEncoding.DecodeString(out.Data)
			os.Stdout.Write(chunk)
			off += int64(len(chunk))
		}
		switch out.Exec.State {
		case "done", "failed", "cancelled":
			// The stdin pump is left for process exit — a TTY reader would
			// otherwise block the exit path forever.
			_ = stdinDone
			if out.Exec.Error != "" {
				fmt.Fprintln(os.Stderr, out.Exec.Error)
			}
			if out.Exec.ExitCode != nil && *out.Exec.ExitCode != 0 {
				return exitCodeError{code: *out.Exec.ExitCode}
			}
			if out.Exec.State == "failed" {
				return exitCodeError{code: 1}
			}
			return nil
		}
		select {
		case <-ctx.Done():
			c.cancelExec(execID)
			return exitCodeError{code: 130}
		case <-time.After(400 * time.Millisecond):
		}
	}
}

// cancelExec tells the control plane to cancel the session so the runner kills
// the remote docker exec instead of orphaning it after local Ctrl-C.
func (c *cli) cancelExec(execID string) {
	cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = c.api().del(cctx, "/exec/"+execID)
}

// pumpSSHStdin forwards local stdin to the session blob in canonical line mode.
// runExec uses `docker exec -i` without a PTY, so enabling raw mode here would
// break Enter translation, local echo, and SIGINT.
func (c *cli) pumpSSHStdin(ctx context.Context, execID string, done chan<- struct{}) {
	defer close(done)
	rd := bufio.NewReaderSize(os.Stdin, 4096)
	buf := make([]byte, 4096)
	for {
		n, err := rd.Read(buf)
		if n > 0 {
			if perr := c.postSSHStdin(ctx, execID, buf[:n]); perr != nil {
				return
			}
		}
		if err != nil {
			_ = c.postSSHStdinEOF(ctx, execID)
			return
		}
	}
}

// postSSHStdin ships one chunk; the API wants the raw bytes, not JSON.
func (c *cli) postSSHStdin(ctx context.Context, execID string, data []byte) error {
	cl := c.api()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		cl.base+"/exec/"+execID+"/stdin", bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+cl.token)
	resp, err := cl.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("stdin post: %s", resp.Status)
	}
	return nil
}

func (c *cli) postSSHStdinEOF(ctx context.Context, execID string) error {
	cl := c.api()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		cl.base+"/exec/"+execID+"/stdin?eof=1", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+cl.token)
	resp, err := cl.http.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}
