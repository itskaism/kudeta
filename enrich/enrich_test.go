// SPDX-License-Identifier: AGPL-3.0-or-later

package enrich

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"

	"github.com/projectdiscovery/retryabledns"
)

// fakeStore records every upsert; err, when set, makes all of them fail.
type fakeStore struct {
	mu       sync.Mutex
	ips      []db.UpsertIPReq
	subs     []db.UpsertSubdomainReq
	services []db.UpsertHTTPServiceReq
	err      error
}

func (f *fakeStore) UpsertIP(req db.UpsertIPReq) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ips = append(f.ips, req)
	return int64(len(f.ips)), f.err
}

func (f *fakeStore) UpsertSubdomain(req db.UpsertSubdomainReq) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subs = append(f.subs, req)
	return int64(len(f.subs)), f.err
}

func (f *fakeStore) UpsertHTTPService(req db.UpsertHTTPServiceReq) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.services = append(f.services, req)
	return int64(len(f.services)), f.err
}

// fakeResolver returns canned DNS data.
type fakeResolver struct {
	mu    sync.Mutex
	data  *retryabledns.DNSData
	err   error
	hosts []string
}

func (f *fakeResolver) QueryMultiple(host string) (*retryabledns.DNSData, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hosts = append(f.hosts, host)
	return f.data, f.err
}

// testEngine builds an engine with no live workers, so jobs are driven by hand.
func testEngine(st store, r resolver) *Engine {
	return &Engine{
		as:     st,
		resolv: r,
		client: buildClient(nil),
		jobs:   make(chan job, queueSize),
		closed: make(chan struct{}),
	}
}

func TestNewDefaults(t *testing.T) {
	for _, workers := range []int{0, -3} {
		e := New(nil, nil, workers)
		if e == nil {
			t.Fatalf("New(nil, nil, %d) = nil", workers)
		}
		if e.workers != 4 {
			t.Errorf("workers = %d, want 4", e.workers)
		}
		if cap(e.jobs) != queueSize {
			t.Errorf("queue cap = %d, want %d", cap(e.jobs), queueSize)
		}
		e.Close()
	}

	e := New(nil, nil, 7)
	if e.workers != 7 {
		t.Errorf("explicit workers = %d, want 7", e.workers)
	}
	e.Close()

	c := e.client
	if c.Timeout != httpTimeout {
		t.Errorf("client timeout = %v, want %v", c.Timeout, httpTimeout)
	}
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport = %T", c.Transport)
	}
	if !tr.DisableKeepAlives {
		t.Error("keep-alives not disabled")
	}
	if tr.TLSClientConfig == nil || !tr.TLSClientConfig.InsecureSkipVerify {
		t.Error("TLS verification not skipped")
	}
	if tr.TLSHandshakeTimeout != httpTimeout {
		t.Errorf("handshake timeout = %v, want %v", tr.TLSHandshakeTimeout, httpTimeout)
	}
	if tr.Proxy != nil {
		t.Error("proxy hook installed for a nil proxy func")
	}
	if c.CheckRedirect == nil {
		t.Fatal("redirect policy missing")
	}
	if err := c.CheckRedirect(nil, nil); err != http.ErrUseLastResponse {
		t.Errorf("redirect policy = %v, want ErrUseLastResponse", err)
	}
}

func TestProxyHookReadsToggle(t *testing.T) {
	var addr atomic.Value
	addr.Store("")
	c := buildClient(func() string { return addr.Load().(string) })
	req := httptest.NewRequest(http.MethodGet, "http://example.com", nil)

	u, err := c.Transport.(*http.Transport).Proxy(req)
	if err != nil || u != nil {
		t.Fatalf("direct proxy = %v, %v; want nil, nil", u, err)
	}

	addr.Store("http://127.0.0.1:8080")
	u, err = c.Transport.(*http.Transport).Proxy(req)
	if err != nil {
		t.Fatalf("proxy parse error: %v", err)
	}
	if u == nil || u.String() != "http://127.0.0.1:8080" {
		t.Fatalf("proxy = %v", u)
	}
}

func TestNilEngineIsSafe(t *testing.T) {
	var e *Engine
	e.ResolveDomain(1, "example.com")
	e.ProbeSite(1, "http://example.com")
	e.Close()
	e.Close()
}

