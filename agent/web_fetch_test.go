// SPDX-License-Identifier: AGPL-3.0-or-later
package agent

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
)

func installMockExecutionTransport(t *testing.T, tr http.RoundTripper) {
	t.Helper()
	prev := OpenExecutionBoundary
	t.Cleanup(func() { OpenExecutionBoundary = prev })
	OpenExecutionBoundary = func(_ context.Context, _ RunInfo, dir string) (*ExecutionSession, error) {
		return &ExecutionSession{
			SocketPath: filepath.Join(dir, "mock.sock"),
			StateDir:   dir,
			Transport:  tr,
			Close:      func() error { return nil },
		}, nil
	}
}

func newTaskWebFetchTool(t *testing.T, tr http.RoundTripper) (actool.CoreTool, *actool.ToolContext, func()) {
	t.Helper()
	installMockExecutionTransport(t, tr)
	ctx := WithRunInfo(context.Background(), RunInfo{TaskID: 7})
	tools, cleanup := applyExecutionBoundary(ctx, []actool.CoreTool{newWebFetchBaseTool()})
	dir := t.TempDir()
	return tools[0], &actool.ToolContext{WorkingDir: dir}, cleanup
}

func callWebFetchJSON(t *testing.T, tool actool.CoreTool, tc *actool.ToolContext, payload map[string]any) actool.Result {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	res, err := tool.Call(context.Background(), raw, tc)
	if err != nil {
		t.Fatalf("unexpected tool error: %v", err)
	}
	return res
}

func TestWebFetchSchemaAndDescription(t *testing.T) {
	base := executionBaseTools(nil)
	var baseFetch actool.CoreTool
	for _, tool := range base {
		if executionName(tool.Name()) == "webfetch" {
			baseFetch = tool
			break
		}
	}
	if baseFetch == nil {
		t.Fatal("executionBaseTools did not include WebFetch")
	}

	tools, cleanup := applyExecutionBoundary(context.Background(), []actool.CoreTool{stubTool{name: "WebFetch"}})
	defer cleanup()
	wrapped := tools[0]

	for _, candidate := range []actool.CoreTool{baseFetch, wrapped} {
		if !strings.Contains(candidate.Description(), "Markdown") {
			t.Errorf("Description missing Markdown guidance: %q", candidate.Description())
		}
		if candidate.Prompt() != "" {
			t.Errorf("Prompt must be empty to avoid duplicating webFetchDescription for %s, got %q", candidate.Name(), candidate.Prompt())
		}
		reg := actool.NewRegistry(candidate)
		for _, schema := range reg.Schemas() {
			if strings.Count(schema.Description, "Fetch an HTTP(S) URL through the engagement gateway") != 1 {
				t.Errorf("%s schema description duplicated: %q", candidate.Name(), schema.Description)
			}
		}
		props, _ := candidate.InputSchema()["properties"].(map[string]any)
		for _, field := range []string{"url", "extract", "raw", "start_line", "max_lines", "headers"} {
			if props[field] == nil {
				t.Errorf("%s schema missing %q property", candidate.Name(), field)
			}
		}
	}
}

func TestWebFetchHTMLToMarkdown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Server", "KudetaTest/1.0")
		fmt.Fprint(w, `<!doctype html>
<html>
<head>
  <title>Ignored Head Title</title>
  <style>body { color: red; }</style>
  <script>const leak = "NO_HEAD_SCRIPT";</script>
</head>
<body>
  <h1>Main Heading</h1>
  <h2>Details</h2>
  <p>Read <a href="https://example.com/docs">the docs</a> or <a href="/guide">local guide</a> with <code>fmt.Println()</code> and <strong>bold text</strong>.</p>
  <ul>
    <li>Alpha
      <ul><li>Nested Item</li></ul>
    </li>
    <li>Beta</li>
  </ul>
  <ol>
    <li>Step one</li>
    <li>Step two</li>
  </ol>
  <blockquote><p>Security first</p></blockquote>
  <pre><code class="language-go">func main() {
    println("hi")
}</code></pre>
  <table>
    <thead><tr><th>Header A</th><th>Header B</th></tr></thead>
    <tbody><tr><td>Cell 1</td><td>Cell 2</td></tr></tbody>
  </table>
  <script>alert("NO_BODY_SCRIPT")</script>
  <style>.x{display:none}</style>
  <svg><text>NO_SVG_TEXT</text></svg>
  <noscript>NO_NOSCRIPT_TEXT</noscript>
  <template><p>NO_TEMPLATE_TEXT</p></template>
  <div hidden>NO_HIDDEN_TEXT</div>
</body>
</html>`)
	}))
	defer srv.Close()

	tool, tc, cleanup := newTaskWebFetchTool(t, srv.Client().Transport)
	defer cleanup()

	res := callWebFetchJSON(t, tool, tc, map[string]any{"url": srv.URL})
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.Flatten())
	}
	out := res.Flatten()
	for _, want := range []string{
		"URL: " + srv.URL,
		"Status: 200 OK",
		"Content-Type: text/html",
		"Server: KudetaTest/1.0",
		"Method: markdown",
		"Lines: 1-",
		"# Main Heading",
		"## Details",
		"[the docs](https://example.com/docs)",
		"[local guide](/guide)",
		"`fmt.Println()`",
		"**bold text**",
		"- Alpha",
		"  - Nested Item",
		"- Beta",
		"1. Step one",
		"2. Step two",
		"> Security first",
		"```go\nfunc main() {\n    println(\"hi\")\n}\n```",
		"| Header A | Header B |",
		"| --- | --- |",
		"| Cell 1 | Cell 2 |",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\n--- full output ---\n%s", want, out)
		}
	}
	for _, forbidden := range []string{
		"NO_HEAD_SCRIPT", "NO_BODY_SCRIPT", "NO_SVG_TEXT",
		"NO_NOSCRIPT_TEXT", "NO_TEMPLATE_TEXT", "NO_HIDDEN_TEXT",
		"body { color: red; }",
	} {
		if strings.Contains(out, forbidden) {
			t.Errorf("output leaked stripped element content %q\n--- full output ---\n%s", forbidden, out)
		}
	}
}

