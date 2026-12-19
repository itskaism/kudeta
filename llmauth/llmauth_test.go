// SPDX-License-Identifier: AGPL-3.0-or-later
package llmauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func makeFakeJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	raw, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	body := base64.RawURLEncoding.EncodeToString(raw)
	return hdr + "." + body + ".sig"
}

func TestCatalogIntegrityAndCoverage(t *testing.T) {
	all := Catalog()
	if len(all) < 70 {
		t.Fatalf("expected comprehensive provider catalog (>=70), got %d", len(all))
	}
	seen := map[string]bool{}
	oauthCount, deviceCount := 0, 0
	for _, p := range all {
		if p.ID == "" || p.Name == "" || p.Format == "" {
			t.Fatalf("incomplete provider entry: %+v", p)
		}
		if seen[p.ID] {
			t.Fatalf("duplicate provider ID %q", p.ID)
		}
		seen[p.ID] = true
		switch p.AuthMode {
		case AuthOAuthPKCE:
			oauthCount++
			if p.PKCE == nil || p.PKCE.AuthorizeURL == "" || p.PKCE.TokenURL == "" {
				t.Fatalf("PKCE provider %q missing URLs", p.ID)
			}
		case AuthDeviceCode:
			deviceCount++
			if p.Device == nil || p.Device.DeviceCodeURL == "" || p.Device.TokenURL == "" {
				t.Fatalf("Device provider %q missing URLs", p.ID)
			}
		}
	}
	if oauthCount < 7 || deviceCount < 6 {
		t.Fatalf("unexpected interactive provider counts: oauth=%d device=%d", oauthCount, deviceCount)
	}
	for _, mustExist := range []string{
		"anthropic", "openai-codex", "openai-codex-device", "github-copilot",
		"openrouter", "kimi-code-global", "xai-oauth", "zai-coding-plan",
		"gitlab-duo", "factory-droid", "muse-code", "google-oauth", "deepseek", "refuseless", "ollama",
	} {
		if _, ok := Lookup(mustExist); !ok {
			t.Fatalf("missing expected provider %q", mustExist)
		}
	}
}

func TestParseAuthorizationInputAndState(t *testing.T) {
	code, state, err := ParseAuthorizationInput("http://localhost:1455/auth/callback?code=abc123&state=xyz789")
	if err != nil || code != "abc123" || state != "xyz789" {
		t.Fatalf("URL parse got code=%q state=%q err=%v", code, state, err)
	}
	code, state, err = ParseAuthorizationInput("ant_code_99#state_42")
	if err != nil || code != "ant_code_99" || state != "state_42" {
		t.Fatalf("hash parse got code=%q state=%q err=%v", code, state, err)
	}
	if err := VerifyState("expected", "wrong"); err == nil {
		t.Fatal("expected state mismatch error")
	}
	if err := VerifyState("same", "same"); err != nil {
		t.Fatalf("unexpected verify error: %v", err)
	}
	if _, _, err := ParseAuthorizationInput("http://localhost/cb?error=access_denied&error_description=cancelled"); err == nil {
		t.Fatal("expected provider denial error")
	}
}

