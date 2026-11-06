// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
)

// Admission is the scheduler entry point for new, resumed, rerun and follow-up
// work. These tests pin the FIFO, terminal, timeout-revival and LLM-resolution
// contracts around it.

func admissionTestServer(manager *Manager, available func(*Task) bool) *Server {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	engine := NewEngine(manager)
	planner, worker := new(agent.Planner), new(agent.Worker)
	engine.SetAuthoritativeAgentResolver(func(task *Task) (*agent.Planner, *agent.Worker) {
		if available == nil || available(task) {
			return planner, worker
		}
		return nil, nil
	})
	return &Server{m: manager, engine: engine, ctx: ctx, chatBusy: map[string]bool{}, chatCancel: map[string]context.CancelCauseFunc{}}
}

func restoreConcurrency(t *testing.T, manager *Manager) func() {
	t.Helper()
	enabled, limit := manager.ConcurrencyLimit()
	if limit < 1 {
		limit = defaultConcurrencyLimit
	}
	return func() {
		if err := manager.SetConcurrency(enabled, limit); err != nil {
			t.Errorf("restore concurrency: %v", err)
		}
	}
}

func limitTo(t *testing.T, manager *Manager, limit int) {
	t.Helper()
	if err := manager.SetConcurrency(true, limit); err != nil {
		t.Fatal(err)
	}
}

func createTask(t *testing.T, manager *Manager, description, goal string, timeout int) *Task {
	t.Helper()
	task, err := manager.CreateTask(description, goal, nil, timeout, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = manager.DeleteTask(task.ID, DeleteTaskOptions{}) })
	return task
}

func TestRunningTaskStaysAdmittedWhenLimitDrops(t *testing.T) {
	manager, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer manager.Close()
	oldEnabled, oldLimit := manager.ConcurrencyLimit()
	defer manager.SetConcurrency(oldEnabled, oldLimit)
	limitTo(t, manager, 1)

	running := createTask(t, manager, "already admitted", "follow-up", 0)
	holder := createTask(t, manager, "occupies lowered limit", "hold", 0)
	server := admissionTestServer(manager, nil)

	// Both tasks look started while only one slot exists. An admitted task must
	// not requeue itself behind the lowered limit.
	server.engine.started.Store(running.ID, true)
	server.engine.started.Store(holder.ID, true)
	queued, err := server.admitTask(running, "resume")
	if err != nil {
		t.Fatal(err)
	}
	if queued || running.Queued {
		t.Fatalf("running task was requeued: queued=%v task=%+v", queued, running)
	}
}

func TestStaleAdmissionPreservesTerminalStatus(t *testing.T) {
	manager, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer manager.Close()
	defer restoreConcurrency(t, manager)()
	if err := manager.SetConcurrency(false, defaultConcurrencyLimit); err != nil {
		t.Fatal(err)
	}
	task := createTask(t, manager, "stale admission", "preserve terminal writer", 0)

	// The database moves on while the live handle keeps the old status.
	taskID := mustTaskID(t, task.ID)
	if err := manager.pg.SetStatus(taskID, "done"); err != nil {
		t.Fatal(err)
	}
	server := admissionTestServer(manager, nil)
	if _, err := server.admitTask(task, "resume"); err == nil {
		t.Fatal("stale admission overwrote a terminal transition")
	}
	stored, err := manager.pg.GetTask(taskID)
	if err != nil {
		t.Fatal(err)
	}
	if stored == nil || stored.Status != "done" || stored.Queued || stored.Paused {
		t.Fatalf("terminal state changed: %+v", stored)
	}
}

func TestQueuedBootstrapKeepsModeAndPosition(t *testing.T) {
	manager, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer manager.Close()
	oldEnabled, oldLimit := manager.ConcurrencyLimit()
	defer manager.SetConcurrency(oldEnabled, oldLimit)
	limitTo(t, manager, 1)

	createTask(t, manager, "slot holder", "hold", 0)
	queuedTask := createTask(t, manager, "queued bootstrap", "decompose goals", 0)
	if err := manager.EnqueueTask(queuedTask.ID, "bootstrap"); err != nil {
		t.Fatal(err)
	}
	firstQueuedAt := queuedTask.QueuedAt

	server := admissionTestServer(manager, nil)
	queued, err := server.admitTask(queuedTask, "resume")
	if err != nil {
		t.Fatal(err)
	}
	if !queued || queuedTask.QueueMode != "bootstrap" || queuedTask.QueuedAt != firstQueuedAt {
		t.Fatalf("bootstrap FIFO state changed: queued=%v task=%+v", queued, queuedTask)
	}
}

