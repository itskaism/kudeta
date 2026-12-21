// SPDX-License-Identifier: AGPL-3.0-or-later
package agent

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/textproto"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
	"golang.org/x/net/publicsuffix"
)

const (
	webFetchTimeout          = 30 * time.Second
	webFetchPDFTimeout       = 5 * time.Second
	maxWebFetchRedirects     = 10
	maxWebFetchBodyBytes     = 2 << 20  // 2 MiB text/HTML/JSON
	maxWebFetchPDFBytes      = 10 << 20 // 10 MiB PDF
	maxWebFetchPDFTextBytes  = 512 << 10
	maxWebFetchSniffBytes    = 512
	maxWebFetchLinesLimit    = 1000
	maxHTMLWalkDepth         = 256
	maxReconComments         = 50
	maxReconCommentLen       = 300
	maxReconScripts          = 100
	maxReconForms            = 50
	maxReconMeta             = 50
	maxReconEndpoints        = 100
	defaultBrowserUserAgent  = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/136.0.0.0 Safari/537.36"
	defaultBrowserAccept     = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
	defaultBrowserAcceptLang = "en-US,en;q=0.9"
)

const webFetchDescription = "Fetch an HTTP(S) URL through the engagement gateway (or the SSRF-hardened HTTPS-only public boundary in unscoped chat when web_search is enabled); every request, redirect, resolved IP and rate budget is checked with no direct fallback. Renders HTML as clean Markdown, pretty-prints JSON, saves fetched images to .kudeta-artifacts for inspect_image, extracts PDF text when available, skips opaque binaries, and supports HTML recon extraction (extract=true), raw decoded output (raw=true), line slicing (start_line/max_lines), and custom request headers for authorized tasks."

var (
	errTooManyRedirects     = errors.New("stopped after 10 redirects")
	errHTTPSDowngrade       = errors.New("refused HTTPS to HTTP redirect downgrade")
	errUnsupportedScheme    = errors.New("redirect to unsupported URL scheme")
	errPublicRedirectScheme = errors.New("public web fetch refused redirect to non-HTTPS URL")
)

var (
	endpointQuotedPathRe = regexp.MustCompile(`["'\x60](/[A-Za-z0-9._~/-]{2,160}(?:\?[A-Za-z0-9._~=&%+-]{1,120})?)["'\x60]`)
	endpointFullURLRe    = regexp.MustCompile(`["'\x60](https?://[A-Za-z0-9.-]+(?::[0-9]{1,5})?/[A-Za-z0-9._~/?=&%+-]{1,160})["'\x60]`)
)

func webFetchSchema() map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"url"},
		"properties": map[string]any{
			"url": map[string]any{
				"type":        "string",
				"description": "Absolute HTTP or HTTPS URL to fetch (HTTPS only in unscoped chat).",
			},
			"extract": map[string]any{
				"type":        "boolean",
				"description": "Include an Extracted HTML Recon section (HTML comments, <script src>, forms/inputs with action/method/names, <meta> tags, and inline relative API/endpoint paths).",
			},
			"raw": map[string]any{
				"type":        "boolean",
				"description": "Return the bounded charset-decoded raw response body instead of HTML-to-Markdown or JSON pretty-printing.",
			},
			"start_line": map[string]any{
				"type":        "integer",
				"minimum":     1,
				"description": "1-indexed starting line number for paginated slicing.",
			},
			"max_lines": map[string]any{
				"type":        "integer",
				"minimum":     1,
				"maximum":     maxWebFetchLinesLimit,
				"description": "Maximum number of lines to return (1-1000).",
			},
			"headers": map[string]any{
				"type":                 "object",
				"additionalProperties": map[string]any{"type": "string"},
				"description":          "Optional custom request headers for authorized security testing. Hop-by-hop and control headers (Host, Connection, Keep-Alive, Proxy-*, Transfer-Encoding, Content-Length, TE, Trailer, Upgrade) are rejected. Custom Authorization/Cookie headers are rejected in unscoped chat.",
			},
		},
	}
}

// RuntimeBuiltinToolSeeds returns code-default metadata for execution/runtime
// built-in tools assembled outside BuiltinToolSeeds so schema refresh
// migrations can update pre-seeded catalog rows without inserting new ones.
func RuntimeBuiltinToolSeeds() []ToolSeed {
	bash := actool.NewBash()
	bashDesc := bash.Description()
	if !strings.Contains(bashDesc, "no raw UDP/53") {
		bashDesc += bashSandboxNetworkNote
	}
	taskOut := actool.NewTaskOutput()
	seeds := []ToolSeed{
		{Key: "WebFetch", Desc: webFetchDescription, Schema: webFetchSchema()},
		{Key: "web_fetch", Desc: webFetchDescription, Schema: webFetchSchema()},
		{Key: "Bash", Desc: bashDesc, Schema: bash.InputSchema()},
		{Key: "TaskOutput", Desc: taskOut.Description(), Schema: taskOut.InputSchema()},
	}
	if ws := appendWebSearch(nil, WebSearchOpts{Enabled: true}); len(ws) > 0 {
		seeds = append(seeds, ToolSeed{Key: ws[0].Name(), Desc: ws[0].Description(), Schema: ws[0].InputSchema()})
	}
	return seeds
}

func newWebFetchBaseTool() actool.CoreTool {
	return actool.Build(actool.Spec{
		Name:        "WebFetch",
		Description: webFetchDescription,
		Prompt:      webFetchDescription,
		Schema:      webFetchSchema(),
		ReadOnly:    func(json.RawMessage) bool { return true },
		Concurrent:  func(json.RawMessage) bool { return true },
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.AskUser("fetch URL through the engagement gateway?")
		},
		Run: func(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
			return actool.Errorf("KUDETA platform control: WebFetch requires an active execution boundary"), nil
		},
	})
}

type webFetchArgs struct {
	URL       string            `json:"url"`
	Extract   bool              `json:"extract"`
	Raw       bool              `json:"raw"`
	StartLine int               `json:"start_line"`
	MaxLines  int               `json:"max_lines"`
	Headers   map[string]string `json:"headers"`
}

// originCookieJar partitions stdlib cookiejar.Jar instances by strict web
// origin (scheme + host + normalized port) so same-host different-port origins
// (e.g., localhost/lab services on distinct ports) never share cookies.
type originCookieJar struct {
	mu   sync.Mutex
	jars map[string]*cookiejar.Jar
}

func newOriginCookieJar() *originCookieJar {
	return &originCookieJar{jars: make(map[string]*cookiejar.Jar)}
}

func (j *originCookieJar) jarFor(u *url.URL) *cookiejar.Jar {
	key := originKey(u)
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.jars == nil {
		j.jars = make(map[string]*cookiejar.Jar)
	}
	if existing, ok := j.jars[key]; ok {
		return existing
	}
	created, err := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	if err != nil {
		return nil
	}
	j.jars[key] = created
	return created
}

func (j *originCookieJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	if u == nil || len(cookies) == 0 {
		return
	}
	if jar := j.jarFor(u); jar != nil {
		jar.SetCookies(u, cookies)
	}
}

func (j *originCookieJar) Cookies(u *url.URL) []*http.Cookie {
	if u == nil {
		return nil
	}
	key := originKey(u)
	j.mu.Lock()
	jar := j.jars[key]
	j.mu.Unlock()
	if jar == nil {
		return nil
	}
	return jar.Cookies(u)
}

func originKey(u *url.URL) string {
	if u == nil {
		return ""
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	port := u.Port()
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else if scheme == "http" {
			port = "80"
		}
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

func sameOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	return originKey(a) == originKey(b)
}

func sanitizeURLForDisplay(u *url.URL) string {
	if u == nil {
		return ""
	}
	clone := *u
	clone.User = nil
	return clone.String()
}

func isForbiddenFetchHeader(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if strings.HasPrefix(lower, "proxy-") {
		return true
	}
	switch lower {
	case "host", "connection", "keep-alive", "transfer-encoding", "content-length", "te", "trailer", "upgrade", "http2-settings":
		return true
	default:
		return false
	}
}

func isPublicForbiddenHeader(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "authorization", "cookie", "cookie2":
		return true
	default:
		return false
	}
}

func isValidHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		// RFC 7230 token characters (printable ASCII minus separators).
		if c <= 0x20 || c >= 0x7f || strings.ContainsRune("()<>@,;:\\\"/[]?={}", rune(c)) {
			return false
		}
	}
	return true
}

func isValidHeaderValue(val string) bool {
	return !strings.ContainsAny(val, "\r\n\x00")
}

func parseWebFetchArgs(in json.RawMessage, publicMode bool) (webFetchArgs, *url.URL, error) {
	var args webFetchArgs
	if err := json.Unmarshal(in, &args); err != nil {
		return args, nil, errors.New("invalid WebFetch input")
	}
	args.URL = strings.TrimSpace(args.URL)
	if args.URL == "" {
		return args, nil, errors.New("url is required")
	}
	u, err := url.Parse(args.URL)
	if err != nil || u.Hostname() == "" || u.Opaque != "" {
		return args, nil, errors.New("invalid fetch URL")
	}
	if u.User != nil {
		return args, nil, errors.New("KUDETA platform control: fetch URL must not contain embedded credentials")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return args, nil, errors.New("fetch URL must use http or https scheme")
	}
	if publicMode && scheme != "https" {
		return args, nil, errors.New("KUDETA platform control: unscoped chat WebFetch only permits HTTPS URLs")
	}
	if args.StartLine < 0 {
		return args, nil, errors.New("start_line must be >= 1")
	}
	if args.StartLine == 0 {
		args.StartLine = 1
	}
	if args.MaxLines < 0 || args.MaxLines > maxWebFetchLinesLimit {
		return args, nil, fmt.Errorf("max_lines must be between 1 and %d", maxWebFetchLinesLimit)
	}
	for k, v := range args.Headers {
		if !isValidHeaderName(k) {
			return args, nil, fmt.Errorf("invalid header name %q", k)
		}
		if !isValidHeaderValue(v) {
			return args, nil, fmt.Errorf("invalid header value for %q", k)
		}
		if isForbiddenFetchHeader(k) {
			return args, nil, fmt.Errorf("KUDETA platform control: hop-by-hop or control header %q is not permitted", k)
		}
		if publicMode && isPublicForbiddenHeader(k) {
			return args, nil, fmt.Errorf("KUDETA platform control: custom %s header is not permitted in unscoped chat WebFetch", k)
		}
	}
	return args, u, nil
}

func (t *executionTool) callWebFetch(ctx context.Context, in json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
	if t.state.isClosed() {
		return actool.Errorf("KUDETA platform control: execution session is closed"), nil
	}
	publicMode := t.state.info.TaskID <= 0 && t.state.publicFetchAllowed && OpenPublicFetchBoundary != nil

	var (
		transport http.RoundTripper
		err       error
	)
	if !publicMode {
		var session *ExecutionSession
		session, err = t.state.get(tc)
		if err != nil {
			return actool.Errorf("KUDETA platform control: " + err.Error()), nil
		}
		transport = session.Transport
	}

	args, parsedURL, err := parseWebFetchArgs(in, publicMode)
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}

	if publicMode {
		transport, err = t.state.getPublicFetch()
		if err != nil {
			return actool.Errorf("KUDETA platform control: " + err.Error()), nil
		}
	}

	jar, err := t.state.fetchJar()
	if err != nil {
		return actool.Errorf("KUDETA platform control: " + err.Error()), nil
	}

	cctx, cancel := context.WithTimeout(ctx, webFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(cctx, http.MethodGet, parsedURL.String(), nil)
	if err != nil {
		return actool.Errorf("invalid fetch URL"), nil
	}

	callerSet := make(map[string]bool, len(args.Headers))
	for k, v := range args.Headers {
		if isForbiddenFetchHeader(k) {
			continue
		}
		if publicMode && isPublicForbiddenHeader(k) {
			continue
		}
		canonical := textproto.CanonicalMIMEHeaderKey(k)
		callerSet[canonical] = true
		req.Header.Set(canonical, v)
	}
	defaultHeaders := [][2]string{
		{"User-Agent", defaultBrowserUserAgent},
		{"Accept", defaultBrowserAccept},
		{"Accept-Language", defaultBrowserAcceptLang},
		{"Sec-Fetch-Dest", "document"},
		{"Sec-Fetch-Mode", "navigate"},
		{"Sec-Fetch-Site", "none"},
	}
	for _, h := range defaultHeaders {
		if !callerSet[h[0]] {
			req.Header.Set(h[0], h[1])
		}
	}

	client := &http.Client{
		Transport:     transport,
		Jar:           jar,
		Timeout:       webFetchTimeout,
		CheckRedirect: webFetchCheckRedirect(publicMode, !callerSet["Sec-Fetch-Site"]),
	}

	resp, err := client.Do(req)
	if err != nil {
		return actool.Errorf(classifyWebFetchError(err)), nil
	}
	defer resp.Body.Close()

	workDir := ""
	if tc != nil {
		workDir = strings.TrimSpace(tc.WorkingDir)
	}
	return formatWebFetchResponse(cctx, args, parsedURL, resp, workDir)
}

func webFetchCheckRedirect(publicMode, updateSecFetchSite bool) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) > maxWebFetchRedirects {
			return errTooManyRedirects
		}
		nextScheme := strings.ToLower(req.URL.Scheme)
		if nextScheme != "http" && nextScheme != "https" {
			return errUnsupportedScheme
		}
		if publicMode && nextScheme != "https" {
			return errPublicRedirectScheme
		}
		crossOrigin := false
		for _, prev := range via {
			if strings.EqualFold(prev.URL.Scheme, "https") && nextScheme == "http" {
				return errHTTPSDowngrade
			}
			if !sameOrigin(prev.URL, req.URL) {
				crossOrigin = true
			}
		}
		if crossOrigin {
			req.Header.Del("Authorization")
			req.Header.Del("Cookie")
			req.Header.Del("Proxy-Authorization")
			req.Header.Del("Referer")
			if updateSecFetchSite {
				req.Header.Set("Sec-Fetch-Site", "cross-site")
			}
		} else if updateSecFetchSite {
			req.Header.Set("Sec-Fetch-Site", "same-origin")
		}
		return nil
	}
}

