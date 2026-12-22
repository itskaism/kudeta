// SPDX-License-Identifier: AGPL-3.0-or-later

// Package enrich is the engine-side (non-AI) asset auto-completion layer: a bounded
// worker pool that resolves domain assets over DNS and probes web assets over HTTP
// through the recording proxy, writing the results back into the asset graph as
// resolved IPs, DNS records and HTTP service facts.
//
// DNS is ungated; callers only enqueue HTTP probes for assets already admitted by
// RoE. Every trigger is fire-and-forget: jobs are buffered, de-duplicated per
// (kind, asset) for five minutes, and dropped when the buffer is full.
package enrich

import (
	"crypto/tls"
	"html"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/itskaism/kudeta/db"

	"github.com/miekg/dns"
	"github.com/projectdiscovery/dnsx/libs/dnsx"
	"github.com/projectdiscovery/retryabledns"
)

type jobKind int

const (
	jobDNS  jobKind = iota // resolve a domain
	jobHTTP                // probe a web asset (site)
)

type job struct {
	kind jobKind
	id   int64  // asset id (domain for DNS, site for HTTP)
	arg  string // host (DNS) or URL (HTTP)
}

// store is the slice of *db.AssetStore the engine writes through.
type store interface {
	UpsertIP(db.UpsertIPReq) (int64, error)
	UpsertSubdomain(db.UpsertSubdomainReq) (int64, error)
	UpsertHTTPService(db.UpsertHTTPServiceReq) (int64, error)
}

// resolver is the slice of *dnsx.DNSX the engine queries through.
type resolver interface {
	QueryMultiple(host string) (*retryabledns.DNSData, error)
}

// coolKey identifies a deduplicated trigger.
type coolKey struct {
	kind jobKind
	id   int64
}

// Engine owns the resolver, the proxy-routed HTTP client and the worker pool.
type Engine struct {
	as      store
	resolv  resolver
	client  *http.Client
	workers int

	jobs   chan job
	cool   sync.Map // coolKey -> time.Time of the last run
	once   sync.Once
	closed chan struct{}
}

const (
	cooldown    = 5 * time.Minute
	httpTimeout = 12 * time.Second
	queueSize   = 1024
	maxBody     = 1 << 20
	userAgent   = "kudeta-enrich/1.0"
)

// New starts an engine with the given worker count (<=0 means 4). proxy() is
// evaluated per HTTP request — "" means direct — so the traffic-capture toggle
// applies to the next probe. A resolver that fails to initialise only disables
// DNS; the engine stays usable and is never nil.
func New(as *db.AssetStore, proxy func() string, workers int) *Engine {
	if workers <= 0 {
		workers = 4
	}
	e := &Engine{
		as:      as,
		client:  buildClient(proxy),
		workers: workers,
		jobs:    make(chan job, queueSize),
		closed:  make(chan struct{}),
	}
	if r, err := dnsx.New(dnsx.Options{
		BaseResolvers: dnsx.DefaultResolvers,
		MaxRetries:    3,
		QuestionTypes: []uint16{dns.TypeA, dns.TypeAAAA, dns.TypeCNAME},
		Timeout:       4 * time.Second,
	}); err != nil {
		log.Printf("[enrich] dnsx init failed, DNS resolution disabled: %v", err)
	} else {
		e.resolv = r
	}
	for range workers {
		go e.worker()
	}
	return e
}

