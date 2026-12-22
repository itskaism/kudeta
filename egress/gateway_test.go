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
	"sync"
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

func TestGatewayKeepAliveConnectionReuse(t *testing.T) {
	t.Run("HTTP keep-alive reuses pooled upstream socket", func(t *testing.T) {
		var hits atomic.Int32
		var dials atomic.Int32
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			fmt.Fprint(w, "ok")
		}))
		defer target.Close()

		_, client := gatewayClient(t, Options{
			Policy: testPolicy(t, "allow "+target.URL),
			Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				dials.Add(1)
				return (&net.Dialer{}).DialContext(ctx, network, address)
			},
		})
		for i := range 5 {
			req, err := http.NewRequest(http.MethodGet, target.URL+"/ping", nil)
			if err != nil {
				t.Fatal(err)
			}
			if i == 2 {
				// Even a client sending Connection: close should not defeat upstream pooling.
				req.Close = true
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 || string(body) != "ok" {
				t.Fatalf("req %d = %d %q", i, resp.StatusCode, body)
			}
		}
		if hits.Load() != 5 {
			t.Fatalf("hits=%d, want 5", hits.Load())
		}
		if dials.Load() != 1 {
			t.Fatalf("dials=%d, want 1 (upstream keep-alive not reused)", dials.Load())
		}
	})

	t.Run("HTTPS CONNECT reuses pooled upstream TLS connection", func(t *testing.T) {
		var hits atomic.Int32
		var dials atomic.Int32
		target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			fmt.Fprint(w, "tls-ok")
		}))
		defer target.Close()
		roots := x509.NewCertPool()
		roots.AddCert(target.Certificate())

		_, client := gatewayClient(t, Options{
			Policy: testPolicy(t, "allow "+target.URL),
			Roots:  roots,
			Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				dials.Add(1)
				return (&net.Dialer{}).DialContext(ctx, network, address)
			},
		})
		for i := range 5 {
			if status, body := response(t, client, http.MethodGet, target.URL+"/tls"); status != 200 || body != "tls-ok" {
				t.Fatalf("tls req %d = %d %q", i, status, body)
			}
		}
		if hits.Load() != 5 {
			t.Fatalf("hits=%d, want 5", hits.Load())
		}
		if dials.Load() != 1 {
			t.Fatalf("tls dials=%d, want 1 (upstream TLS keep-alive not reused)", dials.Load())
		}
	})
}

