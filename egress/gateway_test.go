// SPDX-License-Identifier: AGPL-3.0-or-later
package egress

import (
	"bufio"
	"bytes"
	"context"
	"crypto/x509"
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
	"sync/atomic"
	"testing"
	"time"

	"github.com/itskaism/kudeta/guard"
	"github.com/itskaism/kudeta/scope"
)

func testPolicy(t *testing.T, text string) func(context.Context) (*scope.Policy, error) {
	t.Helper()
	p, err := scope.Compile(text)
	if err != nil {
		t.Fatal(err)
	}
	return func(context.Context) (*scope.Policy, error) { return p, nil }
}
func gatewayClient(t *testing.T, opts Options) (*Gateway, *http.Client) {
	t.Helper()
	g, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "kudeta-egress-test-")
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "p.sock")
	listener, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: g, ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(listener) }()
	tr, err := ClientTransport(sock, g.RootPEM())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		tr.CloseIdleConnections()
		_ = g.Close()
		_ = srv.Close()
		_ = listener.Close()
		_ = os.RemoveAll(dir)
	})
	return g, &http.Client{Transport: tr, Timeout: 5 * time.Second}
}
func response(t *testing.T, c *http.Client, method, target string) (int, string) {
	t.Helper()
	r, err := http.NewRequest(method, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func TestGatewayRedirectRechecksScope(t *testing.T) {
	var deniedHits atomic.Int32
	outside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { deniedHits.Add(1); fmt.Fprint(w, "OUTSIDE") }))
	defer outside.Close()
	inside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/allowed/redirect" {
			http.Redirect(w, r, outside.URL, http.StatusFound)
			return
		}
		fmt.Fprint(w, "CONTROL")
	}))
	defer inside.Close()
	_, client := gatewayClient(t, Options{Policy: testPolicy(t, "allow "+inside.URL+"/allowed")})
	if status, body := response(t, client, "GET", inside.URL+"/allowed/control"); status != 200 || body != "CONTROL" {
		t.Fatalf("normal control: %d %q", status, body)
	}
	if status, _ := response(t, client, "GET", inside.URL+"/allowed/redirect"); status != 403 {
		t.Fatalf("outside redirect status=%d", status)
	}
	if deniedHits.Load() != 0 {
		t.Fatal("out-of-scope server received the redirected request")
	}
	for _, path := range []string{"/private", "/allowed/../private", "/allowed/%2e%2e/private", "/allowed/%252e%252e/private"} {
		if status, _ := response(t, client, "GET", inside.URL+path); status != 403 && status != 400 {
			t.Fatalf("path %q admitted: %d", path, status)
		}
	}
}

func TestGatewayInspectsTLSRequestsAndPath(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); fmt.Fprint(w, "TLS-CONTROL") }))
	defer target.Close()
	roots := x509.NewCertPool()
	roots.AddCert(target.Certificate())
	_, client := gatewayClient(t, Options{Policy: testPolicy(t, "allow "+target.URL+"/allowed"), Roots: roots})
	if status, body := response(t, client, "GET", target.URL+"/allowed"); status != 200 || body != "TLS-CONTROL" {
		t.Fatalf("TLS normal control: %d %q", status, body)
	}
	if status, _ := response(t, client, "GET", target.URL+"/private"); status != 403 {
		t.Fatalf("TLS path not blocked: %d", status)
	}
	if hits.Load() != 1 {
		t.Fatalf("target saw %d requests, want only normal control", hits.Load())
	}
}

func TestGatewayPinsTheAddressActuallyDialed(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); fmt.Fprint(w, r.Host) }))
	defer target.Close()
	u, _ := url.Parse(target.URL)
	_, port, _ := net.SplitHostPort(u.Host)
	var bad atomic.Bool
	var dnsFailure atomic.Bool
	var lookups atomic.Int32
	_, client := gatewayClient(t, Options{Policy: testPolicy(t, "allow pinned.test:"+port+"\nallow 203.0.113.0/24:"+port), Lookup: func(context.Context, string) ([]net.IP, error) {
		lookups.Add(1)
		if dnsFailure.Load() {
			return nil, errors.New("unavailable")
		}
		if bad.Load() {
			return []net.IP{net.ParseIP("203.0.113.9"), net.ParseIP("203.0.114.1")}, nil
		}
		return []net.IP{net.ParseIP("203.0.113.9")}, nil
	}, Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != net.JoinHostPort("203.0.113.9", port) {
			return nil, fmt.Errorf("not the admitted numeric address: %s", address)
		}
		return (&net.Dialer{}).DialContext(ctx, network, u.Host)
	}})
	url := "http://pinned.test:" + port + "/control"
	if status, body := response(t, client, "GET", url); status != 200 || body != "pinned.test:"+port {
		t.Fatalf("normal control: %d %q", status, body)
	}
	bad.Store(true)
	if status, _ := response(t, client, "GET", url); status != 403 {
		t.Fatalf("mixed/rebound addresses admitted: %d", status)
	}
	dnsFailure.Store(true)
	if status, _ := response(t, client, "GET", url); status != 403 {
		t.Fatalf("DNS failure admitted: %d", status)
	}
	if hits.Load() != 1 || lookups.Load() != 3 {
		t.Fatalf("hits=%d lookups=%d", hits.Load(), lookups.Load())
	}
}

