// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itskaism/kudeta/agent"
)

// A delete barrier freezes new task-owned work while already admitted work
// drains. Abort restores the previous barrier state; commit stops everything.

func TestDeleteBarrierBlocksNewOperationsUntilAborted(t *testing.T) {
	engine := NewEngine(nil)
	const taskID = "42"

	if !engine.beginTaskOperation(taskID) {
		t.Fatal("first operation was rejected")
	}
	if !engine.BeginDelete(taskID) {
		t.Fatal("first delete did not win the barrier")
	}
	if !engine.IsDeleting(taskID) || !engine.IsPaused(taskID) {
		t.Fatalf("barrier state deleting=%v paused=%v", engine.IsDeleting(taskID), engine.IsPaused(taskID))
	}
	if engine.beginTaskOperation(taskID) {
		t.Fatal("operation admitted after the barrier was installed")
	}
	if got := engine.inflightCount(taskID); got != 1 {
		t.Fatalf("admitted operation no longer drains, inflight=%d", got)
	}
	engine.decInflight(taskID)

	if engine.BeginDelete(taskID) {
		t.Fatal("duplicate delete won the barrier")
	}
	engine.AbortDelete(taskID, false)
	if engine.IsPaused(taskID) {
		t.Fatal("aborted delete kept the temporary pause")
	}
	if !engine.beginTaskOperation(taskID) {
		t.Fatal("abort did not reopen admission")
	}
	engine.decInflight(taskID)
}

func TestAbortDeleteKeepsPreExistingPause(t *testing.T) {
	engine := NewEngine(nil)
	engine.Pause("43", agent.AbortPausedByUser)
	if !engine.BeginDelete("43") {
		t.Fatal("barrier not installed")
	}
	engine.AbortDelete("43", true)
	if !engine.IsPaused("43") {
		t.Fatal("aborted delete cleared the user's pause")
	}
}

func TestBeginTaskDeleteWaitsForLifecycleLock(t *testing.T) {
	server := &Server{engine: NewEngine(nil)}
	server.concMu.Lock()
	result := make(chan bool, 1)
	go func() { result <- server.beginTaskDelete("44") }()

	select {
	case <-result:
		t.Fatal("delete bypassed the lifecycle lock")
	case <-time.After(20 * time.Millisecond):
	}
	if server.engine.IsDeleting("44") {
		t.Fatal("barrier installed while the lifecycle lock was held")
	}

	server.concMu.Unlock()
	select {
	case ok := <-result:
		if !ok {
			t.Fatal("barrier lost after the lifecycle lock was released")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for the barrier")
	}
	server.engine.AbortDelete("44", false)
}

func TestDeletingTaskKeepsConcurrencySlotUntilCommit(t *testing.T) {
	task := &Task{ID: "45", Status: "running"}
	server := &Server{engine: NewEngine(nil)}
	if !server.engine.BeginDelete(task.ID) {
		t.Fatal("barrier not installed")
	}
	if !server.occupiesConcurrencySlot(task) {
		t.Fatal("temporary delete pause released the slot before commit")
	}
	server.engine.AbortDelete(task.ID, false)
}

func TestLifecycleAdmissionRechecksBarrierAfterLock(t *testing.T) {
	task := &Task{ID: "46", notify: make(chan struct{}, 1)}
	manager := &Manager{tasks: map[string]*Task{task.ID: task}}
	server := &Server{m: manager, engine: NewEngine(manager)}

	blocked := func(run func() error) {
		t.Helper()
		server.concMu.Lock()
		started := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			close(started)
			done <- run()
		}()
		<-started
		if !server.engine.BeginDelete(task.ID) {
			t.Fatal("barrier not installed")
		}
		server.concMu.Unlock()
		if err := <-done; err == nil || !strings.Contains(err.Error(), "being deleted") {
			t.Fatalf("operation passed a barrier installed while waiting: %v", err)
		}
		server.engine.AbortDelete(task.ID, false)
	}

	blocked(func() error {
		_, err := server.applyTaskControl(task, "pause")
		return err
	})
	blocked(func() error {
		_, err := server.admitTask(task, "resume")
		return err
	})
}