func TestGatewayLeafCertCache(t *testing.T) {
	now := time.Now()
	g, err := New(Options{Policy: testPolicy(t, "allow example.com")})
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	g.now = func() time.Time { return now }

	c1, err := g.certificate("App.Example.COM.")
	if err != nil {
		t.Fatal(err)
	}
	c2, err := g.certificate("app.example.com")
	if err != nil {
		t.Fatal(err)
	}
	p1, err := x509.ParseCertificate(c1.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	p2, err := x509.ParseCertificate(c2.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if p1.SerialNumber.Cmp(p2.SerialNumber) != 0 {
		t.Fatal("cached leaf cert was regenerated inside 45m TTL")
	}
	if len(p1.DNSNames) != 1 || p1.DNSNames[0] != "app.example.com" {
		t.Fatalf("DNSNames = %v, want [app.example.com]", p1.DNSNames)
	}
	roots := x509.NewCertPool()
	roots.AddCert(g.ca)
	if _, err := p1.Verify(x509.VerifyOptions{DNSName: "app.example.com", Roots: roots, CurrentTime: now}); err != nil {
		t.Fatalf("leaf cert failed CA verification: %v", err)
	}

	// IP literal preserves IP SAN and shares gateway leaf keypair.
	ipCert, err := g.certificate("192.0.2.10")
	if err != nil {
		t.Fatal(err)
	}
	pIP, err := x509.ParseCertificate(ipCert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(pIP.IPAddresses) != 1 || pIP.IPAddresses[0].String() != "192.0.2.10" {
		t.Fatalf("IPAddresses = %v, want [192.0.2.10]", pIP.IPAddresses)
	}
	if c1.PrivateKey != ipCert.PrivateKey {
		t.Fatal("leaf certs did not reuse gateway leaf keypair")
	}

	// Advancing past 45m TTL mints a fresh leaf cert.
	now = now.Add(leafCertTTL + time.Second)
	c3, err := g.certificate("app.example.com")
	if err != nil {
		t.Fatal(err)
	}
	p3, err := x509.ParseCertificate(c3.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if p1.SerialNumber.Cmp(p3.SerialNumber) == 0 {
		t.Fatal("expired leaf cert was reused past 45m TTL")
	}

	// LRU cache stays bounded at maxCertCache.
	for i := range maxCertCache + 10 {
		if _, err := g.certificate(fmt.Sprintf("host-%d.example.com", i)); err != nil {
			t.Fatal(err)
		}
	}
	g.certMu.Lock()
	size := len(g.certEntries)
	g.certMu.Unlock()
	if size > maxCertCache {
		t.Fatalf("cert cache size=%d, want <= %d", size, maxCertCache)
	}
}

func TestGatewayDNSCacheRevalidatesPolicyAndBlocksRebinding(t *testing.T) {
	var hits atomic.Int32
	var dials atomic.Int32
	var lookups atomic.Int32
	var dialedMu sync.Mutex
	var dialedAddrs []string

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, "ok")
	}))
	defer target.Close()
	tu, _ := url.Parse(target.URL)
	_, port, _ := net.SplitHostPort(tu.Host)

	var clockMu sync.Mutex
	now := time.Unix(1_700_000_000, 0)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	var policyMu sync.RWMutex
	curPolicy, err := scope.Compile("allow rebind.test:" + port + "\nallow 203.0.113.0/24:" + port)
	if err != nil {
		t.Fatal(err)
	}
	setPolicy := func(text string) {
		p, err := scope.Compile(text)
		if err != nil {
			t.Fatal(err)
		}
		policyMu.Lock()
		curPolicy = p
		policyMu.Unlock()
	}

	var dnsMu sync.Mutex
	resolvedIPs := []net.IP{net.ParseIP("203.0.113.10")}
	setIPs := func(ips ...string) {
		dnsMu.Lock()
		resolvedIPs = resolvedIPs[:0]
		for _, ip := range ips {
			resolvedIPs = append(resolvedIPs, net.ParseIP(ip))
		}
		dnsMu.Unlock()
	}

	gw, client := gatewayClient(t, Options{
		DNSCacheTTL: 10 * time.Second,
		Policy: func(context.Context) (*scope.Policy, error) {
			policyMu.RLock()
			defer policyMu.RUnlock()
			return curPolicy, nil
		},
		Lookup: func(context.Context, string) ([]net.IP, error) {
			lookups.Add(1)
			dnsMu.Lock()
			defer dnsMu.Unlock()
			return cloneIPs(resolvedIPs), nil
		},
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			dials.Add(1)
			dialedMu.Lock()
			dialedAddrs = append(dialedAddrs, address)
			dialedMu.Unlock()
			return (&net.Dialer{}).DialContext(ctx, network, tu.Host)
		},
	})
	gw.now = getNow

	reqURL := "http://rebind.test:" + port + "/x"
	// Request 1 populates DNS cache and transport pool.
	if status, body := response(t, client, http.MethodGet, reqURL); status != 200 || body != "ok" {
		t.Fatalf("req 1 = %d %q", status, body)
	}
	// Request 2 within 10s hits both DNS cache and keep-alive transport.
	advance(5 * time.Second)
	if status, body := response(t, client, http.MethodGet, reqURL); status != 200 || body != "ok" {
		t.Fatalf("req 2 = %d %q", status, body)
	}
	if lookups.Load() != 1 || dials.Load() != 1 {
		t.Fatalf("within TTL: lookups=%d dials=%d, want 1 and 1", lookups.Load(), dials.Load())
	}

	// Policy narrows while DNS is still cached: must block before reusing pooled transport.
	setPolicy("allow rebind.test:" + port + "\nallow 203.0.113.0/24:" + port + "\ndeny 203.0.113.10:" + port)
	if status, _ := response(t, client, http.MethodGet, reqURL); status != 403 {
		t.Fatalf("policy denial with cached DNS/transport admitted: %d", status)
	}
	if hits.Load() != 2 {
		t.Fatalf("denied request reached upstream: hits=%d", hits.Load())
	}

	// Restore policy, expire DNS TTL, and rebind hostname to internal 127.0.0.1.
	setPolicy("allow rebind.test:" + port + "\nallow 203.0.113.0/24:" + port)
	setIPs("127.0.0.1")
	advance(11 * time.Second)
	if status, _ := response(t, client, http.MethodGet, reqURL); status != 403 {
		t.Fatalf("DNS rebinding to loopback admitted: %d", status)
	}
	if lookups.Load() != 2 || hits.Load() != 2 {
		t.Fatalf("after rebind block: lookups=%d hits=%d", lookups.Load(), hits.Load())
	}

	// Rebind to another authorized IP: must dial the new pinned IP, never reuse old socket.
	setIPs("203.0.113.20")
	advance(11 * time.Second)
	if status, body := response(t, client, http.MethodGet, reqURL); status != 200 || body != "ok" {
		t.Fatalf("new authorized IP = %d %q", status, body)
	}
	if dials.Load() != 2 {
		t.Fatalf("dials=%d, want 2 (new pinned IP must not reuse old IP socket)", dials.Load())
	}
	dialedMu.Lock()
	gotAddrs := append([]string(nil), dialedAddrs...)
	dialedMu.Unlock()
	want0 := net.JoinHostPort("203.0.113.10", port)
	want1 := net.JoinHostPort("203.0.113.20", port)
	if len(gotAddrs) != 2 || gotAddrs[0] != want0 || gotAddrs[1] != want1 {
		t.Fatalf("dialed=%v, want [%s %s]", gotAddrs, want0, want1)
	}

	// DNS LRU stays bounded at maxDNSCache.
	for i := range maxDNSCache + 10 {
		if _, err := gw.lookupHost(context.Background(), fmt.Sprintf("h%d.example.test", i)); err != nil {
			t.Fatal(err)
		}
	}
	gw.dnsMu.Lock()
	dnsSize := len(gw.dnsEntries)
	gw.dnsMu.Unlock()
	if dnsSize > maxDNSCache {
		t.Fatalf("dns cache size=%d, want <= %d", dnsSize, maxDNSCache)
	}
}

