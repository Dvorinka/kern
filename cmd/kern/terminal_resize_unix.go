//go:build !windows

package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/term"
)

// watchTerminalResize reports the local terminal size immediately and after
// every SIGWINCH until the returned stop func or ctx ends. No-op when stdin
// is not a terminal.
func watchTerminalResize(ctx context.Context, fn func(cols, rows int)) func() {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGWINCH)
	go func() {
		defer signal.Stop(ch)
		emit := func() {
			if cols, rows, err := term.GetSize(fd); err == nil && cols > 0 && rows > 0 {
				fn(cols, rows)
			}
		}
		emit()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ch:
				emit()
			}
		}
	}()
	return cancel
}
