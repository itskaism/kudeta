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
	"net/netip"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/llmpool"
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

func TestEffortOverridePreservesLLMPoolAndSharesTransportAndLimiter(t *testing.T) {
	ClearEffortProviderCache()
	t.Cleanup(ClearEffortProviderCache)

	// 1. Preserve llmpool failover and shared health registry across effort overrides.
	var mu sync.Mutex
	var headEfforts []string
	var fallbackEfforts []string

	headSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		if v, ok := body["reasoning_effort"].(string); ok {
			headEfforts = append(headEfforts, v)
		}
		mu.Unlock()
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"upstream overloaded"}}`))
	}))
	defer headSrv.Close()

	fallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		if v, ok := body["reasoning_effort"].(string); ok {
			fallbackEfforts = append(fallbackEfforts, v)
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"fallback-ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3}}`))
	}))
	defer fallbackSrv.Close()

	headCfg := agent.Config{
		ProfileID:       10,
		Format:          llm.FormatOpenAI,
		BaseURL:         headSrv.URL,
		APIKey:          "key-head",
		Model:           "gpt-head",
		ReasoningEffort: "high",
		Retry:           agent.RetryConfig{ConnectAttempts: -1},
	}
	fallbackCfg := agent.Config{
		ProfileID:       20,
		Format:          llm.FormatOpenAI,
		BaseURL:         fallbackSrv.URL,
		APIKey:          "key-fallback",
		Model:           "gpt-fallback",
		ReasoningEffort: "high",
		Retry:           agent.RetryConfig{ConnectAttempts: -1},
	}
	headProv, err := headCfg.NewProvider()
	if err != nil {
		t.Fatal(err)
	}
	fallbackProv, err := fallbackCfg.NewProvider()
	if err != nil {
		t.Fatal(err)
	}
	reg := llmpool.NewRegistry(nil, nil)
	basePool := llmpool.New([]*llmpool.Member{
		{ID: 10, Name: "head", Model: "gpt-head", Format: "openai", Rank: llmpool.RankActive, Prov: headProv},
		{ID: 20, Name: "fallback", Model: "gpt-fallback", Format: "openai", Rank: 1, Prov: fallbackProv},
	}, reg)

	memberLoader := func(id int64) (agent.Config, bool) {
		if id == 20 {
			return fallbackCfg, true
		}
		return agent.Config{}, false
	}
	derived := applyEffortOverrideInternal(basePool, headCfg, "low", reg, memberLoader, nil)
	if _, ok := derived.(*llmpool.Pool); !ok {
		t.Fatalf("expected *llmpool.Pool after effort override, got %T", derived)
	}
	msg, _, _, err := derived.Complete(context.Background(), llm.CompletionRequest{
		Messages: []llm.Message{llm.UserText("ping")},
	})
	if err != nil {
		t.Fatalf("pool effort override Complete failed: %v", err)
	}
	if len(msg.Content) == 0 || msg.Content[0].Text != "fallback-ok" {
		t.Fatalf("unexpected fallback message: %+v", msg)
	}
	mu.Lock()
	if len(headEfforts) != 1 || headEfforts[0] != "low" {
		t.Fatalf("expected head called with effort=low, got %v", headEfforts)
	}
	if len(fallbackEfforts) != 1 || fallbackEfforts[0] != "low" {
		t.Fatalf("expected fallback called with effort=low, got %v", fallbackEfforts)
	}
	mu.Unlock()
	snap := reg.Snapshot()
	if snap[10].Fails != 1 {
		t.Fatalf("expected shared health registry to record head failure, got %+v", snap[10])
	}

	// 2. Shared http.Transport and shared RateLimiter across base and all effort tiers.
	var okCalls atomic.Int32
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		okCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`))
	}))
	defer okSrv.Close()

	limitedCfg := agent.Config{
		ProfileID:       77,
		Format:          llm.FormatOpenAI,
		BaseURL:         okSrv.URL,
		APIKey:          "key-limited",
		Model:           "gpt-limited",
		ReasoningEffort: "high",
		RatePerSecond:   0.5, // burst=1; second request must wait ~2s
	}
	limitedBase, err := limitedCfg.NewProvider()
	if err != nil {
		t.Fatal(err)
	}
	lowProv := applyEffortOverride(limitedBase, limitedCfg, "low")
	medProv := applyEffortOverride(limitedBase, limitedCfg, "medium")

	baseSR, ok1 := limitedBase.(sharedProviderResources)
	lowSR, ok2 := lowProv.(sharedProviderResources)
	medSR, ok3 := medProv.(sharedProviderResources)
	if !ok1 || !ok2 || !ok3 {
		t.Fatalf("expected sharedProviderResources on base/low/med (%v/%v/%v)", ok1, ok2, ok3)
	}
	if baseSR.SharedTransport() == nil || lowSR.SharedTransport() != baseSR.SharedTransport() || medSR.SharedTransport() != baseSR.SharedTransport() {
		t.Fatal("expected base, low, and medium providers to share the same *http.Transport")
	}
	if baseSR.SharedRateLimiter() == nil || lowSR.SharedRateLimiter() != baseSR.SharedRateLimiter() || medSR.SharedRateLimiter() != baseSR.SharedRateLimiter() {
		t.Fatal("expected base, low, and medium providers to share the same *agent.RateLimiter")
	}

	// Consume the single burst token on lowProv; an immediate call on medProv with a short deadline must block/timeout.
	if _, _, _, err := lowProv.Complete(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("one")}}); err != nil {
		t.Fatalf("first limited call failed: %v", err)
	}
	shortCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if _, _, _, err := medProv.Complete(shortCtx, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("two")}}); err == nil {
		t.Fatal("expected medProv to be throttled by the shared rate limiter after lowProv consumed burst")
	}
	if okCalls.Load() != 1 {
		t.Fatalf("expected only 1 upstream call across shared limiter, got %d", okCalls.Load())
	}

	// Wrapped base (simulating llmrec/bindSideProvider) still shares one owned transport & limiter across derived tiers.
	wrappedCfg := limitedCfg
	wrappedCfg.ProfileID = 78
	wrappedBase := struct{ llm.Provider }{Provider: limitedBase}
	wLow := applyEffortOverride(wrappedBase, wrappedCfg, "low")
	wMed := applyEffortOverride(wrappedBase, wrappedCfg, "medium")
	wLowSR := wLow.(sharedProviderResources)
	wMedSR := wMed.(sharedProviderResources)
	if wLowSR.SharedTransport() == nil || wLowSR.SharedTransport() != wMedSR.SharedTransport() {
		t.Fatal("expected derived tiers of wrapped base to share one owned *http.Transport")
	}
	if wLowSR.SharedRateLimiter() == nil || wLowSR.SharedRateLimiter() != wMedSR.SharedRateLimiter() {
		t.Fatal("expected derived tiers of wrapped base to share one *agent.RateLimiter")
	}
}

func TestEffortCacheLRUEvictionAndFailStreakBounds(t *testing.T) {
	ClearEffortProviderCache()
	t.Cleanup(ClearEffortProviderCache)

	baseCfg := agent.Config{
		Format:          llm.FormatOpenAI,
		BaseURL:         "http://127.0.0.1:1",
		APIKey:          "lru-key",
		Model:           "gpt-lru",
		ReasoningEffort: "high",
	}
	wrappedBase := struct{ llm.Provider }{}

	// Populate exactly maxEffortProviderCacheEntries (64) entries.
	provs := make([]llm.Provider, maxEffortProviderCacheEntries)
	for i := range maxEffortProviderCacheEntries {
		cfg := baseCfg
		cfg.ProfileID = int64(1000 + i)
		provs[i] = applyEffortOverride(wrappedBase, cfg, "low")
	}
	// Touch entry 0 so it moves to MRU; entry 1 is now LRU.
	cfg0 := baseCfg
	cfg0.ProfileID = 1000
	if got0 := applyEffortOverride(wrappedBase, cfg0, "low"); got0 != provs[0] {
		t.Fatal("expected cache hit for entry 0 before overflow")
	}

	// Insert one more entry (#64): only LRU entry 1 should be evicted, NOT all 64.
	cfgOverflow := baseCfg
	cfgOverflow.ProfileID = 2000
	_ = applyEffortOverride(wrappedBase, cfgOverflow, "low")

	effortProviderCache.Lock()
	cacheLen := len(effortProviderCache.m)
	sharedLen := len(effortProviderCache.shared)
	effortProviderCache.Unlock()
	if cacheLen != maxEffortProviderCacheEntries {
		t.Fatalf("expected LRU cache size %d after single eviction, got %d", maxEffortProviderCacheEntries, cacheLen)
	}
	if sharedLen != maxEffortProviderCacheEntries {
		t.Fatalf("expected shared resource map size %d after evicting unshared entry, got %d", maxEffortProviderCacheEntries, sharedLen)
	}
	if got0After := applyEffortOverride(wrappedBase, cfg0, "low"); got0After != provs[0] {
		t.Fatal("expected MRU entry 0 to survive LRU eviction")
	}
	cfg1 := baseCfg
	cfg1.ProfileID = 1001
	if got1After := applyEffortOverride(wrappedBase, cfg1, "low"); got1After == provs[1] {
		t.Fatal("expected LRU entry 1 to be evicted")
	}

	// Verify llmFailStreaks bounding and TTL expiry.
	resetLLMFailStreaksForTest()
	t.Cleanup(resetLLMFailStreaksForTest)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	llmFailStreaks.Lock()
	llmFailStreaks.now = func() time.Time { return now }
	llmFailStreaks.Unlock()

	for i := range maxLLMFailStreakEntries + 50 {
		now = now.Add(time.Millisecond)
		if tripped := noteLLMCallFailure("task-"+strconv.Itoa(i), 1); tripped {
			t.Fatalf("single failure on task-%d should not trip", i)
		}
	}
	llmFailStreaks.Lock()
	streakCount := len(llmFailStreaks.m)
	llmFailStreaks.Unlock()
	if streakCount > maxLLMFailStreakEntries {
		t.Fatalf("llmFailStreaks exceeded cap %d: got %d", maxLLMFailStreakEntries, streakCount)
	}

	// Advance clock past TTL -> stale streak resets instead of tripping on the next failure.
	resetLLMFailStreaksForTest()
	llmFailStreaks.Lock()
	llmFailStreaks.now = func() time.Time { return now }
	llmFailStreaks.Unlock()
	if noteLLMCallFailure("ttl-task", 9) || noteLLMCallFailure("ttl-task", 9) {
		t.Fatal("first two failures should not trip")
	}
	now = now.Add(llmFailStreakTTL + time.Minute)
	if noteLLMCallFailure("ttl-task", 9) {
		t.Fatal("expired streak should reset instead of tripping on 3rd failure after TTL")
	}
}

func TestExecutionBoundaryControlPlaneDestinations(t *testing.T) {
	origLookup := boundaryPeerLookup
	t.Cleanup(func() { boundaryPeerLookup = origLookup })

	boundaryPeerLookup = func(_ context.Context, host string) ([]net.IP, error) {
		switch host {
		case "edge":
			return []net.IP{net.ParseIP("172.20.0.2"), net.ParseIP("127.0.0.1")}, nil
		case "socks":
			return []net.IP{net.ParseIP("172.20.0.3")}, nil
		case "postgres":
			return []net.IP{net.ParseIP("172.20.0.4")}, nil
		case "impersonate":
			return []net.IP{net.ParseIP("172.20.0.5"), net.ParseIP("93.184.216.34")}, nil
		default:
			return nil, fmt.Errorf("nxdomain: %s", host)
		}
	}

	peers := resolveControlPlanePeers(context.Background())
	for _, wantPrivate := range []string{"172.20.0.2", "172.20.0.3", "172.20.0.4", "172.20.0.5"} {
		if _, ok := peers[netip.MustParseAddr(wantPrivate)]; !ok {
			t.Fatalf("expected peer IP %s in resolved control-plane peers", wantPrivate)
		}
	}
	for _, mustSkip := range []string{"127.0.0.1", "93.184.216.34"} {
		if _, ok := peers[netip.MustParseAddr(mustSkip)]; ok {
			t.Fatalf("did not expect non-private IP %s in peer set", mustSkip)
		}
	}

	blocked := []string{
		"127.0.0.1:1080",
		"10.0.0.5:1080",
		"169.254.1.2:1080",
		"[::1]:1080",
		"[::ffff:127.0.0.1]:1080",
		"127.0.0.1:8787",
		"127.0.0.1:8788",
		"10.0.0.5:5432",
		"10.0.0.5:8081",
		"172.20.0.2:80",
		"172.20.0.2:443",
		"[::ffff:172.20.0.2]:443",
		"172.20.0.3:1080",
		"172.20.0.4:5432",
		"172.20.0.5:8081",
		"edge:80",
		"edge:443",
		"socks:1080",
		"postgres:5432",
		"impersonate:8081",
		"172.20.0.2:8443",
	}
	for _, addr := range blocked {
		if !isControlPlaneDestination(addr, peers) {
			t.Errorf("expected control-plane destination %q to be blocked", addr)
		}
	}

	allowed := []string{
		"10.10.10.50:80",
		"10.10.10.50:443",
		"172.20.0.99:443",
		"127.0.0.1:80",
		"127.0.0.1:443",
		"127.0.0.1:38421",
		"93.184.216.34:443",
		"93.184.216.34:1080",
		"172.20.0.2:9443",
	}
	for _, addr := range allowed {
		if isControlPlaneDestination(addr, peers) {
			t.Errorf("expected legitimate destination %q to be allowed", addr)
		}
	}
}
