package runner

// The port-forwarder honours services.<name>.ports host:container remaps on
// bridge jobs. The service shares the job's network namespace and binds its
// own port; this sibling — the same kern-egress:local image that carries
// the runner binary, invoked as `port-forward` — listens on the declared
// host port inside that netns and splices bytes to the service port, so
// `localhost:<hostPort>` answers the way GitHub-hosted runners promise.
// TCP only: protocol remaps other than /tcp warn and are skipped upstream.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"time"
)

// RunPortForward is the `kern-runner port-forward` entrypoint: a minimal
// TCP splice that accepts on listen and proxies each connection to to.
// Both are host:port; listen's host may be empty ("*:port" shape ":5433").
func RunPortForward(ctx context.Context, listen, to string) error {
	if listen == "" || to == "" {
		return fmt.Errorf("port-forward requires --listen and --to")
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return fmt.Errorf("listen %s: %w", listen, err)
	}
	defer ln.Close()
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("accept: %w", err)
		}
		go spliceTCP(conn, to)
	}
}

// RunStdioConnect is the `kern-runner stdio-connect` entrypoint used by
// preview helper containers. It connects one TCP stream inside the job's
// network namespace to the container's stdin/stdout, letting the runner carry
// a byte stream through `docker run -i` even when the runner itself lives in
// another Docker network.
func RunStdioConnect(ctx context.Context, to string) error {
	if to == "" {
		return fmt.Errorf("stdio-connect requires --to")
	}
	conn, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", to)
	if err != nil {
		return fmt.Errorf("dial %s: %w", to, err)
	}
	defer conn.Close()
	return spliceStdio(ctx, conn, os.Stdin, os.Stdout)
}

func spliceStdio(ctx context.Context, conn net.Conn, in io.Reader, out io.Writer) error {
	inputDone := make(chan struct{})
	outputDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(conn, in)
		if tc, ok := conn.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		close(inputDone)
	}()
	go func() {
		_, _ = io.Copy(out, conn)
		close(outputDone)
	}()
	select {
	case <-ctx.Done():
		_ = conn.Close()
		return ctx.Err()
	case <-inputDone:
		// EOF on stdin is only half the conversation: HTTP responses still
		// arrive after the request body closes.
		<-outputDone
		return nil
	case <-outputDone:
		// The backend finished and every remaining byte has been copied out.
		// Do not wait for stdin, which often stays open for the life of a tunnel.
		return nil
	}
}

func spliceTCP(conn net.Conn, to string) {
	defer conn.Close()
	up, err := net.DialTimeout("tcp", to, 10*time.Second)
	if err != nil {
		fmt.Fprintf(os.Stderr, "port-forward dial %s: %v\n", to, err)
		return
	}
	defer up.Close()
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if tc, ok := dst.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		done <- struct{}{}
	}
	go cp(up, conn)
	go cp(conn, up)
	// Wait for both directions so a half-closed client (CloseWrite) still
	// receives the full upstream response before both sockets close.
	<-done
	<-done
}