func TestGatewayCloseCleansUpPooledTransports(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "ok")
	}))
	defer target.Close()

	gw, client := gatewayClient(t, Options{Policy: testPolicy(t, "allow "+target.URL)})
	if status, _ := response(t, client, http.MethodGet, target.URL+"/a"); status != 200 {
		t.Fatalf("status=%d", status)
	}

	// Bound transport LRU at maxTransportCache.
	for i := range maxTransportCache + 10 {
		if _, err := gw.transportFor("example.com", fmt.Sprintf("203.0.113.%d:80", i+1)); err != nil {
			t.Fatal(err)
		}
	}
	gw.trMu.Lock()
	trSize := len(gw.trEntries)
	gw.trMu.Unlock()
	if trSize > maxTransportCache {
		t.Fatalf("transport cache size=%d, want <= %d", trSize, maxTransportCache)
	}

	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	gw.trMu.Lock()
	afterClose := len(gw.trEntries)
	gw.trMu.Unlock()
	if afterClose != 0 {
		t.Fatalf("pooled transports remaining after Close: %d", afterClose)
	}
	if _, err := gw.transportFor("example.com", "203.0.113.1:80"); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("transportFor after Close err=%v, want net.ErrClosed", err)
	}
}

func TestGatewayStreamsBeforeUpstreamClosesAndObservesCompleteBody(t *testing.T) {
	t.Run("HTTP streaming delivers first chunk before upstream EOF", func(t *testing.T) {
		releaseSecond := make(chan struct{})
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			flusher := w.(http.Flusher)
			_, _ = w.Write([]byte("chunk-1\n"))
			flusher.Flush()
			select {
			case <-releaseSecond:
			case <-time.After(3 * time.Second):
				t.Error("client never received chunk-1 before upstream EOF")
				return
			}
			_, _ = w.Write([]byte("chunk-2\n"))
			flusher.Flush()
		}))
		defer target.Close()

		observed := make(chan Exchange, 1)
		_, client := gatewayClient(t, Options{
			Policy:  testPolicy(t, "allow "+target.URL),
			Observe: func(e Exchange) { observed <- e },
		})

		resp, err := client.Get(target.URL + "/stream")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()

		reader := bufio.NewReader(resp.Body)
		firstLine, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read first chunk: %v", err)
		}
		if firstLine != "chunk-1\n" {
			t.Fatalf("first chunk=%q, want %q", firstLine, "chunk-1\n")
		}
		// Observer must not fire before the streamed body finishes.
		select {
		case e := <-observed:
			t.Fatalf("observer fired prematurely before stream EOF: %+v", e)
		default:
		}

		close(releaseSecond)
		rest, err := io.ReadAll(reader)
		if err != nil {
			t.Fatalf("read remaining stream: %v", err)
		}
		if string(rest) != "chunk-2\n" {
			t.Fatalf("second chunk=%q, want %q", string(rest), "chunk-2\n")
		}

		select {
		case e := <-observed:
			if e.Status != http.StatusOK || string(e.ResponseBody) != "chunk-1\nchunk-2\n" || e.ResponseTruncated {
				t.Fatalf("observed=%+v", e)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("observer not called after stream finished")
		}
	})

	t.Run("exact captureLimit is not truncated and above captureLimit streams all bytes", func(t *testing.T) {
		exact := bytes.Repeat([]byte("E"), captureLimit)
		over := bytes.Repeat([]byte("O"), captureLimit+4096)
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/exact" {
				_, _ = w.Write(exact)
				return
			}
			_, _ = w.Write(over)
		}))
		defer target.Close()

		observed := make(chan Exchange, 2)
		_, client := gatewayClient(t, Options{
			Policy:  testPolicy(t, "allow "+target.URL),
			Observe: func(e Exchange) { observed <- e },
		})

		respExact, err := client.Get(target.URL + "/exact")
		if err != nil {
			t.Fatal(err)
		}
		gotExact, err := io.ReadAll(respExact.Body)
		respExact.Body.Close()
		if err != nil || !bytes.Equal(gotExact, exact) {
			t.Fatalf("exact body len=%d err=%v", len(gotExact), err)
		}
		select {
		case e := <-observed:
			if e.ResponseTruncated || len(e.ResponseBody) != captureLimit {
				t.Fatalf("exact boundary truncated=%v len=%d", e.ResponseTruncated, len(e.ResponseBody))
			}
		case <-time.After(2 * time.Second):
			t.Fatal("observer not called for exact body")
		}

		respOver, err := client.Get(target.URL + "/over")
		if err != nil {
			t.Fatal(err)
		}
		gotOver, err := io.ReadAll(respOver.Body)
		respOver.Body.Close()
		if err != nil || !bytes.Equal(gotOver, over) {
			t.Fatalf("over body len=%d err=%v", len(gotOver), err)
		}
		select {
		case e := <-observed:
			if !e.ResponseTruncated || len(e.ResponseBody) != captureLimit {
				t.Fatalf("over boundary truncated=%v len=%d", e.ResponseTruncated, len(e.ResponseBody))
			}
		case <-time.After(2 * time.Second):
			t.Fatal("observer not called for oversized body")
		}
	})
}

