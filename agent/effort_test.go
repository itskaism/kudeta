// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/itskaism/kudeta/db"
)

func TestDefaultEffortForRole(t *testing.T) {
	cases := map[string]string{
		"goals":       "low",
		"reporter":    "low",
		"compactor":   "low",
		"planner":     "medium",
		"worker":      "medium",
		"mainagent":   "medium",
		"auto":        "medium",
		"retester":    "high",
		"pentest":     "high",
		"  GOALS ":    "low",
		"Retester":    "high",
		"custom-role": "",
		"":            "",
	}
	for role, want := range cases {
		if got := DefaultEffortForRole(role); got != want {
			t.Errorf("DefaultEffortForRole(%q) = %q, want %q", role, got, want)
		}
	}
}

type recordingEffortProvider struct {
	mu               sync.Mutex
	configuredEffort string
	requestedEfforts []string
	seenCtxEfforts   []string
	seenThinkings    []string
	reply            string
}

func (p *recordingEffortProvider) ConfiguredEffort() string {
	return p.configuredEffort
}

func (p *recordingEffortProvider) ProviderForEffort(effort string) llm.Provider {
	p.mu.Lock()
	p.requestedEfforts = append(p.requestedEfforts, effort)
	p.mu.Unlock()
	return &effortBoundChild{parent: p}
}

func (p *recordingEffortProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.mu.Lock()
	p.seenCtxEfforts = append(p.seenCtxEfforts, ReasoningEffortFrom(ctx))
	p.seenThinkings = append(p.seenThinkings, req.Thinking)
	reply := p.reply
	p.mu.Unlock()
	if reply == "" {
		reply = "ok"
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(reply)}}, "end_turn", llm.Usage{}, nil
}

func (p *recordingEffortProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		msg, stop, _, err := p.Complete(ctx, req)
		if err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		if txt := msg.Text(); txt != "" {
			if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: txt}, nil) {
				return
			}
		}
		if !yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: stop}, nil) {
			return
		}
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

type effortBoundChild struct {
	parent *recordingEffortProvider
}

func (c *effortBoundChild) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return c.parent.Complete(ctx, req)
}

func (c *effortBoundChild) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return c.parent.Stream(ctx, req)
}

// plainMockProvider does not implement EffortProvider and must pass through untouched.
type plainMockProvider struct {
	seenThinking string
	seenEffort   string
}

func (p *plainMockProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.seenThinking = req.Thinking
	p.seenEffort = ReasoningEffortFrom(ctx)
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("plain-ok")}}, "end_turn", llm.Usage{}, nil
}

func (p *plainMockProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		msg, stop, _, err := p.Complete(ctx, req)
		if err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: msg.Text()}, nil) {
			return
		}
		if !yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: stop}, nil) {
			return
		}
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

