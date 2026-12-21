// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
)

func TestSettingsTestWebSearchProxyAndSearXNGFallback(t *testing.T) {
	prevProbe := probeWebSearchFn
	t.Cleanup(func() { probeWebSearchFn = prevProbe })

	var captured agent.WebSearchOpts
	probeWebSearchFn = func(_ context.Context, opts agent.WebSearchOpts, _ string, _ int) (agent.SearchResponse, error) {
		captured = opts
		return agent.SearchResponse{
			Backend:      opts.Backend,
			UsedProvider: opts.Backend,
			Results:      []agent.SearchResult{{Title: "Hit", URL: "https://example.org/"}},
		}, nil
	}

	s := &Server{
		m: &Manager{
			webSearchBackend: "ddgs",
			webSearchProxy:   "http://127.0.0.1:8118",
		},
	}

	// Empty body {} falls back to the stored proxy.
	rec := httptest.NewRecorder()
	s.testWebSearch(rec, httptest.NewRequest(http.MethodPost, "/api/settings/web-search/test", strings.NewReader(`{}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("empty body status=%d body=%s", rec.Code, rec.Body.String())
	}
	if captured.Proxy != "http://127.0.0.1:8118" {
		t.Fatalf("empty body proxy=%q, want stored proxy http://127.0.0.1:8118", captured.Proxy)
	}

	// Explicit empty string overrides to direct ("").
	captured = agent.WebSearchOpts{}
	rec = httptest.NewRecorder()
	s.testWebSearch(rec, httptest.NewRequest(http.MethodPost, "/api/settings/web-search/test", strings.NewReader(`{"web_search_proxy":""}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("explicit empty proxy status=%d body=%s", rec.Code, rec.Body.String())
	}
	if captured.Proxy != "" {
		t.Fatalf("explicit empty proxy got %q, want empty string", captured.Proxy)
	}

	// Explicit proxy overrides stored proxy.
	captured = agent.WebSearchOpts{}
	rec = httptest.NewRecorder()
	s.testWebSearch(rec, httptest.NewRequest(http.MethodPost, "/api/settings/web-search/test", strings.NewReader(`{"web_search_proxy":"socks5://127.0.0.1:1080"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("override proxy status=%d body=%s", rec.Code, rec.Body.String())
	}
	if captured.Proxy != "socks5://127.0.0.1:1080" {
		t.Fatalf("override proxy got %q, want socks5://127.0.0.1:1080", captured.Proxy)
	}

	// Explicit searxng URL in test body reaches ProbeWebSearch end-to-end.
	probeWebSearchFn = agent.ProbeWebSearch
	sxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" || r.URL.Query().Get("format") != "json" {
			http.Error(w, "bad path", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"results":[{"title":"Local SearXNG","url":"https://example.org/sx","content":"Local hit"}]}`)
	}))
	defer sxSrv.Close()

	rec = httptest.NewRecorder()
	body := fmt.Sprintf(`{"web_search_backend":"searxng","web_search_searxng_url":%q}`, sxSrv.URL)
	s.testWebSearch(rec, httptest.NewRequest(http.MethodPost, "/api/settings/web-search/test", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("live searxng test status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if ok, _ := out["ok"].(bool); !ok || out["backend"] != "searxng" {
		t.Fatalf("expected live searxng test ok=true, got %+v", out)
	}
}

func TestSettingsWebSearchSearXNGPersistenceAndValidation(t *testing.T) {
	dsn := os.Getenv("KUDETA_PG_DSN")
	if dsn == "" {
		t.Skip("KUDETA_PG_DSN unset")
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = pg.Close() })

	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM settings WHERE key IN ($1,$2,$3)`,
			settingWebSearchOn, settingWebSearchBackend, settingWebSearchSearXNGURL)
	})
	_, _ = pg.Exec(`DELETE FROM settings WHERE key IN ($1,$2,$3)`,
		settingWebSearchOn, settingWebSearchBackend, settingWebSearchSearXNGURL)

	mgr := &Manager{pg: pg, tasks: map[string]*Task{}}
	s := &Server{m: mgr, taskAgents: map[string]*taskAgentBundle{}}

	// Invalid SearXNG URL returns 400.
	rec := httptest.NewRecorder()
	s.putSettings(rec, httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{"web_search_searxng_url":"ftp://searxng:8080"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid searxng url status=%d, want 400 (body=%s)", rec.Code, rec.Body.String())
	}

	// Valid SearXNG URL + backend persists and appears in GET /api/settings and WebSearchOpts.
	rec = httptest.NewRecorder()
	s.putSettings(rec, httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{"web_search_enabled":true,"web_search_backend":"searxng","web_search_searxng_url":"http://127.0.0.1:8888/"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT searxng settings status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	s.getSettings(rec, httptest.NewRequest(http.MethodGet, "/api/settings", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET settings status=%d", rec.Code)
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["web_search_backend"] != "searxng" || payload["web_search_searxng_url"] != "http://127.0.0.1:8888" {
		t.Fatalf("unexpected settings payload: backend=%v url=%v", payload["web_search_backend"], payload["web_search_searxng_url"])
	}

	opts := mgr.WebSearchOpts()
	if !opts.Enabled || opts.Backend != "searxng" || opts.SearXNGURL != "http://127.0.0.1:8888" {
		t.Fatalf("unexpected WebSearchOpts: %+v", opts)
	}

	// Clearing SearXNG URL disables searxng WebSearchOpts cleanly.
	rec = httptest.NewRecorder()
	s.putSettings(rec, httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{"web_search_searxng_url":""}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("clear searxng url status=%d body=%s", rec.Code, rec.Body.String())
	}
	if opts := mgr.WebSearchOpts(); opts.Enabled {
		t.Fatalf("expected WebSearchOpts disabled when searxng URL cleared, got %+v", opts)
	}
}
