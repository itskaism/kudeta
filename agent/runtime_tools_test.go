// SPDX-License-Identifier: AGPL-3.0-or-later
// Runtime run attribution and executable tool restriction.

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/db"
)

func namedTool(name string) actool.CoreTool {
	return actool.Build(actool.Spec{Name: name, Schema: map[string]any{"type": "object"}})
}

func TestRestrictRuntimeToolsAfterAugmentation(t *testing.T) {
	ctx := WithRunInfo(context.Background(), RunInfo{TaskID: 3, AgentID: 9, AgentGeneration: 2, ToolNames: []string{"Bash", "unknown", "spawn_agent"}})
	out := restrictRuntimeTools(ctx, "worker", []actool.CoreTool{
		namedTool("Bash"), namedTool("Read"), namedTool("spawn_agent"), namedTool("send_agent_message"),
	})
	got := map[string]bool{}
	for _, tool := range out {
		got[tool.Name()] = true
	}
	if !got["Bash"] || !got["spawn_agent"] || !got["send_agent_message"] {
		t.Fatalf("allowed/always tools dropped: %v", got)
	}
	if got["Read"] || got["unknown"] {
		t.Fatalf("unrequested or unknown tool survived: %v", got)
	}

	// Planners keep their whole set because RunInfo.ToolNames is empty there.
	if out := restrictRuntimeTools(WithRunInfo(context.Background(), RunInfo{TaskID: 3}), "planner", []actool.CoreTool{namedTool("Read")}); len(out) != 1 {
		t.Fatalf("planner tools restricted: %d", len(out))
	}
	def, global := restrictDeferredInfo(out, []string{"Bash", "mcp__blocked"}, []string{"mcp__blocked", "spawn_agent"})
	if len(def) != 1 || def[0] != "Bash" || len(global) != 1 || global[0] != "spawn_agent" {
		t.Fatalf("deferred metadata = %v %v", def, global)
	}
}

func TestWithRunInfoPreservesRetestAndActor(t *testing.T) {
	ctx := WithRunInfo(context.Background(), RunInfo{TaskID: 7, ExplorationID: 4, RetestID: 55, AgentID: 12, AgentGeneration: 3})
	ctx = WithRunInfo(ctx, RunInfo{SessionID: "retest-55"})
	ri := RunInfoFrom(ctx)
	if ri.TaskID != 7 || ri.ExplorationID != 4 || ri.RetestID != 55 || ri.AgentID != 12 || ri.AgentGeneration != 3 || ri.SessionID != "retest-55" {
		t.Fatalf("nested update lost attribution: %+v", ri)
	}
	actor, ok := RuntimeActorFrom(ctx)
	if !ok || actor.AgentID != 12 || actor.Generation != 3 {
		t.Fatalf("actor = %+v ok=%v", actor, ok)
	}
	if _, ok := RuntimeActorFrom(WithRunInfo(context.Background(), RunInfo{TaskID: 1})); ok {
		t.Fatal("unclaimed run exposed an actor")
	}
}

func TestClampChildBudgets(t *testing.T) {
	if got := clampChildTurns(0, 0); got != childMaxTurns {
		t.Fatalf("default turns = %d", got)
	}
	if got := clampChildTurns(30, 5); got != 5 {
		t.Fatalf("requested turns = %d", got)
	}
	if got := clampChildTurns(7, 12); got != 7 {
		t.Fatalf("configured turns = %d", got)
	}
	if got := clampChildTokens(0); got != childMaxTokens {
		t.Fatalf("default tokens = %d", got)
	}
	if got := clampChildTokens(100000); got != childMaxTokens {
		t.Fatalf("token clamp = %d", got)
	}
	if got := clampChildTokens(2048); got != 2048 {
		t.Fatalf("lower token cap raised to %d", got)
	}
}

func TestRenderMailboxNamesIds(t *testing.T) {
	got := RenderMailbox([]db.RuntimeMessage{
		{ID: 4, SenderID: 2, SenderName: "child", Body: "found it", SenderGeneration: 1},
		{ID: 5, SenderID: 2, SenderName: "child", Body: "done", Kind: "result"},
	})
	if !containsString(got, "#4 from child") || !containsString(got, "completion receipt") || !containsString(got, "found it") {
		t.Fatalf("mailbox render: %q", got)
	}
}

