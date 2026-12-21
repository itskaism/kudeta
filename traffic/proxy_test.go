// SPDX-License-Identifier: AGPL-3.0-or-later

package traffic

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mproxy "github.com/lqqyt2423/go-mitmproxy/proxy"
)

// TestOpenGeneratesTrustedCA covers the interception prerequisite: Open writes a
// parseable CA certificate where CACertPath points, and creates the owned
// directories.
func TestOpenGeneratesTrustedCA(t *testing.T) {
	dir := t.TempDir()
	tr, err := Open(dir, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()

	if want := filepath.Join(dir, "_ca", "mitmproxy-ca-cert.pem"); tr.CACertPath() != want {
		t.Fatalf("CACertPath()=%q, want %q", tr.CACertPath(), want)
	}
	raw, err := os.ReadFile(tr.CACertPath())
	if err != nil {
		t.Fatalf("CA certificate missing: %v", err)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		t.Fatal("CA file is not PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("CA certificate does not parse: %v", err)
	}
	if !cert.IsCA {
		t.Fatal("generated certificate is not a CA")
	}
	for _, sub := range []string{"_index", "_blobs", "_ca"} {
		if st, err := os.Stat(filepath.Join(dir, sub)); err != nil || !st.IsDir() {
			t.Fatalf("%s missing: %v", sub, err)
		}
	}
}

func TestProxyAddr(t *testing.T) {
	for _, tc := range []struct{ addr, want string }{
		{":8788", "http://127.0.0.1:8788"},
		{"127.0.0.1:8788", "http://127.0.0.1:8788"},
		{"0.0.0.0:8788", "http://0.0.0.0:8788"},
	} {
		if got := (&Traffic{addr: tc.addr}).ProxyAddr(); got != tc.want {
			t.Errorf("ProxyAddr(%q)=%q, want %q", tc.addr, got, tc.want)
		}
	}
}

func TestValidateProxyURL(t *testing.T) {
	for _, raw := range []string{
		"http://127.0.0.1:8080",
		"https://proxy.example.com:3128",
		"socks5://10.0.0.1:1080",
		"socks5://user:pass@10.0.0.1:1080",
	} {
		if _, err := ValidateProxyURL(raw); err != nil {
			t.Errorf("ValidateProxyURL(%q): %v", raw, err)
		}
	}
	for _, raw := range []string{
		"127.0.0.1:8080",
		"ftp://host:21",
		"http://",
		"socks4://10.0.0.1:1080",
	} {
		if _, err := ValidateProxyURL(raw); err == nil {
			t.Errorf("ValidateProxyURL(%q) accepted an invalid proxy", raw)
		}
	}
}

func TestSetUpstreamProxyStoreClear(t *testing.T) {
	tr := &Traffic{}
	if tr.upstream.Load() != nil {
		t.Fatal("upstream should start nil")
	}
	if err := tr.SetUpstreamProxy("socks5://user:pass@10.0.0.1:1080"); err != nil {
		t.Fatal(err)
	}
	stored := tr.upstream.Load()
	if stored == nil || stored.Scheme != "socks5" || stored.Host != "10.0.0.1:1080" {
		t.Fatalf("stored upstream=%v", stored)
	}
	if password, _ := stored.User.Password(); stored.User.Username() != "user" || password != "pass" {
		t.Fatalf("credentials lost: %v", stored)
	}
	if err := tr.SetUpstreamProxy("   "); err != nil {
		t.Fatal(err)
	}
	if tr.upstream.Load() != nil {
		t.Fatal("blank value must clear the upstream")
	}
	if err := tr.SetUpstreamProxy("nope://x"); err == nil {
		t.Fatal("invalid value accepted")
	}
	if tr.upstream.Load() != nil {
		t.Fatal("invalid value mutated the upstream")
	}
}

func TestHostOnly(t *testing.T) {
	for in, want := range map[string]string{
		"example.com:443": "example.com",
		"example.com":     "example.com",
		"10.0.0.1:8080":   "10.0.0.1",
	} {
		if got := hostOnly(in); got != want {
			t.Errorf("hostOnly(%q)=%q, want %q", in, got, want)
		}
	}
}

func TestProxyCausedErr(t *testing.T) {
	for _, message := range []string{
		"protocol error: received DATA on a HEAD request",
		"http2: server sent GOAWAY",
		"malformed HTTP response",
	} {
		if !proxyCausedErr(errors.New(message)) {
			t.Errorf("expected proxy-caused: %q", message)
		}
	}
	for _, message := range []string{
		"dial tcp 1.2.3.4:443: connect: connection refused",
		"read: connection reset by peer",
		"context deadline exceeded",
	} {
		if proxyCausedErr(errors.New(message)) {
			t.Errorf("expected target-caused: %q", message)
		}
	}
}

func TestMaybePassthroughFlagsHostOnce(t *testing.T) {
	tr := &Traffic{}
	flow := &mproxy.Flow{Request: &mproxy.Request{URL: &url.URL{Host: "target.test:443"}}}

	tr.maybePassthrough(flow, errors.New("connection refused"))
	if _, flagged := tr.pass.Load("target.test"); flagged {
		t.Fatal("target-caused failure must not flag passthrough")
	}
	tr.maybePassthrough(flow, errors.New("protocol error: received DATA on a HEAD request"))
	if _, flagged := tr.pass.Load("target.test"); !flagged {
		t.Fatal("proxy-caused failure must flag passthrough")
	}
	if _, tunneled := tr.pass.Load(hostOnly("target.test:443")); !tunneled {
		t.Fatal("CONNECT form with port must resolve to the flagged host")
	}
}

func TestRequestHeaderLinesIncludesHost(t *testing.T) {
	request := &mproxy.Request{
		URL:    &url.URL{Host: "target.example:8443"},
		Header: map[string][]string{"Accept": []string{"application/json"}},
	}
	got := requestHeaderLines(request)
	if !strings.Contains(got, "Host: target.example:8443\n") {
		t.Fatalf("missing Host header: %q", got)
	}
	if !strings.Contains(got, "Accept: application/json\n") {
		t.Fatalf("missing regular header: %q", got)
	}
}

func TestSeedToolMetas(t *testing.T) {
	tools := SeedToolMetas()
	wantNames := []string{"traffic_search", "traffic_get", "traffic_blob", "traffic_passive_scan"}
	if len(tools) != len(wantNames) {
		t.Fatalf("tools=%d, want %d", len(tools), len(wantNames))
	}
	for i, want := range wantNames {
		if tools[i].Name() != want {
			t.Fatalf("tool %d = %q, want %q", i, tools[i].Name(), want)
		}
	}
	if tools[0].Description() != TrafficSearchDescription {
		t.Fatal("search tool and catalog description drifted")
	}
}

func TestToolsRequireHost(t *testing.T) {
	tr, _ := openTraffic(t)
	tools := tr.Tools()
	result, err := tools[0].Call(context.Background(), json.RawMessage(`{"contains":"x"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(result.Flatten(), "host is a required parameter") {
		t.Fatalf("result=%q error=%v", result.Flatten(), result.IsError)
	}
}

func TestCloseJoinsBackgroundWork(t *testing.T) {
	dir := t.TempDir()
	tr, err := Open(dir, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	bulkRecord(tr, "close.example.com", 2, 100)
	if _, err := tr.DeleteHostsExact([]string{"close.example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := tr.Close(); err != nil {
		t.Fatalf("Close with pending background work: %v", err)
	}
	if !tr.stopping() {
		t.Fatal("stopping() must report true after Close")
	}
}

// TestProxyRecordsLiveExchange runs a real request through the proxy: the
// listener comes up, the exchange lands in the index, and the raw capture is
// complete.
func TestProxyRecordsLiveExchange(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	tr, err := Open(dir, addr)
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	go tr.Start()
	waitForProxy(t, addr)

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"path":%q}`, r.URL.Path)
	}))
	defer target.Close()

	proxyURL, err := url.Parse(tr.ProxyAddr())
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	response, err := client.Get(target.URL + "/api/hello?q=1")
	if err != nil {
		t.Fatalf("request through proxy: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if !strings.Contains(string(body), "/api/hello") {
		t.Fatalf("target body=%q", body)
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		if n, _ := tr.Count(); n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("exchange was not recorded")
		}
		time.Sleep(10 * time.Millisecond)
	}
	request, captured, err := tr.Get(onlyExchangeID(t, tr))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(request, "GET /api/hello?q=1 HTTP/1.1") {
		t.Fatalf("captured request=%q", request)
	}
	if !strings.Contains(captured, "/api/hello") || !strings.Contains(captured, "HTTP 200") {
		t.Fatalf("captured response=%q", captured)
	}
}

