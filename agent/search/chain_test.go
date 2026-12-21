// SPDX-License-Identifier: AGPL-3.0-or-later

package search

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type stubProvider struct {
	name    string
	calls   atomic.Int32
	fn      func(ctx context.Context, q StructuredQuery, limit int) ([]Result, error)
}

func (s *stubProvider) Name() string { return s.name }
func (s *stubProvider) Search(ctx context.Context, q StructuredQuery, limit int) ([]Result, error) {
	s.calls.Add(1)
	return s.fn(ctx, q, limit)
}

func TestDDGBotWallDetectionAndPagination(t *testing.T) {
	t.Run("http 200 anomaly-modal detected as ErrRateLimited", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<html><body><div class="anomaly-modal__modal"><script src="/anomaly.js?cc=bot"></script>Unfortunately, bots use DuckDuckGo too.</div></body></html>`)
		}))
		defer srv.Close()

		p := &DDGProvider{Client: srv.Client(), Endpoint: srv.URL}
		_, err := p.Search(context.Background(), ParseQuery("golang", RecencyNone), 5)
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("expected ErrRateLimited on anomaly-modal HTTP 200, got %v", err)
		}
	})

	t.Run("parses uddg redirects, skips ads, and paginates page 2", func(t *testing.T) {
		var pageHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			n := pageHits.Add(1)
			w.Header().Set("Content-Type", "text/html")
			if n == 1 {
				if !strings.Contains(string(body), "df=w") {
					t.Errorf("expected df=w on page 1 form, got %q", string(body))
				}
				fmt.Fprint(w, `<html><body>
				<div class="result result--ad"><a class="result__a" href="https://duckduckgo.com/y.js?ad=1">Sponsored Ad</a><a class="result__snippet">Buy now</a></div>
				<div class="result"><a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgo.dev%2Fdoc%2F&amp;rut=1">Go Docs</a><a class="result__snippet">Official docs</a><span class="result__timestamp">2026-05-01</span></div>
				<div class="result"><a class="result__a" href="/l/?uddg=https%3A%2F%2Fpkg.go.dev%2Fstd">Go Stdlib</a><a class="result__snippet">Standard library</a></div>
				<div class="nav-link"><form action="/html/" method="post"><input type="hidden" name="q" value="golang"><input type="hidden" name="s" value="30"><input type="submit" value="Next"></form></div>
				</body></html>`)
				return
			}
			if !strings.Contains(string(body), "s=30") {
				t.Errorf("expected continuation param s=30 on page 2, got %q", string(body))
			}
			fmt.Fprint(w, `<html><body>
			<div class="result"><a class="result__a" href="https://go.dev/blog/">Go Blog</a><a class="result__snippet">Engineering blog</a></div>
			</body></html>`)
		}))
		defer srv.Close()

		p := &DDGProvider{Client: srv.Client(), Endpoint: srv.URL, MaxPages: 3}
		results, err := p.Search(context.Background(), ParseQuery("golang", RecencyWeek), 3)
		if err != nil {
			t.Fatalf("DDG Search failed: %v", err)
		}
		if pageHits.Load() != 2 {
			t.Fatalf("expected 2 pages fetched, got %d", pageHits.Load())
		}
		if len(results) != 3 {
			t.Fatalf("expected 3 results across 2 pages, got %d: %+v", len(results), results)
		}
		if results[0].URL != "https://go.dev/doc/" || results[0].Published != "2026-05-01" {
			t.Fatalf("result[0] = %+v", results[0])
		}
		if results[1].URL != "https://pkg.go.dev/std" || results[2].URL != "https://go.dev/blog/" {
			t.Fatalf("unexpected paginated results: %+v", results)
		}
	})
}

func TestPublicMetaSearchParsersDedupConsensusAndDeadlines(t *testing.T) {
	spSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<html><body>
		<div class="w-gl__result"><a class="w-gl__result-title" href="https://www.example.com/shared/?utm_source=sp">Shared Result From Startpage</a><p class="w-gl__description">Detailed shared snippet</p></div>
		<div class="w-gl__result"><a class="w-gl__result-title" href="https://startpage-only.example.org/a">Startpage Only</a><p class="w-gl__description">SP snippet</p></div>
		</body></html>`)
	}))
	defer spSrv.Close()

	mjSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<html><body><ul class="results-standard">
		<li><a class="title" href="https://mojeek-top.example.org/">Mojeek Top</a><p class="s">First on Mojeek</p></li>
		<li><a class="title" href="http://example.com/shared">Shared</a><p class="s">Short</p></li>
		</ul></body></html>`)
	}))
	defer mjSrv.Close()

	hnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("numericFilters") == "" {
			t.Errorf("expected numericFilters for recency query")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"hits":[{"objectID":"123","title":"Shared HN Thread","url":"https://example.com/shared/","created_at":"2026-06-10T10:00:00Z","points":420,"num_comments":99}]}`)
	}))
	defer hnSrv.Close()

	slowEng := &stubProvider{
		name: "slow",
		fn: func(ctx context.Context, _ StructuredQuery, _ int) ([]Result, error) {
			select {
			case <-time.After(3 * time.Second):
				return []Result{{Title: "Too Late", URL: "https://late.example.org/"}}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}

	meta := &PublicMetaProvider{
		Engines: []PublicEngine{
			{Provider: &StartpageProvider{Client: spSrv.Client(), Endpoint: spSrv.URL}, Weight: 1.0},
			{Provider: &MojeekProvider{Client: mjSrv.Client(), Endpoint: mjSrv.URL}, Weight: 0.9},
			{Provider: &HNAlgoliaProvider{Client: hnSrv.Client(), Endpoint: hnSrv.URL}, Weight: 0.65},
			{Provider: slowEng, Weight: 1.0},
		},
		SoftDeadline: 120 * time.Millisecond,
		HardDeadline: 2 * time.Second,
	}

	start := time.Now()
	results, engines, _, err := meta.SearchDetailed(context.Background(), ParseQuery("security", RecencyMonth), 5, nil)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("SearchDetailed failed: %v", err)
	}
	if elapsed > time.Second {
		t.Fatalf("soft deadline did not return early: elapsed=%v", elapsed)
	}
	if len(engines) < 3 {
		t.Fatalf("expected 3 fast engines, got %v", engines)
	}
	if len(results) != 3 {
		t.Fatalf("expected 3 deduplicated results, got %d: %+v", len(results), results)
	}
	// The URL appearing across all 3 engines MUST rank #1 with HTTPS URL and richest metadata.
	if results[0].URL != "https://www.example.com/shared/?utm_source=sp" && results[0].URL != "https://example.com/shared/" {
		t.Fatalf("expected cross-engine consensus hit at rank 1, got %+v", results[0])
	}
	if len(results[0].Sources) != 3 {
		t.Fatalf("expected 3 sources on consensus result, got %v", results[0].Sources)
	}
	if results[0].Published != "2026-06-10" {
		t.Fatalf("expected merged published date from HN, got %q", results[0].Published)
	}
}

