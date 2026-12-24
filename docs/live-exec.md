# Live-job exec (`kern ssh`)

Shell into a running job's container while the job is still executing — the
`depot ci ssh` equivalent for debugging stuck builds (#132, #133).

## Design

```
user:    kern ssh <job-id|run-id> [--job KEY] [-c CMD] [--tty]
            │  1. POST /jobs/:id/exec {command, interactive, tty}   (admin role)
            ▼
control:   exec_requests row, state=pending
            │  2. delivered on the runner's next heartbeat (~10s)
            ▼
runner:    POST /runners/exec/:id/start → docker exec -i <container> sh -c CMD
           (interactive: `sh -c 'exec bash -l || exec sh -l'`)
           (tty: `docker exec -i -t -e TERM=xterm-256color ... stty cols C rows R; ...`
            wrapped in `script -qefc` on POSIX so the PTY negotiates correctly)
            │  3. output chunks → POST /runners/exec/:id/output → blob
            │     exec/<job>/<exec>.out   (masked like step logs)
            │  4. stdin poll   → GET  /runners/exec/:id/stdin?after=N
            │     exec/<job>/<exec>.stdin (user appends via API)
            ▼
user:    5. GET /exec/:id?after=N every 400ms -> stream output, next_offset, exit code
            POST /exec/:id/resize {cols, rows} forwards terminal size (tty)
            DELETE /exec/:id cancels a pending/running exec session
```

All state lives in Postgres + the blob store, so the channel works across
API replicas - no session pinning needed.

## Gates

- **Role**: create, read (`GET /exec/:id`), stdin, and cancel all require
  `admin` role and the `admin` API token scope — live-container output is
  privileged data and must not be readable by org members or read-scoped
  tokens.
- **Trust**: only `trusted` and `protected` Docker runs allow exec.
  fork/pull_request/deployment runs are refused at creation - an operator
  shell must never be invited into a sandbox running untrusted code.
- **Executor**: docker only. Host executors have no container boundary;
  the create call returns `host_executor`.
- **Lifecycle**: a job finishing sweeps its live exec rows to `failed`;
  a pending request nobody picks up expires after two minutes.

## PTY mode (`--tty`)

Line mode remains the default for scripted `-c` calls. Pass `--tty` (or
`-t`) to allocate a PTY inside the job container so full-screen programs
(`vim`, `top`, colors, job control) render correctly:

```sh
kern ssh <run-id> --job build --tty
```

The CLI enables raw terminal mode only when stdin is a real terminal and
guarantees `term.Restore` runs on every exit path (return, error, panic).
It sends the initial terminal size, forwards `SIGWINCH` changes through
`POST /exec/:id/resize` (persisted as `tty_cols`/`tty_rows`), and the runner
passes the dimensions to the container PTY via `stty` and forwards later
resizes to the PTY wrapper. The control plane stores the requested size and
the runner picks it up on its next stdin poll.

## Limits

- Without `--tty` the shell stays in line mode (stdin forwarded, readline
  works, curses does not).
- stdout and stderr merge into one output blob.
- Pickup latency is one heartbeat interval (~10s worst case).

## Usage

```
kern ssh <job-id> -c 'cat /etc/os-release'
kern ssh <run-id> --job build            # interactive line-mode shell
kern ssh <run-id> --job build --tty      # interactive PTY shell
echo 'make test' | kern ssh <job-id> -c sh
```
