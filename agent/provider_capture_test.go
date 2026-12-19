// SPDX-License-Identifier: AGPL-3.0-or-later
// Transport wire capture: both directions stay byte-identical, and a quota 429
// is rewritten in place without losing the body.

package agent

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"
	"github.com/itskaism/kudeta/llmauth"
	"github.com/itskaism/kudeta/llmrec"
)

func TestCaptureTransportPreservesWireBodies(t *testing.T) {
	const frames = "event: start\ndata: {\"n\":1}\n\nevent: stop\ndata: {}\n\n"
	var gotPath, received string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("server read: %v", err)
		}
		received = string(body)
		w.Header().Set("content-type", "text/event-stream")
		_, _ = io.WriteString(w, frames)
	}))
	defer srv.Close()

	client, err := quotaAwareHTTPClient("", "", nil)
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	const sent = `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"name":"t","input_schema":{}}]}`
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/stream", strings.NewReader(sent))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	ctx, capt := llmrec.NewCapture(req.Context())
	resp, err := client.Do(req.WithContext(ctx))
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	if string(body) != frames {
		t.Fatal("capture altered the delivered stream")
	}
	if gotPath != "/stream" {
		t.Fatalf("path = %q", gotPath)
	}
	if received != sent {
		t.Fatalf("server saw %q, want %q", received, sent)
	}
	if capt.RawRequest() != received {
		t.Fatalf("RawRequest = %q, want the exact server bytes", capt.RawRequest())
	}
	if capt.RawResponse() != frames {
		t.Fatalf("RawResponse = %q, want the raw frames", capt.RawResponse())
	}
}

func TestProviderSessionHeaderCarriesContextID(t *testing.T) {
	var seen string
	transport := quotaAwareTransport{
		sessionHeaderKey: "x-session",
		base: stubTransport(func(req *http.Request) (*http.Response, error) {
			seen = req.Header.Get("x-session")
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}, nil
		}),
	}
	ctx := transcript.WithSessionID(context.Background(), "exp7-worker-i3")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://example.invalid", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if seen != "exp7-worker-i3" {
		t.Fatalf("header = %q, want the context session id", seen)
	}

	// A context without an id sends nothing.
	bare, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://example.invalid", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp, err = transport.RoundTrip(bare)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if seen != "" {
		t.Fatalf("header = %q without a session id", seen)
	}
}

