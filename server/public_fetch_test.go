// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/traffic"
)

func TestPublicFetchBoundaryGateConditions(t *testing.T) {
	prevPeerLookup := boundaryPeerLookup
	boundaryPeerLookup = func(context.Context, string) ([]net.IP, error) { return nil, nil }
	t.Cleanup(func() { boundaryPeerLookup = prevPeerLookup })

	s := &Server{m: &Manager{webSearchOn: true}}

	if _, _, err := s.openPublicFetchBoundary(context.Background(), agent.RunInfo{TaskID: 42}); err == nil {
		t.Fatal("openPublicFetchBoundary admitted a task run (TaskID > 0)")
	}

	nilServer := &Server{}
	if _, _, err := nilServer.openPublicFetchBoundary(context.Background(), agent.RunInfo{}); err == nil {
		t.Fatal("openPublicFetchBoundary admitted nil manager")
	}

	disabled := &Server{m: &Manager{webSearchOn: false}}
	if _, _, err := disabled.openPublicFetchBoundary(context.Background(), agent.RunInfo{}); err == nil {
		t.Fatal("openPublicFetchBoundary admitted run with web_search disabled")
	}

	tr, closeFn, err := s.openPublicFetchBoundary(context.Background(), agent.RunInfo{SessionID: "chat-1"})
	if err != nil || tr == nil || closeFn == nil {
		t.Fatalf("openPublicFetchBoundary failed for enabled unscoped chat: tr=%v closeNil=%v err=%v", tr, closeFn == nil, err)
	}
	if err := closeFn(); err != nil {
		t.Fatalf("closeFn failed: %v", err)
	}
}

