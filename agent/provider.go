// SPDX-License-Identifier: AGPL-3.0-or-later

// Package agent drives LLM planner, worker, main-agent and chat sessions over
// the graph and tool layers, including provider configuration and event
// capture.
//
// The model endpoint is configured from the environment (cloud formats need a
// key; local Ollama does not) or from UI-supplied profile strings. When no
// usable configuration exists FromEnv reports false and the exploration engine
// stays idle.
package agent

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"iter"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/compaction"
	"github.com/Autumn-27/norma/llm"
	acperm "github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/transcript"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/llmrec"
)

// Config describes one LLM backend.
type Config struct {
	// ProfileID identifies the persisted LLM profile when loaded from storage
	// (0 for environment or ad-hoc configs).
	ProfileID int64
	Format    llm.Format
	BaseURL   string
	APIKey    string
	Model     string
	// Proxy carries http/https/socks5 requests, optionally with userinfo. Empty
	// means direct and deliberately does not read the *_PROXY environment.
	Proxy string
	// RatePerSecond/RatePerMinute/MaxConcurrency bound the shared provider
	// instance; 0 leaves each limit unlimited.
	RatePerSecond  float64
	RatePerMinute  float64
	MaxConcurrency int
	// ContextWindowK is the model's window in K tokens. Local only: it sizes
	// compaction and is never sent.
	ContextWindowK int
	// ThinkingType controls thinking.type on the wire: "" omits the field,
	// "disabled" or "enabled" sends it. Independent of ReasoningEffort.
	ThinkingType string
	// ReasoningEffort controls the effort field: "" omits it; low/medium/high/
	// xhigh/max send the level (top-level for OpenAI, output_config for
	// Anthropic).
	ReasoningEffort string
	// Stream selects SSE (true, default) or one-shot Complete (false). Maps to
	// NonStreaming = !Stream.
	Stream bool
	// MaxTokens caps one reply; 0 omits the field. It travels per round, unlike
	// the local ContextWindowK.
	MaxTokens int
	// MaxTokensField names the wire key for MaxTokens on openai profiles: ""
	// means max_tokens, "max_completion_tokens" the newer key. Fixed per
	// endpoint because gateways accept only one.
	MaxTokensField string
	// SessionHeaderKey, when set, makes each request carry this header with the
	// current transcript session id (stable per session, distinct across them).
	// Used by gateways keying sticky routing or prompt caches on such a header.
	SessionHeaderKey string
	// Retry carries the resolved per-layer retry policy.
	Retry RetryConfig
	// AuthInjector, when set (OAuth/device-code profiles), refreshes expiring
	// tokens and attaches provider-specific auth headers on each wire request.
	AuthInjector func(*http.Request) error
	// TransportWrapper, when set (OAuth credential pools), wraps the outgoing
	// HTTP transport to inject credentials and trigger automatic 429/402
	// multi-account failover.
	TransportWrapper func(http.RoundTripper) http.RoundTripper
	// SharedTransport, when non-nil, reuses an existing base http.Transport
	// connection pool across derived provider instances for the same profile.
	SharedTransport *http.Transport
	// SharedRateLimiter, when non-nil, enforces one shared request-rate budget
	// across derived provider instances instead of allocating per-instance buckets.
	SharedRateLimiter *RateLimiter
}

// RateLimiter enforces per-second, per-minute, and in-flight concurrency
// budgets across multiple Provider instances sharing one profile.
type RateLimiter struct {
	sec *rateBucket
	min *rateBucket
	sem chan struct{}
}

type rateBucket struct {
	mu     sync.Mutex
	rate   float64
	burst  float64
	tokens float64
	last   time.Time
}

// NewRateLimiter returns a shared limiter for perSecond/perMinute, or nil when
// both windows are disabled.
func NewRateLimiter(perSecond, perMinute float64) *RateLimiter {
	return NewRateLimiterWithConcurrency(perSecond, perMinute, 0)
}

// NewRateLimiterWithConcurrency returns a shared limiter enforcing RPS, RPM,
// and optional maximum simultaneous in-flight requests (0 = unlimited).
func NewRateLimiterWithConcurrency(perSecond, perMinute float64, maxConcurrency int) *RateLimiter {
	if perSecond <= 0 && perMinute <= 0 && maxConcurrency <= 0 {
		return nil
	}
	l := &RateLimiter{}
	if perSecond > 0 {
		l.sec = newRateBucket(perSecond, max(perSecond, 1.0))
	}
	if perMinute > 0 {
		l.min = newRateBucket(perMinute/60.0, max(perMinute, 1.0))
	}
	if maxConcurrency > 0 {
		l.sem = make(chan struct{}, maxConcurrency)
	}
	return l
}

