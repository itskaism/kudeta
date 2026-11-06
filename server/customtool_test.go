// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/egress"
	"github.com/itskaism/kudeta/scope"
)

// Command templates are shell-quoted, so an injected parameter stays one word.
func TestRenderTemplateCommand(t *testing.T) {
	got := renderTemplate("nmap -p {ports} {target}", map[string]any{
		"target": "10.0.0.1; rm -rf /",
		"ports":  []any{80.0, 443.0},
	}, shellQuote)
	if !strings.Contains(got, `'10.0.0.1; rm -rf /'`) {
		t.Fatalf("target not shell-quoted: %q", got)
	}
	if strings.Contains(got, "{target}") || strings.Contains(got, "{ports}") {
		t.Fatalf("placeholders not replaced: %q", got)
	}
}

// HTTP templates are literal: braces inside a value must survive.
func TestRenderTemplateHTTP(t *testing.T) {
	got := renderTemplate("https://x/submit?flag={flag}", map[string]any{"flag": "CTF{abc}"}, identity)
	if got != "https://x/submit?flag=CTF{abc}" {
		t.Fatalf("http render: %q", got)
	}
}

func TestScalarStr(t *testing.T) {
	cases := []struct {
		value any
		want  string
		ok    bool
	}{
		{"hi", "hi", true},
		{true, "true", true},
		{float64(80), "80", true},
		{float64(1.5), "1.5", true},
		{[]any{1, 2}, "", false},
		{map[string]any{}, "", false},
	}
	for _, c := range cases {
		got, ok := scalarStr(c.value)
		if ok != c.ok || (ok && got != c.want) {
			t.Fatalf("scalarStr(%v) = (%q,%v), want (%q,%v)", c.value, got, ok, c.want, c.ok)
		}
	}
}

func TestEnsureSchema(t *testing.T) {
	schema := ensureSchema(nil)
	props, _ := schema["properties"].(map[string]any)
	if _, ok := props["args"]; !ok {
		t.Fatalf("empty schema should default to args: %v", schema)
	}
	raw := json.RawMessage(`{"type":"object","properties":{"target":{"type":"string"}}}`)
	passthrough := ensureSchema(raw)
	props, _ = passthrough["properties"].(map[string]any)
	if _, ok := props["target"]; !ok {
		t.Fatalf("non-empty schema should pass through: %v", passthrough)
	}
}

func TestShellQuote(t *testing.T) {
	if got := shellQuote("a'b"); got != `'a'\''b'` {
		t.Fatalf("shellQuote(a'b) = %q", got)
	}
}

func TestExecPythonCannotFallBackToHostRuntime(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "must-not-execute")
	code := "open(" + strconv.Quote(marker) + ", 'w').write('leaked')"
	if _, err := execPython(context.Background(), "/usr/bin/python3", "test", code, nil, dir, nil, time.Second); err == nil {
		t.Fatal("script executed without an isolated executor")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("host runtime wrote the marker: %v", err)
	}
}

// The HTTP executor renders method-independent templates and reports the
// status plus body it received.
func TestRunHTTPTool(t *testing.T) {
	var gotMethod, gotAuth, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotAuth = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	execRaw, _ := json.Marshal(map[string]any{
		"method":  "POST",
		"url":     srv.URL + "/submit?flag={flag}",
		"headers": map[string]string{"Authorization": "Bearer {token}"},
		"body":    `{"flag":"{flag}"}`,
	})
	res, err := (&Server{}).runHTTPTool(context.Background(), execRaw,
		map[string]any{"flag": "CTF{x}", "token": "sekret"}, approvedHTTPContext(t, srv.URL))
	if err != nil {
		t.Fatalf("runHTTPTool: %v", err)
	}
	if res.IsError || len(res.Content) == 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
	var out struct {
		Status int    `json:"status"`
		Body   string `json:"body"`
	}
	_ = json.Unmarshal([]byte(res.Content[0].Text), &out)

	if gotMethod != "POST" || gotAuth != "Bearer sekret" || gotBody != `{"flag":"CTF{x}"}` {
		t.Fatalf("request not rendered: method=%q auth=%q body=%q", gotMethod, gotAuth, gotBody)
	}
	if out.Status != 201 || !strings.Contains(out.Body, `"ok":true`) {
		t.Fatalf("response not captured: %+v", out)
	}
}

func TestDetectPython(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 unavailable")
	}
	if detectPython() == "" {
		t.Fatal("detectPython returned empty despite python3 on PATH")
	}
}

func TestHTTPToolPreservesStructuredTruncation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", 1<<20)+"END-OF-RESPONSE")
	}))
	defer srv.Close()
	input, _ := json.Marshal(map[string]any{"url": srv.URL})
	res, err := (&Server{}).runHTTPTool(context.Background(), input, nil, approvedHTTPContext(t, srv.URL))
	if err != nil || res.IsError {
		t.Fatalf("fetch failed: %+v %v", res, err)
	}
	var record struct {
		Status    int    `json:"status"`
		Body      string `json:"body"`
		Truncated bool   `json:"truncated"`
	}
	if err := json.Unmarshal([]byte(res.Flatten()), &record); err != nil {
		t.Fatalf("capture corrupted JSON: %v", err)
	}
	if record.Status != 200 || !record.Truncated || strings.Contains(record.Body, "END-OF-RESPONSE") {
		t.Fatalf("partial response was misrepresented: status=%d truncated=%v", record.Status, record.Truncated)
	}
}

func TestHTTPToolCannotFallBackToDirectClient(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	input, _ := json.Marshal(map[string]string{"url": srv.URL})
	res, err := (&Server{}).runHTTPTool(context.Background(), input, nil, nil)
	if err != nil || !res.IsError {
		t.Fatalf("unapproved execution not blocked: %+v %v", res, err)
	}
	if hits.Load() != 0 {
		t.Fatal("HTTP executor bypassed its approved gateway")
	}
}

func approvedHTTPContext(t *testing.T, target string) *actool.ToolContext {
	t.Helper()
	policy, err := scope.Compile("allow " + target)
	if err != nil {
		t.Fatal(err)
	}
	gateway, err := egress.New(egress.Options{Policy: func(context.Context) (*scope.Policy, error) { return policy, nil }})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "kudeta-http-test-")
	if err != nil {
		t.Fatal(err)
	}
	socket, ca := filepath.Join(dir, "p.sock"), filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(ca, gateway.RootPEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: gateway, ReadHeaderTimeout: time.Second}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close(); _ = listener.Close(); _ = gateway.Close(); _ = os.RemoveAll(dir) })
	return &actool.ToolContext{WorkingDir: dir, Env: []string{"KUDETA_EGRESS_SOCKET=" + socket, "KUDETA_EGRESS_CA=" + ca}}
}
