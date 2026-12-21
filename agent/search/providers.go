// SPDX-License-Identifier: AGPL-3.0-or-later

package search

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"golang.org/x/net/html"
)

// Fixed HTTPS provider endpoints admitted by Kudeta's egress gateway.
const (
	DDGEndpoint       = "https://html.duckduckgo.com/html/"
	StartpageEndpoint = "https://www.startpage.com/sp/search"
	MojeekEndpoint    = "https://www.mojeek.com/search"
	HNAlgoliaEndpoint = "https://hn.algolia.com/api/v1/search"
	BraveEndpoint     = "https://api.search.brave.com/res/v1/web/search"
	TavilyEndpoint    = "https://api.tavily.com/search"

	maxResponseBytes = 2 << 20 // 2 MiB safety ceiling per upstream HTTP body
)

// Sentinel errors for callers inspecting failure categories via errors.Is.
var (
	ErrRateLimited   = errors.New("rate limited")
	ErrAuth          = errors.New("authentication failed")
	ErrGatewayDenied = errors.New("gateway denied request")
	ErrTLS           = errors.New("TLS verification failed")
	ErrNetwork       = errors.New("network error")
	ErrUpstream5xx   = errors.New("upstream server error")
)

// ErrorKind classifies provider errors to drive cooldown and fallback decisions.
type ErrorKind int

const (
	ErrKindOther ErrorKind = iota
	ErrKindRateLimited
	ErrKindUpstream5xx
	ErrKindNetwork
	ErrKindAuth
	ErrKindBadRequest
	ErrKindGatewayDenied
	ErrKindTLS
)

// ProviderError is a sanitized, structured search provider failure.
type ProviderError struct {
	Provider   string
	Kind       ErrorKind
	StatusCode int
	Message    string
	Cause      error
}

func (e *ProviderError) Error() string {
	if e == nil {
		return ""
	}
	if e.Provider != "" {
		return e.Provider + ": " + e.Message
	}
	return e.Message
}

func (e *ProviderError) Unwrap() error {
	if e == nil {
		return nil
	}
	switch e.Kind {
	case ErrKindRateLimited:
		return ErrRateLimited
	case ErrKindAuth:
		return ErrAuth
	case ErrKindGatewayDenied:
		return ErrGatewayDenied
	case ErrKindTLS:
		return ErrTLS
	case ErrKindNetwork:
		return ErrNetwork
	case ErrKindUpstream5xx:
		return ErrUpstream5xx
	default:
		return e.Cause
	}
}

// CanFallback reports whether a keyed/primary failure should fall back to
// keyless public meta-search. Auth, TLS, bad-request, and gateway security
// denials NEVER fall back.
func (e *ProviderError) CanFallback() bool {
	if e == nil {
		return false
	}
	switch e.Kind {
	case ErrKindRateLimited, ErrKindUpstream5xx, ErrKindNetwork:
		return true
	default:
		return false
	}
}

// TriggersCooldown reports whether this error should place the engine in the
// 5-minute 429 cooldown window.
func (e *ProviderError) TriggersCooldown() bool {
	return e != nil && e.Kind == ErrKindRateLimited
}

// CanFallbackError inspects any error (wrapped or direct).
func CanFallbackError(err error) bool {
	if err == nil {
		return false
	}
	var pe *ProviderError
	if errors.As(err, &pe) {
		return pe.CanFallback()
	}
	return errors.Is(err, ErrRateLimited) || errors.Is(err, ErrUpstream5xx) || errors.Is(err, ErrNetwork)
}

// TriggersCooldownError reports whether err is a rate-limit error.
func TriggersCooldownError(err error) bool {
	if err == nil {
		return false
	}
	var pe *ProviderError
	if errors.As(err, &pe) {
		return pe.TriggersCooldown()
	}
	return errors.Is(err, ErrRateLimited)
}

// DialFailureCounter tracks TCP/proxy dial failures observed by the gateway
// dialer so gateway 502 responses can distinguish transient dial failures from
// TLS certificate verification failures.
type DialFailureCounter interface {
	Failures() int64
}

func dialFailureSnapshot(c DialFailureCounter) int64 {
	if c == nil {
		return 0
	}
	return c.Failures()
}