func TestTriggersNoopOnZeroIDOrEmptyArg(t *testing.T) {
	e := testEngine(&fakeStore{}, nil)
	e.ResolveDomain(0, "example.com")
	e.ResolveDomain(-1, "example.com")
	e.ResolveDomain(1, "")
	e.ProbeSite(0, "http://example.com")
	e.ProbeSite(1, "")
	if n := len(e.jobs); n != 0 {
		t.Fatalf("queued %d jobs, want 0", n)
	}
}

func TestTriggersEnqueue(t *testing.T) {
	e := testEngine(&fakeStore{}, nil)
	e.ResolveDomain(4, "example.com")
	e.ProbeSite(9, "http://example.com")
	if n := len(e.jobs); n != 2 {
		t.Fatalf("queued %d jobs, want 2", n)
	}
	if j := <-e.jobs; j.kind != jobDNS || j.id != 4 || j.arg != "example.com" {
		t.Errorf("DNS job = %+v", j)
	}
	if j := <-e.jobs; j.kind != jobHTTP || j.id != 9 || j.arg != "http://example.com" {
		t.Errorf("HTTP job = %+v", j)
	}
}

func TestEnqueueDropsWhenFullWithoutBlocking(t *testing.T) {
	e := testEngine(&fakeStore{}, nil)
	for i := range queueSize {
		e.jobs <- job{jobDNS, int64(i + 1), "example.com"}
	}
	done := make(chan struct{})
	go func() {
		e.ResolveDomain(9999, "overflow.example")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("enqueue blocked on a full queue")
	}
	if n := len(e.jobs); n != queueSize {
		t.Fatalf("queue length = %d, want %d (overflow dropped)", n, queueSize)
	}
}

func TestCooldown(t *testing.T) {
	e := testEngine(&fakeStore{}, nil)
	j := job{jobDNS, 7, "example.com"}

	if e.onCooldown(j) {
		t.Fatal("first run suppressed")
	}
	if !e.onCooldown(j) {
		t.Fatal("repeat within the window not suppressed")
	}
	if e.onCooldown(job{jobHTTP, 7, "http://example.com"}) {
		t.Error("HTTP suppressed by a DNS stamp of the same id")
	}
	if e.onCooldown(job{jobDNS, 8, "other.example"}) {
		t.Error("other id suppressed")
	}

	e.cool.Store(coolKey{jobDNS, 7}, time.Now().Add(-2*cooldown))
	if e.onCooldown(j) {
		t.Error("expired stamp still suppressed")
	}
	if !e.onCooldown(j) {
		t.Error("stamp not refreshed")
	}
}

func TestDNSDisabledIsNoop(t *testing.T) {
	st := &fakeStore{}
	e := testEngine(st, nil)
	e.doDNS(1, "example.com")
	if len(st.ips)+len(st.subs) != 0 {
		t.Fatal("store written with no resolver")
	}
}

func TestDNSRecords(t *testing.T) {
	res := &fakeResolver{data: &retryabledns.DNSData{
		A:     []string{"1.2.3.4", "1.2.3.4", "5.6.7.8"},
		AAAA:  []string{"::1", "1.2.3.4"},
		CNAME: []string{"up.example.net."},
	}}
	st := &fakeStore{}
	e := testEngine(st, res)

	e.doDNS(1, "www.example.com")

	if len(res.hosts) != 1 || res.hosts[0] != "www.example.com" {
		t.Fatalf("queried hosts = %v", res.hosts)
	}
	if len(st.ips) != 3 {
		t.Fatalf("IP upserts = %d, want 3 (A+AAAA, deduplicated)", len(st.ips))
	}
	wantIPs := []string{"1.2.3.4", "5.6.7.8", "::1"}
	for i, want := range wantIPs {
		got := st.ips[i]
		if got.IP != want {
			t.Errorf("ip[%d] = %q, want %q", i, got.IP, want)
		}
		if len(got.BoundDomains) != 1 || got.BoundDomains[0] != "www.example.com" {
			t.Errorf("ip[%d] bound domains = %v", i, got.BoundDomains)
		}
	}

	want := []struct {
		typ, value string
	}{
		{"A", "1.2.3.4"},
		{"A", "1.2.3.4"},
		{"A", "5.6.7.8"},
		{"AAAA", "::1"},
		{"AAAA", "1.2.3.4"},
		{"CNAME", "up.example.net."},
	}
	if len(st.subs) != len(want) {
		t.Fatalf("subdomain upserts = %d, want %d", len(st.subs), len(want))
	}
	for i, w := range want {
		got := st.subs[i]
		if got.RecordType != w.typ || len(got.RecordValue) != 1 || got.RecordValue[0] != w.value {
			t.Errorf("sub[%d] = %s %v, want %s [%s]", i, got.RecordType, got.RecordValue, w.typ, w.value)
		}
		if got.Domain != "www.example.com" {
			t.Errorf("sub[%d] domain = %q", i, got.Domain)
		}
	}
}

