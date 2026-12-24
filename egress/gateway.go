// SPDX-License-Identifier: AGPL-3.0-or-later
// Package egress enforces engagement policy at the connection/request boundary.
package egress

import (
	"bufio"
	"bytes"
	"container/list"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itskaism/kudeta/scope"
)

// Options deliberately has no environment-proxy fallback or transparent tunnel.
// Each request is re-admitted, resolved, and dialed using that exact numeric IP.
type Options struct {
	Policy        func(context.Context) (*scope.Policy, error)
	Lookup        func(context.Context, string) ([]net.IP, error)
	Dial          func(context.Context, string, string) (net.Conn, error)
	Wait          func(context.Context, string) error
	Roots         *x509.CertPool
	Observe          func(Exchange)
	ExpandCredential func(host, name string) (string, error)
	UpstreamProxy    string
	// DNSCacheTTL overrides the short-TTL host resolution cache. When zero, the
	// default resolver caches for 10s while custom Lookup hooks bypass caching.
	// A negative value disables caching explicitly.
	DNSCacheTTL time.Duration
}

// Exchange is one completed exchange the gateway actually forwarded. Bodies are
// captured prefixes: Truncated reports that the wire body was longer than the
// capture bound.
type Exchange struct {
	Method, URL                         string
	Status                              int
	RequestHeaders                      http.Header
	ResponseHeaders                     http.Header
	RequestBody                         []byte
	ResponseBody                        []byte
	RequestTruncated, ResponseTruncated bool
	CapturedAt                          time.Time
}

// captureLimit bounds each stored side; the client still receives every byte.
const (
	captureLimit       = 4 << 20
	maxTransportCache  = 64
	maxCertCache       = 256
	leafCertTTL        = 45 * time.Minute
	maxDNSCache        = 512
	defaultDNSCacheTTL = 10 * time.Second
)

type transportKey struct {
	serverName    string
	pinnedAddr    string
	upstreamProxy string
}

type transportEntry struct {
	key transportKey
	tr  *http.Transport
}

type certEntry struct {
	host      string
	cert      tls.Certificate
	expiresAt time.Time
}

type dnsCacheEntry struct {
	host      string
	ips       []net.IP
	expiresAt time.Time
}

type Gateway struct {
	opts    Options
	ca      *x509.Certificate
	key     *ecdsa.PrivateKey
	leafKey *ecdsa.PrivateKey
	root    []byte
	now     func() time.Time

	dnsTTL time.Duration

	mu     sync.Mutex
	closed bool
	conns  map[net.Conn]struct{}

	trMu      sync.Mutex
	trEntries map[transportKey]*list.Element
	trOrder   *list.List

	certMu      sync.Mutex
	certEntries map[string]*list.Element
	certOrder   *list.List

	dnsMu      sync.Mutex
	dnsEntries map[string]*list.Element
	dnsOrder   *list.List

	loop *gatewayLoopPreemptor
}