func classifyWebFetchError(err error) string {
	if err == nil {
		return "WebFetch failed"
	}
	switch {
	case errors.Is(err, errHTTPSDowngrade):
		return "WebFetch refused HTTPS -> HTTP redirect downgrade; no direct retry was attempted"
	case errors.Is(err, errTooManyRedirects):
		return fmt.Sprintf("WebFetch stopped after exceeding maximum redirect limit (%d)", maxWebFetchRedirects)
	case errors.Is(err, errPublicRedirectScheme):
		return "KUDETA platform control: unscoped chat WebFetch refused redirect to non-HTTPS URL"
	case errors.Is(err, errUnsupportedScheme):
		return "WebFetch refused redirect to unsupported URL scheme"
	case errors.Is(err, context.DeadlineExceeded):
		return "WebFetch request timed out; no direct retry was attempted"
	case errors.Is(err, context.Canceled):
		return "WebFetch request canceled"
	}

	// Preserve sanitized platform control errors emitted by our own public fetch boundary.
	var urlErr *url.Error
	inner := err
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		inner = urlErr.Err
	}
	innerMsg := inner.Error()
	if strings.HasPrefix(innerMsg, "KUDETA platform control:") {
		return innerMsg
	}
	if strings.HasPrefix(innerMsg, "public web fetch") {
		return "KUDETA platform control: " + innerMsg
	}

	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "WebFetch request timed out; no direct retry was attempted"
	}

	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) || containsAnyFold(innerMsg, "no such host", "dns lookup failed", "target resolution failed") {
		return "WebFetch DNS lookup failed for target host; no direct retry was attempted"
	}

	var (
		tlsRecErr   tls.RecordHeaderError
		tlsCertErr  *tls.CertificateVerificationError
		x509UnkErr  x509.UnknownAuthorityError
		x509HostErr x509.HostnameError
		x509InvErr  x509.CertificateInvalidError
		x509RootErr x509.SystemRootsError
	)
	if errors.As(err, &tlsRecErr) || errors.As(err, &tlsCertErr) ||
		errors.As(err, &x509UnkErr) || errors.As(err, &x509HostErr) ||
		errors.As(err, &x509InvErr) || errors.As(err, &x509RootErr) ||
		containsAnyFold(innerMsg, "tls:", "x509:", "certificate") {
		return "WebFetch TLS handshake/certificate verification failed; no direct retry was attempted"
	}

	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		containsAnyFold(innerMsg, "connection refused", "connection reset", "broken pipe") {
		return "WebFetch connection refused or reset by target; no direct retry was attempted"
	}

	if containsAnyFold(innerMsg, "scope denied", "forbidden", "403") {
		return "KUDETA platform control: WebFetch denied by egress gateway policy; no direct retry was attempted"
	}

	return "WebFetch request failed; no direct retry was attempted"
}

func containsAnyFold(s string, needles ...string) bool {
	lower := strings.ToLower(s)
	for _, n := range needles {
		if strings.Contains(lower, n) {
			return true
		}
	}
	return false
}

func formatWebFetchResponse(ctx context.Context, args webFetchArgs, origURL *url.URL, resp *http.Response, workDir string) (actool.Result, error) {
	finalURL := origURL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL
	}

	rawCT := strings.TrimSpace(resp.Header.Get("Content-Type"))
	mediaType := ""
	if rawCT != "" {
		if parsed, _, err := mime.ParseMediaType(rawCT); err == nil {
			mediaType = strings.ToLower(strings.TrimSpace(parsed))
		}
	}

	var bodyReader io.Reader = resp.Body
	if !resp.Uncompressed && strings.EqualFold(strings.TrimSpace(resp.Header.Get("Content-Encoding")), "gzip") {
		if gr, err := gzip.NewReader(resp.Body); err == nil {
			defer gr.Close()
			bodyReader = gr
		}
	}

	// Sniff first 512 bytes if Content-Type is absent.
	var sniffBuf []byte
	if mediaType == "" {
		buf := make([]byte, maxWebFetchSniffBytes)
		n, rerr := io.ReadFull(bodyReader, buf)
		if rerr != nil && !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
			return actool.Errorf("WebFetch body read failed"), nil
		}
		sniffBuf = buf[:n]
		if len(sniffBuf) > 0 {
			detected := http.DetectContentType(sniffBuf)
			if parsed, _, err := mime.ParseMediaType(detected); err == nil {
				mediaType = strings.ToLower(strings.TrimSpace(parsed))
			}
			rawCT = detected
		}
		bodyReader = io.MultiReader(bytes.NewReader(sniffBuf), bodyReader)
	}

	var (
		method string
		body   string
		notes  []string
	)

	switch {
	case isSupportedImageMIME(mediaType):
		method = "image"
		body, notes = handleImageResponse(bodyReader, mediaType, workDir)
	case mediaType == "application/pdf":
		method = "pdf"
		body, notes = handlePDFResponse(ctx, bodyReader, workDir)
	case isBinaryMediaType(mediaType):
		method = "binary"
		body, notes = handleBinaryResponse(bodyReader, sniffBuf, mediaType, resp.ContentLength)
	default:
		data, readErr := io.ReadAll(io.LimitReader(bodyReader, maxWebFetchBodyBytes+1))
		if readErr != nil {
			return actool.Errorf("WebFetch body read failed"), nil
		}
		if len(data) > maxWebFetchBodyBytes {
			data = data[:maxWebFetchBodyBytes]
			notes = append(notes, "response truncated at 2 MiB")
		}

		// Guard against unlabeled binary payloads that bypassed MIME checks.
		if rawCT == "" && looksBinary(data) {
			method = "binary"
			mediaType = "application/octet-stream"
			notes = append(notes, "binary content skipped")
			body = formatBinarySummary(mediaType, int64(len(data)))
			break
		}

		decoded, charsetName := decodeResponseCharset(data, rawCT)
		if charsetName != "" && charsetName != "utf-8" && charsetName != "utf8" {
			notes = append(notes, "decoded charset "+charsetName)
		}
		decoded = normalizeNewlines(decoded)

		if strings.HasPrefix(strings.TrimSpace(decoded), "KUDETA egress:") {
			if resp.StatusCode == http.StatusForbidden {
				notes = append(notes, "gateway denied request (scope/policy)")
			} else if resp.StatusCode == http.StatusBadGateway {
				notes = append(notes, "gateway upstream failure; no direct retry was attempted")
			}
		}

		switch {
		case isJSONMediaType(mediaType):
			if args.Raw {
				method = "raw"
				body = decoded
			} else {
				method = "json"
				var pretty bytes.Buffer
				if err := json.Indent(&pretty, []byte(decoded), "", "  "); err == nil {
					body = pretty.String()
				} else {
					body = decoded
					notes = append(notes, "invalid JSON; returned raw body")
				}
			}
		case mediaType == "text/html" || mediaType == "application/xhtml+xml":
			doc, parseErr := html.Parse(strings.NewReader(decoded))
			if parseErr != nil {
				method = "raw"
				body = decoded
				notes = append(notes, "HTML parse failed; returned raw body")
				break
			}
			md := renderHTMLToMarkdown(doc)
			blocked := detectBlockedHTML(doc, decoded, md)
			recon := ""
			if args.Extract {
				recon = extractHTMLRecon(doc)
			}
			switch {
			case args.Raw:
				method = "raw"
				body = decoded
				if recon != "" {
					body = strings.TrimRight(body, "\n") + "\n\n" + recon
				}
			case blocked:
				method = "blocked"
				notes = append(notes, "JS/bot wall or empty SPA shell detected; use the isolated browser tool if this host is in task scope")
				body = md
				if recon != "" {
					if body != "" {
						body += "\n\n"
					}
					body += recon
				}
			case args.Extract:
				method = "extract"
				body = md
				if recon != "" {
					if body != "" {
						body += "\n\n"
					}
					body += recon
				}
			default:
				method = "markdown"
				body = md
			}
		default:
			method = "raw"
			body = decoded
		}
	}

	slicedBody, lineRange, sliceNote := sliceLines(body, args.StartLine, args.MaxLines)
	if sliceNote != "" {
		notes = append(notes, sliceNote)
	}

	envelope := buildWebFetchEnvelope(origURL, finalURL, resp, mediaType, method, lineRange, notes, slicedBody)
	result := actool.Text(envelope)
	result.IsError = resp.StatusCode >= 400
	return result, nil
}

func buildWebFetchEnvelope(origURL, finalURL *url.URL, resp *http.Response, mediaType, method, lineRange string, notes []string, body string) string {
	var b strings.Builder
	origDisp := sanitizeURLForDisplay(origURL)
	finalDisp := sanitizeURLForDisplay(finalURL)
	if finalDisp != "" && finalDisp != origDisp {
		fmt.Fprintf(&b, "URL: %s (redirected from %s)\n", finalDisp, origDisp)
	} else {
		fmt.Fprintf(&b, "URL: %s\n", origDisp)
	}

	statusText := strings.TrimSpace(strings.TrimPrefix(resp.Status, strconv.Itoa(resp.StatusCode)))
	if statusText == "" {
		statusText = http.StatusText(resp.StatusCode)
	}
	fmt.Fprintf(&b, "Status: %d %s\n", resp.StatusCode, statusText)

	if mediaType == "" {
		mediaType = "unknown"
	}
	fmt.Fprintf(&b, "Content-Type: %s\n", mediaType)

	if srv := singleLineHeader(resp.Header.Get("Server")); srv != "" {
		fmt.Fprintf(&b, "Server: %s\n", srv)
	}
	fmt.Fprintf(&b, "Method: %s\n", method)
	fmt.Fprintf(&b, "Lines: %s\n", lineRange)
	if len(notes) > 0 {
		fmt.Fprintf(&b, "Notes: %s\n", strings.Join(notes, "; "))
	}
	if body != "" {
		b.WriteByte('\n')
		b.WriteString(body)
	}
	return b.String()
}

