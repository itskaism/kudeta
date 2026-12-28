// SPDX-License-Identifier: AGPL-3.0-or-later
package llmauth

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/transcript"
)

func TestCodexWireAdapterShapingHeadersNonStreamAndModels(t *testing.T) {
	jwtAccess := makeFakeJWT(t, map[string]any{
		"exp": float64(time.Now().Add(time.Hour).Unix()),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id":     "acct_codex_99",
			"chatgpt_data_residency": "eu",
		},
	})

	var (
		gotHeaders http.Header
		gotBody    map[string]any
		gotQuery   string
	)
	base := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		gotHeaders = req.Header.Clone()
		gotQuery = req.URL.RawQuery
		if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/models") {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			_, _ = rec.WriteString(`{"models":[{"slug":"gpt-5.4"},{"slug":"gpt-5.3-codex"}]}`)
			return rec.Result(), nil
		}
		raw, _ := io.ReadAll(req.Body)
		_ = json.Unmarshal(raw, &gotBody)

		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Type", "text/event-stream")
		_, _ = rec.WriteString("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"OK\"}\n\n")
		_, _ = rec.WriteString("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"OK\"}]}]}}\n\n")
		return rec.Result(), nil
	})

	store := &memPoolStore{
		accounts: []PoolAccount{{
			ID:        "primary",
			IsPrimary: true,
			Credentials: Credentials{
				ProviderID:  "openai-codex",
				AuthMode:    AuthOAuthPKCE,
				AccessToken: jwtAccess,
				AccountID:   "acct_codex_99",
				ExpiresAt:   time.Now().UTC().Add(time.Hour),
			},
		}},
	}
	pool := NewCredentialPool("openai-codex", store, nil)
	rt := pool.WrapTransport(base)

	// 1. Non-streaming Responses request with forbidden params -> shaped to stream:true, store:false,
	// forbidden params stripped, and SSE collapsed back to JSON!
	longCallID := "call_" + strings.Repeat("a", 80) + "|item_suffix"
	reqJSON := map[string]any{
		"model":             "gpt-5.4",
		"stream":            false,
		"store":             true,
		"max_output_tokens": 8192,
		"temperature":       0.2,
		"top_p":             0.9,
		"input": []map[string]any{
			{"id": "msg_1", "type": "message", "role": "user", "content": "ping"},
			{"id": "fc_1", "type": "function_call", "call_id": longCallID, "name": "bash", "arguments": "{}"},
			{"type": "item_reference", "id": "ref_1"},
		},
	}
	rawReq, _ := json.Marshal(reqJSON)
	ctx := transcript.WithSessionID(context.Background(), "sess-codex-1")
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", bytes.NewReader(rawReq))
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("Codex RoundTrip failed: %v", err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, respBody)
	}
	if !strings.Contains(resp.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("expected collapsed JSON content-type for stream:false caller, got %q", resp.Header.Get("Content-Type"))
	}
	if !strings.Contains(string(respBody), `"resp_1"`) {
		t.Fatalf("expected collapsed response payload, got %s", respBody)
	}
	if gotHeaders.Get("OpenAI-Beta") != "responses=experimental" {
		t.Fatalf("missing OpenAI-Beta header: %q", gotHeaders.Get("OpenAI-Beta"))
	}
	if gotHeaders.Get("version") != defaultCodexClientVersion {
		t.Fatalf("version header=%q, want %q", gotHeaders.Get("version"), defaultCodexClientVersion)
	}
	if gotHeaders.Get("chatgpt-account-id") != "acct_codex_99" {
		t.Fatalf("chatgpt-account-id=%q", gotHeaders.Get("chatgpt-account-id"))
	}
	if gotHeaders.Get("x-openai-internal-codex-residency") != "eu" {
		t.Fatalf("expected residency header eu from JWT, got %q", gotHeaders.Get("x-openai-internal-codex-residency"))
	}
	if gotHeaders.Get("x-codex-routing-hint") != "model=gpt-5.4" {
		t.Fatalf("x-codex-routing-hint=%q", gotHeaders.Get("x-codex-routing-hint"))
	}
	if gotHeaders.Get("session_id") != "sess-codex-1" {
		t.Fatalf("session_id=%q", gotHeaders.Get("session_id"))
	}
	if gotBody["stream"] != true || gotBody["store"] != false {
		t.Fatalf("expected stream=true store=false, got stream=%v store=%v", gotBody["stream"], gotBody["store"])
	}
	for _, forbidden := range []string{"max_output_tokens", "temperature", "top_p"} {
		if _, exists := gotBody[forbidden]; exists {
			t.Fatalf("expected %q stripped from Codex body, got %v", forbidden, gotBody)
		}
	}
	if inst, _ := gotBody["instructions"].(string); strings.TrimSpace(inst) == "" {
		t.Fatalf("expected non-empty instructions on Codex body")
	}
	inputs, _ := gotBody["input"].([]any)
	if len(inputs) != 2 {
		t.Fatalf("expected item_reference filtered out (len=2), got %d", len(inputs))
	}
	fcItem := inputs[1].(map[string]any)
	if _, hasID := fcItem["id"]; hasID {
		t.Fatalf("expected id stripped from non-computer input item: %v", fcItem)
	}
	if cid, _ := fcItem["call_id"].(string); len(cid) > 64 || strings.Contains(cid, "|") {
		t.Fatalf("expected call_id sanitized <= 64 chars, got %q (len=%d)", cid, len(cid))
	}

	// 2. GET /models attaches client_version and converts models[].slug -> data[].id.
	mReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://chatgpt.com/backend-api/codex/models", nil)
	mResp, err := rt.RoundTrip(mReq)
	if err != nil {
		t.Fatalf("Codex models failed: %v", err)
	}
	mBody, _ := io.ReadAll(mResp.Body)
	_ = mResp.Body.Close()
	if !strings.Contains(gotQuery, "client_version="+defaultCodexClientVersion) {
		t.Fatalf("expected client_version query param, got %q", gotQuery)
	}
	var parsedModels struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(mBody, &parsedModels); err != nil || len(parsedModels.Data) != 2 || parsedModels.Data[0].ID != "gpt-5.4" {
		t.Fatalf("unexpected translated Codex models response: %s", mBody)
	}
}

