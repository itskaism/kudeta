// SPDX-License-Identifier: AGPL-3.0-or-later
package llmauth

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLoopbackCallbackRejectsNonLoopback(t *testing.T) {
	badAddrs := []string{
		"0.0.0.0:1455",
		":::1455",
		"192.168.1.10:1455",
		"example.com:1455",
		":1455",
		"not-an-addr",
	}
	for _, addr := range badAddrs {
		cb, err := StartLoopbackCallback(context.Background(), addr, "/callback", "st", nil)
		if err == nil {
			_ = cb.Close()
			t.Fatalf("expected error for non-loopback listenAddr %q", addr)
		}
	}

	if _, _, ok := ParseLoopbackRedirectURI("https://console.anthropic.com/oauth/code/callback"); ok {
		t.Fatal("expected HTTPS remote redirect URI to be rejected")
	}
	if _, _, ok := ParseLoopbackRedirectURI("http://0.0.0.0:1455/auth/callback"); ok {
		t.Fatal("expected 0.0.0.0 redirect URI to be rejected")
	}
	addr, path, ok := ParseLoopbackRedirectURI("http://localhost:1455/auth/callback")
	if !ok || addr != "127.0.0.1:1455" || path != "/auth/callback" {
		t.Fatalf("unexpected parse result: addr=%q path=%q ok=%v", addr, path, ok)
	}
}

func TestLoopbackCallbackStateVerifyAndSingleShotShutdown(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	gotCh := make(chan LoopbackCallbackResult, 2)
	var calls atomic.Int32
	cb, err := StartLoopbackCallback(ctx, "127.0.0.1:0", "/auth/callback", "secret-state-42", func(res LoopbackCallbackResult) {
		calls.Add(1)
		gotCh <- res
	})
	if err != nil {
		t.Fatalf("StartLoopbackCallback: %v", err)
	}
	defer cb.Close()

	client := &http.Client{Timeout: 2 * time.Second}

	// Wrong path should 404 without shutting down.
	resp404, err := client.Get("http://" + cb.Addr + "/favicon.ico")
	if err != nil {
		t.Fatalf("GET /favicon.ico: %v", err)
	}
	_ = resp404.Body.Close()
	if resp404.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown path, got %d", resp404.StatusCode)
	}

	// State mismatch must be rejected with 400 and CSP header, keeping listener alive.
	respBadState, err := client.Get(cb.URL + "?code=evil&state=wrong-state")
	if err != nil {
		t.Fatalf("GET wrong state: %v", err)
	}
	bodyBad, _ := io.ReadAll(respBadState.Body)
	_ = respBadState.Body.Close()
	if respBadState.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for mismatched state, got %d (%s)", respBadState.StatusCode, bodyBad)
	}
	if respBadState.Header.Get("Content-Security-Policy") != "default-src 'none'" {
		t.Fatalf("missing strict CSP header: %q", respBadState.Header.Get("Content-Security-Policy"))
	}
	if calls.Load() != 0 {
		t.Fatalf("onCode must not be called on state mismatch")
	}

	// Valid callback delivers code, returns safe HTML, and shuts down listener.
	respOK, err := client.Get(cb.URL + "?code=good_code_99&state=secret-state-42")
	if err != nil {
		t.Fatalf("GET valid callback: %v", err)
	}
	bodyOK, _ := io.ReadAll(respOK.Body)
	_ = respOK.Body.Close()
	if respOK.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on valid callback, got %d (%s)", respOK.StatusCode, bodyOK)
	}
	if respOK.Header.Get("Content-Security-Policy") != "default-src 'none'" {
		t.Fatalf("missing strict CSP on success: %q", respOK.Header.Get("Content-Security-Policy"))
	}
	if !strings.Contains(string(bodyOK), "Sign-in received") {
		t.Fatalf("unexpected success HTML: %s", bodyOK)
	}

	select {
	case res := <-gotCh:
		if res.Code != "good_code_99" || res.State != "secret-state-42" || res.Error != "" {
			t.Fatalf("unexpected callback result: %+v", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for callback result")
	}

	select {
	case <-cb.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("callback server did not shut down after single callback")
	}
	if calls.Load() != 1 {
		t.Fatalf("expected exactly 1 callback delivery, got %d", calls.Load())
	}
}

func TestLoopbackCallbackErrorEscapesHTMLAndDeliversError(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	gotCh := make(chan LoopbackCallbackResult, 1)
	cb, err := StartLoopbackCallback(ctx, "127.0.0.1:0", "/callback", "st1", func(res LoopbackCallbackResult) {
		gotCh <- res
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cb.Close()

	resp, err := http.Get(cb.URL + "?error=access_denied&error_description=%3Cscript%3Ealert(1)%3C/script%3E&state=st1")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on oauth error, got %d", resp.StatusCode)
	}
	if strings.Contains(string(body), "<script>") {
		t.Fatalf("unescaped HTML in error response: %s", body)
	}

	select {
	case res := <-gotCh:
		if res.Error != "access_denied" || !strings.Contains(res.ErrorDescription, "<script>") {
			t.Fatalf("unexpected error result: %+v", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for error result")
	}
	select {
	case <-cb.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("expected listener to shut down after OAuth error callback")
	}
}

func TestLoopbackCallbackPortInUseAndContextCancel(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()

	if _, err := StartLoopbackCallback(context.Background(), occupied.Addr().String(), "/cb", "st", nil); err == nil {
		t.Fatal("expected error when port is already bound")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cb, err := StartLoopbackCallback(ctx, "127.0.0.1:0", "/cb", "st", nil)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-cb.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("expected listener to shut down on context cancel")
	}
}