func TestWebFetchExtractRawAndPagination(t *testing.T) {
	htmlBody := `<!doctype html>
<html>
<head>
  <meta name="generator" content="KudetaCMS 2.1">
  <meta name="csrf-token" content="meta-tok-99">
  <script src="/static/app.bundle.js"></script>
</head>
<body>
  <!-- staging debug build: v42 -->
  <h1>Login Portal</h1>
  <p>Sign in below.</p>
  <form method="post" action="/auth/login">
    <input type="text" name="username">
    <input type="password" name="password">
    <input type="hidden" name="csrf" value="tok_secret_123">
  </form>
  <script>
    fetch("/api/v1/session");
    const adminUrl = "/internal/admin/flags";
    const ext = "https://api.example.com/v2/profile";
  </script>
</body>
</html>`

	var multiLines []string
	for i := 1; i <= 20; i++ {
		multiLines = append(multiLines, fmt.Sprintf("line-%02d", i))
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/lines":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			fmt.Fprint(w, strings.Join(multiLines, "\n"))
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, htmlBody)
		}
	}))
	defer srv.Close()

	tool, tc, cleanup := newTaskWebFetchTool(t, srv.Client().Transport)
	defer cleanup()

	t.Run("extract", func(t *testing.T) {
		res := callWebFetchJSON(t, tool, tc, map[string]any{"url": srv.URL, "extract": true})
		if res.IsError {
			t.Fatalf("extract failed: %s", res.Flatten())
		}
		out := res.Flatten()
		for _, want := range []string{
			"Method: extract",
			"# Login Portal",
			"## Extracted HTML Recon",
			"<!-- staging debug build: v42 -->",
			"/static/app.bundle.js",
			`POST /auth/login (inputs: username[text], password[password], csrf[hidden]="tok_secret_123")`,
			"generator: KudetaCMS 2.1",
			"csrf-token: meta-tok-99",
			"/api/v1/session",
			"/internal/admin/flags",
			"https://api.example.com/v2/profile",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("extract output missing %q\n--- full output ---\n%s", want, out)
			}
		}
	})

	t.Run("raw", func(t *testing.T) {
		res := callWebFetchJSON(t, tool, tc, map[string]any{"url": srv.URL, "raw": true})
		if res.IsError {
			t.Fatalf("raw failed: %s", res.Flatten())
		}
		out := res.Flatten()
		if !strings.Contains(out, "Method: raw") || !strings.Contains(out, "<form method=\"post\" action=\"/auth/login\">") {
			t.Fatalf("raw mode did not preserve raw HTML:\n%s", out)
		}
	})

	t.Run("pagination", func(t *testing.T) {
		res := callWebFetchJSON(t, tool, tc, map[string]any{
			"url":        srv.URL + "/lines",
			"start_line": 5,
			"max_lines":  3,
		})
		if res.IsError {
			t.Fatalf("pagination failed: %s", res.Flatten())
		}
		out := res.Flatten()
		for _, want := range []string{"Lines: 5-7/20", "start_line=8", "line-05\nline-06\nline-07"} {
			if !strings.Contains(out, want) {
				t.Errorf("paginated output missing %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, "line-04") || strings.Contains(out, "line-08") {
			t.Errorf("paginated output leaked lines outside slice:\n%s", out)
		}

		pastEnd := callWebFetchJSON(t, tool, tc, map[string]any{
			"url":        srv.URL + "/lines",
			"start_line": 99,
		})
		if pastEnd.IsError || !strings.Contains(pastEnd.Flatten(), "Lines: 0-0/20") {
			t.Fatalf("out-of-range start_line unexpected result:\n%s", pastEnd.Flatten())
		}
	})
}

func TestWebFetchCharsetDecoding(t *testing.T) {
	// ISO-8859-1 bytes for "Café £100 über"
	latin1HTML := []byte("<html><body><p>Caf\xe9 \xa3100 \xfcber</p></body></html>")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/latin1" {
			w.Header().Set("Content-Type", "text/html; charset=latin1")
		} else {
			w.Header().Set("Content-Type", "text/html; charset=ISO-8859-1")
		}
		_, _ = w.Write(latin1HTML)
	}))
	defer srv.Close()

	tool, tc, cleanup := newTaskWebFetchTool(t, srv.Client().Transport)
	defer cleanup()

	for _, path := range []string{"/iso", "/latin1"} {
		res := callWebFetchJSON(t, tool, tc, map[string]any{"url": srv.URL + path})
		if res.IsError {
			t.Fatalf("charset fetch %s failed: %s", path, res.Flatten())
		}
		if !strings.Contains(res.Flatten(), "Café £100 über") {
			t.Fatalf("charset %s not decoded to UTF-8:\n%s", path, res.Flatten())
		}
	}
}

