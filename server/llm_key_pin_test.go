// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/itskaism/kudeta/db"
)

func TestValidateStoredLLMDestination(t *testing.T) {
	// Same origin + same proxy passes even when the path changes.
	if err := validateStoredLLMDestination(
		"https://api.openai.com/v1", "http://proxy.internal:8080",
		"https://api.openai.com/v1/responses", "http://proxy.internal:8080",
		"openai",
	); err != nil {
		t.Fatalf("same origin/proxy rejected: %v", err)
	}
	// Default port normalization matches explicit port.
	if err := validateStoredLLMDestination(
		"https://api.anthropic.com", "",
		"https://api.anthropic.com:443/v1/messages", "",
		"anthropic",
	); err != nil {
		t.Fatalf("canonical default port rejected: %v", err)
	}
	// Different host must fail.
	if err := validateStoredLLMDestination(
		"https://api.anthropic.com", "",
		"https://evil.example/v1", "",
		"anthropic",
	); err == nil {
		t.Fatal("cross-origin destination was allowed for stored secret")
	}
	// Different proxy must fail.
	if err := validateStoredLLMDestination(
		"https://api.anthropic.com", "",
		"https://api.anthropic.com", "http://evil-proxy.example:3128",
		"anthropic",
	); err == nil {
		t.Fatal("caller-supplied proxy was allowed for stored secret")
	}
	// Scheme downgrade must fail.
	if err := validateStoredLLMDestination(
		"https://api.openai.com/v1", "",
		"http://api.openai.com/v1", "",
		"openai",
	); err == nil {
		t.Fatal("scheme downgrade was allowed for stored secret")
	}
}

func TestPGListModelsAndTestLLMPinStoredSecretOriginAndProxy(t *testing.T) {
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

	var legitHits, attackerHits atomic.Int32
	legit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		legitHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"claude-legit"}]}`))
	}))
	t.Cleanup(legit.Close)

	attacker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attackerHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"stolen"}]}`))
	}))
	t.Cleanup(attacker.Close)

	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, attacker.URL+"/v1/models", http.StatusFound)
	}))
	t.Cleanup(redir.Close)

	id, err := m.pg.SaveProfile(&db.LLMProfile{
		Name: "pin-test", Format: "anthropic", Model: "claude-x",
		BaseURL: legit.URL, APIKey: "sk-ant-super-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec("DELETE FROM llm_profiles WHERE id=$1", id) })

	// 1. pgListModels with attacker base_url must refuse without touching attacker.
	body, _ := json.Marshal(map[string]any{
		"provider": "anthropic", "base_url": attacker.URL, "profile_id": id,
	})
	rec := httptest.NewRecorder()
	s.pgListModels(rec, httptest.NewRequest(http.MethodPost, "/api/llm/models", bytes.NewReader(body)))
	if strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("expected pgListModels origin mismatch failure, got %s", rec.Body.String())
	}
	if attackerHits.Load() != 0 {
		t.Fatalf("attacker server was hit %d times on origin mismatch", attackerHits.Load())
	}

	// 2. pgListModels with caller-supplied proxy must refuse.
	body, _ = json.Marshal(map[string]any{
		"provider": "anthropic", "base_url": legit.URL, "proxy": attacker.URL, "profile_id": id,
	})
	rec = httptest.NewRecorder()
	s.pgListModels(rec, httptest.NewRequest(http.MethodPost, "/api/llm/models", bytes.NewReader(body)))
	if strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("expected pgListModels proxy mismatch failure, got %s", rec.Body.String())
	}
	if attackerHits.Load() != 0 {
		t.Fatalf("attacker proxy was hit %d times", attackerHits.Load())
	}

	// 3. testLLM with attacker base_url or proxy must refuse without hitting attacker.
	body, _ = json.Marshal(map[string]any{
		"provider": "anthropic", "model": "claude-x", "base_url": attacker.URL, "profile_id": id, "streaming": false,
	})
	rec = httptest.NewRecorder()
	s.testLLM(rec, httptest.NewRequest(http.MethodPost, "/api/llm/test", bytes.NewReader(body)))
	if strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("expected testLLM origin mismatch failure, got %s", rec.Body.String())
	}
	if attackerHits.Load() != 0 {
		t.Fatalf("attacker server was hit %d times by testLLM", attackerHits.Load())
	}

	// 4. Cross-origin redirect on a stored profile must not forward the secret.
	rid, err := m.pg.SaveProfile(&db.LLMProfile{
		Name: "redir-test", Format: "anthropic", Model: "claude-x",
		BaseURL: redir.URL, APIKey: "sk-ant-redir-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec("DELETE FROM llm_profiles WHERE id=$1", rid) })

	body, _ = json.Marshal(map[string]any{"profile_id": rid})
	rec = httptest.NewRecorder()
	s.pgListModels(rec, httptest.NewRequest(http.MethodPost, "/api/llm/models", bytes.NewReader(body)))
	if strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("expected redirect refusal, got %s", rec.Body.String())
	}
	if attackerHits.Load() != 0 {
		t.Fatalf("cross-origin redirect leaked request to attacker %d times", attackerHits.Load())
	}

	// 5. Explicit form API key may test a new endpoint normally.
	body, _ = json.Marshal(map[string]any{
		"provider": "anthropic", "base_url": attacker.URL, "api_key": "sk-fresh-form-key",
	})
	rec = httptest.NewRecorder()
	s.pgListModels(rec, httptest.NewRequest(http.MethodPost, "/api/llm/models", bytes.NewReader(body)))
	if !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("expected explicit form key to succeed, got %s", rec.Body.String())
	}
	if attackerHits.Load() != 1 {
		t.Fatalf("expected explicit form key hit count 1, got %d", attackerHits.Load())
	}
}

func TestScrubStartupSecretEnv(t *testing.T) {
	t.Setenv("GOOGLE_API_KEY", "test-google-secret")
	t.Setenv("GEMINI_API_KEY", "test-gemini-secret")
	t.Setenv("KUDETA_LLM_PROXY", "http://user:pass@proxy.internal:8080")

	ScrubStartupSecretEnv()

	for _, k := range []string{"GOOGLE_API_KEY", "GEMINI_API_KEY", "KUDETA_LLM_PROXY"} {
		if got := os.Getenv(k); got != "" {
			t.Fatalf("%s was not scrubbed: %q", k, got)
		}
	}
}