func newRateBucket(rate, burst float64) *rateBucket {
	return &rateBucket{rate: rate, burst: burst, tokens: burst, last: time.Now()}
}

func (b *rateBucket) reserve() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	b.tokens += now.Sub(b.last).Seconds() * b.rate
	if b.tokens > b.burst {
		b.tokens = b.burst
	}
	b.last = now
	b.tokens--
	if b.tokens >= 0 {
		return 0
	}
	return time.Duration(-b.tokens / b.rate * float64(time.Second))
}

// Acquire claims an in-flight concurrency slot (if configured) and waits for
// RPS/RPM token buckets. Callers must invoke the returned release function when
// the request completes.
func (l *RateLimiter) Acquire(ctx context.Context) (func(), error) {
	if l == nil {
		return func() {}, nil
	}
	var release func()
	if l.sem != nil {
		select {
		case l.sem <- struct{}{}:
			var once sync.Once
			release = func() { once.Do(func() { <-l.sem }) }
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	} else {
		release = func() {}
	}
	if err := l.Wait(ctx); err != nil {
		release()
		return nil, err
	}
	return release, nil
}
func (l *RateLimiter) Wait(ctx context.Context) error {
	if l == nil {
		return nil
	}
	var d time.Duration
	if l.sec != nil {
		d = l.sec.reserve()
	}
	if l.min != nil {
		if dm := l.min.reserve(); dm > d {
			d = dm
		}
	}
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type managedProvider struct {
	llm.Provider
	cfg       Config
	transport *http.Transport
	limiter   *RateLimiter

	effortMu sync.Mutex
	byEffort map[string]llm.Provider
}

func (m *managedProvider) SharedTransport() *http.Transport { return m.transport }
func (m *managedProvider) SharedRateLimiter() *RateLimiter  { return m.limiter }
func (m *managedProvider) ConfiguredEffort() string         { return m.cfg.ReasoningEffort }

// ProviderForEffort returns a cached derived provider with the requested
// reasoning effort while sharing m's transport and rate limiter.
func (m *managedProvider) ProviderForEffort(effort string) llm.Provider {
	norm, err := db.NormalizeRuntimeEffort(effort)
	if err != nil || norm == "" || norm == m.cfg.ReasoningEffort || m.cfg.Model == "" {
		return m
	}
	m.effortMu.Lock()
	if existing, ok := m.byEffort[norm]; ok {
		m.effortMu.Unlock()
		return existing
	}
	m.effortMu.Unlock()

	derived := m.cfg
	derived.ReasoningEffort = norm
	derived.SharedTransport = m.transport
	derived.SharedRateLimiter = m.limiter
	prov, err := derived.NewProvider()
	if err != nil {
		return m
	}

	m.effortMu.Lock()
	if m.byEffort == nil {
		m.byEffort = map[string]llm.Provider{}
	}
	if existing, ok := m.byEffort[norm]; ok {
		m.effortMu.Unlock()
		return existing
	}
	m.byEffort[norm] = prov
	m.effortMu.Unlock()
	return prov
}

// resolveEffortProvider selects the cached derived provider when ctx carries an
// explicit reasoning effort override or, if the profile has no explicit
// ReasoningEffort configured, a role-default effort fallback.
func (m *managedProvider) resolveEffortProvider(ctx context.Context) llm.Provider {
	if ctx == nil {
		return m
	}
	if eff := strings.TrimSpace(ReasoningEffortFrom(ctx)); eff != "" {
		if derived := m.ProviderForEffort(eff); derived != nil && derived != m {
			return derived
		}
		return m
	}
	if strings.TrimSpace(m.cfg.ReasoningEffort) == "" {
		if eff := strings.TrimSpace(RoleDefaultEffortFrom(ctx)); eff != "" {
			if derived := m.ProviderForEffort(eff); derived != nil && derived != m {
				return derived
			}
		}
	}
	return m
}

func (m *managedProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	if target := m.resolveEffortProvider(ctx); target != m {
		return target.Stream(ctx, req)
	}
	if m.limiter == nil {
		return m.Provider.Stream(ctx, req)
	}
	return func(yield func(llm.StreamEvent, error) bool) {
		release, err := m.limiter.Acquire(ctx)
		if err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		defer release()
		for ev, err := range m.Provider.Stream(ctx, req) {
			if !yield(ev, err) {
				return
			}
		}
	}
}

func (m *managedProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if target := m.resolveEffortProvider(ctx); target != m {
		return target.Complete(ctx, req)
	}
	if m.limiter != nil {
		release, err := m.limiter.Acquire(ctx)
		if err != nil {
			return llm.Message{}, "", llm.Usage{}, err
		}
		defer release()
	}
	return m.Provider.Complete(ctx, req)
}

// RetryConfig holds retry parameters for every layer. Attempts: 0 keeps the
// built-in default, negative disables the layer, positive overrides the count.
// Interval: 0 keeps the original exponential ladder, positive fixes it.
type RetryConfig struct {
	// ConnectAttempts/ConnectInterval cover connection failures before a stream
	// opens (llm.Config.MaxRetries / RetryInterval). Default 3, exponential from
	// 0.5s capped at 8s.
	ConnectAttempts int
	ConnectInterval time.Duration
	// EmptyAttempts/EmptyInterval cover completed-but-empty openai responses
	// (EmptyResponseRetries / EmptyResponseInterval). Default 2, same ladder.
	EmptyAttempts int
	EmptyInterval time.Duration
	// StreamAttempts/StreamInterval cover this project's own safe-window replay
	// of a broken or throttled stream while nothing has reached the caller yet.
	// Consumed by server/task_llm.go. Default 2, exponential from 0.5s capped at
	// 4s.
	StreamAttempts int
	StreamInterval time.Duration
}

// Compaction-window resolution bounds in K tokens. The floor keeps the
// threshold math positive; the cap keeps it reachable.
const (
	defaultWindowK = 200
	minWindowK     = 32
	maxWindowK     = 1000
)

// FormatOllama marks a keyless local Ollama profile. It speaks OpenAI's wire
// format, but the sentinel keeps every keyless special case explicit.
const FormatOllama llm.Format = "ollama"

// DefaultOllamaBaseURL is the required non-empty default: an empty base URL
// would let the SDK choose OpenAI's public endpoint.
const DefaultOllamaBaseURL = "http://127.0.0.1:11434/v1"

// ollamaPlaceholderKey keeps the SDK from inheriting OPENAI_API_KEY, so a cloud
// key is never shipped to a local server merely by omission.
const ollamaPlaceholderKey = "ollama"

// NeedsAPIKey reports whether this format cannot run without a static API key.
func (c Config) NeedsAPIKey() bool {
	return c.Format != FormatOllama && c.AuthInjector == nil && c.TransportWrapper == nil
}

// SameEndpoint compares all value configuration fields of two Configs (excluding
// non-comparable auth/transport closures, comparing only their presence).
func (c Config) SameEndpoint(o Config) bool {
	return c.ProfileID == o.ProfileID &&
		c.Format == o.Format &&
		c.BaseURL == o.BaseURL &&
		c.APIKey == o.APIKey &&
		c.Model == o.Model &&
		c.Proxy == o.Proxy &&
		c.RatePerSecond == o.RatePerSecond &&
		c.RatePerMinute == o.RatePerMinute &&
		c.MaxConcurrency == o.MaxConcurrency &&
		c.ContextWindowK == o.ContextWindowK &&
		c.ThinkingType == o.ThinkingType &&
		c.ReasoningEffort == o.ReasoningEffort &&
		c.Stream == o.Stream &&
		c.MaxTokens == o.MaxTokens &&
		c.MaxTokensField == o.MaxTokensField &&
		c.SessionHeaderKey == o.SessionHeaderKey &&
		c.Retry == o.Retry &&
		(c.AuthInjector != nil) == (o.AuthInjector != nil) &&
		(c.TransportWrapper != nil) == (o.TransportWrapper != nil)
}


// CompactionWindow resolves the context window in tokens: unset assumes 200K,
// the result is clamped to [32K, 1M] so compaction neither storms nor stalls.
func (c Config) CompactionWindow() int {
	k := c.ContextWindowK
	switch {
	case k <= 0:
		k = defaultWindowK
	case k < minWindowK:
		k = minWindowK
	case k > maxWindowK:
		k = maxWindowK
	}
	return k * 1000
}

// compactionConfig wraps a window and optional max output token cap for
// agentcore's summarizer; non-positive windows take the default.
func compactionConfig(windowTokens int, maxOutputTokens ...int) *compaction.Config {
	if windowTokens <= 0 {
		windowTokens = defaultWindowK * 1000
	}
	cfg := &compaction.Config{ContextWindow: windowTokens}
	if len(maxOutputTokens) > 0 && maxOutputTokens[0] > 0 {
		cfg.MaxOutputTokens = maxOutputTokens[0]
	}
	return cfg
}

// FromEnv resolves a provider config from KUDETA_LLM_PROVIDER, KUDETA_LLM_MODEL,
// KUDETA_LLM_BASE_URL, KUDETA_LLM_PROXY and KUDETA_LLM_STREAM plus the usual API
// key variables. Without an explicit provider it infers one from whichever key
// exists. Ollama is usable without a key; cloud formats are not.
func FromEnv() (Config, bool) {
	provider := os.Getenv("KUDETA_LLM_PROVIDER")
	anthropicKey := os.Getenv("ANTHROPIC_API_KEY")
	openaiKey := os.Getenv("OPENAI_API_KEY")
	if provider == "" {
		switch {
		case anthropicKey != "":
			provider = "anthropic"
		case openaiKey != "":
			provider = "openai"
		default:
			return Config{}, false
		}
	}

	c := Config{
		BaseURL: os.Getenv("KUDETA_LLM_BASE_URL"),
		Model:   os.Getenv("KUDETA_LLM_MODEL"),
		Proxy:   strings.TrimSpace(os.Getenv("KUDETA_LLM_PROXY")),
		Stream:  !isFalsy(os.Getenv("KUDETA_LLM_STREAM")),
	}
	switch provider {
	case "openai":
		c.Format, c.APIKey = llm.FormatOpenAI, openaiKey
		c.defaultModel("gpt-4o")
	case "openai-responses":
		c.Format, c.APIKey = llm.FormatOpenAIResponses, openaiKey
		c.defaultModel("gpt-5")
	case "ollama":
		c.Format = FormatOllama
		// No key inheritance: Ollama ignores it and a cloud key would otherwise
		// travel to a local or LAN endpoint.
		c.defaultModel("llama3.2")
		if c.BaseURL == "" {
			c.BaseURL = DefaultOllamaBaseURL
		}
	default:
		c.Format, c.APIKey = llm.FormatAnthropic, anthropicKey
		c.defaultModel("claude-sonnet-4-5")
	}
	if c.APIKey == "" && c.NeedsAPIKey() {
		return Config{}, false
	}
	return c, true
}

// defaultModel fills an unset model id.
func (c *Config) defaultModel(model string) {
	if c.Model == "" {
		c.Model = model
	}
}

// ConfigFrom builds a Config from UI strings. Provider defaults to anthropic;
// inputs are trimmed and a full endpoint URL is reduced to the API base the
// provider appends its own path to.
func ConfigFrom(provider, model, baseURL, apiKey, proxy string) Config {
	c := Config{
		Model:   strings.TrimSpace(model),
		BaseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		APIKey:  strings.TrimSpace(apiKey),
		Proxy:   strings.TrimSpace(proxy),
		Stream:  true,
	}
	switch strings.TrimSpace(provider) {
	case "openai":
		c.Format = llm.FormatOpenAI
		c.BaseURL = strings.TrimRight(strings.TrimSuffix(c.BaseURL, "/chat/completions"), "/")
		c.defaultModel("gpt-4o")
	case "openai-responses":
		c.Format = llm.FormatOpenAIResponses
		c.BaseURL = strings.TrimRight(strings.TrimSuffix(c.BaseURL, "/responses"), "/")
		c.defaultModel("gpt-5")
	case "ollama":
		c.Format = FormatOllama
		// Tolerate a full endpoint or the natural URL without /v1; an empty base
		// would fall through to public OpenAI.
		c.BaseURL = strings.TrimRight(strings.TrimSuffix(c.BaseURL, "/chat/completions"), "/")
		switch {
		case c.BaseURL == "":
			c.BaseURL = DefaultOllamaBaseURL
		case !strings.HasSuffix(c.BaseURL, "/v1"):
			c.BaseURL += "/v1"
		}
		c.defaultModel("llama3.2")
	default:
		c.Format = llm.FormatAnthropic
		c.BaseURL = strings.TrimRight(strings.TrimSuffix(c.BaseURL, "/v1/messages"), "/")
		c.defaultModel("claude-sonnet-4-5")
	}
	return c
}

// isFalsy matches the explicit off words; unknown text keeps the default.
func isFalsy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "0", "false", "off", "no":
		return true
	}
	return false
}