// buildClient builds the probe client: proxied per request through the recording
// proxy, TLS verification skipped (the proxy re-signs with its MITM CA and targets
// are often self-signed), keep-alives off, one-hop redirects.
func buildClient(proxy func() string) *http.Client {
	tr := &http.Transport{
		TLSClientConfig:     &tls.Config{InsecureSkipVerify: true},
		DisableKeepAlives:   true,
		TLSHandshakeTimeout: httpTimeout,
	}
	if proxy != nil {
		tr.Proxy = func(*http.Request) (*url.URL, error) {
			p := proxy()
			if p == "" {
				return nil, nil // direct
			}
			return url.Parse(p)
		}
	}
	return &http.Client{
		Transport: tr,
		Timeout:   httpTimeout,
		// Keep redirects in one hop; the 3xx itself is the observation.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// ResolveDomain enqueues a DNS resolution for a domain asset (ungated). host is the
// FQDN. No-op on a nil engine, an id <= 0 or an empty host.
func (e *Engine) ResolveDomain(id int64, host string) { e.enqueue(job{jobDNS, id, host}) }

// ProbeSite enqueues an HTTP probe for a web asset (site). rawURL is the site URL.
func (e *Engine) ProbeSite(id int64, rawURL string) { e.enqueue(job{jobHTTP, id, rawURL}) }

// enqueue buffers a job without blocking; a full buffer drops it.
func (e *Engine) enqueue(j job) {
	if e == nil || j.id <= 0 || j.arg == "" {
		return
	}
	select {
	case e.jobs <- j:
	default:
		log.Printf("[enrich] queue full, dropping job kind=%d id=%d", j.kind, j.id)
	}
}

// Close stops the workers. Idempotent and nil-safe; buffered jobs may stay unrun.
func (e *Engine) Close() {
	if e == nil {
		return
	}
	e.once.Do(func() { close(e.closed) })
}

func (e *Engine) worker() {
	for {
		select {
		case <-e.closed:
			return
		case j := <-e.jobs:
			if e.onCooldown(j) {
				continue
			}
			switch j.kind {
			case jobDNS:
				e.doDNS(j.id, j.arg)
			case jobHTTP:
				e.doHTTP(j.id, j.arg)
			}
		}
	}
}

// onCooldown reports whether this (kind, id) ran within the cooldown window. A job
// that may run is stamped here, before the work starts.
func (e *Engine) onCooldown(j job) bool {
	key := coolKey{j.kind, j.id}
	if v, ok := e.cool.Load(key); ok {
		if t, ok := v.(time.Time); ok && time.Since(t) < cooldown {
			return true
		}
	}
	e.cool.Store(key, time.Now())
	return false
}

// ---- DNS ----

func (e *Engine) doDNS(id int64, host string) {
	if e.resolv == nil {
		return
	}
	data, err := e.resolv.QueryMultiple(host)
	if err != nil || data == nil {
		return
	}
	for _, ip := range uniq(append(append([]string{}, data.A...), data.AAAA...)) {
		_, _ = e.as.UpsertIP(db.UpsertIPReq{IP: ip, BoundDomains: []string{host}})
	}
	for _, record := range [...]struct {
		typ    string
		values []string
	}{
		{"A", data.A},
		{"AAAA", data.AAAA},
		{"CNAME", data.CNAME},
	} {
		for _, v := range record.values {
			_, _ = e.as.UpsertSubdomain(db.UpsertSubdomainReq{
				Domain:      host,
				RecordType:  record.typ,
				RecordValue: []string{v},
			})
		}
	}
}

// ---- HTTP probe ----

var reTitle = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)

func (e *Engine) doHTTP(id int64, rawURL string) {
	host := hostOf(rawURL)
	if host == "" {
		return
	}
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := e.client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	statusCode := resp.StatusCode
	bodyLen := int64(len(body))
	// When the read hit maxBody, prefer the declared Content-Length (or count
	// bounded overflow bytes for chunked responses) so pages >1 MiB are not all
	// recorded as exactly 1 MiB.
	if bodyLen == maxBody {
		if resp.ContentLength > bodyLen {
			bodyLen = resp.ContentLength
		} else if resp.ContentLength < 0 {
			const maxCountDrain = 16 << 20
			if extra, _ := io.Copy(io.Discard, io.LimitReader(resp.Body, maxCountDrain)); extra > 0 {
				bodyLen += extra
			}
		}
	}
	_, _ = e.as.UpsertHTTPService(db.UpsertHTTPServiceReq{
		URL:           rawURL,
		StatusCode:    &statusCode,
		ContentLength: &bodyLen,
		PageTitle:     extractTitle(body),
	})
}

func extractTitle(body []byte) string {
	m := reTitle.FindSubmatch(body)
	if m == nil {
		return ""
	}
	return strings.TrimSpace(html.UnescapeString(string(m[1])))
}

func hostOf(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func uniq(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := in[:0]
	for _, s := range in {
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}