func TestWebFetchHeadersAndBrowserDefaults(t *testing.T) {
	var gotHeaders http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeaders = r.Header.Clone()
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "ok")
	}))
	defer srv.Close()

	tool, tc, cleanup := newTaskWebFetchTool(t, srv.Client().Transport)
	defer cleanup()

	res := callWebFetchJSON(t, tool, tc, map[string]any{"url": srv.URL})
	if res.IsError {
		t.Fatalf("default headers fetch failed: %s", res.Flatten())
	}
	if !strings.Contains(gotHeaders.Get("User-Agent"), "Chrome/136.0.0.0") {
		t.Errorf("User-Agent = %q, want modern Chrome UA", gotHeaders.Get("User-Agent"))
	}
	if gotHeaders.Get("Sec-Fetch-Dest") != "document" || gotHeaders.Get("Sec-Fetch-Mode") != "navigate" || gotHeaders.Get("Sec-Fetch-Site") != "none" {
		t.Errorf("unexpected Sec-Fetch headers: %+v", gotHeaders)
	}
	if gotHeaders.Get("Accept-Language") != defaultBrowserAcceptLang {
		t.Errorf("Accept-Language = %q", gotHeaders.Get("Accept-Language"))
	}

	// Custom headers override defaults in task mode.
	res = callWebFetchJSON(t, tool, tc, map[string]any{
		"url": srv.URL,
		"headers": map[string]string{
			"User-Agent":    "AuthorizedScanner/2.0",
			"X-Test-Header": "present",
		},
	})
	if res.IsError {
		t.Fatalf("custom headers fetch failed: %s", res.Flatten())
	}
	if gotHeaders.Get("User-Agent") != "AuthorizedScanner/2.0" || gotHeaders.Get("X-Test-Header") != "present" {
		t.Errorf("custom headers not applied: %+v", gotHeaders)
	}

	// Forbidden hop-by-hop and control headers must be rejected.
	for _, bad := range []string{
		"Host", "Connection", "Keep-Alive", "Proxy-Authorization",
		"Proxy-Connection", "Transfer-Encoding", "Content-Length", "TE", "Trailer", "Upgrade",
	} {
		res := callWebFetchJSON(t, tool, tc, map[string]any{
			"url":     srv.URL,
			"headers": map[string]string{bad: "evil"},
		})
		if !res.IsError {
			t.Errorf("forbidden header %q was admitted", bad)
		}
	}
}