func TestPKCEStartAndExchangeCodexAndOpenRouter(t *testing.T) {
	jwtAccess := makeFakeJWT(t, map[string]any{
		"exp": float64(time.Now().Add(time.Hour).Unix()),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct_codex_123",
		},
		"https://api.openai.com/profile": map[string]any{
			"email": "Operator@Example.com",
		},
	})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/token":
			_ = r.ParseForm()
			if r.FormValue("grant_type") != "authorization_code" || r.FormValue("code_verifier") == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  jwtAccess,
				"refresh_token": "rt_codex_1",
				"expires_in":    3600,
			})
		case "/api/v1/auth/keys":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["code"] != "or_code" || body["code_verifier"] == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"key": "sk-or-v1-test-key"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Codex PKCE
	codexSpec, _ := Lookup("openai-codex")
	codexPK := *codexSpec.PKCE
	codexPK.TokenURL = srv.URL + "/oauth/token"
	codexSpec.PKCE = &codexPK

	sess, err := StartPKCE(codexSpec, StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(sess.AuthorizeURL)
	if err != nil || u.Query().Get("code_challenge_method") != "S256" || u.Query().Get("state") != sess.State {
		t.Fatalf("unexpected authorize URL: %s", sess.AuthorizeURL)
	}
	cb := "http://localhost:1455/auth/callback?code=codex_code_1&state=" + sess.State
	creds, err := ExchangePKCE(context.Background(), srv.Client(), codexSpec, sess, cb)
	if err != nil {
		t.Fatalf("Codex exchange failed: %v", err)
	}
	if creds.AccountID != "acct_codex_123" || creds.Email != "operator@example.com" || creds.RefreshToken != "rt_codex_1" {
		t.Fatalf("unexpected Codex creds: %+v", creds)
	}

	// OpenRouter PKCE
	orSpec, _ := Lookup("openrouter")
	orPK := *orSpec.PKCE
	orPK.TokenURL = srv.URL + "/api/v1/auth/keys"
	orSpec.PKCE = &orPK

	orSess, err := StartPKCE(orSpec, StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	orCreds, err := ExchangePKCE(context.Background(), srv.Client(), orSpec, orSess, "http://localhost:54549/callback?code=or_code")
	if err != nil {
		t.Fatalf("OpenRouter exchange failed: %v", err)
	}
	if orCreds.AccessToken != "sk-or-v1-test-key" || !orCreds.ExpiresAt.IsZero() {
		t.Fatalf("unexpected OpenRouter creds: %+v", orCreds)
	}
}

func TestDeviceCodeFlowAndGitHubCopilotExchange(t *testing.T) {
	var polls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/device/code":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code":      "dev_123",
				"user_code":        "ABCD-1234",
				"verification_uri": "https://github.com/login/device",
				"interval":         5,
				"expires_in":       600,
			})
		case "/login/oauth/access_token":
			n := polls.Add(1)
			if n == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "ghu_long_lived_token"})
		case "/copilot_internal/v2/token":
			if r.Header.Get("Authorization") != "Bearer ghu_long_lived_token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":      "copilot_ephemeral_jwt",
				"expires_at": time.Now().Add(30 * time.Minute).Unix(),
				"endpoints":  map[string]any{"api": "https://api.individual.githubcopilot.com"},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	spec, _ := Lookup("github-copilot")
	dev := *spec.Device
	dev.DeviceCodeURL = srv.URL + "/login/device/code"
	dev.TokenURL = srv.URL + "/login/oauth/access_token"
	spec.Device = &dev

	sess, err := StartDeviceCode(context.Background(), srv.Client(), spec, StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if sess.UserCode != "ABCD-1234" {
		t.Fatalf("unexpected user code: %q", sess.UserCode)
	}

	// First poll -> pending
	p1, err := PollDeviceCode(context.Background(), srv.Client(), spec, sess)
	if err != nil || p1.Status != "pending" {
		t.Fatalf("poll 1 got %+v err=%v", p1, err)
	}

	// Point Copilot exchange at test server via enterprise host override
	u, _ := url.Parse(srv.URL)
	sess.Domain = u.Host
	// Use direct HTTPS URLs against test TLS server by injecting path rewrite on test transport
	rewriteClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			clone := req.Clone(req.Context())
			if strings.HasSuffix(clone.URL.Path, "/copilot_internal/v2/token") {
				clone.URL.Scheme = "https"
				clone.URL.Host = u.Host
				clone.URL.Path = "/copilot_internal/v2/token"
			}
			return srv.Client().Transport.RoundTrip(clone)
		}),
	}
	p2, err := PollDeviceCode(context.Background(), rewriteClient, spec, sess)
	if err != nil || p2.Status != "completed" || p2.Credentials == nil {
		t.Fatalf("poll 2 got %+v err=%v", p2, err)
	}
	if p2.Credentials.AccessToken != "copilot_ephemeral_jwt" || p2.Credentials.RefreshToken != "ghu_long_lived_token" {
		t.Fatalf("unexpected Copilot creds: %+v", p2.Credentials)
	}
}

type memStore struct {
	mu    sync.Mutex
	creds Credentials
	saves int
}

func (m *memStore) Load(context.Context) (*Credentials, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.creds
	return &c, nil
}

func (m *memStore) Save(_ context.Context, creds Credentials) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.creds = creds
	m.saves++
	return nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSingleFlightAutoRefreshAndHeaderInjection(t *testing.T) {
	var refreshCalls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refreshCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "fresh_anth_token",
			"refresh_token": "fresh_anth_refresh",
			"expires_in":    7200,
		})
	}))
	defer srv.Close()

	// Route https://api.anthropic.com/v1/oauth/token to test TLS server.
	u, _ := url.Parse(srv.URL)
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			clone := req.Clone(req.Context())
			clone.URL.Scheme = u.Scheme
			clone.URL.Host = u.Host
			return srv.Client().Transport.RoundTrip(clone)
		}),
	}
	store := &memStore{
		creds: Credentials{
			ProviderID:   "anthropic",
			AuthMode:     AuthOAuthPKCE,
			AccessToken:  "stale_token",
			RefreshToken: "old_refresh",
			ExpiresAt:    time.Now().UTC().Add(-10 * time.Second),
		},
	}

	injector := NewAuthInjector("anthropic", store, client)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://api.anthropic.com/v1/messages", nil)
			req.Header.Set("x-api-key", "oauth-managed")
			if err := injector(req); err != nil {
				errs <- err
				return
			}
			if req.Header.Get("x-api-key") != "" {
				errs <- context.DeadlineExceeded
				return
			}
			if req.Header.Get("Authorization") != "Bearer fresh_anth_token" {
				errs <- context.Canceled
				return
			}
			if !strings.Contains(req.Header.Get("anthropic-beta"), "oauth-2025-04-20") {
				errs <- context.Canceled
				return
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent inject error: %v", err)
	}
	if refreshCalls.Load() != 1 {
		t.Fatalf("expected single-flight refresh (1 call), got %d", refreshCalls.Load())
	}
	if store.saves != 1 || store.creds.RefreshToken != "fresh_anth_refresh" {
		t.Fatalf("unexpected persisted refresh state: saves=%d creds=%+v", store.saves, store.creds)
	}
}

