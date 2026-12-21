// SPDX-License-Identifier: AGPL-3.0-or-later
package agent

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/agent/search"
	"github.com/itskaism/kudeta/egress"
	"github.com/itskaism/kudeta/scope"
)

// SearchResult and SearchResponse re-export the structured search outcome types
// so server APIs (such as settings probe) share the exact same contract as agent runs.
type SearchResult = search.Result
type SearchResponse = search.Response

// Only adapters implemented here can satisfy this private interface. A tool's
// name, catalog description or MCP annotations cannot grant network authority.
type containedNetworkTool interface {
	closeNetwork()
}

func containedNetwork(t actool.CoreTool) containedNetworkTool {
	for range 8 {
		if t == nil {
			return nil
		}
		switch v := t.(type) {
		case containedNetworkTool:
			return v
		case *overriddenTool:
			t = v.CoreTool
		case *aliasTool:
			t = v.CoreTool
		case interface{ Unwrap() actool.CoreTool }:
			next := v.Unwrap()
			if next == nil {
				return nil
			}
			t = next
		default:
			return nil
		}
	}
	if v, ok := t.(containedNetworkTool); ok {
		return v
	}
	return nil
}

// ValidateSearXNGURL validates and normalizes an admin-configured self-hosted
// SearXNG base URL.
func ValidateSearXNGURL(raw string) (string, error) {
	return search.SearXNGEndpoint(raw)
}

type boundedSearchTool struct {
	actool.CoreTool
	mu     sync.Mutex
	opts   WebSearchOpts
	roots  *x509.CertPool
	chain  *search.Chain
	close  func()
	closed bool
}

func appendWebSearch(base []actool.CoreTool, opts WebSearchOpts) []actool.CoreTool {
	if !opts.Enabled {
		return base
	}
	t := &boundedSearchTool{opts: opts}
	t.CoreTool = actool.Build(actool.Spec{
		Name: "web_search",
		Description: "Search the web through the configured provider (with automatic fallback) for ranked titles, exact source URLs, published dates, and snippets. " +
			"Supports optional recency (day, week, month, year) and query operators: site:, -site:, inurl:, -inurl:, intitle:, -intitle:, filetype:, after:YYYY-MM-DD, before:YYYY-MM-DD, \"quoted phrases\", OR, and -negation. " +
			"This tool does not visit result URLs; cite returned URLs and use WebFetch or the browser to verify page contents within the task's authorized scope.",
		Schema: map[string]any{
			"type": "object", "required": []any{"query"},
			"properties": map[string]any{
				"query": map[string]any{
					"type":        "string",
					"description": "Search query supporting site:, -site:, inurl:, -inurl:, intitle:, -intitle:, filetype:, after:YYYY-MM-DD, before:YYYY-MM-DD, \"quoted phrases\", OR, and -negation.",
					"maxLength":   4096,
				},
				"limit": map[string]any{
					"type":        "integer",
					"minimum":     1,
					"maximum":     20,
					"description": "Maximum results to return (1-20); default 5.",
				},
				"recency": map[string]any{
					"type":        "string",
					"enum":        []any{"day", "week", "month", "year"},
					"description": "Optional time window restricting results to the past day, week, month, or year.",
				},
			},
		},
		ReadOnly:   func(json.RawMessage) bool { return true },
		Concurrent: func(json.RawMessage) bool { return true },
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.AskUser("search the web through the configured provider?")
		},
		Run: t.call,
	})
	return append(base, t)
}

func (t *boundedSearchTool) call(ctx context.Context, input json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
	var req struct {
		Query   string `json:"query"`
		Limit   int    `json:"limit"`
		Recency string `json:"recency"`
	}
	if json.Unmarshal(input, &req) != nil || strings.TrimSpace(req.Query) == "" || len(req.Query) > 4096 {
		return actool.Errorf("query must contain 1–4096 bytes"), nil
	}
	recency, err := search.ParseRecency(req.Recency)
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 5
	}
	if limit > 20 {
		limit = 20
	}

	secrets := searchSecrets(t.opts)
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return actool.Errorf("web search session is closed"), nil
	}
	if t.chain == nil {
		var openErr error
		t.chain, t.close, openErr = openSearchChain(t.opts, t.roots, false)
		if openErr != nil {
			t.mu.Unlock()
			return actool.Errorf("configured web search could not start: " + search.SanitizeDiagnostic(openErr.Error(), secrets...)), nil
		}
	}
	chain := t.chain
	t.mu.Unlock()

	resp, err := chain.Search(ctx, search.Request{
		Query:   req.Query,
		Recency: recency,
		Limit:   limit,
	})
	if err != nil {
		return actool.Errorf("web search failed: " + search.SanitizeDiagnostic(err.Error(), secrets...)), nil
	}
	return actool.Text(formatSearchResponse(resp)), nil
}