func TestApplyRoleEffortPrecedenceAndMockSafety(t *testing.T) {
	// 1. Role default applies when no operator or explicit override is present.
	ep := &recordingEffortProvider{}
	ctx, derived := applyRoleEffort(context.Background(), ep, "goals", "")
	if derived == ep {
		t.Fatal("expected derived EffortProvider for goals")
	}
	if got := ReasoningEffortFrom(ctx); got != "low" {
		t.Fatalf("ctx effort = %q, want low", got)
	}
	if len(ep.requestedEfforts) != 1 || ep.requestedEfforts[0] != "low" {
		t.Fatalf("requestedEfforts = %v, want [low]", ep.requestedEfforts)
	}

	// 2. Operator-configured profile effort is NOT overridden by role fallback.
	opConfigured := &recordingEffortProvider{configuredEffort: "high"}
	ctx2, derived2 := applyRoleEffort(context.Background(), opConfigured, "goals", "")
	if derived2 != opConfigured {
		t.Fatal("role fallback must not override operator-configured profile effort")
	}
	if got := ReasoningEffortFrom(ctx2); got != "" {
		t.Fatalf("ctx effort = %q, want empty when profile effort is pinned", got)
	}
	if len(opConfigured.requestedEfforts) != 0 {
		t.Fatalf("unexpected ProviderForEffort call: %v", opConfigured.requestedEfforts)
	}

	// 3. Explicit RunInfo override DOES override both role default and operator profile.
	explicitCtx := WithRunInfo(context.Background(), RunInfo{ReasoningEffort: "max"})
	ctx3, derived3 := applyRoleEffort(explicitCtx, opConfigured, "goals", "")
	if derived3 == opConfigured {
		t.Fatal("explicit RunInfo override should invoke ProviderForEffort")
	}
	if got := ReasoningEffortFrom(ctx3); got != "max" {
		t.Fatalf("ctx effort = %q, want max", got)
	}
	if len(opConfigured.requestedEfforts) != 1 || opConfigured.requestedEfforts[0] != "max" {
		t.Fatalf("requestedEfforts = %v, want [max]", opConfigured.requestedEfforts)
	}

	// 4. Explicit argument overrides existing RunInfo effort.
	ctx4, _ := applyRoleEffort(explicitCtx, ep, "worker", "low")
	if got := ReasoningEffortFrom(ctx4); got != "low" {
		t.Fatalf("explicit arg lost to RunInfo: got %q want low", got)
	}

	// 5. Unknown role leaves provider and context untouched.
	epUnknown := &recordingEffortProvider{}
	ctx5, derived5 := applyRoleEffort(context.Background(), epUnknown, "custom-agent", "")
	if derived5 != epUnknown || ReasoningEffortFrom(ctx5) != "" || len(epUnknown.requestedEfforts) != 0 {
		t.Fatalf("unknown role should leave provider untouched: effort=%q calls=%v", ReasoningEffortFrom(ctx5), epUnknown.requestedEfforts)
	}

	// 6. Plain mock provider without EffortProvider is returned untouched.
	mock := &plainMockProvider{}
	_, gotMock := applyRoleEffort(context.Background(), mock, "reporter", "")
	if gotMock != mock {
		t.Fatal("plain mock provider was unexpectedly wrapped or replaced")
	}
}