func TestOIDCDiscoveryRejectsForeignHost(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token_endpoint": "https://evil.example.com/oauth2/token",
		})
	}))
	defer srv.Close()

	if _, err := discoverOIDCTokenURL(context.Background(), srv.Client(), srv.URL, "x.ai", true); err == nil {
		t.Fatal("expected foreign OIDC token_endpoint host to be rejected")
	}
}

func TestCustomClientIDPersistedAndUsedOnRefresh(t *testing.T) {
	var mu sync.Mutex
	var seenRefreshClientIDs []string
	var refreshSeq atomic.Int32

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/token":
			_ = r.ParseForm()
			gt := r.FormValue("grant_type")
			cid := r.FormValue("client_id")
			switch gt {
			case "authorization_code":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  "pkce-acc-1",
					"refresh_token": "pkce-ref-1",
					"expires_in":    3600,
				})
			case "urn:ietf:params:oauth:grant-type:device_code":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  "dev-acc-1",
					"refresh_token": "dev-ref-1",
					"expires_in":    3600,
				})
			case "refresh_token":
				mu.Lock()
				seenRefreshClientIDs = append(seenRefreshClientIDs, cid)
				mu.Unlock()
				n := refreshSeq.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  "refreshed-acc-" + string(rune('0'+n)),
					"refresh_token": "refreshed-ref-" + string(rune('0'+n)),
					"expires_in":    3600,
				})
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		case "/device/code":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code":      "dc-1",
				"user_code":        "CODE-99",
				"verification_uri": "https://example.com/device",
				"interval":         5,
				"expires_in":       600,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. PKCE with custom ClientID survives first and second RefreshToken.
	pkceSpec, _ := Lookup("openai-codex")
	pk := *pkceSpec.PKCE
	pk.TokenURL = srv.URL + "/oauth/token"
	pkceSpec.PKCE = &pk

	sess, err := StartPKCE(pkceSpec, StartOptions{ClientID: "custom-pkce-client-99"})
	if err != nil {
		t.Fatal(err)
	}
	creds, err := ExchangePKCE(context.Background(), srv.Client(), pkceSpec, sess, "http://localhost:1455/auth/callback?code=c1&state="+sess.State)
	if err != nil {
		t.Fatalf("ExchangePKCE: %v", err)
	}
	if creds.Extra["client_id"] != "custom-pkce-client-99" {
		t.Fatalf("expected custom client_id in Extra, got %+v", creds.Extra)
	}
	ref1, err := RefreshToken(context.Background(), srv.Client(), pkceSpec, *creds)
	if err != nil {
		t.Fatalf("first RefreshToken: %v", err)
	}
	if ref1.Extra["client_id"] != "custom-pkce-client-99" {
		t.Fatalf("custom client_id lost after first refresh: %+v", ref1.Extra)
	}
	ref2, err := RefreshToken(context.Background(), srv.Client(), pkceSpec, *ref1)
	if err != nil {
		t.Fatalf("second RefreshToken: %v", err)
	}
	if ref2.Extra["client_id"] != "custom-pkce-client-99" {
		t.Fatalf("custom client_id lost after second refresh: %+v", ref2.Extra)
	}

	// 2. Device-code with custom ClientID survives RefreshToken.
	devSpec, _ := Lookup("kimi-code-global")
	dev := *devSpec.Device
	dev.DeviceCodeURL = srv.URL + "/device/code"
	dev.TokenURL = srv.URL + "/oauth/token"
	devSpec.Device = &dev

	devSess, err := StartDeviceCode(context.Background(), srv.Client(), devSpec, StartOptions{ClientID: "custom-device-client-77"})
	if err != nil {
		t.Fatal(err)
	}
	pollRes, err := PollDeviceCode(context.Background(), srv.Client(), devSpec, devSess)
	if err != nil || pollRes.Status != "completed" || pollRes.Credentials == nil {
		t.Fatalf("PollDeviceCode got %+v err=%v", pollRes, err)
	}
	if pollRes.Credentials.Extra["client_id"] != "custom-device-client-77" {
		t.Fatalf("expected custom device client_id in Extra, got %+v", pollRes.Credentials.Extra)
	}
	devRef, err := RefreshToken(context.Background(), srv.Client(), devSpec, *pollRes.Credentials)
	if err != nil {
		t.Fatalf("device RefreshToken: %v", err)
	}
	if devRef.Extra["client_id"] != "custom-device-client-77" {
		t.Fatalf("custom device client_id lost after refresh: %+v", devRef.Extra)
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{"custom-pkce-client-99", "custom-pkce-client-99", "custom-device-client-77"}
	if len(seenRefreshClientIDs) != len(want) {
		t.Fatalf("refresh client_ids = %v, want %v", seenRefreshClientIDs, want)
	}
	for i := range want {
		if seenRefreshClientIDs[i] != want[i] {
			t.Fatalf("refresh[%d] client_id = %q, want %q", i, seenRefreshClientIDs[i], want[i])
		}
	}
}