func TestGatewayObserveCompletesBeforeClientEOF(t *testing.T) {
	t.Run("known Content-Length streams chunk 1 early and finishes Observe before EOF", func(t *testing.T) {
		const chunk1 = "chunk-1\n"
		const chunk2 = "chunk-2\n"
		releaseChunk2 := make(chan struct{})
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(chunk1)+len(chunk2)))
			w.WriteHeader(http.StatusOK)
			flusher := w.(http.Flusher)
			_, _ = w.Write([]byte(chunk1))
			flusher.Flush()
			select {
			case <-releaseChunk2:
			case <-time.After(3 * time.Second):
				t.Error("client never received chunk 1 before upstream wrote chunk 2")
				return
			}
			_, _ = w.Write([]byte(chunk2))
			flusher.Flush()
		}))
		defer target.Close()

		observeStarted := make(chan struct{}, 1)
		releaseObserve := make(chan struct{})
		var observeDone atomic.Bool
		var observedBody atomic.Value
		_, client := gatewayClient(t, Options{
			Policy: testPolicy(t, "allow "+target.URL),
			Observe: func(e Exchange) {
				observeStarted <- struct{}{}
				<-releaseObserve
				observedBody.Store(string(e.ResponseBody))
				observeDone.Store(true)
			},
		})

		resp, err := client.Get(target.URL + "/cl-stream")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()

		// Chunk 1 must reach the client before upstream sends chunk 2.
		reader := bufio.NewReader(resp.Body)
		firstLine, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read chunk 1: %v", err)
		}
		if firstLine != chunk1 {
			t.Fatalf("chunk 1 = %q, want %q", firstLine, chunk1)
		}

		type readResult struct {
			rest              string
			err               error
			observedBeforeEOF bool
		}
		readDone := make(chan readResult, 1)
		go func() {
			b, rerr := io.ReadAll(reader)
			readDone <- readResult{rest: string(b), err: rerr, observedBeforeEOF: observeDone.Load()}
		}()

		close(releaseChunk2)

		select {
		case <-observeStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("Observe did not start after upstream finished body")
		}

		// Client must stay blocked on the final held byte while Observe runs.
		select {
		case res := <-readDone:
			t.Fatalf("client saw EOF before Observe finished: %+v", res)
		case <-time.After(40 * time.Millisecond):
		}

		close(releaseObserve)

		select {
		case res := <-readDone:
			if res.err != nil {
				t.Fatalf("read remaining body: %v", res.err)
			}
			if res.rest != chunk2 {
				t.Fatalf("chunk 2 = %q, want %q", res.rest, chunk2)
			}
			if !res.observedBeforeEOF {
				t.Fatal("Observe had not completed when client io.ReadAll returned")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("client did not finish after Observe completed")
		}
		if got, _ := observedBody.Load().(string); got != chunk1+chunk2 {
			t.Fatalf("observed body = %q, want %q", got, chunk1+chunk2)
		}
	})

	cases := []struct {
		name   string
		method string
		path   string
		want   string
		status int
	}{
		{name: "known Content-Length multi-byte", method: http.MethodGet, path: "/fixed", want: "hello, world!", status: http.StatusOK},
		{name: "known Content-Length single-byte", method: http.MethodGet, path: "/one", want: "X", status: http.StatusOK},
		{name: "Content-Length zero", method: http.MethodGet, path: "/empty", want: "", status: http.StatusOK},
		{name: "204 No Content", method: http.MethodGet, path: "/nocontent", want: "", status: http.StatusNoContent},
		{name: "HEAD with non-zero Content-Length", method: http.MethodHead, path: "/fixed", want: "", status: http.StatusOK},
		{name: "chunked unknown Content-Length", method: http.MethodGet, path: "/chunked", want: "chunked-body", status: http.StatusOK},
	}

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fixed":
			body := []byte("hello, world!")
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(body)
			}
		case "/one":
			w.Header().Set("Content-Length", "1")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("X"))
		case "/empty":
			w.Header().Set("Content-Length", "0")
			w.WriteHeader(http.StatusOK)
		case "/nocontent":
			w.WriteHeader(http.StatusNoContent)
		case "/chunked":
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			_, _ = w.Write([]byte("chunked-body"))
		}
	}))
	defer target.Close()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			observeStarted := make(chan struct{}, 1)
			releaseObserve := make(chan struct{})
			var observeDone atomic.Bool
			var gotExchange atomic.Value

			_, client := gatewayClient(t, Options{
				Policy: testPolicy(t, "allow "+target.URL),
				Observe: func(e Exchange) {
					observeStarted <- struct{}{}
					<-releaseObserve
					gotExchange.Store(e)
					observeDone.Store(true)
				},
			})

			type clientResult struct {
				status            int
				body              string
				err               error
				observedBeforeEOF bool
			}
			done := make(chan clientResult, 1)
			go func() {
				req, err := http.NewRequest(tc.method, target.URL+tc.path, nil)
				if err != nil {
					done <- clientResult{err: err}
					return
				}
				resp, err := client.Do(req)
				if err != nil {
					done <- clientResult{err: err}
					return
				}
				b, rerr := io.ReadAll(resp.Body)
				resp.Body.Close()
				done <- clientResult{
					status:            resp.StatusCode,
					body:              string(b),
					err:               rerr,
					observedBeforeEOF: observeDone.Load(),
				}
			}()

			select {
			case <-observeStarted:
			case <-time.After(2 * time.Second):
				t.Fatal("Observe did not start")
			}

			select {
			case res := <-done:
				t.Fatalf("client returned EOF before Observe completed: %+v", res)
			case <-time.After(40 * time.Millisecond):
			}

			close(releaseObserve)

			select {
			case res := <-done:
				if res.err != nil {
					t.Fatalf("client error: %v", res.err)
				}
				if res.status != tc.status || res.body != tc.want {
					t.Fatalf("client got (%d, %q), want (%d, %q)", res.status, res.body, tc.status, tc.want)
				}
				if !res.observedBeforeEOF {
					t.Fatal("Observe had not completed before client io.ReadAll returned")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("client did not finish after Observe released")
			}

			ex, ok := gotExchange.Load().(Exchange)
			if !ok || ex.Status != tc.status || string(ex.ResponseBody) != tc.want {
				t.Fatalf("observed exchange = %+v, want status=%d body=%q", ex, tc.status, tc.want)
			}
		})
	}
}