// Provider returns the short profile name of the format.
func (c Config) Provider() string {
	switch c.Format {
	case llm.FormatOpenAI:
		return "openai"
	case llm.FormatOpenAIResponses:
		return "openai-responses"
	case FormatOllama:
		return "ollama"
	}
	return "anthropic"
}

// NewProvider constructs the SDK provider. When SharedTransport or
// SharedRateLimiter are supplied, derived effort providers reuse the profile's
// connection pool and rate budget rather than allocating duplicates.
func (c Config) NewProvider() (llm.Provider, error) {
	tr := c.SharedTransport
	if tr == nil {
		var err error
		tr, err = NewHTTPTransport(c.Proxy)
		if err != nil {
			return nil, err
		}
	}
	client := quotaAwareHTTPClientWithTransport(tr, c.SessionHeaderKey, c.AuthInjector, c.TransportWrapper)
	wireFormat, baseURL, apiKey := c.Format, c.BaseURL, c.APIKey
	if wireFormat == llm.FormatAnthropic {
		client.Transport = anthropicCacheTransport{base: client.Transport}
	}
	if wireFormat == FormatOllama {
		// Speak OpenAI on the wire while pinning both keyless defaults, so none
		// of the SDK's environment fallbacks can apply.
		wireFormat = llm.FormatOpenAI
		if strings.TrimSpace(baseURL) == "" {
			baseURL = DefaultOllamaBaseURL
		}
		if strings.TrimSpace(apiKey) == "" {
			apiKey = ollamaPlaceholderKey
		}
	} else if (c.AuthInjector != nil || c.TransportWrapper != nil) && strings.TrimSpace(apiKey) == "" {
		// Placeholder satisfies SDK non-empty key checks; AuthInjector or
		// TransportWrapper replaces outgoing auth headers with live OAuth tokens.
		apiKey = "oauth-managed"
	}
	lc := llm.Config{
		Format:                wireFormat,
		BaseURL:               baseURL,
		APIKey:                apiKey,
		Model:                 c.Model,
		HTTPClient:            client,
		ThinkingType:          c.ThinkingType,
		ReasoningEffort:       c.ReasoningEffort,
		MaxTokensField:        c.MaxTokensField,
		MaxRetries:            c.Retry.ConnectAttempts,
		RetryInterval:         c.Retry.ConnectInterval,
		EmptyResponseRetries:  c.Retry.EmptyAttempts,
		EmptyResponseInterval: c.Retry.EmptyInterval,
	}
	limiter := c.SharedRateLimiter
	if limiter == nil && (c.RatePerSecond > 0 || c.RatePerMinute > 0 || c.MaxConcurrency > 0) {
		limiter = NewRateLimiterWithConcurrency(c.RatePerSecond, c.RatePerMinute, c.MaxConcurrency)
	}
	prov, err := llm.NewProvider(lc)
	if err != nil {
		return nil, err
	}
	return &managedProvider{Provider: prov, cfg: c, transport: tr, limiter: limiter}, nil
}

