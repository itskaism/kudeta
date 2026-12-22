// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/intercept"
	"github.com/itskaism/kudeta/llmrec"
)

type unwrapLLMProvider struct {
	llm.Provider
}

func (w *unwrapLLMProvider) Unwrap() llm.Provider { return w.Provider }

func TestAcquireEffortProfileSharedUnwrapsWrappersAndSharesResources(t *testing.T) {
	ClearEffortProviderCache()
	t.Cleanup(ClearEffortProviderCache)

	var upstreamCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`))
	}))
	defer srv.Close()

	// Part 1: multi-layer Unwrap() wrapper around *managedProvider must reuse the
	// exact base http.Transport and RateLimiter without allocating duplicates.
	cfg := agent.Config{
		ProfileID:       301,
		Format:          llm.FormatOpenAI,
		BaseURL:         srv.URL,
		APIKey:          "unwrap-key",
		Model:           "gpt-unwrap",
		ReasoningEffort: "high",
		RatePerSecond:   0.5, // burst=1
	}
	rawBase, err := cfg.NewProvider()
	if err != nil {
		t.Fatal(err)
	}
	rawSR := rawBase.(sharedProviderResources)
	wrappedBase := &unwrapLLMProvider{Provider: &unwrapLLMProvider{Provider: rawBase}}

	lowProv := applyEffortOverride(wrappedBase, cfg, "low")
	medProv := applyEffortOverride(wrappedBase, cfg, "medium")
	lowSR := unwrapSharedProviderResources(lowProv)
	medSR := unwrapSharedProviderResources(medProv)
	if lowSR == nil || medSR == nil {
		t.Fatal("derived effort providers did not expose sharedProviderResources")
	}
	if lowSR.SharedTransport() != rawSR.SharedTransport() || medSR.SharedTransport() != rawSR.SharedTransport() {
		t.Fatal("derived providers through Unwrap() wrapper did not reuse base *http.Transport")
	}
	if lowSR.SharedRateLimiter() != rawSR.SharedRateLimiter() || medSR.SharedRateLimiter() != rawSR.SharedRateLimiter() {
		t.Fatal("derived providers through Unwrap() wrapper did not reuse base *agent.RateLimiter")
	}
	// Consuming burst on base must throttle derived immediately.
	if _, _, _, err := wrappedBase.Complete(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("one")}}); err != nil {
		t.Fatalf("base complete: %v", err)
	}
	shortCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if _, _, _, err := lowProv.Complete(shortCtx, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("two")}}); err == nil {
		t.Fatal("expected derived low provider to be throttled by shared base rate limiter")
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("upstream calls=%d, want 1", upstreamCalls.Load())
	}

	// Also verify direct bindSideProvider(llmrec.Wrap(*managedProvider)) unwraps
	// cleanly through acquireEffortProfileShared without extra server wrappers.
	sideRecCfg := cfg
	sideRecCfg.ProfileID = 302
	sideRecRaw, err := sideRecCfg.NewProvider()
	if err != nil {
		t.Fatal(err)
	}
	sideRecRawSR := sideRecRaw.(sharedProviderResources)
	sideRecWrapped := bindSideProvider(llmrec.Wrap(sideRecRaw, nil, sideRecCfg.Model, "side-rec", "", sideRecCfg.ReasoningEffort, func() bool { return false }), sideRecCfg, sideRecCfg.ProfileID, "side-rec")
	_, gotTR, gotLim, err := acquireEffortProfileShared(sideRecWrapped, sideRecCfg, true)
	if err != nil {
		t.Fatalf("acquireEffortProfileShared(bindSideProvider(llmrec.Wrap)): %v", err)
	}
	if gotTR != sideRecRawSR.SharedTransport() || gotLim != sideRecRawSR.SharedRateLimiter() {
		t.Fatal("acquireEffortProfileShared did not unwrap bindSideProvider(llmrec.Wrap(*managedProvider))")
	}

	// Part 2: production-wired providerForProfile (llmrec.Wrap + bindSideProvider)
	// must also share transport and rate limiter with Server.applyEffortOverride.
	m, s := newTestServer(t)
	s.provByProfile = map[int64]*provEntry{}
	s.profChatAgents = map[int64]*agent.ChatAgent{}
	profName := fmt.Sprintf("w7a3-shared-%d", time.Now().UnixNano())
	profID, err := m.pg.SaveProfile(&db.LLMProfile{
		Name:            profName,
		Format:          "openai",
		BaseURL:         srv.URL,
		APIKey:          "prod-key",
		Model:           "gpt-prod",
		ReasoningEffort: "high",
		RatePerSecond:   0.5,
		Streaming:       false,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s.invalidateProfileAgents()
		_ = m.pg.DeleteProfile(profID)
	})

	prodBase, prodCfg, ok := s.providerForProfile(profID)
	if !ok {
		t.Fatal("providerForProfile failed")
	}
	prodCfg.ProfileID = profID
	prodDerived := s.applyEffortOverride(prodBase, prodCfg, "low")
	prodBaseSR := unwrapSharedProviderResources(prodBase)
	prodDerivedSR := unwrapSharedProviderResources(prodDerived)
	if prodBaseSR == nil || prodDerivedSR == nil {
		t.Fatalf("expected shared resources on production base/derived (%v/%v)", prodBaseSR != nil, prodDerivedSR != nil)
	}
	if prodDerivedSR.SharedTransport() != prodBaseSR.SharedTransport() {
		t.Fatal("production derived provider did not share base *http.Transport")
	}
	if prodDerivedSR.SharedRateLimiter() != prodBaseSR.SharedRateLimiter() {
		t.Fatal("production derived provider did not share base *agent.RateLimiter")
	}
	beforeCalls := upstreamCalls.Load()
	if _, _, _, err := prodBase.Complete(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("prod-one")}}); err != nil {
		t.Fatalf("prod base complete: %v", err)
	}
	shortCtx2, cancel2 := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel2()
	if _, _, _, err := prodDerived.Complete(shortCtx2, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("prod-two")}}); err == nil {
		t.Fatal("expected production derived provider to share rate limiter with prod base")
	}
	if upstreamCalls.Load() != beforeCalls+1 {
		t.Fatalf("expected 1 new upstream call, got %d", upstreamCalls.Load()-beforeCalls)
	}
}

func TestTaskLLMRuntimeEffortPrecedenceAndChatEffort(t *testing.T) {
	ClearEffortProviderCache()
	t.Cleanup(ClearEffortProviderCache)

	var (
		mu      sync.Mutex
		efforts []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		eff, _ := body["reasoning_effort"].(string)
		efforts = append(efforts, eff)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":2}}`))
	}))
	defer srv.Close()

	takeEfforts := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := append([]string(nil), efforts...)
		efforts = nil
		return out
	}

	m, s := newTestServer(t)
	s.provByProfile = map[int64]*provEntry{}
	s.profChatAgents = map[int64]*agent.ChatAgent{}
	s.taskAgents = map[string]*taskAgentBundle{}

	oldAugment, oldResolve, oldPrompt, oldStore := agent.ToolAugment, agent.ToolResolve, agent.PromptOverride, agent.OpenRunStore
	agent.ToolAugment, agent.ToolResolve, agent.PromptOverride = nil, nil, nil
	agent.OpenRunStore = func(context.Context, agent.RunInfo) (*db.DB, error) { return m.pg, nil }
	t.Cleanup(func() {
		agent.ToolAugment, agent.ToolResolve, agent.PromptOverride, agent.OpenRunStore = oldAugment, oldResolve, oldPrompt, oldStore
		s.invalidateProfileAgents()
	})

	explicitID, err := m.pg.SaveProfile(&db.LLMProfile{
		Name:            fmt.Sprintf("w7a3-explicit-%d", time.Now().UnixNano()),
		Format:          "openai",
		BaseURL:         srv.URL,
		APIKey:          "key-explicit",
		Model:           "gpt-explicit",
		ReasoningEffort: "high",
		Streaming:       false,
	})
	if err != nil {
		t.Fatal(err)
	}
	unsetID, err := m.pg.SaveProfile(&db.LLMProfile{
		Name:            fmt.Sprintf("w7a3-unset-%d", time.Now().UnixNano()),
		Format:          "openai",
		BaseURL:         srv.URL,
		APIKey:          "key-unset",
		Model:           "gpt-unset",
		ReasoningEffort: "",
		Streaming:       false,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = m.pg.DeleteProfile(explicitID)
		_ = m.pg.DeleteProfile(unsetID)
	})

	// 1. Task pinned to operator-configured effort="high": HasConfiguredEffort is
	// true and Planner role default ("medium") must NOT overwrite "high", while
	// an explicit subagent effort="low" override still applies.
	taskHigh, err := m.CreateTaskWithOptions("explicit effort task", "verify precedence", db.TaskCreateOptions{
		LLMProfileIDs: []int64{explicitID},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(taskHigh.ID, DeleteTaskOptions{}) })

	plannerHighRT := &taskLLMRuntime{s: s, taskID: taskHigh.ID, agentKey: "planner"}
	if !plannerHighRT.HasConfiguredEffort() || plannerHighRT.ConfiguredEffort() != "high" {
		t.Fatalf("expected HasConfiguredEffort=true/high, got %v/%q", plannerHighRT.HasConfiguredEffort(), plannerHighRT.ConfiguredEffort())
	}
	plHigh := agent.NewPlanner(plannerHighRT, "task-router", m.dir, nil, 10000, 1)
	plHigh.SetNonStreaming(func() bool { return true })
	taskHighNum, _ := parseTaskID(taskHigh.ID)
	if _, _, err := plHigh.Plan(t.Context(), taskHighNum, m.Assets(), taskHigh.Store, taskHigh.Goal, nil, nil); err != nil {
		t.Fatalf("planner explicit effort run: %v", err)
	}
	gotHigh := takeEfforts()
	if len(gotHigh) == 0 || gotHigh[0] != "high" {
		t.Fatalf("planner overwrote operator effort=high: wire efforts=%v", gotHigh)
	}

	// Explicit subagent override (effort="low") still wins over profile="high".
	workerHighRT := &taskLLMRuntime{s: s, taskID: taskHigh.ID, agentKey: "worker"}
	overrideCtx := agent.WithRunInfo(t.Context(), agent.RunInfo{ReasoningEffort: "low"})
	if _, _, _, err := workerHighRT.Complete(overrideCtx, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("probe")}}); err != nil {
		t.Fatalf("worker explicit override: %v", err)
	}
	gotOverride := takeEfforts()
	if len(gotOverride) != 1 || gotOverride[0] != "low" {
		t.Fatalf("explicit subagent effort=low did not apply: wire efforts=%v", gotOverride)
	}

	// 2. Task pinned to unset effort="": HasConfiguredEffort is false and role
	// default ("medium" for planner) applies on the wire.
	taskUnset, err := m.CreateTaskWithOptions("unset effort task", "verify role default", db.TaskCreateOptions{
		LLMProfileIDs: []int64{unsetID},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(taskUnset.ID, DeleteTaskOptions{}) })

	plannerUnsetRT := &taskLLMRuntime{s: s, taskID: taskUnset.ID, agentKey: "planner"}
	if plannerUnsetRT.HasConfiguredEffort() || plannerUnsetRT.ConfiguredEffort() != "" {
		t.Fatalf("expected HasConfiguredEffort=false/empty, got %v/%q", plannerUnsetRT.HasConfiguredEffort(), plannerUnsetRT.ConfiguredEffort())
	}
	plUnset := agent.NewPlanner(plannerUnsetRT, "task-router", m.dir, nil, 10000, 1)
	plUnset.SetNonStreaming(func() bool { return true })
	taskUnsetNum, _ := parseTaskID(taskUnset.ID)
	if _, _, err := plUnset.Plan(t.Context(), taskUnsetNum, m.Assets(), taskUnset.Store, taskUnset.Goal, nil, nil); err != nil {
		t.Fatalf("planner unset effort run: %v", err)
	}
	gotDefault := takeEfforts()
	if len(gotDefault) == 0 || gotDefault[0] != "medium" {
		t.Fatalf("planner default role effort=medium not applied: wire efforts=%v", gotDefault)
	}

	// 3. ChatAgent wired through chatAgentForProfile: unset effort gets role
	// defaults (reporter -> low), configured effort="high" stays "high".
	caUnset := s.chatAgentForProfile(unsetID)
	if caUnset == nil {
		t.Fatal("chatAgentForProfile(unset) returned nil")
	}
	if _, err := caUnset.Chat(t.Context(), "reporter", "w7a3-chat-unset", "write report", 1, time.Minute, false, nil); err != nil {
		t.Fatalf("chat unset reporter: %v", err)
	}
	gotChatUnset := takeEfforts()
	if len(gotChatUnset) == 0 || gotChatUnset[0] != "low" {
		t.Fatalf("chat reporter default effort=low not applied: wire efforts=%v", gotChatUnset)
	}

	caHigh := s.chatAgentForProfile(explicitID)
	if caHigh == nil {
		t.Fatal("chatAgentForProfile(explicit) returned nil")
	}
	if _, err := caHigh.Chat(t.Context(), "reporter", "w7a3-chat-high", "write report", 1, time.Minute, false, nil); err != nil {
		t.Fatalf("chat explicit reporter: %v", err)
	}
	gotChatHigh := takeEfforts()
	if len(gotChatHigh) == 0 || gotChatHigh[0] != "high" {
		t.Fatalf("chat reporter overwrote operator effort=high: wire efforts=%v", gotChatHigh)
	}
}