func TestGatewayMetersRequestsNotToolLaunches(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); fmt.Fprint(w, "ok") }))
	defer target.Close()
	limit := guard.NewTargetLimiter(.1, 1)
	_, client := gatewayClient(t, Options{Policy: testPolicy(t, "allow "+target.URL), Wait: limit.Wait})
	if status, _ := response(t, client, "GET", target.URL); status != 200 {
		t.Fatalf("normal control: %d", status)
	}
	if status, body := response(t, client, "GET", target.URL); status != 403 || !strings.Contains(body, "budget") {
		t.Fatalf("second wire request not budgeted: %d %q", status, body)
	}
	if hits.Load() != 1 {
		t.Fatalf("over-budget request reached target: hits=%d", hits.Load())
	}
}

func TestGatewayNeverReplaysFailedWrite(t *testing.T) {
	var writes atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writes.Add(1)
		w.WriteHeader(500)
		fmt.Fprint(w, "committed then failed")
	}))
	defer target.Close()
	_, client := gatewayClient(t, Options{Policy: testPolicy(t, "allow "+target.URL)})
	if status, _ := response(t, client, "POST", target.URL); status != 500 {
		t.Fatalf("status=%d", status)
	}
	if writes.Load() != 1 {
		t.Fatalf("write replayed %d times", writes.Load())
	}
}

func TestGatewayAdmitsH2COfferOnly(t *testing.T) {
	type hopHeaders struct {
		upgrade, settings string
	}
	var hop atomic.Value
	var forwarded atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwarded.Add(1)
		hop.Store(hopHeaders{r.Header.Get("Upgrade"), r.Header.Get("HTTP2-Settings")})
		fmt.Fprint(w, "plain")
	}))
	defer target.Close()
	_, client := gatewayClient(t, Options{Policy: testPolicy(t, "allow "+target.URL)})
	request := func(offers ...string) (int, string) {
		t.Helper()
		r, err := http.NewRequest("GET", target.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, offer := range offers {
			r.Header.Add("Upgrade", offer)
		}
		r.Header.Add("Connection", "Upgrade")
		r.Header.Add("Connection", "HTTP2-Settings")
		r.Header.Set("HTTP2-Settings", "AAMAAABkAAQAAP__")
		resp, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	for _, offers := range [][]string{{"h2c"}, {"H2C"}, {"h2c, h2c"}, {"h2c", "H2C"}} {
		if status, body := request(offers...); status != 200 || body != "plain" {
			t.Fatalf("offers %q status=%d body=%q", offers, status, body)
		}
		if got, _ := hop.Load().(hopHeaders); got != (hopHeaders{}) {
			t.Fatalf("offers %q leaked hop headers %+v upstream", offers, got)
		}
	}
	before := forwarded.Load()
	for _, offers := range [][]string{{"websocket"}, {"h2c, websocket"}, {"h2c", "websocket"}} {
		if status, _ := request(offers...); status != 403 {
			t.Fatalf("offers %q status=%d", offers, status)
		}
	}
	if forwarded.Load() != before {
		t.Fatal("an unmetered protocol upgrade reached the upstream")
	}
}

func TestGatewayNoPolicyNoDestination(t *testing.T) {
	var calls atomic.Int32
	_, client := gatewayClient(t, Options{Policy: testPolicy(t, ""), Dial: func(context.Context, string, string) (net.Conn, error) {
		calls.Add(1)
		return nil, errors.New("should not dial")
	}})
	if status, _ := response(t, client, "GET", "http://127.0.0.1:1234/"); status != 403 {
		t.Fatalf("status=%d", status)
	}
	if calls.Load() != 0 {
		t.Fatal("open policy reached a destination")
	}
}

func TestGatewayHostnameDoesNotAuthorizeInternalAddress(t *testing.T) {
	var calls atomic.Int32
	_, client := gatewayClient(t, Options{Policy: testPolicy(t, "allow internal.test"), Lookup: func(context.Context, string) ([]net.IP, error) { return []net.IP{net.ParseIP("127.0.0.1")}, nil }, Dial: func(context.Context, string, string) (net.Conn, error) {
		calls.Add(1)
		return nil, errors.New("should not dial")
	}})
	if status, _ := response(t, client, "GET", "http://internal.test/"); status != 403 {
		t.Fatalf("status=%d", status)
	}
	if calls.Load() != 0 {
		t.Fatal("hostname admitted a private destination without IP authorization")
	}
}

func TestFixedProxyReceivesPinnedIP(t *testing.T) {
	var authority atomic.Value
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "normal") }))
	defer target.Close()
	u, _ := url.Parse(target.URL)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" {
			http.Error(w, "not CONNECT", 400)
			return
		}
		authority.Store(r.Host)
		upstream, err := net.Dial("tcp", u.Host)
		if err != nil {
			t.Error(err)
			return
		}
		defer upstream.Close()
		client, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer client.Close()
		_, _ = rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
		_ = rw.Flush()
		done := make(chan struct{})
		go func() { _, _ = io.Copy(upstream, rw); close(done) }()
		_, _ = io.Copy(client, upstream)
		_ = client.Close()
		<-done
	}))
	defer proxy.Close()
	dial, err := FixedDialer(proxy.URL, false)
	if err != nil {
		t.Fatal(err)
	}
	c, err := dial(context.Background(), "tcp", "203.0.113.27:8080")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = fmt.Fprint(c, "GET / HTTP/1.1\r\nHost: pinned.test\r\nConnection: close\r\n\r\n")
	res, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if authority.Load() != "203.0.113.27:8080" || string(body) != "normal" {
		t.Fatalf("authority=%v body=%q", authority.Load(), body)
	}
	if _, err := FixedDialer("", false); err == nil {
		t.Fatal("unapproved direct route accepted")
	}
}