func TestAnthropicOAuthWireHeadersSystemPrefixAndRefreshHeaders(t *testing.T) {
	var (
		gotHeaders http.Header
		gotBody    map[string]any
	)
	base := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		gotHeaders = req.Header.Clone()
		raw, _ := io.ReadAll(req.Body)
		_ = json.Unmarshal(raw, &gotBody)
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusOK)
		_, _ = rec.WriteString(`{"id":"msg_1"}`)
		return rec.Result(), nil
	})

	store := &memPoolStore{
		accounts: []PoolAccount{{
			ID:        "primary",
			IsPrimary: true,
			Credentials: Credentials{
				ProviderID:  "anthropic",
				AuthMode:    AuthOAuthPKCE,
				AccessToken: "fixture-anth-tok",
				ExpiresAt:   time.Now().UTC().Add(time.Hour),
			},
		}},
	}
	pool := NewCredentialPool("anthropic", store, nil)
	rt := pool.WrapTransport(base)

	payload := `{"model":"claude-sonnet-4-6","system":"Be concise.","messages":[{"role":"user","content":"hi"}]}`
	ctx := transcript.WithSessionID(context.Background(), "sess-anth-1")
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.anthropic.com/v1/messages", strings.NewReader(payload))
	req.Header.Set("x-api-key", "oauth-managed")
	req.Header.Set("anthropic-beta", "context-1m-2025-08-07,custom-beta-1")
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("Anthropic RoundTrip failed: %v", err)
	}
	_ = resp.Body.Close()

	if gotHeaders.Get("x-api-key") != "" {
		t.Fatalf("expected x-api-key stripped, got %q", gotHeaders.Get("x-api-key"))
	}
	if gotHeaders.Get("Authorization") != "Bearer fixture-anth-tok" {
		t.Fatalf("Authorization=%q", gotHeaders.Get("Authorization"))
	}
	if !strings.HasPrefix(gotHeaders.Get("User-Agent"), "claude-cli/") {
		t.Fatalf("expected claude-cli User-Agent, got %q", gotHeaders.Get("User-Agent"))
	}
	if gotHeaders.Get("x-app") != "cli" || gotHeaders.Get("anthropic-dangerous-direct-browser-access") != "true" {
		t.Fatalf("missing Claude Code headers: x-app=%q browser=%q", gotHeaders.Get("x-app"), gotHeaders.Get("anthropic-dangerous-direct-browser-access"))
	}
	beta := gotHeaders.Get("anthropic-beta")
	if !strings.Contains(beta, "claude-code-20250219") || !strings.Contains(beta, "oauth-2025-04-20") || !strings.Contains(beta, "custom-beta-1") {
		t.Fatalf("unexpected anthropic-beta: %q", beta)
	}
	if strings.Contains(beta, "context-1m-2025-08-07") {
		t.Fatalf("context-1m beta must be stripped for OAuth tokens, got %q", beta)
	}
	sysBlocks, ok := gotBody["system"].([]any)
	if !ok || len(sysBlocks) != 2 {
		t.Fatalf("expected 2 system blocks (Claude Code prefix + user system), got %#v", gotBody["system"])
	}
	firstBlock := sysBlocks[0].(map[string]any)
	if firstBlock["text"] != claudeCodeSystemInstruction {
		t.Fatalf("first system block=%v, want %q", firstBlock["text"], claudeCodeSystemInstruction)
	}

	// Verify RefreshToken sends Anthropic OAuth refresh headers.
	var refreshHdr http.Header
	refreshSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refreshHdr = r.Header.Clone()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "fresh-tok",
			"refresh_token": "fresh-ref",
			"expires_in":    3600,
		})
	}))
	defer refreshSrv.Close()

	spec, _ := Lookup("anthropic")
	pk := *spec.PKCE
	pk.TokenURL = refreshSrv.URL + "/v1/oauth/token"
	spec.PKCE = &pk
	if _, err := RefreshToken(context.Background(), refreshSrv.Client(), spec, Credentials{
		ProviderID:   "anthropic",
		AuthMode:     AuthOAuthPKCE,
		RefreshToken: "rt_1",
	}); err != nil {
		t.Fatalf("RefreshToken failed: %v", err)
	}
	if refreshHdr.Get("anthropic-beta") != "oauth-2025-04-20" || !strings.Contains(refreshHdr.Get("User-Agent"), "userOAuthProvider") {
		t.Fatalf("missing Anthropic refresh headers: beta=%q ua=%q", refreshHdr.Get("anthropic-beta"), refreshHdr.Get("User-Agent"))
	}
}