func singleLineHeader(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

func normalizeNewlines(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return s
}

func sliceLines(body string, startLine, maxLines int) (sliced, rangeHeader, note string) {
	body = normalizeNewlines(body)
	if body == "" {
		return "", "0-0/0", ""
	}
	lines := strings.Split(body, "\n")
	total := len(lines)
	if startLine < 1 {
		startLine = 1
	}
	if startLine > total {
		return "", fmt.Sprintf("0-0/%d", total), fmt.Sprintf("start_line %d exceeds total lines %d", startLine, total)
	}
	endLine := total
	if maxLines > 0 && startLine+maxLines-1 < endLine {
		endLine = startLine + maxLines - 1
	}
	sliced = strings.Join(lines[startLine-1:endLine], "\n")
	rangeHeader = fmt.Sprintf("%d-%d/%d", startLine, endLine, total)
	if startLine > 1 || endLine < total {
		if endLine < total {
			note = fmt.Sprintf("showing lines %d-%d of %d; pass start_line=%d to continue", startLine, endLine, total, endLine+1)
		} else {
			note = fmt.Sprintf("showing lines %d-%d of %d", startLine, endLine, total)
		}
	}
	return sliced, rangeHeader, note
}

func decodeResponseCharset(raw []byte, contentType string) (string, string) {
	if len(raw) == 0 {
		return "", ""
	}
	enc, name, _ := charset.DetermineEncoding(raw, contentType)
	if enc == nil {
		return string(raw), ""
	}
	out, err := enc.NewDecoder().Bytes(raw)
	if err != nil {
		return string(raw), ""
	}
	return string(out), strings.ToLower(strings.TrimSpace(name))
}

func isJSONMediaType(mt string) bool {
	return mt == "application/json" || strings.HasSuffix(mt, "+json")
}

func isSupportedImageMIME(mt string) bool {
	switch mt {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return true
	default:
		return false
	}
}

func imageExtForMIME(mt string) string {
	switch mt {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	default:
		return ".bin"
	}
}

func isBinaryMediaType(mt string) bool {
	if mt == "" || mt == "image/svg+xml" {
		return false
	}
	if strings.HasPrefix(mt, "text/") || mt == "application/xhtml+xml" ||
		mt == "application/xml" || strings.HasSuffix(mt, "+xml") ||
		mt == "application/javascript" || mt == "application/x-javascript" ||
		mt == "application/ecmascript" || mt == "application/x-www-form-urlencoded" ||
		isJSONMediaType(mt) {
		return false
	}
	if strings.HasPrefix(mt, "audio/") || strings.HasPrefix(mt, "video/") ||
		strings.HasPrefix(mt, "font/") || strings.HasPrefix(mt, "image/") {
		return true
	}
	switch mt {
	case "application/octet-stream",
		"application/zip", "application/gzip", "application/x-gzip",
		"application/x-tar", "application/x-bzip2", "application/x-xz",
		"application/x-7z-compressed", "application/x-rar-compressed",
		"application/wasm", "application/x-executable", "application/x-elf",
		"application/x-sharedlib", "application/x-mach-binary",
		"application/x-msdownload", "application/x-shockwave-flash":
		return true
	}
	if strings.HasPrefix(mt, "application/vnd.ms-") ||
		strings.HasPrefix(mt, "application/vnd.openxmlformats-") {
		return true
	}
	return false
}

func looksBinary(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	sample := data
	if len(sample) > maxWebFetchSniffBytes {
		sample = sample[:maxWebFetchSniffBytes]
	}
	// UTF-16 BOM is text, not opaque binary.
	if len(sample) >= 2 && ((sample[0] == 0xff && sample[1] == 0xfe) || (sample[0] == 0xfe && sample[1] == 0xff)) {
		return false
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}
	return !utf8.Valid(sample) && http.DetectContentType(sample) == "application/octet-stream"
}

func handleImageResponse(r io.Reader, mediaType, workDir string) (string, []string) {
	data, err := io.ReadAll(io.LimitReader(r, MaxVisionImageBytes+1))
	if err != nil {
		return "Failed to read image body.", []string{"image read failed"}
	}
	if len(data) > MaxVisionImageBytes {
		return fmt.Sprintf("Image exceeds %d byte limit; not saved.", MaxVisionImageBytes),
			[]string{"image exceeds 5 MiB limit; not saved"}
	}
	w, h, hasDims := decodeImageDimensions(data, mediaType)
	var lines []string
	var notes []string
	dimStr := "unknown"
	if hasDims {
		dimStr = fmt.Sprintf("%dx%d", w, h)
	}
	if workDir != "" {
		relPath, saveErr := saveWebFetchArtifact(workDir, imageExtForMIME(mediaType), data)
		if saveErr == nil {
			lines = append(lines,
				fmt.Sprintf("Saved image: %s", relPath),
				fmt.Sprintf("Format: %s", mediaType),
				fmt.Sprintf("Dimensions: %s", dimStr),
				fmt.Sprintf("Size: %d bytes", len(data)),
				fmt.Sprintf("Hint: call inspect_image(path=%q, question=\"...\") to visually inspect", relPath),
			)
			return strings.Join(lines, "\n"), notes
		}
		notes = append(notes, "could not save image artifact")
	} else {
		notes = append(notes, "no workspace directory available to save image")
	}
	lines = append(lines,
		fmt.Sprintf("Format: %s", mediaType),
		fmt.Sprintf("Dimensions: %s", dimStr),
		fmt.Sprintf("Size: %d bytes", len(data)),
	)
	return strings.Join(lines, "\n"), notes
}

func decodeImageDimensions(data []byte, mediaType string) (int, int, bool) {
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil && cfg.Width > 0 && cfg.Height > 0 {
		return cfg.Width, cfg.Height, true
	}
	if mediaType == "image/webp" {
		return decodeWebPDimensions(data)
	}
	return 0, 0, false
}

func decodeWebPDimensions(data []byte) (int, int, bool) {
	if len(data) < 30 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return 0, 0, false
	}
	switch string(data[12:16]) {
	case "VP8 ":
		if data[23] == 0x9d && data[24] == 0x01 && data[25] == 0x2a {
			w := int(binary.LittleEndian.Uint16(data[26:28]) & 0x3fff)
			h := int(binary.LittleEndian.Uint16(data[28:30]) & 0x3fff)
			if w > 0 && h > 0 {
				return w, h, true
			}
		}
	case "VP8L":
		if data[20] == 0x2f {
			bits := binary.LittleEndian.Uint32(data[21:25])
			w := int(bits&0x3fff) + 1
			h := int((bits>>14)&0x3fff) + 1
			if w > 0 && h > 0 {
				return w, h, true
			}
		}
	case "VP8X":
		w := 1 + (int(data[24]) | int(data[25])<<8 | int(data[26])<<16)
		h := 1 + (int(data[27]) | int(data[28])<<8 | int(data[29])<<16)
		if w > 0 && h > 0 {
			return w, h, true
		}
	}
	return 0, 0, false
}

var (
	pdfToTextLookPath = exec.LookPath
	pdfBwrapLookPath  = exec.LookPath
)