// nonFailoverStatus names an auth or server failure, which never rotates even
// when the body echoes quota-looking text.
var nonFailoverStatus = regexp.MustCompile(`(?:status(?:\s+code)?|http(?:\s+status)?)\s*[=:]?\s*(?:401|403|5\d\d)\b`)

// rateLimitHints names ordinary throttling, which recovers on the same
// provider and must not rotate.
var rateLimitHints = regexp.MustCompile(`(?i)(?:\b(?:rpm|tpm|rpd|qps)\b|quota[_\s-]*metric|rate[_\s-]*limit|too many requests|(?:requests?|tokens?)\s+(?:per|/)\s*(?:second|minute)|(?:per|/)\s*(?:second|minute)\s+(?:requests?|tokens?)|generate[_\s-]*requests[_\s-]*per[_\s-]*(?:minute|second)|tokens?[_\s-]*per[_\s-]*(?:minute|second))`)

// quotaMarkers are the explicit account-level exhaustion phrases.
var quotaMarkers = []string{
	"insufficient_quota", "quota_exceeded", "quota exceeded", "quota exhausted",
	"exceeded your current quota", "billing_hard_limit_reached",
	"billing hard limit", "billing_not_active", "credit balance", "insufficient credit",
	"insufficient balance", "balance is too low", "payment required", "status 402",
	"insufficient funds", "out of credit", "credit used up", "in arrears",
}

