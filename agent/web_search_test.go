// SPDX-License-Identifier: AGPL-3.0-or-later
package agent

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/db"
)

func TestWebSearchAgentGatesAndProviderRedirect(t *testing.T) {
	var requests, escaped, connections atomic.Int32
	outside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		escaped.Add(1)
		fmt.Fprint(w, "OUTSIDE")
	}))
	defer outside.Close()
	provider := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "test-provider-key" {
			t.Errorf("unexpected provider request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "same-port-control") {
			http.Redirect(w, r, "http://"+r.Host+r.URL.Path, http.StatusTemporaryRedirect)
			return
		}
		if strings.Contains(string(body), "redirect-control") {
			http.Redirect(w, r, outside.URL, http.StatusTemporaryRedirect)
			return
		}
		if strings.Contains(string(body), "provider-error-control") {
			http.Error(w, "sensitive upstream detail: "+r.Header.Get("x-api-key"), http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"content_block_start\",\"content_block\":{\"type\":\"web_search_tool_result\",\"content\":[{\"type\":\"web_search_result\",\"title\":\"Verified reference\",\"url\":\"https://example.org/reference\"}]}}\n\n")
	}))
	provider.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	provider.StartTLS()
	defer provider.Close()
	roots := x509.NewCertPool()
	roots.AddCert(provider.Certificate())
	oldResolve, oldAugment := ToolResolve, ToolAugment
	ToolResolve, ToolAugment = nil, nil
	t.Cleanup(func() { ToolResolve, ToolAugment = oldResolve, oldAugment })
	for _, test := range []struct {
		name, query                           string
		enabled, deniedByCatalog, childDenial bool
		plaintext, untrustedCert              bool
		wantRequests                          int32
		wantError                             bool
	}{
		{name: "enabled", enabled: true, wantRequests: 1},
		{name: "agent-disabled", wantError: true},
		{name: "catalog-denied", enabled: true, deniedByCatalog: true, wantError: true},
		{name: "child-subset-denied", enabled: true, childDenial: true, wantError: true},
		{name: "keyed-http-denied", enabled: true, plaintext: true, wantError: true},
		{name: "untrusted-certificate-denied", enabled: true, untrustedCert: true, wantError: true},
		{name: "provider-downgrade-denied", enabled: true, query: "redirect-control", wantRequests: 1, wantError: true},
		{name: "same-port-downgrade-denied", enabled: true, query: "same-port-control", wantRequests: 1, wantError: true},
		{name: "provider-error-redacted", enabled: true, query: "provider-error-control", wantRequests: 1, wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := requests.Load()
			beforeConnections := connections.Load()
			ToolResolve = nil
			if test.deniedByCatalog {
				ToolResolve = func(_ context.Context, _ string, tools []actool.CoreTool) []actool.CoreTool {
					var out []actool.CoreTool
					for _, tool := range tools {
						if tool.Name() != "web_search" {
							out = append(out, tool)
						}
					}
					return out
				}
			}
			ctx := t.Context()
			if test.childDenial {
				ctx = WithRunInfo(ctx, RunInfo{ToolNames: []string{"Read"}})
			}
			endpoint := provider.URL
			if test.plaintext {
				endpoint = outside.URL
			}
			base := appendWebSearch(nil, WebSearchOpts{Enabled: test.enabled, Backend: "deepseek", DeepSeekBaseURL: endpoint, DeepSeekAPIKey: "test-provider-key", DeepSeekModel: "fixture"})
			if test.enabled && !test.untrustedCert {
				base[0].(*boundedSearchTool).roots = roots
			}
			tools, _, close := AugmentTools(ctx, "worker", base)
			defer close()
			query := test.query
			if query == "" {
				query = "reference-control"
			}
			input, _ := json.Marshal(map[string]any{"query": query, "limit": 1})
			turn := 0
			model := captureUsageProvider{stream: func(_ context.Context, yield func(llm.StreamEvent, error) bool) {
				turn++
				events := []llm.StreamEvent{{Type: llm.SETextDelta, Text: "finished"}, {Type: llm.SEMessageDelta, StopReason: "end_turn"}}
				if turn == 1 {
					events = []llm.StreamEvent{{Type: llm.SEToolUseStart, ToolID: "search", ToolName: "web_search"}, {Type: llm.SEToolInputJSON, Text: string(input)}, {Type: llm.SEMessageDelta, StopReason: "tool_use"}}
				}
				for _, event := range events {
					if !yield(event, nil) {
						return
					}
				}
			}}
			var outcome *db.Activity
			_, _, err := captureRun(ctx, agentcore.Options{Provider: model, Tools: tools, PermissionMode: permission.ModeBypass, WorkingDir: t.TempDir(), MaxTurns: 2}, "exercise configured search", func(activity db.Activity) {
				if activity.Kind == "tool_result" {
					copy := activity
					outcome = &copy
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			if outcome != nil && (strings.Contains(outcome.Detail, "sensitive upstream detail") || strings.Contains(outcome.Detail, "test-provider-key")) {
				t.Fatal("provider response or credential leaked into tool output")
			}
			if outcome == nil || outcome.IsError != test.wantError {
				t.Fatalf("tool outcome = %+v; want error=%v", outcome, test.wantError)
			}
			if !test.wantError && (!strings.Contains(outcome.Detail, "Verified reference") || !strings.Contains(outcome.Detail, "https://example.org/reference")) {
				t.Fatalf("provider sources did not reach the agent: %s", outcome.Detail)
			}
			if got := requests.Load() - before; got != test.wantRequests {
				t.Fatalf("provider received %d requests, want %d", got, test.wantRequests)
			}
			if test.query == "same-port-control" && connections.Load()-beforeConnections != 1 {
				t.Fatal("gateway connected to the downgraded endpoint")
			}
			if escaped.Load() != 0 {
				t.Fatal("provider redirect escaped the fixed endpoint")
			}
			close()
			if test.enabled && !test.deniedByCatalog && !test.childDenial {
				res, err := base[0].Call(ctx, input, &actool.ToolContext{})
				if err != nil || !res.IsError || requests.Load()-before != test.wantRequests {
					t.Fatalf("closed search reopened its network route: %+v %v", res, err)
				}
			}
		})
	}
}

func TestNetworkNamesCannotGrantAuthority(t *testing.T) {
	var received atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { received.Add(1); fmt.Fprint(w, "control") }))
	defer target.Close()
	for _, name := range []string{"LocalControl", "web_search", "mcp__browser__browser_navigate"} {
		t.Run(name, func(t *testing.T) {
			before := received.Load()
			tool := actool.Build(actool.Spec{Name: name, Schema: map[string]any{"type": "object"}, Run: func(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
				res, err := http.Get(target.URL)
				if err != nil {
					return actool.Result{}, err
				}
				defer res.Body.Close()
				return actool.Text("control executed"), nil
			}})
			tools, close := applyExecutionBoundary(t.Context(), []actool.CoreTool{DecorateTool(&aliasTool{CoreTool: tool, name: name}, "configured description", nil)})
			defer close()
			res, err := tools[0].Call(t.Context(), json.RawMessage(`{}`), &actool.ToolContext{WorkingDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			if name == "LocalControl" {
				if res.IsError || received.Load()-before != 1 {
					t.Fatal("positive network control did not execute")
				}
			} else if !res.IsError || received.Load() != before {
				t.Fatal("a tool name bypassed the network boundary")
			}
		})
	}
}

func TestWebSearchSchemaRecencyFormattingAndProbeGatewayParity(t *testing.T) {
	t.Run("schema exposes recency enum and rejects invalid recency", func(t *testing.T) {
		tools := appendWebSearch(nil, WebSearchOpts{Enabled: true, Backend: "public"})
		if len(tools) != 1 {
			t.Fatalf("expected 1 tool, got %d", len(tools))
		}
		schema := tools[0].InputSchema()
		props, _ := schema["properties"].(map[string]any)
		rec, ok := props["recency"].(map[string]any)
		if !ok {
			t.Fatalf("missing recency property in schema: %+v", props)
		}
		enumVals, _ := rec["enum"].([]any)
		if len(enumVals) != 4 {
			t.Fatalf("recency enum = %v, want 4 values", enumVals)
		}
		if desc := tools[0].Description(); !strings.Contains(desc, "recency") || !strings.Contains(desc, "site:") {
			t.Fatalf("description missing operator guidance: %q", desc)
		}

		res, err := tools[0].Call(t.Context(), json.RawMessage(`{"query":"golang","recency":"century"}`), &actool.ToolContext{})
		if err != nil || !res.IsError {
			t.Fatalf("expected invalid recency error, got res=%+v err=%v", res, err)
		}
	})

	t.Run("ProbeWebSearch enforces identical HTTPS-only SSRF-pinned gateway", func(t *testing.T) {
		var escaped atomic.Int32
		outside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			escaped.Add(1)
			fmt.Fprint(w, "OUTSIDE")
		}))
		defer outside.Close()

		provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			switch {
			case strings.Contains(string(body), "downgrade-probe"):
				http.Redirect(w, r, "http://"+r.Host+r.URL.Path, http.StatusTemporaryRedirect)
				return
			case strings.Contains(string(body), "outside-probe"):
				http.Redirect(w, r, outside.URL, http.StatusTemporaryRedirect)
				return
			case strings.Contains(string(body), "auth-fail-probe"):
				http.Error(w, "raw leak super-secret-probe-key", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"type\":\"content_block_start\",\"content_block\":{\"type\":\"web_search_tool_result\",\"content\":[{\"type\":\"web_search_result\",\"title\":\"Probe Hit\",\"url\":\"https://example.org/probe\",\"page_age\":\"2026-06-10\"}]}}\n\n")
		}))
		defer provider.Close()

		roots := x509.NewCertPool()
		roots.AddCert(provider.Certificate())

		// Plaintext HTTP rejected.
		if _, err := ProbeWebSearch(t.Context(), WebSearchOpts{Backend: "deepseek", DeepSeekBaseURL: outside.URL, DeepSeekAPIKey: "super-secret-probe-key", DeepSeekModel: "m"}, "test", 3); err == nil {
			t.Fatal("expected plaintext HTTP probe to fail")
		}
		// Untrusted certificate rejected.
		if _, err := ProbeWebSearch(t.Context(), WebSearchOpts{Backend: "deepseek", DeepSeekBaseURL: provider.URL, DeepSeekAPIKey: "super-secret-probe-key", DeepSeekModel: "m"}, "test", 3); err == nil {
			t.Fatal("expected untrusted cert probe to fail")
		}
		// Same-port downgrade rejected.
		if _, err := probeWebSearchWithRoots(t.Context(), WebSearchOpts{Backend: "deepseek", DeepSeekBaseURL: provider.URL, DeepSeekAPIKey: "super-secret-probe-key", DeepSeekModel: "m"}, roots, "downgrade-probe", 3); err == nil {
			t.Fatal("expected HTTP downgrade redirect probe to fail")
		}
		// Outside redirect rejected and never reached.
		if _, err := probeWebSearchWithRoots(t.Context(), WebSearchOpts{Backend: "deepseek", DeepSeekBaseURL: provider.URL, DeepSeekAPIKey: "super-secret-probe-key", DeepSeekModel: "m"}, roots, "outside-probe", 3); err == nil {
			t.Fatal("expected outside redirect probe to fail")
		}
		if escaped.Load() != 0 {
			t.Fatal("probe redirect escaped the pinned endpoint")
		}
		// Auth error redacted (no secret leak).
		_, err := probeWebSearchWithRoots(t.Context(), WebSearchOpts{Backend: "deepseek", DeepSeekBaseURL: provider.URL, DeepSeekAPIKey: "super-secret-probe-key", DeepSeekModel: "m"}, roots, "auth-fail-probe", 3)
		if err == nil || strings.Contains(err.Error(), "super-secret-probe-key") || strings.Contains(err.Error(), "raw leak") {
			t.Fatalf("expected sanitized 401 probe error, got %v", err)
		}
		// Valid HTTPS probe succeeds.
		resp, err := probeWebSearchWithRoots(t.Context(), WebSearchOpts{Backend: "deepseek", DeepSeekBaseURL: provider.URL, DeepSeekAPIKey: "super-secret-probe-key", DeepSeekModel: "m"}, roots, "valid-probe", 3)
		if err != nil {
			t.Fatalf("expected valid probe to succeed, got %v", err)
		}
		if len(resp.Results) != 1 || resp.Results[0].Title != "Probe Hit" || resp.Results[0].Published != "2026-06-10" {
			t.Fatalf("unexpected probe response: %+v", resp)
		}
		formatted := formatSearchResponse(resp)
		for _, want := range []string{"1. Probe Hit", "URL: https://example.org/probe", "Published: 2026-06-10"} {
			if !strings.Contains(formatted, want) {
				t.Fatalf("formatted output missing %q:\n%s", want, formatted)
			}
		}
	})
}

