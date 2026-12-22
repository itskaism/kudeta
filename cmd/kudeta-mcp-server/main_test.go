// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMCPServerStdioHandshakeListAndReadOnlyCalls(t *testing.T) {
	var seenAuth, seenPath string
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("read-only MCP server sent non-GET method: %s", r.Method)
		}
		seenAuth = r.Header.Get("Authorization")
		seenPath = r.URL.RequestURI()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tasks":[{"id":"1","status":"running"}]}`))
	}))
	defer apiSrv.Close()

	srv := newMCPServer(apiSrv.URL, "tok-readonly-123", apiSrv.Client())

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"kudeta_list_tasks","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"kudeta_delete_everything","arguments":{}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := serveStdio(context.Background(), srv, strings.NewReader(input), &out); err != nil {
		t.Fatalf("serveStdio: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 JSON-RPC responses (notification produces none), got %d:\n%s", len(lines), out.String())
	}

	var initResp rpcResponse
	if err := json.Unmarshal([]byte(lines[0]), &initResp); err != nil || initResp.Error != nil {
		t.Fatalf("initialize response invalid: %s", lines[0])
	}
	if !strings.Contains(lines[1], "kudeta_list_findings") || !strings.Contains(lines[1], "kudeta_get_graph") {
		t.Fatalf("tools/list missing expected read-only tools: %s", lines[1])
	}
	if !strings.Contains(lines[2], "running") {
		t.Fatalf("kudeta_list_tasks response missing payload: %s", lines[2])
	}
	if seenAuth != "Bearer tok-readonly-123" || seenPath != "/api/tasks" {
		t.Fatalf("unexpected upstream request auth=%q path=%q", seenAuth, seenPath)
	}
	if !strings.Contains(lines[3], `"isError":true`) {
		t.Fatalf("unknown tool should return isError=true: %s", lines[3])
	}
}