func TestWave56UpgradedDBMigrationsPromptsUnbindsAndPassiveScan(t *testing.T) {
	m, s := newTestServer(t)
	pg := m.pg
	s.seedCatalog(buildDomainReg(m.Assets()))

	// 1. Prompt reseeds for all 8 built-in roles append Wave 5/6 defaults and
	// preserve older versions in prompt history.
	roleFlags := map[string]string{
		"goals":                  "goals_prompt_wave5_6_v2",
		"mainagent":              "mainagent_prompt_wave5_6_v3",
		"planner":                "planner_prompt_wave5_6_v4",
		"worker":                 "worker_prompt_wave5_6_v6",
		"auto":                   "auto_prompt_wave5_6_v1",
		"pentest":                "pentest_prompt_wave5_6_v1",
		"reporter":               "reporter_prompt_wave5_6_v1",
		db.FindingRetestAgentKey: "retester_prompt_wave5_6_v3",
	}
	beforeVersions := map[string]int{}
	for key, flag := range roleFlags {
		a, err := pg.GetAgentByKey(key)
		if err != nil || a == nil {
			t.Fatalf("agent %s missing: %v", key, err)
		}
		if _, err := pg.SavePrompt(a.ID, "legacy wave4 prompt for "+key, "legacy", "test"); err != nil {
			t.Fatalf("save legacy prompt for %s: %v", key, err)
		}
		vers, err := pg.ListPromptVersions(a.ID)
		if err != nil {
			t.Fatal(err)
		}
		beforeVersions[key] = len(vers)
		if _, err := pg.Exec(`DELETE FROM settings WHERE key=$1`, flag); err != nil {
			t.Fatal(err)
		}
	}

	s.runOrchestrationMigrations()
	if err := s.runFindingRetesterMigrations(); err != nil {
		t.Fatal(err)
	}

	for key, flag := range roleFlags {
		a, _ := pg.GetAgentByKey(key)
		cur, err := pg.CurrentPrompt(a.ID)
		if err != nil {
			t.Fatalf("current prompt %s: %v", key, err)
		}
		want := defaultPromptForAgent(key)
		if cur != want {
			t.Fatalf("%s prompt was not upgraded to Wave 5/6 default", key)
		}
		vers, _ := pg.ListPromptVersions(a.ID)
		if len(vers) != beforeVersions[key]+1 {
			t.Fatalf("%s history length=%d, want %d (old version preserved)", key, len(vers), beforeVersions[key]+1)
		}
		if v, _, _ := pg.GetSetting(flag); v != "true" {
			t.Fatalf("flag %s=%q, want true", flag, v)
		}
	}

	// Second run must be an idempotent no-op.
	s.runOrchestrationMigrations()
	if err := s.runFindingRetesterMigrations(); err != nil {
		t.Fatal(err)
	}
	for key := range roleFlags {
		a, _ := pg.GetAgentByKey(key)
		vers, _ := pg.ListPromptVersions(a.ID)
		if len(vers) != beforeVersions[key]+1 {
			t.Fatalf("%s re-run duplicated version: got %d, want %d", key, len(vers), beforeVersions[key]+1)
		}
	}

	// 2. Stale DB bindings unbind migration removes retired bindings once.
	_ = pg.SeedTool("list_goals", "legacy list_goals", json.RawMessage(`{"type":"object","properties":{}}`), json.RawMessage(`["planner"]`))
	if err := pg.AddAgentToToolBinding("planner", []string{"graph_overview", "list_goals", "checkpoint_context"}); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"reporter", db.FindingRetestAgentKey, "goals"} {
		if err := pg.AddAgentToToolBinding(role, []string{"checkpoint_context"}); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = pg.Exec(`DELETE FROM settings WHERE key='unbind_stale_builtin_tools_v1'`)
	s.unbindStaleBuiltinTools()

	for _, toolKey := range []string{"graph_overview", "list_goals", "checkpoint_context"} {
		row, err := pg.GetTool(toolKey)
		if err != nil || row == nil {
			t.Fatalf("missing tool %s: %v", toolKey, err)
		}
		if contains(row.Agents, "planner") {
			t.Fatalf("%s still bound to planner after unbind_stale_builtin_tools_v1: %v", toolKey, row.Agents)
		}
	}
	cpRow, _ := pg.GetTool("checkpoint_context")
	for _, role := range []string{"reporter", db.FindingRetestAgentKey, "goals"} {
		if contains(cpRow.Agents, role) {
			t.Fatalf("checkpoint_context still bound to %s: %v", role, cpRow.Agents)
		}
	}
	if !contains(cpRow.Agents, "worker") {
		t.Fatalf("checkpoint_context unexpectedly unbound from worker: %v", cpRow.Agents)
	}

	// 3. domainReg injection guard: even if graph_overview is still bound to
	// planner in DB, ToolResolve must NOT re-inject task-less domainReg copies
	// into planner, while auto still gets insert_assets from domainReg.
	savedResolve, savedPolicy := agent.ToolResolve, agent.FindingTrafficBindingEnabled
	t.Cleanup(func() { agent.ToolResolve, agent.FindingTrafficBindingEnabled = savedResolve, savedPolicy })
	if err := pg.AddAgentToToolBinding("planner", []string{"graph_overview"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.RemoveAgentFromTool("planner", "graph_overview") })

	installToolResolver(pg, buildDomainReg(m.Assets()), pg)
	ts := agent.NewToolSet(nil, "planner")
	plResolved := agent.ToolResolve(t.Context(), "planner", ts.PlannerTools())
	for _, tool := range plResolved {
		if tool.Name() == "graph_overview" || tool.Name() == "list_goals" {
			t.Fatalf("task-less domainReg tool %s leaked into planner", tool.Name())
		}
	}
	autoResolved := agent.ToolResolve(t.Context(), "auto", nil)
	foundInsertAssets := false
	for _, tool := range autoResolved {
		if tool.Name() == "insert_assets" {
			foundInsertAssets = true
		}
	}
	if !foundInsertAssets {
		t.Fatal("auto lost domainReg insert_assets injection")
	}

	// 4. traffic_passive_scan default binding migration adds planner and pentest
	// once while preserving later operator unbindings.
	psRow, err := pg.GetTool("traffic_passive_scan")
	if err != nil || psRow == nil {
		t.Fatalf("traffic_passive_scan row missing: %v", err)
	}
	if err := pg.UpdateTool("traffic_passive_scan", psRow.Description, psRow.Schema, json.RawMessage(`["worker"]`), true); err != nil {
		t.Fatal(err)
	}
	_, _ = pg.Exec(`DELETE FROM settings WHERE key='bind_traffic_passive_scan_v1'`)
	s.seedTrafficPassiveScanBindings()

	psRow, _ = pg.GetTool("traffic_passive_scan")
	for _, role := range []string{"worker", "planner", "pentest"} {
		if !contains(psRow.Agents, role) {
			t.Fatalf("traffic_passive_scan missing %s binding: %v", role, psRow.Agents)
		}
	}
	if err := pg.RemoveAgentFromTool("planner", "traffic_passive_scan"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.AddAgentToToolBinding("planner", []string{"traffic_passive_scan"}) })
	s.seedTrafficPassiveScanBindings()
	psRow, _ = pg.GetTool("traffic_passive_scan")
	if contains(psRow.Agents, "planner") {
		t.Fatal("one-time bind_traffic_passive_scan_v1 undid a later operator unbinding")
	}
}

