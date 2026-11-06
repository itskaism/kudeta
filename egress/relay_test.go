// SPDX-License-Identifier: AGPL-3.0-or-later
package egress

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRelayUsesOnlyFixedUnixSocketAndClosesClients(t *testing.T) {
	dir, err := os.MkdirTemp("", "kudeta-relay-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "p.sock")
	upstream, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "UNIX-CONTROL") })}
	defer server.Close()
	go func() { _ = server.Serve(upstream) }()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Relay(ctx, listener, socket) }()
	client := &http.Client{Timeout: time.Second}
	res, err := client.Get("http://" + listener.Addr().String() + "/control")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if string(body) != "UNIX-CONTROL" {
		t.Fatalf("body=%q", body)
	}
	connection, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("relay retained a client after cancellation")
	}
	_ = connection.SetReadDeadline(time.Now().Add(time.Second))
	var b [1]byte
	if _, err := connection.Read(b[:]); err == nil {
		t.Fatal("client connection survived cancellation")
	}
}
func TestRelayRejectsNonLoopbackListener(t *testing.T) {
	listener, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := Relay(context.Background(), listener, "/tmp/fixed.sock"); err == nil {
		t.Fatal("non-loopback relay accepted")
	}
}
