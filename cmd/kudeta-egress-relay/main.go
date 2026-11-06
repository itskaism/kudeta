// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/itskaism/kudeta/egress"
)

func main() {
	socket := flag.String("socket", "", "approved gateway Unix socket")
	address := flag.String("listen", "127.0.0.1:18181", "private loopback listener")
	flag.Parse()
	if *socket == "" {
		fmt.Fprintln(os.Stderr, "executor relay: --socket is required")
		os.Exit(2)
	}
	listener, err := net.Listen("tcp", *address)
	if err != nil {
		fmt.Fprintln(os.Stderr, "executor relay: cannot bind loopback")
		os.Exit(1)
	}
	defer listener.Close()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := egress.Relay(ctx, listener, *socket); err != nil {
		fmt.Fprintln(os.Stderr, "executor relay:", err)
		os.Exit(1)
	}
}