func TestRetesterTaskCredentialsToolAndBinding(t *testing.T) {
	m, s := newTestServer(t)
	pg := m.pg
	savedAugment, savedResolve, savedPolicy := agent.ToolAugment, agent.ToolResolve, agent.FindingTrafficBindingEnabled
	t.Cleanup(func() {
		agent.ToolAugment, agent.ToolResolve, agent.FindingTrafficBindingEnabled = savedAugment, savedResolve, savedPolicy
	})

	wireAgentAugment(pg, t.TempDir(), s.hostTools)
	s.seedCatalog(buildDomainReg(m.Assets()))

	// Verify list_task_credentials is bound to retester by migration.
	credRow, err := pg.GetTool("list_task_credentials")
	if err != nil || credRow == nil {
		t.Fatalf("list_task_credentials row missing: %v", err)
	}
	if !contains(credRow.Agents, db.FindingRetestAgentKey) {
		t.Fatalf("list_task_credentials missing retester binding: %v", credRow.Agents)
	}

	taskA, err := m.CreateTask("retest cred A", "goal A", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	taskB, err := m.CreateTask("retest cred B", "goal B", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.DeleteTask(taskA.ID, DeleteTaskOptions{})
		_, _ = m.DeleteTask(taskB.ID, DeleteTaskOptions{})
	})
	taskAID, _ := parseTaskID(taskA.ID)
	taskBID, _ := parseTaskID(taskB.ID)

	if _, err := pg.UpsertTaskCredential(taskAID, db.TaskCredentialInput{
		Domain: "app.example.test", Username: "alice", Password: "secret-a", Source: "user",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.UpsertTaskCredential(taskBID, db.TaskCredentialInput{
		Domain: "other.example.test", Username: "bob", Password: "secret-b", Source: "user",
	}); err != nil {
		t.Fatal(err)
	}

	findingID, err := pg.AddFinding(taskAID, 0, "idor", "IDOR", "high", "summary", "proof", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	retest, conv, _, err := pg.CreateFindingRetest(t.Context(), findingID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM conversations WHERE id=$1`, conv.ID)
		_, _ = pg.DeleteFinding(findingID)
	})
	_ = retest

	// Retester receives a task-scoped list_task_credentials tool that returns
	// only Task A's credentials and rejects non-retest contexts.
	retestTools, _, cleanupRetest := agent.AugmentTools(t.Context(), db.FindingRetestAgentKey, nil)
	defer cleanupRetest()
	var credTool actool.CoreTool
	credCount := 0
	for _, tool := range retestTools {
		if tool.Name() == "list_task_credentials" {
			credTool = tool
			credCount++
		}
	}
	if credCount != 1 || credTool == nil {
		t.Fatalf("retester list_task_credentials count=%d, want 1", credCount)
	}
	if !credTool.IsReadOnly(nil) || !credTool.IsConcurrencySafe(nil) {
		t.Fatal("retester list_task_credentials must be read-only and concurrent")
	}

	resNoCtx, err := credTool.Call(t.Context(), json.RawMessage(`{}`), nil)
	if err != nil || !resNoCtx.IsError {
		t.Fatalf("expected error without retest context, got err=%v res=%+v", err, resNoCtx)
	}

	resOK, err := credTool.Call(intercept.WithConvID(t.Context(), conv.ID), json.RawMessage(`{}`), nil)
	if err != nil || resOK.IsError {
		t.Fatalf("retester list_task_credentials failed: err=%v res=%+v", err, resOK)
	}
	body := resOK.Flatten()
	if !strings.Contains(body, "alice") || !strings.Contains(body, "secret-a") {
		t.Fatalf("retester list_task_credentials missing task A credential: %s", body)
	}
	if strings.Contains(body, "bob") || strings.Contains(body, "secret-b") {
		t.Fatalf("retester list_task_credentials leaked task B credential: %s", body)
	}

	// Worker must still have exactly one list_task_credentials tool (no duplicate).
	workerTS := agent.NewToolSet(taskA.Store, "worker")
	workerTS.SetTaskID(taskAID)
	workerTools, _, cleanupWorker := agent.AugmentTools(t.Context(), "worker", workerTS.WorkerTools())
	defer cleanupWorker()
	workerCredCount := 0
	for _, tool := range workerTools {
		if tool.Name() == "list_task_credentials" {
			workerCredCount++
		}
	}
	if workerCredCount != 1 {
		t.Fatalf("worker list_task_credentials count=%d, want 1", workerCredCount)
	}
}

func TestPostRetestReporterPerAgentBindingAndSinglePassDeferral(t *testing.T) {
	s, _ := newRetestServer(t)
	s.provByProfile = map[int64]*provEntry{}
	s.profChatAgents = map[int64]*agent.ChatAgent{}
	s.triggerQ = map[string][]triggeredRun{}
	s.triggerActive = map[string]int{}
	s.triggerCfg = map[string]triggerBehavior{}

	if _, err := s.m.pg.Exec(`DELETE FROM settings WHERE key='reporter_agent_seed_v1'`); err != nil {
		t.Fatal(err)
	}
	s.seedReporterAgent()
	if _, err := s.m.pg.Exec(`UPDATE agents SET enabled=true WHERE key='reporter'`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.m.pg.Exec(`UPDATE agents SET enabled=true, llm_profile_id=NULL WHERE key='reporter'`)
		s.invalidateProfileAgents()
	})

	// Part 1: maybeRefreshReporterAfterRetest + StartTriggeredRun must work when
	// s.chatAgent == nil and ONLY a per-agent LLM profile is bound to reporter.
	var reporterHits atomic.Int32
	reporterDone := make(chan struct{}, 2)
	reporterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reporterHits.Add(1)
		select {
		case reporterDone <- struct{}{}:
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"post-retest report saved"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3}}`))
	}))
	defer reporterSrv.Close()

	profID, err := s.m.pg.SaveProfile(&db.LLMProfile{
		Name:      fmt.Sprintf("w7a3-reporter-only-%d", time.Now().UnixNano()),
		Format:    "openai",
		BaseURL:   reporterSrv.URL,
		APIKey:    "reporter-key",
		Model:     "gpt-reporter",
		Streaming: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.m.pg.Exec(`UPDATE agents SET llm_profile_id=NULL WHERE key='reporter'`)
		s.invalidateProfileAgents()
		_ = s.m.pg.DeleteProfile(profID)
	})
	if err := s.m.pg.SetAgentLLMProfile("reporter", &profID); err != nil {
		t.Fatal(err)
	}
	s.cfgMu.Lock()
	s.chatAgent = nil
	s.cfgMu.Unlock()

	task, err := s.m.pg.CreateTask("per-agent reporter", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.m.pg.DeleteTask(task.ID) })

	oldAuto := s.m.pg.GetBool(settingFindingRetestAuto, true)
	_ = s.m.pg.SetBool(settingFindingRetestAuto, false)
	t.Cleanup(func() { _ = s.m.pg.SetBool(settingFindingRetestAuto, oldAuto) })

	recorded, err := s.evidenceStore().Record(t.Context(), db.RecordFindingInput{
		TaskID:        task.ID,
		ExplorationID: task.ExplorationID,
		Worker:        "Worker-1",
		VulnClass:     "sqli",
		Name:          "SQL Injection",
		Severity:      "high",
		Summary:       "SQLi in id parameter",
		Evidence:      "GET /item?id=1'",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.m.pg.Exec(`DELETE FROM conversations WHERE agent_key='reporter' AND title LIKE $1`,
			fmt.Sprintf("Post-retest report · finding#%d%%", recorded.FindingID))
		_, _ = s.m.pg.Exec(`DELETE FROM conversations WHERE id IN (SELECT conversation_id FROM finding_retests WHERE finding_id=$1)`, recorded.FindingID)
		_, _ = s.m.pg.DeleteFinding(recorded.FindingID)
	})

	retest, conv, _, err := s.m.pg.CreateFindingRetest(t.Context(), recorded.FindingID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`DELETE FROM settings WHERE key=$1`, retestReporterRefreshKey(retest.ID)) })
	if _, err := s.m.pg.StartFindingRetest(t.Context(), retest.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.RecordFindingRetestResult(t.Context(), conv.ID, db.FindingRetestResult{
		Verdict: "inconclusive", Summary: "no auth", Evidence: "401",
	}); err != nil {
		t.Fatal(err)
	}
	s.finishRetest(retest.ID, "completed", "")

	select {
	case <-reporterDone:
	case <-time.After(3 * time.Second):
		t.Fatal("per-agent bound reporter did not execute without global chatAgent")
	}
	waitRetestIdle(t, s)
	if reporterHits.Load() != 1 {
		t.Fatalf("reporter hits=%d, want 1", reporterHits.Load())
	}

	// Part 2: Single-pass candidate deferral vs immediate fallback in Scheduler.fireToolCalls.
	setRetestProvider(s, retestProvider{complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("ok")}}, "end_turn", llm.Usage{}, nil
	}})

	runFire := func(autoOn bool, output string) []firedRun {
		t.Helper()
		if err := s.m.pg.SetBool(settingFindingRetestAuto, autoOn); err != nil {
			t.Fatal(err)
		}
		store := &fakeSchedStore{
			toolCalls: []db.TaskEvent{{
				NodeID:     10,
				TaskID:     task.ID,
				Tool:       "report_finding",
				ToolOutput: output,
			}},
			triggers: []*db.AgentTrigger{
				{ID: 1, AgentKey: "reporter", OnToolCall: true, ToolNames: []string{"report_finding"}},
				{ID: 2, AgentKey: "watcher", OnToolCall: true, ToolNames: []string{"report_finding"}},
			},
		}
		var fired []firedRun
		sc := &Scheduler{
			s:  s,
			pg: store,
			start: func(agentKey, title, message string, taskID int64, mergeable bool, taskDesc, taskGoal string) {
				fired = append(fired, firedRun{agentKey, title, message, taskID, mergeable, taskDesc, taskGoal})
			},
		}
		sc.fireToolCalls(store.triggers)
		if store.state[schedKeyLastToolCall] != "10" {
			t.Fatalf("watermark=%q, want 10", store.state[schedKeyLastToolCall])
		}
		return fired
	}

	// Auto-retest enabled + ready + queued -> reporter deferred, non-reporter watcher still fires.
	deferred := runFire(true, "finding recorded: 99\n{\"finding_id\":\"1\",\"finding_node_id\":\"99\",\"auto_retest\":\"queued\"}")
	if len(deferred) != 1 || deferred[0].agentKey != "watcher" {
		t.Fatalf("expected only watcher to fire when reporter deferred, got %+v", deferred)
	}

	// Auto-retest disabled -> falls back to immediate reporter + watcher.
	fallbackOff := runFire(false, "finding recorded: 99\n{\"finding_id\":\"1\",\"finding_node_id\":\"99\",\"auto_retest\":\"disabled\"}")
	if len(fallbackOff) != 2 || fallbackOff[0].agentKey != "reporter" || fallbackOff[1].agentKey != "watcher" {
		t.Fatalf("expected immediate reporter fallback when auto-retest disabled, got %+v", fallbackOff)
	}

	// Auto-retest enabled globally, but finding reported skipped -> falls back to immediate reporter.
	fallbackSkipped := runFire(true, "finding recorded: 99\n{\"finding_id\":\"1\",\"finding_node_id\":\"99\",\"auto_retest\":\"skipped:retest model is unavailable\"}")
	if len(fallbackSkipped) != 2 || fallbackSkipped[0].agentKey != "reporter" {
		t.Fatalf("expected immediate reporter fallback when auto_retest skipped, got %+v", fallbackSkipped)
	}

	// Auto-retest enabled globally, but retester disabled -> retestReady fails -> immediate reporter fallback.
	if _, err := s.m.pg.Exec(`UPDATE agents SET enabled=false WHERE key=$1`, db.FindingRetestAgentKey); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.pg.Exec(`UPDATE agents SET enabled=true WHERE key=$1`, db.FindingRetestAgentKey) })
	fallbackNotReady := runFire(true, "finding recorded: 99\n{\"finding_id\":\"1\",\"finding_node_id\":\"99\",\"auto_retest\":\"queued\"}")
	if len(fallbackNotReady) != 2 || fallbackNotReady[0].agentKey != "reporter" {
		t.Fatalf("expected immediate reporter fallback when retester unavailable, got %+v", fallbackNotReady)
	}
}