// Provider executes a single structured search against one search backend.
type Provider interface {
	Name() string
	Search(ctx context.Context, q StructuredQuery, limit int) ([]Result, error)
}

// DeepSeekEndpoint validates and normalizes a DeepSeek Anthropic-format base
// URL to its /v1/messages endpoint. Only strict HTTPS endpoints without
// userinfo, query, or fragment are admitted.
func DeepSeekEndpoint(baseURL string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("DeepSeek search requires a valid HTTPS endpoint")
	}
	if strings.HasSuffix(base, "/v1/messages") {
		return base, nil
	}
	if strings.HasSuffix(base, "/v1") {
		return base + "/messages", nil
	}
	return base + "/v1/messages", nil
}

// classifyHTTPStatus maps non-200 HTTP responses (including Kudeta egress
// gateway errors) into sanitized ProviderError categories. Raw upstream bodies
// are never echoed into returned diagnostics.
func classifyHTTPStatus(provider string, status int, bodyPrefix string, dialFailed bool) *ProviderError {
	low := strings.ToLower(strings.TrimSpace(bodyPrefix))

	// Detect responses synthesized by Kudeta's HTTPS-only egress gateway.
	if strings.Contains(low, "search requires https") {
		return &ProviderError{
			Provider:   provider,
			Kind:       ErrKindGatewayDenied,
			StatusCode: status,
			Message:    "blocked non-HTTPS request or redirect at search gateway",
		}
	}
	if strings.HasPrefix(low, "kudeta egress:") {
		if strings.Contains(low, "target resolution failed") {
			return &ProviderError{
				Provider:   provider,
				Kind:       ErrKindNetwork,
				StatusCode: status,
				Message:    "DNS resolution failed at search gateway",
			}
		}
		if status == http.StatusBadGateway && strings.Contains(low, "upstream request failed") {
			if dialFailed {
				return &ProviderError{
					Provider:   provider,
					Kind:       ErrKindNetwork,
					StatusCode: status,
					Message:    "upstream connection failed via search gateway",
				}
			}
			// TCP dial succeeded, so a gateway 502 indicates TLS verification or
			// upstream handshake rejection — never mask with fallback.
			return &ProviderError{
				Provider:   provider,
				Kind:       ErrKindTLS,
				StatusCode: status,
				Message:    "upstream TLS verification or handshake failed at search gateway",
			}
		}
		return &ProviderError{
			Provider:   provider,
			Kind:       ErrKindGatewayDenied,
			StatusCode: status,
			Message:    fmt.Sprintf("request denied by search gateway (HTTP %d)", status),
		}
	}

	switch {
	case status == http.StatusTooManyRequests || status == http.StatusAccepted:
		return &ProviderError{
			Provider:   provider,
			Kind:       ErrKindRateLimited,
			StatusCode: status,
			Message:    fmt.Sprintf("HTTP %d rate-limited", status),
		}
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return &ProviderError{
			Provider:   provider,
			Kind:       ErrKindAuth,
			StatusCode: status,
			Message:    fmt.Sprintf("HTTP %d authentication or access rejected (check API key/permissions)", status),
		}
	case status >= 500 && status <= 599:
		return &ProviderError{
			Provider:   provider,
			Kind:       ErrKindUpstream5xx,
			StatusCode: status,
			Message:    fmt.Sprintf("HTTP %d upstream server error", status),
		}
	default:
		return &ProviderError{
			Provider:   provider,
			Kind:       ErrKindBadRequest,
			StatusCode: status,
			Message:    fmt.Sprintf("HTTP %d error", status),
		}
	}
}

