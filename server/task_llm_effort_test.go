// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"

	"github.com/Autumn-27/norma/llm"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
)

func TestApplyEffortOverrideWiresOpenAIAndAnthropicAndCaches(t *testing.T) {
	var mu sync.Mutex
	var openAIBodies []map[string]any
	openAISrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		openAIBodies = append(openAIBodies, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`))
	}))
	defer openAISrv.Close()

	cfg := agent.Config{
		Format:          llm.FormatOpenAI,
		BaseURL:         openAISrv.URL,
		APIKey:          "test-key",
		Model:           "gpt-test",
		ReasoningEffort: "high",
	}
	base, err := cfg.NewProvider()
	if err != nil {
		t.Fatal(err)
	}

	// Empty or identical effort returns base unchanged without rebuilding.
	if got := applyEffortOverride(base, cfg, ""); got != base {
		t.Fatal("empty effort should inherit base provider")
	}
	if got := applyEffortOverride(base, cfg, "high"); got != base {
		t.Fatal("matching effort should inherit base provider")
	}

	// Overridden effort builds, caches, and wires the requested reasoning_effort.
	low1 := applyEffortOverride(base, cfg, "low")
	low2 := applyEffortOverride(base, cfg, "LOW")
	if low1 == base {
		t.Fatal("expected derived provider for low effort override")
	}
	if low1 != low2 {
		t.Fatal("expected cached derived provider on repeated lookup")
	}
	if _, _, _, err := low1.Complete(context.Background(), llm.CompletionRequest{
		Messages: []llm.Message{llm.UserText("ping")},
	}); err != nil {
		t.Fatalf("OpenAI low effort complete failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(openAIBodies) != 1 {
		t.Fatalf("expected 1 OpenAI request, got %d", len(openAIBodies))
	}
	if openAIBodies[0]["reasoning_effort"] != "low" {
		t.Fatalf("expected reasoning_effort=low on wire, got %v", openAIBodies[0]["reasoning_effort"])
	}

	// Anthropic adapter maps ReasoningEffort to output_config.effort.
	var anthBody map[string]any
	anthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &anthBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":2}}`))
	}))
	defer anthSrv.Close()

	anthCfg := agent.Config{
		Format:          llm.FormatAnthropic,
		BaseURL:         anthSrv.URL,
		APIKey:          "test-key",
		Model:           "claude-test",
		ReasoningEffort: "max",
	}
	anthBase, err := anthCfg.NewProvider()
	if err != nil {
		t.Fatal(err)
	}
	anthMed := applyEffortOverride(anthBase, anthCfg, "medium")
	if _, _, _, err := anthMed.Complete(context.Background(), llm.CompletionRequest{
		Messages: []llm.Message{llm.UserText("ping")},
	}); err != nil {
		t.Fatalf("Anthropic medium effort complete failed: %v", err)
	}
	outCfg, _ := anthBody["output_config"].(map[string]any)
	if outCfg == nil || outCfg["effort"] != "medium" {
		t.Fatalf("expected Anthropic output_config.effort=medium, got %+v", anthBody["output_config"])
	}
}

