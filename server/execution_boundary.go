// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/egress"
	"github.com/itskaism/kudeta/guard"
	"github.com/itskaism/kudeta/intercept"
	"github.com/itskaism/kudeta/scope"
	"github.com/itskaism/kudeta/traffic"
)

const (
	boundaryPeerLookupTimeout = 500 * time.Millisecond
	controlPlanePeersCacheTTL = 60 * time.Second
)

var (
	boundaryPeerHostnames = []string{"edge", "socks", "postgres", "impersonate", "oob"}
	boundaryPeerLookup    = func(ctx context.Context, host string) ([]net.IP, error) {
		return net.DefaultResolver.LookupIP(ctx, "ip", host)
	}
	publicFetchLookup = func(ctx context.Context, host string) ([]net.IP, error) {
		return net.DefaultResolver.LookupIP(ctx, "ip", host)
	}
	blockedPublicPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("169.254.0.0/16"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.168.0.0/16"),
		netip.MustParsePrefix("224.0.0.0/4"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("::/96"),
		netip.MustParsePrefix("::ffff:0:0:0/96"),
		netip.MustParsePrefix("64:ff9b::/96"),
		netip.MustParsePrefix("64:ff9b:1::/48"),
		netip.MustParsePrefix("100::/64"),
		netip.MustParsePrefix("2001::/32"),
		netip.MustParsePrefix("2002::/16"),
		netip.MustParsePrefix("fc00::/7"),
		netip.MustParsePrefix("fe80::/10"),
		netip.MustParsePrefix("ff00::/8"),
	}
)

var controlPlanePeersCache = struct {
	mu        sync.Mutex
	peers     map[netip.Addr]struct{}
	fnPtr     uintptr
	oobHost   string
	expiresAt time.Time
}{}

func invalidateControlPlanePeersCache() {
	controlPlanePeersCache.mu.Lock()
	controlPlanePeersCache.peers = nil
	controlPlanePeersCache.fnPtr = 0
	controlPlanePeersCache.oobHost = ""
	controlPlanePeersCache.expiresAt = time.Time{}
	controlPlanePeersCache.mu.Unlock()
}

func normalizePeerHostname(raw string) string {
	h := strings.TrimSpace(raw)
	if h == "" {
		return ""
	}
	if strings.Contains(h, "://") {
		if u, err := url.Parse(h); err == nil && u.Hostname() != "" {
			h = u.Hostname()
		}
	} else if host, _, err := net.SplitHostPort(h); err == nil && host != "" {
		h = host
	}
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
}

func controlPlanePeerHostnames() []string {
	hosts := make([]string, 0, len(boundaryPeerHostnames)+1)
	seen := make(map[string]struct{}, len(boundaryPeerHostnames)+1)
	add := func(raw string) {
		h := normalizePeerHostname(raw)
		if h == "" {
			return
		}
		if _, dup := seen[h]; dup {
			return
		}
		seen[h] = struct{}{}
		hosts = append(hosts, h)
	}
	for _, h := range boundaryPeerHostnames {
		add(h)
	}
	if envHost := os.Getenv("OOB_HOST"); envHost != "" {
		add(envHost)
	}
	return hosts
}

func cloneAddrSet(src map[netip.Addr]struct{}) map[netip.Addr]struct{} {
	out := make(map[netip.Addr]struct{}, len(src))
	for addr := range src {
		out[addr] = struct{}{}
	}
	return out
}

// resolveControlPlanePeers resolves Docker compose control-plane service names
// with a 60s process-wide cache, retaining only private/link-local peer
// addresses so an authorized private lab CIDR cannot reach container peers.
func resolveControlPlanePeers(ctx context.Context) map[netip.Addr]struct{} {
	lookupFn := boundaryPeerLookup
	fnPtr := reflect.ValueOf(lookupFn).Pointer()
	oobHost := normalizePeerHostname(os.Getenv("OOB_HOST"))
	now := time.Now()

	controlPlanePeersCache.mu.Lock()
	if controlPlanePeersCache.peers != nil &&
		controlPlanePeersCache.fnPtr == fnPtr &&
		controlPlanePeersCache.oobHost == oobHost &&
		now.Before(controlPlanePeersCache.expiresAt) {
		cached := cloneAddrSet(controlPlanePeersCache.peers)
		controlPlanePeersCache.mu.Unlock()
		return cached
	}
	controlPlanePeersCache.mu.Unlock()

	lookupCtx, cancel := context.WithTimeout(ctx, boundaryPeerLookupTimeout)
	defer cancel()

	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		peers = make(map[netip.Addr]struct{})
	)
	for _, host := range controlPlanePeerHostnames() {
		if addr, err := netip.ParseAddr(host); err == nil {
			addr = addr.Unmap()
			if addr.IsPrivate() || addr.IsLinkLocalUnicast() {
				mu.Lock()
				peers[addr] = struct{}{}
				mu.Unlock()
			}
			continue
		}
		wg.Add(1)
		go func(h string) {
			defer wg.Done()
			ips, err := lookupFn(lookupCtx, h)
			if err != nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for _, ip := range ips {
				addr, ok := netip.AddrFromSlice(ip)
				if !ok {
					continue
				}
				addr = addr.Unmap()
				if addr.IsPrivate() || addr.IsLinkLocalUnicast() {
					peers[addr] = struct{}{}
				}
			}
		}(host)
	}
	wg.Wait()

	controlPlanePeersCache.mu.Lock()
	controlPlanePeersCache.peers = cloneAddrSet(peers)
	controlPlanePeersCache.fnPtr = fnPtr
	controlPlanePeersCache.oobHost = oobHost
	controlPlanePeersCache.expiresAt = time.Now().Add(controlPlanePeersCacheTTL)
	controlPlanePeersCache.mu.Unlock()
	return peers
}

