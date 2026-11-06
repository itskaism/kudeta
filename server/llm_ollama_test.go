// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
)

// A keyless ollama config normalizes to our own defaults instead of OpenAI's
// public endpoint.
func TestOllamaConfigFromKeylessDefaults(t *testing.T) {
	cfg := agent.ConfigFrom("ollama", "", "", "", "")
	if cfg.Format != agent.FormatOllama || cfg.Provider() != "ollama" {
		t.Fatalf("format=%v provider=%q", cfg.Format, cfg.Provider())
	}
	if cfg.BaseURL != agent.DefaultOllamaBaseURL {
		t.Fatalf("BaseURL=%q, want %q", cfg.BaseURL, agent.DefaultOllamaBaseURL)
	}
	if cfg.Model == "" {
		t.Fatal("model must default to a non-empty value")
	}
	if cfg.NeedsAPIKey() {
		t.Fatal("ollama must not require a key")
	}
	// A full endpoint URL is stripped back to the /v1 root.
	withEndpoint := agent.ConfigFrom("ollama", "llama3.2", "http://box:11434/v1/chat/completions", "", "")
	if withEndpoint.BaseURL != "http://box:11434/v1" {
		t.Fatalf("endpoint URL not normalized: %q", withEndpoint.BaseURL)
	}
	// A keyed gateway keeps its key.
	keyed := agent.ConfigFrom("ollama", "m", "http://box:11434", "ollama-secret", "")
	if keyed.APIKey != "ollama-secret" {
		t.Fatalf("custom key lost: %q", keyed.APIKey)
	}
	// A bare host gains the /v1 root the provider appends to.
	bare := agent.ConfigFrom("ollama", "m", "http://box:11434", "", "")
	if bare.BaseURL != "http://box:11434/v1" {
		t.Fatalf("bare host not normalized: %q", bare.BaseURL)
	}
}

// The built provider speaks OpenAI chat completions with the placeholder bearer
// and no leaked OPENAI_API_KEY.
func TestOllamaProviderWiresOpenAIProtocol(t *testing.T) {
	var gotPath, gotAuth, gotModel atomic.Value
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath.Store(r.URL.Path)
		gotAuth.Store(r.Header.Get("Authorization"))
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotModel.Store(body.Model)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"1","object":"chat.completion","model":"llama3.2","choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	t.Cleanup(fake.Close)

	cfg := agent.ConfigFrom("ollama", "llama3.2", fake.URL, "", "")
	cfg.Stream = false
	provider, err := cfg.NewProvider()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, _, _, err := provider.Complete(ctx, llm.CompletionRequest{
		System:   []string{"You are a connection test. Output OK."},
		Messages: []llm.Message{llm.UserText("ping")},
	}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if path, _ := gotPath.Load().(string); path != "/v1/chat/completions" {
		t.Fatalf("path=%q, want /v1/chat/completions", path)
	}
	if auth, _ := gotAuth.Load().(string); auth != "Bearer ollama" {
		t.Fatalf("Authorization=%q, want the placeholder", auth)
	}
	if model, _ := gotModel.Load().(string); model != "llama3.2" {
		t.Fatalf("model on wire=%q", model)
	}
}

// A stored keyless profile must be loadable, valid for a task chain, present in
// the pool and testable through the endpoint.
func TestOllamaKeylessProfileLifecycle(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	if m.pg == nil {
		t.Skip("no postgres for this run")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := New(ctx, m, t.TempDir(), t.TempDir(), t.TempDir())

	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"1","object":"chat.completion","model":"llama3.2","choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	t.Cleanup(fake.Close)

	id, err := m.pg.SaveProfile(&db.LLMProfile{
		Name: "ollama-local", Format: "ollama", Model: "llama3.2",
		BaseURL: fake.URL, APIKey: "", IsDefault: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec("DELETE FROM llm_profiles WHERE id=$1", id) })

	stored, err := m.pg.ProfileByID(id)
	if err != nil || stored == nil {
		t.Fatalf("ProfileByID: %v %v", stored, err)
	}
	if _, ok := s.loadProfileConfig(id); !ok {
		t.Fatal("keyless ollama profile must load")
	}
	if err := s.validateTaskProfileIDs([]int64{id}); err != nil {
		t.Fatalf("task chain must accept keyless ollama: %v", err)
	}
	pool, err := m.pg.PoolProfiles()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range pool {
		if p.ID == id {
			found = true
		}
	}
	if !found {
		t.Fatal("keyless ollama profile must join the pool")
	}

	body, _ := json.Marshal(map[string]any{
		"profile_id": id, "provider": "ollama", "model": "llama3.2",
		"base_url": fake.URL, "api_key": "", "streaming": false,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/llm/test", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.testLLM(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("handler status %d", rec.Code)
	}
	var resp struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if !resp.OK {
		t.Fatalf("connection test on keyless ollama failed: %s", resp.Error)
	}
}

// Model listing works keyless and normalizes a base with or without /v1 onto
// the same endpoint.
func TestOllamaListModels(t *testing.T) {
	var calls atomic.Value
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		paths, _ := calls.Load().([]string)
		calls.Store(append(paths, r.URL.Path))
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"llama3.2"},{"id":"qwen2.5:14b"}]}`))
	}))
	t.Cleanup(fake.Close)

	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	if m.pg == nil {
		t.Skip("no postgres for this run")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := New(ctx, m, t.TempDir(), t.TempDir(), t.TempDir())

	list := func(baseURL string) (bool, []string) {
		body, _ := json.Marshal(map[string]any{"provider": "ollama", "base_url": baseURL, "api_key": ""})
		req := httptest.NewRequest(http.MethodPost, "/api/llm/models", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.pgListModels(rec, req)
		var resp struct {
			OK     bool     `json:"ok"`
			Models []string `json:"models"`
			Error  string   `json:"error"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		return resp.OK, resp.Models
	}
	if ok, models := list(fake.URL + "/v1"); !ok || len(models) != 2 {
		t.Fatalf("listing with /v1 base failed: ok=%v models=%v", ok, models)
	}
	if ok, models := list(fake.URL); !ok || len(models) != 2 {
		t.Fatalf("listing without /v1 base failed: ok=%v models=%v", ok, models)
	}
	if paths, _ := calls.Load().([]string); len(paths) != 2 || paths[0] != "/v1/models" || paths[1] != "/v1/models" {
		t.Fatalf("both calls must hit /v1/models, got %v", paths)
	}
}

// An environment ollama config must not copy OPENAI_API_KEY to a local server.
func TestOllamaFromEnvDoesNotInheritOpenAIKey(t *testing.T) {
	t.Setenv("KUDETA_LLM_PROVIDER", "ollama")
	t.Setenv("OPENAI_API_KEY", "sk-cloud-secret")
	t.Setenv("KUDETA_LLM_BASE_URL", "")
	cfg, ok := agent.FromEnv()
	if !ok {
		t.Fatal("ollama env config must be usable without a key")
	}
	if cfg.APIKey != "" {
		t.Fatalf("ollama inherited a cloud key: %q", cfg.APIKey)
	}
}