func TestAbortDeleteRestoresPersistedBarrierState(t *testing.T) {
	manager, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer manager.Close()
	task, err := manager.CreateTask("abort barrier", "restore persisted state", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = manager.DeleteTask(task.ID, DeleteTaskOptions{}) }()
	server := &Server{m: manager, engine: NewEngine(manager)}

	// An in-memory pause alone is stale: the committed row is running.
	server.engine.Pause(task.ID, agent.AbortPausedByUser)
	if !server.beginTaskDelete(task.ID) {
		t.Fatal("first barrier not installed")
	}
	server.abortTaskDelete(task.ID)
	if server.engine.IsPaused(task.ID) {
		t.Fatal("stale engine pause survived an abort")
	}

	// A queued row keeps its execution barrier even if the engine was running.
	if err := manager.EnqueueTask(task.ID, "resume"); err != nil {
		t.Fatal(err)
	}
	if !server.beginTaskDelete(task.ID) {
		t.Fatal("second barrier not installed")
	}
	server.abortTaskDelete(task.ID)
	if !server.engine.IsPaused(task.ID) {
		t.Fatal("persisted queued task lost its barrier after abort")
	}
}

func TestStopTaskCancelsRuntimeAndDropsState(t *testing.T) {
	engine := NewEngine(nil)
	const taskID = "47"
	engine.deleteMu.RLock()
	runtime := engine.registerTaskRoutines(context.Background(), taskID, 1)
	engine.started.Store(taskID, true)
	engine.lastAct.Store(taskID, int64(1))
	engine.paused.Store(taskID, true)
	engine.plannerRound.Store(taskID, 3)
	engine.coordStarted.Store(taskID, true)
	engine.deleteMu.RUnlock()

	stopped := make(chan struct{})
	runTaskRoutine(runtime, func(ctx context.Context) {
		<-ctx.Done()
		close(stopped)
	})
	engine.StopTask(taskID)

	select {
	case <-stopped:
	default:
		t.Fatal("StopTask returned before the runtime was cancelled")
	}
	if engine.Started(taskID) || engine.IsPaused(taskID) || engine.IsDeleting(taskID) {
		t.Fatalf("lifecycle state survived: started=%v paused=%v deleting=%v",
			engine.Started(taskID), engine.IsPaused(taskID), engine.IsDeleting(taskID))
	}
	for name, state := range map[string]func() bool{
		"last activity": func() bool { _, ok := engine.lastAct.Load(taskID); return ok },
		"planner round": func() bool { _, ok := engine.plannerRound.Load(taskID); return ok },
		"coordinator":   func() bool { _, ok := engine.coordStarted.Load(taskID); return ok },
	} {
		if state() {
			t.Fatalf("%s state survived StopTask", name)
		}
	}
	engine.runtimeMu.Lock()
	_, retained := engine.runtimes[taskID]
	engine.runtimeMu.Unlock()
	if retained {
		t.Fatal("runtime survived StopTask")
	}
}

func TestCanonicalTaskIDNormalizes(t *testing.T) {
	for raw, want := range map[string]string{"42": "42", "00042": "42", "+42": "42"} {
		if got, ok := canonicalTaskID(raw); !ok || got != want {
			t.Errorf("canonicalTaskID(%q) = (%q,%v), want (%q,true)", raw, got, ok, want)
		}
	}
	for _, raw := range []string{"", "0", "-1", "abc", "42x"} {
		if got, ok := canonicalTaskID(raw); ok {
			t.Errorf("canonicalTaskID(%q) = (%q,true), want invalid", raw, got)
		}
	}
}

