package runner

import (
	"fmt"
	"runtime"
	"strings"
)

// execProcess builds the local command that runs the offer inside the job
// container. Line-mode sessions use `docker exec -i`; tty sessions allocate a
// PTY inside the container (`docker exec -i -t`) seeded to the client's
// dimensions with stty, wrapped in util-linux `script` on POSIX so docker sees
// a real local terminal even though the runner's pipes are not one (R8.2).
func execProcess(offer execOffer, container string) (string, []string) {
	inner := offer.Command
	if offer.Interactive && strings.TrimSpace(offer.Command) == "" {
		inner = "exec bash -l 2>/dev/null || exec sh -l"
	}
	flags := []string{"exec", "-i"}
	if offer.TTY {
		flags = append(flags, "-t", "-e", "TERM=xterm-256color")
		cols, rows := offer.TTYCols, offer.TTYRows
		if cols <= 0 {
			cols = 80
		}
		if rows <= 0 {
			rows = 24
		}
		inner = fmt.Sprintf("stty cols %d rows %d 2>/dev/null; %s", cols, rows, inner)
	}
	args := append(flags, container, "sh", "-c", inner)
	if offer.TTY && runtime.GOOS != "windows" {
		// script(1) allocates a local pty for the child; docker exec -t then
		// negotiates a proper PTY and the container sees raw-mode input.
		return "script", []string{"-qefc", "docker " + shellJoinArgs(args), "/dev/null"}
	}
	return "docker", args
}

// shellJoinArgs renders argv for `script -c` with single-quote escaping.
func shellJoinArgs(args []string) string {
	parts := make([]string, len(args))
	for i, a := range args {
		parts[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(parts, " ")
}