func TestManagedProviderForEffortWireAndSharing(t *testing.T) {
	var mu sync.Mutex
	var openAIEfforts []any
	openAISrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		openAIEfforts = append(openAIEfforts, body["reasoning_effort"])
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`)
	}))
	defer openAISrv.Close()

	base, err := (Config{
		Format:        llm.FormatOpenAI,
		BaseURL:       openAISrv.URL,
		APIKey:        "test-key",
		Model:         "gpt-5",
		RatePerSecond: 10,
	}).NewProvider()
	if err != nil {
		t.Fatal(err)
	}
	mp := base.(*managedProvider)
	low1 := mp.ProviderForEffort("low")
	low2 := mp.ProviderForEffort("LOW")
	if low1 == base {
		t.Fatal("expected derived low-effort provider")
	}
	if low1 != low2 {
		t.Fatal("expected cached derived provider on repeated lookup")
	}
	lowMP := low1.(*managedProvider)
	if lowMP.SharedTransport() != mp.SharedTransport() || lowMP.SharedRateLimiter() != mp.SharedRateLimiter() {
		t.Fatal("derived provider must share base transport and rate limiter")
	}
	if _, _, _, err := low1.Complete(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hi")}}); err != nil {
		t.Fatalf("low effort Complete failed: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(openAIEfforts) != 1 || openAIEfforts[0] != "low" {
		t.Fatalf("wire reasoning_effort = %v, want [low]", openAIEfforts)
	}
}

func TestRoleEffortWiredInGoalsCompactorChatAndSpawnAgent(t *testing.T) {
	prevAugment, prevResolve, prevStore := ToolAugment, ToolResolve, OpenRunStore
	ToolAugment, ToolResolve, OpenRunStore = nil, nil, nil
	t.Cleanup(func() {
		ToolAugment, ToolResolve, OpenRunStore = prevAugment, prevResolve, prevStore
	})

	// 1. DecomposeGoalsWithProvider defaults to "low" and respects explicit override.
	goalsEP := &recordingEffortProvider{reply: "done"}
	DecomposeGoalsWithProvider(context.Background(), goalsEP, t.TempDir(), "test goal", "", nil, nil, 0, true, 0, nil)
	if len(goalsEP.requestedEfforts) != 1 || goalsEP.requestedEfforts[0] != "low" {
		t.Fatalf("DecomposeGoals effort = %v, want [low]", goalsEP.requestedEfforts)
	}
	goalsOverride := &recordingEffortProvider{reply: "done"}
	DecomposeGoalsWithProvider(WithRunInfo(context.Background(), RunInfo{ReasoningEffort: "high"}), goalsOverride, t.TempDir(), "test goal", "", nil, nil, 0, true, 0, nil)
	if len(goalsOverride.requestedEfforts) != 1 || goalsOverride.requestedEfforts[0] != "high" {
		t.Fatalf("DecomposeGoals override effort = %v, want [high]", goalsOverride.requestedEfforts)
	}

	// 2. Compactor.compress defaults to "low" while preserving Thinking="disabled" and plain mock safety.
	compEP := &recordingEffortProvider{reply: "compressed body"}
	comp := NewCompactor(compEP, "m")
	g := newColdGraph([]cgNode{{ID: 1, Kind: db.KindFact, State: "confirmed"}}, nil)
	nodes := map[int64]*db.Node{1: {ID: 1, Kind: db.KindFact, State: "confirmed", Payload: json.RawMessage(`{"summary":"fact 1"}`)}}
	body, err := comp.compress(context.Background(), g, block{Members: []int64{1}}, nodes)
	if err != nil || body != "compressed body" {
		t.Fatalf("Compactor.compress failed: body=%q err=%v", body, err)
	}
	if len(compEP.requestedEfforts) != 1 || compEP.requestedEfforts[0] != "low" {
		t.Fatalf("Compactor effort = %v, want [low]", compEP.requestedEfforts)
	}
	if len(compEP.seenThinkings) != 1 || compEP.seenThinkings[0] != "disabled" {
		t.Fatalf("Compactor Thinking = %v, want [disabled]", compEP.seenThinkings)
	}

	plainComp := &plainMockProvider{}
	if _, err := NewCompactor(plainComp, "m").compress(context.Background(), g, block{Members: []int64{1}}, nodes); err != nil {
		t.Fatalf("plain mock Compactor.compress failed: %v", err)
	}
	if plainComp.seenThinking != "disabled" || plainComp.seenEffort != "low" {
		t.Fatalf("plain mock Compactor saw thinking=%q effort=%q", plainComp.seenThinking, plainComp.seenEffort)
	}

	// 3. ChatAgent.Chat routes reporter->low, retester->high, and explicit override->max.
	for _, tc := range []struct {
		name       string
		role       string
		ctxEffort  string
		wantEffort string
	}{
		{"reporter_default", "reporter", "", "low"},
		{"retester_default", db.FindingRetestAgentKey, "", "high"},
		{"explicit_override", "reporter", "max", "max"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ep := &recordingEffortProvider{reply: "chat-ok"}
			ca := NewChatAgent(ep, "m", t.TempDir(), nil, 100000)
			ca.SetNonStreaming(func() bool { return true })
			ctx := context.Background()
			if tc.ctxEffort != "" {
				ctx = WithRunInfo(ctx, RunInfo{ReasoningEffort: tc.ctxEffort})
			}
			if _, err := ca.Chat(ctx, tc.role, "s1", "hello", 1, time.Minute, false, nil); err != nil {
				t.Fatalf("Chat(%s) failed: %v", tc.role, err)
			}
			if len(ep.requestedEfforts) != 1 || ep.requestedEfforts[0] != tc.wantEffort {
				t.Fatalf("Chat(%s) effort = %v, want [%s]", tc.role, ep.requestedEfforts, tc.wantEffort)
			}
		})
	}

	// 4. spawn_agent defaults omitted effort to DefaultEffortForRole("worker") ("medium"),
	// and preserves an explicit effort argument.
	var capturedEfforts []string
	store := &effortCapturingSpawnStore{
		fakeRuntimeStore: &fakeRuntimeStore{
			agents: map[int64]db.RuntimeAgent{
				1: {ID: 1, Name: "Coordinator", AgentKey: db.RuntimeKeyPlanner, State: db.RuntimeStateRunning},
			},
			byName: map[string]int64{"coordinator": 1},
		},
		onSpawn: func(in db.SpawnRuntimeAgentInput) {
			capturedEfforts = append(capturedEfforts, in.ReasoningEffort)
		},
	}
	prevOverride := runtimeStoreOverride
	runtimeStoreOverride = func(*db.ExplorationStore) runtimeAgentStore { return store }
	t.Cleanup(func() { runtimeStoreOverride = prevOverride })

	ts := NewToolSet(&db.ExplorationStore{}, "Coordinator")
	ctx := WithRunInfo(context.Background(), RunInfo{ExplorationID: 99, AgentID: 1, AgentGeneration: 1})
	if res, err := ts.SpawnAgentTool().Call(ctx, json.RawMessage(`{"name":"default-child","brief":"probe"}`), nil); err != nil || res.IsError {
		t.Fatalf("spawn_agent default failed: err=%v res=%s", err, res.Flatten())
	}
	if res, err := ts.SpawnAgentTool().Call(ctx, json.RawMessage(`{"name":"fast-child","brief":"recon","effort":"low"}`), nil); err != nil || res.IsError {
		t.Fatalf("spawn_agent explicit low failed: err=%v res=%s", err, res.Flatten())
	}
	if len(capturedEfforts) != 2 || capturedEfforts[0] != "medium" || capturedEfforts[1] != "low" {
		t.Fatalf("spawn_agent efforts = %v, want [medium low]", capturedEfforts)
	}
}

type effortCapturingSpawnStore struct {
	*fakeRuntimeStore
	onSpawn func(db.SpawnRuntimeAgentInput)
}

func (s *effortCapturingSpawnStore) SpawnRuntimeAgent(_ db.RuntimeActor, in db.SpawnRuntimeAgentInput) (db.RuntimeAgent, bool, error) {
	if s.onSpawn != nil {
		s.onSpawn(in)
	}
	return db.RuntimeAgent{
		ID: 55, IntentID: 101, Name: in.Name, AgentKey: db.RuntimeKeyWorker,
		State: db.RuntimeStateQueued, ParentID: in.ParentID, ReasoningEffort: in.ReasoningEffort,
	}, true, nil
}

func TestPassiveTrafficGuidanceAndSkillCleanup(t *testing.T) {
	stubPrompt(t, nil)

	recWorker := workerSystem("127.0.0.1:8080", "/ca.pem", "/data", "/work")
	if !strings.Contains(recWorker, "traffic_passive_scan") {
		t.Fatal("recording workerSystem missing traffic_passive_scan guidance")
	}
	if strings.Contains(recWorker, "\u2014") {
		t.Fatal("workerSystem contains em dash")
	}
	if noRec := workerTrafficBlock(false); noRec != "" {
		t.Fatalf("non-recording workerTrafficBlock = %q, want empty", noRec)
	}

	plSys := plannerSystem("test goal", "/data", "/work")
	if !strings.Contains(plSys, "traffic_passive_scan") {
		t.Fatal("plannerSystem missing traffic_passive_scan guidance")
	}
	if strings.Contains(plSys, "\u2014") {
		t.Fatal("plannerSystem contains em dash")
	}

	for _, removed := range []string{"scopesentry", "playwright-cli"} {
		if _, err := os.Stat(filepath.Join("..", "skills", removed)); !os.IsNotExist(err) {
			t.Fatalf("overlapping skill skills/%s still exists (err=%v)", removed, err)
		}
	}
}
