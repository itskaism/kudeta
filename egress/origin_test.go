// SPDX-License-Identifier: AGPL-3.0-or-later
package egress

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A client that sends origin-form through the relay still names its target in
// Host. Rejecting it broke otherwise valid curl calls.
func TestGatewayAcceptsOriginFormWithHost(t *testing.T) {
	g, err := New(Options{
		Policy: testPolicy(t, "allow 192.0.2.0/24\n"),
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			if address != "192.0.2.10:8080" {
				return nil, fmt.Errorf("dialed %s", address)
			}
			client, server := net.Pipe()
			go func() {
				defer server.Close()
				reader := bufio.NewReader(server)
				_, _ = reader.ReadString('\n')
				for {
					line, err := reader.ReadString('\n')
					if err != nil || strings.TrimSpace(line) == "" {
						break
					}
				}
				_, _ = server.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nhi"))
			}()
			return client, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()

	req := httptest.NewRequest(http.MethodGet, "/origin/path", nil)
	req.Host = "192.0.2.10:8080"
	rec := httptest.NewRecorder()
	g.forward(rec, req, "")
	if rec.Code != 200 || rec.Body.String() != "hi" {
		t.Fatalf("origin-form = %d %q, want 200 hi", rec.Code, rec.Body.String())
	}
}

// An approved-but-unreachable proxy must not cost the request when the operator
// already allowed direct access.
func TestFixedDialerFallsBackToDirectOnce(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	deadProxy := "socks5://127.0.0.1:1"

	allowed, err := FixedDialer(deadProxy, true)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := allowed(context.Background(), "tcp", listener.Addr().String())
	if err != nil {
		t.Fatalf("direct fallback failed: %v", err)
	}
	_ = conn.Close()

	denied, err := FixedDialer(deadProxy, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := denied(ctx, "tcp", listener.Addr().String()); err == nil {
		t.Fatal("proxy-only route silently used direct access")
	}
}