// IsQuotaExhaustedMessage recognizes only explicit balance, billing, credit or
// quota exhaustion. Auth, network, server errors and plain rate limits stay on
// the current provider.
func IsQuotaExhaustedMessage(message string) bool {
	message = strings.ToLower(message)
	if nonFailoverStatus.MatchString(message) || rateLimitHints.MatchString(message) {
		return false
	}
	for _, marker := range quotaMarkers {
		if strings.Contains(message, marker) {
			return true
		}
	}
	// gRPC overloads RESOURCE_EXHAUSTED for both meanings; it counts only when
	// no transient wording accompanies it.
	return strings.Contains(message, "resource_exhausted") &&
		!strings.Contains(message, "rate limit") &&
		!strings.Contains(message, "too many requests")
}

// quotaAwareTransport keeps the SDK's retry behavior except for an explicit
// quota 429, which it relabels 402 so routing fails over at once. The body is
// preserved for classification and audit.
type quotaAwareTransport struct {
	base http.RoundTripper
	// sessionHeaderKey names the per-session header; empty disables it.
	sessionHeaderKey string
	// authInjector attaches/refreshes OAuth headers before dispatch.
	authInjector func(*http.Request) error
}

func (t quotaAwareTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := false
	if t.authInjector != nil {
		req = req.Clone(req.Context())
		cloned = true
		if err := t.authInjector(req); err != nil {
			return nil, err
		}
	}
	if t.sessionHeaderKey != "" {
		if sid := transcript.SessionIDFrom(req.Context()); sid != "" {
			if !cloned {
				req = req.Clone(req.Context())
			}
			req.Header.Set(t.sessionHeaderKey, sid)
		}
	}
	// The transport is the last layer that still sees wire bodies; norma builds
	// and decodes them internally. Only copy the JSON body when capture is on.
	capt := llmrec.CaptureFrom(req.Context())
	if capt != nil {
		capt.SetRequest(requestBodySnapshot(req))
	}

	resp, err := t.base.RoundTrip(req)
	if err != nil || resp == nil {
		return resp, err
	}
	// Tee instead of reading: a 200 is an SSE stream that must keep flowing. The
	// quota branch below reads through the tee, so its body is captured too.
	if capt != nil {
		resp.Body = capt.TeeResponse(resp.StatusCode, resp.Body)
	}
	if resp.StatusCode != http.StatusTooManyRequests {
		return resp, nil
	}
	body, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	if readErr != nil {
		return resp, nil
	}
	if IsQuotaExhaustedMessage(string(body)) {
		resp.StatusCode = http.StatusPaymentRequired
		resp.Status = "402 Payment Required"
	}
	return resp, nil
}

