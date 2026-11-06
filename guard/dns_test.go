// SPDX-License-Identifier: AGPL-3.0-or-later

package guard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itskaism/kudeta/scope"
)

type fakeResolver struct {
	mu    sync.Mutex
	calls int
	hosts []string
	ips   map[string][]net.IP
	err   error
}

func (f *fakeResolver) resolve(_ context.Context, host string) ([]net.IP, error) {
	f.mu.Lock()
	f.calls++
	f.hosts = append(f.hosts, host)
	f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return f.ips[host], nil
}

func (f *fakeResolver) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func pinnedGuard(t *testing.T, rules string) (*Guard, *fakeResolver) {
	t.Helper()
	g := New()
	p := compilePolicy(t, rules)
	g.WithScope(func(context.Context) (*scope.Policy, bool) { return p, true })
	r := &fakeResolver{ips: map[string][]net.IP{}}
	g.WithResolver(r.resolve)
	return g, r
}

// A name allowed by an exact rule but resolving outside the authorized CIDRs is
// blocked, and the reason names the resolved addresses.
func TestScopePinsHostnameToResolvedIP(t *testing.T) {
	g, r := pinnedGuard(t, "allow pinned.test\nallow 10.0.0.0/8\n")
	r.ips["pinned.test"] = []net.IP{net.ParseIP("203.0.113.9")}

	res := pre(t, g, "Bash", `{"command":"curl https://pinned.test/api"}`)
	if res.Decision != "block" {
		t.Fatalf("takeover address was not blocked: %+v", res)
	}
	if !strings.Contains(res.Message, "resolves to 203.0.113.9") {
		t.Fatalf("reason does not cite the resolved address: %q", res.Message)
	}
	if !strings.Contains(res.Message, "outside the authorized scope") {
		t.Fatalf("reason does not explain the denial: %q", res.Message)
	}
	if audit := g.Audit(); len(audit) != 1 || audit[0].Action != "block" {
		t.Fatalf("audit = %+v", audit)
	}
}

// One allowed address among several is enough.
func TestScopeAllowsHostnameWithOneAllowedAddress(t *testing.T) {
	g, r := pinnedGuard(t, "allow pinned.test\nallow 10.0.0.0/8\n")
	r.ips["pinned.test"] = []net.IP{
		net.ParseIP("203.0.113.9"),
		net.ParseIP("10.2.3.4"),
	}

	if res := pre(t, g, "Bash", `{"command":"curl https://pinned.test/api"}`); res.Decision == "block" {
		t.Fatalf("mixed A records blocked: %+v", res)
	}
}

// NXDOMAIN and timeouts fall back to the hostname verdict.
func TestScopeAllowsOnLookupFailure(t *testing.T) {
	for _, err := range []error{errors.New("no such host"), errors.New("i/o timeout")} {
		g, r := pinnedGuard(t, "allow pinned.test\nallow 10.0.0.0/8\n")
		r.err = err
		if res := pre(t, g, "Bash", `{"command":"curl https://pinned.test/api"}`); res.Decision == "block" {
			t.Fatalf("lookup error %v blocked: %+v", err, res)
		}
	}
}

// Without an IP rule resolution cannot narrow anything, so the hook stays off
// the network.
func TestScopeSkipsResolutionWithoutIPRules(t *testing.T) {
	g, r := pinnedGuard(t, "allow *.acme.test\n")
	r.ips["api.acme.test"] = []net.IP{net.ParseIP("203.0.113.9")}

	if res := pre(t, g, "Bash", `{"command":"curl https://api.acme.test"}`); res.Decision == "block" {
		t.Fatalf("wildcard-only policy blocked: %+v", res)
	}
	if r.count() != 0 {
		t.Fatalf("resolver calls = %d, want 0", r.count())
	}
}

func TestScopeDoesNotResolveLiteralsOrLocalhost(t *testing.T) {
	g, r := pinnedGuard(t, "allow 10.0.0.0/8\nallow 127.0.0.1\n")

	res := pre(t, g, "Bash", `{"command":"curl http://10.0.0.5:8080/a && curl http://localhost:9090/b"}`)
	if res.Decision == "block" {
		t.Fatalf("literals were blocked: %+v", res)
	}
	if r.count() != 0 {
		t.Fatalf("resolver calls = %d, want 0", r.count())
	}
}

// The same hostname twice in one call is resolved once.
func TestScopeResolutionDeduplicatedPerCall(t *testing.T) {
	g, r := pinnedGuard(t, "allow pinned.test\nallow 10.0.0.0/8\n")
	r.ips["pinned.test"] = []net.IP{net.ParseIP("10.9.9.9")}

	pre(t, g, "Bash", `{"command":"curl https://pinned.test/a && curl https://pinned.test/b"}`)
	if r.count() != 1 {
		t.Fatalf("resolver calls = %d, want 1", r.count())
	}
}

func TestResolverCacheHitWithinTTL(t *testing.T) {
	g, r := pinnedGuard(t, "allow pinned.test\nallow 10.0.0.0/8\n")
	r.ips["pinned.test"] = []net.IP{net.ParseIP("10.9.9.9")}

	pre(t, g, "Bash", `{"command":"curl https://pinned.test"}`)
	pre(t, g, "Bash", `{"command":"curl https://pinned.test"}`)
	if r.count() != 1 {
		t.Fatalf("resolver calls = %d, want one cached lookup", r.count())
	}
}