func TestWebFetchRedirectSecurityAndCookieJar(t *testing.T) {
	t.Run("refuses HTTPS to HTTP downgrade", func(t *testing.T) {
		var httpHits atomic.Int32
		plainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpHits.Add(1)
			fmt.Fprint(w, "DOWNGRADED")
		}))
		defer plainSrv.Close()

		tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, plainSrv.URL+"/downgraded", http.StatusFound)
		}))
		defer tlsSrv.Close()

		tool, tc, cleanup := newTaskWebFetchTool(t, tlsSrv.Client().Transport)
		defer cleanup()

		res := callWebFetchJSON(t, tool, tc, map[string]any{"url": tlsSrv.URL})
		if !res.IsError {
			t.Fatalf("HTTPS->HTTP downgrade was allowed: %s", res.Flatten())
		}
		if !strings.Contains(res.Flatten(), "HTTPS -> HTTP") {
			t.Errorf("missing downgrade diagnostic: %s", res.Flatten())
		}
		if httpHits.Load() != 0 {
			t.Fatalf("HTTP target received %d request(s) after downgrade refusal", httpHits.Load())
		}
	})

	t.Run("cross-origin strips sensitive headers and cookies", func(t *testing.T) {
		var destHeaders http.Header
		dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			destHeaders = r.Header.Clone()
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "DEST-OK")
		}))
		defer dest.Close()

		src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.SetCookie(w, &http.Cookie{Name: "origin_a_sid", Value: "secret-a", Path: "/"})
			http.Redirect(w, r, dest.URL+"/landing", http.StatusFound)
		}))
		defer src.Close()

		tool, tc, cleanup := newTaskWebFetchTool(t, src.Client().Transport)
		defer cleanup()

		res := callWebFetchJSON(t, tool, tc, map[string]any{
			"url": src.URL + "/start",
			"headers": map[string]string{
				"Authorization": "Bearer top-secret",
				"Cookie":        "caller_cookie=secret",
				"Referer":       src.URL + "/from",
			},
		})
		if res.IsError {
			t.Fatalf("cross-origin redirect failed: %s", res.Flatten())
		}
		if destHeaders.Get("Authorization") != "" {
			t.Errorf("Authorization leaked cross-origin: %q", destHeaders.Get("Authorization"))
		}
		if destHeaders.Get("Cookie") != "" {
			t.Errorf("Cookie leaked cross-origin: %q", destHeaders.Get("Cookie"))
		}
		if destHeaders.Get("Referer") != "" {
			t.Errorf("Referer leaked cross-origin: %q", destHeaders.Get("Referer"))
		}
		if !strings.Contains(res.Flatten(), "redirected from "+src.URL+"/start") {
			t.Errorf("envelope missing redirect note:\n%s", res.Flatten())
		}
	})

	t.Run("same-origin retains cookie jar and respects redirect cap", func(t *testing.T) {
		var hops atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/login":
				http.SetCookie(w, &http.Cookie{Name: "sid", Value: "run-cookie-1", Path: "/"})
				http.Redirect(w, r, "/dashboard", http.StatusFound)
			case "/dashboard", "/profile":
				c, err := r.Cookie("sid")
				if err != nil {
					http.Error(w, "missing cookie", http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "text/plain")
				fmt.Fprintf(w, "path=%s sid=%s", r.URL.Path, c.Value)
			case "/loop":
				n := hops.Add(1)
				http.Redirect(w, r, fmt.Sprintf("/loop?n=%d", n), http.StatusFound)
			}
		}))
		defer srv.Close()

		tool, tc, cleanup := newTaskWebFetchTool(t, srv.Client().Transport)
		defer cleanup()

		res := callWebFetchJSON(t, tool, tc, map[string]any{"url": srv.URL + "/login"})
		if res.IsError || !strings.Contains(res.Flatten(), "path=/dashboard sid=run-cookie-1") {
			t.Fatalf("same-origin redirect cookie lost:\n%s", res.Flatten())
		}

		res2 := callWebFetchJSON(t, tool, tc, map[string]any{"url": srv.URL + "/profile"})
		if res2.IsError || !strings.Contains(res2.Flatten(), "path=/profile sid=run-cookie-1") {
			t.Fatalf("same-origin jar cookie not retained across calls:\n%s", res2.Flatten())
		}

		loopRes := callWebFetchJSON(t, tool, tc, map[string]any{"url": srv.URL + "/loop"})
		if !loopRes.IsError || !strings.Contains(loopRes.Flatten(), "maximum redirect limit") {
			t.Fatalf("redirect loop not bounded:\n%s", loopRes.Flatten())
		}
	})
}