func (t *boundedSearchTool) closeNetwork() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	t.closed = true
	if t.close != nil {
		t.close()
	}
}

// ProbeWebSearch tests the explicitly selected search backend through the exact
// same HTTPS-only SSRF-pinned egress gateway used by live agent runs. Cache and
// silent fallback are disabled so Settings Test reports honest diagnostics.
func ProbeWebSearch(ctx context.Context, opts WebSearchOpts, query string, limit int) (SearchResponse, error) {
	return probeWebSearchWithRoots(ctx, opts, nil, query, limit)
}

func probeWebSearchWithRoots(ctx context.Context, opts WebSearchOpts, roots *x509.CertPool, query string, limit int) (SearchResponse, error) {
	secrets := searchSecrets(opts)
	chain, closeFn, err := openSearchChain(opts, roots, true)
	if err != nil {
		return SearchResponse{}, errors.New(search.SanitizeDiagnostic(err.Error(), secrets...))
	}
	defer closeFn()

	if strings.TrimSpace(query) == "" {
		query = "test"
	}
	if limit <= 0 {
		limit = 3
	}
	resp, err := chain.Probe(ctx, search.Request{
		Query:   query,
		Limit:   limit,
		NoCache: true,
	})
	if err != nil {
		return SearchResponse{}, errors.New(search.SanitizeDiagnostic(err.Error(), secrets...))
	}
	return resp, nil
}

type dialFailureTracker struct {
	count atomic.Int64
}

func (d *dialFailureTracker) Failures() int64 { return d.count.Load() }

func searchSecrets(opts WebSearchOpts) []string {
	var out []string
	for _, s := range []string{opts.BraveKey, opts.TavilyKey, opts.DeepSeekAPIKey} {
		if v := strings.TrimSpace(s); v != "" {
			out = append(out, v)
		}
	}
	if p := strings.TrimSpace(opts.Proxy); p != "" {
		if u, err := url.Parse(p); err == nil && u.User != nil {
			if user := u.User.Username(); user != "" {
				out = append(out, user)
			}
			if pass, ok := u.User.Password(); ok && pass != "" {
				out = append(out, pass)
			}
		}
	}
	return out
}

func searchEndpoints(opts WebSearchOpts, probe bool) (backend string, deepseekURL string, endpoints []string, err error) {
	backend = strings.ToLower(strings.TrimSpace(opts.Backend))
	if backend == "" {
		backend = "ddgs"
	}
	publicEndpoints := []string{
		search.DDGEndpoint,
		search.StartpageEndpoint,
		search.MojeekEndpoint,
		search.HNAlgoliaEndpoint,
	}

	switch backend {
	case "ddgs":
		if probe {
			return backend, "", []string{search.DDGEndpoint}, nil
		}
		return backend, "", publicEndpoints, nil
	case "public":
		return backend, "", publicEndpoints, nil
	case "brave-free":
		if strings.TrimSpace(opts.BraveKey) == "" {
			return "", "", nil, errors.New("brave-free search requires a Brave Search API key")
		}
		if probe {
			return backend, "", []string{search.BraveEndpoint}, nil
		}
		return backend, "", append([]string{search.BraveEndpoint}, publicEndpoints...), nil
	case "tavily":
		if strings.TrimSpace(opts.TavilyKey) == "" {
			return "", "", nil, errors.New("tavily search requires a Tavily API key")
		}
		if probe {
			return backend, "", []string{search.TavilyEndpoint}, nil
		}
		return backend, "", append([]string{search.TavilyEndpoint}, publicEndpoints...), nil
	case "deepseek":
		ep, epErr := search.DeepSeekEndpoint(opts.DeepSeekBaseURL)
		if epErr != nil {
			return "", "", nil, epErr
		}
		if strings.TrimSpace(opts.DeepSeekAPIKey) == "" {
			return "", "", nil, errors.New("DeepSeek search requires an API key on the active LLM profile")
		}
		if strings.TrimSpace(opts.DeepSeekModel) == "" {
			return "", "", nil, errors.New("DeepSeek search requires a model name on the active LLM profile")
		}
		if probe {
			return backend, ep, []string{ep}, nil
		}
		return backend, ep, append([]string{ep}, publicEndpoints...), nil
	case "searxng":
		if _, sxErr := search.SearXNGEndpoint(opts.SearXNGURL); sxErr != nil {
			return "", "", nil, sxErr
		}
		if probe {
			return backend, "", nil, nil
		}
		return backend, "", publicEndpoints, nil
	default:
		return "", "", nil, fmt.Errorf("unknown search backend %q (expected ddgs, public, brave-free, tavily, deepseek, or searxng)", backend)
	}
}

type pinnedSearXNGRoundTripper struct {
	scheme string
	host   string
	base   *http.Transport
}

