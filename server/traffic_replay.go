// SPDX-License-Identifier: AGPL-3.0-or-later
// Authorized scope-enforced HTTP repeater endpoint.

package server

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/egress"
	"github.com/itskaism/kudeta/guard"
	"github.com/itskaism/kudeta/scope"
	"github.com/itskaism/kudeta/traffic"
)

const (
	maxReplayRequestBodyBytes  = 4 << 20 // 4 MiB max request body
	maxReplayPayloadBytes      = maxReplayRequestBodyBytes + (512 << 10)
	maxReplayResponseBodyBytes = 2 << 20 // 2 MiB max response body returned
	maxReplayMethodLen         = 16
	replayRequestTimeout       = 30 * time.Second
	replayObserveWait          = 300 * time.Millisecond
)

// trafficReplayHooks lets unit tests supply custom scope loaders, DNS lookup,
// dialers, TLS roots, or observe timing while still exercising the real
// egress.New gateway and scope.Policy enforcement path. Nil in production.
type trafficReplayHooks struct {
	loadScope    func(expID int64) (source, digest string, policy *scope.Policy, err error)
	dial         func(ctx context.Context, network, address string) (net.Conn, error)
	lookup       func(ctx context.Context, host string) ([]net.IP, error)
	roots        *x509.CertPool
	observeDelay time.Duration
	observeWait  time.Duration
}

// replayHeaderValue accepts either a single JSON string or a JSON array of
// strings so callers can supply repeated HTTP headers such as Cookie or
// X-Forwarded-For.
type replayHeaderValue []string

func (v *replayHeaderValue) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*v = nil
		return nil
	}
	if trimmed[0] == '"' {
		var single string
		if err := json.Unmarshal(data, &single); err != nil {
			return err
		}
		*v = replayHeaderValue{single}
		return nil
	}
	var multi []string
	if err := json.Unmarshal(data, &multi); err != nil {
		return errors.New("header value must be a string or string array")
	}
	*v = replayHeaderValue(multi)
	return nil
}

type trafficReplayRequest struct {
	TaskID  string                       `json:"task_id"`
	Method  string                       `json:"method"`
	URL     string                       `json:"url"`
	Headers map[string]replayHeaderValue `json:"headers"`
	Body    string                       `json:"body"`
	Record  *bool                        `json:"record"`
}

func isValidHTTPToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return true
}

func isHopByHopHeader(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "connection", "proxy-connection", "proxy-authenticate", "proxy-authorization",
		"keep-alive", "te", "trailer", "transfer-encoding", "upgrade":
		return true
	default:
		return false
	}
}

func replayURLAuthority(u *url.URL) (host string, port int, err error) {
	if u == nil || u.Opaque != "" || u.User != nil {
		return "", 0, errors.New("url must be an absolute http or https URL without credentials")
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return "", 0, errors.New("url scheme must be http or https")
	}
	u.Scheme = scheme
	host = strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" || strings.ContainsAny(host, "\x00\r\n/%") {
		return "", 0, errors.New("url host is required")
	}
	port = 80
	if scheme == "https" {
		port = 443
	}
	if p := u.Port(); p != "" {
		n, convErr := strconv.Atoi(p)
		if convErr != nil || n < 1 || n > 65535 {
			return "", 0, errors.New("url port must be between 1 and 65535")
		}
		port = n
	}
	return host, port, nil
}

func checkReplayPathAmbiguity(u *url.URL) error {
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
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

var replayInternalIPPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::ffff:0:0:0/96"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2002::/16"),
}

// isInternalIP mirrors egress.isInternalIP for pre-flight replay IP checks.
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
	for _, prefix := range replayInternalIPPrefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func checkReplayPolicyURL(policy *scope.Policy, u *url.URL, host string, port int) error {
	if policy == nil || policy.Open() {
		return errors.New("the operator must save an explicit authorized scope first")
	}
	if policy.HasPathRestrictions(host) {
		if err := checkReplayPathAmbiguity(u); err != nil {
			return err
		}
	}
	if v, reason := policy.Check(host, port, u.EscapedPath()); v != scope.Allow {
		return fmt.Errorf("target URL denied by authorized scope: %s", reason)
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsUnspecified() || ip.IsMulticast() {
			return errors.New("target IP is not permitted")
		}
		if v, reason := policy.CheckIP(ip.String(), port); v != scope.Allow {
			return fmt.Errorf("target IP denied by authorized scope: %s", reason)
		}
		if isInternalIP(ip) {
			if !policy.ExplicitIPAllowed(ip.String(), port) {
				return errors.New("internal targets require an explicit IP/CIDR authorization")
			}
		}
	}
	return nil
}

