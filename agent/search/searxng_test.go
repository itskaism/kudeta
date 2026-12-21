// SPDX-License-Identifier: AGPL-3.0-or-later

package search

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSearXNGEndpointValidation(t *testing.T) {
	valid := map[string]string{
		"http://127.0.0.1:8888":                "http://127.0.0.1:8888/search",
		"http://searxng:8080/":                 "http://searxng:8080/search",
		"https://search.internal.local/searx":  "https://search.internal.local/searx/search",
		"http://127.0.0.1:8888/search":         "http://127.0.0.1:8888/search",
		"https://search.example.com/search/":   "https://search.example.com/search",
	}
	for in, want := range valid {
		got, err := SearXNGEndpoint(in)
		if err != nil || got != want {
			t.Errorf("SearXNGEndpoint(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}

	invalid := []string{
		"",
		"   ",
		"ftp://searxng:8080",
		"javascript:alert(1)",
		"http:///search",
		"http://user:pass@127.0.0.1:8888",
		"http://127.0.0.1:8888/search?format=json",
		"http://127.0.0.1:8888/#frag",
		"not-a-url",
	}
	for _, in := range invalid {
		if got, err := SearXNGEndpoint(in); err == nil {
			t.Errorf("SearXNGEndpoint(%q) unexpectedly succeeded with %q", in, got)
		}
	}
}

func TestSearXNGProviderSearchAndRecency(t *testing.T) {
	var seenPath, seenFormat, seenQuery, seenTimeRange string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenFormat = r.URL.Query().Get("format")
		seenQuery = r.URL.Query().Get("q")
		seenTimeRange = r.URL.Query().Get("time_range")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"results": [
				{
					"title": "<b>Go</b> Security Advisory",
					"url": "https://go.dev/security",
					"content": "Official <em>security</em> policy and advisories.",
					"publishedDate": "2026-06-12T10:00:00Z"
				},
				{
					"title": "Duplicate Hit",
					"url": "https://go.dev/security",
					"content": "Should be deduplicated"
				},
				{
					"title": "Unsafe Scheme",
					"url": "javascript:alert(1)",
					"content": "Must be skipped"
				},
				{
					"title": "Fallback Snippet Field",
					"url": "https://example.org/advisory",
					"snippet": "Parsed from snippet field",
					"pubdate": "2026-06-01"
				}
			]
		}`)
	}))
	defer srv.Close()

	p := &SearXNGProvider{Client: srv.Client(), BaseURL: srv.URL}
	res, err := p.Search(context.Background(), ParseQuery("golang site:go.dev", RecencyWeek), 5)
	if err != nil {
		t.Fatalf("SearXNG Search failed: %v", err)
	}
	if seenPath != "/search" || seenFormat != "json" || seenTimeRange != "week" || !strings.Contains(seenQuery, "site:go.dev") {
		t.Fatalf("unexpected query params: path=%q format=%q time_range=%q q=%q", seenPath, seenFormat, seenTimeRange, seenQuery)
	}
	if len(res) != 2 {
		t.Fatalf("expected 2 cleaned results, got %d: %+v", len(res), res)
	}
	if res[0].Title != "Go Security Advisory" || res[0].Snippet != "Official security policy and advisories." || res[0].Published != "2026-06-12" || res[0].Engine != "searxng" {
		t.Fatalf("unexpected result[0]: %+v", res[0])
	}
	if res[1].URL != "https://example.org/advisory" || res[1].Snippet != "Parsed from snippet field" || res[1].Published != "2026-06-01" {
		t.Fatalf("unexpected result[1]: %+v", res[1])
	}
}

func TestSearXNGProviderErrorHandling(t *testing.T) {
	t.Run("rejects redirects without following", func(t *testing.T) {
		var outsideHits atomic.Int32
		outside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			outsideHits.Add(1)
			fmt.Fprint(w, `{"results":[{"title":"Escaped","url":"https://evil.example/"}]}`)
		}))
		defer outside.Close()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, outside.URL+"/search?format=json", http.StatusFound)
		}))
		defer srv.Close()

		client := srv.Client()
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

		p := &SearXNGProvider{Client: client, BaseURL: srv.URL}
		_, err := p.Search(context.Background(), ParseQuery("test", RecencyNone), 3)
		if !errors.Is(err, ErrGatewayDenied) {
			t.Fatalf("expected ErrGatewayDenied on redirect, got %v", err)
		}
		if outsideHits.Load() != 0 {
			t.Fatalf("redirect target was contacted %d time(s)", outsideHits.Load())
		}
	})

	t.Run("classifies 403, 500, and non-JSON responses", func(t *testing.T) {
		var mode atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch mode.Load() {
			case 403:
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, "JSON format disabled")
			case 500:
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, "upstream crash")
			default:
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, "<html>not json</html>")
			}
		}))
		defer srv.Close()

		p := &SearXNGProvider{Client: srv.Client(), BaseURL: srv.URL}

		mode.Store(403)
		_, err := p.Search(context.Background(), ParseQuery("test", RecencyNone), 3)
		if !errors.Is(err, ErrAuth) || CanFallbackError(err) {
			t.Fatalf("expected non-fallback ErrAuth for 403, got %v", err)
		}

		mode.Store(500)
		_, err = p.Search(context.Background(), ParseQuery("test", RecencyNone), 3)
		if !errors.Is(err, ErrUpstream5xx) || !CanFallbackError(err) {
			t.Fatalf("expected fallback-eligible ErrUpstream5xx for 500, got %v", err)
		}

		mode.Store(200)
		_, err = p.Search(context.Background(), ParseQuery("test", RecencyNone), 3)
		if err == nil || !strings.Contains(err.Error(), "SearXNG JSON") {
			t.Fatalf("expected JSON parse diagnostic, got %v", err)
		}
	})
}

func TestChainSearXNGPrimaryFallbackAndProbe(t *testing.T) {
	sxStub := &stubProvider{
		name: "searxng",
		fn: func(ctx context.Context, q StructuredQuery, limit int) ([]Result, error) {
			return []Result{{Title: "Self-hosted Hit", URL: "https://example.org/sx", Snippet: "From SearXNG", Engine: "searxng"}}, nil
		},
	}
	pubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<html><body><ul class="results-standard"><li><a class="title" href="https://example.org/pub">Public Fallback</a><p class="s">Fallback snippet</p></li></ul></body></html>`)
	}))
	defer pubSrv.Close()

	pub := &PublicMetaProvider{
		Engines: []PublicEngine{{Provider: &MojeekProvider{Client: pubSrv.Client(), Endpoint: pubSrv.URL}, Weight: 1.0}},
	}
	chain := NewChain(ChainConfig{
		Backend: "searxng",
		Primary: sxStub,
		Public:  pub,
	})

	// Primary healthy -> answered by searxng.
	resp, err := chain.Search(context.Background(), Request{Query: "golang", Limit: 3})
	if err != nil || resp.UsedProvider != "searxng" || len(resp.Results) != 1 || resp.Results[0].Title != "Self-hosted Hit" {
		t.Fatalf("searxng primary search = %+v, err=%v", resp, err)
	}

	// Primary 5xx -> Search falls back to public, Probe reports failure directly.
	sxStub.fn = func(ctx context.Context, q StructuredQuery, limit int) ([]Result, error) {
		return nil, &ProviderError{Provider: "searxng", Kind: ErrKindUpstream5xx, StatusCode: 502, Message: "HTTP 502 upstream server error"}
	}
	resp, err = chain.Search(context.Background(), Request{Query: "golang", Limit: 3, NoCache: true})
	if err != nil || resp.UsedProvider != "public" || resp.FallbackFrom != "searxng" || len(resp.Results) != 1 {
		t.Fatalf("expected public fallback on searxng 502, got %+v err=%v", resp, err)
	}
	if _, err := chain.Probe(context.Background(), Request{Query: "golang", Limit: 3}); !errors.Is(err, ErrUpstream5xx) {
		t.Fatalf("expected Probe to surface searxng 502 directly, got %v", err)
	}
}