func (rt *pinnedSearXNGRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, fmt.Errorf("%w: missing request URL", search.ErrGatewayDenied)
	}
	if !strings.EqualFold(req.URL.Scheme, rt.scheme) || !strings.EqualFold(req.URL.Host, rt.host) {
		return nil, fmt.Errorf("%w: SearXNG transport refused off-host request", search.ErrGatewayDenied)
	}
	return rt.base.RoundTrip(req)
}

// newSearXNGClient builds an HTTP client bound exclusively to the validated
// admin-configured SearXNG scheme and host:port with redirects disabled.
func newSearXNGClient(rawURL string, roots *x509.CertPool, dialTracker *dialFailureTracker) (*http.Client, func(), error) {
	endpoint, err := search.SearXNGEndpoint(rawURL)
	if err != nil {
		return nil, nil, err
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, nil, err
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	wantAddr := net.JoinHostPort(strings.ToLower(u.Hostname()), port)
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if !strings.EqualFold(addr, wantAddr) {
				return nil, fmt.Errorf("%w: SearXNG transport refused dial to %s", search.ErrGatewayDenied, addr)
			}
			conn, dialErr := dialer.DialContext(ctx, network, wantAddr)
			if dialErr != nil && dialTracker != nil {
				dialTracker.count.Add(1)
			}
			return conn, dialErr
		},
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    roots,
		},
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 35 * time.Second,
		IdleConnTimeout:       30 * time.Second,
	}
	client := &http.Client{
		Transport: &pinnedSearXNGRoundTripper{
			scheme: u.Scheme,
			host:   u.Host,
			base:   tr,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return client, tr.CloseIdleConnections, nil
}

// openSearchChain opens ONE multi-endpoint HTTPS-only SSRF-pinned egress.Gateway
// scoped strictly to the fixed provider endpoints needed by opts, then wires
// the native Go providers and fallback chain on top of that single gateway.
// Search result URLs never become network permissions; redirects and DNS are
// rechecked on every dial.
func openSearchChain(opts WebSearchOpts, roots *x509.CertPool, probe bool) (*search.Chain, func(), error) {
	backend, deepseekURL, endpoints, err := searchEndpoints(opts, probe)
	if err != nil {
		return nil, nil, err
	}

	dialTracker := &dialFailureTracker{}
	var closers []func()
	closeAll := func() {
		for _, fn := range closers {
			if fn != nil {
				fn()
			}
		}
	}

	var sxClient *http.Client
	if backend == "searxng" {
		var sxClose func()
		sxClient, sxClose, err = newSearXNGClient(opts.SearXNGURL, roots, dialTracker)
		if err != nil {
			return nil, nil, err
		}
		closers = append(closers, sxClose)
	}

	var client *http.Client
	if len(endpoints) > 0 {
		var policyLines []string
		for _, ep := range endpoints {
			policyLines = append(policyLines, "allow "+ep)
		}
		policy, err := scope.Compile(strings.Join(policyLines, "\n"))
		if err != nil {
			closeAll()
			return nil, nil, err
		}

		baseDial, err := egress.FixedDialer(opts.Proxy, strings.TrimSpace(opts.Proxy) == "")
		if err != nil {
			closeAll()
			return nil, nil, err
		}
		dial := func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, dialErr := baseDial(ctx, network, address)
			if dialErr != nil {
				dialTracker.count.Add(1)
			}
			return conn, dialErr
		}

		gateway, err := egress.New(egress.Options{
			Policy: func(context.Context) (*scope.Policy, error) { return policy, nil },
			Dial:   dial,
			Roots:  roots,
		})
		if err != nil {
			closeAll()
			return nil, nil, err
		}

		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			_ = gateway.Close()
			closeAll()
			return nil, nil, err
		}

		// Scope checks host, port and path, but a redirect can downgrade on the same port.
		httpsOnly := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodConnect {
				http.Error(w, "search requires HTTPS", http.StatusForbidden)
				return
			}
			gateway.ServeHTTP(w, r)
		})
		server := &http.Server{
			Handler:           httpsOnly,
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       30 * time.Second,
			MaxHeaderBytes:    64 << 10,
		}

		clientRoots := x509.NewCertPool()
		if !clientRoots.AppendCertsFromPEM(gateway.RootPEM()) {
			_ = server.Close()
			_ = listener.Close()
			_ = gateway.Close()
			closeAll()
			return nil, nil, errors.New("invalid search gateway CA")
		}

		proxyURL, err := url.Parse("http://" + listener.Addr().String())
		if err != nil {
			_ = server.Close()
			_ = listener.Close()
			_ = gateway.Close()
			closeAll()
			return nil, nil, err
		}

		transport := &http.Transport{
			Proxy: http.ProxyURL(proxyURL),
			TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS12,
				RootCAs:    clientRoots,
			},
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 35 * time.Second,
			IdleConnTimeout:       30 * time.Second,
		}
		client = &http.Client{
			Transport: transport,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 {
					return fmt.Errorf("%w: too many redirects", search.ErrGatewayDenied)
				}
				if req.URL.Scheme != "https" {
					return fmt.Errorf("%w: redirect downgraded to non-HTTPS", search.ErrGatewayDenied)
				}
				if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
					req.Header.Del("Authorization")
					req.Header.Del("X-Api-Key")
					req.Header.Del("X-Subscription-Token")
				}
				return nil
			},
		}

		closers = append(closers, func() {
			transport.CloseIdleConnections()
			_ = server.Close()
			_ = listener.Close()
			_ = gateway.Close()
		})

		go func() { _ = server.Serve(listener) }()
	}

	var cooldowns *search.CooldownTracker
	var cache *search.Cache
	if !probe {
		cooldowns = search.DefaultCooldowns
		cache = search.NewCache(256, 5*time.Minute, nil)
	}

	var ddg search.Provider
	if client != nil {
		ddg = &search.DDGProvider{Client: client, DialFailures: dialTracker}
	}
	var public *search.PublicMetaProvider
	if client != nil && (!probe || backend == "public") {
		public = search.NewPublicMetaProvider(client, dialTracker, cooldowns)
	}

	var primary search.Provider
	switch backend {
	case "brave-free":
		primary = &search.BraveProvider{Client: client, APIKey: strings.TrimSpace(opts.BraveKey), DialFailures: dialTracker}
	case "tavily":
		primary = &search.TavilyProvider{Client: client, APIKey: strings.TrimSpace(opts.TavilyKey), DialFailures: dialTracker}
	case "deepseek":
		primary = &search.DeepSeekProvider{
			Client:       client,
			APIKey:       strings.TrimSpace(opts.DeepSeekAPIKey),
			Model:        strings.TrimSpace(opts.DeepSeekModel),
			Endpoint:     deepseekURL,
			DialFailures: dialTracker,
		}
	case "searxng":
		primary = &search.SearXNGProvider{
			Client:       sxClient,
			BaseURL:      strings.TrimSpace(opts.SearXNGURL),
			DialFailures: dialTracker,
		}
	}

	chain := search.NewChain(search.ChainConfig{
		Backend:   backend,
		Primary:   primary,
		DDG:       ddg,
		Public:    public,
		Cooldowns: cooldowns,
		Cache:     cache,
		Secrets:   searchSecrets(opts),
	})
	return chain, closeAll, nil
}