func isGatewayDenial(resp *http.Response, body []byte, truncated bool) bool {
	if truncated || resp == nil {
		return false
	}
	switch resp.StatusCode {
	case http.StatusBadRequest, http.StatusForbidden, http.StatusRequestEntityTooLarge,
		http.StatusInternalServerError, http.StatusBadGateway:
	default:
		return false
	}
	return strings.HasPrefix(string(body), "KUDETA egress: ")
}

func sameReplayHost(headerHost, targetHost string, defaultPort int) bool {
	norm := func(s string) string {
		s = strings.TrimSpace(s)
		h, p, err := net.SplitHostPort(s)
		if err != nil {
			h, p = s, strconv.Itoa(defaultPort)
		}
		h = strings.TrimSuffix(strings.ToLower(strings.Trim(h, "[]")), ".")
		return net.JoinHostPort(h, p)
	}
	return norm(headerHost) == norm(targetHost)
}

// replayTraffic executes one operator-initiated HTTP request through a
// task-scoped egress gateway so scope, DNS pinning, control-plane peer
// isolation, rate limiting, and optional traffic capture are enforced identically
// to agent execution.
func (s *Server) replayTraffic(w http.ResponseWriter, r *http.Request) {
	if s.rejectIfEmergencyStopped(w) {
		return
	}
	if s == nil || s.m == nil {
		writeErr(w, http.StatusServiceUnavailable, "task manager unavailable")
		return
	}

	var req trafficReplayRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxReplayPayloadBytes))
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeErr(w, http.StatusRequestEntityTooLarge, "request payload exceeds maximum allowed size")
			return
		}
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}

	taskID := strings.TrimSpace(req.TaskID)
	if taskID == "" {
		writeErr(w, http.StatusBadRequest, "task_id is required")
		return
	}

	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" || len(method) > maxReplayMethodLen || !isValidHTTPToken(method) {
		writeErr(w, http.StatusBadRequest, "invalid HTTP method")
		return
	}

	rawURL := strings.TrimSpace(req.URL)
	u, err := url.Parse(rawURL)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid url")
		return
	}
	host, port, err := replayURLAuthority(u)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	if len(req.Body) > maxReplayRequestBodyBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, "request body exceeds 4 MiB limit")
		return
	}

	defaultPort := 80
	if u.Scheme == "https" {
		defaultPort = 443
	}
	cleanHeaders := make(http.Header, len(req.Headers))
	for k, vals := range req.Headers {
		key := strings.TrimSpace(k)
		if !isValidHTTPToken(key) {
			writeErr(w, http.StatusBadRequest, "invalid header name: "+k)
			return
		}
		for _, v := range vals {
			if strings.ContainsAny(v, "\r\n\x00") {
				writeErr(w, http.StatusBadRequest, "invalid header value for "+key)
				return
			}
		}
		if isHopByHopHeader(key) {
			continue
		}
		if strings.EqualFold(key, "Host") {
			if len(vals) > 1 {
				writeErr(w, http.StatusBadRequest, "multiple Host headers are not allowed")
				return
			}
			if len(vals) == 1 && !sameReplayHost(vals[0], u.Host, defaultPort) {
				writeErr(w, http.StatusBadRequest, "Host header must match target URL authority")
				return
			}
			continue
		}
		for _, v := range vals {
			cleanHeaders.Add(key, v)
		}
	}

	t, ok := s.m.Task(taskID)
	if !ok || t == nil {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	if identity := operatorFrom(r); identity != nil && identity.Role != db.RoleAdmin && !s.operatorOwns(identity, t) {
		writeTaskForbidden(w, t)
		return
	}

	taskNum, parseErr := parseTaskID(t.ID)
	if parseErr != nil {
		taskNum = t.ExpID
	}

	loadScope := func() (string, string, *scope.Policy, error) {
		if s.replayHooks != nil && s.replayHooks.loadScope != nil {
			return s.replayHooks.loadScope(t.ExpID)
		}
		if s.m.pg == nil {
			return "", "", nil, errors.New("authorized scope store unavailable")
		}
		return s.loadTaskScopeCached(t.ExpID)
	}

	policySource := func(context.Context) (*scope.Policy, error) {
		_, digest, policy, lerr := loadScope()
		if lerr != nil {
			return nil, lerr
		}
		if policy == nil || policy.Open() {
			return nil, errors.New("the operator must save an explicit authorized scope first")
		}
		if digest != policy.Digest() {
			return nil, errors.New("authorized scope integrity check failed")
		}
		return policy, nil
	}

	policy, err := policySource(r.Context())
	if err != nil {
		writeErr(w, http.StatusForbidden, err.Error())
		return
	}
	if err := checkReplayPolicyURL(policy, u, host, port); err != nil {
		writeErr(w, http.StatusForbidden, err.Error())
		return
	}

	var baseDial func(context.Context, string, string) (net.Conn, error)
	if s.replayHooks != nil && s.replayHooks.dial != nil {
		baseDial = s.replayHooks.dial
	} else {
		baseDial, err = egress.FixedDialer(s.m.GlobalProxy(), os.Getenv("KUDETA_EGRESS_ALLOW_DIRECT") == "1")
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, err.Error())
			return
		}
	}

	controlPlanePeers := resolveControlPlanePeers(r.Context())
	var controlPlaneBlocked atomic.Bool

	recordEnabled := req.Record == nil || *req.Record
	tr := s.m.Traffic()

	var (
		obsMu      sync.Mutex
		forwarded  bool
		exchangeID string
		obsOnce    sync.Once
		obsDone    = make(chan struct{})
	)
	observe := func(ex egress.Exchange) {
		if s.replayHooks != nil && s.replayHooks.observeDelay > 0 {
			time.Sleep(s.replayHooks.observeDelay)
		}
		var recordedID string
		if recordEnabled && tr != nil && taskNum > 0 {
			id, rerr := tr.RecordObservedSync(traffic.ObservedExchange{
				Method:            ex.Method,
				URL:               ex.URL,
				Status:            ex.Status,
				RequestHeaders:    ex.RequestHeaders,
				ResponseHeaders:   ex.ResponseHeaders,
				RequestBody:       ex.RequestBody,
				ResponseBody:      ex.ResponseBody,
				RequestTruncated:  ex.RequestTruncated,
				ResponseTruncated: ex.ResponseTruncated,
				CapturedAt:        ex.CapturedAt,
			}, traffic.ExchangeSource{
				TaskID:            taskNum,
				CapturedAt:        ex.CapturedAt,
				RequestTruncated:  ex.RequestTruncated,
				ResponseTruncated: ex.ResponseTruncated,
			})
			if rerr != nil {
				log.Printf("[traffic-replay] capture task=%s: %v", t.ID, rerr)
			} else {
				recordedID = id
			}
		}
		obsMu.Lock()
		forwarded = true
		exchangeID = recordedID
		obsMu.Unlock()
		obsOnce.Do(func() { close(obsDone) })
	}

	opts := egress.Options{
		Policy:  policySource,
		Observe: observe,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			if isControlPlaneDestination(address, controlPlanePeers) {
				controlPlaneBlocked.Store(true)
				return nil, errors.New("control-plane destination is not an allowed replay target")
			}
			return baseDial(ctx, network, address)
		},
		Wait: func(ctx context.Context, targetHost string) error {
			if limiter := guard.DefaultTargetLimiter(); limiter != nil {
				return limiter.Wait(ctx, targetHost)
			}
			return nil
		},
	}
	if s.replayHooks != nil {
		opts.Lookup = s.replayHooks.lookup
		opts.Roots = s.replayHooks.roots
	}

	gateway, err := egress.New(opts)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to initialize egress gateway: "+err.Error())
		return
	}

	privateDir, err := os.MkdirTemp("", "kudeta-replay-")
	if err != nil {
		_ = gateway.Close()
		writeErr(w, http.StatusInternalServerError, "failed to create replay socket directory")
		return
	}
	socket := filepath.Join(privateDir, "proxy.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		_ = gateway.Close()
		_ = os.RemoveAll(privateDir)
		writeErr(w, http.StatusInternalServerError, "failed to bind replay socket")
		return
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = listener.Close()
		_ = gateway.Close()
		_ = os.RemoveAll(privateDir)
		writeErr(w, http.StatusInternalServerError, "failed to secure replay socket")
		return
	}

	transport, err := egress.ClientTransport(socket, gateway.RootPEM())
	if err != nil {
		_ = listener.Close()
		_ = gateway.Close()
		_ = os.RemoveAll(privateDir)
		writeErr(w, http.StatusInternalServerError, "failed to prepare replay transport")
		return
	}

	reqCtx, cancel := context.WithTimeout(r.Context(), replayRequestTimeout)
	defer cancel()

	srv := &http.Server{
		Handler:           gateway,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    64 << 10,
		BaseContext:       func(net.Listener) context.Context { return reqCtx },
	}
	go func() { _ = srv.Serve(listener) }()

	defer func() {
		transport.CloseIdleConnections()
		_ = srv.Close()
		_ = listener.Close()
		_ = gateway.Close()
		_ = os.RemoveAll(privateDir)
	}()

	var bodyReader io.Reader = http.NoBody
	if len(req.Body) > 0 {
		bodyReader = strings.NewReader(req.Body)
	}
	httpReq, err := http.NewRequestWithContext(reqCtx, method, u.String(), bodyReader)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "failed to construct request: "+err.Error())
		return
	}
	httpReq.Header = cleanHeaders

	client := &http.Client{
		Transport: transport,
		Timeout:   replayRequestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	started := time.Now()
	resp, err := client.Do(httpReq)
	if err != nil {
		if controlPlaneBlocked.Load() {
			writeErr(w, http.StatusForbidden, "control-plane destination is not an allowed replay target")
			return
		}
		if errors.Is(err, context.DeadlineExceeded) {
			writeErr(w, http.StatusGatewayTimeout, "replay request timed out")
			return
		}
		writeErr(w, http.StatusBadGateway, "replay request failed: "+err.Error())
		return
	}

	limited, readErr := io.ReadAll(io.LimitReader(resp.Body, maxReplayResponseBodyBytes+1))
	_ = resp.Body.Close()
	if readErr != nil {
		if controlPlaneBlocked.Load() {
			writeErr(w, http.StatusForbidden, "control-plane destination is not an allowed replay target")
			return
		}
		writeErr(w, http.StatusBadGateway, "failed reading replay response: "+readErr.Error())
		return
	}

	truncated := len(limited) > maxReplayResponseBodyBytes
	if truncated {
		limited = limited[:maxReplayResponseBodyBytes]
	}

	obsWait := replayObserveWait
	if s.replayHooks != nil && s.replayHooks.observeWait > 0 {
		obsWait = s.replayHooks.observeWait
	}
	if !controlPlaneBlocked.Load() && !isGatewayDenial(resp, limited, truncated) {
		select {
		case <-obsDone:
		case <-time.After(obsWait):
		}
	}

	elapsedMs := time.Since(started).Milliseconds()

	obsMu.Lock()
	wasForwarded := forwarded
	gotExchangeID := exchangeID
	obsMu.Unlock()

	if !wasForwarded {
		if controlPlaneBlocked.Load() {
			writeErr(w, http.StatusForbidden, "control-plane destination is not an allowed replay target")
			return
		}
		if isGatewayDenial(resp, limited, truncated) {
			msg := strings.TrimSpace(string(limited))
			if msg == "" {
				msg = "replay request rejected by egress gateway"
			}
			switch resp.StatusCode {
			case http.StatusBadRequest, http.StatusForbidden, http.StatusRequestEntityTooLarge:
				writeErr(w, resp.StatusCode, msg)
			default:
				writeErr(w, http.StatusBadGateway, msg)
			}
			return
		}
		// Upstream response was successfully read, but Observe did not finish
		// within obsWait (e.g. >2 MiB body or slow disk). Return 200 with an
		// empty exchange_id instead of 502 or leaking the response body.
		gotExchangeID = ""
	}

	headers := resp.Header
	if headers == nil {
		headers = http.Header{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         resp.StatusCode,
		"status_text":    resp.Status,
		"headers":        headers,
		"body":           string(limited),
		"body_truncated": truncated,
		"duration_ms":    elapsedMs,
		"bytes":          len(limited),
		"exchange_id":    gotExchangeID,
	})
}