func TestGoogleAntigravityProvisioningAndCloudCodeAssistWireAdapter(t *testing.T) {
	var onboardPolls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			_ = r.ParseForm()
			if r.FormValue("client_secret") == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "fixture-cca-tok",
				"refresh_token": "fixture-cca-ref",
				"expires_in":    3600,
			})
		case r.URL.Path == "/userinfo":
			_ = json.NewEncoder(w).Encode(map[string]any{"email": "dev@example.com"})
		case r.URL.Path == "/v1internal:loadCodeAssist":
			if onboardPolls.Load() == 0 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"allowedTiers": []map[string]any{{"id": "free-tier"}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"currentTier":             map[string]any{"id": "free-tier"},
				"cloudaicompanionProject": "proj-antigravity-42",
			})
		case r.URL.Path == "/v1internal:onboardUser":
			onboardPolls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "operations/op-123",
				"done": false,
			})
		case r.URL.Path == "/v1internal/operations/op-123":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "operations/op-123",
				"done": true,
				"response": map[string]any{
					"@type":                   "type.googleapis.com/OnboardUserResponse",
					"cloudaicompanionProject": "proj-antigravity-42",
				},
			})
		case r.URL.Path == "/v1internal:fetchAvailableModels":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"models": map[string]any{
					"gemini-3.1-pro":    map[string]any{},
					"claude-sonnet-4-6": map[string]any{},
				},
			})
		case r.URL.Path == "/v1internal:streamGenerateContent":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["project"] != "proj-antigravity-42" || body["userAgent"] != "antigravity" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if !strings.HasPrefix(r.Header.Get("User-Agent"), "antigravity/hub/") {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"response\":{\"responseId\":\"cca_1\",\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"thinking...\",\"thought\":true},{\"text\":\"Hello!\"},{\"functionCall\":{\"id\":\"fc_1\",\"name\":\"list_files\",\"args\":{\"path\":\".\"}},\"thoughtSignature\":\"sig-gemini-3\"}]}}]}}\n\n"))
			_, _ = w.Write([]byte("data: {\"response\":{\"responseId\":\"cca_1\",\"candidates\":[{\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":20,\"candidatesTokenCount\":10,\"thoughtsTokenCount\":5,\"cachedContentTokenCount\":4,\"totalTokenCount\":35}}}\n\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	t.Setenv("KUDETA_ANTIGRAVITY_ENDPOINT", srv.URL)
	t.Setenv("KUDETA_ANTIGRAVITY_CLIENT_ID", "fixture-cid")
	t.Setenv("KUDETA_ANTIGRAVITY_CLIENT_SECRET", "fixture-csec")

	spec, ok := Lookup("google-antigravity")
	if !ok {
		t.Fatal("missing google-antigravity in catalog")
	}
	pk := *spec.PKCE
	pk.TokenURL = srv.URL + "/token"
	pk.UserInfoURL = srv.URL + "/userinfo"
	spec.PKCE = &pk

	sess, err := StartPKCE(spec, StartOptions{})
	if err != nil {
		t.Fatalf("StartPKCE: %v", err)
	}
	creds, err := ExchangePKCE(context.Background(), srv.Client(), spec, sess, "http://127.0.0.1:51121/oauth-callback?code=g_code&state="+sess.State)
	if err != nil {
		t.Fatalf("ExchangePKCE: %v", err)
	}
	if creds.Extra["project_id"] != "proj-antigravity-42" || creds.Email != "dev@example.com" {
		t.Fatalf("unexpected provisioned creds: %+v", creds)
	}

	// Wire adapter through CredentialPool: streaming chat completions + thought_signature + /models.
	pool := NewCredentialPool("google-antigravity", &memPoolStore{
		accounts: []PoolAccount{{ID: "primary", IsPrimary: true, Credentials: *creds}},
	}, srv.Client())
	rt := pool.WrapTransport(srv.Client().Transport)

	oaPayload := `{
		"model": "gemini-3.1-pro",
		"stream": true,
		"reasoning_effort": "high",
		"messages": [
			{"role": "system", "content": "You are a tester."},
			{"role": "user", "content": "Inspect workspace"}
		],
		"tools": [{
			"type": "function",
			"function": {
				"name": "list_files",
				"description": "List directory entries",
				"parameters": {
					"$schema": "https://json-schema.org/draft/2020-12/schema",
					"type": "object",
					"additionalProperties": false,
					"properties": {
						"path": {"anyOf": [{"type": "string"}, {"type": "null"}], "description": "Directory"}
					},
					"required": ["path"]
				}
			}
		}]
	}`
	streamReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+"/chat/completions", strings.NewReader(oaPayload))
	streamResp, err := rt.RoundTrip(streamReq)
	if err != nil {
		t.Fatalf("CCA streaming RoundTrip: %v", err)
	}
	streamBytes, _ := io.ReadAll(streamResp.Body)
	_ = streamResp.Body.Close()
	streamText := string(streamBytes)
	if streamResp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", streamResp.StatusCode, streamText)
	}
	for _, want := range []string{`"reasoning_content":"thinking..."`, `"content":"Hello!"`, `"thought_signature":"sig-gemini-3"`, `"finish_reason":"tool_calls"`, `data: [DONE]`} {
		if !strings.Contains(streamText, want) {
			t.Fatalf("expected %s in translated OpenAI SSE stream, got:\n%s", want, streamText)
		}
	}

	// Non-streaming mode collapses SSE into a single chat.completion JSON payload.
	nonStreamPayload := strings.Replace(oaPayload, `"stream": true`, `"stream": false`, 1)
	nsReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+"/chat/completions", strings.NewReader(nonStreamPayload))
	nsResp, err := rt.RoundTrip(nsReq)
	if err != nil {
		t.Fatalf("CCA non-streaming RoundTrip: %v", err)
	}
	nsBody, _ := io.ReadAll(nsResp.Body)
	_ = nsResp.Body.Close()
	var nsParsed struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				ToolCalls        []struct {
					ID           string `json:"id"`
					ExtraContent *struct {
						Google *struct {
							ThoughtSignature string `json:"thought_signature"`
						} `json:"google"`
					} `json:"extra_content"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(nsBody, &nsParsed); err != nil || len(nsParsed.Choices) != 1 {
		t.Fatalf("failed parsing non-streaming CCA response: %s", nsBody)
	}
	if nsParsed.Choices[0].Message.Content != "Hello!" ||
		nsParsed.Choices[0].Message.ReasoningContent != "thinking..." ||
		nsParsed.Choices[0].FinishReason != "tool_calls" ||
		len(nsParsed.Choices[0].Message.ToolCalls) != 1 ||
		nsParsed.Choices[0].Message.ToolCalls[0].ExtraContent.Google.ThoughtSignature != "sig-gemini-3" {
		t.Fatalf("unexpected non-streaming CCA decoded payload: %+v", nsParsed.Choices[0])
	}

	// Model discovery translates fetchAvailableModels -> OpenAI data[].id.
	mReq, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/models", nil)
	mResp, err := rt.RoundTrip(mReq)
	if err != nil {
		t.Fatalf("CCA models RoundTrip: %v", err)
	}
	mBody, _ := io.ReadAll(mResp.Body)
	_ = mResp.Body.Close()
	if !strings.Contains(string(mBody), `"claude-sonnet-4-6"`) || !strings.Contains(string(mBody), `"gemini-3.1-pro"`) {
		t.Fatalf("unexpected CCA models list: %s", mBody)
	}
}

func TestZaiAndMuseCodePostExchangeKeyMintingAndKimiXAI(t *testing.T) {
	// 1. Z.AI durable id.secret key minting.
	zaiSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/oauth/token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"zai":  map[string]any{"access_token": "zai-short-oauth"},
					"user": map[string]any{"id": "u1", "email": "zai@example.com"},
				},
			})
		case "/api/auth/z/login":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    200,
				"success": true,
				"data":    map[string]any{"access_token": "zai-biz-token"},
			})
		case "/api/biz/customer/getCustomerInfo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200,
				"data": map[string]any{
					"organizations": []map[string]any{{
						"organizationId": "org1",
						"isDefault":      true,
						"projects":       []map[string]any{{"projectId": "proj1", "isDefault": true}},
					}},
				},
			})
		case "/api/biz/v1/organization/org1/projects/proj1/api_keys":
			if r.Method == http.MethodGet {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{"list": []any{}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{"apiKey": "keyid123"}})
		case "/api/biz/v1/organization/org1/projects/proj1/api_keys/copy/keyid123":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{"secretKey": "sec456"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer zaiSrv.Close()

	t.Setenv("ZAI_BIZ_BASE", zaiSrv.URL)
	t.Setenv("ZAI_BUSINESS_LOGIN_URL", zaiSrv.URL+"/api/auth/z/login")
	zaiSpec, _ := Lookup("zai-coding-plan")
	zaiPK := *zaiSpec.PKCE
	zaiPK.TokenURL = zaiSrv.URL + "/api/v1/oauth/token"
	zaiSpec.PKCE = &zaiPK

	zaiSess, err := StartPKCE(zaiSpec, StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	zaiCreds, err := ExchangePKCE(context.Background(), zaiSrv.Client(), zaiSpec, zaiSess, "zcode://zai-auth/callback?code=zcode_1&state="+zaiSess.State)
	if err != nil {
		t.Fatalf("Z.AI ExchangePKCE failed: %v", err)
	}
	if zaiCreds.AccessToken != "keyid123.sec456" {
		t.Fatalf("expected minted durable Z.AI key keyid123.sec456, got %q", zaiCreds.AccessToken)
	}

	// 2. Muse Code /muse-code/key minting.
	museSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/device/auth":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code":      "m_dev_1",
				"user_code":        "MUSE-1234",
				"verification_uri": "https://auth.meta.com/device",
				"interval":         5,
				"expires_in":       600,
			})
		case "/device/token":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "meta-oauth-tok"})
		case "/muse-code/key":
			if r.Header.Get("Authorization") != "Bearer meta-oauth-tok" || r.Header.Get("x-api-version") != "1.0.0" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"api_key":        "fixture-muse-k",
				"is_subs_active": true,
				"user_email":     "Meta@Example.com",
				"user_id":        "meta-uid-7",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer museSrv.Close()

	t.Setenv("KUDETA_MUSE_CODE_KEY_URL", museSrv.URL+"/muse-code/key")
	museSpec, _ := Lookup("muse-code")
	museDev := *museSpec.Device
	museDev.DeviceCodeURL = museSrv.URL + "/device/auth"
	museDev.TokenURL = museSrv.URL + "/device/token"
	museSpec.Device = &museDev

	museSess, err := StartDeviceCode(context.Background(), museSrv.Client(), museSpec, StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	musePoll, err := PollDeviceCode(context.Background(), museSrv.Client(), museSpec, museSess)
	if err != nil || musePoll.Status != "completed" || musePoll.Credentials == nil {
		t.Fatalf("Muse Code poll got %+v err=%v", musePoll, err)
	}
	if musePoll.Credentials.AccessToken != "fixture-muse-k" || musePoll.Credentials.Email != "meta@example.com" || musePoll.Credentials.AccountID != "meta-uid-7" {
		t.Fatalf("unexpected Muse Code creds: %+v", musePoll.Credentials)
	}

	// 3. Kimi CLI device fingerprint headers.
	kimiHdr := kimiDeviceHeaders()
	if !strings.HasPrefix(kimiHdr["User-Agent"], "KimiCLI/") || kimiHdr["X-Msh-Device-Name"] == "" || kimiHdr["X-Msh-Device-Model"] == "" || kimiHdr["X-Msh-Os-Version"] == "" || kimiHdr["X-Msh-Device-Id"] == "" {
		t.Fatalf("incomplete Kimi device headers: %+v", kimiHdr)
	}

	// 4. xAI OAuth wire shaper strips reasoning on grok-build, keeps on grok-4.6.
	shapedBuild, changed := shapeXAIBody([]byte(`{"model":"grok-build","reasoning":{"effort":"high"},"input":"hi"}`))
	if !changed || strings.Contains(string(shapedBuild), `"reasoning"`) {
		t.Fatalf("expected reasoning stripped for grok-build, got changed=%v body=%s", changed, shapedBuild)
	}
	_, changed46 := shapeXAIBody([]byte(`{"model":"grok-4.6","reasoning":{"effort":"high"},"input":"hi"}`))
	if changed46 {
		t.Fatalf("expected reasoning preserved for grok-4.6")
	}
}