func TestKeyedProvidersAndSanitization(t *testing.T) {
	t.Run("brave sends freshness and handles 401/429 cleanly", func(t *testing.T) {
		var status atomic.Int32
		status.Store(http.StatusOK)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Subscription-Token") != "BSA-secret-token-1234567890" {
				w.WriteHeader(http.StatusUnauthorized)
				fmt.Fprint(w, "bad token BSA-secret-token-1234567890")
				return
			}
			if status.Load() != http.StatusOK {
				w.WriteHeader(int(status.Load()))
				fmt.Fprint(w, "upstream raw error secret")
				return
			}
			if r.URL.Query().Get("freshness") != "pd" {
				t.Errorf("freshness = %q, want pd", r.URL.Query().Get("freshness"))
			}
			fmt.Fprint(w, `{"web":{"results":[{"title":"Brave Hit","url":"https://example.org/brave","description":"Snippet","page_age":"2026-06-14T00:00:00Z"}]}}`)
		}))
		defer srv.Close()

		p := &BraveProvider{Client: srv.Client(), APIKey: "BSA-secret-token-1234567890", Endpoint: srv.URL}
		res, err := p.Search(context.Background(), ParseQuery("test", RecencyDay), 5)
		if err != nil || len(res) != 1 || res[0].Title != "Brave Hit" || res[0].Published != "2026-06-14" {
			t.Fatalf("brave search = %+v, err=%v", res, err)
		}

		status.Store(http.StatusTooManyRequests)
		_, err = p.Search(context.Background(), ParseQuery("test", RecencyDay), 5)
		if !errors.Is(err, ErrRateLimited) || strings.Contains(err.Error(), "upstream raw error") {
			t.Fatalf("expected sanitized ErrRateLimited, got %v", err)
		}

		p.APIKey = "wrong-key"
		_, err = p.Search(context.Background(), ParseQuery("test", RecencyDay), 5)
		if !errors.Is(err, ErrAuth) || CanFallbackError(err) || strings.Contains(err.Error(), "BSA-secret") {
			t.Fatalf("expected non-fallback sanitized ErrAuth, got %v", err)
		}
	})

	t.Run("tavily sends time_range and parses published_date", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(raw), `"time_range":"month"`) {
				t.Errorf("missing time_range in payload: %s", string(raw))
			}
			fmt.Fprint(w, `{"results":[{"title":"Tavily Hit","url":"https://example.org/tavily","content":"Summary","published_date":"2026-06-01"}]}`)
		}))
		defer srv.Close()

		p := &TavilyProvider{Client: srv.Client(), APIKey: "test-tavily-fixture", Endpoint: srv.URL}
		res, err := p.Search(context.Background(), ParseQuery("test", RecencyMonth), 5)
		if err != nil || len(res) != 1 || res[0].Published != "2026-06-01" {
			t.Fatalf("tavily search = %+v, err=%v", res, err)
		}
	})

	t.Run("sanitize diagnostic scrubs keys, bearer tokens, and proxy creds", func(t *testing.T) {
		raw := "failed dialing http://alice:superpass@proxy.local:8080 with Bearer eyJhbGciOiJIUzI1NiJ9.abc and api_key=mysecretkey99 and tvly-abcdef123456"
		clean := SanitizeDiagnostic(raw, "mysecretkey99", "superpass")
		for _, forbidden := range []string{"superpass", "eyJhbGciOiJIUzI1NiJ9", "mysecretkey99", "tvly-abcdef123456"} {
			if strings.Contains(clean, forbidden) {
				t.Fatalf("secret %q leaked in sanitized output: %s", forbidden, clean)
			}
		}
	})
}