func New(opts Options) (*Gateway, error) {
	if opts.Policy == nil {
		return nil, errors.New("egress requires an engagement policy")
	}
	dnsTTL := opts.DNSCacheTTL
	if opts.Lookup == nil {
		if dnsTTL == 0 {
			dnsTTL = defaultDNSCacheTTL
		}
		opts.Lookup = func(ctx context.Context, host string) ([]net.IP, error) {
			return net.DefaultResolver.LookupIP(ctx, "ip", host)
		}
	}
	if dnsTTL < 0 {
		dnsTTL = 0
	}
	if opts.Dial == nil {
		opts.Dial = (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	}
	if opts.Roots == nil {
		// Trust only the system roots; an unknown private CA fails closed, never
		// InsecureSkipVerify. A caller-supplied pool replaces this explicitly.
		if pool, err := x509.SystemCertPool(); err == nil {
			opts.Roots = pool
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "KUDETA engagement egress"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	ca, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &Gateway{
		opts:        opts,
		ca:          ca,
		key:         key,
		leafKey:     leafKey,
		root:        pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		now:         time.Now,
		dnsTTL:      dnsTTL,
		conns:       make(map[net.Conn]struct{}),
		trEntries:   make(map[transportKey]*list.Element),
		trOrder:     list.New(),
		certEntries: make(map[string]*list.Element),
		certOrder:   list.New(),
		dnsEntries:  make(map[string]*list.Element),
		dnsOrder:    list.New(),
		loop:        newGatewayLoopPreemptor(time.Now),
	}, nil
}

// SetLoopPreemptThreshold overrides the stagnant HTTP loop preemption
// threshold for this gateway instance (<= 0 disables preemption).
func (g *Gateway) SetLoopPreemptThreshold(n int) {
	if g != nil && g.loop != nil {
		g.loop.setThreshold(n)
	}
}

// SetLoopPreemptCooldown overrides the preemption cooldown window for this gateway.
func (g *Gateway) SetLoopPreemptCooldown(d time.Duration) {
	if g != nil && g.loop != nil {
		g.loop.setCooldown(d)
	}
}

func (g *Gateway) RootPEM() []byte { return append([]byte(nil), g.root...) }

func (g *Gateway) Close() error {
	g.mu.Lock()
	g.closed = true
	conns := make([]net.Conn, 0, len(g.conns))
	for c := range g.conns {
		conns = append(conns, c)
	}
	g.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}

	g.trMu.Lock()
	transports := make([]*http.Transport, 0, len(g.trEntries))
	for elem := g.trOrder.Front(); elem != nil; elem = elem.Next() {
		transports = append(transports, elem.Value.(*transportEntry).tr)
	}
	g.trEntries = make(map[transportKey]*list.Element)
	g.trOrder.Init()
	g.trMu.Unlock()
	for _, tr := range transports {
		tr.CloseIdleConnections()
	}
	return nil
}

func (g *Gateway) nowTime() time.Time {
	if g.now != nil {
		return g.now()
	}
	return time.Now()
}

func (g *Gateway) isClosed() bool {
	g.mu.Lock()
	closed := g.closed
	g.mu.Unlock()
	return closed
}

// lookupHost resolves host through the short-TTL LRU cache when enabled.
// Callers still re-validate every returned IP against policy on every request.
func (g *Gateway) lookupHost(ctx context.Context, host string) ([]net.IP, error) {
	if g.dnsTTL <= 0 {
		return g.opts.Lookup(ctx, host)
	}
	now := g.nowTime()
	g.dnsMu.Lock()
	if elem, ok := g.dnsEntries[host]; ok {
		entry := elem.Value.(*dnsCacheEntry)
		if now.Before(entry.expiresAt) {
			g.dnsOrder.MoveToFront(elem)
			ips := cloneIPs(entry.ips)
			g.dnsMu.Unlock()
			return ips, nil
		}
		g.dnsOrder.Remove(elem)
		delete(g.dnsEntries, host)
	}
	g.dnsMu.Unlock()

	ips, err := g.opts.Lookup(ctx, host)
	if err != nil || len(ips) == 0 {
		return ips, err
	}
	cached := cloneIPs(ips)
	expiresAt := g.nowTime().Add(g.dnsTTL)

	g.dnsMu.Lock()
	if elem, ok := g.dnsEntries[host]; ok {
		entry := elem.Value.(*dnsCacheEntry)
		entry.ips = cached
		entry.expiresAt = expiresAt
		g.dnsOrder.MoveToFront(elem)
	} else {
		elem := g.dnsOrder.PushFront(&dnsCacheEntry{host: host, ips: cached, expiresAt: expiresAt})
		g.dnsEntries[host] = elem
		for g.dnsOrder.Len() > maxDNSCache {
			oldest := g.dnsOrder.Back()
			if oldest == nil {
				break
			}
			g.dnsOrder.Remove(oldest)
			delete(g.dnsEntries, oldest.Value.(*dnsCacheEntry).host)
		}
	}
	g.dnsMu.Unlock()
	return cloneIPs(cached), nil
}

func cloneIPs(ips []net.IP) []net.IP {
	out := make([]net.IP, len(ips))
	for i, ip := range ips {
		if ip != nil {
			out[i] = append(net.IP(nil), ip...)
		}
	}
	return out
}

// transportFor returns a pooled transport strictly pinned to pinnedAddr so
// keep-alive connections can never re-resolve or switch destinations.
func (g *Gateway) transportFor(serverName, pinnedAddr string) (*http.Transport, error) {
	if g.isClosed() {
		return nil, net.ErrClosed
	}
	key := transportKey{
		serverName:    strings.TrimSuffix(strings.ToLower(serverName), "."),
		pinnedAddr:    pinnedAddr,
		upstreamProxy: g.opts.UpstreamProxy,
	}

	g.trMu.Lock()
	if elem, ok := g.trEntries[key]; ok {
		g.trOrder.MoveToFront(elem)
		tr := elem.Value.(*transportEntry).tr
		g.trMu.Unlock()
		return tr, nil
	}
	g.trMu.Unlock()

	pinned := key.pinnedAddr
	created := &http.Transport{
		Proxy:                 nil,
		DisableKeepAlives:     false,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       30 * time.Second,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			ServerName: key.serverName,
			RootCAs:    g.opts.Roots,
		},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return g.opts.Dial(ctx, network, pinned)
		},
	}

	var evicted []*http.Transport
	g.trMu.Lock()
	if g.isClosed() {
		g.trMu.Unlock()
		created.CloseIdleConnections()
		return nil, net.ErrClosed
	}
	if elem, ok := g.trEntries[key]; ok {
		g.trOrder.MoveToFront(elem)
		existing := elem.Value.(*transportEntry).tr
		g.trMu.Unlock()
		created.CloseIdleConnections()
		return existing, nil
	}
	elem := g.trOrder.PushFront(&transportEntry{key: key, tr: created})
	g.trEntries[key] = elem
	for g.trOrder.Len() > maxTransportCache {
		oldest := g.trOrder.Back()
		if oldest == nil {
			break
		}
		g.trOrder.Remove(oldest)
		entry := oldest.Value.(*transportEntry)
		delete(g.trEntries, entry.key)
		evicted = append(evicted, entry.tr)
	}
	g.trMu.Unlock()

	for _, tr := range evicted {
		tr.CloseIdleConnections()
	}
	return created, nil
}