func containsString(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}

func TestWorkerCatalogueIncludesRequestableSearchTools(t *testing.T) {
	names := map[string]bool{}
	for _, name := range WorkerAllowedToolNames() {
		names[name] = true
	}
	for _, want := range []string{"Grep", "Glob", "record_fact", "report_finding", "inspect_image"} {
		if !names[want] {
			t.Fatalf("%s missing from the bindable worker catalogue", want)
		}
	}
}

func TestRuntimeToolsNilStoreGuardDoesNotPanic(t *testing.T) {
	ts := NewToolSet(nil, "chat")
	tools := []struct {
		tool  actool.CoreTool
		input string
	}{
		{ts.ListAgentsTool(), `{}`},
		{ts.SpawnAgentTool(), `{"name":"child","brief":"work"}`},
		{ts.SendAgentMessageTool(), `{"recipient":"Coordinator","body":"hello"}`},
		{ts.readAgentMessages(), `{}`},
		{ts.AckAgentMessagesTool(), `{"ids":[1]}`},
		{ts.AwaitAgentTool(), `{"agent_id":2,"timeout_seconds":1}`},
		{ts.AwaitAgentsTool(), `{"agent_ids":[2],"timeout_seconds":1}`},
	}

	ctxs := []context.Context{
		context.Background(),
		WithRunInfo(context.Background(), RunInfo{AgentID: 1, AgentGeneration: 1}),
	}
	for _, ctx := range ctxs {
		for _, tc := range tools {
			res, err := tc.tool.Call(ctx, json.RawMessage(tc.input), nil)
			if err != nil {
				t.Fatalf("%s returned transport error: %v", tc.tool.Name(), err)
			}
			if !res.IsError {
				t.Fatalf("%s with nil store succeeded unexpectedly: %s", tc.tool.Name(), res.Flatten())
			}
		}
	}
}

type fakeRuntimeStore struct {
	mu       sync.Mutex
	agents   map[int64]db.RuntimeAgent
	byName   map[string]int64
	pollStep int
	messages func(poll int, after int64, limit int) []db.RuntimeMessage
}

func (f *fakeRuntimeStore) ListRuntimeAgents() ([]db.RuntimeAgent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]db.RuntimeAgent, 0, len(f.agents))
	for _, ag := range f.agents {
		out = append(out, ag)
	}
	return out, nil
}

func (f *fakeRuntimeStore) RuntimeAgentByID(id int64) (db.RuntimeAgent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ag, ok := f.agents[id]
	if !ok {
		return db.RuntimeAgent{}, errors.New("not found")
	}
	return ag, nil
}

func (f *fakeRuntimeStore) RuntimeAgentByName(name string) (db.RuntimeAgent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	clean := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), "agent://")))
	id, ok := f.byName[clean]
	if !ok {
		return db.RuntimeAgent{}, errors.New("not found")
	}
	return f.agents[id], nil
}

func (f *fakeRuntimeStore) SpawnRuntimeAgent(db.RuntimeActor, db.SpawnRuntimeAgentInput) (db.RuntimeAgent, bool, error) {
	return db.RuntimeAgent{}, false, errors.New("unimplemented")
}

func (f *fakeRuntimeStore) SendRuntimeMessage(db.RuntimeActor, int64, string, string, int64, bool) (db.RuntimeMessage, bool, error) {
	return db.RuntimeMessage{}, false, errors.New("unimplemented")
}

func (f *fakeRuntimeStore) RuntimeMessages(_ db.RuntimeActor, after int64, limit int) ([]db.RuntimeMessage, error) {
	f.mu.Lock()
	step := f.pollStep
	f.pollStep++
	fn := f.messages
	f.mu.Unlock()
	if fn == nil {
		return nil, nil
	}
	return fn(step, after, limit), nil
}

func (f *fakeRuntimeStore) AckRuntimeMessages(db.RuntimeActor, []int64) error { return nil }

func installFakeRuntimeStore(t *testing.T, store *fakeRuntimeStore) *ToolSet {
	t.Helper()
	prev := runtimeStoreOverride
	runtimeStoreOverride = func(*db.ExplorationStore) runtimeAgentStore { return store }
	t.Cleanup(func() { runtimeStoreOverride = prev })
	return NewToolSet(&db.ExplorationStore{}, "worker")
}