func TestGatewayObserverCapturesAdmittedExchange(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Test", "yes")
		fmt.Fprintf(w, "ECHO:%s", body)
	}))
	defer target.Close()
	observed := make(chan Exchange, 1)
	_, client := gatewayClient(t, Options{
		Policy:  testPolicy(t, "allow "+target.URL+"/allowed"),
		Observe: func(e Exchange) { observed <- e },
	})
	req, _ := http.NewRequest("POST", target.URL+"/allowed/item?q=1", bytes.NewReader([]byte("PAYLOAD")))
	req.Header.Set("Content-Type", "text/plain")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "ECHO:PAYLOAD" {
		t.Fatalf("client body=%q", body)
	}
	select {
	case e := <-observed:
		if e.Method != "POST" || e.Status != 200 || string(e.RequestBody) != "PAYLOAD" || string(e.ResponseBody) != "ECHO:PAYLOAD" {
			t.Fatalf("observed=%+v", e)
		}
		if e.ResponseHeaders.Get("X-Test") != "yes" || e.RequestHeaders.Get("Content-Type") != "text/plain" {
			t.Fatalf("headers lost: %+v", e)
		}
		if e.RequestTruncated || e.ResponseTruncated {
			t.Fatal("small exchange marked truncated")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("observer not called")
	}
}

func TestGatewayObserverMarksTruncatedResponse(t *testing.T) {
	big := bytes.Repeat([]byte("A"), captureLimit+10)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(big)
	}))
	defer target.Close()
	observed := make(chan Exchange, 1)
	_, client := gatewayClient(t, Options{
		Policy:  testPolicy(t, "allow "+target.URL+"/allowed"),
		Observe: func(e Exchange) { observed <- e },
	})
	resp, err := client.Get(target.URL + "/allowed")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if len(got) != len(big) {
		t.Fatalf("client got %d bytes, want %d", len(got), len(big))
	}
	select {
	case e := <-observed:
		if !e.ResponseTruncated || len(e.ResponseBody) != captureLimit {
			t.Fatalf("truncated=%v len=%d", e.ResponseTruncated, len(e.ResponseBody))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("observer not called")
	}
}