// h2cOnly recognizes offers that can be downgraded by stripping hop headers.
// The gateway never switches protocols; it forwards one captured HTTP exchange.
func h2cOnly(upgrade string) bool {
	for {
		proto, rest, more := strings.Cut(upgrade, ",")
		if !strings.EqualFold(strings.TrimSpace(proto), "h2c") {
			return false
		}
		if !more {
			return true
		}
		upgrade = rest
	}
}

func denied(w http.ResponseWriter, status int, reason string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, "KUDETA egress: "+reason, status)
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		g.connect(w, r)
		return
	}
	g.forward(w, r, "")
}

type admitError struct {
	status int
	msg    string
}

func (e *admitError) Error() string { return e.msg }

func authority(u *url.URL) (string, int, error) {
	if u == nil || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Opaque != "" {
		return "", 0, errors.New("only absolute HTTP(S) targets are supported")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" || strings.ContainsAny(host, "\x00\r\n/%") {
		return "", 0, errors.New("invalid target host")
	}
	port := 80
	if u.Scheme == "https" {
		port = 443
	}
	if p := u.Port(); p != "" {
		n, e := strconv.Atoi(p)
		if e != nil || n < 1 || n > 65535 {
			return "", 0, errors.New("invalid target port")
		}
		port = n
	}
	return host, port, nil
}

// checkPathAmbiguity rejects dot-segments, backslashes, and encoded delimiters
// or null bytes when the target host has path-level scope rules.
func checkPathAmbiguity(u *url.URL) error {
	for _, segment := range strings.Split(u.Path, "/") {
		if segment == "." || segment == ".." {
			return errors.New("ambiguous path is not admitted")
		}
	}
	escaped := strings.ToLower(u.EscapedPath())
	for _, marker := range []string{"%2f", "%5c", "%25", "%00"} {
		if strings.Contains(escaped, marker) {
			return errors.New("ambiguous encoded path is not admitted")
		}
	}
	if strings.Contains(u.Path, "\\") {
		return errors.New("ambiguous path is not admitted")
	}
	return nil
}

var internalIPPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::ffff:0:0:0/96"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2001::/32"), // Teredo IPv6 transition tunnels
	netip.MustParsePrefix("2002::/16"), // 6to4 IPv6 transition tunnels (e.g. 2002:a9fe:a9fe::)
}

// isInternalIP reports whether ip falls in loopback, private, link-local,
// unspecified, multicast, CGNAT, special-use, or NAT64 ranges that a hostname
// alone must never authorize.
func isInternalIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	for _, prefix := range internalIPPrefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func (g *Gateway) admit(ctx context.Context, u *url.URL) (string, error) {
	host, port, err := authority(u)
	if err != nil {
		return "", &admitError{status: http.StatusBadRequest, msg: err.Error()}
	}
	policy, err := g.opts.Policy(ctx)
	if err != nil {
		return "", errors.New("engagement policy unavailable")
	}
	if policy == nil || policy.Open() {
		return "", errors.New("an explicit authorized scope is required")
	}
	if policy.HasPathRestrictions(host) {
		if err := checkPathAmbiguity(u); err != nil {
			return "", &admitError{status: http.StatusBadRequest, msg: err.Error()}
		}
	}
	if v, why := policy.Check(host, port, u.EscapedPath()); v != scope.Allow {
		return "", fmt.Errorf("scope denied: %s", why)
	}
	ips := []net.IP{net.ParseIP(host)}
	if ips[0] == nil {
		ips, err = g.lookupHost(ctx, host)
		if err != nil || len(ips) == 0 {
			return "", errors.New("target resolution failed; no connection attempted")
		}
	}
	for _, ip := range ips {
		if ip == nil || ip.IsUnspecified() || ip.IsMulticast() {
			return "", errors.New("invalid resolved target")
		}
		if v, _ := policy.CheckIP(ip.String(), port); v != scope.Allow {
			return "", errors.New("a resolved address is outside authorized scope")
		}
		// A hostname alone cannot authorize access to internal/metadata addresses.
		if isInternalIP(ip) {
			if !policy.ExplicitIPAllowed(ip.String(), port) {
				return "", errors.New("internal targets require an explicit IP/CIDR authorization")
			}
		}
	}
	if g.opts.Wait != nil {
		// The tool-launch limiter exempts localhost, but authorized lab HTTP
		// requests must still consume the same wire budget as other targets.
		if err := g.opts.Wait(ctx, "egress:"+ips[0].String()); err != nil {
			return "", fmt.Errorf("request budget: %w", err)
		}
	}
	return net.JoinHostPort(ips[0].String(), strconv.Itoa(port)), nil
}