// requestBodySnapshot copies the outgoing body through GetBody, which net/http
// populates for norma's bytes.Reader, leaving the real request untouched.
func requestBodySnapshot(req *http.Request) string {
	if req.GetBody == nil {
		return ""
	}
	rc, err := req.GetBody()
	if err != nil {
		return ""
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		return ""
	}
	return string(b)
}

// NewHTTPTransport clones http.DefaultTransport and applies proxy settings.
// An empty proxy disables environment proxy lookup; malformed schemes fail closed.
func NewHTTPTransport(proxy string) (*http.Transport, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	proxy = strings.TrimSpace(proxy)
	if proxy == "" {
		transport.Proxy = nil
		return transport, nil
	}
	proxyURL, err := url.Parse(proxy)
	if err != nil {
		return nil, fmt.Errorf("llm: invalid proxy %q: %w", proxy, err)
	}
	switch proxyURL.Scheme {
	case "http", "https", "socks5":
	case "":
		return nil, fmt.Errorf("llm: proxy %q missing scheme (use http://, https:// or socks5://)", proxy)
	default:
		return nil, fmt.Errorf("llm: unsupported proxy scheme %q (use http, https or socks5)", proxyURL.Scheme)
	}
	transport.Proxy = http.ProxyURL(proxyURL)
	return transport, nil
}