func isStaticControlPlanePort(port string) bool {
	switch port {
	case "8787", "8788", "1080", "5432", "8081":
		return true
	default:
		return false
	}
}

func isContainerPeerPort(port string) bool {
	switch port {
	case "80", "443", "1080", "5432", "8081", "8443", "8787", "8788":
		return true
	default:
		return false
	}
}

func isContainerPeerHostname(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	for _, peer := range controlPlanePeerHostnames() {
		if h == peer {
			return true
		}
	}
	return false
}

func isControlPlaneDestination(address string, peerIPs map[netip.Addr]struct{}) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	if isContainerPeerHostname(host) && isContainerPeerPort(port) {
		return true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	if (addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast()) && isStaticControlPlanePort(port) {
		return true
	}
	if _, isPeer := peerIPs[addr]; isPeer && isContainerPeerPort(port) {
		return true
	}
	return false
}

func (s *Server) shouldObserveExecutionTraffic(info agent.RunInfo) bool {
	return s != nil && s.m != nil && s.m.traffic != nil && (s.m.TrafficEnabled() || info.RetestID > 0)
}

func (s *Server) openExecutionBoundary(ctx context.Context, info agent.RunInfo, workdir string) (*agent.ExecutionSession, error) {
	if info.TaskID <= 0 || s.m == nil || s.m.pg == nil {
		return nil, errors.New("external execution requires an authorized task; unscoped chat is offline")
	}
	var err error
	workdir, err = filepath.EvalSymlinks(workdir)
	if err != nil {
		return nil, errors.New("execution workspace is unavailable")
	}
	if info.RetestID > 0 {
		// Retest conversations run in their own session directory with private
		// cookies, outside the task tree. The durable retest binding is the
		// authority, not the model or the path alone.
		convID := intercept.ConvIDFromContext(ctx)
		retest, err := s.m.pg.FindingRetestForConversation(ctx, convID)
		if err != nil {
			return nil, errors.New("retest binding is unavailable")
		}
		if retest == nil || retest.ID != info.RetestID || retest.Status != "running" {
			return nil, errors.New("retest is not the running retest of this session")
		}
		finding, err := s.m.pg.GetFinding(retest.FindingID)
		if err != nil || finding == nil || finding.TaskID == nil || *finding.TaskID != info.TaskID {
			return nil, errors.New("retest task attribution mismatch")
		}
		base, err := filepath.EvalSymlinks(filepath.Join(s.m.dir, "sessions", "conv-"+strconv.FormatInt(convID, 10)))
		if err != nil || base != workdir {
			return nil, errors.New("retest execution workspace does not belong to this session")
		}
	} else {
		base, err := filepath.EvalSymlinks(filepath.Join(s.m.dir, "tasks", strconv.FormatInt(info.TaskID, 10)))
		if err != nil {
			return nil, errors.New("engagement workspace is unavailable")
		}
		if rel, err := filepath.Rel(base, workdir); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, errors.New("execution workspace does not belong to this engagement")
		}
	}
	policySource := func(context.Context) (*scope.Policy, error) {
		task, ok := s.m.Task(strconv.FormatInt(info.TaskID, 10))
		if !ok {
			return nil, errors.New("engagement no longer exists")
		}
		_, digest, policy, err := s.loadTaskScopeCached(task.ExpID)
		if err != nil {
			return nil, err
		}
		if policy.Open() {
			return nil, errors.New("the operator must save an explicit authorized scope first")
		}
		if digest != policy.Digest() {
			return nil, errors.New("authorized scope integrity check failed")
		}
		return policy, nil
	}
	if _, err := policySource(ctx); err != nil {
		return nil, err
	}
	relay, err := exec.LookPath("kudeta-egress-relay")
	if err != nil {
		return nil, errors.New("trusted executor relay is not installed")
	}
	dial, err := egress.FixedDialer(s.m.GlobalProxy(), os.Getenv("KUDETA_EGRESS_ALLOW_DIRECT") == "1")
	if err != nil {
		return nil, err
	}
	controlPlanePeers := resolveControlPlanePeers(ctx)
	var observe func(egress.Exchange)
	if s.shouldObserveExecutionTraffic(info) {
		observe = func(ex egress.Exchange) {
			if !s.shouldObserveExecutionTraffic(info) {
				return
			}
			_, rerr := s.m.traffic.RecordObserved(traffic.ObservedExchange{
				Method: ex.Method, URL: ex.URL, Status: ex.Status,
				RequestHeaders: ex.RequestHeaders, ResponseHeaders: ex.ResponseHeaders,
				RequestBody: ex.RequestBody, ResponseBody: ex.ResponseBody,
				RequestTruncated: ex.RequestTruncated, ResponseTruncated: ex.ResponseTruncated,
				CapturedAt: ex.CapturedAt,
			}, traffic.ExchangeSource{
				TaskID: info.TaskID, IntentID: info.IntentID, RetestID: info.RetestID,
				CapturedAt: ex.CapturedAt, RequestTruncated: ex.RequestTruncated, ResponseTruncated: ex.ResponseTruncated,
			})
			if rerr != nil {
				log.Printf("[egress] capture task=%d retest=%d: %v", info.TaskID, info.RetestID, rerr)
			}
		}
	}
	var expandCred func(host, name string) (string, error)
	if info.TaskID > 0 && s.m != nil && s.m.pg != nil {
		taskID := info.TaskID
		expandCred = func(host, name string) (string, error) {
			return s.expandTaskCredentialPlaceholder(taskID, host, name)
		}
	}
	gateway, err := egress.New(egress.Options{Policy: policySource, Observe: observe, ExpandCredential: expandCred, Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		// The agent cannot turn engagement scope into control-plane access.
		if isControlPlaneDestination(address, controlPlanePeers) {
			return nil, errors.New("control-plane destination is not an executor target")
		}
		return dial(ctx, network, address)
	}, Wait: func(ctx context.Context, host string) error {
		if limiter := guard.DefaultTargetLimiter(); limiter != nil {
			return limiter.Wait(ctx, host)
		}
		return nil
	}})
	if err != nil {
		return nil, err
	}
	privateDir, err := os.MkdirTemp("", "kudeta-egress-")
	if err != nil {
		_ = gateway.Close()
		return nil, err
	}
	socket := filepath.Join(privateDir, "proxy.sock")
	ca := filepath.Join(privateDir, "ca.pem")
	state := ""
	cleanup := func() {
		_ = gateway.Close()
		_ = os.RemoveAll(privateDir)
		if state != "" {
			_ = os.RemoveAll(state)
		}
	}
	if err := os.WriteFile(ca, gateway.RootPEM(), 0o444); err != nil {
		cleanup()
		return nil, err
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		cleanup()
		return nil, err
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = listener.Close()
		cleanup()
		return nil, err
	}
	state, err = os.MkdirTemp(workdir, ".executor-")
	if err != nil {
		_ = listener.Close()
		cleanup()
		return nil, err
	}
	for _, name := range []string{"home", "opsec", "tmp"} {
		if err := os.Mkdir(filepath.Join(state, name), 0o700); err != nil {
			_ = listener.Close()
			cleanup()
			return nil, err
		}
	}
	transport, err := egress.ClientTransport(socket, gateway.RootPEM())
	if err != nil {
		_ = listener.Close()
		cleanup()
		return nil, err
	}
	srv := &http.Server{Handler: gateway, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 64 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
	closed := make(chan struct{})
	var once sync.Once
	session := &agent.ExecutionSession{SocketPath: socket, ProxyURL: "http://127.0.0.1:18181", CACert: ca, RelayPath: relay, StateDir: state, Transport: transport}
	session.Close = func() error {
		once.Do(func() {
			close(closed)
			transport.CloseIdleConnections()
			_ = srv.Close()
			_ = listener.Close()
			cleanup()
		})
		return nil
	}
	go func() { _ = srv.Serve(listener) }()
	go func() {
		select {
		case <-ctx.Done():
			_ = session.Close()
		case <-closed:
		}
	}()
	return session, nil
}