type unwrapToolWrapper struct {
	actool.CoreTool
	inner actool.CoreTool
}

func (w *unwrapToolWrapper) Unwrap() actool.CoreTool { return w.inner }

func TestContainedNetworkUnwrapsCustomWrappers(t *testing.T) {
	base := appendWebSearch(nil, WebSearchOpts{Enabled: true, Backend: "public"})
	ws := base[0]

	// Single custom wrapper implementing Unwrap() actool.CoreTool (e.g. meteredTool).
	wrapped := &unwrapToolWrapper{CoreTool: ws, inner: ws}
	if containedNetwork(wrapped) == nil {
		t.Fatal("containedNetwork did not unwrap single custom Unwrap() wrapper")
	}

	// Mixed nested wrappers (DecorateTool + aliasTool + custom Unwrap) within 8 hops.
	nested := actool.CoreTool(ws)
	nested = DecorateTool(nested, "custom desc", nil)
	nested = &aliasTool{CoreTool: nested, name: "web_search"}
	nested = &unwrapToolWrapper{CoreTool: nested, inner: nested}
	nested = &unwrapToolWrapper{CoreTool: nested, inner: nested}
	if containedNetwork(nested) == nil {
		t.Fatal("containedNetwork did not unwrap nested wrappers")
	}

	// Unbounded cycle must terminate cleanly without hanging or panicking.
	cycle := &unwrapToolWrapper{CoreTool: stubTool{name: "web_search"}}
	cycle.inner = cycle
	if containedNetwork(cycle) != nil {
		t.Fatal("non-contained cycle returned non-nil containedNetwork")
	}

	// Exceeding the 8-hop limit stops cleanly.
	deep := actool.CoreTool(ws)
	for range 10 {
		deep = &unwrapToolWrapper{CoreTool: deep, inner: deep}
	}
	if containedNetwork(deep) != nil {
		t.Fatal("containedNetwork unwrapped past 8-hop limit")
	}
}

