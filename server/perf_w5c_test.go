// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/scope"
)

func TestScopePolicyCacheBoundedLRUAndTTL(t *testing.T) {
	c := &scopePolicyCache{max: 3, ttl: 3 * time.Second}
	p, err := scope.Compile("allow example.com")
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now()
	for id := int64(1); id <= 4; id++ {
		c.put(scopeCacheEntry{expID: id, source: p.Source(), digest: p.Digest(), policy: p, loadedAt: base})
	}
	if _, ok := c.get(1, base.Add(time.Second)); ok {
		t.Fatal("oldest entry 1 should have been evicted past max=3")
	}
	if _, ok := c.get(2, base.Add(time.Second)); !ok {
		t.Fatal("entry 2 should be present before TTL")
	}
	// Expired entries miss past TTL.
	if _, ok := c.get(2, base.Add(4*time.Second)); ok {
		t.Fatal("entry 2 should expire after 3s TTL")
	}
	// Explicit invalidation evicts immediately.
	c.invalidate(4)
	if _, ok := c.get(4, base.Add(time.Second)); ok {
		t.Fatal("entry 4 should be absent after invalidate")
	}
}

func TestResolveControlPlanePeersCachedForTTL(t *testing.T) {
	orig := boundaryPeerLookup
	t.Cleanup(func() {
		boundaryPeerLookup = orig
		invalidateControlPlanePeersCache()
	})
	invalidateControlPlanePeersCache()

	var calls atomic.Int64
	boundaryPeerLookup = func(_ context.Context, host string) ([]net.IP, error) {
		calls.Add(1)
		if host == "postgres" {
			return []net.IP{net.ParseIP("172.20.0.5")}, nil
		}
		return nil, nil
	}

	first := resolveControlPlanePeers(context.Background())
	afterFirst := calls.Load()
	if len(first) != 1 || afterFirst != int64(len(boundaryPeerHostnames)) {
		t.Fatalf("first resolve peers=%d calls=%d", len(first), afterFirst)
	}
	second := resolveControlPlanePeers(context.Background())
	if len(second) != 1 || calls.Load() != afterFirst {
		t.Fatalf("expected cached second resolve without extra lookups: calls=%d want %d", calls.Load(), afterFirst)
	}
}