var pdfMinimalEnv = []string{
	"PATH=/usr/bin:/bin",
	"LANG=C.UTF-8",
}

func buildPDFBwrapArgs(pdfToText string) []string {
	return []string{
		"--unshare-net",
		"--die-with-parent",
		"--new-session",
		"--clearenv",
		"--setenv", "PATH", "/usr/bin:/bin",
		"--setenv", "LANG", "C.UTF-8",
		"--ro-bind", "/usr", "/usr",
		"--ro-bind", "/lib", "/lib",
		"--ro-bind-try", "/lib64", "/lib64",
		"--ro-bind-try", "/bin", "/bin",
		"--ro-bind-try", "/etc/ld.so.cache", "/etc/ld.so.cache",
		"--ro-bind-try", "/etc/ld.so.conf", "/etc/ld.so.conf",
		"--ro-bind-try", "/etc/ld.so.conf.d", "/etc/ld.so.conf.d",
		"--ro-bind-try", "/etc/poppler", "/etc/poppler",
		"--ro-bind-try", "/etc/fonts", "/etc/fonts",
		"--ro-bind-try", "/usr/share", "/usr/share",
		"--proc", "/proc",
		"--dev", "/dev",
		"--tmpfs", "/tmp",
		"--",
		pdfToText, "-", "-",
	}
}

func runPDFToTextCmd(ctx context.Context, name string, args []string, data []byte) (string, bool, string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append([]string(nil), pdfMinimalEnv...)
	cmd.Stdin = bytes.NewReader(data)
	var out limitedBuffer
	out.limit = maxWebFetchPDFTextBytes
	var stderr limitedBuffer
	stderr.limit = 4 << 10
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	err := cmd.Run()
	return strings.TrimSpace(normalizeNewlines(out.buf.String())), out.truncated, stderr.buf.String(), err
}

func extractPDFText(ctx context.Context, data []byte) (string, bool, bool) {
	pdfToText, err := pdfToTextLookPath("pdftotext")
	if err != nil {
		return "", false, false
	}
	pctx, cancel := context.WithTimeout(ctx, webFetchPDFTimeout)
	defer cancel()

	// Prefer bubblewrap containment on Linux when bwrap is available and the
	// binary resides under standard read-only system trees. Fall back to direct
	// stripped-env execution only if bwrap is absent or the container blocks
	// namespace creation (never re-run a malformed PDF outside bwrap when
	// pdftotext itself ran and rejected it inside the sandbox).
	if runtime.GOOS == "linux" && (strings.HasPrefix(pdfToText, "/usr/") || strings.HasPrefix(pdfToText, "/bin/")) {
		if bwrap, berr := pdfBwrapLookPath("bwrap"); berr == nil {
			extracted, truncated, stderr, runErr := runPDFToTextCmd(pctx, bwrap, buildPDFBwrapArgs(pdfToText), data)
			if runErr == nil {
				if extracted != "" {
					return extracted, truncated, true
				}
				return "", false, false
			}
			if !strings.Contains(strings.ToLower(stderr), "bwrap:") {
				return "", false, false
			}
		}
	}

	extracted, truncated, _, runErr := runPDFToTextCmd(pctx, pdfToText, []string{"-", "-"}, data)
	if runErr == nil && extracted != "" {
		return extracted, truncated, true
	}
	return "", false, false
}

func handlePDFResponse(ctx context.Context, r io.Reader, workDir string) (string, []string) {
	data, err := io.ReadAll(io.LimitReader(r, maxWebFetchPDFBytes+1))
	if err != nil {
		return "Failed to read PDF body.", []string{"PDF read failed"}
	}
	if len(data) > maxWebFetchPDFBytes {
		return fmt.Sprintf("PDF exceeds %d byte limit; not saved.", maxWebFetchPDFBytes),
			[]string{"PDF exceeds 10 MiB limit; not saved"}
	}
	var notes []string
	savedRel := ""
	if workDir != "" {
		if rel, saveErr := saveWebFetchArtifact(workDir, ".pdf", data); saveErr == nil {
			savedRel = rel
			notes = append(notes, "saved PDF to "+rel)
		}
	}

	if extracted, truncated, ok := extractPDFText(ctx, data); ok {
		notes = append(notes, "extracted via pdftotext")
		if truncated {
			notes = append(notes, "PDF text truncated at 512 KiB")
		}
		return extracted, notes
	}

	notes = append(notes, "PDF text extraction unavailable or empty")
	var lines []string
	if savedRel != "" {
		lines = append(lines, fmt.Sprintf("Saved PDF: %s", savedRel))
	}
	lines = append(lines,
		"Format: application/pdf",
		fmt.Sprintf("Size: %d bytes", len(data)),
	)
	return strings.Join(lines, "\n"), notes
}

type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	rem := l.limit - l.buf.Len()
	if rem <= 0 {
		l.truncated = true
		return len(p), nil
	}
	if len(p) > rem {
		l.truncated = true
		_, _ = l.buf.Write(p[:rem])
		return len(p), nil
	}
	return l.buf.Write(p)
}

func handleBinaryResponse(r io.Reader, alreadySniffed []byte, mediaType string, contentLength int64) (string, []string) {
	if len(alreadySniffed) == 0 {
		buf := make([]byte, maxWebFetchSniffBytes)
		n, _ := io.ReadFull(r, buf)
		alreadySniffed = buf[:n]
	}
	if mediaType == "" && len(alreadySniffed) > 0 {
		if parsed, _, err := mime.ParseMediaType(http.DetectContentType(alreadySniffed)); err == nil {
			mediaType = strings.ToLower(strings.TrimSpace(parsed))
		}
	}
	if mediaType == "" {
		mediaType = "application/octet-stream"
	}
	return formatBinarySummary(mediaType, contentLength), []string{"binary content skipped"}
}

func formatBinarySummary(mediaType string, contentLength int64) string {
	lengthStr := "unknown"
	if contentLength >= 0 {
		lengthStr = fmt.Sprintf("%d bytes", contentLength)
	}
	return fmt.Sprintf("Binary content not displayed.\nContent-Type: %s\nContent-Length: %s", mediaType, lengthStr)
}

func saveWebFetchArtifact(workDir, ext string, data []byte) (string, error) {
	absWork, err := filepath.Abs(workDir)
	if err != nil {
		return "", err
	}
	resolvedWork, err := filepath.EvalSymlinks(absWork)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(resolvedWork)
	if err != nil {
		return "", err
	}
	defer root.Close()

	if info, err := root.Lstat(artifactDirName); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("%s is not a real directory", artifactDirName)
		}
	} else if os.IsNotExist(err) {
		if err := root.Mkdir(artifactDirName, 0o700); err != nil {
			return "", err
		}
	} else {
		return "", err
	}

	sum := sha256.Sum256(data)
	fileName := fmt.Sprintf("fetch-%s%s", hex.EncodeToString(sum[:])[:12], ext)
	relPath := filepath.Join(artifactDirName, fileName)

	f, err := root.OpenFile(relPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if os.IsExist(err) {
			info, serr := root.Lstat(relPath)
			if serr == nil && info.Mode().IsRegular() && info.Size() == int64(len(data)) {
				return filepath.ToSlash(relPath), nil
			}
		}
		return "", err
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		_ = root.Remove(relPath)
		if werr != nil {
			return "", werr
		}
		return "", cerr
	}
	return filepath.ToSlash(relPath), nil
}

// --- HTML -> Markdown Renderer ---

type mdBuilder struct {
	buf       strings.Builder
	listStack []listContext
}

type listContext struct {
	ordered bool
	index   int
}

func renderHTMLToMarkdown(doc *html.Node) string {
	var b mdBuilder
	root := findBodyNode(doc)
	if root == nil {
		root = doc
	}
	b.walk(root, 0)
	return cleanMarkdown(b.buf.String())
}