func TestApplyEffortOverrideOAuthProfilesDoNotCollideAndPreservesWrap(t *testing.T) {
	ClearEffortProviderCache()
	t.Cleanup(ClearEffortProviderCache)

	var mu sync.Mutex
	var seenAuth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenAuth = append(seenAuth, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`))
	}))
	defer srv.Close()

	cfg1 := agent.Config{
		ProfileID:       101,
		Format:          llm.FormatOpenAI,
		BaseURL:         srv.URL,
		Model:           "gpt-oauth-shared",
		ReasoningEffort: "high",
		AuthInjector: func(req *http.Request) error {
			req.Header.Set("Authorization", "Bearer oauth-profile-101")
			return nil
		},
	}
	cfg2 := agent.Config{
		ProfileID:       202,
		Format:          llm.FormatOpenAI,
		BaseURL:         srv.URL,
		Model:           "gpt-oauth-shared",
		ReasoningEffort: "high",
		AuthInjector: func(req *http.Request) error {
			req.Header.Set("Authorization", "Bearer oauth-profile-202")
			return nil
		},
	}
	base1, err := cfg1.NewProvider()
	if err != nil {
		t.Fatal(err)
	}
	base2, err := cfg2.NewProvider()
	if err != nil {
		t.Fatal(err)
	}

	// Two OAuth profiles with identical format/baseURL/model/effort must never share a cache entry.
	p1 := applyEffortOverride(base1, cfg1, "low")
	p2 := applyEffortOverride(base2, cfg2, "low")
	if p1 == p2 {
		t.Fatal("OAuth profiles 101 and 202 collided in effortProviderCache")
	}
	if p1Again := applyEffortOverride(base1, cfg1, "low"); p1Again != p1 {
		t.Fatal("expected cache hit for same OAuth profile id")
	}
	// Retry config changes must not collide either.
	cfg1Retry := cfg1
	cfg1Retry.Retry.ConnectAttempts = 7
	if p1Retry := applyEffortOverride(base1, cfg1Retry, "low"); p1Retry == p1 {
		t.Fatal("expected distinct cache entry when Retry config differs")
	}

	if _, _, _, err := p1.Complete(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hi")}}); err != nil {
		t.Fatalf("profile 101 complete failed: %v", err)
	}
	if _, _, _, err := p2.Complete(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hi")}}); err != nil {
		t.Fatalf("profile 202 complete failed: %v", err)
	}

	// Ad-hoc OAuth configs with ProfileID == 0 must also never leak across closures.
	adHoc1 := cfg1
	adHoc1.ProfileID = 0
	adHoc2 := cfg2
	adHoc2.ProfileID = 0
	if _, _, _, err := applyEffortOverride(base1, adHoc1, "low").Complete(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hi")}}); err != nil {
		t.Fatalf("adhoc 1 complete failed: %v", err)
	}
	if _, _, _, err := applyEffortOverride(base2, adHoc2, "low").Complete(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hi")}}); err != nil {
		t.Fatalf("adhoc 2 complete failed: %v", err)
	}

	mu.Lock()
	gotAuth := append([]string(nil), seenAuth...)
	mu.Unlock()
	wantAuth := []string{
		"Bearer oauth-profile-101",
		"Bearer oauth-profile-202",
		"Bearer oauth-profile-101",
		"Bearer oauth-profile-202",
	}
	if len(gotAuth) != len(wantAuth) {
		t.Fatalf("seen auth headers = %v, want %v", gotAuth, wantAuth)
	}
	for i := range wantAuth {
		if gotAuth[i] != wantAuth[i] {
			t.Fatalf("request[%d] Authorization = %q, want %q", i, gotAuth[i], wantAuth[i])
		}
	}

	// ClearEffortProviderCache forces a fresh derived provider build.
	ClearEffortProviderCache()
	if p1AfterClear := applyEffortOverride(base1, cfg1, "low"); p1AfterClear == p1 {
		t.Fatal("expected ClearEffortProviderCache to evict cached provider")
	}

	// Verify wrap hook (used by Server.applyEffortOverride for llmrec.Wrap) is invoked with derived effort.
	var wrappedEffort string
	var wrappedProfileID int64
	wrapped := applyEffortOverrideWithWrap(base1, cfg1, "low", func(p llm.Provider, derived agent.Config) llm.Provider {
		wrappedEffort = derived.ReasoningEffort
		wrappedProfileID = derived.ProfileID
		return p
	})
	if wrapped == base1 || wrappedEffort != "low" || wrappedProfileID != 101 {
		t.Fatalf("expected wrap hook invoked with effort=low profileID=101, got effort=%q id=%d", wrappedEffort, wrappedProfileID)
	}
}

func TestAwaitAgentsBatchAnyAllAndErrorSurfacing(t *testing.T) {
	dsn := os.Getenv("KUDETA_PG_DSN")
	if dsn == "" {
		t.Skip("KUDETA_PG_DSN unset")
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	expID, err := pg.CreateExploration("batch-await-target", "goal")
	if err != nil {
		t.Fatal(err)
	}
	es := pg.Exploration(expID)
	if _, err := es.EnsureRuntimeCoordinator(); err != nil {
		t.Fatal(err)
	}
	coord, err := es.ClaimRuntimeCoordinator("planner:test")
	if err != nil {
		t.Fatal(err)
	}
	actor := db.RuntimeActor{AgentID: coord.ID, Generation: coord.Generation}

	c1, _, err := es.SpawnRuntimeAgent(actor, db.SpawnRuntimeAgentInput{Name: "child-1", Brief: "first", ReasoningEffort: "low"})
	if err != nil {
		t.Fatal(err)
	}
	c2, _, err := es.SpawnRuntimeAgent(actor, db.SpawnRuntimeAgentInput{Name: "child-2", Brief: "second", ReasoningEffort: "high"})
	if err != nil {
		t.Fatal(err)
	}
	claim1, err := es.ClaimIntent(c1.IntentID, "w1")
	if err != nil || claim1 == nil {
		t.Fatalf("claim c1: %v", err)
	}
	claim2, err := es.ClaimIntent(c2.IntentID, "w2")
	if err != nil || claim2 == nil {
		t.Fatalf("claim c2: %v", err)
	}

	// Child 1 completes and sends its result receipt to Coordinator; child 2 is still running.
	if err := es.CompleteRuntimeAgent(db.RuntimeActor{AgentID: claim1.Agent.ID, Generation: claim1.Agent.Generation}, "done", "child-1 evidence", nil); err != nil {
		t.Fatal(err)
	}

	tsx := agent.NewToolSet(es, "Coordinator")
	ctx := agent.WithRunInfo(context.Background(), agent.RunInfo{
		ExplorationID: es.ID(),
		AgentID:       coord.ID,
		AgentGeneration: coord.Generation,
	})

	// mode="any" wakes immediately once child 1 has a receipt, leaving child 2 pending.
	rawAny, _ := json.Marshal(map[string]any{
		"agent_ids":       []int64{c1.ID, c2.ID},
		"mode":            "any",
		"timeout_seconds": 5,
	})
	res, err := tsx.AwaitAgentsTool().Call(ctx, rawAny, nil)
	if err != nil || res.IsError {
		t.Fatalf("await_agents any failed: err=%v res=%+v", err, res)
	}
	var outAny struct {
		Mode      string  `json:"mode"`
		Settled   bool    `json:"settled"`
		Completed []int64 `json:"completed"`
		Pending   []int64 `json:"pending"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].Text), &outAny); err != nil {
		t.Fatal(err)
	}
	if outAny.Mode != "any" || !outAny.Settled || len(outAny.Completed) != 1 || outAny.Completed[0] != c1.ID || len(outAny.Pending) != 1 || outAny.Pending[0] != c2.ID {
		t.Fatalf("unexpected mode=any response: %+v", outAny)
	}

	// Complete child 2 as well -> mode="all" collects both receipts immediately.
	if err := es.CompleteRuntimeAgent(db.RuntimeActor{AgentID: claim2.Agent.ID, Generation: claim2.Agent.Generation}, "done", "child-2 evidence", nil); err != nil {
		t.Fatal(err)
	}
	rawAll, _ := json.Marshal(map[string]any{
		"agent_ids":       []int64{c1.ID, c2.ID},
		"mode":            "all",
		"timeout_seconds": 5,
	})
	resAll, err := tsx.AwaitAgentsTool().Call(ctx, rawAll, nil)
	if err != nil || resAll.IsError {
		t.Fatalf("await_agents all failed: err=%v res=%+v", err, resAll)
	}
	var outAll struct {
		Settled   bool    `json:"settled"`
		Completed []int64 `json:"completed"`
		Pending   []int64 `json:"pending"`
	}
	if err := json.Unmarshal([]byte(resAll.Content[0].Text), &outAll); err != nil {
		t.Fatal(err)
	}
	if !outAll.Settled || len(outAll.Completed) != 2 || len(outAll.Pending) != 0 {
		t.Fatalf("unexpected mode=all response: %+v", outAll)
	}

	// Stale generation surfaces an explicit mailbox error instead of pretending pending.
	staleCtx := agent.WithRunInfo(context.Background(), agent.RunInfo{
		ExplorationID:   es.ID(),
		AgentID:         coord.ID,
		AgentGeneration: coord.Generation + 99,
	})
	resStale, err := tsx.AwaitAgentsTool().Call(staleCtx, rawAll, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !resStale.IsError {
		t.Fatalf("expected stale generation to return tool error, got: %s", resStale.Content[0].Text)
	}
}