func TestDNSFailureIsNoop(t *testing.T) {
	st := &fakeStore{}
	e := testEngine(st, &fakeResolver{err: errors.New("servfail")})
	e.doDNS(1, "example.com")
	if len(st.ips)+len(st.subs) != 0 {
		t.Error("store written after resolver error")
	}

	e.resolv = &fakeResolver{}
	e.doDNS(1, "example.com")
	if len(st.ips)+len(st.subs) != 0 {
		t.Error("store written after nil response")
	}
}

func TestHTTPProbeRecordsService(t *testing.T) {
	var gotMethod, gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotUA = r.Method, r.Header.Get("User-Agent")
		w.Write([]byte("<html><head><title>  A &amp; B\n</title></head></html>"))
	}))
	defer srv.Close()

	st := &fakeStore{}
	e := testEngine(st, nil)
	e.doHTTP(1, srv.URL)

	if gotMethod != http.MethodGet {
		t.Errorf("method = %q, want GET", gotMethod)
	}
	if gotUA != userAgent {
		t.Errorf("user agent = %q, want %q", gotUA, userAgent)
	}
	if len(st.services) != 1 {
		t.Fatalf("service upserts = %d, want 1", len(st.services))
	}
	got := st.services[0]
	if got.URL != srv.URL {
		t.Errorf("url = %q", got.URL)
	}
	if got.PageTitle != "A & B" {
		t.Errorf("title = %q, want unescaped and trimmed", got.PageTitle)
	}
	if got.StatusCode == nil || *got.StatusCode != http.StatusOK {
		t.Errorf("status = %v", got.StatusCode)
	}
	if got.ContentLength == nil || *got.ContentLength <= 0 {
		t.Errorf("content length = %v", got.ContentLength)
	}
}

func TestHTTPBodyIsCapped(t *testing.T) {
	payload := strings.Repeat("x", maxBody+512) + "<title>beyond-cap</title>"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(payload))
	}))
	defer srv.Close()

	st := &fakeStore{}
	e := testEngine(st, nil)
	e.doHTTP(1, srv.URL)

	if len(st.services) != 1 {
		t.Fatalf("service upserts = %d, want 1", len(st.services))
	}
	// Body parsing stays capped at maxBody (title past 1 MiB is ignored), while
	// ContentLength records the true response length rather than a fake 1 MiB cap.
	if st.services[0].PageTitle != "" {
		t.Fatalf("page title = %q, want empty (title past maxBody must not be buffered)", st.services[0].PageTitle)
	}
	wantLen := int64(len(payload))
	if cl := st.services[0].ContentLength; cl == nil || *cl != wantLen {
		t.Fatalf("content length = %v, want %d", cl, wantLen)
	}
}

func TestHTTPRedirectIsRecordedNotFollowed(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.Write([]byte("<title>final</title>"))
	}))
	defer target.Close()

	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirect.Close()

	st := &fakeStore{}
	e := testEngine(st, nil)
	e.doHTTP(1, redirect.URL)

	if n := targetHits.Load(); n != 0 {
		t.Errorf("redirect followed (%d target hits)", n)
	}
	if len(st.services) != 1 {
		t.Fatalf("service upserts = %d, want 1", len(st.services))
	}
	if sc := st.services[0].StatusCode; sc == nil || *sc != http.StatusFound {
		t.Fatalf("status = %v, want 302", sc)
	}
	if title := st.services[0].PageTitle; title != "" {
		t.Errorf("title = %q, want empty", title)
	}
}