func TestWebFetchBotWallAndSPAShellDetection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/cf":
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `<html><head><title>Just a moment...</title></head><body><div id="cf-browser-verification">Checking your browser before accessing target.</div><script src="/cdn-cgi/challenge-platform/h/b/orchestrate/chl_page/v1"></script></body></html>`)
		case "/spa":
			fmt.Fprint(w, `<!doctype html><html><head><title>App</title></head><body><div id="root"></div><script src="/assets/main.js"></script></body></html>`)
		case "/normal":
			fmt.Fprint(w, `<!doctype html><html><head><title>Docs</title></head><body><h1>Welcome</h1><p>This static documentation page renders cleanly without a browser.</p><script src="/analytics.js"></script></body></html>`)
		}
	}))
	defer srv.Close()

	tool, tc, cleanup := newTaskWebFetchTool(t, srv.Client().Transport)
	defer cleanup()

	cf := callWebFetchJSON(t, tool, tc, map[string]any{"url": srv.URL + "/cf"})
	if !cf.IsError {
		t.Fatalf("expected IsError=true for HTTP 403 challenge page")
	}
	if !strings.Contains(cf.Flatten(), "Method: blocked") || !strings.Contains(cf.Flatten(), "isolated browser tool") {
		t.Fatalf("Cloudflare challenge not flagged as blocked:\n%s", cf.Flatten())
	}

	spa := callWebFetchJSON(t, tool, tc, map[string]any{"url": srv.URL + "/spa"})
	if spa.IsError {
		t.Fatalf("HTTP 200 SPA shell should not set IsError=true: %s", spa.Flatten())
	}
	if !strings.Contains(spa.Flatten(), "Method: blocked") || !strings.Contains(spa.Flatten(), "isolated browser tool") {
		t.Fatalf("empty SPA shell not flagged as blocked:\n%s", spa.Flatten())
	}

	normal := callWebFetchJSON(t, tool, tc, map[string]any{"url": srv.URL + "/normal"})
	if normal.IsError || !strings.Contains(normal.Flatten(), "Method: markdown") {
		t.Fatalf("normal static page falsely flagged:\n%s", normal.Flatten())
	}
}

func TestWebFetchJSONImagePDFAndBinary(t *testing.T) {
	// Create a valid 4x3 PNG image.
	img := image.NewRGBA(image.Rect(0, 0, 4, 3))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	pngBytes := pngBuf.Bytes()

	// Create 64 KiB of invalid UTF-8 binary payload.
	binBytes := bytes.Repeat([]byte{0xff, 0xfe, 0x00, 0x81}, 16<<10)
	pdfBytes := []byte("%PDF-1.4\n1 0 obj << /Type /Catalog >> endobj\n%%EOF\n")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/json":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"service":"kudeta","nested":{"ok":true}}`)
		case "/img":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case "/bin":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(binBytes)))
			_, _ = w.Write(binBytes)
		case "/doc.pdf":
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = w.Write(pdfBytes)
		}
	}))
	defer srv.Close()

	tool, tc, cleanup := newTaskWebFetchTool(t, srv.Client().Transport)
	defer cleanup()

	t.Run("json pretty print", func(t *testing.T) {
		res := callWebFetchJSON(t, tool, tc, map[string]any{"url": srv.URL + "/json"})
		if res.IsError {
			t.Fatalf("json failed: %s", res.Flatten())
		}
		out := res.Flatten()
		if !strings.Contains(out, "Method: json") || !strings.Contains(out, "  \"service\": \"kudeta\"") {
			t.Fatalf("JSON not pretty printed:\n%s", out)
		}
	})

	t.Run("image saved with inspect_image hint", func(t *testing.T) {
		res := callWebFetchJSON(t, tool, tc, map[string]any{"url": srv.URL + "/img"})
		if res.IsError {
			t.Fatalf("image failed: %s", res.Flatten())
		}
		out := res.Flatten()
		for _, want := range []string{
			"Method: image",
			"Dimensions: 4x3",
			".kudeta-artifacts/fetch-",
			"inspect_image(path=",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("image output missing %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, "IHDR") {
			t.Errorf("image output dumped raw PNG binary bytes:\n%s", out)
		}
		matches, err := filepath.Glob(filepath.Join(tc.WorkingDir, ".kudeta-artifacts", "fetch-*.png"))
		if err != nil || len(matches) != 1 {
			t.Fatalf("expected 1 saved PNG artifact, got %v (%v)", matches, err)
		}
		disk, err := os.ReadFile(matches[0])
		if err != nil || !bytes.Equal(disk, pngBytes) {
			t.Fatalf("saved PNG bytes mismatch: err=%v len=%d", err, len(disk))
		}
	})

	t.Run("binary skipped without UTF-8 corruption", func(t *testing.T) {
		res := callWebFetchJSON(t, tool, tc, map[string]any{"url": srv.URL + "/bin"})
		if res.IsError {
			t.Fatalf("binary failed: %s", res.Flatten())
		}
		out := res.Flatten()
		for _, want := range []string{
			"Method: binary",
			"Content-Type: application/octet-stream",
			fmt.Sprintf("Content-Length: %d bytes", len(binBytes)),
			"binary content skipped",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("binary output missing %q:\n%s", want, out)
			}
		}
		if strings.ContainsRune(out, 0) || strings.Contains(out, "\xff") {
			t.Errorf("binary output leaked raw bytes:\n%q", out)
		}
	})

	t.Run("pdf handled cleanly without raw binary dump", func(t *testing.T) {
		res := callWebFetchJSON(t, tool, tc, map[string]any{"url": srv.URL + "/doc.pdf"})
		if res.IsError {
			t.Fatalf("pdf failed: %s", res.Flatten())
		}
		out := res.Flatten()
		if !strings.Contains(out, "Method: pdf") {
			t.Fatalf("expected Method: pdf:\n%s", out)
		}
		if strings.Contains(out, "%PDF-1.4") {
			t.Fatalf("PDF dumped raw PDF bytes:\n%s", out)
		}
	})
}

