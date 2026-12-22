// SPDX-License-Identifier: AGPL-3.0-or-later

package egress

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/itskaism/kudeta/scope"
)

func TestExpandHeaderCredentialsAndGatewayRedactedObserve(t *testing.T) {
	// Unit-test direct helper edge cases first.
	h := http.Header{"Authorization": {"Bearer {{KUDETA_CRED:admin}}"}}
	expanded, err := ExpandHeaderCredentials("app.example.test", h, func(host, name string) (string, error) {
		if host != "app.example.test" || name != "admin" {
			return "", errors.New("not authorized for host")
		}
		return "secret-token-xyz", nil
	})
	if err != nil || !expanded {
		t.Fatalf("ExpandHeaderCredentials expanded=%v err=%v", expanded, err)
	}
	if got := h.Get("Authorization"); got != "Bearer secret-token-xyz" {
		t.Fatalf("Authorization = %q, want Bearer secret-token-xyz", got)
	}

	// Reject header-injection CR/LF in expanded value.
	bad := http.Header{"X-Token": {"{{KUDETA_CRED:evil}}"}}
	if _, err := ExpandHeaderCredentials("app.example.test", bad, func(string, string) (string, error) {
		return "ok\r\nX-Injected: 1", nil
	}); err == nil {
		t.Fatal("expected CRLF credential value to be rejected")
	}

	// End-to-end through Gateway: upstream receives secret, Observe sees placeholder only.
	var upstreamAuth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer upstream.Close()

	policy, err := scope.Compile("allow 127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	var obsMu sync.Mutex
	var observedAuth string
	obsDone := make(chan struct{}, 1)

	gw, err := New(Options{
		Policy: func(context.Context) (*scope.Policy, error) { return policy, nil },
		Observe: func(ex Exchange) {
			obsMu.Lock()
			observedAuth = ex.RequestHeaders.Get("Authorization")
			obsMu.Unlock()
			select {
			case obsDone <- struct{}{}:
			default:
			}
		},
		ExpandCredential: func(host, name string) (string, error) {
			if host == "127.0.0.1" && name == "alice" {
				return "real-alice-secret-999", nil
			}
			return "", errors.New("credential not bound to host")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Close()

	sock := filepath.Join(t.TempDir(), "gw.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_ = os.Chmod(sock, 0o600)
	srv := &http.Server{Handler: gw}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	tr, err := ClientTransport(sock, gw.RootPEM())
	if err != nil {
		t.Fatal(err)
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr}

	// Authorized placeholder expands on wire but never enters Observe.
	req, _ := http.NewRequest(http.MethodGet, upstream.URL+"/profile", nil)
	req.Header.Set("Authorization", "Bearer {{KUDETA_CRED:alice}}")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if upstreamAuth != "Bearer real-alice-secret-999" {
		t.Fatalf("upstream Authorization = %q, want expanded secret", upstreamAuth)
	}
	<-obsDone
	obsMu.Lock()
	gotObs := observedAuth
	obsMu.Unlock()
	if strings.Contains(gotObs, "real-alice-secret-999") || gotObs != "Bearer {{KUDETA_CRED:alice}}" {
		t.Fatalf("Observe leaked expanded secret or dropped placeholder: %q", gotObs)
	}

	// Unknown / unauthorized placeholder fails closed with 403.
	req2, _ := http.NewRequest(http.MethodGet, upstream.URL+"/profile", nil)
	req2.Header.Set("Authorization", "Bearer {{KUDETA_CRED:bob}}")
	resp2, err := client.Do(req2)
	if err != nil {
		t.Fatalf("gateway request 2 failed: %v", err)
	}
	_, _ = io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden {
		t.Fatalf("unauthorized credential placeholder status = %d, want 403", resp2.StatusCode)
	}
}