func isBlockedPublicHost(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if h == "" || strings.ContainsAny(h, "\x00\r\n/%") {
		return true
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") ||
		strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") ||
		strings.HasSuffix(h, ".home.arpa") {
		return true
	}
	return isContainerPeerHostname(h)
}

func isBlockedPublicIP(addr netip.Addr, peerIPs map[netip.Addr]struct{}) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return true
	}
	addr = addr.Unmap()
	if addr.IsUnspecified() || addr.IsLoopback() || addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() || addr.IsMulticast() {
		return true
	}
	for _, p := range blockedPublicPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	if _, isPeer := peerIPs[addr]; isPeer {
		return true
	}
	return false
}

type publicFetchRoundTripper struct {
	base    *http.Transport
	peerIPs map[netip.Addr]struct{}
}

func (p *publicFetchRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, errors.New("public web fetch requires a valid URL")
	}
	if req.Method != http.MethodGet {
		return nil, errors.New("public web fetch only permits HTTP GET")
	}
	if !strings.EqualFold(req.URL.Scheme, "https") {
		return nil, errors.New("public web fetch requires HTTPS")
	}
	if req.URL.User != nil || req.URL.Opaque != "" {
		return nil, errors.New("public web fetch rejects URLs with credentials or opaque targets")
	}
	if req.Header.Get("Authorization") != "" || req.Header.Get("Proxy-Authorization") != "" {
		return nil, errors.New("public web fetch does not permit authorization headers")
	}
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(req.URL.Hostname())), ".")
	if isBlockedPublicHost(host) {
		return nil, errors.New("public web fetch blocked destination host")
	}
	if portStr := req.URL.Port(); portStr != "" {
		port, err := strconv.Atoi(portStr)
		if err != nil || port < 1 || port > 65535 {
			return nil, errors.New("public web fetch invalid target port")
		}
	}
	if ip := net.ParseIP(host); ip != nil {
		addr, ok := netip.AddrFromSlice(ip)
		if !ok || isBlockedPublicIP(addr, p.peerIPs) {
			return nil, errors.New("public web fetch blocked non-public IP address")
		}
	}
	return p.base.RoundTrip(req)
}

