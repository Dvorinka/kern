//go:build windows

package runner

import "os"

// notifyExecResize is a no-op on Windows where docker exec owns the console.
func notifyExecResize(proc *os.Process) {}