func TestCaptureTransportQuotaRewriteKeepsBody(t *testing.T) {
	const body = `{"error":{"message":"insufficient_quota","type":"billing"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()

	client, err := quotaAwareHTTPClient("", "", nil)
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	ctx, capt := llmrec.NewCapture(req.Context())
	resp, err := client.Do(req.WithContext(ctx))
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("status = %d, want 402", resp.StatusCode)
	}
	if capt.RawResponse() != body {
		t.Fatalf("RawResponse = %q, want %q", capt.RawResponse(), body)
	}
	rest, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read replacement: %v", err)
	}
	if string(rest) != body {
		t.Fatalf("replacement body = %q, want unchanged", rest)
	}
}

func TestCaptureTransportAbsentStillRewritesQuota(t *testing.T) {
	const body = `{"code":"quota_exceeded"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()

	client, err := quotaAwareHTTPClient("", "", nil)
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	resp, err := client.Post(srv.URL, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if resp.StatusCode != http.StatusPaymentRequired || string(got) != body {
		t.Fatalf("status/body = %d/%q, want 402 and the original body", resp.StatusCode, got)
	}
}

type testOAuthPoolStore struct {
	accounts []llmauth.PoolAccount
}

func (s *testOAuthPoolStore) LoadPool(context.Context) ([]llmauth.PoolAccount, error) {
	out := make([]llmauth.PoolAccount, len(s.accounts))
	copy(out, s.accounts)
	return out, nil
}

func (s *testOAuthPoolStore) SaveAccount(context.Context, string, llmauth.Credentials) error {
	return nil
}

func TestProviderNewProviderOAuthPoolFailover429And402(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name       string
		status     int
		errBody    string
		wantFirst  int
	}{
		{
			name:      "plain_429_rotates_to_account_2",
			status:    http.StatusTooManyRequests,
			errBody:   `{"error":{"message":"rate limit exceeded, try again"}}`,
			wantFirst: http.StatusTooManyRequests,
		},
		{
			name:      "quota_429_relabeled_402_rotates_to_account_2",
			status:    http.StatusTooManyRequests,
			errBody:   `{"error":{"message":"insufficient_quota","type":"billing"}}`,
			wantFirst: http.StatusTooManyRequests,
		},
		{
			name:      "direct_402_rotates_to_account_2",
			status:    http.StatusPaymentRequired,
			errBody:   `{"error":{"message":"payment required"}}`,
			wantFirst: http.StatusPaymentRequired,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var seenAuth []string
			var seenSessions []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				seenAuth = append(seenAuth, r.Header.Get("Authorization"))
				seenSessions = append(seenSessions, r.Header.Get("X-Session-Id"))
				mu.Unlock()
				if r.Header.Get("Authorization") == "Bearer oauth-tok-1" {
					w.Header().Set("Retry-After", "120")
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.errBody)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"account-2-ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":3}}`)
			}))
			defer srv.Close()

			store := &testOAuthPoolStore{
				accounts: []llmauth.PoolAccount{
					{
						ID:        "primary",
						IsPrimary: true,
						Credentials: llmauth.Credentials{
							ProviderID:  "openai-codex",
							AuthMode:    llmauth.AuthOAuthPKCE,
							AccessToken: "oauth-tok-1",
							ExpiresAt:   now.Add(time.Hour),
						},
					},
					{
						ID:        "pool:2",
						IsPrimary: false,
						Credentials: llmauth.Credentials{
							ProviderID:  "openai-codex",
							AuthMode:    llmauth.AuthOAuthPKCE,
							AccessToken: "oauth-tok-2",
							ExpiresAt:   now.Add(time.Hour),
						},
					},
				},
			}
			pool := llmauth.NewCredentialPool("openai-codex", store, nil)
			pool.SetClock(func() time.Time { return now })

			cfg := Config{
				ProfileID:        42,
				Format:           llm.FormatOpenAI,
				BaseURL:          srv.URL,
				Model:            "gpt-test",
				SessionHeaderKey: "X-Session-Id",
				Retry: RetryConfig{
					ConnectAttempts: 2,
					ConnectInterval: time.Millisecond,
				},
				AuthInjector:     pool.AuthInjector(),
				TransportWrapper: pool.WrapTransport,
			}
			if cfg.NeedsAPIKey() {
				t.Fatal("expected NeedsAPIKey() == false when TransportWrapper is set")
			}
			other := cfg
			other.ProfileID = 43
			if cfg.SameEndpoint(other) {
				t.Fatal("SameEndpoint must distinguish different ProfileIDs")
			}
			noWrap := cfg
			noWrap.TransportWrapper = nil
			if cfg.SameEndpoint(noWrap) {
				t.Fatal("SameEndpoint must distinguish TransportWrapper presence")
			}

			prov, err := cfg.NewProvider()
			if err != nil {
				t.Fatalf("NewProvider: %v", err)
			}
			ctx := transcript.WithSessionID(context.Background(), "exp77-worker-1")
			ctx, capt := llmrec.NewCapture(ctx)
			msg, _, _, err := prov.Complete(ctx, llm.CompletionRequest{
				Messages: []llm.Message{llm.UserText("ping")},
			})
			if err != nil {
				t.Fatalf("Complete failed after expected failover: %v", err)
			}
			if len(msg.Content) == 0 || msg.Content[0].Text != "account-2-ok" {
				t.Fatalf("unexpected reply: %+v", msg.Content)
			}
			if !pool.IsCoolingDown("primary") {
				t.Fatal("expected primary account placed on cooldown")
			}

			mu.Lock()
			defer mu.Unlock()
			if len(seenAuth) != 2 || seenAuth[0] != "Bearer oauth-tok-1" || seenAuth[1] != "Bearer oauth-tok-2" {
				t.Fatalf("expected rotation tok-1 -> tok-2, got %v", seenAuth)
			}
			for i, sid := range seenSessions {
				if sid != "exp77-worker-1" {
					t.Fatalf("attempt %d missing session header: got %q", i, sid)
				}
			}
			if capt.RawRequest() == "" {
				t.Fatal("expected llmrec to capture request body")
			}
			attempts := capt.Attempts()
			if len(attempts) != 2 || attempts[0].Status != tc.wantFirst || attempts[1].Status != http.StatusOK {
				t.Fatalf("expected 2 captured attempts (%d, 200), got %+v", tc.wantFirst, attempts)
			}
		})
	}
}
