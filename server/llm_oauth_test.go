// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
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