type errRoundTripper struct{ err error }

func (e errRoundTripper) RoundTrip(*http.Request) (*http.Response, error) { return nil, e.err }

func TestWebFetchDiagnosticsNeverLeakSecrets(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "dns failure",
			err:  &url.Error{Op: "Get", URL: "https://user:supersecret@proxy.internal/x", Err: &net.DNSError{Err: "no such host", Name: "example.invalid"}},
			want: "DNS lookup failed",
		},
		{
			name: "tls failure",
			err:  &url.Error{Op: "Get", URL: "https://user:supersecret@proxy.internal/x", Err: x509.UnknownAuthorityError{}},
			want: "TLS handshake/certificate verification failed",
		},
		{
			name: "timeout",
			err:  &url.Error{Op: "Get", URL: "https://user:supersecret@proxy.internal/x", Err: context.DeadlineExceeded},
			want: "timed out",
		},
		{
			name: "connection refused",
			err:  &url.Error{Op: "Get", URL: "https://user:supersecret@proxy.internal/x", Err: syscall.ECONNREFUSED},
			want: "connection refused or reset",
		},
		{
			name: "opaque proxy credential error",
			err:  errors.New("proxyconnect tcp: http://admin:supersecret@10.0.0.5:8080 failed"),
			want: "no direct retry was attempted",
		},
		{
			name: "tls record error",
			err:  tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"},
			want: "TLS handshake/certificate verification failed",
		},
	}

	for _, tcCase := range cases {
		t.Run(tcCase.name, func(t *testing.T) {
			tool, tc, cleanup := newTaskWebFetchTool(t, errRoundTripper{err: tcCase.err})
			defer cleanup()
			res := callWebFetchJSON(t, tool, tc, map[string]any{"url": "https://example.com"})
			if !res.IsError {
				t.Fatal("expected error result")
			}
			out := res.Flatten()
			if !strings.Contains(out, tcCase.want) {
				t.Errorf("diagnostic = %q, want substring %q", out, tcCase.want)
			}
			for _, secret := range []string{"supersecret", "proxy.internal", "10.0.0.5:8080"} {
				if strings.Contains(out, secret) {
					t.Errorf("diagnostic leaked sensitive string %q: %q", secret, out)
				}
			}
		})
	}
}

