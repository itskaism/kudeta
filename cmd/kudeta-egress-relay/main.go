// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/itskaism/kudeta/egress"
)

func signalReady(fd int) error {
	if fd < 0 {
		return nil
	}
	if fd < 3 {
		return fmt.Errorf("invalid ready-fd %d", fd)
	}
	f := os.NewFile(uintptr(fd), "ready")
	if f == nil {
		return fmt.Errorf("invalid ready-fd %d", fd)
	}
	_, err := f.Write([]byte("ok\n"))
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func run(ctx context.Context, socket, address string, readyFD int) error {
	if socket == "" {
		return errors.New("--socket is required")
	}
	if !filepath.IsAbs(socket) {
		return errors.New("executor relay requires an absolute Unix socket")
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return errors.New("cannot bind loopback")
	}
	defer listener.Close()
	tcp, ok := listener.Addr().(*net.TCPAddr)
	if !ok || !tcp.IP.IsLoopback() {
		return errors.New("executor relay must bind loopback")
	}
	if err := signalReady(readyFD); err != nil {
		return fmt.Errorf("signal readiness: %w", err)
	}
	return egress.Relay(ctx, listener, socket)
}

func main() {
	socket := flag.String("socket", "", "approved gateway Unix socket")
	address := flag.String("listen", "127.0.0.1:18181", "private loopback listener")
	readyFD := flag.Int("ready-fd", -1, "optional file descriptor to signal readiness after listen")
	flag.Parse()
	if *socket == "" {
		fmt.Fprintln(os.Stderr, "executor relay: --socket is required")
		os.Exit(2)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, *socket, *address, *readyFD); err != nil {
		fmt.Fprintln(os.Stderr, "executor relay:", err)
		os.Exit(1)
	}
}