func TestChainFallbackCooldownCacheAndProbe(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	t.Run("keyed 429 records 5m cooldown and falls back to public meta-search", func(t *testing.T) {
		var failPrimary atomic.Bool
		failPrimary.Store(true)
		brave := &stubProvider{
			name: "brave-free",
			fn: func(ctx context.Context, q StructuredQuery, limit int) ([]Result, error) {
				if failPrimary.Load() {
					return nil, &ProviderError{Provider: "brave-free", Kind: ErrKindRateLimited, StatusCode: 429, Message: "HTTP 429 rate-limited"}
				}
				return []Result{{Title: "Brave Back", URL: "https://example.org/brave-back", Engine: "brave-free"}}, nil
			},
		}
		sp := &stubProvider{
			name: "startpage",
			fn: func(ctx context.Context, q StructuredQuery, limit int) ([]Result, error) {
				return []Result{{Title: "Public Fallback", URL: "https://example.org/fallback", Engine: "startpage"}}, nil
			},
		}

		cooldowns := NewCooldownTracker(5*time.Minute, clock)
		cache := NewCache(256, 5*time.Minute, clock)
		chain := NewChain(ChainConfig{
			Backend:   "brave-free",
			Primary:   brave,
			Public:    &PublicMetaProvider{Engines: []PublicEngine{{Provider: sp, Weight: 1.0}}, Cooldowns: cooldowns},
			Cooldowns: cooldowns,
			Cache:     cache,
			Now:       clock,
		})

		// First call: primary 429 -> falls back to public & records cooldown.
		resp1, err := chain.Search(context.Background(), Request{Query: "query one", Limit: 5})
		if err != nil {
			t.Fatalf("first search failed: %v", err)
		}
		if resp1.UsedProvider != "public" || resp1.FallbackFrom != "brave-free" {
			t.Fatalf("unexpected fallback metadata: %+v", resp1)
		}
		if len(resp1.Notes) == 0 || !strings.Contains(resp1.Notes[0], "answered by public meta-search after brave-free failed") {
			t.Fatalf("expected transparent fallback note, got %v", resp1.Notes)
		}
		if brave.calls.Load() != 1 {
			t.Fatalf("expected 1 primary call, got %d", brave.calls.Load())
		}

		// Second call with DIFFERENT query during 5-min cooldown skips primary completely!
		failPrimary.Store(false)
		resp2, err := chain.Search(context.Background(), Request{Query: "query two", Limit: 5})
		if err != nil {
			t.Fatalf("second search failed: %v", err)
		}
		if resp2.UsedProvider != "public" || brave.calls.Load() != 1 {
			t.Fatalf("expected primary skipped during cooldown: calls=%d used=%s", brave.calls.Load(), resp2.UsedProvider)
		}

		// Identical query hits short-TTL cache without calling any engine!
		spBefore := sp.calls.Load()
		respCached, err := chain.Search(context.Background(), Request{Query: "query two", Limit: 5})
		if err != nil || !respCached.Cached || sp.calls.Load() != spBefore {
			t.Fatalf("expected cache hit: cached=%v spCalls=%d->%d err=%v", respCached.Cached, spBefore, sp.calls.Load(), err)
		}

		// After 5m+1s cooldown expires, primary is called again and succeeds.
		advance(5*time.Minute + time.Second)
		resp3, err := chain.Search(context.Background(), Request{Query: "query three", Limit: 5})
		if err != nil {
			t.Fatalf("post-cooldown search failed: %v", err)
		}
		if resp3.UsedProvider != "brave-free" || brave.calls.Load() != 2 {
			t.Fatalf("expected primary recovered after cooldown: used=%s calls=%d", resp3.UsedProvider, brave.calls.Load())
		}
	})

	t.Run("ddgs bot-wall fails over immediately to remaining public engines", func(t *testing.T) {
		ddg := &stubProvider{
			name: "ddgs",
			fn: func(ctx context.Context, q StructuredQuery, limit int) ([]Result, error) {
				return nil, &ProviderError{Provider: "ddgs", Kind: ErrKindRateLimited, StatusCode: 429, Message: "HTTP 429 rate-limited (DuckDuckGo bot challenge / anomaly-modal)"}
			},
		}
		mojeek := &stubProvider{
			name: "mojeek",
			fn: func(ctx context.Context, q StructuredQuery, limit int) ([]Result, error) {
				return []Result{{Title: "Mojeek Hit", URL: "https://example.org/mojeek", Engine: "mojeek"}}, nil
			},
		}
		cooldowns := NewCooldownTracker(5*time.Minute, clock)
		chain := NewChain(ChainConfig{
			Backend:   "ddgs",
			DDG:       ddg,
			Public:    &PublicMetaProvider{Engines: []PublicEngine{{Provider: ddg, Weight: 1.0, Primary: true}, {Provider: mojeek, Weight: 1.0}}, Cooldowns: cooldowns},
			Cooldowns: cooldowns,
			Now:       clock,
		})

		resp, err := chain.Search(context.Background(), Request{Query: "cve research", Limit: 5})
		if err != nil {
			t.Fatalf("expected ddgs failover to succeed, got %v", err)
		}
		if resp.UsedProvider != "public" || len(resp.Results) != 1 || resp.Results[0].Title != "Mojeek Hit" {
			t.Fatalf("unexpected failover response: %+v", resp)
		}
		if ddg.calls.Load() != 1 {
			t.Fatalf("ddgs should not be re-called inside public failover: calls=%d", ddg.calls.Load())
		}

		// Probe mode on ddgs reports DDG bot-wall honestly instead of hiding it.
		_, probeErr := chain.Probe(context.Background(), Request{Query: "test", Limit: 3})
		if probeErr == nil || !strings.Contains(probeErr.Error(), "429") || !strings.Contains(probeErr.Error(), "fail over") {
			t.Fatalf("expected honest DDG bot-wall probe diagnostic, got %v", probeErr)
		}
	})

	t.Run("keyed 401 auth error does not fallback in search or probe", func(t *testing.T) {
		brave := &stubProvider{
			name: "brave-free",
			fn: func(ctx context.Context, q StructuredQuery, limit int) ([]Result, error) {
				return nil, &ProviderError{Provider: "brave-free", Kind: ErrKindAuth, StatusCode: 401, Message: "HTTP 401 authentication or access rejected"}
			},
		}
		sp := &stubProvider{
			name: "startpage",
			fn: func(ctx context.Context, q StructuredQuery, limit int) ([]Result, error) {
				return []Result{{Title: "Should Not Run", URL: "https://example.org/no"}}, nil
			},
		}
		chain := NewChain(ChainConfig{
			Backend: "brave-free",
			Primary: brave,
			Public:  &PublicMetaProvider{Engines: []PublicEngine{{Provider: sp, Weight: 1.0}}},
		})
		if _, err := chain.Search(context.Background(), Request{Query: "test", Limit: 3}); !errors.Is(err, ErrAuth) {
			t.Fatalf("expected ErrAuth on search, got %v", err)
		}
		if _, err := chain.Probe(context.Background(), Request{Query: "test", Limit: 3}); !errors.Is(err, ErrAuth) {
			t.Fatalf("expected ErrAuth on probe, got %v", err)
		}
		if sp.calls.Load() != 0 {
			t.Fatalf("public fallback must not run on 401 auth error: calls=%d", sp.calls.Load())
		}
	})
}

func TestCacheBoundsExpiryAndConcurrency(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	c := NewCache(256, 5*time.Minute, clock)
	for i := 0; i < 300; i++ {
		c.Set(fmt.Sprintf("k-%d", i), Response{Query: fmt.Sprintf("q-%d", i), Results: []Result{{Title: "T", URL: "https://example.org"}}})
	}
	if c.Len() != 256 {
		t.Fatalf("cache Len = %d, want bounded 256", c.Len())
	}
	if _, ok := c.Get("k-0"); ok {
		t.Fatal("expected oldest entry evicted")
	}
	if _, ok := c.Get("k-299"); !ok {
		t.Fatal("expected newest entry retained")
	}

	// Concurrent reads/writes under -race.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				key := fmt.Sprintf("race-%d-%d", id, i%10)
				c.Set(key, Response{Query: key, Results: []Result{{Title: "R", URL: "https://example.org/r"}}})
				_, _ = c.Get(key)
			}
		}(g)
	}
	wg.Wait()

	// Expire after 5m.
	mu.Lock()
	now = now.Add(5*time.Minute + time.Second)
	mu.Unlock()
	if _, ok := c.Get("k-299"); ok {
		t.Fatal("expected cache entry expired after TTL")
	}
}