func TestGatewayPreservesExplicitSessionCookie(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "cookie="+r.Header.Get("Cookie"))
	}))
	defer target.Close()
	observed := make(chan Exchange, 1)
	_, client := gatewayClient(t, Options{
		Policy:  testPolicy(t, "allow "+target.URL+"/allowed"),
		Observe: func(e Exchange) { observed <- e },
	})
	req, _ := http.NewRequest("GET", target.URL+"/allowed", nil)
	req.Header.Set("Cookie", "session=alice")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "cookie=session=alice" {
		t.Fatalf("upstream cookie=%q", body)
	}
	select {
	case e := <-observed:
		if e.RequestHeaders.Get("Cookie") != "session=alice" {
			t.Fatalf("captured cookie=%q", e.RequestHeaders.Get("Cookie"))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("observer not called")
	}
}

func TestGatewayConditionalPathAmbiguity(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, r.RequestURI)
	}))
	defer target.Close()
	tu, _ := url.Parse(target.URL)
	_, port, _ := net.SplitHostPort(tu.Host)

	lookup := func(context.Context, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("203.0.113.9")}, nil
	}
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, tu.Host)
	}

	// Host-wide scope: traversal, encoded slashes, double-encoding, and null-byte payloads are allowed.
	hostGw, hostClient := gatewayClient(t, Options{
		Policy: testPolicy(t, "allow example.com:"+port+"\nallow 203.0.113.0/24:"+port),
		Lookup: lookup,
		Dial:   dial,
	})
	baseURL := "http://example.com:" + port
	for _, rawPath := range []string{
		"/../../etc/passwd",
		"/%2e%2e/%2f",
		"/%252e%252e/etc/passwd",
		"/file%00.png",
		"/..%5cetc%5cpasswd",
	} {
		status, body := response(t, hostClient, "GET", baseURL+rawPath)
		if status != 200 {
			t.Fatalf("host-wide scope rejected %q: status=%d body=%q", rawPath, status, body)
		}
		if body != rawPath {
			t.Fatalf("upstream saw RequestURI %q, want verbatim %q", body, rawPath)
		}
	}

	// Invalid authority (userinfo or invalid port) must still be rejected with 400 on host-wide scope.
	for _, badURL := range []string{
		"http://user:pass@example.com:" + port + "/ok",
		"http://example.com:99999/ok",
		"ftp://example.com:" + port + "/ok",
	} {
		req := httptest.NewRequest(http.MethodGet, badURL, nil)
		rec := httptest.NewRecorder()
		hostGw.ServeHTTP(rec, req)
		if rec.Code != 400 {
			t.Fatalf("invalid authority %q status=%d, want 400", badURL, rec.Code)
		}
	}

	// URL-prefix allow scope: path ambiguity remains strictly rejected with 400.
	hits.Store(0)
	_, prefixClient := gatewayClient(t, Options{
		Policy: testPolicy(t, "allow http://example.com:"+port+"/api\nallow 203.0.113.0/24:"+port),
		Lookup: lookup,
		Dial:   dial,
	})
	for _, rawPath := range []string{
		"/../../etc/passwd",
		"/%2e%2e/%2f",
		"/api/../private",
		"/api/%2e%2e/private",
		"/api/%252e%252e/private",
		"/api/file%00.png",
	} {
		if status, body := response(t, prefixClient, "GET", baseURL+rawPath); status != 400 {
			t.Fatalf("URL-prefix scope path %q status=%d body=%q, want 400", rawPath, status, body)
		}
	}
	if status, _ := response(t, prefixClient, "GET", baseURL+"/private"); status != 403 {
		t.Fatalf("outside URL-prefix path status=%d, want 403", status)
	}
	if hits.Load() != 0 {
		t.Fatalf("blocked URL-prefix requests reached upstream: hits=%d", hits.Load())
	}
	if status, body := response(t, prefixClient, "GET", baseURL+"/api/items"); status != 200 || body != "/api/items" {
		t.Fatalf("valid URL-prefix path = %d %q, want 200 /api/items", status, body)
	}

	// Host-wide allow combined with a URL-prefix deny also enforces path ambiguity.
	hits.Store(0)
	_, denyPrefixClient := gatewayClient(t, Options{
		Policy: testPolicy(t, "allow example.com:"+port+"\ndeny http://example.com:"+port+"/admin\nallow 203.0.113.0/24:"+port),
		Lookup: lookup,
		Dial:   dial,
	})
	if status, body := response(t, denyPrefixClient, "GET", baseURL+"/public/../admin"); status != 400 {
		t.Fatalf("URL-prefix deny bypass status=%d body=%q, want 400", status, body)
	}
	if hits.Load() != 0 {
		t.Fatalf("ambiguous request against URL-prefix deny reached upstream: hits=%d", hits.Load())
	}
}
