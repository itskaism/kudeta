// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/llmauth"
)

type oauthTestRT func(*http.Request) (*http.Response, error)

func (f oauthTestRT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLLMProvidersCatalogRoute(t *testing.T) {
	_, s := newTestServer(t)
	rec := httptest.NewRecorder()
	s.pgListLLMProviders(rec, httptest.NewRequest(http.MethodGet, "/api/llm/providers", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/llm/providers status=%d body=%s", rec.Code, rec.Body)
	}
	var resp struct {
		Providers []struct {
			ID       string `json:"id"`
			AuthMode string `json:"auth_mode"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Providers) < 70 {
		t.Fatalf("expected >=70 providers, got %d", len(resp.Providers))
	}
	found := map[string]string{}
	for _, p := range resp.Providers {
		found[p.ID] = p.AuthMode
	}
	if found["anthropic"] != "oauth_pkce" || found["github-copilot"] != "device_code" || found["deepseek"] != "api_key" || found["ollama"] != "local" {
		t.Fatalf("unexpected provider auth modes: %+v", found)
	}
}

func TestLLMOAuthPKCEStartCompleteRefreshDisconnect(t *testing.T) {
	m, s := newTestServer(t)
	var refreshCount atomic.Int32
	oauthSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch body["grant_type"] {
		case "authorization_code":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "anth-oauth-access-1",
				"refresh_token": "anth-oauth-refresh-1",
				"expires_in":    3600,
				"account": map[string]any{
					"uuid":          "acct-1",
					"email_address": "tester@example.com",
				},
			})
		case "refresh_token":
			refreshCount.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "anth-oauth-access-2",
				"refresh_token": "anth-oauth-refresh-2",
				"expires_in":    7200,
			})
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer oauthSrv.Close()

	u, _ := url.Parse(oauthSrv.URL)
	s.oauthHTTPClient = &http.Client{
		Transport: oauthTestRT(func(req *http.Request) (*http.Response, error) {
			clone := req.Clone(req.Context())
			clone.URL.Scheme = u.Scheme
			clone.URL.Host = u.Host
			return oauthSrv.Client().Transport.RoundTrip(clone)
		}),
	}

	// 1. Start PKCE session
	startRec := httptest.NewRecorder()
	s.pgStartLLMOAuth(startRec, httptest.NewRequest(http.MethodPost, "/api/llm/oauth/start",
		strings.NewReader(`{"provider_id":"anthropic","profile_name":"Anthropic OAuth Smoke"}`)))
	if startRec.Code != http.StatusOK {
		t.Fatalf("start status=%d body=%s", startRec.Code, startRec.Body)
	}
	var started struct {
		SessionID    string `json:"session_id"`
		AuthorizeURL string `json:"authorize_url"`
		AuthMode     string `json:"auth_mode"`
	}
	if err := json.Unmarshal(startRec.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	if started.SessionID == "" || started.AuthMode != "oauth_pkce" || !strings.Contains(started.AuthorizeURL, "code_challenge=") {
		t.Fatalf("unexpected start response: %+v", started)
	}
	authURL, _ := url.Parse(started.AuthorizeURL)
	state := authURL.Query().Get("state")

	// 2. Complete PKCE session
	completeBody := fmt.Sprintf(`{"session_id":%q,"code":%q}`, started.SessionID, "code_xyz#"+state)
	compRec := httptest.NewRecorder()
	s.pgCompleteLLMOAuth(compRec, httptest.NewRequest(http.MethodPost, "/api/llm/oauth/complete", strings.NewReader(completeBody)))
	if compRec.Code != http.StatusOK {
		t.Fatalf("complete status=%d body=%s", compRec.Code, compRec.Body)
	}
	rawComp := compRec.Body.String()
	if strings.Contains(rawComp, "anth-oauth-access-1") || strings.Contains(rawComp, "anth-oauth-refresh-1") {
		t.Fatal("raw OAuth tokens leaked in HTTP response")
	}
	var completed struct {
		Status  string        `json:"status"`
		Profile LLMProfileDTO `json:"profile"`
	}
	if err := json.Unmarshal(compRec.Body.Bytes(), &completed); err != nil {
		t.Fatal(err)
	}
	profID, err := strconv.ParseInt(completed.Profile.ID, 10, 64)
	if err != nil || profID <= 0 {
		t.Fatalf("expected positive string profile id, got %q", completed.Profile.ID)
	}
	t.Cleanup(func() {
		_ = m.pg.DeleteLLMOAuthAccount(context.Background(), profID)
		_ = m.pg.DeleteProfile(profID)
	})
	if completed.Profile.OAuthProvider != "anthropic" || completed.Profile.OAuthEmail != "tester@example.com" || !completed.Profile.OAuthRefreshable || completed.Profile.OAuthExpiresAt == "" {
		t.Fatalf("unexpected completed profile DTO: %+v", completed.Profile)
	}

	// Replay of consumed session must fail with 404.
	replayRec := httptest.NewRecorder()
	s.pgCompleteLLMOAuth(replayRec, httptest.NewRequest(http.MethodPost, "/api/llm/oauth/complete", strings.NewReader(completeBody)))
	if replayRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on session replay, got %d", replayRec.Code)
	}

	// loadProfileConfig must succeed with AuthInjector attached even without static APIKey.
	cfg, ok := s.loadProfileConfig(profID)
	if !ok || cfg.AuthInjector == nil {
		t.Fatalf("loadProfileConfig failed for OAuth profile: ok=%v injector=%v", ok, cfg.AuthInjector != nil)
	}

	// 3. Manual refresh rotates tokens cleanly.
	refReq := httptest.NewRequest(http.MethodPost, "/api/llm/oauth/refresh", nil)
	refReq.SetPathValue("id", completed.Profile.ID)
	refRec := httptest.NewRecorder()
	s.pgRefreshLLMOAuth(refRec, refReq)
	if refRec.Code != http.StatusOK {
		t.Fatalf("refresh status=%d body=%s", refRec.Code, refRec.Body)
	}
	if refreshCount.Load() != 1 {
		t.Fatalf("expected 1 refresh call, got %d", refreshCount.Load())
	}
	acc, err := m.pg.GetLLMOAuthAccount(context.Background(), profID)
	if err != nil || acc == nil || acc.AccessToken != "anth-oauth-access-2" {
		t.Fatalf("refreshed token not persisted: %+v err=%v", acc, err)
	}

	// 4. Disconnect wipes credentials.
	delReq := httptest.NewRequest(http.MethodDelete, "/api/llm/oauth/disconnect", nil)
	delReq.SetPathValue("id", completed.Profile.ID)
	delRec := httptest.NewRecorder()
	s.pgDisconnectLLMOAuth(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("disconnect status=%d body=%s", delRec.Code, delRec.Body)
	}
	after, err := m.pg.GetLLMOAuthAccount(context.Background(), profID)
	if err != nil || after != nil {
		t.Fatalf("expected nil OAuth account after disconnect, got %+v err=%v", after, err)
	}
}

func TestLLMOAuthDeviceCodePollLifecycle(t *testing.T) {
	m, s := newTestServer(t)
	var polls atomic.Int32
	devSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/oauth/device_authorization":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code":      "kimi-dev-1",
				"user_code":        "KIMI-4242",
				"verification_uri": "https://auth.kimi.ai/verify",
				"interval":         5,
				"expires_in":       600,
			})
		case "/api/oauth/token":
			if polls.Add(1) == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "kimi-access-1",
				"refresh_token": "kimi-refresh-1",
				"expires_in":    3600,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer devSrv.Close()

	u, _ := url.Parse(devSrv.URL)
	s.oauthHTTPClient = &http.Client{
		Transport: oauthTestRT(func(req *http.Request) (*http.Response, error) {
			clone := req.Clone(req.Context())
			clone.URL.Scheme = u.Scheme
			clone.URL.Host = u.Host
			return devSrv.Client().Transport.RoundTrip(clone)
		}),
	}

	startRec := httptest.NewRecorder()
	s.pgStartLLMOAuth(startRec, httptest.NewRequest(http.MethodPost, "/api/llm/oauth/start",
		strings.NewReader(`{"provider_id":"kimi-code-global","profile_name":"Kimi Device Smoke"}`)))
	if startRec.Code != http.StatusOK {
		t.Fatalf("device start status=%d body=%s", startRec.Code, startRec.Body)
	}
	var started struct {
		SessionID string `json:"session_id"`
		UserCode  string `json:"user_code"`
	}
	_ = json.Unmarshal(startRec.Body.Bytes(), &started)
	if started.UserCode != "KIMI-4242" {
		t.Fatalf("unexpected user_code: %+v", started)
	}

	// Poll 1 -> pending
	p1 := httptest.NewRecorder()
	s.pgPollLLMOAuth(p1, httptest.NewRequest(http.MethodPost, "/api/llm/oauth/poll",
		strings.NewReader(fmt.Sprintf(`{"session_id":%q}`, started.SessionID))))
	if p1.Code != http.StatusOK || !strings.Contains(p1.Body.String(), `"pending"`) {
		t.Fatalf("poll 1 status=%d body=%s", p1.Code, p1.Body)
	}

	// Poll 2 -> completed
	p2 := httptest.NewRecorder()
	s.pgPollLLMOAuth(p2, httptest.NewRequest(http.MethodPost, "/api/llm/oauth/poll",
		strings.NewReader(fmt.Sprintf(`{"session_id":%q}`, started.SessionID))))
	if p2.Code != http.StatusOK {
		t.Fatalf("poll 2 status=%d body=%s", p2.Code, p2.Body)
	}
	var done struct {
		Status  string        `json:"status"`
		Profile LLMProfileDTO `json:"profile"`
	}
	if err := json.Unmarshal(p2.Body.Bytes(), &done); err != nil {
		t.Fatal(err)
	}
	doneID, err := strconv.ParseInt(done.Profile.ID, 10, 64)
	if err != nil || doneID <= 0 {
		t.Fatalf("expected positive string profile id, got %q", done.Profile.ID)
	}
	t.Cleanup(func() {
		_ = m.pg.DeleteLLMOAuthAccount(context.Background(), doneID)
		_ = m.pg.DeleteProfile(doneID)
	})
	if done.Status != "completed" || done.Profile.OAuthProvider != "kimi-code-global" {
		t.Fatalf("unexpected device completion: %+v", done)
	}
}

func TestLLMOAuthLoopbackAutoCallbackAndSingleConsume(t *testing.T) {
	m, s := newTestServer(t)
	var tokenExchanges atomic.Int32
	oauthSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := tokenExchanges.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  fmt.Sprintf("lb-access-%d", n),
			"refresh_token": fmt.Sprintf("lb-refresh-%d", n),
			"expires_in":    3600,
			"account": map[string]any{
				"uuid":          fmt.Sprintf("lb-acct-%d", n),
				"email_address": fmt.Sprintf("lb%d@example.com", n),
			},
		})
	}))
	defer oauthSrv.Close()

	u, _ := url.Parse(oauthSrv.URL)
	s.oauthHTTPClient = &http.Client{
		Transport: oauthTestRT(func(req *http.Request) (*http.Response, error) {
			clone := req.Clone(req.Context())
			clone.URL.Scheme = u.Scheme
			clone.URL.Host = u.Host
			return oauthSrv.Client().Transport.RoundTrip(clone)
		}),
	}

	// Reserve a free loopback port, then release it for StartPKCE auto-callback.
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	freeAddr := probe.Addr().String()
	_ = probe.Close()

	redirectURI := "http://" + freeAddr + "/auth/callback"
	startBody := fmt.Sprintf(`{"provider_id":"anthropic","profile_name":"Loopback Auto Smoke","redirect_uri":%q}`, redirectURI)
	startRec := httptest.NewRecorder()
	s.pgStartLLMOAuth(startRec, httptest.NewRequest(http.MethodPost, "/api/llm/oauth/start", strings.NewReader(startBody)))
	if startRec.Code != http.StatusOK {
		t.Fatalf("start status=%d body=%s", startRec.Code, startRec.Body)
	}
	var started struct {
		SessionID    string `json:"session_id"`
		AuthorizeURL string `json:"authorize_url"`
		AutoCallback bool   `json:"auto_callback"`
		CallbackURL  string `json:"callback_url"`
	}
	if err := json.Unmarshal(startRec.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	if !started.AutoCallback || started.CallbackURL == "" {
		t.Fatalf("expected active loopback auto_callback, got %+v", started)
	}
	authURL, _ := url.Parse(started.AuthorizeURL)
	state := authURL.Query().Get("state")

	// Poll before callback -> pending.
	poll1 := httptest.NewRecorder()
	s.pgPollLLMOAuth(poll1, httptest.NewRequest(http.MethodPost, "/api/llm/oauth/poll",
		strings.NewReader(fmt.Sprintf(`{"session_id":%q}`, started.SessionID))))
	if poll1.Code != http.StatusOK || !strings.Contains(poll1.Body.String(), `"pending"`) {
		t.Fatalf("poll before callback status=%d body=%s", poll1.Code, poll1.Body)
	}

	// Simulate browser redirect hitting the loopback listener.
	cbResp, err := http.Get(started.CallbackURL + "?code=auto_code_1&state=" + url.QueryEscape(state))
	if err != nil {
		t.Fatalf("GET loopback callback: %v", err)
	}
	cbBody, _ := io.ReadAll(cbResp.Body)
	_ = cbResp.Body.Close()
	if cbResp.StatusCode != http.StatusOK || cbResp.Header.Get("Content-Security-Policy") != "default-src 'none'" {
		t.Fatalf("unexpected callback HTTP response status=%d csp=%q body=%s",
			cbResp.StatusCode, cbResp.Header.Get("Content-Security-Policy"), cbBody)
	}

	// Poll until loopback exchange completes.
	var completed struct {
		Status  string        `json:"status"`
		Profile LLMProfileDTO `json:"profile"`
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		pollRec := httptest.NewRecorder()
		s.pgPollLLMOAuth(pollRec, httptest.NewRequest(http.MethodPost, "/api/llm/oauth/poll",
			strings.NewReader(fmt.Sprintf(`{"session_id":%q}`, started.SessionID))))
		if pollRec.Code != http.StatusOK {
			t.Fatalf("poll status=%d body=%s", pollRec.Code, pollRec.Body)
		}
		if err := json.Unmarshal(pollRec.Body.Bytes(), &completed); err != nil {
			t.Fatal(err)
		}
		if completed.Status == "completed" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if completed.Status != "completed" || completed.Profile.OAuthEmail != "lb1@example.com" {
		t.Fatalf("expected completed loopback profile, got %+v", completed)
	}
	profID, _ := strconv.ParseInt(completed.Profile.ID, 10, 64)
	t.Cleanup(func() {
		_ = m.pg.DeleteLLMOAuthAccount(context.Background(), profID)
		_ = m.pg.DeleteProfile(profID)
	})

	// Manual complete after loopback completion must fail cleanly (no double-complete).
	manualAfter := httptest.NewRecorder()
	s.pgCompleteLLMOAuth(manualAfter, httptest.NewRequest(http.MethodPost, "/api/llm/oauth/complete",
		strings.NewReader(fmt.Sprintf(`{"session_id":%q,"code":"auto_code_1#%s"}`, started.SessionID, state))))
	if manualAfter.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on manual complete after loopback completion, got %d (%s)", manualAfter.Code, manualAfter.Body)
	}
	if tokenExchanges.Load() != 1 {
		t.Fatalf("expected single token exchange, got %d", tokenExchanges.Load())
	}

	// Busy-port fallback: when port is occupied, StartPKCE succeeds with auto_callback=false
	// and manual /api/llm/oauth/complete works normally.
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()

	fbStart := httptest.NewRecorder()
	fbBody := fmt.Sprintf(`{"provider_id":"anthropic","profile_name":"Loopback Fallback Smoke","redirect_uri":"http://%s/auth/callback"}`, occupied.Addr().String())
	s.pgStartLLMOAuth(fbStart, httptest.NewRequest(http.MethodPost, "/api/llm/oauth/start", strings.NewReader(fbBody)))
	if fbStart.Code != http.StatusOK {
		t.Fatalf("fallback start status=%d body=%s", fbStart.Code, fbStart.Body)
	}
	var fbStarted struct {
		SessionID    string `json:"session_id"`
		AuthorizeURL string `json:"authorize_url"`
		AutoCallback bool   `json:"auto_callback"`
	}
	_ = json.Unmarshal(fbStart.Body.Bytes(), &fbStarted)
	if fbStarted.AutoCallback {
		t.Fatal("expected auto_callback=false when loopback port is busy")
	}
	fbAuthURL, _ := url.Parse(fbStarted.AuthorizeURL)
	fbComp := httptest.NewRecorder()
	s.pgCompleteLLMOAuth(fbComp, httptest.NewRequest(http.MethodPost, "/api/llm/oauth/complete",
		strings.NewReader(fmt.Sprintf(`{"session_id":%q,"code":"manual_code#%s"}`, fbStarted.SessionID, fbAuthURL.Query().Get("state")))))
	if fbComp.Code != http.StatusOK {
		t.Fatalf("fallback manual complete status=%d body=%s", fbComp.Code, fbComp.Body)
	}
	var fbDone struct {
		Profile LLMProfileDTO `json:"profile"`
	}
	_ = json.Unmarshal(fbComp.Body.Bytes(), &fbDone)
	if fbID, err := strconv.ParseInt(fbDone.Profile.ID, 10, 64); err == nil && fbID > 0 {
		t.Cleanup(func() {
			_ = m.pg.DeleteLLMOAuthAccount(context.Background(), fbID)
			_ = m.pg.DeleteProfile(fbID)
		})
	}
}

func TestLLMOAuthMultiAccountPoolRoutesAndStickyFailover(t *testing.T) {
	m, s := newTestServer(t)
	var seq atomic.Int32
	oauthSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := seq.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  fmt.Sprintf("pool-secret-access-%d", n),
			"refresh_token": fmt.Sprintf("pool-secret-refresh-%d", n),
			"expires_in":    3600,
			"account": map[string]any{
				"uuid":          fmt.Sprintf("acct-%d", n),
				"email_address": fmt.Sprintf("acct%d@example.com", n),
			},
		})
	}))
	defer oauthSrv.Close()

	u, _ := url.Parse(oauthSrv.URL)
	s.oauthHTTPClient = &http.Client{
		Transport: oauthTestRT(func(req *http.Request) (*http.Response, error) {
			clone := req.Clone(req.Context())
			clone.URL.Scheme = u.Scheme
			clone.URL.Host = u.Host
			return oauthSrv.Client().Transport.RoundTrip(clone)
		}),
	}

	completePKCE := func(startPayload string) (string, string) {
		t.Helper()
		stRec := httptest.NewRecorder()
		s.pgStartLLMOAuth(stRec, httptest.NewRequest(http.MethodPost, "/api/llm/oauth/start", strings.NewReader(startPayload)))
		if stRec.Code != http.StatusOK {
			t.Fatalf("start status=%d body=%s", stRec.Code, stRec.Body)
		}
		var st struct {
			SessionID    string `json:"session_id"`
			AuthorizeURL string `json:"authorize_url"`
		}
		_ = json.Unmarshal(stRec.Body.Bytes(), &st)
		au, _ := url.Parse(st.AuthorizeURL)
		compRec := httptest.NewRecorder()
		s.pgCompleteLLMOAuth(compRec, httptest.NewRequest(http.MethodPost, "/api/llm/oauth/complete",
			strings.NewReader(fmt.Sprintf(`{"session_id":%q,"code":"c#%s"}`, st.SessionID, au.Query().Get("state")))))
		if compRec.Code != http.StatusOK {
			t.Fatalf("complete status=%d body=%s", compRec.Code, compRec.Body)
		}
		var out struct {
			Profile       LLMProfileDTO `json:"profile"`
			PoolAccountID string        `json:"pool_account_id"`
		}
		_ = json.Unmarshal(compRec.Body.Bytes(), &out)
		return out.Profile.ID, out.PoolAccountID
	}

	// 1. Connect primary account.
	profIDStr, _ := completePKCE(`{"provider_id":"anthropic","profile_name":"Multi Pool Profile"}`)
	profID, _ := strconv.ParseInt(profIDStr, 10, 64)
	t.Cleanup(func() {
		_ = m.pg.DeleteLLMOAuthAccount(context.Background(), profID)
		_ = m.pg.DeleteProfile(profID)
	})

	// 2. Append a second account into the same profile's pool (add_to_pool=true).
	_, poolAccID := completePKCE(fmt.Sprintf(`{"provider_id":"anthropic","profile_id":%q,"add_to_pool":true}`, profIDStr))
	if !strings.HasPrefix(poolAccID, "pool:") {
		t.Fatalf("expected pool:<id>, got %q", poolAccID)
	}

	// 3. List accounts: returns 2 non-secret accounts (primary + secondary).
	listReq := httptest.NewRequest(http.MethodGet, "/api/llm/oauth/"+profIDStr+"/accounts", nil)
	listReq.SetPathValue("id", profIDStr)
	listRec := httptest.NewRecorder()
	s.pgListLLMOAuthAccounts(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list accounts status=%d body=%s", listRec.Code, listRec.Body)
	}
	if strings.Contains(listRec.Body.String(), "pool-secret-") {
		t.Fatal("raw OAuth tokens leaked in /accounts response")
	}
	var listed struct {
		Accounts []struct {
			ID         string `json:"id"`
			Email      string `json:"email"`
			IsPrimary  bool   `json:"is_primary"`
			OnCooldown bool   `json:"on_cooldown"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Accounts) != 2 || !listed.Accounts[0].IsPrimary || listed.Accounts[0].Email != "acct1@example.com" || listed.Accounts[1].Email != "acct2@example.com" {
		t.Fatalf("unexpected listed accounts: %+v", listed.Accounts)
	}

	// 4. Injector pins session to primary and seamlessly fails over to secondary on 429 cooldown.
	cfg, ok := s.loadProfileConfig(profID)
	if !ok || cfg.AuthInjector == nil || cfg.TransportWrapper == nil || cfg.ProfileID != profID {
		t.Fatalf("expected OAuth pool AuthInjector, TransportWrapper, and ProfileID=%d on profile config (ok=%v id=%d inj=%v wrap=%v)",
			profID, ok, cfg.ProfileID, cfg.AuthInjector != nil, cfg.TransportWrapper != nil)
	}
	reqCtx := transcript.WithSessionID(context.Background(), "exp42-worker-1")
	req1, _ := http.NewRequestWithContext(reqCtx, http.MethodPost, "https://api.anthropic.com/v1/messages", nil)
	if err := cfg.AuthInjector(req1); err != nil {
		t.Fatal(err)
	}
	if got := req1.Header.Get("Authorization"); got != "Bearer pool-secret-access-1" {
		t.Fatalf("expected primary token first, got %q", got)
	}
	pool := s.oauthSessionsStore().existingPool(profID)
	if pool == nil {
		t.Fatal("expected cached CredentialPool for profile")
	}
	pool.ReportRateLimit("primary", 5*time.Minute)

	req2, _ := http.NewRequestWithContext(reqCtx, http.MethodPost, "https://api.anthropic.com/v1/messages", nil)
	if err := cfg.AuthInjector(req2); err != nil {
		t.Fatal(err)
	}
	if got := req2.Header.Get("Authorization"); got != "Bearer pool-secret-access-2" {
		t.Fatalf("expected failover to secondary pool token, got %q", got)
	}

	// 5. Primary account cannot be deleted via pool endpoint; secondary can.
	delPrimaryReq := httptest.NewRequest(http.MethodDelete, "/api/llm/oauth/"+profIDStr+"/accounts/primary", nil)
	delPrimaryReq.SetPathValue("id", profIDStr)
	delPrimaryReq.SetPathValue("accountId", "primary")
	delPrimaryRec := httptest.NewRecorder()
	s.pgDeleteLLMOAuthPoolAccount(delPrimaryRec, delPrimaryReq)
	if delPrimaryRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when deleting primary via pool endpoint, got %d", delPrimaryRec.Code)
	}

	delSecReq := httptest.NewRequest(http.MethodDelete, "/api/llm/oauth/"+profIDStr+"/accounts/"+poolAccID, nil)
	delSecReq.SetPathValue("id", profIDStr)
	delSecReq.SetPathValue("accountId", poolAccID)
	delSecRec := httptest.NewRecorder()
	s.pgDeleteLLMOAuthPoolAccount(delSecRec, delSecReq)
	if delSecRec.Code != http.StatusOK {
		t.Fatalf("delete secondary status=%d body=%s", delSecRec.Code, delSecRec.Body)
	}

	// Only primary remains.
	listRec2 := httptest.NewRecorder()
	s.pgListLLMOAuthAccounts(listRec2, listReq)
	_ = json.Unmarshal(listRec2.Body.Bytes(), &listed)
	if len(listed.Accounts) != 1 || !listed.Accounts[0].IsPrimary {
		t.Fatalf("expected only primary remaining after delete, got %+v", listed.Accounts)
	}
}

func TestLLMOAuthDockerLoopbackDetectionUnit(t *testing.T) {
	orig := oauthInDocker
	t.Cleanup(func() { oauthInDocker = orig })

	req := httptest.NewRequest(http.MethodPost, "http://localhost:8787/api/llm/oauth/start", nil)
	oauthInDocker = func() bool { return false }
	if oauthDockerLoopbackBlocked(req, "127.0.0.1:1455") {
		t.Fatal("expected loopback allowed outside Docker")
	}

	oauthInDocker = func() bool { return true }
	t.Setenv("KUDETA_OAUTH_ALLOW_LOOPBACK", "")
	if !oauthDockerLoopbackBlocked(req, "127.0.0.1:1455") {
		t.Fatal("expected different loopback port blocked inside Docker")
	}
	if oauthDockerLoopbackBlocked(req, "127.0.0.1:8787") {
		t.Fatal("expected matching published server port not blocked")
	}

	t.Setenv("KUDETA_OAUTH_ALLOW_LOOPBACK", "1")
	if oauthDockerLoopbackBlocked(req, "127.0.0.1:1455") {
		t.Fatal("expected KUDETA_OAUTH_ALLOW_LOOPBACK=1 override to allow loopback in Docker")
	}
}

func TestLLMOAuthDockerLoopbackUnreachableRoute(t *testing.T) {
	_, s := newTestServer(t)
	orig := oauthInDocker
	t.Cleanup(func() { oauthInDocker = orig })
	oauthInDocker = func() bool { return true }
	t.Setenv("KUDETA_OAUTH_ALLOW_LOOPBACK", "")

	// Reserve a free port, release it, and verify Docker mode does NOT bind it.
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	freeAddr := probe.Addr().String()
	_ = probe.Close()

	body := fmt.Sprintf(`{"provider_id":"openai-codex","profile_name":"Codex Docker","redirect_uri":"http://%s/auth/callback"}`, freeAddr)
	req := httptest.NewRequest(http.MethodPost, "http://localhost:8787/api/llm/oauth/start", strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.pgStartLLMOAuth(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("start status=%d body=%s", rec.Code, rec.Body)
	}
	var started struct {
		SessionID              string `json:"session_id"`
		AutoCallback           bool   `json:"auto_callback"`
		AutoCallbackReason     string `json:"auto_callback_reason"`
		RecommendedAlternative string `json:"recommended_alternative"`
		CallbackURL            string `json:"callback_url"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	if started.AutoCallback {
		t.Fatalf("expected auto_callback=false in Docker mode, got %+v", started)
	}
	if started.AutoCallbackReason != "docker_loopback_unreachable" {
		t.Fatalf("expected auto_callback_reason=docker_loopback_unreachable, got %q", started.AutoCallbackReason)
	}
	if started.RecommendedAlternative != "openai-codex-device" {
		t.Fatalf("expected recommended_alternative=openai-codex-device, got %q", started.RecommendedAlternative)
	}
	if started.CallbackURL != "" {
		t.Fatalf("expected empty callback_url when loopback skipped, got %q", started.CallbackURL)
	}

	// Verify /api/llm/providers marks loopback_blocked and rewrites local bridge URLs for Docker.
	listReq := httptest.NewRequest(http.MethodGet, "http://localhost:8787/api/llm/providers", nil)
	listRec := httptest.NewRecorder()
	s.pgListLLMProviders(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list providers status=%d body=%s", listRec.Code, listRec.Body)
	}
	var catalogResp struct {
		InDocker  bool                         `json:"in_docker"`
		Providers []llmauth.PublicProviderInfo `json:"providers"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &catalogResp); err != nil {
		t.Fatal(err)
	}
	if !catalogResp.InDocker {
		t.Fatal("expected in_docker=true in Docker mode")
	}
	foundCodex, foundGateway := false, false
	for _, p := range catalogResp.Providers {
		if p.ID == "openai-codex" {
			foundCodex = true
			if !p.LoopbackBlocked || p.RecommendedAlternative != "openai-codex-device" {
				t.Fatalf("unexpected Docker codex metadata: %+v", p)
			}
		}
		if p.ID == "omp-auth-gateway" {
			foundGateway = true
			if p.BaseURL != "http://host.docker.internal:4000/v1" {
				t.Fatalf("expected Docker omp-auth-gateway base_url rewritten to host.docker.internal, got %q", p.BaseURL)
			}
		}
	}
	if !foundCodex || !foundGateway {
		t.Fatalf("missing expected providers in catalog: codex=%v gateway=%v", foundCodex, foundGateway)
	}
	// Confirm the loopback port was NOT bound by the container.
	ln, err := net.Listen("tcp", freeAddr)
	if err != nil {
		t.Fatalf("expected loopback port %s to stay unbound in Docker mode, got bind error: %v", freeAddr, err)
	}
	_ = ln.Close()
}

func TestOAuthRoutesRegistrationAdminGateAndBodyLimit(t *testing.T) {
	// Verify ServeMux registration of both new account routes alongside existing DELETE route.
	s := &Server{
		m:      &Manager{},
		jwtKey: []byte("0123456789abcdef0123456789abcdef"),
	}
	h := s.Handler()

	// Unauthenticated requests to new OAuth account routes must be rejected with 401.
	for _, path := range []string{
		"/api/llm/oauth/1/accounts/pool:2/refresh",
		"/api/llm/oauth/1/accounts/pool:2/clear-cooldown",
	} {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		if !adminOnlyRequest(req) {
			t.Fatalf("expected %s to be admin-only", path)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("POST %s without auth status=%d, want 401", path, rec.Code)
		}
	}

	// Non-admin operator tokens must not pass adminOnlyRequest for the new routes.
	opReq := httptest.NewRequest(http.MethodPost, "/api/llm/oauth/1/accounts/primary/refresh", nil)
	if !adminOnlyRequest(opReq) {
		t.Fatal("expected primary account refresh route to require admin role")
	}

	// Verify account ID normalization rejects invalid values cleanly.
	if got, err := normalizeOAuthPoolAccountID("primary"); err != nil || got != "primary" {
		t.Fatalf("normalize primary got=%q err=%v", got, err)
	}
	if got, err := normalizeOAuthPoolAccountID("pool:42"); err != nil || got != "pool:42" {
		t.Fatalf("normalize pool:42 got=%q err=%v", got, err)
	}
	if got, err := normalizeOAuthPoolAccountID("42"); err != nil || got != "pool:42" {
		t.Fatalf("normalize 42 got=%q err=%v", got, err)
	}
	for _, bad := range []string{"", "pool:0", "pool:-1", "invalid"} {
		if got, err := normalizeOAuthPoolAccountID(bad); err == nil {
			t.Fatalf("expected error for %q, got %q", bad, got)
		}
	}

	// Verify 1 MiB body limit rejects oversized JSON payloads on OAuth endpoints.
	oversized := `{"provider_id":"anthropic","profile_name":"` + strings.Repeat("a", maxOAuthRequestBytes+1024) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/llm/oauth/start", strings.NewReader(oversized))
	rec := httptest.NewRecorder()
	var dst map[string]any
	if ok := decodeOAuthJSON(rec, req, &dst); ok {
		t.Fatal("expected decodeOAuthJSON to reject payload exceeding 1 MiB")
	}
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized decode status=%d, want 413", rec.Code)
	}

	// Verify pgOAuthPoolStore satisfies PoolCooldownStore and treats primary as a clean no-op.
	store := &pgOAuthPoolStore{profileID: 1}
	now := time.Now().UTC().Add(time.Minute)
	if err := store.SaveCooldown(context.Background(), "primary", &now, "HTTP 429"); err != nil {
		t.Fatalf("SaveCooldown(primary) should succeed as no-op, got %v", err)
	}
}

type visionPoolTestStore struct {
	accounts []llmauth.PoolAccount
}

func (s *visionPoolTestStore) LoadPool(context.Context) ([]llmauth.PoolAccount, error) {
	out := make([]llmauth.PoolAccount, len(s.accounts))
	copy(out, s.accounts)
	return out, nil
}

func (s *visionPoolTestStore) SaveAccount(context.Context, string, llmauth.Credentials) error {
	return nil
}

func TestOAuthVisionClientPoolFailover(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var seenAuth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		mu.Lock()
		seenAuth = append(seenAuth, auth)
		mu.Unlock()
		if auth == "Bearer vision-tok-1" {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limit exceeded"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"claude-sonnet-4-5","content":[{"type":"text","text":"Account 2 vision OK"}]}`))
	}))
	defer srv.Close()

	store := &visionPoolTestStore{
		accounts: []llmauth.PoolAccount{
			{
				ID:        "primary",
				IsPrimary: true,
				Credentials: llmauth.Credentials{
					ProviderID:  "anthropic",
					AuthMode:    llmauth.AuthOAuthPKCE,
					AccessToken: "vision-tok-1",
					ExpiresAt:   now.Add(time.Hour),
				},
			},
			{
				ID:        "pool:2",
				IsPrimary: false,
				Credentials: llmauth.Credentials{
					ProviderID:  "anthropic",
					AuthMode:    llmauth.AuthOAuthPKCE,
					AccessToken: "vision-tok-2",
					ExpiresAt:   now.Add(time.Hour),
				},
			},
		},
	}
	pool := llmauth.NewCredentialPool("anthropic", store, nil)
	pool.SetClock(func() time.Time { return now })

	vc, err := agent.NewVisionClient(agent.Config{
		Format:           llm.FormatAnthropic,
		BaseURL:          srv.URL,
		Model:            "claude-sonnet-4-5",
		AuthInjector:     pool.AuthInjector(),
		TransportWrapper: pool.WrapTransport,
	})
	if err != nil {
		t.Fatalf("NewVisionClient: %v", err)
	}

	png := []byte{
		0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n',
		0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53, 0xde,
	}
	ctx := transcript.WithSessionID(context.Background(), "vision-pool-sess")
	res, err := vc.AnalyzeImage(ctx, agent.VisionRequest{Image: png, Prompt: "describe"})
	if err != nil {
		t.Fatalf("AnalyzeImage failover failed: %v", err)
	}
	if !strings.Contains(res.Text, "Account 2 vision OK") {
		t.Fatalf("unexpected vision response: %q", res.Text)
	}
	if !pool.IsCoolingDown("primary") {
		t.Fatal("expected primary account cooled down after vision 429")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seenAuth) != 2 || seenAuth[0] != "Bearer vision-tok-1" || seenAuth[1] != "Bearer vision-tok-2" {
		t.Fatalf("expected failover from vision-tok-1 to vision-tok-2, got %v", seenAuth)
	}
}