func TestWebFetchUnscopedChatPublicModeAndIsolation(t *testing.T) {
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<html><body><h1>Public Docs</h1><p>Safe read-only content.</p></body></html>")
	}))
	defer tlsSrv.Close()

	prevExec, prevPublic := OpenExecutionBoundary, OpenPublicFetchBoundary
	t.Cleanup(func() {
		OpenExecutionBoundary, OpenPublicFetchBoundary = prevExec, prevPublic
	})

	var execHits, publicHits atomic.Int32
	OpenExecutionBoundary = func(_ context.Context, info RunInfo, dir string) (*ExecutionSession, error) {
		execHits.Add(1)
		if info.TaskID <= 0 {
			return nil, errors.New("external execution requires an authorized task; unscoped chat is offline")
		}
		return &ExecutionSession{
			SocketPath: filepath.Join(dir, "task.sock"),
			StateDir:   dir,
			Transport:  tlsSrv.Client().Transport,
			Close:      func() error { return nil },
		}, nil
	}
	OpenPublicFetchBoundary = func(_ context.Context, info RunInfo) (http.RoundTripper, func() error, error) {
		publicHits.Add(1)
		if info.TaskID > 0 {
			return nil, nil, errors.New("public fetch forbidden for tasks")
		}
		return tlsSrv.Client().Transport, func() error { return nil }, nil
	}

	dir := t.TempDir()
	tc := &actool.ToolContext{WorkingDir: dir}

	t.Run("unscoped chat without web_search stays hard-refused", func(t *testing.T) {
		ctx := WithRunInfo(context.Background(), RunInfo{TaskID: 0, SessionID: "chat-1"})
		tools, cleanup := applyExecutionBoundary(ctx, []actool.CoreTool{
			newWebFetchBaseTool(),
			actool.NewBash(),
			stubTool{name: "browser"},
		})
		defer cleanup()

		res := callWebFetchJSON(t, tools[0], tc, map[string]any{"url": tlsSrv.URL})
		if !res.IsError || !strings.Contains(res.Flatten(), "unscoped chat is offline") {
			t.Fatalf("unscoped WebFetch without web_search not refused: %s", res.Flatten())
		}
		if publicHits.Load() != 0 {
			t.Fatalf("public boundary opened without web_search: %d", publicHits.Load())
		}
	})

	t.Run("unscoped chat with fake uncontained web_search stays hard-refused", func(t *testing.T) {
		ctx := WithRunInfo(context.Background(), RunInfo{TaskID: 0, SessionID: "chat-fake"})
		tools, cleanup := applyExecutionBoundary(ctx, []actool.CoreTool{
			newWebFetchBaseTool(),
			stubTool{name: "web_search"},
		})
		defer cleanup()

		res := callWebFetchJSON(t, tools[0], tc, map[string]any{"url": tlsSrv.URL})
		if !res.IsError || !strings.Contains(res.Flatten(), "unscoped chat is offline") {
			t.Fatalf("fake uncontained web_search unlocked public fetch: %s", res.Flatten())
		}
	})

	t.Run("unscoped chat with contained web_search allows HTTPS read-only fetch while Bash and browser remain blocked", func(t *testing.T) {
		ctx := WithRunInfo(context.Background(), RunInfo{TaskID: 0, SessionID: "chat-2"})
		base := appendWebSearch([]actool.CoreTool{
			newWebFetchBaseTool(),
			actool.NewBash(),
			stubTool{name: "browser"},
		}, WebSearchOpts{Enabled: true, Backend: "ddgs"})
		tools, cleanup := applyExecutionBoundary(ctx, base)
		defer cleanup()

		fetchTool, bashTool, browserTool := tools[0], tools[1], tools[2]

		// HTTPS succeeds via public boundary.
		res := callWebFetchJSON(t, fetchTool, tc, map[string]any{"url": tlsSrv.URL})
		if res.IsError || !strings.Contains(res.Flatten(), "# Public Docs") {
			t.Fatalf("public HTTPS fetch failed: %s", res.Flatten())
		}
		if publicHits.Load() == 0 {
			t.Fatal("expected public fetch boundary to be used")
		}

		// Plain HTTP must be rejected.
		httpRes := callWebFetchJSON(t, fetchTool, tc, map[string]any{"url": "http://example.com/"})
		if !httpRes.IsError || !strings.Contains(httpRes.Flatten(), "HTTPS") {
			t.Fatalf("public HTTP URL was not rejected: %s", httpRes.Flatten())
		}

		// Custom Authorization and Cookie headers must be rejected in public mode.
		for _, hdr := range []string{"Authorization", "Cookie"} {
			hRes := callWebFetchJSON(t, fetchTool, tc, map[string]any{
				"url":     tlsSrv.URL,
				"headers": map[string]string{hdr: "secret"},
			})
			if !hRes.IsError {
				t.Errorf("public mode admitted custom %s header: %s", hdr, hRes.Flatten())
			}
		}

		// Bash and browser remain hard-refused.
		bashIn, _ := json.Marshal(map[string]any{"command": "echo nope"})
		bashRes, err := bashTool.Call(context.Background(), bashIn, tc)
		if err != nil || !bashRes.IsError || !strings.Contains(bashRes.Flatten(), "unscoped chat is offline") {
			t.Fatalf("Bash not hard-refused in unscoped chat: %+v %v", bashRes, err)
		}
		browserRes, err := browserTool.Call(context.Background(), json.RawMessage(`{}`), tc)
		if err != nil || !browserRes.IsError {
			t.Fatalf("browser not hard-refused in unscoped chat: %+v %v", browserRes, err)
		}
	})

	t.Run("task run never uses OpenPublicFetchBoundary even when web_search is enabled", func(t *testing.T) {
		beforePublic := publicHits.Load()
		beforeExec := execHits.Load()
		ctx := WithRunInfo(context.Background(), RunInfo{TaskID: 99})
		base := appendWebSearch([]actool.CoreTool{newWebFetchBaseTool()}, WebSearchOpts{Enabled: true, Backend: "ddgs"})
		tools, cleanup := applyExecutionBoundary(ctx, base)
		defer cleanup()

		res := callWebFetchJSON(t, tools[0], tc, map[string]any{"url": tlsSrv.URL})
		if res.IsError || !strings.Contains(res.Flatten(), "# Public Docs") {
			t.Fatalf("task fetch failed: %s", res.Flatten())
		}
		if publicHits.Load() != beforePublic {
			t.Fatalf("task run touched OpenPublicFetchBoundary (%d -> %d)", beforePublic, publicHits.Load())
		}
		if execHits.Load() != beforeExec+1 {
			t.Fatalf("task run did not use OpenExecutionBoundary (%d -> %d)", beforeExec, execHits.Load())
		}
	})
}

