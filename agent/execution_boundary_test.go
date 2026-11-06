// SPDX-License-Identifier: AGPL-3.0-or-later
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/egress"
	"github.com/itskaism/kudeta/scope"
)

func TestExecutionBoundaryCannotFallBackToHostBash(t *testing.T) {
	previous := OpenExecutionBoundary
	OpenExecutionBoundary = nil
	t.Cleanup(func() { OpenExecutionBoundary = previous })
	dir := t.TempDir()
	marker := filepath.Join(dir, "must-not-execute")
	tools, closeSession := applyExecutionBoundary(context.Background(), []actool.CoreTool{actool.NewBash()})
	defer closeSession()
	input, _ := json.Marshal(map[string]any{"command": "printf leaked > " + marker})
	result, err := tools[0].Call(context.Background(), input, &actool.ToolContext{WorkingDir: dir})
	if err != nil || !result.IsError {
		t.Fatalf("unconfigured execution not denied: %+v %v", result, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("host command executed: %v", err)
	}
}

func TestExecutorRejectsHostShellEvenWithGatewayEnvironment(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink("/bin/bash", filepath.Join(dir, "bash")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if err := RequireExecutorShell(&actool.ToolContext{WorkingDir: dir, Env: []string{"KUDETA_EGRESS_SOCKET=/tmp/approved.sock"}}); err == nil {
		t.Fatal("PATH resolved to a host shell but execution was permitted")
	}
}

func TestBoundedFetchUsesGatewayAndStopsAtClose(t *testing.T) {
	var allowed, denied atomic.Int32
	outside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { denied.Add(1); fmt.Fprint(w, "OUTSIDE") }))
	defer outside.Close()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		allowed.Add(1)
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, outside.URL, 302)
			return
		}
		fmt.Fprint(w, "NORMAL-CONTROL")
	}))
	defer target.Close()
	policy, err := scope.Compile("allow " + target.URL)
	if err != nil {
		t.Fatal(err)
	}
	gateway, err := egress.New(egress.Options{Policy: func(context.Context) (*scope.Policy, error) { return policy, nil }})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "kudeta-agent-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "g.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: gateway, ReadHeaderTimeout: time.Second}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()
	defer gateway.Close()
	transport, err := egress.ClientTransport(socket, gateway.RootPEM())
	if err != nil {
		t.Fatal(err)
	}
	defer transport.CloseIdleConnections()
	previous := OpenExecutionBoundary
	t.Cleanup(func() { OpenExecutionBoundary = previous })
	OpenExecutionBoundary = func(context.Context, RunInfo, string) (*ExecutionSession, error) {
		return &ExecutionSession{SocketPath: socket, StateDir: dir, Transport: transport, Close: func() error { transport.CloseIdleConnections(); _ = server.Close(); return gateway.Close() }}, nil
	}
	tools, closeSession := applyExecutionBoundary(context.Background(), []actool.CoreTool{stubTool{name: "WebFetch"}})
	defer closeSession()
	tc := &actool.ToolContext{WorkingDir: dir}
	call := func(target string) actool.Result {
		t.Helper()
		in, _ := json.Marshal(map[string]string{"url": target})
		res, err := tools[0].Call(context.Background(), in, tc)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := call(target.URL); res.IsError || !strings.Contains(res.Flatten(), "NORMAL-CONTROL") {
		t.Fatalf("normal control failed: %+v", res)
	}
	if res := call(target.URL + "/redirect"); !res.IsError {
		t.Fatal("outside redirect was admitted")
	}
	if denied.Load() != 0 {
		t.Fatal("out-of-scope target received traffic")
	}
	closeSession()
	if res := call(target.URL); !res.IsError {
		t.Fatal("closed execution session was reused")
	}
	if allowed.Load() != 2 {
		t.Fatalf("target saw %d requests, want control and redirect only", allowed.Load())
	}
}
