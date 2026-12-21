// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func buildRelayBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "kudeta-egress-relay")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build relay: %v\n%s", err, out)
	}
	return bin
}

func freeLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func TestSignalReadyValidation(t *testing.T) {
	if err := signalReady(-1); err != nil {
		t.Fatalf("signalReady(-1) = %v, want nil", err)
	}
	for _, fd := range []int{0, 1, 2} {
		if err := signalReady(fd); err == nil {
			t.Errorf("signalReady(%d) succeeded, want error", fd)
		}
	}
}

func TestRelayBinaryReadyFD(t *testing.T) {
	bin := buildRelayBinary(t)
	dir, err := os.MkdirTemp("", "kudeta-relay-cmd-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)

	sock := filepath.Join(dir, "gw.sock")
	upstream, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "RELAY-READY-OK")
	})}
	defer srv.Close()
	go func() { _ = srv.Serve(upstream) }()

	addr := freeLoopbackAddr(t)
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--socket", sock, "--listen", addr, "--ready-fd", "3")
	cmd.ExtraFiles = []*os.File{pw}
	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		t.Fatal(err)
	}
	_ = pw.Close()
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Signal(syscall.SIGTERM)
			_ = cmd.Wait()
		}
	})

	readyCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		raw, rerr := io.ReadAll(bufio.NewReader(pr))
		if rerr != nil {
			errCh <- rerr
			return
		}
		readyCh <- string(raw)
	}()

	select {
	case rerr := <-errCh:
		t.Fatalf("read ready-fd: %v", rerr)
	case line := <-readyCh:
		if line != "ok\n" {
			t.Fatalf("ready-fd payload = %q, want %q", line, "ok\n")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for --ready-fd signal")
	}

	// Listener must already be accepting immediately upon receiving "ok\n".
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Get("http://" + addr + "/ping")
	if err != nil {
		t.Fatalf("request right after ready signal failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "RELAY-READY-OK" {
		t.Fatalf("relay response = %d %q", resp.StatusCode, body)
	}

	_ = cmd.Process.Signal(syscall.SIGTERM)
	if err := cmd.Wait(); err != nil {
		t.Fatalf("relay did not exit cleanly on SIGTERM: %v", err)
	}
}

func TestRelayBinaryReadyFDFailsClosedOnBindError(t *testing.T) {
	bin := buildRelayBinary(t)
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()

	cmd := exec.Command(bin, "--socket", "/tmp/unused.sock", "--listen", occupied.Addr().String(), "--ready-fd", "3")
	cmd.ExtraFiles = []*os.File{pw}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		t.Fatal(err)
	}
	_ = pw.Close()

	raw, err := io.ReadAll(pr)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 0 {
		t.Fatalf("ready-fd received %q despite bind failure", raw)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatalf("relay exited 0 on occupied port; stderr=%q", stderr.String())
	}
}