func (g *Gateway) forward(w http.ResponseWriter, r *http.Request, tunnel string) {
	u := *r.URL
	if tunnel == "" && u.Host == "" && r.Host != "" {
		// A client that sends origin-form through the proxy still names the
		// target in Host; rebuild instead of rejecting a well-formed request.
		u.Scheme, u.Host = "http", r.Host
	}
	if tunnel != "" {
		if r.URL.IsAbs() || !sameAuthority(r.Host, tunnel, 443) {
			denied(w, 403, "CONNECT authority does not match the HTTP target")
			return
		}
		u.Scheme, u.Host = "https", tunnel
	}
	if _, _, err := authority(&u); err != nil {
		denied(w, 400, err.Error())
		return
	}
	if tunnel == "" && !sameAuthority(r.Host, u.Host, defaultPort(u.Scheme)) {
		denied(w, 403, "Host does not match proxy target")
		return
	}
	for _, upgrade := range r.Header.Values("Upgrade") {
		if !h2cOnly(upgrade) {
			denied(w, 403, "unmetered protocol upgrades are not admitted")
			return
		}
	}
	address, err := g.admit(r.Context(), &u)
	if err != nil {
		status := http.StatusForbidden
		var ae *admitError
		if errors.As(err, &ae) && ae.status != 0 {
			status = ae.status
		}
		denied(w, status, err.Error())
		return
	}
	if reason := g.loop.check(r.Method, &u); reason != "" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Kudeta-Loop-Preempted", "1")
		w.Header().Set("Retry-After", "10")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, reason)
		return
	}
	out := r.Clone(r.Context())
	out.URL, out.RequestURI, out.Host = &u, "", u.Host
	out.Close = false
	out.Header = r.Header.Clone()
	stripHopHeaders(out.Header)
	observedHeaders := out.Header.Clone()
	if _, err := ExpandHeaderCredentials(u.Hostname(), out.Header, g.opts.ExpandCredential); err != nil {
		denied(w, http.StatusForbidden, "credential placeholder denied: "+err.Error())
		return
	}
	// The request is read once: upstream and the evidence observer must see the
	// same bytes. 16 MiB still bounds memory for the whole side.
	out.Body = http.MaxBytesReader(w, r.Body, 16<<20)
	requestBody, err := io.ReadAll(out.Body)
	if err != nil {
		denied(w, 413, "request body exceeds the 16 MiB gateway bound")
		return
	}
	if len(requestBody) == 0 {
		out.Body = http.NoBody
		out.ContentLength = 0
		out.TransferEncoding = nil
	} else {
		out.Body = io.NopCloser(bytes.NewReader(requestBody))
		out.ContentLength = int64(len(requestBody))
		out.TransferEncoding = nil
	}
	reqCaptured, reqTruncated := capturePrefix(requestBody)
	started := time.Now()
	tr, err := g.transportFor(u.Hostname(), address)
	if err != nil {
		denied(w, 502, "upstream request failed; command was not retried")
		return
	}
	resp, err := tr.RoundTrip(out)
	if err != nil {
		denied(w, 502, "upstream request failed; command was not retried")
		return
	}
	defer resp.Body.Close()
	stripHopHeaders(resp.Header)
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	respLocation := resp.Header.Get("Location")
	observeExchange := func(respBody []byte, respTruncated bool) {
		if g.opts.Observe == nil {
			return
		}
		observe := g.opts.Observe
		exchange := Exchange{
			Method: out.Method, URL: u.String(), Status: resp.StatusCode,
			RequestHeaders: observedHeaders.Clone(), ResponseHeaders: resp.Header.Clone(),
			RequestBody: reqCaptured, ResponseBody: respBody,
			RequestTruncated: reqTruncated, ResponseTruncated: respTruncated,
			CapturedAt: started,
		}
		func() {
			defer func() { _ = recover() }()
			observe(exchange)
		}()
	}

	bodyless := resp.ContentLength == 0 || out.Method == http.MethodHead ||
		resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotModified
	if bodyless {
		g.loop.observe(out.Method, &u, resp.StatusCode, 0, respLocation, nil)
	}
	if g.opts.Observe != nil && bodyless {
		// Observe before writing headers so empty responses do not reach EOF on
		// the client before the exchange is recorded.
		observeExchange(nil, false)
		w.WriteHeader(resp.StatusCode)
		return
	}

	w.WriteHeader(resp.StatusCode)
	flusher, _ := w.(http.Flusher)
	if flusher != nil && resp.ContentLength == -1 && !bodyless {
		flusher.Flush()
	}

	// Stream response bytes straight to the client while teeing at most
	// captureLimit bytes (or 512 bytes when only loop fingerprinting runs).
	var capBuf *cappedBuffer
	var bodySrc io.Reader = resp.Body
	if g.opts.Observe != nil {
		capBuf = &cappedBuffer{limit: captureLimit}
		bodySrc = io.TeeReader(resp.Body, capBuf)
	} else if !bodyless {
		capBuf = &cappedBuffer{limit: loopBodyFingerprintBytes}
		bodySrc = io.TeeReader(resp.Body, capBuf)
	}
	dst := io.Writer(w)
	if flusher != nil {
		dst = flushingWriter{w: w, flusher: flusher}
	}
	var holdback *holdbackWriter
	if g.opts.Observe != nil && resp.ContentLength > 0 {
		// Hold only the final byte so known Content-Length responses cannot
		// finish on the client before Observe completes.
		holdback = &holdbackWriter{dst: dst, holdAfter: resp.ContentLength - 1}
		dst = holdback
	}
	copied, copyErr := io.Copy(dst, bodySrc)

	if !bodyless {
		var prefix []byte
		if capBuf != nil {
			prefix = capBuf.bytes()
		}
		g.loop.observe(out.Method, &u, resp.StatusCode, copied, respLocation, prefix)
	}
	if g.opts.Observe != nil {
		observeExchange(capBuf.bytes(), capBuf.truncated || copyErr != nil)
	}
	if holdback != nil && copyErr == nil {
		_ = holdback.flushHeld()
	}
}