func newPublicFetchTransport(
	ctx context.Context,
	proxyURL string,
	lookup func(context.Context, string) ([]net.IP, error),
	peerIPs map[netip.Addr]struct{},
	roots *x509.CertPool,
	overrideDial func(context.Context, string, string) (net.Conn, error),
) (http.RoundTripper, func() error, error) {
	if lookup == nil {
		lookup = publicFetchLookup
	}
	var (
		baseDial func(context.Context, string, string) (net.Conn, error)
		err      error
	)
	if overrideDial != nil {
		baseDial = overrideDial
	} else {
		proxyTrim := strings.TrimSpace(proxyURL)
		baseDial, err = egress.FixedDialer(proxyTrim, proxyTrim == "")
		if err != nil {
			return nil, nil, errors.New("public web fetch proxy configuration is invalid")
		}
	}

	dial := func(dialCtx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, errors.New("public web fetch invalid target address")
		}
		if isBlockedPublicHost(host) {
			return nil, errors.New("public web fetch blocked destination host")
		}
		var ips []net.IP
		if parsed := net.ParseIP(host); parsed != nil {
			ips = []net.IP{parsed}
		} else {
			ips, err = lookup(dialCtx, host)
			if err != nil || len(ips) == 0 {
				return nil, errors.New("DNS lookup failed")
			}
		}
		pinnedAddrs := make([]string, 0, len(ips))
		for _, ip := range ips {
			addr, ok := netip.AddrFromSlice(ip)
			if !ok || isBlockedPublicIP(addr, peerIPs) {
				return nil, errors.New("public web fetch blocked non-public resolved IP address")
			}
			pinnedAddrs = append(pinnedAddrs, net.JoinHostPort(addr.Unmap().String(), port))
		}
		var lastErr error
		for _, pinned := range pinnedAddrs {
			if dialCtx.Err() != nil {
				return nil, dialCtx.Err()
			}
			conn, derr := baseDial(dialCtx, network, pinned)
			if derr == nil {
				return conn, nil
			}
			lastErr = derr
		}
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, errors.New("public web fetch dial failed")
	}

	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           dial,
		DisableKeepAlives:     true,
		TLSClientConfig:       tlsCfg,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}
	var once sync.Once
	closeFn := func() error {
		once.Do(func() {
			tr.CloseIdleConnections()
		})
		return nil
	}
	return &publicFetchRoundTripper{base: tr, peerIPs: peerIPs}, closeFn, nil
}