func TestIsInternalIPHardenedRanges(t *testing.T) {
	blocked := []string{
		"127.0.0.1",
		"::1",
		"10.0.0.1",
		"172.16.0.1",
		"192.168.1.1",
		"fc00::1",
		"169.254.169.254",
		"fe80::1",
		"0.0.0.0",
		"0.1.2.3",
		"::",
		"224.0.0.1",
		"ff02::1",
		"100.64.0.1",
		"100.100.100.200",
		"100.127.255.254",
		"192.0.0.1",
		"198.18.0.1",
		"198.19.255.254",
		"240.0.0.1",
		"255.255.255.254",
		"64:ff9b::169.254.169.254",
		"64:ff9b::127.0.0.1",
		"64:ff9b:1::1",
		"::ffff:100.100.100.200",
		"::ffff:0.1.2.3",
		"::ffff:198.18.0.1",
	}
	for _, raw := range blocked {
		ip := net.ParseIP(raw)
		if ip == nil {
			t.Fatalf("failed to parse test IP %q", raw)
		}
		if !isInternalIP(ip) {
			t.Errorf("isInternalIP(%q) = false, want true", raw)
		}
	}
	if !isInternalIP(nil) {
		t.Errorf("isInternalIP(nil) = false, want true")
	}

	public := []string{
		"1.1.1.1",
		"8.8.8.8",
		"100.128.0.1",
		"192.0.2.10",
		"198.20.0.1",
		"198.51.100.1",
		"203.0.113.9",
		"2606:4700:4700::1111",
	}
	for _, raw := range public {
		ip := net.ParseIP(raw)
		if ip == nil {
			t.Fatalf("failed to parse public test IP %q", raw)
		}
		if isInternalIP(ip) {
			t.Errorf("isInternalIP(%q) = true, want false", raw)
		}
	}
}

