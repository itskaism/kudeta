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