// openPublicFetchBoundary opens an SSRF-hardened, HTTPS-only GET transport for
// unscoped chat runs when web_search is enabled. Tasks must always use
// openExecutionBoundary instead.
func (s *Server) openPublicFetchBoundary(ctx context.Context, info agent.RunInfo) (http.RoundTripper, func() error, error) {
	if info.TaskID > 0 {
		return nil, nil, errors.New("public fetch boundary is only for unscoped chat; tasks must use the engagement gateway")
	}
	if s == nil || s.m == nil {
		return nil, nil, errors.New("public web fetch is unavailable")
	}
	on, _, _, _, proxy := s.m.WebSearch()
	if !on {
		return nil, nil, errors.New("public web fetch requires web search to be enabled")
	}
	peerIPs := resolveControlPlanePeers(ctx)
	return newPublicFetchTransport(ctx, proxy, publicFetchLookup, peerIPs, nil, nil)
}

// expandTaskCredentialPlaceholder resolves {{KUDETA_CRED:<name>}} strictly for
// outbound requests targeting a host matching the stored credential's bound
// domain. Accepted keys are "<username>" (unambiguous on host) or
// "<domain>/<username>". Plaintext is injected only onto the wire request and
// never recorded into traffic.db or LLM transcripts.
func (s *Server) expandTaskCredentialPlaceholder(taskID int64, host, name string) (string, error) {
	if s.m == nil || s.m.pg == nil {
		return "", errors.New("credential store unavailable")
	}
	targetHost := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if targetHost == "" {
		return "", errors.New("missing target host for credential expansion")
	}
	creds, err := s.m.pg.TaskCredentials(taskID)
	if err != nil {
		return "", errors.New("failed to read task credentials")
	}
	wantDomain := ""
	wantUser := strings.TrimSpace(name)
	if d, u, hasSlash := strings.Cut(wantUser, "/"); hasSlash {
		wantDomain = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(d)), ".")
		wantUser = strings.TrimSpace(u)
	}
	var matched string
	hits := 0
	for _, c := range creds {
		credDomain := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(c.Domain)), ".")
		if credDomain == "" {
			continue
		}
		if targetHost != credDomain && !strings.HasSuffix(targetHost, "."+credDomain) {
			continue
		}
		if wantDomain != "" && credDomain != wantDomain {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(c.Username), wantUser) {
			continue
		}
		matched = c.Password
		hits++
	}
	if hits == 0 {
		return "", fmt.Errorf("no task credential %q authorized for host %q", name, targetHost)
	}
	if hits > 1 {
		return "", fmt.Errorf("ambiguous credential %q for host %q; use domain/username", name, targetHost)
	}
	return matched, nil
}
