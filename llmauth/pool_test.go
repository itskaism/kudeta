// SPDX-License-Identifier: AGPL-3.0-or-later
package llmauth

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/transcript"
)

type memPoolStore struct {
	mu       sync.Mutex
	accounts []PoolAccount
	saves    map[string]Credentials
}

func (m *memPoolStore) LoadPool(ctx context.Context) ([]PoolAccount, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]PoolAccount, len(m.accounts))
	copy(out, m.accounts)
	return out, nil
}

func (m *memPoolStore) SaveAccount(ctx context.Context, accountID string, creds Credentials) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.saves == nil {
		m.saves = map[string]Credentials{}
	}
	m.saves[accountID] = creds
	for i := range m.accounts {
		if m.accounts[i].ID == accountID {
			m.accounts[i].Credentials = creds
			break
		}
	}
	return nil
}

func TestCredentialPoolSessionStickyFailoverAndRecovery(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	store := &memPoolStore{
		accounts: []PoolAccount{
			{
				ID:        "primary",
				IsPrimary: true,
				Credentials: Credentials{
					ProviderID:  "anthropic",
					AuthMode:    AuthOAuthPKCE,
					AccessToken: "tok-a",
					Email:       "a@example.com",
					ExpiresAt:   now.Add(2 * time.Hour),
				},
			},
			{
				ID:        "pool:2",
				IsPrimary: false,
				Credentials: Credentials{
					ProviderID:  "anthropic",
					AuthMode:    AuthOAuthPKCE,
					AccessToken: "tok-b",
					Email:       "b@example.com",
					ExpiresAt:   now.Add(2 * time.Hour),
				},
			},
			{
				ID:        "pool:3",
				IsPrimary: false,
				Credentials: Credentials{
					ProviderID:  "anthropic",
					AuthMode:    AuthOAuthPKCE,
					AccessToken: "tok-c",
					Email:       "c@example.com",
					ExpiresAt:   now.Add(2 * time.Hour),
				},
			},
		},
	}

	pool := NewCredentialPool("anthropic", store, nil)
	pool.SetClock(func() time.Time { return now })
	ctx := context.Background()

	// Session 1 sticks to primary across repeated requests.
	acc1, err := pool.Select(ctx, "exp1-worker-1")
	if err != nil || acc1.ID != "primary" {
		t.Fatalf("first select got %+v err=%v", acc1, err)
	}
	acc1Again, err := pool.Select(ctx, "exp1-worker-1")
	if err != nil || acc1Again.ID != "primary" {
		t.Fatalf("expected sticky primary, got %+v err=%v", acc1Again, err)
	}

	// Report rate limit on primary -> seamless failover to pool:2.
	pool.ReportRateLimit("primary", 2*time.Minute)
	if !pool.IsCoolingDown("primary") {
		t.Fatal("expected primary on cooldown")
	}

	acc2, err := pool.Select(ctx, "exp1-worker-1")
	if err != nil || acc2.ID != "pool:2" {
		t.Fatalf("expected failover to pool:2, got %+v err=%v", acc2, err)
	}
	// Stays sticky on pool:2.
	acc2Again, err := pool.Select(ctx, "exp1-worker-1")
	if err != nil || acc2Again.ID != "pool:2" {
		t.Fatalf("expected sticky pool:2, got %+v err=%v", acc2Again, err)
	}

	// Rate limit pool:2 -> fails over to pool:3.
	pool.ReportRateLimit("pool:2", 5*time.Minute)
	acc3, err := pool.Select(ctx, "exp1-worker-1")
	if err != nil || acc3.ID != "pool:3" {
		t.Fatalf("expected failover to pool:3, got %+v err=%v", acc3, err)
	}

	// Rate limit pool:3 too -> all cooling down -> picks earliest expiring (primary at +2m).
	pool.ReportRateLimit("pool:3", 10*time.Minute)
	accBest, err := pool.Select(ctx, "exp1-worker-2")
	if err != nil || accBest.ID != "primary" {
		t.Fatalf("expected earliest-expiring cooldown account primary, got %+v err=%v", accBest, err)
	}

	// Advance clock by 3 minutes -> primary recovered, pool:2 & pool:3 still cooling down.
	now = now.Add(3 * time.Minute)
	if pool.IsCoolingDown("primary") {
		t.Fatal("expected primary cooldown to expire after 3m")
	}
	if !pool.IsCoolingDown("pool:2") {
		t.Fatal("expected pool:2 still cooling down")
	}
	statuses, err := pool.Status(ctx)
	if err != nil || len(statuses) != 3 {
		t.Fatalf("status got len=%d err=%v", len(statuses), err)
	}
	if statuses[0].OnCooldown || !statuses[1].OnCooldown || !statuses[2].OnCooldown {
		t.Fatalf("unexpected cooldown flags in status: %+v", statuses)
	}
}