func findBodyNode(n *html.Node) *html.Node {
	if n == nil {
		return nil
	}
	if n.Type == html.ElementNode && strings.EqualFold(n.Data, "body") {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if found := findBodyNode(c); found != nil {
			return found
		}
	}
	return nil
}

func shouldSkipElement(n *html.Node) bool {
	if n.Type != html.ElementNode {
		return false
	}
	switch strings.ToLower(n.Data) {
	case "script", "style", "noscript", "svg", "template", "head", "canvas", "iframe", "object", "embed":
		return true
	}
	for _, a := range n.Attr {
		key := strings.ToLower(a.Key)
		if key == "hidden" {
			return true
		}
		if key == "aria-hidden" && strings.EqualFold(strings.TrimSpace(a.Val), "true") {
			return true
		}
		if key == "style" {
			compact := strings.ReplaceAll(strings.ToLower(a.Val), " ", "")
			if strings.Contains(compact, "display:none") || strings.Contains(compact, "visibility:hidden") {
				return true
			}
		}
	}
	return false
}

func getAttr(n *html.Node, name string) (string, bool) {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, name) {
			return a.Val, true
		}
	}
	return "", false
}

func (b *mdBuilder) ensureNewlines(n int) {
	s := b.buf.String()
	if s == "" {
		return
	}
	trailing := 0
	for i := len(s) - 1; i >= 0 && s[i] == '\n'; i-- {
		trailing++
	}
	for trailing < n {
		b.buf.WriteByte('\n')
		trailing++
	}
}

func (b *mdBuilder) walk(n *html.Node, depth int) {
	if n == nil || depth > maxHTMLWalkDepth {
		return
	}
	if n.Type == html.TextNode {
		text := collapseInlineSpace(n.Data)
		if text == "" {
			return
		}
		if text == " " {
			cur := b.buf.String()
			if cur == "" || strings.HasSuffix(cur, " ") || strings.HasSuffix(cur, "\n") {
				return
			}
		}
		b.buf.WriteString(text)
		return
	}
	if n.Type != html.ElementNode {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			b.walk(c, depth+1)
		}
		return
	}
	if shouldSkipElement(n) {
		return
	}

	tag := strings.ToLower(n.Data)
	switch tag {
	case "h1", "h2", "h3", "h4", "h5", "h6":
		level := int(tag[1] - '0')
		content := strings.TrimSpace(renderInlineText(n, depth+1))
		if content == "" {
			return
		}
		b.ensureNewlines(2)
		b.buf.WriteString(strings.Repeat("#", level))
		b.buf.WriteByte(' ')
		b.buf.WriteString(content)
		b.ensureNewlines(2)

	case "p":
		b.ensureNewlines(2)
		b.walkChildren(n, depth+1)
		b.ensureNewlines(2)

	case "br":
		b.buf.WriteByte('\n')

	case "hr":
		b.ensureNewlines(2)
		b.buf.WriteString("---")
		b.ensureNewlines(2)

	case "pre":
		code, lang := extractPreCode(n)
		code = strings.Trim(normalizeNewlines(code), "\n")
		if code == "" {
			return
		}
		b.ensureNewlines(2)
		b.buf.WriteString("```")
		b.buf.WriteString(lang)
		b.buf.WriteByte('\n')
		b.buf.WriteString(code)
		b.buf.WriteString("\n```")
		b.ensureNewlines(2)

	case "code":
		raw := strings.TrimSpace(extractPlainText(n, depth+1))
		if raw == "" {
			return
		}
		if strings.Contains(raw, "`") {
			b.buf.WriteString("`` ")
			b.buf.WriteString(raw)
			b.buf.WriteString(" ``")
		} else {
			b.buf.WriteByte('`')
			b.buf.WriteString(raw)
			b.buf.WriteByte('`')
		}

	case "strong", "b":
		inner := strings.TrimSpace(renderInlineText(n, depth+1))
		if inner != "" {
			b.buf.WriteString("**")
			b.buf.WriteString(inner)
			b.buf.WriteString("**")
		}

	case "em", "i":
		inner := strings.TrimSpace(renderInlineText(n, depth+1))
		if inner != "" {
			b.buf.WriteByte('*')
			b.buf.WriteString(inner)
			b.buf.WriteByte('*')
		}

	case "del", "s":
		inner := strings.TrimSpace(renderInlineText(n, depth+1))
		if inner != "" {
			b.buf.WriteString("~~")
			b.buf.WriteString(inner)
			b.buf.WriteString("~~")
		}

	case "a":
		href, _ := getAttr(n, "href")
		href = strings.TrimSpace(href)
		inner := strings.TrimSpace(renderInlineText(n, depth+1))
		lowerHref := strings.ToLower(href)
		if href == "" || strings.HasPrefix(lowerHref, "javascript:") || href == "#" {
			if inner != "" {
				b.buf.WriteString(inner)
			}
			return
		}
		if inner == "" {
			inner = href
		}
		b.buf.WriteByte('[')
		b.buf.WriteString(inner)
		b.buf.WriteString("](")
		b.buf.WriteString(href)
		b.buf.WriteByte(')')

	case "img":
		alt, _ := getAttr(n, "alt")
		src, _ := getAttr(n, "src")
		alt = strings.TrimSpace(alt)
		src = strings.TrimSpace(src)
		if alt != "" && src != "" {
			b.buf.WriteString("![")
			b.buf.WriteString(alt)
			b.buf.WriteString("](")
			b.buf.WriteString(src)
			b.buf.WriteByte(')')
		} else if alt != "" {
			b.buf.WriteString(alt)
		}

	case "blockquote":
		var sub mdBuilder
		sub.walkChildren(n, depth+1)
		quoted := cleanMarkdown(sub.buf.String())
		if quoted == "" {
			return
		}
		b.ensureNewlines(2)
		for i, line := range strings.Split(quoted, "\n") {
			if i > 0 {
				b.buf.WriteByte('\n')
			}
			if strings.TrimSpace(line) == "" {
				b.buf.WriteByte('>')
			} else {
				b.buf.WriteString("> ")
				b.buf.WriteString(line)
			}
		}
		b.ensureNewlines(2)

	case "ul", "ol":
		ordered := tag == "ol"
		if len(b.listStack) == 0 {
			b.ensureNewlines(2)
		} else {
			b.ensureNewlines(1)
		}
		b.listStack = append(b.listStack, listContext{ordered: ordered})
		b.walkChildren(n, depth+1)
		b.listStack = b.listStack[:len(b.listStack)-1]
		if len(b.listStack) == 0 {
			b.ensureNewlines(2)
		} else {
			b.ensureNewlines(1)
		}

	case "li":
		indent := ""
		bullet := "- "
		if len(b.listStack) > 0 {
			top := &b.listStack[len(b.listStack)-1]
			indent = strings.Repeat("  ", len(b.listStack)-1)
			if top.ordered {
				top.index++
				bullet = fmt.Sprintf("%d. ", top.index)
			}
		}
		b.ensureNewlines(1)
		b.buf.WriteString(indent)
		b.buf.WriteString(bullet)
		startLen := b.buf.Len()
		b.walkChildren(n, depth+1)
		if b.buf.Len() == startLen {
			// Empty list item; keep clean.
			b.ensureNewlines(1)
			return
		}
		b.ensureNewlines(1)

	case "table":
		tbl := renderMarkdownTable(n, depth+1)
		if tbl != "" {
			b.ensureNewlines(2)
			b.buf.WriteString(tbl)
			b.ensureNewlines(2)
		}

	case "dt":
		inner := strings.TrimSpace(renderInlineText(n, depth+1))
		if inner != "" {
			b.ensureNewlines(2)
			b.buf.WriteString("**")
			b.buf.WriteString(inner)
			b.buf.WriteString("**")
			b.ensureNewlines(1)
		}

	case "dd":
		inner := strings.TrimSpace(renderInlineText(n, depth+1))
		if inner != "" {
			b.ensureNewlines(1)
			b.buf.WriteString(": ")
			b.buf.WriteString(inner)
			b.ensureNewlines(1)
		}

	case "div", "section", "article", "main", "header", "footer", "nav", "aside", "figure", "figcaption", "form", "fieldset", "details", "summary", "dl":
		b.ensureNewlines(1)
		b.walkChildren(n, depth+1)
		b.ensureNewlines(1)

	default:
		b.walkChildren(n, depth+1)
	}
}

