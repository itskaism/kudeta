// SPDX-License-Identifier: AGPL-3.0-or-later

package search

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	defaultCooldownDuration = 5 * time.Minute
	defaultCacheTTL         = 5 * time.Minute
	defaultCacheMaxEntries  = 256
	defaultPrimaryTimeout   = 15 * time.Second
	defaultDeepSeekTimeout  = 120 * time.Second
	defaultDDGTimeout       = 8 * time.Second
)

// ─── Per-Engine 429 Cooldown Tracker ─────────────────────────────────────────

// CooldownTracker tracks per-engine 429 rate-limit cooldown deadlines.
type CooldownTracker struct {
	mu       sync.Mutex
	duration time.Duration
	now      func() time.Time
	until    map[string]time.Time
}

// DefaultCooldowns shares 5-minute 429 cooldown state across search sessions so
// throttled providers are bypassed immediately instead of stalling every call.
var DefaultCooldowns = NewCooldownTracker(defaultCooldownDuration, nil)

// NewCooldownTracker creates a thread-safe cooldown tracker.
func NewCooldownTracker(duration time.Duration, now func() time.Time) *CooldownTracker {
	if duration <= 0 {
		duration = defaultCooldownDuration
	}
	if now == nil {
		now = time.Now
	}
	return &CooldownTracker{
		duration: duration,
		now:      now,
		until:    make(map[string]time.Time),
	}
}

// MarkRateLimited puts engine into cooldown for the configured duration.
func (c *CooldownTracker) MarkRateLimited(engine string) {
	if c == nil || engine == "" {
		return
	}
	c.mu.Lock()
	c.until[engine] = c.now().Add(c.duration)
	c.mu.Unlock()
}

