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

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
)

// The connection test must send exactly the bytes the runtime sends. Form keys
// are trimmed by ConfigFrom; the stored-key fallback used to skip that, so a
// key saved with whitespace worked in conversations but 401'd the test.
func TestLLMTestStoredKeyFallbackIsTrimmed(t *testing.T) {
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

	var gotKey atomic.Value
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey.Store(r.Header.Get("x-api-key"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"m","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"OK"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	t.Cleanup(fake.Close)

	id, err := m.pg.SaveProfile(&db.LLMProfile{
		Name: "ws-key", Format: "anthropic", Model: "claude-x",
		BaseURL: fake.URL, APIKey: "k1 \t",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec("DELETE FROM llm_profiles WHERE id=$1", id) })

	stored, err := m.pg.ProfileByID(id)
	if err != nil || stored == nil {
		t.Fatalf("ProfileByID: %v %v", stored, err)
	}
	if stored.APIKey != "k1" {
		t.Fatalf("SaveProfile must trim surrounding whitespace, got %q", stored.APIKey)
	}

	body, _ := json.Marshal(map[string]any{
		"provider": "anthropic", "model": "claude-x", "base_url": fake.URL,
		"api_key": "", "profile_id": id, "streaming": false,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/llm/test", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.testLLM(rec, req)

	if key, _ := gotKey.Load().(string); key != "k1" {
		t.Fatalf("test request must send the trimmed stored key, header was %q", key)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("handler status %d", rec.Code)
	}
	var resp struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if !resp.OK {
		t.Logf("note: provider round-trip returned ok=false (%s); the header assertion stands", resp.Error)
	}
}

// ConfigFrom and the fallback path must agree on the normalization.
func TestLLMTestFallbackMatchesRuntimeNormalization(t *testing.T) {
	runtime := agent.ConfigFrom("anthropic", "m", "https://x.example", " k1 \n", "")
	if runtime.APIKey != "k1" {
		t.Fatalf("ConfigFrom trims: %q", runtime.APIKey)
	}
}

// The list-view test button sends only profile_id. Provider, model and base URL
// must then come from the row so the key lands on the configured host.
func TestLLMTestStoredProfileUsesProfileEndpoint(t *testing.T) {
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

	var hits atomic.Int32
	var gotKey atomic.Value
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotKey.Store(r.Header.Get("x-api-key"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"m","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"OK"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	t.Cleanup(fake.Close)

	id, err := m.pg.SaveProfile(&db.LLMProfile{
		Name: "stored-ep", Format: "anthropic", Model: "claude-x",
		BaseURL: fake.URL, APIKey: "k1",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec("DELETE FROM llm_profiles WHERE id=$1", id) })

	body, _ := json.Marshal(map[string]any{"profile_id": id, "api_key": ""})
	req := httptest.NewRequest(http.MethodPost, "/api/llm/test", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.testLLM(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("handler status %d", rec.Code)
	}
	if hits.Load() != 1 {
		t.Fatalf("stored-profile test must hit the profile endpoint exactly once, hits=%d", hits.Load())
	}
	if key, _ := gotKey.Load().(string); key != "k1" {
		t.Fatalf("test request must send the stored key, header was %q", key)
	}
	var resp struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if !resp.OK {
		t.Fatalf("stored-profile round-trip not ok: %s", resp.Error)
	}
}