// quotaAwareHTTPClient builds the transport. An empty proxy disables all
// environment proxy lookup; a malformed or unsupported proxy is an error.
// When a transportWrapper is supplied (e.g. llmauth.CredentialPool.WrapTransport),
// it wraps quotaAwareTransport so llmrec tees and quota-429->402 relabeling
// happen before the wrapper handles 429/402 account failover; quotaAwareTransport
// skips authInjector in that mode so auth is injected once by the wrapper.
func quotaAwareHTTPClient(proxy, sessionHeaderKey string, authInjector func(*http.Request) error, transportWrappers ...func(http.RoundTripper) http.RoundTripper) (*http.Client, error) {
	transport, err := NewHTTPTransport(proxy)
	if err != nil {
		return nil, err
	}
	return quotaAwareHTTPClientWithTransport(transport, sessionHeaderKey, authInjector, transportWrappers...), nil
}

func quotaAwareHTTPClientWithTransport(transport http.RoundTripper, sessionHeaderKey string, authInjector func(*http.Request) error, transportWrappers ...func(http.RoundTripper) http.RoundTripper) *http.Client {
	var wrapper func(http.RoundTripper) http.RoundTripper
	for _, w := range transportWrappers {
		if w != nil {
			wrapper = w
			break
		}
	}
	qt := quotaAwareTransport{
		base:             transport,
		sessionHeaderKey: strings.TrimSpace(sessionHeaderKey),
		authInjector:     authInjector,
	}
	var rt http.RoundTripper = qt
	if wrapper != nil {
		qt.authInjector = nil
		rt = wrapper(qt)
	}
	return &http.Client{Transport: rt}
}

// logTestConnection leaves a diagnosable trace of a connection test: each raw
// status and body, clipped.
func logTestConnection(c Config, capt *llmrec.Capture) {
	attempts := capt.Attempts()
	if len(attempts) == 0 {
		log.Printf("[llm-test] %s / %s @ %s: no HTTP request was ever sent (config resolution or connection setup failed)",
			c.Provider(), c.Model, c.BaseURL)
		return
	}
	for i, attempt := range attempts {
		log.Printf("[llm-test] %s / %s @ %s: attempt %d/%d HTTP %d\nresponse body: %s",
			c.Provider(), c.Model, c.BaseURL, i+1, len(attempts), attempt.Status, clipBody(attempt.Body))
	}
}

// clipBody bounds a logged body at 4K, enough for an error JSON or an SSE head.
func clipBody(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "(empty)"
	}
	const limit = 4096
	if len(s) > limit {
		return s[:limit] + fmt.Sprintf("…(truncated, %d bytes total)", len(s))
	}
	return s
}

// TestConnection performs one minimal real completion to prove that provider,
// model, endpoint and key work. It returns latency and the reply, and treats an
// empty reply as a failure even when the HTTP call succeeded.
func TestConnection(ctx context.Context, c Config) (time.Duration, string, error) {
	prov, err := c.NewProvider()
	if err != nil {
		return 0, "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ctx, capt := llmrec.NewCapture(ctx)
	defer logTestConnection(c, capt)
	// Connection tests bypass the session loop, so nobody supplies a session
	// id. Attach a throwaway one for endpoints that mandate the session header,
	// matching real conversation behavior.
	ctx = transcript.WithSessionID(ctx, "conntest-"+transcript.NewSessionID())
	start := time.Now()
	// 8192 tokens: reasoning models can spend thousands before printing "OK".
	// No token escalation, so a truncated test does not loop.
	reply, err := agentcore.Run(ctx, sealedSessionOptions(agentcore.Options{
		Provider:       prov,
		SystemPrompt:   []string{"You are a connection test. Just output the two characters OK: no thinking, no explanation, nothing else."},
		PermissionMode: acperm.ModeBypass,
		MaxTurns:       1,
		MaxTokens:      8192,
		NonStreaming:   !c.Stream,
	}), "ping")
	lat := time.Since(start)
	if err != nil {
		return lat, "", err
	}
	reply = strings.TrimSpace(reply)
	if reply == "" {
		return lat, "", fmt.Errorf("the model returned no content (the request went through, but no text was returned)")
	}
	return lat, reply, nil
}
