// SPDX-License-Identifier: AGPL-3.0-or-later

package mcphttp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// legacyServer is a fake legacy SSE MCP endpoint: GET /sse announces
// /message, which accepts frames and answers them on the stream.
type legacyServer struct {
	mu       sync.Mutex
	gotAuth  []string
	gotPath  []string
	messages chan []byte
	closeNow chan struct{}
}

func newLegacyServer() *legacyServer {
	return &legacyServer{messages: make(chan []byte, 8), closeNow: make(chan struct{}, 1)}
}

func (s *legacyServer) record(r *http.Request) {
	s.mu.Lock()
	s.gotAuth = append(s.gotAuth, r.Header.Get("Authorization"))
	s.gotPath = append(s.gotPath, r.URL.Path+"?"+r.URL.RawQuery)
	s.mu.Unlock()
}

func (s *legacyServer) start(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.record(r)
		switch r.URL.Path {
		case "/sse":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: endpoint\ndata: /message?sessionId=s1\n\n")
			w.(http.Flusher).Flush()
			for {
				select {
				case payload := <-s.messages:
					fmt.Fprintf(w, "event: message\ndata: %s\n\n", payload)
					w.(http.Flusher).Flush()
				case <-s.closeNow:
					return
				case <-r.Context().Done():
					return
				}
			}
		case "/message":
			if r.URL.Query().Get("sessionId") != "s1" {
				http.Error(w, "bad session", http.StatusBadRequest)
				return
			}
			var req rpcRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if req.Method == "tools/list" && r.Header.Get("X-Fail") == "1" {
				http.Error(w, "nope", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusAccepted)
			if req.ID == 0 {
				return
			}
			var result any
			switch req.Method {
			case "initialize":
				result = map[string]any{"protocolVersion": legacySSEProtocolVersion}
			case "tools/list":
				result = map[string]any{"tools": []any{map[string]any{"name": "echo", "description": "echo"}}}
			case "tools/call":
				result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "ok"}}}
			default:
				result = map[string]any{}
			}
			encoded, _ := json.Marshal(result)
			payload, _ := json.Marshal(rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: encoded})
			s.messages <- payload
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestLegacySSEDiscoverAndCall(t *testing.T) {
	fake := newLegacyServer()
	srv := fake.start(t)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := NewSSE(ctx, "srv", srv.URL+"/sse", map[string]string{" Authorization ": "Bearer t"}, false)
	if err != nil {
		t.Fatalf("NewSSE: %v", err)
	}

	tools, err := c.Tools(ctx)
	if err != nil {
		t.Fatalf("Tools: %v", err)
	}
	if len(tools) != 1 || tools[0].Name() != "mcp__srv__echo" {
		t.Fatalf("tools = %#v", tools)
	}
	if got, err := c.Call(ctx, "echo", map[string]any{"v": 1}); err != nil || got != "ok" {
		t.Fatalf("Call = %q, %v", got, err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.gotAuth) < 4 {
		t.Fatalf("requests = %d", len(fake.gotAuth))
	}
	for _, auth := range fake.gotAuth {
		if auth != "Bearer t" {
			t.Errorf("header missing on a request: %q", auth)
		}
	}
	if fake.gotPath[0] != "/sse?" {
		t.Errorf("GET path = %q", fake.gotPath[0])
	}
	if fake.gotPath[1] != "/message?sessionId=s1" {
		t.Errorf("relative endpoint not resolved: %q", fake.gotPath[1])
	}
}

func TestLegacySSEStreamError(t *testing.T) {
	fake := newLegacyServer()
	srv := fake.start(t)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := NewSSE(ctx, "srv", srv.URL+"/sse", nil, false)
	if err != nil {
		t.Fatalf("NewSSE: %v", err)
	}
	defer c.Close()

	tools, err := c.Tools(ctx)
	if err != nil {
		t.Fatalf("Tools: %v", err)
	}
	// Answer the next call only by closing the stream.
	fake.closeNow <- struct{}{}
	res, err := tools[0].Call(ctx, nil, nil)
	if err != nil {
		t.Fatalf("Call error: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Flatten(), "mcp sse stream:") {
		t.Fatalf("result = %q, isError=%v", res.Flatten(), res.IsError)
	}
}

func TestLegacySSEPostStatusError(t *testing.T) {
	fake := newLegacyServer()
	srv := fake.start(t)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := NewSSE(ctx, "srv", srv.URL+"/sse", map[string]string{"X-Fail": "1"}, false)
	if err != nil {
		t.Fatalf("NewSSE: %v", err)
	}
	defer c.Close()
	// The fake rejects tools/list only; the connection itself succeeds.
	if _, err := c.Tools(ctx); err == nil || !strings.Contains(err.Error(), "mcp sse http 500: nope") {
		t.Fatalf("err = %v", err)
	}
}

func TestLegacySSEGetStatusError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	if _, err := NewSSE(context.Background(), "s", srv.URL+"/sse", nil, false); err == nil ||
		!strings.Contains(err.Error(), "mcp sse http 503: down") {
		t.Fatalf("err = %v", err)
	}
}

func TestLegacySSEEndpointEOF(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
	}))
	defer srv.Close()
	if _, err := NewSSE(context.Background(), "s", srv.URL+"/sse", nil, false); err == nil ||
		!strings.Contains(err.Error(), "mcp sse endpoint:") {
		t.Fatalf("err = %v", err)
	}
}

func TestLegacySSELargeFrame(t *testing.T) {
	fake := newLegacyServer()
	srv := fake.start(t)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := NewSSE(ctx, "srv", srv.URL+"/sse", nil, false)
	if err != nil {
		t.Fatalf("NewSSE: %v", err)
	}
	defer c.Close()

	big := strings.Repeat("x", 200_000)
	result := map[string]any{"content": []any{map[string]any{"type": "text", "text": big}}}
	encoded, _ := json.Marshal(result)
	payload, _ := json.Marshal(rpcResponse{JSONRPC: "2.0", ID: 99, Result: encoded})
	// The stream reader must tolerate a frame far beyond bufio.Scanner's default token size.
	fake.messages <- payload
	pending := make(chan *rpcResponse, 1)
	c.pendingMu.Lock()
	c.pending[99] = pending
	c.pendingMu.Unlock()
	select {
	case got := <-pending:
		var decoded struct {
			Content []struct{ Text string } `json:"content"`
		}
		_ = json.Unmarshal(got.Result, &decoded)
		if len(decoded.Content) != 1 || len(decoded.Content[0].Text) != len(big) {
			t.Fatalf("payload length = %d", len(decoded.Content))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("large frame not delivered")
	}
}
