//go:build !windows

package runner

import (
	"os"
	"syscall"
)

// notifyExecResize forwards a terminal resize to the local PTY wrapper
// (script/docker exec) on POSIX systems.
func notifyExecResize(proc *os.Process) {
	if proc == nil {
		return
	}
	_ = proc.Signal(syscall.SIGWINCH)
}