func TestPublicFetchBlocksNonHTTPSNonGETAndAuth(t *testing.T) {
	var dialHits atomic.Int32
	tr, closeFn, err := newPublicFetchTransport(
		context.Background(),
		"",
		func(context.Context, string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		},
		nil,
		nil,
		func(context.Context, string, string) (net.Conn, error) {
			dialHits.Add(1)
			return nil, fmt.Errorf("unexpected dial")
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()

	cases := []struct {
		name   string
		method string
		rawURL string
		auth   string
	}{
		{"plain http", http.MethodGet, "http://example.com/", ""},
		{"POST over https", http.MethodPost, "https://example.com/", ""},
		{"HEAD over https", http.MethodHead, "https://example.com/", ""},
		{"URL credentials", http.MethodGet, "https://user:pass@example.com/", ""},
		{"Authorization header", http.MethodGet, "https://example.com/", "Bearer secret"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, tc.rawURL, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.auth != "" {
				req.Header.Set("Authorization", tc.auth)
			}
			if _, err := tr.RoundTrip(req); err == nil {
				t.Fatalf("%s was admitted", tc.name)
			}
		})
	}
	if dialHits.Load() != 0 {
		t.Fatalf("blocked requests triggered %d dial(s)", dialHits.Load())
	}
}

func TestPublicFetchSSRFBlocksNonPublicIPsAndContainerPeers(t *testing.T) {
	peerIPs := map[netip.Addr]struct{}{
		netip.MustParseAddr("172.20.0.2"):   {},
		netip.MustParseAddr("198.51.100.9"): {}, // simulated peer IP to test peer-set block even outside RFC1918
	}

	dnsRecords := map[string][]net.IP{
		"loopback4.example":    {net.ParseIP("127.0.0.1")},
		"loopback4alt.example": {net.ParseIP("127.255.0.1")},
		"loopback6.example":    {net.ParseIP("::1")},
		"mapped-loop.example":  {net.ParseIP("::ffff:127.0.0.1")},
		"rfc1918-10.example":   {net.ParseIP("10.0.0.5")},
		"rfc1918-172.example":  {net.ParseIP("172.16.4.2")},
		"rfc1918-192.example":  {net.ParseIP("192.168.1.10")},
		"mapped-10.example":    {net.ParseIP("::ffff:10.0.0.1")},
		"cgnat.example":        {net.ParseIP("100.64.0.1")},
		"cgnat-hi.example":     {net.ParseIP("100.127.255.254")},
		"metadata.example":     {net.ParseIP("169.254.169.254")},
		"mapped-meta.example":  {net.ParseIP("::ffff:169.254.169.254")},
		"linklocal6.example":   {net.ParseIP("fe80::1")},
		"ula-fc.example":       {net.ParseIP("fc00::1")},
		"ula-fd.example":       {net.ParseIP("fd12:3456:789a::1")},
		"unspec4.example":      {net.ParseIP("0.0.0.0")},
		"thisnet4.example":     {net.ParseIP("0.1.2.3")},
		"unspec6.example":      {net.ParseIP("::")},
		"multicast4.example":   {net.ParseIP("224.0.0.1")},
		"multicast6.example":   {net.ParseIP("ff02::1")},
		"broadcast.example":    {net.ParseIP("255.255.255.255")},
		"nat64.example":        {net.ParseIP("64:ff9b::127.0.0.1")},
		"mixed-rebind.example": {net.ParseIP("93.184.216.34"), net.ParseIP("127.0.0.1")},
		"peer-ip.example":      {net.ParseIP("198.51.100.9")},
		"peer-docker.example":  {net.ParseIP("172.20.0.2")},
	}

	var dialHits atomic.Int32
	tr, closeFn, err := newPublicFetchTransport(
		context.Background(),
		"",
		func(_ context.Context, host string) ([]net.IP, error) {
			if ips, ok := dnsRecords[host]; ok {
				return ips, nil
			}
			return nil, fmt.Errorf("no such host %s", host)
		},
		peerIPs,
		nil,
		func(context.Context, string, string) (net.Conn, error) {
			dialHits.Add(1)
			return nil, fmt.Errorf("SSRF dial escaped")
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()

	targets := []string{
		"https://127.0.0.1/",
		"https://[::1]/",
		"https://10.0.0.1/",
		"https://172.16.0.1/",
		"https://192.168.1.1/",
		"https://100.64.0.1/",
		"https://169.254.169.254/latest/meta-data/",
		"https://[fe80::1]/",
		"https://[fc00::1]/",
		"https://0.0.0.0/",
		"https://224.0.0.1/",
		"https://localhost/",
		"https://sub.localhost/",
		"https://metadata.google.internal/",
		"https://edge/",
		"https://socks/",
		"https://postgres/",
		"https://impersonate/",
	}
	for host := range dnsRecords {
		targets = append(targets, "https://"+host+"/")
	}

	for _, target := range targets {
		req, err := http.NewRequest(http.MethodGet, target, nil)
		if err != nil {
			t.Fatalf("bad test URL %s: %v", target, err)
		}
		if _, err := tr.RoundTrip(req); err == nil {
			t.Errorf("SSRF target %s was admitted", target)
		}
	}
	if dialHits.Load() != 0 {
		t.Fatalf("SSRF targets triggered %d dial(s)", dialHits.Load())
	}
}

func TestPublicFetchAllowsVerifiedPublicHTTPSAndPinsIP(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "PUBLIC-OK")
	}))
	srv.StartTLS()
	defer srv.Close()

	// Trust the test TLS certificate (whose SAN includes 127.0.0.1; verify against
	// the test server's TLS cert pool using a DNS name matching its cert or Insecure?
	// Never InsecureSkipVerify! Use srv's cert pool + custom host or exact server cert).
	// httptest.NewTLSServer generates a cert for "example.com" AND "127.0.0.1"!
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())

	_, srvPort, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	var dialedAddr string
	tr, closeFn, err := newPublicFetchTransport(
		context.Background(),
		"",
		func(_ context.Context, host string) ([]net.IP, error) {
			if host == "example.com" {
				return []net.IP{net.ParseIP("93.184.216.34")}, nil
			}
			return nil, fmt.Errorf("unexpected host %s", host)
		},
		nil,
		roots,
		func(ctx context.Context, network, pinned string) (net.Conn, error) {
			dialedAddr = pinned
			// Redirect verified pinned public IP to our local test TLS listener.
			return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()

	req, err := http.NewRequest(http.MethodGet, "https://example.com:"+srvPort+"/hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("verified public HTTPS request failed: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || string(body) != "PUBLIC-OK" {
		t.Fatalf("unexpected response: status=%d body=%q", resp.StatusCode, body)
	}
	wantPinned := "93.184.216.34:" + srvPort
	if dialedAddr != wantPinned {
		t.Fatalf("dialer received %q, want pinned numeric IP %q", dialedAddr, wantPinned)
	}
}

func TestPublicFetchHonorsWebSearchProxyAndBlocksSSRFBeforeProxy(t *testing.T) {
	prevPeerLookup := boundaryPeerLookup
	prevPublicLookup := publicFetchLookup
	t.Cleanup(func() {
		boundaryPeerLookup = prevPeerLookup
		publicFetchLookup = prevPublicLookup
	})
	boundaryPeerLookup = func(context.Context, string) ([]net.IP, error) { return nil, nil }
	publicFetchLookup = func(_ context.Context, host string) ([]net.IP, error) {
		switch host {
		case "ssrf.example":
			return []net.IP{net.ParseIP("169.254.169.254")}, nil
		case "public.example":
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		default:
			return nil, fmt.Errorf("no such host %s", host)
		}
	}

	var (
		connectHits atomic.Int32
		lastTarget  atomic.Value
	)
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			connectHits.Add(1)
			lastTarget.Store(r.Host)
			hj, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "no hijack", http.StatusInternalServerError)
				return
			}
			conn, rw, err := hj.Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
			_ = rw.Flush()
			// Close immediately after establishing CONNECT tunnel; we only assert
			// the proxy received the pinned numeric IP and never saw SSRF targets.
			_, _ = bufio.NewReader(conn).Peek(1)
			return
		}
		http.Error(w, "only CONNECT", http.StatusMethodNotAllowed)
	}))
	defer proxySrv.Close()

	s := &Server{m: &Manager{webSearchOn: true, webSearchProxy: proxySrv.URL}}
	tr, closeFn, err := s.openPublicFetchBoundary(context.Background(), agent.RunInfo{SessionID: "chat-proxy"})
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()

	// SSRF target must be rejected before the proxy is ever contacted.
	ssrfReq, _ := http.NewRequest(http.MethodGet, "https://ssrf.example/latest/meta-data/", nil)
	if _, err := tr.RoundTrip(ssrfReq); err == nil {
		t.Fatal("SSRF target reached proxy or succeeded")
	}
	if connectHits.Load() != 0 {
		t.Fatalf("proxy saw %d CONNECT request(s) for SSRF target", connectHits.Load())
	}

	// Verified public target must connect through web_search_proxy with pinned numeric IP.
	pubReq, _ := http.NewRequest(http.MethodGet, "https://public.example/", nil)
	_, _ = tr.RoundTrip(pubReq) // TLS fails because dummy proxy closes conn, which is expected.
	if connectHits.Load() != 1 {
		t.Fatalf("proxy saw %d CONNECT request(s), want 1", connectHits.Load())
	}
	if got, _ := lastTarget.Load().(string); got != "93.184.216.34:443" {
		t.Fatalf("proxy CONNECT target = %q, want pinned numeric IP 93.184.216.34:443", got)
	}
}