// holdbackWriter streams bytes 0..holdAfter-1 immediately through dst and
// retains only the trailing byte until flushHeld runs after Observe completes.
type holdbackWriter struct {
	dst       io.Writer
	holdAfter int64
	written   int64
	held      []byte
}

func (h *holdbackWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if h.written < h.holdAfter {
		pass := int64(len(p))
		if rem := h.holdAfter - h.written; pass > rem {
			pass = rem
		}
		n, err := h.dst.Write(p[:pass])
		h.written += int64(n)
		if err != nil {
			return n, err
		}
		if int64(n) < pass {
			return n, io.ErrShortWrite
		}
		if pass < int64(len(p)) {
			h.held = append(h.held, p[pass:]...)
			h.written += int64(len(p)) - pass
		}
		return len(p), nil
	}
	h.held = append(h.held, p...)
	h.written += int64(len(p))
	return len(p), nil
}

func (h *holdbackWriter) flushHeld() error {
	if len(h.held) == 0 {
		return nil
	}
	_, err := h.dst.Write(h.held)
	h.held = nil
	return err
}

// cappedBuffer records up to limit bytes and notes if more bytes were written.
type cappedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	rem := c.limit - c.buf.Len()
	if rem > 0 {
		if len(p) <= rem {
			_, _ = c.buf.Write(p)
		} else {
			_, _ = c.buf.Write(p[:rem])
			c.truncated = true
		}
	} else {
		c.truncated = true
	}
	return len(p), nil
}

func (c *cappedBuffer) bytes() []byte {
	return c.buf.Bytes()
}

// flushingWriter flushes each forwarded chunk immediately so streaming
// responses never stall behind ResponseWriter buffering.
type flushingWriter struct {
	w       http.ResponseWriter
	flusher http.Flusher
}

func (f flushingWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if n > 0 && f.flusher != nil {
		f.flusher.Flush()
	}
	return n, err
}

// capturePrefix keeps at most captureLimit bytes and reports whether the input
// was longer. The returned slice aliases b.
func capturePrefix(b []byte) ([]byte, bool) {
	if len(b) <= captureLimit {
		return b, false
	}
	return b[:captureLimit], true
}

func stripHopHeaders(h http.Header) {
	for _, connection := range h.Values("Connection") {
		for key := range strings.SplitSeq(connection, ",") {
			h.Del(strings.TrimSpace(key))
		}
	}
	for _, key := range []string{"Connection", "Proxy-Connection", "Proxy-Authenticate", "Proxy-Authorization", "Keep-Alive", "TE", "Trailer", "Transfer-Encoding", "Upgrade"} {
		h.Del(key)
	}
}
func defaultPort(scheme string) int {
	if scheme == "https" {
		return 443
	}
	return 80
}
func sameAuthority(a, b string, defaultPort int) bool {
	norm := func(s string) string {
		h, p, e := net.SplitHostPort(s)
		if e != nil {
			h, p = s, strconv.Itoa(defaultPort)
		}
		return net.JoinHostPort(strings.TrimSuffix(strings.ToLower(strings.Trim(h, "[]")), "."), p)
	}
	return norm(a) == norm(b)
}

