// SPDX-License-Identifier: AGPL-3.0-or-later
package llmauth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/transcript"
)

const (
	defaultRateLimitCooldown = 60 * time.Second
	maxStickySessions        = 1024
	defaultSessionKey        = "default"
)

// PoolAccount is one ordered OAuth credential entry belonging to a profile.
type PoolAccount struct {
	ID            string
	Credentials   Credentials
	CooldownUntil time.Time
	LastError     string
	IsPrimary     bool
}

// PoolAccountStatus is the non-secret view of one account in a credential pool.
type PoolAccountStatus struct {
	ID            string     `json:"id"`
	ProviderID    string     `json:"provider_id"`
	AuthMode      AuthMode   `json:"auth_mode"`
	AccountID     string     `json:"account_id,omitempty"`
	Email         string     `json:"email,omitempty"`
	IsPrimary     bool       `json:"is_primary"`
	Active        bool       `json:"active"`
	OnCooldown    bool       `json:"on_cooldown"`
	CooldownUntil *time.Time `json:"cooldown_until,omitempty"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	Refreshable   bool       `json:"refreshable"`
	LastError     string     `json:"last_error,omitempty"`
}

// ErrAccountNotFound is returned when an explicit pool account lookup fails.
var ErrAccountNotFound = errors.New("OAuth pool account not found")

// PoolStore loads all OAuth credentials for one profile and persists refreshed
// tokens back to the specific account slot.
type PoolStore interface {
	LoadPool(ctx context.Context) ([]PoolAccount, error)
	SaveAccount(ctx context.Context, accountID string, creds Credentials) error
}

// PoolCooldownStore is an optional extension of PoolStore that persists
// account cooldown state across restarts.
type PoolCooldownStore interface {
	SaveCooldown(ctx context.Context, accountID string, until *time.Time, lastErr string) error
}

type cooldownState struct {
	until     time.Time
	lastError string
}

// CredentialPool manages an ordered set of OAuth credentials for one profile,
// pinning each session key to one account to preserve prompt-cache hit rates
// while failing over to the next healthy account when a 429 or quota error is
// reported.
type CredentialPool struct {
	providerID string
	spec       ProviderSpec
	store      PoolStore
	httpClient *http.Client
	now        func() time.Time

	mu         sync.Mutex
	accounts   []PoolAccount
	loaded     bool
	sticky     map[string]string
	cooldowns  map[string]cooldownState
	lastPicked string

	refreshMuMapMu sync.Mutex
	refreshLocks   map[string]*sync.Mutex
}

// NewCredentialPool builds a CredentialPool backed by store.
func NewCredentialPool(providerID string, store PoolStore, httpClient *http.Client) *CredentialPool {
	spec, _ := Lookup(providerID)
	return &CredentialPool{
		providerID:   providerID,
		spec:         spec,
		store:        store,
		httpClient:   httpClient,
		now:          func() time.Time { return time.Now().UTC() },
		sticky:       map[string]string{},
		cooldowns:    map[string]cooldownState{},
		refreshLocks: map[string]*sync.Mutex{},
	}
}

// SetClock overrides the time source (used by unit tests).
func (p *CredentialPool) SetClock(fn func() time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if fn == nil {
		p.now = func() time.Time { return time.Now().UTC() }
	} else {
		p.now = fn
	}
}

func (p *CredentialPool) nowLocked() time.Time {
	if p.now == nil {
		return time.Now().UTC()
	}
	return p.now().UTC()
}

func (p *CredentialPool) nowSafe() time.Time {
	p.mu.Lock()
	now := p.nowLocked()
	p.mu.Unlock()
	return now
}

func (p *CredentialPool) hasHealthyAlternative(tried map[string]bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.nowLocked()
	for _, acc := range p.accounts {
		if tried[acc.ID] {
			continue
		}
		if _, _, cooling := p.cooldownUntilLocked(acc.ID, now); !cooling {
			return true
		}
	}
	return false
}

func (p *CredentialPool) accountRefreshLock(accountID string) *sync.Mutex {
	p.refreshMuMapMu.Lock()
	defer p.refreshMuMapMu.Unlock()
	m, ok := p.refreshLocks[accountID]
	if !ok {
		m = &sync.Mutex{}
		p.refreshLocks[accountID] = m
	}
	return m
}

// Reload fetches the latest ordered accounts from the backing store while
// preserving live in-memory cooldowns and valid sticky bindings.
func (p *CredentialPool) Reload(ctx context.Context) error {
	if p.store == nil {
		return errors.New("OAuth credential pool store unavailable")
	}
	loaded, err := p.store.LoadPool(ctx)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.applyLoadedLocked(loaded)
	return nil
}

func (p *CredentialPool) applyLoadedLocked(loaded []PoolAccount) {
	now := p.nowLocked()
	filtered := make([]PoolAccount, 0, len(loaded))
	present := make(map[string]bool, len(loaded))
	for _, acc := range loaded {
		if strings.TrimSpace(acc.ID) == "" || strings.TrimSpace(acc.Credentials.AccessToken) == "" {
			continue
		}
		present[acc.ID] = true
		if !acc.CooldownUntil.IsZero() && now.Before(acc.CooldownUntil) {
			cur, ok := p.cooldowns[acc.ID]
			if !ok || acc.CooldownUntil.After(cur.until) {
				p.cooldowns[acc.ID] = cooldownState{
					until:     acc.CooldownUntil.UTC(),
					lastError: acc.LastError,
				}
			}
		}
		filtered = append(filtered, acc)
	}
	p.accounts = filtered
	p.loaded = true
	for sess, id := range p.sticky {
		if !present[id] {
			delete(p.sticky, sess)
		}
	}
	for id := range p.cooldowns {
		if !present[id] {
			delete(p.cooldowns, id)
		}
	}
	p.refreshMuMapMu.Lock()
	for id := range p.refreshLocks {
		if id != "primary" && !present[id] {
			delete(p.refreshLocks, id)
		}
	}
	p.refreshMuMapMu.Unlock()
}

func (p *CredentialPool) ensureLoaded(ctx context.Context) error {
	p.mu.Lock()
	loaded := p.loaded && len(p.accounts) > 0
	p.mu.Unlock()
	if loaded {
		return nil
	}
	return p.Reload(ctx)
}

func (p *CredentialPool) cooldownUntilLocked(accountID string, now time.Time) (time.Time, string, bool) {
	st, ok := p.cooldowns[accountID]
	if !ok {
		return time.Time{}, "", false
	}
	if !now.Before(st.until) {
		delete(p.cooldowns, accountID)
		return time.Time{}, "", false
	}
	return st.until, st.lastError, true
}

// Select returns the sticky account for sessionKey if healthy, or fails over to
// the next healthy account in pool order. If every account is currently on
// cooldown, Select falls back to the account whose cooldown expires earliest.
func (p *CredentialPool) Select(ctx context.Context, sessionKey string) (PoolAccount, error) {
	if err := p.ensureLoaded(ctx); err != nil {
		return PoolAccount{}, err
	}
	key := strings.TrimSpace(sessionKey)
	if key == "" {
		key = defaultSessionKey
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.accounts) == 0 {
		return PoolAccount{}, fmt.Errorf("%s OAuth credentials missing; sign in again", p.providerID)
	}
	now := p.nowLocked()

	prevIdx := -1
	if pinnedID, ok := p.sticky[key]; ok {
		for i, acc := range p.accounts {
			if acc.ID == pinnedID {
				prevIdx = i
				if _, _, cooling := p.cooldownUntilLocked(acc.ID, now); !cooling {
					p.lastPicked = acc.ID
					return p.decorateAccountLocked(acc, now), nil
				}
				break
			}
		}
	}

	// Scan starting after prevIdx so failover advances smoothly to the next healthy account.
	n := len(p.accounts)
	start := 0
	if prevIdx >= 0 {
		start = (prevIdx + 1) % n
	}
	for offset := range n {
		idx := (start + offset) % n
		acc := p.accounts[idx]
		if _, _, cooling := p.cooldownUntilLocked(acc.ID, now); !cooling {
			p.bindStickyLocked(key, acc.ID)
			p.lastPicked = acc.ID
			return p.decorateAccountLocked(acc, now), nil
		}
	}

	// All accounts are cooling down: choose the one closest to recovery.
	bestIdx := start
	bestUntil, _, _ := p.cooldownUntilLocked(p.accounts[bestIdx].ID, now)
	for offset := 1; offset < n; offset++ {
		idx := (start + offset) % n
		until, _, _ := p.cooldownUntilLocked(p.accounts[idx].ID, now)
		if until.Before(bestUntil) {
			bestUntil = until
			bestIdx = idx
		}
	}
	chosen := p.accounts[bestIdx]
	p.bindStickyLocked(key, chosen.ID)
	p.lastPicked = chosen.ID
	return p.decorateAccountLocked(chosen, now), nil
}

func (p *CredentialPool) bindStickyLocked(sessionKey, accountID string) {
	if _, exists := p.sticky[sessionKey]; !exists && len(p.sticky) >= maxStickySessions {
		for k := range p.sticky {
			delete(p.sticky, k)
			break
		}
	}
	p.sticky[sessionKey] = accountID
}

func (p *CredentialPool) decorateAccountLocked(acc PoolAccount, now time.Time) PoolAccount {
	if until, lastErr, cooling := p.cooldownUntilLocked(acc.ID, now); cooling {
		acc.CooldownUntil = until
		if lastErr != "" {
			acc.LastError = lastErr
		}
	} else {
		acc.CooldownUntil = time.Time{}
	}
	return acc
}

// ReportRateLimit marks accountID on cooldown for retryAfter (defaulting to 60s
// when retryAfter <= 0). Sticky sessions bound to accountID automatically fail
// over to the next healthy account on their next Select call.
func (p *CredentialPool) ReportRateLimit(accountID string, retryAfter time.Duration) {
	p.ReportRateLimitWithReason(accountID, retryAfter, "rate limited (HTTP 429)")
}

// ReportRateLimitWithReason marks accountID on cooldown with an explicit reason.
func (p *CredentialPool) ReportRateLimitWithReason(accountID string, retryAfter time.Duration, reason string) {
	id := strings.TrimSpace(accountID)
	if id == "" {
		return
	}
	if retryAfter <= 0 {
		retryAfter = defaultRateLimitCooldown
	}
	cleanReason := strings.TrimSpace(reason)
	p.mu.Lock()
	until := p.nowLocked().Add(retryAfter)
	p.cooldowns[id] = cooldownState{
		until:     until,
		lastError: cleanReason,
	}
	p.mu.Unlock()
	p.persistCooldown(id, &until, cleanReason)
}

// ClearCooldown lifts any active cooldown on accountID.
func (p *CredentialPool) ClearCooldown(accountID string) {
	id := strings.TrimSpace(accountID)
	if id == "" {
		return
	}
	p.mu.Lock()
	delete(p.cooldowns, id)
	p.mu.Unlock()
	p.persistCooldown(id, nil, "")
}

func (p *CredentialPool) persistCooldown(accountID string, until *time.Time, lastErr string) {
	cs, ok := p.store.(PoolCooldownStore)
	if !ok || cs == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = cs.SaveCooldown(ctx, accountID, until, lastErr)
}

// ForceRefresh refreshes one specific pool account immediately, serialized
// under the same per-account refresh lock used by automatic background refresh
// so rotating single-use refresh tokens can never race.
func (p *CredentialPool) ForceRefresh(ctx context.Context, accountID string) (*Credentials, error) {
	id := strings.TrimSpace(accountID)
	if id == "" {
		return nil, errors.New("OAuth pool account id is required")
	}

	accMu := p.accountRefreshLock(id)
	accMu.Lock()
	defer accMu.Unlock()

	var (
		acc   PoolAccount
		found bool
	)
	if p.store != nil {
		loaded, err := p.store.LoadPool(ctx)
		if err != nil {
			return nil, err
		}
		p.mu.Lock()
		p.applyLoadedLocked(loaded)
		p.mu.Unlock()
		for _, cur := range loaded {
			if cur.ID == id {
				acc = cur
				found = true
				break
			}
		}
	} else {
		p.mu.Lock()
		for _, cur := range p.accounts {
			if cur.ID == id {
				acc = cur
				found = true
				break
			}
		}
		p.mu.Unlock()
	}
	if !found {
		return nil, fmt.Errorf("%w: %s", ErrAccountNotFound, id)
	}

	spec := p.spec
	if acc.Credentials.ProviderID != "" && acc.Credentials.ProviderID != p.providerID {
		if looked, ok := Lookup(acc.Credentials.ProviderID); ok {
			spec = looked
		}
	}
	refreshed, err := RefreshToken(ctx, p.httpClient, spec, acc.Credentials)
	if err != nil {
		return nil, err
	}
	if p.store != nil {
		if err := p.store.SaveAccount(ctx, id, *refreshed); err != nil {
			return nil, fmt.Errorf("persist refreshed %s OAuth token (%s): %w", spec.ID, id, err)
		}
	}
	p.mu.Lock()
	p.replaceAccountCredsLocked(id, *refreshed)
	delete(p.cooldowns, id)
	p.mu.Unlock()
	p.persistCooldown(id, nil, "")
	return refreshed, nil
}

// IsCoolingDown reports whether accountID is currently in a cooldown window.
func (p *CredentialPool) IsCoolingDown(accountID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, _, cooling := p.cooldownUntilLocked(strings.TrimSpace(accountID), p.nowLocked())
	return cooling
}

// LastAccountForSession returns the account ID currently pinned to sessionKey,
// or empty string if none is bound.
func (p *CredentialPool) LastAccountForSession(sessionKey string) string {
	key := strings.TrimSpace(sessionKey)
	if key == "" {
		key = defaultSessionKey
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sticky[key]
}

// Status returns the non-secret status of every account in the pool.
func (p *CredentialPool) Status(ctx context.Context) ([]PoolAccountStatus, error) {
	if err := p.Reload(ctx); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.nowLocked()
	activeID := p.lastPicked
	if activeID == "" {
		for _, acc := range p.accounts {
			if _, _, cooling := p.cooldownUntilLocked(acc.ID, now); !cooling {
				activeID = acc.ID
				break
			}
		}
	}
	out := make([]PoolAccountStatus, 0, len(p.accounts))
	for _, acc := range p.accounts {
		until, lastErr, cooling := p.cooldownUntilLocked(acc.ID, now)
		st := PoolAccountStatus{
			ID:          acc.ID,
			ProviderID:  acc.Credentials.ProviderID,
			AuthMode:    acc.Credentials.AuthMode,
			AccountID:   acc.Credentials.AccountID,
			Email:       acc.Credentials.Email,
			IsPrimary:   acc.IsPrimary,
			Active:      acc.ID == activeID && !cooling,
			OnCooldown:  cooling,
			Refreshable: strings.TrimSpace(acc.Credentials.RefreshToken) != "",
			LastError:   acc.LastError,
		}
		if cooling {
			u := until
			st.CooldownUntil = &u
			if lastErr != "" {
				st.LastError = lastErr
			}
		}
		if !acc.Credentials.ExpiresAt.IsZero() {
			exp := acc.Credentials.ExpiresAt.UTC()
			st.ExpiresAt = &exp
		}
		out = append(out, st)
	}
	return out, nil
}

// AuthInjector returns a request-level auth hook compatible with agent.Config
// that selects the sticky healthy pool account for the request's transcript
// session, refreshes expiring tokens single-flight per account, and applies
// provider auth headers.
func (p *CredentialPool) AuthInjector() func(*http.Request) error {
	return func(req *http.Request) error {
		_, err := p.injectRequest(req)
		return err
	}
}

func (p *CredentialPool) selectAndRefresh(ctx context.Context) (string, ProviderSpec, Credentials, error) {
	sessionKey := transcript.SessionIDFrom(ctx)
	acc, err := p.Select(ctx, sessionKey)
	if err != nil {
		return "", ProviderSpec{}, Credentials{}, err
	}

	creds, err := p.ensureFreshCredentials(ctx, acc)
	if err != nil {
		return acc.ID, ProviderSpec{}, Credentials{}, err
	}

	spec := p.spec
	if creds.ProviderID != "" && creds.ProviderID != p.providerID {
		if looked, ok := Lookup(creds.ProviderID); ok {
			spec = looked
		}
	}
	return acc.ID, spec, creds, nil
}

func (p *CredentialPool) injectRequest(req *http.Request) (string, error) {
	accountID, spec, creds, err := p.selectAndRefresh(req.Context())
	if err != nil {
		return accountID, err
	}
	ApplyRequestHeaders(req, spec.HeaderStyle, creds)
	return accountID, nil
}

func (p *CredentialPool) ensureFreshCredentials(ctx context.Context, acc PoolAccount) (Credentials, error) {
	p.mu.Lock()
	now := p.nowLocked()
	p.mu.Unlock()
	if !acc.Credentials.NeedsRefresh(now) {
		return acc.Credentials, nil
	}

	accMu := p.accountRefreshLock(acc.ID)
	accMu.Lock()
	defer accMu.Unlock()

	// Re-check cached state in case another goroutine finished refreshing.
	p.mu.Lock()
	now = p.nowLocked()
	for _, cur := range p.accounts {
		if cur.ID == acc.ID && !cur.Credentials.NeedsRefresh(now) {
			fresh := cur.Credentials
			p.mu.Unlock()
			return fresh, nil
		}
	}
	p.mu.Unlock()

	// Re-read from store in case another process already refreshed this slot.
	if p.store != nil {
		if latestList, err := p.store.LoadPool(ctx); err == nil {
			for _, cur := range latestList {
				if cur.ID == acc.ID && strings.TrimSpace(cur.Credentials.AccessToken) != "" && !cur.Credentials.NeedsRefresh(now) {
					p.mu.Lock()
					p.replaceAccountCredsLocked(acc.ID, cur.Credentials)
					p.mu.Unlock()
					return cur.Credentials, nil
				}
			}
		}
	}

	spec := p.spec
	if acc.Credentials.ProviderID != "" && acc.Credentials.ProviderID != p.providerID {
		if looked, ok := Lookup(acc.Credentials.ProviderID); ok {
			spec = looked
		}
	}
	refreshed, err := RefreshToken(ctx, p.httpClient, spec, acc.Credentials)
	if err != nil {
		return Credentials{}, err
	}
	if p.store != nil {
		if err := p.store.SaveAccount(ctx, acc.ID, *refreshed); err != nil {
			return Credentials{}, fmt.Errorf("persist refreshed %s OAuth token (%s): %w", spec.ID, acc.ID, err)
		}
	}
	p.mu.Lock()
	p.replaceAccountCredsLocked(acc.ID, *refreshed)
	p.mu.Unlock()
	return *refreshed, nil
}

func (p *CredentialPool) replaceAccountCredsLocked(accountID string, creds Credentials) {
	for i := range p.accounts {
		if p.accounts[i].ID == accountID {
			p.accounts[i].Credentials = creds
			return
		}
	}
}

// WrapTransport wraps base with credential injection and automatic cooldown
// reporting when upstream responds with HTTP 429, 402, or 401.
func (p *CredentialPool) WrapTransport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return poolRoundTripper{pool: p, base: base}
}

type poolRoundTripper struct {
	pool *CredentialPool
	base http.RoundTripper
}

func (rt poolRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	tried := make(map[string]bool, 2)
	bodyConsumed := false
	for {
		cloned := req.Clone(req.Context())
		if bodyConsumed && req.Body != nil {
			if req.GetBody == nil {
				return nil, errors.New("cannot replay request body for OAuth pool failover")
			}
			freshBody, err := req.GetBody()
			if err != nil {
				return nil, err
			}
			cloned.Body = freshBody
		}
		accountID, spec, creds, err := rt.pool.selectAndRefresh(cloned.Context())
		if err != nil {
			if bodyConsumed && cloned.Body != nil && cloned.Body != req.Body {
				_ = cloned.Body.Close()
			}
			if accountID != "" {
				rt.pool.ReportRateLimitWithReason(accountID, defaultRateLimitCooldown, fmt.Sprintf("OAuth token refresh failed: %v", err))
				tried[accountID] = true
				if req.Context().Err() == nil &&
					(!bodyConsumed || req.Body == nil || req.GetBody != nil) &&
					rt.pool.hasHealthyAlternative(tried) {
					continue
				}
			}
			return nil, err
		}
		bodyConsumed = true
		resp, err := dispatchWithWireAdapter(cloned, spec.HeaderStyle, creds, rt.base)
		if err != nil || resp == nil {
			return resp, err
		}
		if resp.StatusCode == http.StatusTooManyRequests ||
			resp.StatusCode == http.StatusPaymentRequired ||
			resp.StatusCode == http.StatusUnauthorized {
			retryAfter := defaultRateLimitCooldown
			if resp.StatusCode != http.StatusUnauthorized {
				retryAfter = ParseRetryAfter(resp.Header.Get("Retry-After"), rt.pool.nowSafe())
			}
			rt.pool.ReportRateLimitWithReason(accountID, retryAfter, fmt.Sprintf("HTTP %d from upstream", resp.StatusCode))
			tried[accountID] = true

			// Fail over immediately within the pool on 429, 402, or 401 while
			// another healthy account remains and the request body can be replayed.
			if req.Context().Err() == nil &&
				(req.Body == nil || req.GetBody != nil) &&
				rt.pool.hasHealthyAlternative(tried) {
				if resp.Body != nil {
					_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
					_ = resp.Body.Close()
				}
				continue
			}
		}
		return resp, nil
	}
}

// ParseRetryAfter parses an HTTP Retry-After header (delta seconds or HTTP date).
func ParseRetryAfter(raw string, now time.Time) time.Duration {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return defaultRateLimitCooldown
	}
	if secs, err := strconv.Atoi(trimmed); err == nil {
		if secs <= 0 {
			return defaultRateLimitCooldown
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(trimmed); err == nil {
		if now.IsZero() {
			now = time.Now().UTC()
		}
		d := t.Sub(now)
		if d > 0 {
			return d
		}
	}
	return defaultRateLimitCooldown
}