func TestTerminalTaskQueuedByAdmissionKeepsBarrier(t *testing.T) {
	manager, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer manager.Close()
	defer restoreConcurrency(t, manager)()
	limitTo(t, manager, 1)

	createTask(t, manager, "slot holder", "hold", 0)
	task := createTask(t, manager, "terminal follow-up", "must wait", 0)
	intentID, err := task.Store.AddIntent(map[string]any{"summary": "follow-up"}, 10, nil, "human")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.SetTaskStatus(task.ID, "done"); err != nil {
		t.Fatal(err)
	}

	server := admissionTestServer(manager, nil)
	queued, err := server.admitTask(task, "resume")
	if err != nil {
		t.Fatal(err)
	}
	if !queued || !task.Queued || task.Status != "running" || !server.engine.IsPaused(task.ID) {
		t.Fatalf("queued terminal admission lost its gate: queued=%v task=%+v enginePaused=%v",
			queued, task, server.engine.IsPaused(task.ID))
	}
	if execCtx := server.engine.execContextFor(context.Background(), task.ID); execCtx.Err() == nil {
		t.Fatal("queued task received a live context")
	}
	if node, err := task.Store.GetNode(intentID); err != nil || node == nil || node.State != "open" {
		t.Fatalf("queued intent changed: node=%+v err=%v", node, err)
	}
}

func TestTimeoutRevivalResetsClockAndClearsGates(t *testing.T) {
	manager, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer manager.Close()
	defer restoreConcurrency(t, manager)()
	limitTo(t, manager, 1)

	holder := createTask(t, manager, "holder", "occupy", 0)
	task := createTask(t, manager, "timed out follow-up", "fresh clock", 120)
	if _, err := manager.StampTaskFirstRun(task.ID); err != nil {
		t.Fatal(err)
	}
	oldClock := task.lifecycleSnapshot()
	if oldClock.FirstRunAt == 0 || oldClock.DeadlineAt == 0 {
		t.Fatalf("setup did not stamp the clock: %+v", oldClock)
	}
	if err := manager.SetTaskStatus(task.ID, "timeout"); err != nil {
		t.Fatal(err)
	}

	server := admissionTestServer(manager, nil)
	server.engine.settling.Store(task.ID, true)
	server.engine.deadline.Store(task.ID, oldClock.DeadlineAt)
	server.engine.stamped.Store(task.ID, true)
	server.engine.coordStarted.Store(task.ID, true)

	queued, err := server.admitTask(task, "resume")
	if err != nil {
		t.Fatal(err)
	}
	state := task.lifecycleSnapshot()
	if !queued || !state.Queued || state.Status != "running" || state.FirstRunAt != 0 || state.DeadlineAt != 0 {
		t.Fatalf("timed-out task not reset before FIFO: queued=%v state=%+v", queued, state)
	}
	if server.engine.isSettling(task.ID) {
		t.Fatal("old settle gate survived revival")
	}
	if _, ok := server.engine.deadline.Load(task.ID); ok {
		t.Fatal("old in-memory deadline survived revival")
	}
	if _, ok := server.engine.stamped.Load(task.ID); ok {
		t.Fatal("old first-run stamp survived revival")
	}
	stored, err := manager.pg.GetTask(mustTaskID(t, task.ID))
	if err != nil {
		t.Fatal(err)
	}
	if stored == nil || stored.TimeoutSeconds != 120 || stored.FirstRunAt != nil || stored.DeadlineAt != nil {
		t.Fatalf("persisted revival mismatch: %+v", stored)
	}

	server.engine.Pause(holder.ID, agent.AbortPausedByUser)
	if err := manager.ApplyTaskPause(holder.ID); err != nil {
		t.Fatal(err)
	}
	server.reconcileConcurrency()
	revived := task.lifecycleSnapshot()
	if revived.Queued || revived.Paused || server.engine.IsPaused(task.ID) || server.engine.isSettling(task.ID) {
		t.Fatalf("revived task did not leave FIFO runnable: state=%+v paused=%v settling=%v",
			revived, server.engine.IsPaused(task.ID), server.engine.isSettling(task.ID))
	}
	if execCtx := server.engine.execContextFor(context.Background(), task.ID); execCtx.Err() != nil {
		t.Fatalf("revived task has no live context: %v", context.Cause(execCtx))
	}
	if _, ok := server.engine.coordStarted.Load(task.ID); !ok {
		t.Fatal("revived task did not start a new coordinator")
	}
}