func (g *Gateway) certificate(host string) (tls.Certificate, error) {
	normHost := strings.TrimSuffix(strings.ToLower(strings.Trim(host, "[]")), ".")
	now := g.nowTime()

	g.certMu.Lock()
	if elem, ok := g.certEntries[normHost]; ok {
		entry := elem.Value.(*certEntry)
		if now.Before(entry.expiresAt) {
			g.certOrder.MoveToFront(elem)
			cert := entry.cert
			g.certMu.Unlock()
			return cert, nil
		}
		g.certOrder.Remove(elem)
		delete(g.certEntries, normHost)
	}
	g.certMu.Unlock()

	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: normHost},
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(normHost); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{normHost}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, g.ca, &g.leafKey.PublicKey, g.key)
	if err != nil {
		return tls.Certificate{}, err
	}
	cert := tls.Certificate{Certificate: [][]byte{der, g.ca.Raw}, PrivateKey: g.leafKey}
	expiresAt := now.Add(leafCertTTL)

	g.certMu.Lock()
	if elem, ok := g.certEntries[normHost]; ok {
		entry := elem.Value.(*certEntry)
		if now.Before(entry.expiresAt) {
			g.certOrder.MoveToFront(elem)
			existing := entry.cert
			g.certMu.Unlock()
			return existing, nil
		}
		entry.cert = cert
		entry.expiresAt = expiresAt
		g.certOrder.MoveToFront(elem)
	} else {
		elem := g.certOrder.PushFront(&certEntry{host: normHost, cert: cert, expiresAt: expiresAt})
		g.certEntries[normHost] = elem
		for g.certOrder.Len() > maxCertCache {
			oldest := g.certOrder.Back()
			if oldest == nil {
				break
			}
			g.certOrder.Remove(oldest)
			delete(g.certEntries, oldest.Value.(*certEntry).host)
		}
	}
	g.certMu.Unlock()
	return cert, nil
}

func (g *Gateway) connect(w http.ResponseWriter, r *http.Request) {
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil || host == "" {
		denied(w, 400, "CONNECT requires host:port")
		return
	}
	if _, _, err := authority(&url.URL{Scheme: "https", Host: r.Host}); err != nil {
		denied(w, 400, err.Error())
		return
	}
	cert, err := g.certificate(host)
	if err != nil {
		denied(w, 500, "cannot prepare the inspected TLS connection")
		return
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		denied(w, 500, "CONNECT unavailable")
		return
	}
	conn, rw, err := hijacker.Hijack()
	if err != nil {
		return
	}
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		_ = conn.Close()
		return
	}
	g.conns[conn] = struct{}{}
	g.mu.Unlock()
	defer func() { _ = conn.Close(); g.mu.Lock(); delete(g.conns, conn); g.mu.Unlock() }()
	_, _ = rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
	if rw.Flush() != nil {
		return
	}
	wrapped := &bufferedConn{Conn: conn, reader: rw.Reader}
	tlsConn := tls.Server(wrapped, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}})
	_ = tlsConn.SetDeadline(time.Now().Add(15 * time.Second))
	if tlsConn.HandshakeContext(r.Context()) != nil {
		return
	}
	_ = tlsConn.SetDeadline(time.Time{})
	listener := &singleListener{conn: tlsConn, done: make(chan struct{})}
	inner := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, in *http.Request) { g.forward(w, in, r.Host) }), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 64 << 10}
	_ = inner.Serve(listener)
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(b []byte) (int, error) { return c.reader.Read(b) }

type singleListener struct {
	conn  net.Conn
	mu    sync.Mutex
	given bool
	done  chan struct{}
	once  sync.Once
}

func (l *singleListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	if !l.given {
		l.given = true
		l.mu.Unlock()
		return &notifyConn{Conn: l.conn, close: func() { l.once.Do(func() { close(l.done) }) }}, nil
	}
	l.mu.Unlock()
	<-l.done
	return nil, net.ErrClosed
}
func (l *singleListener) Close() error   { l.once.Do(func() { close(l.done) }); return l.conn.Close() }
func (l *singleListener) Addr() net.Addr { return l.conn.LocalAddr() }

type notifyConn struct {
	net.Conn
	close func()
}

func (c *notifyConn) Close() error { err := c.Conn.Close(); c.close(); return err }