func TestAwaitRejectsSelfAndNonChild(t *testing.T) {
	store := &fakeRuntimeStore{
		agents: map[int64]db.RuntimeAgent{
			1: {ID: 1, Name: "Coordinator", AgentKey: db.RuntimeKeyPlanner, State: db.RuntimeStateRunning},
			2: {ID: 2, Name: "worker-a", ParentID: 1, AgentKey: db.RuntimeKeyWorker, State: db.RuntimeStateRunning},
			3: {ID: 3, Name: "worker-b", ParentID: 1, AgentKey: db.RuntimeKeyWorker, State: db.RuntimeStateRunning},
			4: {ID: 4, Name: "child-of-a", ParentID: 2, AgentKey: db.RuntimeKeyWorker, State: db.RuntimeStateRunning},
		},
		byName: map[string]int64{
			"coordinator": 1,
			"worker-a":    2,
			"worker-b":    3,
			"child-of-a":  4,
		},
	}
	ts := installFakeRuntimeStore(t, store)
	ctx := WithRunInfo(context.Background(), RunInfo{AgentID: 2, AgentGeneration: 1})

	// Awaiting self must fail immediately.
	res, err := ts.AwaitAgentTool().Call(ctx, json.RawMessage(`{"agent_id":2,"timeout_seconds":30}`), nil)
	if err != nil || !res.IsError || !strings.Contains(res.Flatten(), "cannot await self") {
		t.Fatalf("await self: err=%v res=%s", err, res.Flatten())
	}

	// Awaiting sibling must fail immediately.
	res, err = ts.AwaitAgentTool().Call(ctx, json.RawMessage(`{"agent_name":"worker-b","timeout_seconds":30}`), nil)
	if err != nil || !res.IsError || !strings.Contains(res.Flatten(), "not a direct child") {
		t.Fatalf("await sibling: err=%v res=%s", err, res.Flatten())
	}

	// Awaiting parent/Coordinator must fail immediately.
	res, err = ts.AwaitAgentTool().Call(ctx, json.RawMessage(`{"agent_id":1,"timeout_seconds":30}`), nil)
	if err != nil || !res.IsError || !strings.Contains(res.Flatten(), "not a direct child") {
		t.Fatalf("await parent: err=%v res=%s", err, res.Flatten())
	}

	// await_agents rejects if any entry is self or sibling.
	res, err = ts.AwaitAgentsTool().Call(ctx, json.RawMessage(`{"agent_ids":[4,3],"timeout_seconds":30}`), nil)
	if err != nil || !res.IsError || !strings.Contains(res.Flatten(), "not a direct child") {
		t.Fatalf("await_agents sibling: err=%v res=%s", err, res.Flatten())
	}
	res, err = ts.AwaitAgentsTool().Call(ctx, json.RawMessage(`{"agent_ids":[4,2],"timeout_seconds":30}`), nil)
	if err != nil || !res.IsError || !strings.Contains(res.Flatten(), "cannot await self") {
		t.Fatalf("await_agents self: err=%v res=%s", err, res.Flatten())
	}
}