func TestGatewayBlocksCGNATSpecialAndNAT64UnlessExplicitlyAuthorized(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "OK")
	}))
	defer target.Close()
	tu, _ := url.Parse(target.URL)
	_, port, _ := net.SplitHostPort(tu.Host)

	blockedIPs := []string{
		"100.100.100.200",
		"100.64.0.1",
		"0.1.2.3",
		"192.0.0.1",
		"198.18.0.1",
		"240.0.0.1",
		"64:ff9b::169.254.169.254",
		"64:ff9b:1::1",
	}

	for _, resolved := range blockedIPs {
		t.Run("hostname_blocked_"+resolved, func(t *testing.T) {
			var dials atomic.Int32
			_, client := gatewayClient(t, Options{
				Policy: testPolicy(t, "allow meta.test:"+port),
				Lookup: func(context.Context, string) ([]net.IP, error) {
					return []net.IP{net.ParseIP(resolved)}, nil
				},
				Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
					dials.Add(1)
					return nil, errors.New("should not dial")
				},
			})
			status, _ := response(t, client, http.MethodGet, "http://meta.test:"+port+"/latest/meta-data/")
			if status != http.StatusForbidden {
				t.Fatalf("resolved %s status=%d, want 403", resolved, status)
			}
			if dials.Load() != 0 {
				t.Fatalf("resolved %s dialed %d times, want 0", resolved, dials.Load())
			}
		})
	}

	t.Run("explicit_ip_allowed_permits_exact_cgnat_ip", func(t *testing.T) {
		var dialed atomic.Value
		_, client := gatewayClient(t, Options{
			Policy: testPolicy(t, "allow meta.test:"+port+"\nallow 100.100.100.200:"+port),
			Lookup: func(context.Context, string) ([]net.IP, error) {
				return []net.IP{net.ParseIP("100.100.100.200")}, nil
			},
			Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				dialed.Store(address)
				return (&net.Dialer{}).DialContext(ctx, network, tu.Host)
			},
		})
		status, body := response(t, client, http.MethodGet, "http://meta.test:"+port+"/ok")
		if status != http.StatusOK || body != "OK" {
			t.Fatalf("explicit IP status=%d body=%q, want 200 OK", status, body)
		}
		if got, _ := dialed.Load().(string); got != net.JoinHostPort("100.100.100.200", port) {
			t.Fatalf("dialed=%q, want pinned 100.100.100.200:%s", got, port)
		}
	})
}