func (b *mdBuilder) walkChildren(n *html.Node, depth int) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		b.walk(c, depth)
	}
}

func renderInlineText(n *html.Node, depth int) string {
	var sub mdBuilder
	sub.walkChildren(n, depth)
	return strings.TrimSpace(collapseInlineSpace(strings.ReplaceAll(sub.buf.String(), "\n", " ")))
}

func extractPlainText(n *html.Node, depth int) string {
	if n == nil || depth > maxHTMLWalkDepth {
		return ""
	}
	if n.Type == html.TextNode {
		return n.Data
	}
	if shouldSkipElement(n) {
		return ""
	}
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		b.WriteString(extractPlainText(c, depth+1))
	}
	return b.String()
}

func extractPreCode(pre *html.Node) (string, string) {
	lang := ""
	for c := pre.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && strings.EqualFold(c.Data, "code") {
			if cls, ok := getAttr(c, "class"); ok {
				for _, tok := range strings.Fields(cls) {
					if after, ok := strings.CutPrefix(strings.ToLower(tok), "language-"); ok && isSafeLangToken(after) {
						lang = after
						break
					}
					if after, ok := strings.CutPrefix(strings.ToLower(tok), "lang-"); ok && isSafeLangToken(after) {
						lang = after
						break
					}
				}
			}
			break
		}
	}
	return extractPlainText(pre, 0), lang
}

func isSafeLangToken(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '+' || r == '#') {
			return false
		}
	}
	return true
}

func renderMarkdownTable(table *html.Node, depth int) string {
	var rows [][]string
	var collect func(n *html.Node, d int)
	collect = func(n *html.Node, d int) {
		if n == nil || d > maxHTMLWalkDepth || shouldSkipElement(n) {
			return
		}
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			if tag == "table" && n != table {
				return
			}
			if tag == "tr" {
				var cells []string
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					if c.Type == html.ElementNode {
						ct := strings.ToLower(c.Data)
						if ct == "th" || ct == "td" {
							cell := strings.TrimSpace(renderInlineText(c, d+1))
							cell = strings.ReplaceAll(cell, "|", `\|`)
							cells = append(cells, cell)
						}
					}
				}
				if len(cells) > 0 {
					rows = append(rows, cells)
				}
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			collect(c, d+1)
		}
	}
	collect(table, depth)
	if len(rows) == 0 {
		return ""
	}
	cols := 0
	for _, r := range rows {
		if len(r) > cols {
			cols = len(r)
		}
	}
	if cols == 0 {
		return ""
	}
	var b strings.Builder
	writeRow := func(r []string) {
		b.WriteByte('|')
		for i := 0; i < cols; i++ {
			b.WriteByte(' ')
			if i < len(r) {
				b.WriteString(r[i])
			}
			b.WriteString(" |")
		}
		b.WriteByte('\n')
	}
	writeRow(rows[0])
	b.WriteByte('|')
	for i := 0; i < cols; i++ {
		b.WriteString(" --- |")
	}
	b.WriteByte('\n')
	for _, r := range rows[1:] {
		writeRow(r)
	}
	return strings.TrimRight(b.String(), "\n")
}

func collapseInlineSpace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inSpace := false
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\f' {
			if !inSpace {
				b.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		inSpace = false
		b.WriteRune(r)
	}
	return b.String()
}

func cleanMarkdown(s string) string {
	lines := strings.Split(normalizeNewlines(s), "\n")
	var out []string
	blankRun := 0
	inFence := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			blankRun = 0
			out = append(out, strings.TrimRight(line, " \t"))
			continue
		}
		if inFence {
			out = append(out, line)
			continue
		}
		cleaned := strings.TrimRight(line, " \t")
		if trimmed == "" {
			if len(out) == 0 || blankRun >= 1 {
				continue
			}
			blankRun++
			out = append(out, "")
			continue
		}
		blankRun = 0
		// Preserve leading indentation for nested lists, trim single leading space noise.
		if !strings.HasPrefix(cleaned, "  ") && strings.HasPrefix(cleaned, " ") {
			cleaned = strings.TrimLeft(cleaned, " ")
		}
		out = append(out, cleaned)
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return strings.Join(out, "\n")
}

// --- Bot Wall & Empty SPA Shell Detection ---

func detectBlockedHTML(doc *html.Node, rawHTML, renderedMD string) bool {
	lowerHTML := strings.ToLower(rawHTML)
	visibleCompact := strings.Join(strings.Fields(renderedMD), " ")
	visibleLen := len(visibleCompact)

	// High-confidence bot/challenge structural markers.
	strongMarkers := []string{
		"cf-browser-verification",
		"cf_chl_opt",
		"cdn-cgi/challenge-platform",
		"challenge-running",
		"_pxcaptcha",
		"px-captcha",
		"geo.captcha-delivery.com",
		"_incapsula_resource",
		"ddg-challenge",
		"anomaly-modal",
		"bots use duckduckgo too",
	}
	if visibleLen < 1500 {
		for _, m := range strongMarkers {
			if strings.Contains(lowerHTML, m) {
				return true
			}
		}
	}

	var (
		title           string
		scriptCount     int
		hasSPAMount     bool
		noscriptNeedsJS bool
	)
	var walk func(n *html.Node, depth int)
	walk = func(n *html.Node, depth int) {
		if n == nil || depth > maxHTMLWalkDepth {
			return
		}
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			switch tag {
			case "title":
				if title == "" {
					title = strings.ToLower(strings.TrimSpace(extractPlainText(n, depth+1)))
				}
			case "script":
				scriptCount++
			case "noscript":
				txt := strings.ToLower(extractPlainText(n, depth+1))
				if containsAnyFold(txt, "enable javascript", "javascript is required", "requires javascript", "turn on javascript") {
					noscriptNeedsJS = true
				}
			case "app-root":
				hasSPAMount = true
			}
			if id, ok := getAttr(n, "id"); ok {
				switch strings.ToLower(strings.TrimSpace(id)) {
				case "root", "app", "__next", "__nuxt", "svelte", "react-root", "vue-app":
					hasSPAMount = true
				}
			}
			if _, ok := getAttr(n, "data-reactroot"); ok {
				hasSPAMount = true
			}
			if _, ok := getAttr(n, "ng-app"); ok {
				hasSPAMount = true
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, depth+1)
		}
	}
	walk(doc, 0)

	// Textual challenge phrases on short pages or challenge titles.
	if visibleLen < 800 {
		challengeTitles := []string{
			"just a moment",
			"attention required",
			"checking your browser",
			"access denied",
			"ddos-guard",
			"bot verification",
			"are you a robot",
		}
		for _, ct := range challengeTitles {
			if strings.Contains(title, ct) {
				return true
			}
		}
		challengePhrases := []string{
			"checking your browser",
			"just a moment...",
			"attention required! | cloudflare",
			"enable javascript and cookies to continue",
			"please verify you are a human",
			"verify you are human",
			"perimeterx",
			"ddos-guard",
		}
		lowerVisible := strings.ToLower(visibleCompact)
		for _, p := range challengePhrases {
			if strings.Contains(lowerHTML, p) || strings.Contains(lowerVisible, p) {
				return true
			}
		}
	}

	// Empty SPA shell heuristic: scripts present + <100 visible chars + clear SPA mount or empty body/noscript JS warning.
	if scriptCount > 0 && visibleLen < 100 {
		if visibleLen == 0 || noscriptNeedsJS || (hasSPAMount && visibleLen <= 20) {
			return true
		}
	}
	return false
}

