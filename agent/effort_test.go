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
	"sync/atomic"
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
	mu                     sync.Mutex
	configuredEffort       string
	seenExplicitEfforts    []string
	seenRoleDefaultEfforts []string
	seenThinkings          []string
	reply                  string
}

func (p *recordingEffortProvider) ConfiguredEffort() string {
	return p.configuredEffort
}

func (p *recordingEffortProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.mu.Lock()
	p.seenExplicitEfforts = append(p.seenExplicitEfforts, ReasoningEffortFrom(ctx))
	p.seenRoleDefaultEfforts = append(p.seenRoleDefaultEfforts, RoleDefaultEffortFrom(ctx))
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

// testUnwrapProvider simulates production wrapper layers (llmrec.Recorder,
// sidequestion.boundProvider, llmpool.Pool) implementing Unwrap() llm.Provider.
type testUnwrapProvider struct {
	inner llm.Provider
	calls atomic.Int32
}

func (w *testUnwrapProvider) Unwrap() llm.Provider { return w.inner }

func (w *testUnwrapProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	w.calls.Add(1)
	return w.inner.Complete(ctx, req)
}

func (w *testUnwrapProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	w.calls.Add(1)
	return w.inner.Stream(ctx, req)
}

type cyclicProvider struct {
	llm.Provider
}

func (c *cyclicProvider) Unwrap() llm.Provider { return c }

// plainMockProvider does not implement configuredEffortProvider or EffortProvider.
type plainMockProvider struct {
	seenThinking    string
	seenExplicit    string
	seenRoleDefault string
}

func (p *plainMockProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.seenThinking = req.Thinking
	p.seenExplicit = ReasoningEffortFrom(ctx)
	p.seenRoleDefault = RoleDefaultEffortFrom(ctx)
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

func TestApplyRoleEffortPrecedenceUnwrapAndWrapperPreservation(t *testing.T) {
	// 1. Role default attaches RoleDefaultEffort without replacing outer wrappers.
	inner := &recordingEffortProvider{}
	rec := &testUnwrapProvider{inner: inner}
	bound := &testUnwrapProvider{inner: rec}
	pool := &testUnwrapProvider{inner: bound}

	if got := unwrapProvider(pool); got != inner {
		t.Fatalf("unwrapProvider(nested) = %T, want inner", got)
	}
	if hasConfiguredEffort(pool) {
		t.Fatal("hasConfiguredEffort should be false when inner configuredEffort is empty")
	}

	ctx, prov := applyRoleEffort(context.Background(), pool, "goals", "")
	if prov != pool {
		t.Fatal("applyRoleEffort must NOT replace outer wrapper stack")
	}
	if got := RoleDefaultEffortFrom(ctx); got != "low" {
		t.Fatalf("RoleDefaultEffortFrom(ctx) = %q, want low", got)
	}
	if got := ReasoningEffortFrom(ctx); got != "" {
		t.Fatalf("ReasoningEffortFrom(ctx) = %q, want empty for role default", got)
	}

	// 2. Operator-configured profile effort behind nested Unwrap() wrappers is
	// detected, while RoleDefaultEffort is still attached as a non-intrusive
	// fallback so failover successors or rotated pins with unset effort receive
	// the role default without turning into an explicit override.
	pinnedInner := &recordingEffortProvider{configuredEffort: "high"}
	pinnedStack := &testUnwrapProvider{inner: &testUnwrapProvider{inner: &testUnwrapProvider{inner: pinnedInner}}}
	if !hasConfiguredEffort(pinnedStack) {
		t.Fatal("hasConfiguredEffort failed to find configuredEffortProvider through 3 Unwrap() layers")
	}
	ctx2, prov2 := applyRoleEffort(context.Background(), pinnedStack, "goals", "")
	if prov2 != pinnedStack {
		t.Fatal("outer wrapper was replaced on pinned provider")
	}
	if got := RoleDefaultEffortFrom(ctx2); got != "low" {
		t.Fatalf("RoleDefaultEffortFrom(ctx2) = %q, want low", got)
	}
	if got := ReasoningEffortFrom(ctx2); got != "" {
		t.Fatalf("explicit effort unexpectedly set: %q", got)
	}

	// 3. Explicit RunInfo override wins over both role default and operator profile, keeping wrapper intact.
	explicitCtx := WithReasoningEffort(context.Background(), "max")
	ctx3, prov3 := applyRoleEffort(explicitCtx, pinnedStack, "goals", "")
	if prov3 != pinnedStack {
		t.Fatal("outer wrapper was replaced on explicit override")
	}
	if got := ReasoningEffortFrom(ctx3); got != "max" {
		t.Fatalf("ReasoningEffortFrom(ctx3) = %q, want max", got)
	}

	// 4. Explicit argument overrides existing RunInfo effort.
	ctx4, prov4 := applyRoleEffort(explicitCtx, pool, "worker", "low")
	if prov4 != pool {
		t.Fatal("outer wrapper was replaced on explicit arg")
	}
	if got := ReasoningEffortFrom(ctx4); got != "low" {
		t.Fatalf("explicit arg lost to RunInfo: got %q want low", got)
	}

	// 5. Unknown role leaves provider and context untouched.
	ctx5, prov5 := applyRoleEffort(context.Background(), pool, "custom-agent", "")
	if prov5 != pool || RoleDefaultEffortFrom(ctx5) != "" || ReasoningEffortFrom(ctx5) != "" {
		t.Fatalf("unknown role altered ctx/prov: role=%q explicit=%q", RoleDefaultEffortFrom(ctx5), ReasoningEffortFrom(ctx5))
	}

	// 6. Plain mock provider and cyclic wrappers are handled safely.
	mock := &plainMockProvider{}
	ctx6, prov6 := applyRoleEffort(context.Background(), mock, "reporter", "")
	if prov6 != mock || RoleDefaultEffortFrom(ctx6) != "low" {
		t.Fatalf("plain mock handling failed: same=%v role=%q", prov6 == mock, RoleDefaultEffortFrom(ctx6))
	}
	cyc := &cyclicProvider{Provider: mock}
	if hasConfiguredEffort(cyc) {
		t.Fatal("cyclic wrapper should not report configured effort")
	}
	if unwrapProvider(cyc) != cyc {
		t.Fatal("cyclic wrapper should stop without infinite loop")
	}
}

func TestManagedProviderForEffortWireSharingAndContextDelegation(t *testing.T) {
	var mu sync.Mutex
	var openAIEfforts []any
	openAISrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		openAIEfforts = append(openAIEfforts, body["reasoning_effort"])
		mu.Unlock()
		if body["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":null}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`)
	}))
	defer openAISrv.Close()

	// 1. Profile with NO explicit ReasoningEffort honors RoleDefaultEffort on both Complete and Stream,
	//    even through nested Unwrap() wrappers, while preserving every wrapper and sharing transport/limiter.
	base, err := (Config{
		Format:        llm.FormatOpenAI,
		BaseURL:       openAISrv.URL,
		APIKey:        "test-key",
		Model:         "gpt-5",
		RatePerSecond: 100,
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

	outerRec := &testUnwrapProvider{inner: base}
	outerBound := &testUnwrapProvider{inner: outerRec}

	roleCtx, prov := applyRoleEffort(context.Background(), outerBound, "goals", "")
	if prov != outerBound {
		t.Fatal("applyRoleEffort dropped outer wrapper")
	}
	if _, _, _, err := prov.Complete(roleCtx, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hi")}}); err != nil {
		t.Fatalf("role-default Complete failed: %v", err)
	}
	for _, streamErr := range prov.Stream(roleCtx, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hi-stream")}}) {
		if streamErr != nil {
			t.Fatalf("role-default Stream failed: %v", streamErr)
		}
	}
	if outerBound.calls.Load() != 2 || outerRec.calls.Load() != 2 {
		t.Fatalf("outer wrappers were bypassed: bound=%d rec=%d, want 2/2", outerBound.calls.Load(), outerRec.calls.Load())
	}

	// 2. Profile WITH explicit operator ReasoningEffort="high":
	//    - WithRoleDefaultEffort("low") MUST yield to "high" (even if wrapper does not implement Unwrap!).
	//    - WithReasoningEffort("low") (explicit override) MUST override to "low".
	pinnedBase, err := (Config{
		Format:          llm.FormatOpenAI,
		BaseURL:         openAISrv.URL,
		APIKey:          "test-key",
		Model:           "gpt-5",
		ReasoningEffort: "high",
	}).NewProvider()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := pinnedBase.Complete(WithRoleDefaultEffort(context.Background(), "low"), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("yield-complete")}}); err != nil {
		t.Fatalf("pinned yield Complete failed: %v", err)
	}
	for _, streamErr := range pinnedBase.Stream(WithRoleDefaultEffort(context.Background(), "low"), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("yield-stream")}}) {
		if streamErr != nil {
			t.Fatalf("pinned yield Stream failed: %v", streamErr)
		}
	}
	if _, _, _, err := pinnedBase.Complete(WithReasoningEffort(context.Background(), "low"), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("override-complete")}}); err != nil {
		t.Fatalf("pinned explicit override Complete failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	want := []any{"low", "low", "high", "high", "low"}
	if len(openAIEfforts) != len(want) {
		t.Fatalf("wire efforts = %v, want %v", openAIEfforts, want)
	}
	for i := range want {
		if openAIEfforts[i] != want[i] {
			t.Fatalf("wire effort[%d] = %v, want %v (all=%v)", i, openAIEfforts[i], want[i], openAIEfforts)
		}
	}
}

func TestRoleEffortWiredInGoalsCompactorChatAndSpawnAgent(t *testing.T) {
	prevAugment, prevResolve, prevStore := ToolAugment, ToolResolve, OpenRunStore
	ToolAugment, ToolResolve, OpenRunStore = nil, nil, nil
	t.Cleanup(func() {
		ToolAugment, ToolResolve, OpenRunStore = prevAugment, prevResolve, prevStore
	})

	// Shared httptest server to verify real wire reasoning_effort through wrapped managedProvider.
	var mu sync.Mutex
	var wireEfforts []any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		wireEfforts = append(wireEfforts, body["reasoning_effort"])
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`)
	}))
	defer srv.Close()

	newWrapped := func(profileEffort string) (*testUnwrapProvider, *testUnwrapProvider) {
		base, err := (Config{
			Format:          llm.FormatOpenAI,
			BaseURL:         srv.URL,
			APIKey:          "test-key",
			Model:           "gpt-5",
			ReasoningEffort: profileEffort,
		}).NewProvider()
		if err != nil {
			t.Fatal(err)
		}
		innerWrap := &testUnwrapProvider{inner: base}
		outerWrap := &testUnwrapProvider{inner: innerWrap}
		return outerWrap, innerWrap
	}

	// 1. DecomposeGoalsWithProvider defaults to "low" through wrappers, yields to pinned profile,
	//    and honors explicit override.
	goalsWrap, goalsInner := newWrapped("")
	DecomposeGoalsWithProvider(context.Background(), goalsWrap, t.TempDir(), "test goal", "", nil, nil, 0, true, 0, nil)
	if goalsWrap.calls.Load() != 1 || goalsInner.calls.Load() != 1 {
		t.Fatalf("DecomposeGoals bypassed wrappers: outer=%d inner=%d", goalsWrap.calls.Load(), goalsInner.calls.Load())
	}

	goalsPinned, _ := newWrapped("high")
	DecomposeGoalsWithProvider(context.Background(), goalsPinned, t.TempDir(), "test goal", "", nil, nil, 0, true, 0, nil)

	goalsOverride, _ := newWrapped("")
	DecomposeGoalsWithProvider(WithRunInfo(context.Background(), RunInfo{ReasoningEffort: "high"}), goalsOverride, t.TempDir(), "test goal", "", nil, nil, 0, true, 0, nil)

	// 2. Compactor.compress defaults to "low" while preserving Thinking="disabled" and plain mock safety.
	compWrap, _ := newWrapped("")
	comp := NewCompactor(compWrap, "m")
	g := newColdGraph([]cgNode{{ID: 1, Kind: db.KindFact, State: "confirmed"}}, nil)
	nodes := map[int64]*db.Node{1: {ID: 1, Kind: db.KindFact, State: "confirmed", Payload: json.RawMessage(`{"summary":"fact 1"}`)}}
	body, err := comp.compress(context.Background(), g, block{Members: []int64{1}}, nodes)
	if err != nil || body != "done" {
		t.Fatalf("Compactor.compress failed: body=%q err=%v", body, err)
	}

	plainComp := &plainMockProvider{}
	if _, err := NewCompactor(plainComp, "m").compress(context.Background(), g, block{Members: []int64{1}}, nodes); err != nil {
		t.Fatalf("plain mock Compactor.compress failed: %v", err)
	}
	if plainComp.seenThinking != "disabled" || plainComp.seenRoleDefault != "low" || plainComp.seenExplicit != "" {
		t.Fatalf("plain mock Compactor saw thinking=%q roleDefault=%q explicit=%q", plainComp.seenThinking, plainComp.seenRoleDefault, plainComp.seenExplicit)
	}

	// 3. ChatAgent.Chat routes reporter->low, retester->high, yields to pinned profile,
	//    and honors explicit override while keeping outer wrapper intact.
	for _, tc := range []struct {
		name          string
		role          string
		profileEffort string
		ctxEffort     string
		wantEffort    any
	}{
		{"reporter_default", "reporter", "", "", "low"},
		{"retester_default", db.FindingRetestAgentKey, "", "", "high"},
		{"pinned_profile_yields", "reporter", "high", "", "high"},
		{"explicit_override", "reporter", "high", "max", "max"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			before := len(wireEfforts)
			mu.Unlock()

			wrap, _ := newWrapped(tc.profileEffort)
			ca := NewChatAgent(wrap, "m", t.TempDir(), nil, 100000)
			ca.SetNonStreaming(func() bool { return true })
			ctx := context.Background()
			if tc.ctxEffort != "" {
				ctx = WithRunInfo(ctx, RunInfo{ReasoningEffort: tc.ctxEffort})
			}
			if _, err := ca.Chat(ctx, tc.role, "s1", "hello", 1, time.Minute, false, nil); err != nil {
				t.Fatalf("Chat(%s) failed: %v", tc.role, err)
			}
			if wrap.calls.Load() != 1 {
				t.Fatalf("Chat(%s) bypassed outer wrapper: calls=%d", tc.role, wrap.calls.Load())
			}
			mu.Lock()
			got := wireEfforts[before:]
			mu.Unlock()
			if len(got) != 1 || got[0] != tc.wantEffort {
				t.Fatalf("Chat(%s) wire effort = %v, want [%v]", tc.role, got, tc.wantEffort)
			}
		})
	}

	mu.Lock()
	// Check the first 4 calls (goals default, goals pinned, goals override, compactor default).
	prefix := append([]any(nil), wireEfforts[:4]...)
	mu.Unlock()
	wantPrefix := []any{"low", "high", "high", "low"}
	for i := range wantPrefix {
		if prefix[i] != wantPrefix[i] {
			t.Fatalf("prefix wire effort[%d] = %v, want %v (all=%v)", i, prefix[i], wantPrefix[i], prefix)
		}
	}

	// 4. spawn_agent leaves omitted effort empty (NOT persisted as explicit "medium"),
	//    so an operator's explicit profile effort is NOT overwritten; explicit "low" is persisted.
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
	if len(capturedEfforts) != 2 || capturedEfforts[0] != "" || capturedEfforts[1] != "low" {
		t.Fatalf("spawn_agent efforts = %q, want [\"\" \"low\"]", capturedEfforts)
	}

	// Verify omitted spawn_agent effort yields to explicit operator profile effort="high"
	// and falls back to worker role default "medium" when profile effort is empty.
	mu.Lock()
	startIdx := len(wireEfforts)
	mu.Unlock()

	pinnedWorkerWrap, _ := newWrapped("high")
	wCtx1, wProv1 := applyRoleEffort(context.Background(), pinnedWorkerWrap, "worker", capturedEfforts[0])
	if _, _, _, err := wProv1.Complete(wCtx1, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("worker-omitted-pinned")}}); err != nil {
		t.Fatal(err)
	}
	unpinnedWorkerWrap, _ := newWrapped("")
	wCtx2, wProv2 := applyRoleEffort(context.Background(), unpinnedWorkerWrap, "worker", capturedEfforts[0])
	if _, _, _, err := wProv2.Complete(wCtx2, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("worker-omitted-unpinned")}}); err != nil {
		t.Fatal(err)
	}
	wCtx3, wProv3 := applyRoleEffort(context.Background(), pinnedWorkerWrap, "worker", capturedEfforts[1])
	if _, _, _, err := wProv3.Complete(wCtx3, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("worker-explicit-low")}}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	workerGot := append([]any(nil), wireEfforts[startIdx:]...)
	mu.Unlock()
	wantWorker := []any{"high", "medium", "low"}
	if len(workerGot) != len(wantWorker) {
		t.Fatalf("worker wire efforts = %v, want %v", workerGot, wantWorker)
	}
	for i := range wantWorker {
		if workerGot[i] != wantWorker[i] {
			t.Fatalf("worker wire effort[%d] = %v, want %v (all=%v)", i, workerGot[i], wantWorker[i], workerGot)
		}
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

type failoverMockProvider struct {
	head      llm.Provider
	successor llm.Provider
	useBackup atomic.Bool
}

func (f *failoverMockProvider) Unwrap() llm.Provider { return f.head }

func (f *failoverMockProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if f.useBackup.Load() {
		return f.successor.Complete(ctx, req)
	}
	return f.head.Complete(ctx, req)
}

func (f *failoverMockProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	if f.useBackup.Load() {
		return f.successor.Stream(ctx, req)
	}
	return f.head.Stream(ctx, req)
}

func TestApplyRoleEffortPreservesRoleDefaultOnFailoverSuccessor(t *testing.T) {
	var mu sync.Mutex
	var wireEfforts []any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		wireEfforts = append(wireEfforts, body["reasoning_effort"])
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`)
	}))
	defer srv.Close()

	head, err := (Config{
		Format:          llm.FormatOpenAI,
		BaseURL:         srv.URL,
		APIKey:          "head-key",
		Model:           "gpt-head",
		ReasoningEffort: "high",
	}).NewProvider()
	if err != nil {
		t.Fatal(err)
	}
	successor, err := (Config{
		Format:  llm.FormatOpenAI,
		BaseURL: srv.URL,
		APIKey:  "backup-key",
		Model:   "gpt-backup",
	}).NewProvider()
	if err != nil {
		t.Fatal(err)
	}

	router := &failoverMockProvider{head: head, successor: successor}
	if !hasConfiguredEffort(router) {
		t.Fatal("expected head provider to report configured effort")
	}

	// Head has explicit "high": role default attaches to ctx, head keeps "high",
	// and failover successor with unset effort receives role default "medium".
	ctx, prov := applyRoleEffort(context.Background(), router, "worker", "")
	if got := RoleDefaultEffortFrom(ctx); got != "medium" {
		t.Fatalf("RoleDefaultEffortFrom(ctx) = %q, want medium", got)
	}
	if _, _, _, err := prov.Complete(ctx, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("head")}}); err != nil {
		t.Fatalf("head complete: %v", err)
	}
	router.useBackup.Store(true)
	if _, _, _, err := prov.Complete(ctx, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("successor")}}); err != nil {
		t.Fatalf("successor complete: %v", err)
	}

	// Explicit override wins on both head and successor.
	overrideCtx, overrideProv := applyRoleEffort(context.Background(), router, "worker", "low")
	if _, _, _, err := overrideProv.Complete(overrideCtx, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("override-successor")}}); err != nil {
		t.Fatalf("override successor complete: %v", err)
	}
	router.useBackup.Store(false)
	if _, _, _, err := overrideProv.Complete(overrideCtx, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("override-head")}}); err != nil {
		t.Fatalf("override head complete: %v", err)
	}

	mu.Lock()
	got := append([]any(nil), wireEfforts...)
	mu.Unlock()
	want := []any{"high", "medium", "low", "low"}
	if len(got) != len(want) {
		t.Fatalf("wire efforts = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("wire effort[%d] = %v, want %v (all=%v)", i, got[i], want[i], got)
		}
	}
}