func TestHTTPProxyIsResolvedPerRequest(t *testing.T) {
	var proxyHits, directHits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host == "" {
			t.Errorf("proxy got relative URL %q", r.URL)
		}
		proxyHits.Add(1)
		w.Write([]byte("<title>via proxy</title>"))
	}))
	defer proxy.Close()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		directHits.Add(1)
		w.Write([]byte("<title>direct</title>"))
	}))
	defer target.Close()

	var capture atomic.Bool
	st := &fakeStore{}
	e := testEngine(st, nil)
	e.client = buildClient(func() string {
		if capture.Load() {
			return proxy.URL
		}
		return ""
	})

	capture.Store(true)
	e.doHTTP(1, target.URL)
	capture.Store(false)
	e.doHTTP(2, target.URL)

	if n := proxyHits.Load(); n != 1 {
		t.Errorf("proxy hits = %d, want 1", n)
	}
	if n := directHits.Load(); n != 1 {
		t.Errorf("direct hits = %d, want 1", n)
	}
	if len(st.services) != 2 {
		t.Fatalf("service upserts = %d, want 2", len(st.services))
	}
	if got := st.services[0].PageTitle; got != "via proxy" {
		t.Errorf("first title = %q", got)
	}
	if got := st.services[1].PageTitle; got != "direct" {
		t.Errorf("second title = %q", got)
	}
}

func TestHTTPBadURLIsNoop(t *testing.T) {
	st := &fakeStore{}
	e := testEngine(st, nil)
	for _, raw := range []string{"http://", "not a url", "/relative"} {
		e.doHTTP(1, raw)
	}
	if len(st.services) != 0 {
		t.Fatalf("service upserts = %d, want 0", len(st.services))
	}
}

func TestUpsertErrorsAreTolerated(t *testing.T) {
	st := &fakeStore{err: errors.New("db down")}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("<title>t</title>"))
	}))
	defer srv.Close()
	e := testEngine(st, &fakeResolver{data: &retryabledns.DNSData{A: []string{"1.2.3.4"}}})

	e.doDNS(1, "example.com")
	e.doHTTP(1, srv.URL)
	if len(st.ips) != 1 || len(st.services) != 1 {
		t.Fatalf("upserts = %d ip, %d service", len(st.ips), len(st.services))
	}
}

func TestCloseIsIdempotentAndStopsWorkers(t *testing.T) {
	e := testEngine(&fakeStore{}, nil)
	for range 2 {
		go e.worker()
	}
	e.Close()
	e.Close()
	time.Sleep(20 * time.Millisecond)

	e.ResolveDomain(5, "example.com")
	time.Sleep(20 * time.Millisecond)
	if n := len(e.jobs); n != 1 {
		t.Fatalf("job consumed after Close (queue length %d, want 1)", n)
	}
}

func TestExtractTitle(t *testing.T) {
	cases := map[string]string{
		"<title>hello</title>":                       "hello",
		"<TITLE class=x>  hi &lt;there&gt; </TITLE>": "hi <there>",
		"<title></title>":                            "",
		"no title":                                   "",
	}
	for body, want := range cases {
		if got := extractTitle([]byte(body)); got != want {
			t.Errorf("extractTitle(%q) = %q, want %q", body, got, want)
		}
	}
}

func TestHostOf(t *testing.T) {
	cases := map[string]string{
		"https://example.com:8443/x?y=1": "example.com",
		"http://[::1]:80/":               "::1",
		"/relative":                      "",
		"http://":                        "",
	}
	for raw, want := range cases {
		if got := hostOf(raw); got != want {
			t.Errorf("hostOf(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestUniq(t *testing.T) {
	in := []string{"a", "b", "a", "c", "b"}
	got := uniq(in)
	if strings.Join(got, ",") != "a,b,c" {
		t.Fatalf("uniq = %v", got)
	}
	if len(in) < 3 || in[0] != "a" || in[1] != "b" || in[2] != "c" {
		t.Fatalf("uniq did not compact in place: %v", in)
	}
}