func TestPublicFetchUnscopedChatAgentIntegration(t *testing.T) {
	prevPeerLookup := boundaryPeerLookup
	prevExec := agent.OpenExecutionBoundary
	prevPublic := agent.OpenPublicFetchBoundary
	prevAugment := agent.ToolAugment
	prevResolve := agent.ToolResolve
	t.Cleanup(func() {
		boundaryPeerLookup = prevPeerLookup
		agent.OpenExecutionBoundary = prevExec
		agent.OpenPublicFetchBoundary = prevPublic
		agent.ToolAugment = prevAugment
		agent.ToolResolve = prevResolve
	})

	boundaryPeerLookup = func(context.Context, string) ([]net.IP, error) { return nil, nil }
	agent.ToolAugment = nil
	agent.ToolResolve = nil

	s := &Server{m: &Manager{webSearchOn: true}}
	agent.OpenExecutionBoundary = s.openExecutionBoundary
	agent.OpenPublicFetchBoundary = s.openPublicFetchBoundary

	// Verify via AugmentTools with unscoped chat RunInfo (TaskID == 0):
	// Bash stays hard-refused even when web_search is enabled, and WebFetch blocks
	// HTTP and loopback/metadata SSRF via openPublicFetchBoundary.
	ctx := agent.WithRunInfo(context.Background(), agent.RunInfo{TaskID: 0, SessionID: "chat-e2e"})
	dir := t.TempDir()
	tc := &actool.ToolContext{WorkingDir: dir}

	// Build a minimal base containing Bash + WebFetch without web_search first.
	toolsNoSearch, _, cleanupNoSearch := agent.AugmentTools(ctx, "assistant", []actool.CoreTool{actool.NewBash()})
	defer cleanupNoSearch()
	var fetchNoSearch, bashNoSearch actool.CoreTool
	for _, tool := range toolsNoSearch {
		switch tool.Name() {
		case "WebFetch":
			fetchNoSearch = tool
		case "Bash":
			bashNoSearch = tool
		}
	}
	if fetchNoSearch == nil || bashNoSearch == nil {
		t.Fatalf("expected WebFetch and Bash in assembled tools")
	}

	in, _ := json.Marshal(map[string]any{"url": "https://127.0.0.1/"})
	res, err := fetchNoSearch.Call(ctx, in, tc)
	if err != nil || !res.IsError || !strings.Contains(res.Flatten(), "unscoped chat is offline") {
		t.Fatalf("unscoped WebFetch without web_search not offline: %+v %v", res, err)
	}

	bashIn, _ := json.Marshal(map[string]any{"command": "id"})
	bashRes, err := bashNoSearch.Call(ctx, bashIn, tc)
	if err != nil || !bashRes.IsError || !strings.Contains(bashRes.Flatten(), "unscoped chat is offline") {
		t.Fatalf("unscoped Bash not offline: %+v %v", bashRes, err)
	}

	// Ensure TLS helper compiles cleanly with tls.VersionTLS12 check on public transport.
	tr, closeFn, err := s.openPublicFetchBoundary(ctx, agent.RunInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()
	pfrt, ok := tr.(*publicFetchRoundTripper)
	if !ok || pfrt.base.TLSClientConfig == nil || pfrt.base.TLSClientConfig.MinVersion != tls.VersionTLS12 {
		t.Fatalf("public transport missing strict TLS 1.2 minimum")
	}
}

func TestExecutionTrafficObserveGate(t *testing.T) {
	tr := &traffic.Traffic{}

	if (&Server{m: &Manager{traffic: nil, trafficOn: true}}).shouldObserveExecutionTraffic(agent.RunInfo{TaskID: 1}) {
		t.Fatal("nil traffic store should not observe")
	}
	if (&Server{m: &Manager{traffic: tr, trafficOn: false}}).shouldObserveExecutionTraffic(agent.RunInfo{TaskID: 1}) {
		t.Fatal("disabled traffic capture should not observe regular task runs")
	}
	if !(&Server{m: &Manager{traffic: tr, trafficOn: true}}).shouldObserveExecutionTraffic(agent.RunInfo{TaskID: 1}) {
		t.Fatal("enabled traffic capture should observe task runs")
	}
	if !(&Server{m: &Manager{traffic: tr, trafficOn: false}}).shouldObserveExecutionTraffic(agent.RunInfo{TaskID: 1, RetestID: 9}) {
		t.Fatal("retest run should observe traffic even when global traffic capture is off")
	}
}