func TestCredentialPoolInjectorUsesTranscriptSessionAndSingleFlightRefresh(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	var refreshes atomic.Int32
	oauthSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refreshes.Add(1)
		time.Sleep(25 * time.Millisecond)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "fresh-tok-1",
			"refresh_token": "fresh-ref-1",
			"expires_in":    3600,
		})
	}))
	defer oauthSrv.Close()

	u, _ := url.Parse(oauthSrv.URL)
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			c := req.Clone(req.Context())
			c.URL.Scheme = u.Scheme
			c.URL.Host = u.Host
			return oauthSrv.Client().Transport.RoundTrip(c)
		}),
	}

	store := &memPoolStore{
		accounts: []PoolAccount{
			{
				ID:        "primary",
				IsPrimary: true,
				Credentials: Credentials{
					ProviderID:   "anthropic",
					AuthMode:     AuthOAuthPKCE,
					AccessToken:  "stale-tok",
					RefreshToken: "ref-1",
					ExpiresAt:    now.Add(30 * time.Second), // inside refresh skew
				},
			},
		},
	}

	pool := NewCredentialPool("anthropic", store, client)
	pool.SetClock(func() time.Time { return now })
	inject := pool.AuthInjector()

	var wg sync.WaitGroup
	errs := make(chan error, 6)
	tokens := make(chan string, 6)
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			reqCtx := transcript.WithSessionID(context.Background(), "exp9-worker-1")
			req, _ := http.NewRequestWithContext(reqCtx, http.MethodPost, "https://api.anthropic.com/v1/messages", nil)
			if err := inject(req); err != nil {
				errs <- err
				return
			}
			tokens <- req.Header.Get("Authorization")
		}()
	}
	wg.Wait()
	close(errs)
	close(tokens)

	for err := range errs {
		t.Fatalf("inject failed: %v", err)
	}
	if refreshes.Load() != 1 {
		t.Fatalf("expected single-flight 1 refresh, got %d", refreshes.Load())
	}
	for tok := range tokens {
		if tok != "Bearer fresh-tok-1" {
			t.Fatalf("unexpected Authorization header: %q", tok)
		}
	}
	if pool.LastAccountForSession("exp9-worker-1") != "primary" {
		t.Fatalf("expected session pinned to primary")
	}
}

func TestCredentialPoolWrapTransportAutoFailoverOn429(t *testing.T) {
	now := time.Date(2026, 12, 19, 13, 0, 0, 0, time.UTC)
	store := &memPoolStore{
		accounts: []PoolAccount{
			{
				ID:        "primary",
				IsPrimary: true,
				Credentials: Credentials{
					ProviderID:  "anthropic",
					AuthMode:    AuthOAuthPKCE,
					AccessToken: "tok-1",
					ExpiresAt:   now.Add(time.Hour),
				},
			},
			{
				ID:        "pool:2",
				IsPrimary: false,
				Credentials: Credentials{
					ProviderID:  "anthropic",
					AuthMode:    AuthOAuthPKCE,
					AccessToken: "tok-2",
					ExpiresAt:   now.Add(time.Hour),
				},
			},
		},
	}

	pool := NewCredentialPool("anthropic", store, nil)
	pool.SetClock(func() time.Time { return now })

	var seenAuth []string
	rt := pool.WrapTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		auth := req.Header.Get("Authorization")
		seenAuth = append(seenAuth, auth)
		rec := httptest.NewRecorder()
		if auth == "Bearer tok-1" {
			rec.Header().Set("Retry-After", "120")
			rec.WriteHeader(http.StatusTooManyRequests)
		} else {
			rec.WriteHeader(http.StatusOK)
		}
		return rec.Result(), nil
	}))

	ctx := transcript.WithSessionID(context.Background(), "sess-sticky")
	req1, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.anthropic.com/v1/messages", nil)
	resp1, err := rt.RoundTrip(req1)
	if err != nil || resp1.StatusCode != http.StatusOK {
		t.Fatalf("req1 expected immediate in-loop failover to 200, got status=%v err=%v", resp1, err)
	}
	_ = resp1.Body.Close()
	if !pool.IsCoolingDown("primary") {
		t.Fatal("expected primary placed on cooldown after 429")
	}

	// Subsequent request stays sticky on pool:2 without hitting primary again.
	req2, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.anthropic.com/v1/messages", nil)
	resp2, err := rt.RoundTrip(req2)
	if err != nil || resp2.StatusCode != http.StatusOK {
		t.Fatalf("req2 status=%v err=%v", resp2, err)
	}
	_ = resp2.Body.Close()

	if len(seenAuth) != 3 || seenAuth[0] != "Bearer tok-1" || seenAuth[1] != "Bearer tok-2" || seenAuth[2] != "Bearer tok-2" {
		t.Fatalf("expected immediate failover from tok-1 to tok-2 then sticky tok-2, got %v", seenAuth)
	}
}