func TestPauseAndResumeMoveQueuedTaskToTail(t *testing.T) {
	manager, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer manager.Close()
	defer restoreConcurrency(t, manager)()
	limitTo(t, manager, 1)

	createTask(t, manager, "slot holder", "hold", 0)
	task := createTask(t, manager, "pause queued", "resume later", 0)
	server := admissionTestServer(manager, nil)
	if err := manager.SetTaskPaused(task.ID, true); err != nil {
		t.Fatal(err)
	}
	server.engine.Pause(task.ID, agent.AbortPausedByUser)

	first, err := server.applyTaskControl(task, "resume")
	if err != nil || !first.Queued || task.QueuedAt == 0 {
		t.Fatalf("first resume: result=%+v task=%+v err=%v", first, task, err)
	}
	firstQueuedAt := task.QueuedAt

	if _, err := server.applyTaskControl(task, "pause"); err != nil {
		t.Fatal(err)
	}
	if !task.Paused || task.Queued || task.QueuedAt != 0 {
		t.Fatalf("pause did not leave the queue: %+v", task)
	}
	time.Sleep(2 * time.Millisecond)
	second, err := server.applyTaskControl(task, "resume")
	if err != nil || !second.Queued {
		t.Fatalf("second resume: result=%+v task=%+v err=%v", second, task, err)
	}
	if task.QueuedAt <= firstQueuedAt {
		t.Fatalf("resumed task kept its old FIFO position: %d <= %d", task.QueuedAt, firstQueuedAt)
	}
}

func TestReadyFIFOOutranksNewAdmission(t *testing.T) {
	manager, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer manager.Close()
	defer restoreConcurrency(t, manager)()
	limitTo(t, manager, 2)

	createTask(t, manager, "holder", "hold", 0)
	older := createTask(t, manager, "older queued", "first", 0)
	incoming := createTask(t, manager, "new admission", "second", 0)
	server := admissionTestServer(manager, nil)

	if err := manager.EnqueueTask(older.ID, "resume"); err != nil {
		t.Fatal(err)
	}
	server.engine.Pause(older.ID, agent.AbortPausedByOrchestrator)

	queued, err := server.admitTask(incoming, "resume")
	if err != nil {
		t.Fatal(err)
	}
	if !queued || !incoming.Queued || incoming.QueuedAt <= older.QueuedAt {
		t.Fatalf("new task bypassed the ready queue: queued=%v older=%+v incoming=%+v", queued, older, incoming)
	}
	server.reconcileConcurrency()
	if older.Queued || !incoming.Queued {
		t.Fatalf("FIFO promotion order wrong: older=%+v incoming=%+v", older, incoming)
	}
}

func TestUnavailableTaskReleasesSlotToQueue(t *testing.T) {
	manager, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer manager.Close()
	defer restoreConcurrency(t, manager)()
	limitTo(t, manager, 1)

	unavailable := createTask(t, manager, "unavailable", "park", 0)
	ready := createTask(t, manager, "ready queued", "run", 0)
	server := admissionTestServer(manager, func(task *Task) bool { return task.ID != unavailable.ID })
	server.engine.started.Store(unavailable.ID, true)
	if err := manager.EnqueueTask(ready.ID, "resume"); err != nil {
		t.Fatal(err)
	}
	server.engine.Pause(ready.ID, agent.AbortPausedByOrchestrator)

	server.reconcileConcurrency()
	if !unavailable.Queued || !server.engine.IsPaused(unavailable.ID) {
		t.Fatalf("unavailable task still holds a slot: %+v", unavailable)
	}
	if ready.Queued || server.engine.IsPaused(ready.ID) {
		t.Fatalf("ready task was not promoted: %+v", ready)
	}
}