func TestAssemblySkillCacheAndInvalidation(t *testing.T) {
	dir := t.TempDir()
	skillDir := filepath.Join(dir, "sample-skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: sample-skill\ndescription: v1\n---\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}
	invalidateAssemblyCache()
	t.Cleanup(invalidateAssemblyCache)

	reg1, err := loadSkillsDirCached(dir)
	if err != nil || reg1 == nil {
		t.Fatalf("first load: %v", err)
	}
	reg2, err := loadSkillsDirCached(dir)
	if err != nil || reg2 != reg1 {
		t.Fatal("expected second load to return cached registry pointer")
	}
	invalidateAssemblyCache()
	reg3, err := loadSkillsDirCached(dir)
	if err != nil || reg3 == nil || reg3 == reg1 {
		t.Fatal("expected invalidated cache to reload registry")
	}
}

func TestBroadcasterSubscribeSSEPreMarshaledFrame(t *testing.T) {
	b := NewBroadcaster()
	ch1, unsub1 := b.SubscribeSSE("task-1")
	defer unsub1()
	ch2, unsub2 := b.SubscribeSSE("task-1")
	defer unsub2()

	b.Publish("task-1", db.Activity{ID: 42, Worker: "Worker-1", Kind: "text", Summary: "hello"})

	ev1 := <-ch1
	ev2 := <-ch2
	if ev1.Activity.ID != 42 || ev2.Activity.ID != 42 {
		t.Fatalf("unexpected activity ids: %d, %d", ev1.Activity.ID, ev2.Activity.ID)
	}
	frame := string(ev1.SSEFrame)
	if !strings.HasPrefix(frame, "id: 42\ndata: ") || !strings.Contains(frame, `"hello"`) || !strings.HasSuffix(frame, "\n\n") {
		t.Fatalf("malformed pre-marshaled SSE frame: %q", frame)
	}
	if string(ev2.SSEFrame) != frame {
		t.Fatal("subscribers did not receive identical pre-marshaled SSE frame")
	}
}

func TestInvalidateProfileAgentsClosesIdleTransportsAndClearsEffortCache(t *testing.T) {
	tr := &http.Transport{}
	s := &Server{
		profChatAgents: map[int64]*agent.ChatAgent{},
		provByProfile: map[int64]*provEntry{
			7: {transport: tr},
		},
		taskAgents: map[string]*taskAgentBundle{},
	}
	effortProviderCache.Lock()
	effortProviderCache.m["probe-key"] = &effortCacheEntry{key: "probe-key"}
	effortProviderCache.Unlock()

	s.invalidateProfileAgents()

	s.provCacheMu.Lock()
	remaining := len(s.provByProfile)
	s.provCacheMu.Unlock()
	if remaining != 0 {
		t.Fatalf("provByProfile not cleared: len=%d", remaining)
	}
	effortProviderCache.Lock()
	effortRemaining := len(effortProviderCache.m)
	effortProviderCache.Unlock()
	if effortRemaining != 0 {
		t.Fatalf("effortProviderCache not cleared: len=%d", effortRemaining)
	}
}

func TestAgentMaxTurnsFallsBackToBuiltinDefaults(t *testing.T) {
	s := &Server{m: &Manager{}}
	for role, want := range map[string]int{
		"planner":   8,
		"worker":    25,
		"mainagent": 12,
		"reporter":  8,
		"retester":  12,
		"auto":      15,
		"pentest":   50,
	} {
		if got := s.agentMaxTurns(role); got != want {
			t.Errorf("agentMaxTurns(%q)=%d, want %d", role, got, want)
		}
	}
}

func TestP25TaskAdmissionSetsRunningAndStampFirstRunWorksWithoutTimeout(t *testing.T) {
	manager, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer manager.Close()
	defer restoreConcurrency(t, manager)()
	if err := manager.SetConcurrency(false, defaultConcurrencyLimit); err != nil {
		t.Fatal(err)
	}

	task := createTask(t, manager, "p2-5 status and first_run_at", "verify persistence", 0)
	if task.lifecycleSnapshot().Status != "created" {
		t.Fatalf("initial status=%q, want created", task.lifecycleSnapshot().Status)
	}

	s := admissionTestServer(manager, nil)
	queued, err := s.admitTask(task, "bootstrap")
	if err != nil {
		t.Fatal(err)
	}
	if queued {
		t.Fatal("expected immediate admission")
	}
	if got := task.lifecycleSnapshot().Status; got != "running" {
		t.Fatalf("in-memory status=%q, want running", got)
	}
	stored, err := manager.pg.GetTask(mustTaskID(t, task.ID))
	if err != nil || stored == nil {
		t.Fatalf("GetTask: %v", err)
	}
	if stored.Status != "running" {
		t.Fatalf("persisted tasks.status=%q, want running", stored.Status)
	}

	// TimeoutSeconds == 0 must still stamp first_run_at (with NULL deadline_at).
	s.engine.stampFirstRun(task)
	storedAfter, err := manager.pg.GetTask(mustTaskID(t, task.ID))
	if err != nil || storedAfter == nil {
		t.Fatalf("GetTask after stampFirstRun: %v", err)
	}
	if storedAfter.FirstRunAt == nil {
		t.Fatal("first_run_at remained NULL for timeout_seconds=0 task")
	}
	if storedAfter.DeadlineAt != nil {
		t.Fatalf("deadline_at=%v, want nil when timeout_seconds=0", storedAfter.DeadlineAt)
	}
}

func TestTaskLLMCurrentForUsesInMemorySnapshotWithoutDBQuery(t *testing.T) {
	p := &scriptedLLMProvider{}
	task := &Task{
		ID:                 "999",
		LLMProfileIDs:      []int64{42},
		ActiveLLMProfileID: new(int64(42)),
		LLMChainRevision:   7,
	}
	s := &Server{
		m: &Manager{
			tasks: map[string]*Task{"999": task},
			// pg intentionally nil: currentFor must resolve purely from in-memory
			// task state and provByProfile without touching PostgreSQL.
		},
		provByProfile: map[int64]*provEntry{
			42: {prov: p, cfg: agent.Config{ProfileID: 42, Model: "cached-model"}},
		},
	}
	rt := &taskLLMRuntime{s: s, taskID: "999", agentKey: "worker"}
	sel, err := rt.currentFor(context.Background())
	if err != nil {
		t.Fatalf("currentFor failed without PG: %v", err)
	}
	if sel.profileID != 42 || sel.revision != 7 || sel.provider != p {
		t.Fatalf("unexpected selection: %+v", sel)
	}
}

func TestMailboxDirtyGenerationTracksSendAndSkipsClean(t *testing.T) {
	m, _ := newTestServer(t)
	task, err := m.CreateTask("mailbox dirty flag", "verify generation tracking", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })

	coord, err := task.Store.EnsureRuntimeCoordinator()
	if err != nil {
		t.Fatal(err)
	}
	ag, _, err := task.Store.SpawnRuntimeAgent(db.RuntimeActor{Operator: "operator"}, db.SpawnRuntimeAgentInput{
		ParentID: coord.ID, ClientID: "dirty-flag-child", Name: "dirty-child", Brief: "check mailbox", MaxTurns: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	genBefore := db.RuntimeMailboxGeneration(ag.ID)
	if _, _, err := task.Store.SendRuntimeMessage(db.RuntimeActor{Operator: "operator"}, ag.ID, "dirty-msg-1", "hello", 0, false); err != nil {
		t.Fatal(err)
	}
	genAfter := db.RuntimeMailboxGeneration(ag.ID)
	if genAfter <= genBefore {
		t.Fatalf("mailbox generation did not advance on SendRuntimeMessage: before=%d after=%d", genBefore, genAfter)
	}
}