func TestCredentialPoolSecondaryAccountRewritesAPIEndpointAndRaceSafeClock(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	store := &memPoolStore{
		accounts: []PoolAccount{
			{
				ID:        "primary",
				IsPrimary: true,
				Credentials: Credentials{
					ProviderID:  "github-copilot",
					AuthMode:    AuthDeviceCode,
					AccessToken: "tok-primary",
					APIEndpoint: "https://api.individual.githubcopilot.com",
					ExpiresAt:   now.Add(time.Hour),
				},
			},
			{
				ID:        "pool:2",
				IsPrimary: false,
				Credentials: Credentials{
					ProviderID:  "github-copilot",
					AuthMode:    AuthDeviceCode,
					AccessToken: "tok-enterprise",
					APIEndpoint: "https://copilot.corp.example.com/api/v1",
					ExpiresAt:   now.Add(time.Hour),
				},
			},
		},
	}

	pool := NewCredentialPool("github-copilot", store, nil)
	pool.SetClock(func() time.Time { return now })

	type seenReq struct {
		auth   string
		scheme string
		host   string
		reqHst string
		path   string
	}
	var mu sync.Mutex
	var seen []seenReq

	rt := pool.WrapTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		auth := req.Header.Get("Authorization")
		mu.Lock()
		seen = append(seen, seenReq{
			auth:   auth,
			scheme: req.URL.Scheme,
			host:   req.URL.Host,
			reqHst: req.Host,
			path:   req.URL.Path,
		})
		mu.Unlock()
		rec := httptest.NewRecorder()
		if auth == "Bearer tok-primary" {
			rec.WriteHeader(http.StatusPaymentRequired)
			_, _ = rec.WriteString(`{"error":"insufficient_quota"}`)
		} else {
			rec.WriteHeader(http.StatusOK)
			_, _ = rec.WriteString(`{"ok":true}`)
		}
		return rec.Result(), nil
	}))

	ctx := transcript.WithSessionID(context.Background(), "sess-copilot-ep")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.individual.githubcopilot.com/v1/chat/completions", nil)
	if err != nil {
		t.Fatal(err)
	}
	// Single RoundTrip on 402 fails over immediately to pool:2 and rewrites scheme/host/path without duplicating /v1.
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("roundtrip failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after 402 failover, got %d", resp.StatusCode)
	}
	if !pool.IsCoolingDown("primary") {
		t.Fatal("expected primary on cooldown after 402")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 {
		t.Fatalf("expected 2 upstream attempts, got %d (%+v)", len(seen), seen)
	}
	if seen[0].host != "api.individual.githubcopilot.com" || seen[0].path != "/v1/chat/completions" || seen[0].auth != "Bearer tok-primary" {
		t.Fatalf("unexpected primary request: %+v", seen[0])
	}
	if seen[1].scheme != "https" || seen[1].host != "copilot.corp.example.com" || seen[1].reqHst != "copilot.corp.example.com" || seen[1].path != "/api/v1/chat/completions" || seen[1].auth != "Bearer tok-enterprise" {
		t.Fatalf("unexpected secondary request rewrite: %+v", seen[1])
	}

	// Verify concurrent SetClock + 429 RoundTrip has no data race.
	raceRT := pool.WrapTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		rec.Header().Set("Retry-After", "30")
		rec.WriteHeader(http.StatusTooManyRequests)
		return rec.Result(), nil
	}))
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 20 {
			ts := now.Add(time.Duration(i) * time.Second)
			pool.SetClock(func() time.Time { return ts })
		}
	}()
	go func() {
		defer wg.Done()
		for range 20 {
			r, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.individual.githubcopilot.com/v1/chat/completions", nil)
			if resp, err := raceRT.RoundTrip(r); err == nil && resp != nil {
				_ = resp.Body.Close()
			}
		}
	}()
	wg.Wait()
}