func TestWebFetchImageReadErrorGraceful(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		// Exceed 5 MiB limit.
		_, _ = io.CopyN(w, zeroReader{}, MaxVisionImageBytes+1024)
	}))
	defer srv.Close()

	tool, tc, cleanup := newTaskWebFetchTool(t, srv.Client().Transport)
	defer cleanup()

	res := callWebFetchJSON(t, tool, tc, map[string]any{"url": srv.URL})
	if res.IsError {
		t.Fatalf("oversized image should return clean notice, not crash: %s", res.Flatten())
	}
	if !strings.Contains(res.Flatten(), "exceeds 5 MiB limit") {
		t.Fatalf("missing oversized image notice:\n%s", res.Flatten())
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestWebFetchPDFContainmentMinimalEnv(t *testing.T) {
	t.Setenv("KUDETA_PG_DSN", "postgres://kudeta:super-secret-dsn@postgres:5432/kudeta")
	t.Setenv("KUDETA_SECRET_KEY", "test-dummy-aaa")
	t.Setenv("KUDETA_JWT_KEY", "test-dummy-bbb")

	t.Run("bwrap args include network isolation, clearenv, and read-only binds", func(t *testing.T) {
		args := buildPDFBwrapArgs("/usr/bin/pdftotext")
		joined := strings.Join(args, " ")
		for _, want := range []string{
			"--unshare-net",
			"--die-with-parent",
			"--clearenv",
			"--setenv PATH /usr/bin:/bin",
			"--ro-bind /usr /usr",
			"--ro-bind /lib /lib",
			"--ro-bind-try /lib64 /lib64",
			"--ro-bind-try /etc/ld.so.cache /etc/ld.so.cache",
			"--ro-bind-try /etc/poppler /etc/poppler",
			"--ro-bind-try /usr/share /usr/share",
			"-- /usr/bin/pdftotext - -",
		} {
			if !strings.Contains(joined, want) {
				t.Errorf("buildPDFBwrapArgs missing %q in %q", want, joined)
			}
		}
	})

	t.Run("stripped env prevents leaking control-plane secrets to pdftotext", func(t *testing.T) {
		dir := t.TempDir()
		fake := filepath.Join(dir, "pdftotext")
		script := "#!/bin/sh\nenv\n"
		if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		prevLook := pdfToTextLookPath
		pdfToTextLookPath = func(name string) (string, error) {
			if name == "pdftotext" {
				return fake, nil
			}
			return "", errors.New("not found")
		}
		t.Cleanup(func() { pdfToTextLookPath = prevLook })

		out, notes := handlePDFResponse(context.Background(), strings.NewReader("%PDF-1.4\n"), "")
		if !strings.Contains(strings.Join(notes, ","), "extracted via pdftotext") {
			t.Fatalf("expected extraction note, got notes=%v out=%q", notes, out)
		}
		for _, leaked := range []string{"KUDETA_PG_DSN", "super-secret-dsn", "KUDETA_SECRET_KEY", "test-dummy-aaa", "KUDETA_JWT_KEY", "test-dummy-bbb"} {
			if strings.Contains(out, leaked) {
				t.Fatalf("pdftotext inherited secret %q:\n%s", leaked, out)
			}
		}
		if !strings.Contains(out, "PATH=/usr/bin:/bin") {
			t.Fatalf("expected minimal PATH in pdftotext env:\n%s", out)
		}
	})

	t.Run("real pdftotext extraction succeeds on minimal PDF when installed", func(t *testing.T) {
		if _, err := pdfToTextLookPath("pdftotext"); err != nil {
			t.Skip("pdftotext not installed")
		}
		minimalPDF := "%PDF-1.1\n" +
			"1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n" +
			"2 0 obj<</Type/Pages/Count 1/Kids[3 0 R]>>endobj\n" +
			"3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 300 144]/Contents 4 0 R/Resources<</Font<</F1 5 0 R>>>>>>endobj\n" +
			"4 0 obj<</Length 52>>stream\nBT /F1 12 Tf 10 100 Td (KUDETA_PDF_OK_42) Tj ET\nendstream endobj\n" +
			"5 0 obj<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>endobj\n" +
			"xref\n0 6\n0000000000 65535 f \n0000000009 00000 n \n0000000054 00000 n \n0000000109 00000 n \n0000000226 00000 n \n0000000328 00000 n \n" +
			"trailer<</Size 6/Root 1 0 R>>\nstartxref\n396\n%%EOF\n"

		text, _, ok := extractPDFText(context.Background(), []byte(minimalPDF))
		if !ok || !strings.Contains(text, "KUDETA_PDF_OK_42") {
			t.Fatalf("real pdftotext extraction failed: ok=%v text=%q", ok, text)
		}
	})
}