// classifyTransportError converts client.Do errors into sanitized ProviderErrors.
func classifyTransportError(provider string, err error, secrets ...string) *ProviderError {
	if err == nil {
		return nil
	}
	var pe *ProviderError
	if errors.As(err, &pe) {
		return pe
	}
	if errors.Is(err, ErrGatewayDenied) {
		return &ProviderError{
			Provider: provider,
			Kind:     ErrKindGatewayDenied,
			Message:  "redirect or non-HTTPS request rejected by search gateway",
			Cause:    err,
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &ProviderError{
			Provider: provider,
			Kind:     ErrKindNetwork,
			Message:  "request timed out",
			Cause:    err,
		}
	}
	if errors.Is(err, context.Canceled) {
		return &ProviderError{
			Provider: provider,
			Kind:     ErrKindOther,
			Message:  "request canceled",
			Cause:    err,
		}
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "x509:") || strings.Contains(msg, "tls:") || strings.Contains(msg, "certificate") {
		return &ProviderError{
			Provider: provider,
			Kind:     ErrKindTLS,
			Message:  "TLS certificate verification failed",
			Cause:    err,
		}
	}
	if strings.Contains(msg, "search requires https") || strings.Contains(msg, "redirect") && strings.Contains(msg, "https") {
		return &ProviderError{
			Provider: provider,
			Kind:     ErrKindGatewayDenied,
			Message:  "non-HTTPS redirect rejected by search gateway",
			Cause:    err,
		}
	}
	clean := SanitizeDiagnostic(err.Error(), secrets...)
	return &ProviderError{
		Provider: provider,
		Kind:     ErrKindNetwork,
		Message:  "network error (" + clean + ")",
		Cause:    err,
	}
}

var (
	reBearerSecret = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._\-+/=]{4,}`)
	reKVSecret     = regexp.MustCompile(`(?i)\b(api[_-]?key|x-api-key|x-subscription-token|authorization|proxy-authorization|access[_-]?token|secret|password)\s*[:=]\s*[^\s,;\"']+`)
	reURLCreds     = regexp.MustCompile(`(?i)\b(https?|socks5h?)://[^\s/@:]+:[^\s/@]+@`)
	reKnownTokens  = regexp.MustCompile(`\b(?:tvly-[A-Za-z0-9_-]{6,}|BSA[A-Za-z0-9_-]{12,}|sk-[A-Za-z0-9_-]{10,})\b`)
)

// SanitizeDiagnostic scrubs explicit secret values, Bearer/Basic tokens,
// credentialed proxy URLs, and known API key prefixes from diagnostic text.
func SanitizeDiagnostic(msg string, secrets ...string) string {
	out := msg
	for _, s := range secrets {
		s = strings.TrimSpace(s)
		if len(s) >= 4 {
			out = strings.ReplaceAll(out, s, "[REDACTED]")
			// Also strip URL-encoded variants of proxy passwords or keys.
			if esc := url.QueryEscape(s); esc != s && len(esc) >= 4 {
				out = strings.ReplaceAll(out, esc, "[REDACTED]")
			}
		}
	}
	out = reURLCreds.ReplaceAllString(out, "$1://[REDACTED]@")
	out = reBearerSecret.ReplaceAllString(out, "$1 [REDACTED]")
	out = reKVSecret.ReplaceAllString(out, "$1=[REDACTED]")
	out = reKnownTokens.ReplaceAllString(out, "[REDACTED]")
	if len(out) > 400 {
		out = out[:400] + "..."
	}
	return out
}

// ─── Brave Search API ────────────────────────────────────────────────────────

// BraveProvider queries the official Brave Search API with freshness support.
type BraveProvider struct {
	Client       *http.Client
	APIKey       string
	Endpoint     string
	DialFailures DialFailureCounter
	Now          func() time.Time
}

func (p *BraveProvider) Name() string { return "brave-free" }

func (p *BraveProvider) now() time.Time {
	if p.Now != nil {
		return p.Now().UTC()
	}
	return time.Now().UTC()
}

func (p *BraveProvider) Search(ctx context.Context, q StructuredQuery, limit int) ([]Result, error) {
	if strings.TrimSpace(p.APIKey) == "" {
		return nil, &ProviderError{Provider: p.Name(), Kind: ErrKindAuth, Message: "missing Brave Search API key"}
	}
	endpoint := p.Endpoint
	if endpoint == "" {
		endpoint = BraveEndpoint
	}
	if limit <= 0 {
		limit = 5
	}
	if limit > 20 {
		limit = 20
	}
	now := p.now()
	rendered, freshness := q.RenderBrave(now)
	params := url.Values{
		"q":     {rendered},
		"count": {fmt.Sprintf("%d", limit)},
	}
	if freshness != "" {
		params.Set("freshness", freshness)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return nil, classifyTransportError(p.Name(), err, p.APIKey)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Subscription-Token", p.APIKey)

	failsBefore := dialFailureSnapshot(p.DialFailures)
	resp, err := p.Client.Do(req)
	if err != nil {
		return nil, classifyTransportError(p.Name(), err, p.APIKey)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, classifyTransportError(p.Name(), err, p.APIKey)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, classifyHTTPStatus(p.Name(), resp.StatusCode, string(body[:min(len(body), 512)]), dialFailureSnapshot(p.DialFailures) > failsBefore)
	}

	var payload struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
				PageAge     string `json:"page_age"`
				Age         string `json:"age"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, &ProviderError{Provider: p.Name(), Kind: ErrKindOther, Message: "could not parse Brave Search response", Cause: err}
	}

	out := make([]Result, 0, min(len(payload.Web.Results), limit))
	for _, r := range payload.Web.Results {
		if len(out) >= limit {
			break
		}
		if !isSafeHTTPURL(r.URL) {
			continue
		}
		res := Result{
			Title:    collapseWS(stripHTML(r.Title)),
			URL:      strings.TrimSpace(r.URL),
			Snippet:  collapseWS(stripHTML(r.Description)),
			Engine:   p.Name(),
			Sources:  []string{p.Name()},
			Position: len(out) + 1,
		}
		dateRaw := strings.TrimSpace(r.PageAge)
		if dateRaw == "" {
			dateRaw = strings.TrimSpace(r.Age)
		}
		if dateRaw != "" {
			if t, ok := ParseDate(dateRaw, now); ok {
				res.PublishedAt = &t
				res.Published = t.Format("2006-01-02")
			} else {
				res.Published = dateRaw
			}
		}
		out = append(out, res)
	}
	return out, nil
}

// ─── Tavily Search API ───────────────────────────────────────────────────────

// TavilyProvider queries the official Tavily Search API with time_range support.
type TavilyProvider struct {
	Client       *http.Client
	APIKey       string
	Endpoint     string
	DialFailures DialFailureCounter
	Now          func() time.Time
}

func (p *TavilyProvider) Name() string { return "tavily" }

func (p *TavilyProvider) now() time.Time {
	if p.Now != nil {
		return p.Now().UTC()
	}
	return time.Now().UTC()
}

func (p *TavilyProvider) Search(ctx context.Context, q StructuredQuery, limit int) ([]Result, error) {
	if strings.TrimSpace(p.APIKey) == "" {
		return nil, &ProviderError{Provider: p.Name(), Kind: ErrKindAuth, Message: "missing Tavily API key"}
	}
	endpoint := p.Endpoint
	if endpoint == "" {
		endpoint = TavilyEndpoint
	}
	if limit <= 0 {
		limit = 5
	}
	if limit > 20 {
		limit = 20
	}
	rendered, timeRange, startDate, endDate, includeDomains, excludeDomains := q.RenderTavily()
	reqPayload := map[string]any{
		"api_key":      p.APIKey,
		"query":        rendered,
		"max_results":  limit,
		"search_depth": "basic",
	}
	if timeRange != "" {
		reqPayload["time_range"] = timeRange
	}
	if startDate != "" {
		reqPayload["start_date"] = startDate
	}
	if endDate != "" {
		reqPayload["end_date"] = endDate
	}
	if len(includeDomains) > 0 {
		reqPayload["include_domains"] = includeDomains
	}
	if len(excludeDomains) > 0 {
		reqPayload["exclude_domains"] = excludeDomains
	}

	rawReq, err := json.Marshal(reqPayload)
	if err != nil {
		return nil, &ProviderError{Provider: p.Name(), Kind: ErrKindOther, Message: "could not encode request", Cause: err}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(rawReq)))
	if err != nil {
		return nil, classifyTransportError(p.Name(), err, p.APIKey)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	failsBefore := dialFailureSnapshot(p.DialFailures)
	resp, err := p.Client.Do(req)
	if err != nil {
		return nil, classifyTransportError(p.Name(), err, p.APIKey)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, classifyTransportError(p.Name(), err, p.APIKey)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, classifyHTTPStatus(p.Name(), resp.StatusCode, string(body[:min(len(body), 512)]), dialFailureSnapshot(p.DialFailures) > failsBefore)
	}

	var payload struct {
		Results []struct {
			Title         string `json:"title"`
			URL           string `json:"url"`
			Content       string `json:"content"`
			PublishedDate string `json:"published_date"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, &ProviderError{Provider: p.Name(), Kind: ErrKindOther, Message: "could not parse Tavily Search response", Cause: err}
	}

	now := p.now()
	out := make([]Result, 0, min(len(payload.Results), limit))
	for _, r := range payload.Results {
		if len(out) >= limit {
			break
		}
		if !isSafeHTTPURL(r.URL) {
			continue
		}
		res := Result{
			Title:    collapseWS(r.Title),
			URL:      strings.TrimSpace(r.URL),
			Snippet:  collapseWS(r.Content),
			Engine:   p.Name(),
			Sources:  []string{p.Name()},
			Position: len(out) + 1,
		}
		if d := strings.TrimSpace(r.PublishedDate); d != "" {
			if t, ok := ParseDate(d, now); ok {
				res.PublishedAt = &t
				res.Published = t.Format("2006-01-02")
			} else {
				res.Published = d
			}
		}
		out = append(out, res)
	}
	return out, nil
}

// ─── DeepSeek Anthropic-Format Server-Side Search ────────────────────────────

// DeepSeekProvider drives DeepSeek's server-side web_search_20250305 tool via
// its Anthropic-compatible /v1/messages streaming endpoint through Kudeta's
// HTTPS-only egress gateway.
type DeepSeekProvider struct {
	Client       *http.Client
	APIKey       string
	Model        string
	Endpoint     string
	DialFailures DialFailureCounter
	Now          func() time.Time
}

func (p *DeepSeekProvider) Name() string { return "deepseek" }

func (p *DeepSeekProvider) now() time.Time {
	if p.Now != nil {
		return p.Now().UTC()
	}
	return time.Now().UTC()
}

func (p *DeepSeekProvider) Search(ctx context.Context, q StructuredQuery, limit int) ([]Result, error) {
	if strings.TrimSpace(p.APIKey) == "" {
		return nil, &ProviderError{Provider: p.Name(), Kind: ErrKindAuth, Message: "missing DeepSeek API key"}
	}
	if strings.TrimSpace(p.Model) == "" {
		return nil, &ProviderError{Provider: p.Name(), Kind: ErrKindBadRequest, Message: "missing DeepSeek model name"}
	}
	endpoint, err := DeepSeekEndpoint(p.Endpoint)
	if err != nil {
		return nil, &ProviderError{Provider: p.Name(), Kind: ErrKindBadRequest, Message: err.Error(), Cause: err}
	}
	if limit <= 0 {
		limit = 5
	}
	if limit > 20 {
		limit = 20
	}
	maxUses := (limit + 9) / 10
	if maxUses < 1 {
		maxUses = 1
	}
	if maxUses > 3 {
		maxUses = 3
	}

	rawReq, err := json.Marshal(map[string]any{
		"model":      p.Model,
		"max_tokens": 1024,
		"stream":     true,
		"messages": []any{map[string]any{
			"role":    "user",
			"content": "Search the web for: " + q.RenderDeepSeek() + "\n\nUse the web_search tool. Do not answer from memory; reply with at most one short sentence once the search is done.",
		}},
		"tools": []any{map[string]any{
			"type":     "web_search_20250305",
			"name":     "web_search",
			"max_uses": maxUses,
		}},
	})
	if err != nil {
		return nil, &ProviderError{Provider: p.Name(), Kind: ErrKindOther, Message: "could not encode request", Cause: err}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(rawReq)))
	if err != nil {
		return nil, classifyTransportError(p.Name(), err, p.APIKey)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("x-api-key", p.APIKey)
	req.Header.Set("anthropic-version", "2023-06-01")

	failsBefore := dialFailureSnapshot(p.DialFailures)
	resp, err := p.Client.Do(req)
	if err != nil {
		return nil, classifyTransportError(p.Name(), err, p.APIKey)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		prefix, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, classifyHTTPStatus(p.Name(), resp.StatusCode, string(prefix), dialFailureSnapshot(p.DialFailures) > failsBefore)
	}
	return p.parseStream(resp.Body, limit)
}

func (p *DeepSeekProvider) parseStream(r io.Reader, limit int) ([]Result, error) {
	sc := bufio.NewScanner(io.LimitReader(r, maxResponseBytes))
	sc.Buffer(make([]byte, 0, 64*1024), maxResponseBytes)

	now := p.now()
	var out []Result
	var toolErr string
	seen := map[string]bool{}
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(line[len("data:"):])
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var frame struct {
			Type         string `json:"type"`
			ContentBlock struct {
				Type    string `json:"type"`
				Content []struct {
					Type      string `json:"type"`
					Title     string `json:"title"`
					URL       string `json:"url"`
					PageAge   string `json:"page_age"`
					ErrorCode string `json:"error_code"`
				} `json:"content"`
			} `json:"content_block"`
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(payload), &frame); err != nil {
			continue
		}
		if frame.Type == "error" && (frame.Error.Message != "" || frame.Error.Type != "") {
			kind := ErrKindOther
			if strings.Contains(strings.ToLower(frame.Error.Type), "rate_limit") {
				kind = ErrKindRateLimited
			} else if strings.Contains(strings.ToLower(frame.Error.Type), "auth") {
				kind = ErrKindAuth
			}
			return nil, &ProviderError{
				Provider: p.Name(),
				Kind:     kind,
				Message:  "stream error (" + SanitizeDiagnostic(firstNonEmpty(frame.Error.Type, "upstream error"), p.APIKey) + ")",
			}
		}
		if frame.Type != "content_block_start" || frame.ContentBlock.Type != "web_search_tool_result" {
			continue
		}
		for _, hit := range frame.ContentBlock.Content {
			if hit.ErrorCode != "" {
				if toolErr == "" {
					toolErr = hit.ErrorCode
				}
				continue
			}
			if !isSafeHTTPURL(hit.URL) || seen[hit.URL] {
				continue
			}
			seen[hit.URL] = true
			res := Result{
				Title:    firstNonEmpty(collapseWS(hit.Title), hostOf(hit.URL)),
				URL:      strings.TrimSpace(hit.URL),
				Engine:   p.Name(),
				Sources:  []string{p.Name()},
				Position: len(out) + 1,
			}
			if age := strings.TrimSpace(hit.PageAge); age != "" {
				if t, ok := ParseDate(age, now); ok {
					res.PublishedAt = &t
					res.Published = t.Format("2006-01-02")
				} else {
					res.Published = age
				}
			}
			out = append(out, res)
			if len(out) >= limit {
				return out, nil
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, &ProviderError{Provider: p.Name(), Kind: ErrKindNetwork, Message: "error reading DeepSeek search stream", Cause: err}
	}
	if len(out) == 0 && toolErr != "" {
		kind := ErrKindOther
		if strings.Contains(strings.ToLower(toolErr), "rate") || strings.Contains(strings.ToLower(toolErr), "too_many") {
			kind = ErrKindRateLimited
		}
		return nil, &ProviderError{Provider: p.Name(), Kind: kind, Message: "DeepSeek web search error (" + SanitizeDiagnostic(toolErr, p.APIKey) + ")"}
	}
	return out, nil
}

// ─── Shared HTML & Text Helpers ──────────────────────────────────────────────

const defaultBrowserUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/133.0.0.0 Safari/537.36"

func setBrowserHeaders(req *http.Request, origin, referer string) {
	req.Header.Set("User-Agent", defaultBrowserUA)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("Sec-Fetch-Dest", "document")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Upgrade-Insecure-Requests", "1")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
}

func isSafeHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func hostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return raw
}

func collapseWS(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func attr(n *html.Node, name string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, name) {
			return a.Val
		}
	}
	return ""
}

func hasClass(n *html.Node, class string) bool {
	for _, c := range strings.Fields(attr(n, "class")) {
		if c == class {
			return true
		}
	}
	return false
}

func nodeText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(cur *html.Node) {
		if cur.Type == html.TextNode {
			b.WriteString(cur.Data)
			b.WriteByte(' ')
			return
		}
		if cur.Type == html.ElementNode && (cur.Data == "script" || cur.Data == "style") {
			return
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return collapseWS(b.String())
}

func stripHTML(raw string) string {
	if !strings.ContainsAny(raw, "<&") {
		return raw
	}
	doc, err := html.Parse(strings.NewReader(raw))
	if err != nil {
		return raw
	}
	return nodeText(doc)
}
