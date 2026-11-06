// SPDX-License-Identifier: AGPL-3.0-or-later

package mcphttp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/permission"
)

type recordedRequest struct {
	method  string
	path    string
	headers http.Header
	body    rpcRequest
}

func TestToolName(t *testing.T) {
	if got := ToolName("srv", "click"); got != "mcp__srv__click" {
		t.Fatalf("ToolName = %q", got)
	}
}

func TestNormalizeHeaders(t *testing.T) {
	got, err := normalizeHeaders(map[string]string{" Authorization ": "Bearer x", "X-Empty": " "})
	if err != nil {
		t.Fatal(err)
	}
	if got["Authorization"] != "Bearer x" || got["X-Empty"] != " " {
		t.Fatalf("headers = %#v", got)
	}
	if len(got) != 2 {
		t.Fatalf("headers = %#v", got)
	}
	if empty, err := normalizeHeaders(nil); err != nil || len(empty) != 0 {
		t.Fatalf("nil headers = %#v, %v", empty, err)
	}
	for _, bad := range []string{"", "  ", "X\rY", "X\nY"} {
		if _, err := normalizeHeaders(map[string]string{bad: "v"}); err == nil || !strings.Contains(err.Error(), "invalid HTTP header name") {
			t.Errorf("normalizeHeaders(%q) err = %v", bad, err)
		}
	}
}

// streamableServer is a fake Streamable HTTP MCP endpoint.
type streamableServer struct {
	t       *testing.T
	mu      sync.Mutex
	seen    []recordedRequest
	deleted chan http.Header
	session string
	firstID int
}

func (s *streamableServer) record(r *http.Request) rpcRequest {
	var body rpcRequest
	_ = json.NewDecoder(r.Body).Decode(&body)
	s.mu.Lock()
	s.seen = append(s.seen, recordedRequest{method: r.Method, path: r.URL.Path, headers: r.Header.Clone(), body: body})
	s.mu.Unlock()
	return body
}

func (s *streamableServer) requests() []recordedRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]recordedRequest(nil), s.seen...)
}

func (s *streamableServer) start() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			s.mu.Lock()
			s.deleted <- r.Header.Clone()
			s.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		req := s.record(r)
		switch req.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "sid-1")
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"protocolVersion":%q}}`, req.ID, protocolVersion)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			w.Header().Set("Mcp-Session-Id", "other-sid")
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"tools":[{"name":"echo","description":"echo it","inputSchema":{"type":"object","properties":{"value":{"type":"string"}}}},{"name":"bare"}]}}`, req.ID)
		case "tools/call":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"content":[{"type":"text","text":"ok:"},{"type":"text","text":"two"}],"isError":false}}`, req.ID)
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestStreamableHandshakeHeadersAndSession(t *testing.T) {
	fake := &streamableServer{t: t, deleted: make(chan http.Header, 1)}
	srv := fake.start()
	defer srv.Close()

	ctx := context.Background()
	c, err := New(ctx, "srv", srv.URL, map[string]string{" Authorization ": "Bearer token"}, false, 5)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	tools, err := c.Tools(ctx)
	if err != nil {
		t.Fatalf("Tools: %v", err)
	}
	if len(tools) != 2 {
		t.Fatalf("tools = %d", len(tools))
	}
	if got := tools[0].Name(); got != "mcp__srv__echo" {
		t.Errorf("tool name = %q", got)
	}
	if got := tools[0].Description(); got != "echo it" {
		t.Errorf("description = %q", got)
	}
	if tools[1].InputSchema()["type"] != "object" {
		t.Errorf("missing schema default: %#v", tools[1].InputSchema())
	}
	if decision := tools[0].CheckPermissions(ctx, nil, permission.Context{}); decision.Behavior != permission.Ask ||
		decision.Message != "call MCP tool mcp__srv__echo?" {
		t.Errorf("permission = %#v", decision)
	}

	res, err := tools[0].Call(ctx, json.RawMessage(`{"value":"x"}`), nil)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if got := res.Flatten(); got != "ok:two" || res.IsError {
		t.Fatalf("result = %q, %v", got, res.IsError)
	}

	seen := fake.requests()
	if len(seen) != 4 { // initialize, initialized, tools/list, tools/call
		t.Fatalf("requests = %d", len(seen))
	}
	for i, req := range seen {
		if req.headers.Get("Authorization") != "Bearer token" {
			t.Errorf("request %d missing authorization: %v", i, req.headers)
		}
		if req.headers.Get("MCP-Protocol-Version") != protocolVersion {
			t.Errorf("request %d protocol header = %q", i, req.headers.Get("MCP-Protocol-Version"))
		}
	}
	if seen[0].body.ID == 0 || seen[0].body.Method != "initialize" {
		t.Errorf("initialize = %#v", seen[0].body)
	}
	initParams, _ := seen[0].body.Params.(map[string]any)
	clientInfo, _ := initParams["clientInfo"].(map[string]any)
	if clientInfo["name"] != "kudeta" || clientInfo["version"] != "0.2" {
		t.Errorf("clientInfo = %#v", initParams)
	}
	if seen[1].body.ID != 0 {
		t.Errorf("notification must omit id: %#v", seen[1].body)
	}
	// initialize assigns sid-1; tools/list echoing another id must not replace it.
	if seen[1].headers.Get("Mcp-Session-Id") != "sid-1" || seen[3].headers.Get("Mcp-Session-Id") != "sid-1" {
		t.Errorf("session id not reused: %q, %q", seen[1].headers.Get("Mcp-Session-Id"), seen[3].headers.Get("Mcp-Session-Id"))
	}
	callArgs, _ := seen[3].body.Params.(map[string]any)
	if callArgs["name"] != "echo" || callArgs["arguments"].(map[string]any)["value"] != "x" {
		t.Errorf("call params = %#v", callArgs)
	}

	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case h := <-fake.deleted:
		if h.Get("Mcp-Session-Id") != "sid-1" || h.Get("Authorization") != "Bearer token" {
			t.Errorf("DELETE headers = %v", h)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no DELETE issued")
	}
}

func TestStreamableSSEResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req rpcRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if req.Method == "initialize" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{}}`, req.ID)
			return
		}
		// tools/call: noise frames, then the answer split over two data lines.
		w.Header().Set("Content-Type", "text/event-stream")
		full := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"content":[{"type":"text","text":"streamed"}]}}`, req.ID)
		fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":999,\"result\":{}}\n\n")
		fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\"\ndata: %s\n\n", full[len(`{"jsonrpc":"2.0"`):])
	}))
	defer srv.Close()

	c, err := New(context.Background(), "s", srv.URL, nil, false, 5)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	got, err := c.Call(context.Background(), "x", nil)
	if err != nil || got != "streamed" {
		t.Fatalf("Call = %q, %v", got, err)
	}
}

func TestStreamableErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("http status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req rpcRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			http.Error(w, "boom", http.StatusInternalServerError)
		}))
		defer srv.Close()
		_, err := New(ctx, "s", srv.URL, nil, false, 5)
		if err == nil || !strings.Contains(err.Error(), "mcp http 500: boom") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("bad json", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req rpcRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "application/json")
			if req.Method == "initialize" {
				fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{}}`, req.ID)
				return
			}
			_, _ = io.WriteString(w, "not json")
		}))
		defer srv.Close()
		c, err := New(ctx, "s", srv.URL, nil, false, 5)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if _, err := c.Call(ctx, "x", nil); err == nil || !strings.Contains(err.Error(), "mcp: decode json response:") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("rpc error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req rpcRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "application/json")
			if req.Method == "initialize" {
				fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{}}`, req.ID)
				return
			}
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"error":{"code":-32000,"message":"bad"}}`, req.ID)
		}))
		defer srv.Close()
		c, err := New(ctx, "s", srv.URL, nil, false, 5)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if _, err := c.Call(ctx, "x", nil); err == nil || err.Error() != "mcp rpc error -32000: bad" {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("tool isError", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req rpcRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "application/json")
			if req.Method == "initialize" {
				fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{}}`, req.ID)
				return
			}
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"content":[{"type":"text","text":"failed"}],"isError":true}}`, req.ID)
		}))
		defer srv.Close()
		c, err := New(ctx, "s", srv.URL, nil, false, 5)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		got, err := c.Call(ctx, "boom", nil)
		if got != "failed" || err == nil || err.Error() != `mcp tool "boom" error: failed` {
			t.Fatalf("Call = %q, %v", got, err)
		}
	})
}

func TestStreamableTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req rpcRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Method == "tools/call" {
			time.Sleep(3 * time.Second)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"content":[{"type":"text","text":"done"}]}}`, req.ID)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	c, err := New(ctx, "s", srv.URL, nil, false, 1)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := c.Call(ctx, "slow", nil); err == nil {
		t.Fatal("1s timeout did not cut the call")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("timeout took %v", elapsed)
	}
	_ = c.Close()

	c, err = New(ctx, "s", srv.URL, nil, false, 10)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := c.Call(ctx, "slow", nil); err != nil || got != "done" {
		t.Fatalf("Call = %q, %v", got, err)
	}
	_ = c.Close()
}

func TestStreamableInsecureTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req rpcRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{}}`, req.ID)
	}))
	defer srv.Close()

	ctx := context.Background()
	if _, err := New(ctx, "s", srv.URL, nil, false, 5); err == nil {
		t.Fatal("self-signed server accepted without insecure")
	}
	c, err := New(ctx, "s", srv.URL, nil, true, 5)
	if err != nil {
		t.Fatalf("insecure New: %v", err)
	}
	_ = c.Close()
}

func TestReadSSEEndpoint(t *testing.T) {
	got, err := readSSEEndpoint(bufio.NewReader(strings.NewReader("event: endpoint\ndata:\n\ndata: /message?x=1\n\n")), "https://host/api/sse")
	if err != nil || got != "https://host/message?x=1" {
		t.Fatalf("relative endpoint = %q, %v", got, err)
	}
	got, err = readSSEEndpoint(bufio.NewReader(strings.NewReader("data:https://other/ep\n\n")), "https://host/sse")
	if err != nil || got != "https://other/ep" {
		t.Fatalf("absolute endpoint = %q, %v", got, err)
	}
	if _, err := readSSEEndpoint(bufio.NewReader(strings.NewReader("nothing\n")), "https://host/sse"); err == nil ||
		!strings.Contains(err.Error(), "mcp sse endpoint:") {
		t.Fatalf("eof err = %v", err)
	}
	if _, err := readSSEEndpoint(bufio.NewReader(strings.NewReader("data: http://[::1\n")), "https://host/sse"); err == nil ||
		!strings.Contains(err.Error(), "mcp sse endpoint URL:") {
		t.Fatalf("bad url err = %v", err)
	}
}

func TestParseSSE(t *testing.T) {
	stream := "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":3,\"result\":{}}\n\n" +
		"data: not json\n\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"n\":1}}\n\n"
	resp, err := parseSSE(strings.NewReader(stream), 7)
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.Result) != `{"n":1}` {
		t.Fatalf("result = %s", resp.Result)
	}
	if _, err := parseSSE(strings.NewReader(stream), 42); err == nil ||
		!strings.Contains(err.Error(), "no matching response") {
		t.Fatalf("no-match err = %v", err)
	}
}
