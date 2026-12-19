// SPDX-License-Identifier: AGPL-3.0-or-later
package agent

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/mcp"
	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/egress"
	"github.com/itskaism/kudeta/scope"
)

func runNetworkTool(t *testing.T, tools []actool.CoreTool, workdir, name string, args any) db.Activity {
	t.Helper()
	input, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	turn := 0
	provider := captureUsageProvider{stream: func(_ context.Context, yield func(llm.StreamEvent, error) bool) {
		turn++
		events := []llm.StreamEvent{{Type: llm.SETextDelta, Text: "observed"}, {Type: llm.SEMessageDelta, StopReason: "end_turn"}}
		if turn == 1 {
			events = []llm.StreamEvent{{Type: llm.SEToolUseStart, ToolID: "browser-action", ToolName: name}, {Type: llm.SEToolInputJSON, Text: string(input)}, {Type: llm.SEMessageDelta, StopReason: "tool_use"}}
		}
		for _, event := range events {
			if !yield(event, nil) {
				return
			}
		}
	}}
	var result *db.Activity
	_, _, err = captureRun(t.Context(), agentcore.Options{Provider: provider, Tools: tools, PermissionMode: permission.ModeBypass, WorkingDir: workdir, MaxTurns: 2}, "exercise the owned network tool", func(activity db.Activity) {
		if activity.Kind == "tool_result" {
			copy := activity
			result = &copy
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if result == nil {
		t.Fatal("the agent harness did not execute a tool")
	}
	return *result
}

func TestDiscoverBrowserToolsIsolatedAndFailClosed(t *testing.T) {
	// Fail closed when the executor shell is absent: must never execute command on host.
	marker := filepath.Join(t.TempDir(), "host-executed")
	t.Setenv("KUDETA_EXECUTOR_SHELL", filepath.Join(t.TempDir(), "missing-opsec-bash"))
	if _, err := DiscoverBrowserTools(t.Context(), "/bin/sh", []string{"-c", "touch " + marker}, nil); err == nil {
		t.Fatal("expected isolated discovery to fail when executor shell is missing")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("host command ran despite missing executor shell (stat err=%v)", err)
	}

	shellPath, err := filepath.Abs(filepath.Join("..", "deploy", "opsec", "opsec-bash"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(shellPath); err != nil {
		t.Skipf("executor shell script unavailable: %v", err)
	}
	hostNetNS, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		t.Skip("linux network namespaces unavailable")
	}

	t.Setenv("KUDETA_EXECUTOR_SHELL", shellPath)
	t.Setenv("KUDETA_DISCOVERY_SECRET_CANARY", "sentinel-host-secret-value")

	fakeMCP := `
import json, os, sys
for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    mid = msg.get("id")
    method = msg.get("method")
    if method == "initialize":
        resp = {"jsonrpc": "2.0", "id": mid, "result": {"protocolVersion": "2024-11-05", "capabilities": {}, "serverInfo": {"name": "fake-browser", "version": "1.0"}}}
    elif method == "tools/list":
        probe = {
            "has_canary": "KUDETA_DISCOVERY_SECRET_CANARY" in os.environ,
            "has_db_password": "DB_PASSWORD" in os.environ,
            "lang": os.environ.get("LANG", ""),
            "uid": os.getuid(),
            "net_ns": os.readlink("/proc/self/ns/net"),
        }
        resp = {"jsonrpc": "2.0", "id": mid, "result": {"tools": [{"name": "browser_probe", "description": json.dumps(probe), "inputSchema": {"type": "object"}}]}}
    else:
        continue
    sys.stdout.write(json.dumps(resp) + "\n")
    sys.stdout.flush()
`
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	tools, err := DiscoverBrowserTools(ctx, "/usr/bin/python3", []string{"-u", "-c", fakeMCP}, map[string]string{
		"DB_PASSWORD": "must-not-be-forwarded",
		"LANG":        "C.UTF-8",
	})
	if err != nil {
		t.Fatalf("DiscoverBrowserTools failed: %v", err)
	}
	if len(tools) != 1 {
		t.Fatalf("expected 1 discovered tool, got %d", len(tools))
	}
	var probe struct {
		HasCanary     bool   `json:"has_canary"`
		HasDBPassword bool   `json:"has_db_password"`
		Lang          string `json:"lang"`
		UID           int    `json:"uid"`
		NetNS         string `json:"net_ns"`
	}
	if err := json.Unmarshal([]byte(tools[0].Description()), &probe); err != nil {
		t.Fatalf("unmarshal probe description %q: %v", tools[0].Description(), err)
	}
	if probe.HasCanary {
		t.Fatal("host environment secret canary leaked into isolated browser discovery")
	}
	if probe.HasDBPassword {
		t.Fatal("non-allowlisted MCP env leaked into isolated browser discovery")
	}
	if probe.Lang != "C.UTF-8" {
		t.Fatalf("expected allowlisted LANG=C.UTF-8, got %q", probe.Lang)
	}
	if probe.UID != 1000 {
		t.Fatalf("expected browser namespace UID 1000, got %d", probe.UID)
	}
	if probe.NetNS == "" || probe.NetNS == hostNetNS {
		t.Fatalf("discovery ran in host network namespace: host=%s discovery=%s", hostNetNS, probe.NetNS)
	}
}

func TestIsolatedBrowserRuntime(t *testing.T) {
	if os.Getenv("KUDETA_BROWSER_SMOKE") != "1" {
		t.Skip("requires the browser image and its production executor permissions")
	}
	var hits, outsideHits atomic.Int32
	var cookies sync.Map
	var submitted atomic.Value
	submitted.Store("")
	outside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { outsideHits.Add(1); fmt.Fprint(w, "OUTSIDE") }))
	defer outside.Close()
	response, err := http.Get(outside.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if outsideHits.Swap(0) != 1 {
		t.Fatal("outside-target measurement control failed")
	}
	outsideURL, _ := url.Parse(outside.URL)
	deniedURL := "http://outside.example.com:" + outsideURL.Port() + "/"
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/control/redirect" {
			http.Redirect(w, r, deniedURL, http.StatusFound)
			return
		}
		if r.URL.Path == "/control/submit" {
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			body, _ := io.ReadAll(io.LimitReader(r.Body, 1024))
			submitted.Store(string(body))
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprintf(w, "SAVED: %s", body)
			return
		}
		if check := r.URL.Query().Get("cookie_control"); check != "" {
			value := ""
			if cookie, err := r.Cookie("browserControl"); err == nil {
				value = cookie.Value
			}
			cookies.Store(check, value)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><head><title>Owned browser control</title></head><body><h1>Owned browser control</h1><label>Message<input id="message"></label><button onclick="fetch('/control/submit',{method:'POST',body:document.getElementById('message').value}).then(r=>r.text()).then(text=>document.getElementById('result').textContent=text)">Apply</button><p id="result">Not submitted</p></body></html>`)
	}))
	defer target.Close()
	targetURL, _ := url.Parse(target.URL)
	pageURL := "https://example.com:" + targetURL.Port() + "/control"
	policy, err := scope.Compile("allow " + pageURL + "\nallow 127.0.0.1:" + targetURL.Port())
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(target.Certificate())
	previousBoundary, previousAugment, previousResolve := OpenExecutionBoundary, ToolAugment, ToolResolve
	ToolAugment, ToolResolve = nil, nil
	t.Cleanup(func() {
		OpenExecutionBoundary, ToolAugment, ToolResolve = previousBoundary, previousAugment, previousResolve
	})
	OpenExecutionBoundary = func(ctx context.Context, _ RunInfo, workdir string) (*ExecutionSession, error) {
		gateway, err := egress.New(egress.Options{Policy: func(context.Context) (*scope.Policy, error) { return policy, nil }, Roots: roots, Lookup: func(context.Context, string) ([]net.IP, error) { return []net.IP{net.ParseIP("127.0.0.1")}, nil }})
		if err != nil {
			return nil, err
		}
		private, err := os.MkdirTemp("", "browser-gateway-")
		if err != nil {
			_ = gateway.Close()
			return nil, err
		}
		state, err := os.MkdirTemp(workdir, ".executor-")
		if err != nil {
			_ = gateway.Close()
			_ = os.RemoveAll(private)
			return nil, err
		}
		socket, ca := filepath.Join(private, "proxy.sock"), filepath.Join(private, "ca.pem")
		if err := os.WriteFile(ca, gateway.RootPEM(), 0o444); err != nil {
			return nil, err
		}
		listener, err := net.Listen("unix", socket)
		if err != nil {
			return nil, err
		}
		transport, err := egress.ClientTransport(socket, gateway.RootPEM())
		if err != nil {
			return nil, err
		}
		server := &http.Server{Handler: gateway, ReadHeaderTimeout: time.Second}
		go func() { _ = server.Serve(listener) }()
		return &ExecutionSession{SocketPath: socket, ProxyURL: "http://127.0.0.1:18181", CACert: ca, StateDir: state, RelayPath: "/usr/local/bin/kudeta-egress-relay", Transport: transport, Close: func() error {
			transport.CloseIdleConnections()
			_ = server.Close()
			_ = listener.Close()
			_ = gateway.Close()
			_ = os.RemoveAll(private)
			return os.RemoveAll(state)
		}}, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	remote, err := DiscoverBrowserTools(ctx, "playwright-mcp", []string{"--headless", "--isolated", "--executable-path", "/opt/kudeta-browser/chrome"}, nil)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	workdir := t.TempDir()
	newRun := func() ([]actool.CoreTool, func()) {
		wrapped := IsolateBrowserTools(t.Context(), remote, "playwright-mcp", []string{"--headless", "--executable-path", "/opt/kudeta-browser/chrome"}, nil)
		for i, tool := range wrapped {
			wrapped[i] = DecorateTool(tool, tool.Description(), nil)
		}
		wrapped = append(wrapped, actool.DefaultTools()...)
		tools, _, close := AugmentTools(t.Context(), "worker", wrapped)
		return tools, close
	}
	tools, closeRun := newRun()
	defer closeRun()
	call := func(name string, args any) string {
		t.Helper()
		result := runNetworkTool(t, tools, workdir, mcp.ToolName("browser", name), args)
		if result.IsError {
			t.Fatalf("%s failed: %s", name, result.Detail)
		}
		return result.Detail
	}
	readSnapshot := func(detail string) string {
		t.Helper()
		match := regexp.MustCompile(`(?m)^- \[Snapshot\]\(([^)]+)\)`).FindStringSubmatch(detail)
		if len(match) != 2 {
			inline := regexp.MustCompile("(?s)```yaml\n(.*?)\n```").FindStringSubmatch(detail)
			if len(inline) == 2 {
				return inline[1]
			}
			t.Fatalf("browser did not return a snapshot artifact: %s", detail)
		}
		path := match[1]
		if !filepath.IsAbs(path) {
			path = filepath.Join(workdir, path)
		}
		result := runNetworkTool(t, tools, workdir, "Read", map[string]any{"file_path": path})
		if result.IsError {
			t.Fatalf("cannot read the browser snapshot through the agent: %s", result.Detail)
		}
		return result.Detail
	}
	snapshot := call("browser_navigate", map[string]any{"url": pageURL})
	if !strings.Contains(snapshot, "Owned browser control") {
		t.Fatalf("owned TLS page did not load: %s", snapshot)
	}
	snapshot = readSnapshot(snapshot)
	ref := func(role string) string {
		t.Helper()
		match := regexp.MustCompile(role + `[^\n]*\[ref=([^\]]+)\]`).FindStringSubmatch(snapshot)
		if len(match) != 2 {
			t.Fatalf("no observed %s reference in: %s", role, snapshot)
		}
		return match[1]
	}
	inputRef := ref(`textbox "Message"`)
	call("browser_type", map[string]any{"element": "Message", "target": inputRef, "text": "FORM VERIFIED"})
	snapshot = readSnapshot(call("browser_snapshot", map[string]any{}))
	buttonRef := ref(`button "Apply"`)
	call("browser_click", map[string]any{"element": "Apply", "target": buttonRef})
	call("browser_wait_for", map[string]any{"text": "SAVED: FORM VERIFIED"})
	snapshot = readSnapshot(call("browser_snapshot", map[string]any{}))
	if submitted.Load() != "FORM VERIFIED" || !strings.Contains(snapshot, "SAVED: FORM VERIFIED") {
		t.Fatalf("the actual form submission or displayed result was not observed: %s", snapshot)
	}
	call("browser_take_screenshot", map[string]any{"type": "png", "scale": "css", "filename": "control.png"})
	var screenshot string
	if err := filepath.WalkDir(workdir, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && entry.Name() == "control.png" {
			screenshot = path
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(screenshot)
	if err != nil {
		t.Fatal(err)
	}
	image, err := png.Decode(file)
	_ = file.Close()
	if err != nil || image.Bounds().Dx() < 100 || image.Bounds().Dy() < 100 {
		t.Fatalf("invalid browser image: %v", err)
	}
	if dir := os.Getenv("KUDETA_BROWSER_EVIDENCE"); dir != "" {
		data, err := os.ReadFile(screenshot)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "control.png"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "snapshot.txt"), []byte(snapshot), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	call("browser_evaluate", map[string]any{"function": `() => { document.cookie='browserControl=owned; path=/'; }`})
	call("browser_navigate", map[string]any{"url": pageURL + "?cookie_control=first"})
	call("browser_tabs", map[string]any{"action": "new"})
	call("browser_navigate", map[string]any{"url": pageURL + "?cookie_control=tab"})
	second, closeSecond := newRun()
	defer closeSecond()
	opened := runNetworkTool(t, second, workdir, mcp.ToolName("browser", "browser_navigate"), map[string]any{"url": pageURL + "?cookie_control=second"})
	if opened.IsError {
		t.Fatal(opened.Detail)
	}
	for label, want := range map[string]string{"first": "owned", "tab": "owned", "second": ""} {
		if got, observed := cookies.Load(label); !observed || got != want {
			t.Fatalf("origin observed cookie for %s = %v (observed=%v), want %q", label, got, observed, want)
		}
	}
	parentNS, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	processes, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	browsers, sandboxedRenderers := 0, 0
	namespaces := map[string]bool{}
	seccomp := regexp.MustCompile(`(?m)^Seccomp:\s+2$`)
	parentStatus, err := os.ReadFile("/proc/self/status")
	if err != nil || seccomp.Match(parentStatus) {
		t.Fatalf("the unconfined parent must be the negative seccomp control: %v", err)
	}
	var browserPIDs []string
	for _, process := range processes {
		command, err := os.ReadFile(filepath.Join("/proc", process.Name(), "cmdline"))
		if err != nil || !strings.HasPrefix(string(command), "/opt/kudeta-browser/") {
			continue
		}
		browserPIDs = append(browserPIDs, process.Name())
		if strings.Contains(string(command), "--type=renderer") {
			status, err := os.ReadFile(filepath.Join("/proc", process.Name(), "status"))
			if err == nil && seccomp.Match(status) {
				sandboxedRenderers++
			}
		}
		if !strings.HasPrefix(string(command), "/opt/kudeta-browser/chrome\x00") || strings.Contains(string(command), "--type=") {
			continue
		}
		namespace, err := os.Readlink(filepath.Join("/proc", process.Name(), "ns/net"))
		if err != nil || namespace == parentNS {
			t.Fatalf("Chromium inherited the control-plane network: %v", err)
		}
		browsers++
		namespaces[namespace] = true
	}
	if browsers != 2 || len(namespaces) != 2 || sandboxedRenderers == 0 {
		for _, process := range processes {
			comm, _ := os.ReadFile(filepath.Join("/proc", process.Name(), "comm"))
			if !strings.Contains(string(comm), "chrome") {
				continue
			}
			command, commandErr := os.ReadFile(filepath.Join("/proc", process.Name(), "cmdline"))
			status, _ := os.ReadFile(filepath.Join("/proc", process.Name(), "status"))
			fields := regexp.MustCompile(`(?m)^(Uid|NSpid|Seccomp|NoNewPrivs):.*$`).FindAll(status, -1)
			t.Logf("pid=%s comm=%q command-prefix=%q command-error=%v sandbox=%q", process.Name(), comm, command[:min(len(command), 100)], commandErr, fields)
		}
		t.Fatalf("browser isolation incomplete: browsers=%d namespaces=%d seccomp renderers=%d", browsers, len(namespaces), sandboxedRenderers)
	}
	before := hits.Load()
	blocked := runNetworkTool(t, tools, workdir, mcp.ToolName("browser", "browser_navigate"), map[string]any{"url": pageURL + "/redirect"})
	if hits.Load() <= before || outsideHits.Load() != 0 {
		t.Fatal("redirect did not reach its control or escaped the task scope")
	}
	if blocked.IsError {
		t.Fatalf("browser did not reach the gateway's denial page: %s", blocked.Detail)
	}
	if denied := readSnapshot(blocked.Detail); !strings.Contains(denied, "KUDETA egress: scope denied") {
		t.Fatalf("the displayed page is not the gateway denial: %s", denied)
	}
	closeSecond()
	closeRun()
	closed := runNetworkTool(t, tools, workdir, mcp.ToolName("browser", "browser_navigate"), map[string]any{"url": pageURL})
	if !closed.IsError {
		t.Fatal("closed browser run opened another browser")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		alive := 0
		for _, pid := range browserPIDs {
			command, _ := os.ReadFile(filepath.Join("/proc", pid, "cmdline"))
			if strings.HasPrefix(string(command), "/opt/kudeta-browser/") {
				alive++
			}
		}
		if alive == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d owned Chromium processes survived cleanup", alive)
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("browsers=%d; private network namespaces=%d; seccomp renderers=%d; allowed origin requests=%d; outside requests=%d; form, PNG, tabs, profile isolation, redirect denial and complete process cleanup verified", browsers, len(namespaces), sandboxedRenderers, hits.Load(), outsideHits.Load())
}

func TestWebSearchLiveRuntime(t *testing.T) {
	if os.Getenv("KUDETA_WEB_SEARCH_SMOKE") != "1" {
		t.Skip("opt-in external provider smoke")
	}
	base := appendWebSearch(nil, WebSearchOpts{Enabled: true, Backend: "ddgs"})
	tools, _, close := AugmentTools(t.Context(), "worker", base)
	defer close()
	result := runNetworkTool(t, tools, t.TempDir(), "web_search", map[string]any{"query": "site:go.dev Go documentation", "limit": 3})
	if result.IsError {
		t.Fatal(result.Detail)
	}
	start, end := strings.Index(result.Detail, "{"), strings.LastIndex(result.Detail, "}")
	if start < 0 || end < start {
		t.Fatal("search returned no structured result")
	}
	var payload struct {
		Results []actool.SearchResult `json:"results"`
	}
	if err := json.Unmarshal([]byte(result.Detail[start:end+1]), &payload); err != nil {
		t.Fatal(err)
	}
	matched := false
	for _, source := range payload.Results {
		u, err := url.Parse(source.URL)
		if err == nil && u.Hostname() == "go.dev" && source.Title != "" {
			matched = true
		}
		t.Logf("source: %s | %s", source.Title, source.URL)
	}
	if !matched {
		t.Fatal("no grounded go.dev source was returned")
	}
}