func TestAwaitOutOfOrderReceiptCommitDoesNotSkipLowerIDAndTriggersWake(t *testing.T) {
	store := &fakeRuntimeStore{
		agents: map[int64]db.RuntimeAgent{
			2: {ID: 2, Name: "parent", ParentID: 1, AgentKey: db.RuntimeKeyWorker, State: db.RuntimeStateRunning},
			4: {ID: 4, Name: "child-a", ParentID: 2, AgentKey: db.RuntimeKeyWorker, State: db.RuntimeStateRunning},
			5: {ID: 5, Name: "child-b", ParentID: 2, AgentKey: db.RuntimeKeyWorker, State: db.RuntimeStateRunning},
		},
		byName: map[string]int64{
			"parent":  2,
			"child-a": 4,
			"child-b": 5,
		},
	}
	var seenAfter []int64
	store.messages = func(poll int, after int64, _ int) []db.RuntimeMessage {
		seenAfter = append(seenAfter, after)
		// Poll 0: child-b committed first with higher sequence ID 11 while child-a's ID 10 is still uncommitted.
		if poll == 0 {
			if after >= 11 {
				return nil
			}
			return []db.RuntimeMessage{
				{ID: 11, SenderID: 5, RecipientID: 2, Kind: db.RuntimeKindResult, Body: "beta done"},
			}
		}
		// Poll 1+: child-a's earlier sequence ID 10 is now committed and visible when querying after=5.
		out := []db.RuntimeMessage{}
		if 10 > after {
			out = append(out, db.RuntimeMessage{ID: 10, SenderID: 4, RecipientID: 2, Kind: db.RuntimeKindResult, Body: "alpha done"})
		}
		if 11 > after {
			out = append(out, db.RuntimeMessage{ID: 11, SenderID: 5, RecipientID: 2, Kind: db.RuntimeKindResult, Body: "beta done"})
		}
		return out
	}

	ts := installFakeRuntimeStore(t, store)
	var wakes atomic.Int32
	ctx := WithRunInfo(context.Background(), RunInfo{AgentID: 2, AgentGeneration: 1})
	ctx = WithAwaitWake(ctx, func() { wakes.Add(1) })

	res, err := ts.AwaitAgentsTool().Call(ctx, json.RawMessage(`{"agent_ids":[4,5],"mode":"all","after":5,"timeout_seconds":5}`), nil)
	if err != nil {
		t.Fatalf("await_agents transport error: %v", err)
	}
	if res.IsError {
		t.Fatalf("await_agents returned error: %s", res.Flatten())
	}

	var parsed struct {
		Settled   bool    `json:"settled"`
		Completed []int64 `json:"completed"`
		Pending   []int64 `json:"pending"`
		After     int64   `json:"after"`
	}
	if err := json.Unmarshal([]byte(res.Flatten()), &parsed); err != nil {
		t.Fatalf("decode await_agents response: %v (%s)", err, res.Flatten())
	}
	if !parsed.Settled || len(parsed.Completed) != 2 || len(parsed.Pending) != 0 {
		t.Fatalf("expected both out-of-order receipts collected, got %+v (seenAfter=%v)", parsed, seenAfter)
	}
	if parsed.After != 11 {
		t.Fatalf("final settled after = %d, want 11", parsed.After)
	}
	if wakes.Load() == 0 {
		t.Fatalf("expected WithAwaitWake callback to fire while waiting for pending child")
	}
	for i, a := range seenAfter {
		if a != 5 {
			t.Fatalf("poll %d advanced after cursor to %d (want initialAfter=5 so uncommitted lower IDs are never skipped)", i, a)
		}
	}
}

// A requested Grep/Glob must survive the subset filter, otherwise validation
// accepts a name the run then removes.
func TestRequestedGrepSurvivesTheRuntimeSubset(t *testing.T) {
	ctx := WithRunInfo(t.Context(), RunInfo{ToolNames: []string{"Grep", "Bash"}})
	out := restrictRuntimeTools(ctx, "worker", []actool.CoreTool{
		stubTool{name: "Grep"}, stubTool{name: "Bash"}, stubTool{name: "WebFetch"},
	})
	names := map[string]bool{}
	for _, tool := range out {
		names[tool.Name()] = true
	}
	if !names["Grep"] || names["WebFetch"] {
		t.Fatalf("subset = %v, want Grep kept and unrequested WebFetch dropped", names)
	}
}