func TestCredentialPoolWrapTransportAutoFailoverOn401(t *testing.T) {
	now := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)

	t.Run("multi-account pool rotates immediately on 401 and stays sticky on sibling", func(t *testing.T) {
		store := &memPoolStore{
			accounts: []PoolAccount{
				{
					ID:        "primary",
					IsPrimary: true,
					Credentials: Credentials{
						ProviderID:  "anthropic",
						AuthMode:    AuthOAuthPKCE,
						AccessToken: "revoked-tok-a",
						ExpiresAt:   now.Add(time.Hour),
					},
				},
				{
					ID:        "pool:2",
					IsPrimary: false,
					Credentials: Credentials{
						ProviderID:  "anthropic",
						AuthMode:    AuthOAuthPKCE,
						AccessToken: "healthy-tok-b",
						ExpiresAt:   now.Add(time.Hour),
					},
				},
			},
		}
		pool := NewCredentialPool("anthropic", store, nil)
		pool.SetClock(func() time.Time { return now })

		var seenAuth []string
		rt := pool.WrapTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			auth := req.Header.Get("Authorization")
			seenAuth = append(seenAuth, auth)
			rec := httptest.NewRecorder()
			if auth == "Bearer revoked-tok-a" {
				rec.WriteHeader(http.StatusUnauthorized)
				_, _ = rec.WriteString(`{"error":"invalid_token"}`)
			} else {
				rec.WriteHeader(http.StatusOK)
				_, _ = rec.WriteString(`{"ok":true}`)
			}
			return rec.Result(), nil
		}))

		ctx := transcript.WithSessionID(context.Background(), "sess-401-multi")
		req1, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.anthropic.com/v1/messages", strings.NewReader(`{"ping":1}`))
		resp1, err := rt.RoundTrip(req1)
		if err != nil || resp1.StatusCode != http.StatusOK {
			t.Fatalf("req1 expected immediate failover to 200 on 401, got status=%v err=%v", resp1, err)
		}
		_ = resp1.Body.Close()

		if !pool.IsCoolingDown("primary") {
			t.Fatal("expected primary placed on cooldown after HTTP 401")
		}
		if pool.IsCoolingDown("pool:2") {
			t.Fatal("healthy sibling pool:2 should not be on cooldown")
		}

		req2, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.anthropic.com/v1/messages", strings.NewReader(`{"ping":2}`))
		resp2, err := rt.RoundTrip(req2)
		if err != nil || resp2.StatusCode != http.StatusOK {
			t.Fatalf("req2 status=%v err=%v", resp2, err)
		}
		_ = resp2.Body.Close()

		if len(seenAuth) != 3 || seenAuth[0] != "Bearer revoked-tok-a" || seenAuth[1] != "Bearer healthy-tok-b" || seenAuth[2] != "Bearer healthy-tok-b" {
			t.Fatalf("unexpected auth sequence: %v", seenAuth)
		}
	})

	t.Run("single-account pool preserves original 401 response and body", func(t *testing.T) {
		store := &memPoolStore{
			accounts: []PoolAccount{
				{
					ID:        "primary",
					IsPrimary: true,
					Credentials: Credentials{
						ProviderID:  "anthropic",
						AuthMode:    AuthOAuthPKCE,
						AccessToken: "only-tok",
						ExpiresAt:   now.Add(time.Hour),
					},
				},
			},
		}
		pool := NewCredentialPool("anthropic", store, nil)
		pool.SetClock(func() time.Time { return now })

		var attempts atomic.Int32
		rt := pool.WrapTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			attempts.Add(1)
			rec := httptest.NewRecorder()
			rec.WriteHeader(http.StatusUnauthorized)
			_, _ = rec.WriteString(`{"error":"token_revoked"}`)
			return rec.Result(), nil
		}))

		ctx := transcript.WithSessionID(context.Background(), "sess-401-single")
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.anthropic.com/v1/messages", strings.NewReader(`{}`))
		resp, err := rt.RoundTrip(req)
		if err != nil {
			t.Fatalf("single-account 401 transport error: %v", err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), "token_revoked") {
			t.Fatalf("single-account 401 altered: status=%d body=%q", resp.StatusCode, string(body))
		}
		if attempts.Load() != 1 {
			t.Fatalf("single-account attempts=%d, want 1", attempts.Load())
		}
	})
}