const maxSearchOutputBytes = 50000

// formatSearchResponse renders search results in clean OMP style: numbered
// entries with title, exact URL, published date (when available), concise
// snippet, and an engine/fallback/relaxation Notes header.
func formatSearchResponse(resp SearchResponse) string {
	var b strings.Builder

	providerLabel := resp.UsedProvider
	if providerLabel == "" {
		providerLabel = resp.Backend
	}
	if len(resp.EnginesUsed) > 0 && providerLabel == "public" {
		providerLabel = fmt.Sprintf("public [%s]", strings.Join(resp.EnginesUsed, ", "))
	}

	resultWord := "results"
	if len(resp.Results) == 1 {
		resultWord = "result"
	}
	fmt.Fprintf(&b, "Search results for %q (provider: %s, %d %s", resp.Query, providerLabel, len(resp.Results), resultWord)
	if resp.Cached {
		b.WriteString(", cached")
	}
	b.WriteString(")\n")

	if len(resp.Notes) > 0 {
		b.WriteString("Notes:\n")
		for _, n := range resp.Notes {
			if strings.TrimSpace(n) != "" {
				fmt.Fprintf(&b, "- %s\n", strings.TrimSpace(n))
			}
		}
	}

	if len(resp.Results) == 0 {
		b.WriteString("\nNo results matched the query.")
		return b.String()
	}

	for i, r := range resp.Results {
		b.WriteByte('\n')
		title := strings.TrimSpace(r.Title)
		if title == "" {
			title = r.URL
		}
		fmt.Fprintf(&b, "%d. %s\n", i+1, title)
		fmt.Fprintf(&b, "   URL: %s\n", r.URL)
		if r.Published != "" {
			fmt.Fprintf(&b, "   Published: %s\n", r.Published)
		}
		if snip := strings.TrimSpace(r.Snippet); snip != "" {
			if len(snip) > 360 {
				snip = strings.TrimSpace(snip[:360]) + "..."
			}
			fmt.Fprintf(&b, "   %s\n", snip)
		}
	}

	out := strings.TrimRight(b.String(), "\n")
	if len(out) > maxSearchOutputBytes {
		out = out[:maxSearchOutputBytes] + "\n...[truncated]"
	}
	return out
}