func waitForProxy(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			conn.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("proxy did not listen on %s: %v", addr, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSinkForwardsAndSkipsIncompleteFlows(t *testing.T) {
	tr, _ := openTraffic(t)
	addon := &sink{t: tr}
	addon.Response(&mproxy.Flow{})
	addon.Response(&mproxy.Flow{Request: &mproxy.Request{URL: &url.URL{Host: "x"}}})
	if n, _ := tr.Count(); n != 0 {
		t.Fatalf("incomplete flows recorded: %d", n)
	}
	addon.Response(newFlow("sink.example.com", "GET", "/x", nil, []byte("ok")))
	if n, _ := tr.Count(); n != 1 {
		t.Fatalf("complete flow not recorded: %d", n)
	}
	addon.RequestError(&mproxy.Flow{Request: &mproxy.Request{URL: &url.URL{Host: "sink.example.com:443"}}},
		errors.New("http2: server sent GOAWAY"))
	if _, flagged := tr.pass.Load("sink.example.com"); !flagged {
		t.Fatal("RequestError did not forward to passthrough")
	}
}

func TestSanitize(t *testing.T) {
	for in, want := range map[string]string{
		"":                   "root",
		"_":                  "root",
		"a/b:c?d*e\"f<g>h|i": "a_b_c_d_e_f_g_h_i",
		"host.example.com":   "host.example.com",
	} {
		if got := sanitize(in); got != want {
			t.Errorf("sanitize(%q)=%q, want %q", in, got, want)
		}
	}
	if got := sanitize(strings.Repeat("x", 300)); len(got) != 120 {
		t.Errorf("long host sanitized to %d bytes", len(got))
	}
}

func TestOpenRejectsBlockedDirectory(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(file, "127.0.0.1:0"); err == nil {
		t.Fatal("Open on a regular file succeeded")
	}
}