// IsCoolingDown reports whether engine is currently on cooldown and its
// remaining duration.
func (c *CooldownTracker) IsCoolingDown(engine string) (bool, time.Duration) {
	if c == nil || engine == "" {
		return false, 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	deadline, ok := c.until[engine]
	if !ok {
		return false, 0
	}
	rem := deadline.Sub(c.now())
	if rem <= 0 {
		delete(c.until, engine)
		return false, 0
	}
	return true, rem
}

// Reset clears cooldown state for engine (or all engines when empty).
func (c *CooldownTracker) Reset(engine string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if engine == "" {
		clear(c.until)
		return
	}
	delete(c.until, engine)
}

// ─── Bounded Short-TTL Cache ─────────────────────────────────────────────────

type cacheEntry struct {
	resp      Response
	expiresAt time.Time
	seq       uint64
}

// Cache is a thread-safe bounded in-memory search cache with TTL expiry.
type Cache struct {
	mu         sync.Mutex
	maxEntries int
	ttl        time.Duration
	now        func() time.Time
	seq        uint64
	entries    map[string]cacheEntry
}

// NewCache creates a bounded TTL cache (defaults: 256 entries, 5 minutes).
func NewCache(maxEntries int, ttl time.Duration, now func() time.Time) *Cache {
	if maxEntries <= 0 {
		maxEntries = defaultCacheMaxEntries
	}
	if ttl <= 0 {
		ttl = defaultCacheTTL
	}
	if now == nil {
		now = time.Now
	}
	return &Cache{
		maxEntries: maxEntries,
		ttl:        ttl,
		now:        now,
		entries:    make(map[string]cacheEntry),
	}
}

// Get retrieves a non-expired cached response.
func (c *Cache) Get(key string) (Response, bool) {
	if c == nil || key == "" {
		return Response{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ent, ok := c.entries[key]
	if !ok {
		return Response{}, false
	}
	if !c.now().Before(ent.expiresAt) {
		delete(c.entries, key)
		return Response{}, false
	}
	c.seq++
	ent.seq = c.seq
	c.entries[key] = ent
	cp := ent.resp.Clone()
	cp.Cached = true
	return cp, true
}

// Set stores resp under key, evicting expired or least-recently-used entries
// when the bound is reached.
func (c *Cache) Set(key string, resp Response) {
	if c == nil || key == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if len(c.entries) >= c.maxEntries {
		// Sweep expired entries first.
		for k, e := range c.entries {
			if !now.Before(e.expiresAt) {
				delete(c.entries, k)
			}
		}
		// Evict least-recently-used entry if still at capacity.
		for len(c.entries) >= c.maxEntries {
			var oldestKey string
			var oldestSeq uint64
			first := true
			for k, e := range c.entries {
				if first || e.seq < oldestSeq {
					oldestKey = k
					oldestSeq = e.seq
					first = false
				}
			}
			if oldestKey == "" {
				break
			}
			delete(c.entries, oldestKey)
		}
	}
	c.seq++
	cp := resp.Clone()
	cp.Cached = false
	c.entries[key] = cacheEntry{
		resp:      cp,
		expiresAt: now.Add(c.ttl),
		seq:       c.seq,
	}
}

// Len returns the current number of entries in the cache.
func (c *Cache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// ─── Ordered Fallback Chain ──────────────────────────────────────────────────

// Request holds normalized parameters for one Chain.Search or Chain.Probe call.
type Request struct {
	Query   string
	Recency Recency
	Limit   int
	NoCache bool
}

// ChainConfig configures a multi-provider fallback Chain.
type ChainConfig struct {
	Backend         string // "ddgs" | "public" | "brave-free" | "tavily" | "deepseek" | "searxng"
	Primary         Provider
	DDG             Provider
	Public          *PublicMetaProvider
	Cooldowns       *CooldownTracker
	Cache           *Cache
	Now             func() time.Time
	Secrets         []string
	PrimaryTimeout  time.Duration
	DeepSeekTimeout time.Duration
	DDGTimeout      time.Duration
}

// Chain orchestrates primary search, 429 cooldowns, keyless public meta-search
// failover, query constraint post-filtering, and short-TTL caching.
type Chain struct {
	backend         string
	primary         Provider
	ddg             Provider
	public          *PublicMetaProvider
	cooldowns       *CooldownTracker
	cache           *Cache
	now             func() time.Time
	secrets         []string
	primaryTimeout  time.Duration
	deepSeekTimeout time.Duration
	ddgTimeout      time.Duration
}

// NewChain creates a Chain from cfg with safe defaults.
func NewChain(cfg ChainConfig) *Chain {
	backend := strings.ToLower(strings.TrimSpace(cfg.Backend))
	if backend == "" {
		backend = "ddgs"
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	primaryTimeout := cfg.PrimaryTimeout
	if primaryTimeout <= 0 {
		primaryTimeout = defaultPrimaryTimeout
	}
	deepSeekTimeout := cfg.DeepSeekTimeout
	if deepSeekTimeout <= 0 {
		deepSeekTimeout = defaultDeepSeekTimeout
	}
	ddgTimeout := cfg.DDGTimeout
	if ddgTimeout <= 0 {
		ddgTimeout = defaultDDGTimeout
	}
	return &Chain{
		backend:         backend,
		primary:         cfg.Primary,
		ddg:             cfg.DDG,
		public:          cfg.Public,
		cooldowns:       cfg.Cooldowns,
		cache:           cfg.Cache,
		now:             now,
		secrets:         cfg.Secrets,
		primaryTimeout:  primaryTimeout,
		deepSeekTimeout: deepSeekTimeout,
		ddgTimeout:      ddgTimeout,
	}
}

func (c *Chain) cacheKey(q StructuredQuery, limit int) string {
	return fmt.Sprintf("%s|%s|%s|%d", c.backend, q.NormalizedKey(), q.Recency, limit)
}

func (c *Chain) providerTimeout(name string) time.Duration {
	switch name {
	case "deepseek":
		return c.deepSeekTimeout
	case "ddgs":
		return c.ddgTimeout
	default:
		return c.primaryTimeout
	}
}

// Search executes the configured backend with automatic failover, post-filtering,
// cooldown tracking, and short-TTL caching.
func (c *Chain) Search(ctx context.Context, req Request) (Response, error) {
	limit := req.Limit
	if limit <= 0 {
		limit = 5
	}
	if limit > 20 {
		limit = 20
	}

	sq := ParseQuery(req.Query, req.Recency)
	key := c.cacheKey(sq, limit)
	if !req.NoCache && c.cache != nil {
		if hit, ok := c.cache.Get(key); ok {
			return hit, nil
		}
	}

	// Over-fetch when constraints exist so post-filtering still fills `limit`.
	fetchLimit := limit
	if sq.HasConstraints() {
		fetchLimit = min(20, max(limit*2, 10))
	}

	var resp Response
	var err error
	switch c.backend {
	case "brave-free", "tavily", "deepseek", "searxng":
		resp, err = c.searchKeyed(ctx, sq, limit, fetchLimit)
	case "public":
		resp, err = c.searchPublic(ctx, sq, limit, fetchLimit, nil, "", "")
	default: // "ddgs"
		resp, err = c.searchDDGWithFailover(ctx, sq, limit, fetchLimit)
	}
	if err != nil {
		return Response{}, c.sanitizeErr(err)
	}

	if !req.NoCache && c.cache != nil && len(resp.Results) > 0 {
		c.cache.Set(key, resp)
	}
	return resp, nil
}

// Probe tests the explicitly selected backend directly without cache and
// without silent fallback masking configuration/auth errors.
func (c *Chain) Probe(ctx context.Context, req Request) (Response, error) {
	limit := req.Limit
	if limit <= 0 {
		limit = 3
	}
	if limit > 20 {
		limit = 20
	}
	sq := ParseQuery(req.Query, req.Recency)
	now := c.now().UTC()

	switch c.backend {
	case "brave-free", "tavily", "deepseek", "searxng":
		if c.primary == nil {
			return Response{}, fmt.Errorf("%s backend is not configured", c.backend)
		}
		pctx, cancel := context.WithTimeout(ctx, c.providerTimeout(c.backend))
		defer cancel()
		raw, err := c.primary.Search(pctx, sq, limit)
		if err != nil {
			return Response{}, c.sanitizeErr(err)
		}
		filtered, notes := ApplyConstraints(raw, sq, now)
		if len(filtered) > limit {
			filtered = filtered[:limit]
		}
		return Response{
			Query:        sq.Raw,
			Backend:      c.backend,
			UsedProvider: c.backend,
			EnginesUsed:  []string{c.backend},
			Results:      filtered,
			Notes:        notes,
		}, nil

	case "ddgs":
		if c.ddg == nil {
			return Response{}, fmt.Errorf("ddgs backend is not configured")
		}
		pctx, cancel := context.WithTimeout(ctx, c.providerTimeout("ddgs"))
		defer cancel()
		raw, err := c.ddg.Search(pctx, sq, limit)
		if err != nil {
			if TriggersCooldownError(err) {
				return Response{}, fmt.Errorf("ddgs: %s; runtime searches automatically fail over to keyless public meta-search (or switch backend to public, brave-free, or tavily)", shortErrorReason(err, c.secrets...))
			}
			return Response{}, c.sanitizeErr(err)
		}
		filtered, notes := ApplyConstraints(raw, sq, now)
		if len(filtered) > limit {
			filtered = filtered[:limit]
		}
		return Response{
			Query:        sq.Raw,
			Backend:      "ddgs",
			UsedProvider: "ddgs",
			EnginesUsed:  []string{"ddgs"},
			Results:      filtered,
			Notes:        notes,
		}, nil

	case "public":
		return c.searchPublic(ctx, sq, limit, limit, nil, "", "")

	default:
		return Response{}, fmt.Errorf("unknown search backend %q", c.backend)
	}
}

func (c *Chain) searchKeyed(ctx context.Context, sq StructuredQuery, limit, fetchLimit int) (Response, error) {
	if c.primary == nil {
		return Response{}, fmt.Errorf("%s backend is not configured", c.backend)
	}
	now := c.now().UTC()
	var fallbackReason string

	if c.cooldowns != nil {
		if cooling, rem := c.cooldowns.IsCoolingDown(c.backend); cooling {
			fallbackReason = fmt.Sprintf("HTTP 429 rate-limit cooldown (%ds remaining)", max(1, int(rem.Seconds())))
		}
	}

	if fallbackReason == "" {
		pctx, cancel := context.WithTimeout(ctx, c.providerTimeout(c.backend))
		raw, err := c.primary.Search(pctx, sq, fetchLimit)
		cancel()
		if err == nil {
			filtered, notes := ApplyConstraints(raw, sq, now)
			if len(filtered) > limit {
				filtered = filtered[:limit]
			}
			return Response{
				Query:        sq.Raw,
				Backend:      c.backend,
				UsedProvider: c.backend,
				EnginesUsed:  []string{c.backend},
				Results:      filtered,
				Notes:        notes,
			}, nil
		}

		if c.cooldowns != nil && TriggersCooldownError(err) {
			c.cooldowns.MarkRateLimited(c.backend)
		}
		if !CanFallbackError(err) || c.public == nil {
			return Response{}, err
		}
		fallbackReason = shortErrorReason(err, c.secrets...)
	}

	if c.public == nil {
		return Response{}, &ProviderError{
			Provider: c.backend,
			Kind:     ErrKindRateLimited,
			Message:  fallbackReason,
		}
	}

	note := fmt.Sprintf("answered by public meta-search after %s failed (%s)", c.backend, fallbackReason)
	resp, pubErr := c.searchPublic(ctx, sq, limit, fetchLimit, nil, c.backend, note)
	if pubErr != nil {
		return Response{}, fmt.Errorf("%s failed (%s); public meta-search fallback also failed (%s)", c.backend, fallbackReason, shortErrorReason(pubErr, c.secrets...))
	}
	return resp, nil
}

func (c *Chain) searchDDGWithFailover(ctx context.Context, sq StructuredQuery, limit, fetchLimit int) (Response, error) {
	now := c.now().UTC()
	var failoverReason string

	if c.ddg != nil {
		if c.cooldowns != nil {
			if cooling, rem := c.cooldowns.IsCoolingDown("ddgs"); cooling {
				failoverReason = fmt.Sprintf("HTTP 429 rate-limit cooldown (%ds remaining)", max(1, int(rem.Seconds())))
			}
		}
		if failoverReason == "" {
			pctx, cancel := context.WithTimeout(ctx, c.providerTimeout("ddgs"))
			raw, err := c.ddg.Search(pctx, sq, fetchLimit)
			cancel()
			if err == nil {
				filtered, notes := ApplyConstraints(raw, sq, now)
				if len(filtered) > 0 {
					if len(filtered) > limit {
						filtered = filtered[:limit]
					}
					return Response{
						Query:        sq.Raw,
						Backend:      "ddgs",
						UsedProvider: "ddgs",
						EnginesUsed:  []string{"ddgs"},
						Results:      filtered,
						Notes:        notes,
					}, nil
				}
				failoverReason = "returned 0 results"
			} else {
				if c.cooldowns != nil && TriggersCooldownError(err) {
					c.cooldowns.MarkRateLimited("ddgs")
				}
				if !CanFallbackError(err) || c.public == nil {
					return Response{}, err
				}
				failoverReason = shortErrorReason(err, c.secrets...)
			}
		}
	} else {
		failoverReason = "ddgs unavailable"
	}

	if c.public == nil {
		return Response{}, fmt.Errorf("ddgs failed (%s)", failoverReason)
	}

	note := fmt.Sprintf("answered by public meta-search after ddgs %s", formatFailoverReason(failoverReason))
	resp, pubErr := c.searchPublic(ctx, sq, limit, fetchLimit, map[string]bool{"ddgs": true}, "ddgs", note)
	if pubErr != nil {
		return Response{}, fmt.Errorf("ddgs %s; public meta-search failover also failed (%s)", formatFailoverReason(failoverReason), shortErrorReason(pubErr, c.secrets...))
	}
	return resp, nil
}

func formatFailoverReason(reason string) string {
	if strings.HasPrefix(reason, "returned ") {
		return reason
	}
	return "failed (" + reason + ")"
}

func (c *Chain) searchPublic(ctx context.Context, sq StructuredQuery, limit, fetchLimit int, exclude map[string]bool, fallbackFrom, fallbackNote string) (Response, error) {
	if c.public == nil {
		return Response{}, fmt.Errorf("public meta-search is not configured")
	}
	raw, enginesUsed, pubNotes, err := c.public.SearchDetailed(ctx, sq, fetchLimit, exclude)
	if err != nil {
		return Response{}, err
	}
	filtered, filterNotes := ApplyConstraints(raw, sq, c.now().UTC())
	if len(filtered) > limit {
		filtered = filtered[:limit]
	}

	var notes []string
	if fallbackNote != "" {
		notes = append(notes, fallbackNote)
	}
	notes = append(notes, pubNotes...)
	notes = append(notes, filterNotes...)

	return Response{
		Query:        sq.Raw,
		Backend:      c.backend,
		UsedProvider: "public",
		FallbackFrom: fallbackFrom,
		EnginesUsed:  enginesUsed,
		Results:      filtered,
		Notes:        notes,
	}, nil
}

func (c *Chain) sanitizeErr(err error) error {
	if err == nil {
		return nil
	}
	var pe *ProviderError
	if errors.As(err, &pe) {
		cp := *pe
		cp.Message = SanitizeDiagnostic(cp.Message, c.secrets...)
		return &cp
	}
	return fmt.Errorf("%s", SanitizeDiagnostic(err.Error(), c.secrets...))
}

func shortErrorReason(err error, secrets ...string) string {
	if err == nil {
		return ""
	}
	var pe *ProviderError
	if errors.As(err, &pe) {
		return SanitizeDiagnostic(pe.Message, secrets...)
	}
	return SanitizeDiagnostic(err.Error(), secrets...)
}
