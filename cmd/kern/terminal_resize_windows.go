//go:build windows

package main

import (
	"context"
	"os"

	"golang.org/x/term"
)

// watchTerminalResize reports the initial terminal size once on Windows, where
// there is no SIGWINCH event to subscribe to.
func watchTerminalResize(ctx context.Context, fn func(cols, rows int)) func() {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return func() {}
	}
	go func() {
		if cols, rows, err := term.GetSize(fd); err == nil && cols > 0 && rows > 0 {
			fn(cols, rows)
		}
		<-ctx.Done()
	}()
	return func() {}
}