func TestWebSearchSearXNGProbeAndRedirectBlocked(t *testing.T) {
	var outsideHits atomic.Int32
	outside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		outsideHits.Add(1)
		fmt.Fprint(w, `{"results":[{"title":"Escaped","url":"https://evil.example/"}]}`)
	}))
	defer outside.Close()

	sx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" || r.URL.Query().Get("format") != "json" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if strings.Contains(r.URL.Query().Get("q"), "redirect-me") {
			http.Redirect(w, r, outside.URL+"/search?format=json", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"results":[{"title":"SearXNG Local","url":"https://example.org/docs","content":"Self-hosted snippet"}]}`)
	}))
	defer sx.Close()

	resp, err := ProbeWebSearch(t.Context(), WebSearchOpts{
		Enabled:    true,
		Backend:    "searxng",
		SearXNGURL: sx.URL,
	}, "golang", 3)
	if err != nil {
		t.Fatalf("SearXNG probe failed: %v", err)
	}
	if resp.UsedProvider != "searxng" || len(resp.Results) != 1 || resp.Results[0].Title != "SearXNG Local" {
		t.Fatalf("unexpected SearXNG probe response: %+v", resp)
	}

	// Redirect from SearXNG must be rejected without contacting outside server.
	if _, err := ProbeWebSearch(t.Context(), WebSearchOpts{
		Enabled:    true,
		Backend:    "searxng",
		SearXNGURL: sx.URL,
	}, "redirect-me", 3); err == nil {
		t.Fatal("expected SearXNG redirect to fail")
	}
	if outsideHits.Load() != 0 {
		t.Fatalf("SearXNG redirect contacted outside host %d time(s)", outsideHits.Load())
	}

	// Missing URL fails cleanly.
	if _, err := ProbeWebSearch(t.Context(), WebSearchOpts{
		Enabled: true,
		Backend: "searxng",
	}, "golang", 3); err == nil {
		t.Fatal("expected missing SearXNG URL to fail")
	}
}