func TestCancelChatThenWaitForQuiescence(t *testing.T) {
	engine := NewEngine(nil)
	chatCtx, chatCancel := context.WithCancelCause(context.Background())
	server := &Server{
		engine:     engine,
		chatBusy:   map[string]bool{"48": true},
		chatCancel: map[string]context.CancelCauseFunc{"48": chatCancel},
	}
	if !engine.beginTaskOperation("48") {
		t.Fatal("operation not admitted")
	}

	cancelled := make(chan struct{})
	releaseChat := make(chan struct{})
	go func() {
		<-chatCtx.Done()
		close(cancelled)
		<-releaseChat
		server.finishTaskChat("48", chatCancel)
	}()
	if !server.cancelTaskChat("48", agent.AbortTaskDeleted) {
		t.Fatal("active chat was not cancelled")
	}
	<-cancelled

	waited := make(chan error, 1)
	waitCtx, cancelWait := context.WithTimeout(context.Background(), time.Second)
	defer cancelWait()
	go func() { waited <- server.waitTaskQuiescent(waitCtx, "48") }()

	select {
	case err := <-waited:
		t.Fatalf("wait returned with an active chat and operation: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	close(releaseChat)
	select {
	case err := <-waited:
		t.Fatalf("wait returned with an active operation: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	engine.decInflight("48")
	if err := <-waited; err != nil {
		t.Fatalf("wait for quiescence: %v", err)
	}
}

func TestWaitTaskQuiescentHonorsContext(t *testing.T) {
	server := &Server{
		engine:     NewEngine(nil),
		chatBusy:   map[string]bool{"49": true},
		chatCancel: map[string]context.CancelCauseFunc{},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := server.waitTaskQuiescent(ctx, "49"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait error = %v, want deadline exceeded", err)
	}
}

func TestTaskChatStatusReadsBusyState(t *testing.T) {
	manager := &Manager{tasks: map[string]*Task{"50": {ID: "50"}}}
	server := &Server{
		m:          manager,
		chatBusy:   map[string]bool{"50": true},
		chatCancel: map[string]context.CancelCauseFunc{},
	}
	request := httptest.NewRequest(http.MethodGet, "/api/tasks/50/chat/status", nil)
	request.SetPathValue("id", "50")
	recorder := httptest.NewRecorder()

	server.taskChatStatus(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var status struct {
		Running bool `json:"running"`
	}
	if err := json.NewDecoder(recorder.Body).Decode(&status); err != nil {
		t.Fatal(err)
	}
	if !status.Running {
		t.Fatal("busy chat was reported idle")
	}
}

func TestChatUploadRejectedBehindDeleteBarrier(t *testing.T) {
	dataDir := t.TempDir()
	manager := &Manager{dir: dataDir, tasks: map[string]*Task{"51": {ID: "51"}}}
	server := &Server{m: manager, engine: NewEngine(manager)}
	if !server.engine.BeginDelete("51") {
		t.Fatal("barrier not installed")
	}

	request := httptest.NewRequest(http.MethodPost, "/api/chat/upload?scope=task&id=51", nil)
	recorder := httptest.NewRecorder()
	server.chatUpload(recorder, request)
	if recorder.Code != http.StatusConflict {
		t.Fatalf("upload status=%d body=%s, want 409", recorder.Code, recorder.Body.String())
	}
	if _, err := os.Stat(filepath.Join(dataDir, "tasks", "51")); !os.IsNotExist(err) {
		t.Fatalf("upload recreated the task directory: %v", err)
	}
}

func TestCommittedDeleteReportsCleanupWarning(t *testing.T) {
	recorder := httptest.NewRecorder()
	result := DeleteTaskResult{Deleted: "52", FilesDeleted: true}
	err := &taskDeleteCommittedError{err: errors.New("remove staged task files: permission denied")}

	writeCommittedTaskDelete(recorder, result, err)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var decoded DeleteTaskResult
	if err := json.NewDecoder(recorder.Body).Decode(&decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Deleted != "52" || !decoded.FilesDeleted || !strings.Contains(decoded.CleanupWarning, "cleanup incomplete") {
		t.Fatalf("unexpected response: %+v", decoded)
	}
}
