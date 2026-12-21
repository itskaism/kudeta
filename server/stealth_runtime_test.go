// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestApplyProxyChainsDoesNotMutateProcessEnv(t *testing.T) {
	realDir := t.TempDir()
	fakeTool(t, realDir, "nmap")
	fakeTool(t, realDir, "httpx")

	origPath := realDir + string(os.PathListSeparator) + "/usr/bin:/bin"
	t.Setenv("PATH", origPath)
	t.Setenv("SSL_CERT_FILE", "/custom/system/ca.pem")
	t.Setenv("CURL_CA_BUNDLE", "/custom/curl/ca.pem")
	t.Setenv("REQUESTS_CA_BUNDLE", "")

	s := &Server{}
	dir := t.TempDir()

	// Concurrent applies must not race or mutate the control-plane process env.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.applyProxyChains(dir, "socks5://127.0.0.1:1080\n")
		}()
	}
	wg.Wait()

	if got := os.Getenv("PATH"); got != origPath {
		t.Fatalf("PATH mutated by applyProxyChains: got %q, want %q", got, origPath)
	}
	if got := os.Getenv("SSL_CERT_FILE"); got != "/custom/system/ca.pem" {
		t.Fatalf("SSL_CERT_FILE mutated: got %q", got)
	}
	if got := os.Getenv("CURL_CA_BUNDLE"); got != "/custom/curl/ca.pem" {
		t.Fatalf("CURL_CA_BUNDLE mutated: got %q", got)
	}
	if got := os.Getenv("REQUESTS_CA_BUNDLE"); got != "" {
		t.Fatalf("REQUESTS_CA_BUNDLE mutated: got %q", got)
	}

	// TLS tool wrappers still carry the impersonate CA inside the wrapper script.
	httpxWrapper, err := os.ReadFile(filepath.Join(dir, "bin", "httpx"))
	if err != nil {
		t.Fatalf("httpx wrapper missing: %v", err)
	}
	if !strings.Contains(string(httpxWrapper), "SSL_CERT_FILE=/etc/impersonate/ca.crt") {
		t.Fatalf("httpx wrapper missing impersonate CA export:\n%s", httpxWrapper)
	}
	if _, err := os.Stat(filepath.Join(dir, "proxychains.conf")); err != nil {
		t.Fatalf("proxychains.conf missing: %v", err)
	}
}