func TestUnavailableTaskWaitsForActiveCall(t *testing.T) {
	manager, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer manager.Close()
	defer restoreConcurrency(t, manager)()
	limitTo(t, manager, 1)

	active := createTask(t, manager, "active edit", "finish call", 0)
	waiting := createTask(t, manager, "waiting", "respect call", 0)
	available := map[string]bool{active.ID: true, waiting.ID: true}
	server := admissionTestServer(manager, func(task *Task) bool { return available[task.ID] })
	server.engine.started.Store(active.ID, true)
	if err := manager.EnqueueTask(waiting.ID, "resume"); err != nil {
		t.Fatal(err)
	}
	server.engine.Pause(waiting.ID, agent.AbortPausedByOrchestrator)

	// A chain edit makes the next resolution unavailable while the current call
	// still belongs to the old provider.
	server.engine.BeginLLMCall(active.ID)
	available[active.ID] = false
	server.reconcileConcurrency()
	if active.Queued || server.engine.IsPaused(active.ID) {
		t.Fatalf("active call was parked after a profile edit: %+v", active)
	}
	if !waiting.Queued {
		t.Fatalf("waiting task bypassed the active call: %+v", waiting)
	}

	server.engine.EndLLMCall(active.ID)
	server.reconcileConcurrency()
	if !active.Queued || !server.engine.IsPaused(active.ID) {
		t.Fatalf("unavailable task was not parked after its call: %+v", active)
	}
	if waiting.Queued || server.engine.IsPaused(waiting.ID) {
		t.Fatalf("ready task was not admitted after the call: %+v", waiting)
	}
}

