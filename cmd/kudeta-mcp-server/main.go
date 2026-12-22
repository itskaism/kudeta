// SPDX-License-Identifier: AGPL-3.0-or-later
// Command kudeta-mcp-server is a standalone, opt-in read-only MCP stdio bridge
// exposing Kudeta tasks, exploration graphs, findings, and recorded traffic
// to external MCP clients (IDE, Claude Code, SOC tooling).
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	serverName      = "kudeta-mcp-server"
	serverVersion   = "1.0.0"
	protocolVersion = "2024-11-05"
	maxResponseRead = 4 << 20
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpServer struct {
	baseURL string
	token   string
	client  *http.Client
}

type toolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

var readOnlyTools = []toolSpec{
	{
		Name:        "kudeta_list_tasks",
		Description: "List Kudeta tasks and their high-level status (read-only).",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	},
	{
		Name:        "kudeta_get_graph",
		Description: "Fetch the exploration graph (nodes and edges) for a given task_id (read-only).",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"task_id"},
			"properties": map[string]any{
				"task_id": map[string]any{"type": "string", "description": "Task identifier"},
			},
		},
	},
	{
		Name:        "kudeta_list_findings",
		Description: "List security findings, optionally filtered by task_id or severity (read-only).",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"task_id":  map[string]any{"type": "string"},
				"severity": map[string]any{"type": "string"},
			},
		},
	},
	{
		Name:        "kudeta_get_finding",
		Description: "Get full finding details, CVSS/CWE scoring, and verification state by finding_id (read-only).",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"finding_id"},
			"properties": map[string]any{
				"finding_id": map[string]any{"type": "string"},
			},
		},
	},
	{
		Name:        "kudeta_search_traffic",
		Description: "Search recorded HTTP traffic metadata by host, method, path, or status (read-only).",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"host":   map[string]any{"type": "string"},
				"method": map[string]any{"type": "string"},
				"path":   map[string]any{"type": "string"},
				"status": map[string]any{"type": "string"},
				"size":   map[string]any{"type": "integer"},
			},
		},
	},
	{
		Name:        "kudeta_get_traffic_exchange",
		Description: "Fetch one recorded HTTP request/response exchange by exchange_id (read-only).",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"exchange_id"},
			"properties": map[string]any{
				"exchange_id": map[string]any{"type": "string"},
			},
		},
	},
}

func newMCPServer(baseURL, token string, client *http.Client) *mcpServer {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = "http://127.0.0.1:8787"
	}
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	return &mcpServer{baseURL: base, token: strings.TrimSpace(token), client: client}
}

func (s *mcpServer) apiGet(ctx context.Context, apiPath string, query url.Values) (string, error) {
	target := s.baseURL + apiPath
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", err
	}
	if s.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseRead))
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("kudeta API returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return string(body), nil
}

func (s *mcpServer) callTool(ctx context.Context, name string, rawArgs json.RawMessage) (string, error) {
	var args map[string]any
	if len(rawArgs) > 0 {
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "", fmt.Errorf("invalid tool arguments: %w", err)
		}
	}
	strArg := func(k string) string {
		if v, ok := args[k]; ok && v != nil {
			return strings.TrimSpace(fmt.Sprint(v))
		}
		return ""
	}
	switch name {
	case "kudeta_list_tasks":
		return s.apiGet(ctx, "/api/tasks", nil)
	case "kudeta_get_graph":
		tid := strArg("task_id")
		if tid == "" {
			return "", fmt.Errorf("task_id is required")
		}
		q := url.Values{"task": {tid}}
		return s.apiGet(ctx, "/api/exploration/graph", q)
	case "kudeta_list_findings":
		q := url.Values{}
		if v := strArg("task_id"); v != "" {
			q.Set("task", v)
		}
		if v := strArg("severity"); v != "" {
			q.Set("severity", v)
		}
		return s.apiGet(ctx, "/api/exploration/findings", q)
	case "kudeta_get_finding":
		fid := strArg("finding_id")
		if fid == "" {
			return "", fmt.Errorf("finding_id is required")
		}
		return s.apiGet(ctx, "/api/exploration/findings/"+url.PathEscape(fid), nil)
	case "kudeta_search_traffic":
		q := url.Values{}
		for _, k := range []string{"host", "method", "path", "status", "size"} {
			if v := strArg(k); v != "" {
				q.Set(k, v)
			}
		}
		return s.apiGet(ctx, "/api/traffic", q)
	case "kudeta_get_traffic_exchange":
		eid := strArg("exchange_id")
		if eid == "" {
			return "", fmt.Errorf("exchange_id is required")
		}
		return s.apiGet(ctx, "/api/traffic/exchange", url.Values{"id": {eid}})
	default:
		return "", fmt.Errorf("unknown read-only tool %q", name)
	}
}

func (s *mcpServer) handle(ctx context.Context, req rpcRequest) *rpcResponse {
	switch req.Method {
	case "initialize":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": protocolVersion,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": serverName, "version": serverVersion},
			},
		}
	case "notifications/initialized":
		return nil
	case "ping":
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": readOnlyTools},
		}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid params"}}
		}
		out, err := s.callTool(ctx, p.Name, p.Arguments)
		if err != nil {
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": err.Error()}},
				},
			}
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{{"type": "text", "text": out}},
			},
		}
	default:
		if len(req.ID) == 0 {
			return nil
		}
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32601, Message: "method not found"}}
	}
}

func serveStdio(ctx context.Context, srv *mcpServer, in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	enc := json.NewEncoder(out)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = enc.Encode(rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "parse error"}})
			continue
		}
		if resp := srv.handle(ctx, req); resp != nil {
			if err := enc.Encode(resp); err != nil {
				return err
			}
		}
	}
	return scanner.Err()
}

func main() {
	srv := newMCPServer(os.Getenv("KUDETA_API_URL"), os.Getenv("KUDETA_API_TOKEN"), nil)
	if err := serveStdio(context.Background(), srv, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", serverName, err)
		os.Exit(1)
	}
}
