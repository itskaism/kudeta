// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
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

const boundaryPeerLookupTimeout = 500 * time.Millisecond

var (
	boundaryPeerHostnames = []string{"edge", "socks", "postgres", "impersonate"}
	boundaryPeerLookup    = func(ctx context.Context, host string) ([]net.IP, error) {
		return net.DefaultResolver.LookupIP(ctx, "ip", host)
	}
)

// resolveControlPlanePeers resolves Docker compose control-plane service names
// once when opening an execution boundary, retaining only private/link-local
// peer addresses so an authorized private lab CIDR cannot reach container peers.
func resolveControlPlanePeers(ctx context.Context) map[netip.Addr]struct{} {
	lookupCtx, cancel := context.WithTimeout(ctx, boundaryPeerLookupTimeout)
	defer cancel()

	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		peers = make(map[netip.Addr]struct{})
	)
	for _, host := range boundaryPeerHostnames {
		wg.Add(1)
		go func(h string) {
			defer wg.Done()
			ips, err := boundaryPeerLookup(lookupCtx, h)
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
	case "80", "443", "1080", "5432", "8081", "8787", "8788":
		return true
	default:
		return false
	}
}

func isContainerPeerHostname(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	for _, peer := range boundaryPeerHostnames {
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
		source, digest, err := s.m.pg.GetTaskScope(task.ExpID)
		if err != nil {
			return nil, err
		}
		policy, err := scope.Compile(source)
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
	gateway, err := egress.New(egress.Options{Policy: policySource, Observe: func(ex egress.Exchange) {
		if s.m.traffic == nil {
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
	}, Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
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