func TestRuntimeNotifyEventWakesAwaitImmediately(t *testing.T) {
	const expID = int64(9001)
	var ready atomic.Bool
	store := &fakeRuntimeStore{
		agents: map[int64]db.RuntimeAgent{
			2: {ID: 2, Name: "parent", ParentID: 1, AgentKey: db.RuntimeKeyWorker, State: db.RuntimeStateRunning},
			4: {ID: 4, Name: "child", ParentID: 2, AgentKey: db.RuntimeKeyWorker, State: db.RuntimeStateRunning},
		},
		byName: map[string]int64{"parent": 2, "child": 4},
	}
	store.messages = func(_ int, after int64, _ int) []db.RuntimeMessage {
		if !ready.Load() || after >= 20 {
			return nil
		}
		return []db.RuntimeMessage{
			{ID: 20, SenderID: 4, RecipientID: 2, Kind: db.RuntimeKindResult, Body: "child done"},
		}
	}

	ts := installFakeRuntimeStore(t, store)
	ctx := WithRunInfo(context.Background(), RunInfo{ExplorationID: expID, AgentID: 2, AgentGeneration: 1})

	go func() {
		time.Sleep(30 * time.Millisecond)
		ready.Store(true)
		NotifyRuntimeEvent(expID)
	}()

	start := time.Now()
	res, err := ts.AwaitAgentTool().Call(ctx, json.RawMessage(`{"agent_id":4,"timeout_seconds":5}`), nil)
	elapsed := time.Since(start)
	if err != nil || res.IsError {
		t.Fatalf("await_agent failed: err=%v res=%s", err, res.Flatten())
	}
	if !strings.Contains(res.Flatten(), "child done") {
		t.Fatalf("expected child receipt, got %s", res.Flatten())
	}
	if elapsed > 1*time.Second {
		t.Fatalf("NotifyRuntimeEvent wake took %v (expected < 1s, fallback tick is 5s)", elapsed)
	}
}

type spawnTrackingStore struct {
	*fakeRuntimeStore
}

func (s *spawnTrackingStore) SpawnRuntimeAgent(_ db.RuntimeActor, in db.SpawnRuntimeAgentInput) (db.RuntimeAgent, bool, error) {
	return db.RuntimeAgent{
		ID: 42, IntentID: 100, Name: in.Name, AgentKey: db.RuntimeKeyWorker,
		State: db.RuntimeStateQueued, ParentID: in.ParentID,
	}, true, nil
}

func TestRuntimeSpawnAgentCallsResumeTaskAndNotify(t *testing.T) {
	store := &spawnTrackingStore{
		fakeRuntimeStore: &fakeRuntimeStore{
			agents: map[int64]db.RuntimeAgent{
				1: {ID: 1, Name: "MainAgent", AgentKey: db.RuntimeKeyMainAgent, State: db.RuntimeStateRunning},
			},
			byName: map[string]int64{"mainagent": 1},
		},
	}
	prev := runtimeStoreOverride
	runtimeStoreOverride = func(*db.ExplorationStore) runtimeAgentStore { return store }
	t.Cleanup(func() { runtimeStoreOverride = prev })

	ts := NewToolSet(&db.ExplorationStore{}, "mainagent")
	var resumed, notified atomic.Int32
	ts.SetResumeTask(func() { resumed.Add(1) })
	ts.SetNotify(func() { notified.Add(1) })

	const expID = int64(9002)
	unsub := registerRuntimeWaiter(expID)
	defer unsub()
	wakeCh := runtimeWakeChan(expID)

	ctx := WithRunInfo(context.Background(), RunInfo{ExplorationID: expID, AgentID: 1, AgentGeneration: 1})
	res, err := ts.SpawnAgentTool().Call(ctx, json.RawMessage(`{"name":"recon-sub","brief":"map endpoints"}`), nil)
	if err != nil || res.IsError {
		t.Fatalf("spawn_agent failed: err=%v res=%s", err, res.Flatten())
	}
	if resumed.Load() != 1 || notified.Load() != 1 {
		t.Fatalf("expected resumeTask=1 notify=1, got resume=%d notify=%d", resumed.Load(), notified.Load())
	}
	select {
	case <-wakeCh:
	default:
		t.Fatal("expected spawn_agent to signal NotifyRuntimeEvent")
	}
}

func TestTodoStoreHydrateAndExtract(t *testing.T) {
	store := actool.NewTodoStore()
	hydrateTodoStore(store, []db.PlannerTodo{
		{Content: "Map auth endpoints", Status: "completed"},
		{Content: "Test IDOR on /api/users", Status: "in_progress"},
	})
	got := todoStoreItems(store)
	if len(got) != 2 {
		t.Fatalf("got %d items, want 2", len(got))
	}
	if got[0].Content != "Map auth endpoints" || got[0].Status != "completed" {
		t.Fatalf("item[0]=%+v", got[0])
	}
	if got[1].Content != "Test IDOR on /api/users" || got[1].Status != "in_progress" {
		t.Fatalf("item[1]=%+v", got[1])
	}
}