func TestResolverCacheExpiresAfterTTL(t *testing.T) {
	g, r := pinnedGuard(t, "allow pinned.test\nallow 10.0.0.0/8\n")
	r.ips["pinned.test"] = []net.IP{net.ParseIP("10.9.9.9")}
	now := time.Unix(1_700_000_000, 0)
	g.now = func() time.Time { return now }

	pre(t, g, "Bash", `{"command":"curl https://pinned.test"}`)
	now = now.Add(59 * time.Second)
	pre(t, g, "Bash", `{"command":"curl https://pinned.test"}`)
	if r.count() != 1 {
		t.Fatalf("resolver calls inside TTL = %d, want 1", r.count())
	}
	now = now.Add(time.Second)
	pre(t, g, "Bash", `{"command":"curl https://pinned.test"}`)
	if r.count() != 2 {
		t.Fatalf("resolver calls after TTL = %d, want 2", r.count())
	}
}

func TestResolverCacheEvictsAtCapacity(t *testing.T) {
	g := New()
	r := &fakeResolver{ips: map[string][]net.IP{}}
	g.WithResolver(r.resolve)
	now := time.Unix(1_700_000_000, 0)
	g.now = func() time.Time { return now }

	for i := range dnsCacheMax + 1 {
		host := fmt.Sprintf("h%d.test", i)
		if _, err := g.lookup(context.Background(), host); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Millisecond)
	}
	if len(g.dns) > dnsCacheMax {
		t.Fatalf("cache holds %d entries, want at most %d", len(g.dns), dnsCacheMax)
	}
	if _, ok := g.dns["h0.test"]; ok {
		t.Fatal("oldest entry was not evicted")
	}
}

// A hostname denied by its own rule is not resolved.
func TestScopeDeniedHostnameSkipsResolution(t *testing.T) {
	g, r := pinnedGuard(t, "allow *.acme.test\ndeny pinned.acme.test\nallow 10.0.0.0/8\n")
	r.ips["pinned.acme.test"] = []net.IP{net.ParseIP("10.9.9.9")}

	if res := pre(t, g, "Bash", `{"command":"curl https://pinned.acme.test"}`); res.Decision != "block" {
		t.Fatalf("denied host was allowed: %+v", res)
	}
	if r.count() != 0 {
		t.Fatalf("resolver calls = %d, want 0", r.count())
	}
}

// The resolved check carries the target port, so a port-scoped CIDR still
// matches.
func TestScopePinUsesTargetPort(t *testing.T) {
	g, r := pinnedGuard(t, "allow pinned.test\nallow 10.0.0.0/8:443\n")
	r.ips["pinned.test"] = []net.IP{net.ParseIP("10.9.9.9")}

	if res := pre(t, g, "Bash", `{"command":"curl https://pinned.test/a"}`); res.Decision == "block" {
		t.Fatalf("allowed port was blocked: %+v", res)
	}
	if res := pre(t, g, "Bash", `{"command":"curl https://pinned.test:8443/a"}`); res.Decision != "block" {
		t.Fatalf("out-of-port address was allowed: %+v", res)
	}
}

// shell_send text is scanned like a command; IPv6 literals never resolve.
func TestShellSendSurfaceScopesIPv6(t *testing.T) {
	g := New()
	p := compilePolicy(t, "allow 2001:db8::/32\n")
	g.WithScope(func(context.Context) (*scope.Policy, bool) { return p, true })
	g.WithResolver((&fakeResolver{}).resolve)

	if res := pre(t, g, "shell_send", `{"text":"curl https://[2001:db8::1]:8443/x"}`); res.Decision == "block" {
		t.Fatalf("in-scope IPv6 URL blocked: %+v", res)
	}
	res := pre(t, g, "shell_send", `{"text":"curl https://[2001:db9::1]:8443/x"}`)
	if res.Decision != "block" || !strings.Contains(res.Message, "2001:db9::1:8443") {
		t.Fatalf("out-of-scope IPv6 URL = %+v", res)
	}
}

// With only a deny CIDR, an address outside it must not be treated as
// uncovered: the hostname verdict stands.
func TestScopePinHonorsDenyOnlyCIDR(t *testing.T) {
	g, r := pinnedGuard(t, "allow *.acme.test\ndeny 10.0.0.0/8\n")
	r.ips["bad.acme.test"] = []net.IP{net.ParseIP("10.9.9.9")}
	r.ips["good.acme.test"] = []net.IP{net.ParseIP("8.8.8.8")}

	if res := pre(t, g, "Bash", `{"command":"curl https://bad.acme.test"}`); res.Decision != "block" {
		t.Fatalf("denied CIDR address was allowed: %+v", res)
	}
	if res := pre(t, g, "Bash", `{"command":"curl https://good.acme.test"}`); res.Decision == "block" {
		t.Fatalf("address outside the deny CIDR was blocked: %+v", res)
	}
}