func TestRerunAdmissionFailureRestoresIntent(t *testing.T) {
	manager, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer manager.Close()
	task := createTask(t, manager, "failed rerun", "restore intent", 0)
	taskID := mustTaskID(t, task.ID)
	t.Cleanup(func() {
		_, _ = manager.pg.Exec(`UPDATE tasks SET deleted_at=NULL WHERE id=$1`, taskID)
		_, _ = manager.DeleteTask(task.ID, DeleteTaskOptions{})
	})
	intentID, err := task.Store.AddIntent(map[string]any{"summary": "retry"}, 1, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := task.Store.SetIntentBlockedReason(intentID, "network_unavailable"); err != nil {
		t.Fatal(err)
	}
	if err := manager.SetTaskStatus(task.ID, "done"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.pg.Exec(`UPDATE tasks SET deleted_at=now() WHERE id=$1`, taskID); err != nil {
		t.Fatal(err)
	}

	server := admissionTestServer(manager, nil)
	request := httptest.NewRequest(http.MethodPost, "/api/tasks/1/intents/1/rerun", nil)
	request.SetPathValue("id", task.ID)
	request.SetPathValue("iid", fmt.Sprintf("%d", intentID))
	recorder := httptest.NewRecorder()
	server.rerunIntent(recorder, request)
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	node, err := task.Store.GetNode(intentID)
	if err != nil || node == nil || node.State != "blocked" || node.BlockedReason != "network_unavailable" {
		t.Fatalf("intent was not restored: node=%+v err=%v", node, err)
	}
}

func TestInvalidExplicitProfileResolvesUnavailable(t *testing.T) {
	manager, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer manager.Close()

	profileID, err := manager.pg.SaveProfile(&db.LLMProfile{
		Name:   fmt.Sprintf("invalid-resolution-%d", time.Now().UnixNano()),
		Format: "openai",
		Model:  "invalid-model",
		APIKey: "test-key",
		Proxy:  "invalid-proxy-without-scheme",
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := manager.CreateTaskWithOptions("invalid resolution", "report unavailable", db.TaskCreateOptions{
		LLMProfileIDs: []int64{profileID},
	})
	if err != nil {
		_ = manager.pg.DeleteProfile(profileID)
		t.Fatal(err)
	}
	defer func() {
		_, _ = manager.DeleteTask(task.ID, DeleteTaskOptions{})
		_ = manager.pg.DeleteProfile(profileID)
	}()

	server := &Server{m: manager, provByProfile: map[int64]*provEntry{}}
	resolution, err := server.resolveTaskRoleLLM(task, "worker")
	if err != nil {
		t.Fatal(err)
	}
	if resolution.Available || resolution.Source != "task_chain" || resolution.ProfileID == nil || *resolution.ProfileID != profileID {
		t.Fatalf("resolution = %+v, want an unavailable explicit profile", resolution)
	}
}

func TestAgentBindingOutranksTaskChain(t *testing.T) {
	manager, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer manager.Close()

	stamp := time.Now().UnixNano()
	boundID, err := manager.pg.SaveProfile(&db.LLMProfile{
		Name: fmt.Sprintf("bound-resolution-%d", stamp), Format: "openai",
		Model: "bound-model", APIKey: "test-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	chainID, err := manager.pg.SaveProfile(&db.LLMProfile{
		Name: fmt.Sprintf("chain-resolution-%d", stamp), Format: "openai",
		Model: "chain-model", APIKey: "test-key",
	})
	if err != nil {
		_ = manager.pg.DeleteProfile(boundID)
		t.Fatal(err)
	}
	task, err := manager.CreateTaskWithOptions("binding precedence", "binding outranks chain", db.TaskCreateOptions{
		LLMProfileIDs: []int64{chainID},
	})
	if err != nil {
		_ = manager.pg.DeleteProfile(boundID)
		_ = manager.pg.DeleteProfile(chainID)
		t.Fatal(err)
	}
	defer func() {
		_, _ = manager.DeleteTask(task.ID, DeleteTaskOptions{})
		_ = manager.pg.SetAgentLLMProfile("worker", nil)
		_ = manager.pg.DeleteProfile(boundID)
		_ = manager.pg.DeleteProfile(chainID)
	}()

	server := &Server{m: manager, provByProfile: map[int64]*provEntry{}}
	resolution, err := server.resolveTaskRoleLLM(task, "worker")
	if err != nil {
		t.Fatal(err)
	}
	if resolution.Source != "task_chain" || resolution.Model != "chain-model" {
		t.Fatalf("resolution = %+v, want the task chain before any binding", resolution)
	}

	if err := manager.pg.SetAgentLLMProfile("worker", &boundID); err != nil {
		t.Fatal(err)
	}
	resolution, err = server.resolveTaskRoleLLM(task, "worker")
	if err != nil {
		t.Fatal(err)
	}
	if !resolution.Available || resolution.Source != "agent_binding" || resolution.Model != "bound-model" {
		t.Fatalf("resolution = %+v, want the binding to win", resolution)
	}

	resolution, err = server.resolveTaskRoleLLM(task, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if resolution.Source != "task_chain" || resolution.Model != "chain-model" {
		t.Fatalf("resolution = %+v, want the unbound role on the chain", resolution)
	}
}

func TestResolutionStorageFailureReturns500(t *testing.T) {
	manager, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer manager.Close()
	task, err := manager.CreateTask("resolution failure", "return server error", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.pg.Close(); err != nil {
		t.Fatal(err)
	}

	server := &Server{m: manager}
	request := httptest.NewRequest(http.MethodGet, "/api/tasks/1/llm/resolution", nil)
	request.SetPathValue("id", task.ID)
	recorder := httptest.NewRecorder()
	server.taskLLMResolutionHandler(recorder, request)
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestTokenStatsForMissingTaskKeepsArrays(t *testing.T) {
	server := &Server{m: &Manager{tasks: map[string]*Task{}}}
	request := httptest.NewRequest(http.MethodGet, "/api/exploration/tokens?task=missing", nil)
	recorder := httptest.NewRecorder()
	server.tokenStats(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		Workers  []db.TokenUsage        `json:"workers"`
		Sessions []db.SessionTokenUsage `json:"sessions"`
		Total    TokenTotalDTO          `json:"total"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Workers == nil || payload.Sessions == nil {
		t.Fatalf("empty collections must be arrays: %s", recorder.Body.String())
	}
}

func TestBatchControlLimitCountsDeduplicatedIDs(t *testing.T) {
	manager, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer manager.Close()
	server := admissionTestServer(manager, nil)

	post := func(payload any) *httptest.ResponseRecorder {
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/api/tasks/control/batch", bytes.NewReader(body))
		recorder := httptest.NewRecorder()
		server.controlTasksBatch(recorder, request)
		return recorder
	}

	normalized := post(map[string]any{
		"task_ids": []string{" 0009223372036854775807 ", "9223372036854775807", " bad-id ", "bad-id"},
		"action":   "pause",
	})
	if normalized.Code != http.StatusOK {
		t.Fatalf("normalized ids status=%d body=%s", normalized.Code, normalized.Body.String())
	}
	var normalizedPayload struct {
		Items []batchControlItem `json:"items"`
	}
	if err := json.Unmarshal(normalized.Body.Bytes(), &normalizedPayload); err != nil {
		t.Fatal(err)
	}
	if len(normalizedPayload.Items) != 2 ||
		normalizedPayload.Items[0].ID != "9223372036854775807" ||
		normalizedPayload.Items[1].ID != "bad-id" ||
		normalizedPayload.Items[1].Error != "bad task id" {
		t.Fatalf("normalized response = %+v", normalizedPayload.Items)
	}

	repeated := make([]string, maxBatchControlIDs+1)
	for i := range repeated {
		repeated[i] = "missing"
	}
	deduplicated := post(map[string]any{"task_ids": repeated, "action": "pause"})
	if deduplicated.Code != http.StatusOK {
		t.Fatalf("deduplicated ids status=%d body=%s", deduplicated.Code, deduplicated.Body.String())
	}
	var deduplicatedPayload struct {
		Items []batchControlItem `json:"items"`
	}
	if err := json.Unmarshal(deduplicated.Body.Bytes(), &deduplicatedPayload); err != nil {
		t.Fatal(err)
	}
	if len(deduplicatedPayload.Items) != 1 || deduplicatedPayload.Items[0].ID != "missing" {
		t.Fatalf("deduplicated response = %+v", deduplicatedPayload.Items)
	}

	unique := make([]string, maxBatchControlIDs+1)
	for i := range unique {
		unique[i] = fmt.Sprintf("missing-%d", i)
	}
	if recorder := post(map[string]any{"task_ids": unique, "action": "pause"}); recorder.Code != http.StatusBadRequest {
		t.Fatalf("unique ids status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestPauseTaskToolPersistsAndDequeues(t *testing.T) {
	manager, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer manager.Close()
	task := createTask(t, manager, "orchestrated pause", "persist queue pause", 0)
	if err := manager.EnqueueTask(task.ID, "bootstrap"); err != nil {
		t.Fatal(err)
	}

	server := admissionTestServer(manager, nil)
	server.engine.Pause(task.ID, agent.Causef("queued_for_admission", "queued", "test queue barrier"))
	input, err := json.Marshal(map[string]string{"task_id": task.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.toolPauseTask().Call(context.Background(), input, nil); err != nil {
		t.Fatal(err)
	}
	if !task.Paused || task.Queued || task.QueueMode != "bootstrap" || !server.engine.IsPaused(task.ID) {
		t.Fatalf("tool pause did not persist/dequeue: %+v paused=%v", task, server.engine.IsPaused(task.ID))
	}
	stored, err := manager.pg.GetTask(mustTaskID(t, task.ID))
	if err != nil {
		t.Fatal(err)
	}
	if stored == nil || !stored.Paused || stored.Queued {
		t.Fatalf("stored task = %+v, want paused and dequeued", stored)
	}
}

func TestPauseTaskToolUsesOrchestratorCause(t *testing.T) {
	manager, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer manager.Close()
	task := createTask(t, manager, "orchestrated cause", "keep audit reason", 0)

	server := admissionTestServer(manager, nil)
	execCtx := server.engine.execContextFor(context.Background(), task.ID)
	input, err := json.Marshal(map[string]string{"task_id": task.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.toolPauseTask().Call(context.Background(), input, nil); err != nil {
		t.Fatal(err)
	}
	if code, _, _, ok := agent.AbortReason(execCtx); !ok || code != "paused_by_orchestrator" {
		t.Fatalf("pause cause = (%q,%v), want paused_by_orchestrator", code, ok)
	}
}