func TestOAuthPoolSecondaryRefreshClearCooldownPersistAndListModels(t *testing.T) {
	m, s := newTestServer(t)
	var seq atomic.Int32
	oauthSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		n := seq.Add(1)
		if body["grant_type"] == "refresh_token" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  fmt.Sprintf("refreshed-access-%d", n),
				"refresh_token": fmt.Sprintf("refreshed-refresh-%d", n),
				"expires_in":    7200,
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  fmt.Sprintf("init-access-%d", n),
			"refresh_token": fmt.Sprintf("init-refresh-%d", n),
			"expires_in":    3600,
			"account": map[string]any{
				"uuid":          fmt.Sprintf("acct-%d", n),
				"email_address": fmt.Sprintf("pool%d@example.com", n),
			},
		})
	}))
	defer oauthSrv.Close()

	u, _ := url.Parse(oauthSrv.URL)
	s.oauthHTTPClient = &http.Client{
		Transport: oauthTestRT(func(req *http.Request) (*http.Response, error) {
			clone := req.Clone(req.Context())
			clone.URL.Scheme = u.Scheme
			clone.URL.Host = u.Host
			return oauthSrv.Client().Transport.RoundTrip(clone)
		}),
	}

	completePKCE := func(payload string) (string, string) {
		t.Helper()
		stRec := httptest.NewRecorder()
		s.pgStartLLMOAuth(stRec, httptest.NewRequest(http.MethodPost, "/api/llm/oauth/start", strings.NewReader(payload)))
		if stRec.Code != http.StatusOK {
			t.Fatalf("start status=%d body=%s", stRec.Code, stRec.Body)
		}
		var st struct {
			SessionID    string `json:"session_id"`
			AuthorizeURL string `json:"authorize_url"`
		}
		_ = json.Unmarshal(stRec.Body.Bytes(), &st)
		au, _ := url.Parse(st.AuthorizeURL)
		compRec := httptest.NewRecorder()
		s.pgCompleteLLMOAuth(compRec, httptest.NewRequest(http.MethodPost, "/api/llm/oauth/complete",
			strings.NewReader(fmt.Sprintf(`{"session_id":%q,"code":"c#%s"}`, st.SessionID, au.Query().Get("state")))))
		if compRec.Code != http.StatusOK {
			t.Fatalf("complete status=%d body=%s", compRec.Code, compRec.Body)
		}
		var out struct {
			Profile       LLMProfileDTO `json:"profile"`
			PoolAccountID string        `json:"pool_account_id"`
		}
		_ = json.Unmarshal(compRec.Body.Bytes(), &out)
		return out.Profile.ID, out.PoolAccountID
	}

	profIDStr, _ := completePKCE(`{"provider_id":"anthropic","profile_name":"Secondary Ops Pool"}`)
	profID, _ := strconv.ParseInt(profIDStr, 10, 64)
	t.Cleanup(func() {
		_ = m.pg.DeleteLLMOAuthAccount(context.Background(), profID)
		_ = m.pg.DeleteProfile(profID)
	})
	_, poolAccID := completePKCE(fmt.Sprintf(`{"provider_id":"anthropic","profile_id":%q,"add_to_pool":true}`, profIDStr))
	poolRowID, err := parsePoolAccountID(poolAccID)
	if err != nil {
		t.Fatal(err)
	}

	// Ensure shared pool exists and persist a cooldown on the secondary account.
	pool, err := s.oauthPoolForProfile(context.Background(), m.pg, profID)
	if err != nil || pool == nil {
		t.Fatalf("oauthPoolForProfile pool=%v err=%v", pool, err)
	}
	pool.ReportRateLimitWithReason(poolAccID, 5*time.Minute, "HTTP 429 from upstream")

	row, err := m.pg.GetLLMOAuthPoolAccount(context.Background(), profID, poolRowID)
	if err != nil || row == nil || row.CooldownUntil == nil || row.LastError != "HTTP 429 from upstream" {
		t.Fatalf("expected persisted cooldown on secondary account, got %+v err=%v", row, err)
	}

	// Clear cooldown via HTTP route and confirm both memory and DB are cleared.
	clrReq := httptest.NewRequest(http.MethodPost, "/api/llm/oauth/"+profIDStr+"/accounts/"+poolAccID+"/clear-cooldown", nil)
	clrReq.SetPathValue("id", profIDStr)
	clrReq.SetPathValue("accountID", poolAccID)
	clrRec := httptest.NewRecorder()
	s.pgClearLLMOAuthAccountCooldown(clrRec, clrReq)
	if clrRec.Code != http.StatusOK {
		t.Fatalf("clear-cooldown status=%d body=%s", clrRec.Code, clrRec.Body)
	}
	if pool.IsCoolingDown(poolAccID) {
		t.Fatal("expected cooldown cleared in memory")
	}
	rowAfterClear, err := m.pg.GetLLMOAuthPoolAccount(context.Background(), profID, poolRowID)
	if err != nil || rowAfterClear == nil || rowAfterClear.CooldownUntil != nil || rowAfterClear.LastError != "" {
		t.Fatalf("expected persisted cooldown cleared in DB, got %+v err=%v", rowAfterClear, err)
	}

	// Refresh secondary account via HTTP route and confirm only secondary rotated.
	refReq := httptest.NewRequest(http.MethodPost, "/api/llm/oauth/"+profIDStr+"/accounts/"+poolAccID+"/refresh", nil)
	refReq.SetPathValue("id", profIDStr)
	refReq.SetPathValue("accountID", poolAccID)
	refRec := httptest.NewRecorder()
	s.pgRefreshLLMOAuthAccount(refRec, refReq)
	if refRec.Code != http.StatusOK {
		t.Fatalf("secondary refresh status=%d body=%s", refRec.Code, refRec.Body)
	}
	rowAfterRefresh, err := m.pg.GetLLMOAuthPoolAccount(context.Background(), profID, poolRowID)
	if err != nil || rowAfterRefresh == nil || !strings.HasPrefix(rowAfterRefresh.AccessToken, "refreshed-access-") {
		t.Fatalf("expected secondary token refreshed, got %+v err=%v", rowAfterRefresh, err)
	}
	primRow, err := m.pg.GetLLMOAuthAccount(context.Background(), profID)
	if err != nil || primRow == nil || !strings.HasPrefix(primRow.AccessToken, "init-access-") {
		t.Fatalf("expected primary token untouched, got %+v err=%v", primRow, err)
	}

	// pgListModels uses the shared CredentialPool and fails over to secondary on 429.
	var seenModelAuth []string
	modelsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		seenModelAuth = append(seenModelAuth, auth)
		if auth == "Bearer "+primRow.AccessToken {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate_limited"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-5"}]}`))
	}))
	defer modelsSrv.Close()

	// Pin the test profile's BaseURL to modelsSrv so stored-credential origin
	// pinning admits the local test server.
	if _, err := m.pg.Exec(`UPDATE llm_profiles SET base_url=$1 WHERE id=$2`, modelsSrv.URL, profID); err != nil {
		t.Fatalf("pin profile base_url: %v", err)
	}

	listReq := httptest.NewRequest(http.MethodPost, "/api/llm/models",
		strings.NewReader(fmt.Sprintf(`{"provider":"anthropic","base_url":%q,"profile_id":%d}`, modelsSrv.URL, profID)))
	listRec := httptest.NewRecorder()
	s.pgListModels(listRec, listReq)
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), "claude-sonnet-4-5") {
		t.Fatalf("pgListModels status=%d body=%s", listRec.Code, listRec.Body)
	}
	if len(seenModelAuth) != 2 || seenModelAuth[1] != "Bearer "+rowAfterRefresh.AccessToken {
		t.Fatalf("expected pgListModels failover via shared pool, got auths=%v", seenModelAuth)
	}

	// Disconnect atomically deletes both primary and secondary pool rows.
	delReq := httptest.NewRequest(http.MethodDelete, "/api/llm/oauth/"+profIDStr, nil)
	delReq.SetPathValue("id", profIDStr)
	delRec := httptest.NewRecorder()
	s.pgDisconnectLLMOAuth(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("disconnect status=%d body=%s", delRec.Code, delRec.Body)
	}
	secAfter, err := m.pg.ListLLMOAuthPoolAccounts(context.Background(), profID)
	if err != nil || len(secAfter) != 0 {
		t.Fatalf("expected zero orphaned secondary pool accounts after disconnect, got %+v err=%v", secAfter, err)
	}
	_ = db.RoleAdmin // keep db import explicitly used
}