// --- HTML Recon Extraction ---

func extractHTMLRecon(doc *html.Node) string {
	var (
		comments  []string
		scripts   []string
		forms     []string
		metas     []string
		endpoints []string
	)
	seenComment := map[string]bool{}
	seenScript := map[string]bool{}
	seenMeta := map[string]bool{}
	seenEndpoint := map[string]bool{}

	addEndpoint := func(ep string) {
		ep = strings.TrimSpace(ep)
		if ep == "" || ep == "/" || strings.HasPrefix(ep, "//") || len(endpoints) >= maxReconEndpoints {
			return
		}
		if isLikelyEndpoint(ep) && !seenEndpoint[ep] {
			seenEndpoint[ep] = true
			endpoints = append(endpoints, ep)
		}
	}

	scanEndpointsInText := func(text string) {
		for _, m := range endpointQuotedPathRe.FindAllStringSubmatch(text, -1) {
			if len(m) >= 2 {
				addEndpoint(m[1])
			}
		}
		for _, m := range endpointFullURLRe.FindAllStringSubmatch(text, -1) {
			if len(m) >= 2 {
				addEndpoint(m[1])
			}
		}
	}

	var walk func(n *html.Node, depth int)
	walk = func(n *html.Node, depth int) {
		if n == nil || depth > maxHTMLWalkDepth {
			return
		}
		if n.Type == html.CommentNode {
			c := strings.TrimSpace(collapseInlineSpace(n.Data))
			if c != "" && len(comments) < maxReconComments {
				if len(c) > maxReconCommentLen {
					c = cutUTF8Bytes(c, maxReconCommentLen) + "…"
				}
				if !seenComment[c] {
					seenComment[c] = true
					comments = append(comments, c)
				}
			}
			return
		}
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			switch tag {
			case "script":
				if src, ok := getAttr(n, "src"); ok {
					src = strings.TrimSpace(src)
					if src != "" && !seenScript[src] && len(scripts) < maxReconScripts {
						seenScript[src] = true
						scripts = append(scripts, src)
					}
				} else {
					scanEndpointsInText(extractScriptBody(n))
				}
			case "form":
				if len(forms) < maxReconForms {
					forms = append(forms, summarizeForm(n, depth+1))
				}
				if action, ok := getAttr(n, "action"); ok {
					addEndpoint(action)
				}
			case "meta":
				if len(metas) < maxReconMeta {
					if m := summarizeMeta(n); m != "" && !seenMeta[m] {
						seenMeta[m] = true
						metas = append(metas, m)
					}
				}
			}
			for _, a := range n.Attr {
				key := strings.ToLower(a.Key)
				if key == "data-url" || key == "data-endpoint" || key == "data-api" || key == "data-href" || key == "hx-get" || key == "hx-post" || key == "hx-put" || key == "hx-delete" {
					addEndpoint(a.Val)
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, depth+1)
		}
	}
	walk(doc, 0)

	var b strings.Builder
	b.WriteString("## Extracted HTML Recon")
	writeSection := func(title string, items []string, format func(string) string) {
		if len(items) == 0 {
			return
		}
		b.WriteString("\n\n### ")
		b.WriteString(title)
		for _, item := range items {
			b.WriteString("\n- ")
			if format != nil {
				b.WriteString(format(item))
			} else {
				b.WriteString(item)
			}
		}
	}
	writeSection("Comments", comments, func(s string) string { return "<!-- " + s + " -->" })
	writeSection("Scripts", scripts, nil)
	writeSection("Forms", forms, nil)
	writeSection("Meta Tags", metas, nil)
	writeSection("Inline Endpoints", endpoints, nil)

	if len(comments) == 0 && len(scripts) == 0 && len(forms) == 0 && len(metas) == 0 && len(endpoints) == 0 {
		b.WriteString("\n\n(no comments, scripts, forms, meta tags, or inline endpoints found)")
	}
	return b.String()
}

func extractScriptBody(script *html.Node) string {
	var b strings.Builder
	for c := script.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.TextNode {
			b.WriteString(c.Data)
		}
	}
	return b.String()
}

func summarizeForm(form *html.Node, depth int) string {
	method, _ := getAttr(form, "method")
	method = strings.ToUpper(strings.TrimSpace(method))
	if method == "" {
		method = "GET"
	}
	action, _ := getAttr(form, "action")
	action = strings.TrimSpace(action)
	if action == "" {
		action = "(current URL)"
	}
	var inputs []string
	var walk func(n *html.Node, d int)
	walk = func(n *html.Node, d int) {
		if n == nil || d > maxHTMLWalkDepth {
			return
		}
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			switch tag {
			case "input", "select", "textarea", "button":
				name, _ := getAttr(n, "name")
				if name == "" {
					name, _ = getAttr(n, "id")
				}
				typ, _ := getAttr(n, "type")
				typ = strings.ToLower(strings.TrimSpace(typ))
				if typ == "" {
					if tag == "input" {
						typ = "text"
					} else {
						typ = tag
					}
				}
				if name == "" && tag == "button" {
					break
				}
				if name == "" {
					name = "(unnamed)"
				}
				entry := fmt.Sprintf("%s[%s]", name, typ)
				if typ == "hidden" {
					if val, ok := getAttr(n, "value"); ok && val != "" {
						if len(val) > 120 {
							val = cutUTF8Bytes(val, 120) + "…"
						}
						entry += fmt.Sprintf("=%q", val)
					}
				}
				inputs = append(inputs, entry)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, d+1)
		}
	}
	walk(form, depth)
	if len(inputs) == 0 {
		return fmt.Sprintf("%s %s", method, action)
	}
	return fmt.Sprintf("%s %s (inputs: %s)", method, action, strings.Join(inputs, ", "))
}

func summarizeMeta(n *html.Node) string {
	if cs, ok := getAttr(n, "charset"); ok && strings.TrimSpace(cs) != "" {
		return "charset: " + strings.TrimSpace(cs)
	}
	key := ""
	for _, attr := range []string{"name", "property", "http-equiv"} {
		if v, ok := getAttr(n, attr); ok && strings.TrimSpace(v) != "" {
			key = strings.TrimSpace(v)
			break
		}
	}
	content, _ := getAttr(n, "content")
	content = strings.TrimSpace(collapseInlineSpace(content))
	if key == "" && content == "" {
		return ""
	}
	if len(content) > 200 {
		content = cutUTF8Bytes(content, 200) + "…"
	}
	if key == "" {
		return content
	}
	return key + ": " + content
}

func isLikelyEndpoint(ep string) bool {
	lower := strings.ToLower(ep)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return true
	}
	if !strings.HasPrefix(ep, "/") || strings.HasPrefix(ep, "//") {
		return false
	}
	// Skip common static asset extensions and MIME-like strings.
	for _, ext := range []string{".css", ".png", ".jpg", ".jpeg", ".gif", ".svg", ".ico", ".woff", ".woff2", ".ttf", ".eot", ".map"} {
		if strings.HasSuffix(lower, ext) {
			return false
		}
	}
	for _, prefix := range []string{"/api", "/v1", "/v2", "/v3", "/graphql", "/auth", "/oauth", "/login", "/logout", "/admin", "/internal", "/rest", "/rpc", "/ajax", "/webhook", "/ws", "/socket", "/user", "/users", "/account", "/session", "/token", "/config", "/debug", "/health", "/metrics", "/upload", "/download", "/search", "/query"} {
		if lower == prefix || strings.HasPrefix(lower, prefix+"/") || strings.HasPrefix(lower, prefix+"?") {
			return true
		}
	}
	// Accept multi-segment paths (e.g. /foo/bar) that aren't obviously CSS/HTML fragments.
	return strings.Count(strings.SplitN(ep, "?", 2)[0], "/") >= 2
}
