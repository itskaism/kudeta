// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/itskaism/kudeta/agent"
)

// The engine records a named cause on every cancellation so the settlement
// path can tell a pause, a delete, a planner kill and completion apart.

func TestPauseCancelsExecutionWithUserCause(t *testing.T) {
	engine := NewEngine(nil)
	execCtx := engine.execContextFor(context.Background(), "t1")
	workCtx, cancelWork := context.WithCancelCause(execCtx)
	defer cancelWork(nil)

	engine.Pause("t1", agent.AbortPausedByUser)

	code, _, _, ok := agent.AbortReason(workCtx)
	if !ok || code != "paused_by_user" {
		t.Fatalf("abort cause = (%q,%v), want paused_by_user", code, ok)
	}
}

func TestKillWorkCancelsOnlyTheAddressedWork(t *testing.T) {
	engine := NewEngine(nil)
	taskCtx := engine.execContextFor(context.Background(), "t1")
	workCtx, cancelWork := context.WithCancelCause(taskCtx)
	engine.registerWork(7, cancelWork)

	if err := engine.KillWork(7); err != nil {
		t.Fatalf("kill work: %v", err)
	}
	if code, _, _, _ := agent.AbortReason(workCtx); code != "killed_by_planner" {
		t.Fatalf("work cause = %q, want killed_by_planner", code)
	}
	if taskCtx.Err() != nil {
		t.Fatal("killing one work cancelled the task context")
	}
	_, complete := engine.detachWork(7)
	complete(nil)
}

func TestControlWorkUsesActionSpecificCause(t *testing.T) {
	cases := []struct {
		action string
		code   string
	}{
		{action: "pause", code: "work_paused_by_user"},
		{action: "cancel", code: "work_cancelled_by_user"},
	}
	for _, testCase := range cases {
		t.Run(testCase.action, func(t *testing.T) {
			engine := NewEngine(nil)
			workCtx, cancelWork := context.WithCancelCause(context.Background())
			engine.registerWork(11, cancelWork)

			settled := make(chan error, 1)
			go func() { settled <- engine.ControlWork(context.Background(), 11, testCase.action) }()
			<-workCtx.Done()

			if code, _, _, _ := agent.AbortReason(workCtx); code != testCase.code {
				t.Fatalf("cause = %q, want %q", code, testCase.code)
			}
			action, complete := engine.detachWork(11)
			if action != testCase.action {
				t.Fatalf("recorded action = %q, want %q", action, testCase.action)
			}
			complete(nil)
			if err := <-settled; err != nil {
				t.Fatalf("control work: %v", err)
			}
		})
	}
}

func TestControlWorkReturnsSettlementFailure(t *testing.T) {
	engine := NewEngine(nil)
	workCtx, cancelWork := context.WithCancelCause(context.Background())
	engine.registerWork(12, cancelWork)

	settled := make(chan error, 1)
	go func() { settled <- engine.ControlWork(context.Background(), 12, "pause") }()
	<-workCtx.Done()

	_, complete := engine.detachWork(12)
	want := errors.New("pause write failed")
	complete(want)
	if got := <-settled; !errors.Is(got, want) {
		t.Fatalf("control error = %v, want %v", got, want)
	}
}

func TestControlWorkTimeoutReleasesReservation(t *testing.T) {
	engine := NewEngine(nil)
	_, cancelWork := context.WithCancelCause(context.Background())
	engine.registerWork(13, cancelWork)

	waitCtx, stop := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stop()
	if err := engine.ControlWork(waitCtx, 13, "pause"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("control error = %v, want deadline exceeded", err)
	}

	engine.workMu.Lock()
	run := engine.work[13]
	engine.workMu.Unlock()
	if run == nil || run.action != "" {
		t.Fatalf("reservation left behind after timeout: %+v", run)
	}
	_, complete := engine.detachWork(13)
	complete(nil)
}

func TestControlWorkRejectsSecondController(t *testing.T) {
	engine := NewEngine(nil)
	workCtx, cancelWork := context.WithCancelCause(context.Background())
	engine.registerWork(14, cancelWork)

	first := make(chan error, 1)
	go func() { first <- engine.ControlWork(context.Background(), 14, "pause") }()
	<-workCtx.Done()

	if err := engine.ControlWork(context.Background(), 14, "cancel"); !errors.Is(err, errWorkControlConflict) {
		t.Fatalf("second control error = %v, want conflict", err)
	}
	action, complete := engine.detachWork(14)
	if action != "pause" {
		t.Fatalf("winning action = %q, want pause", action)
	}
	complete(nil)
	if err := <-first; err != nil {
		t.Fatalf("first control: %v", err)
	}
}

func TestTaskExecutionPausedClassifiesRecoverableCauses(t *testing.T) {
	recoverable := []*agent.AbortCause{
		agent.AbortPausedByUser,
		agent.AbortPausedByOrchestrator,
		agent.AbortPausedRaceGuard,
		agent.AbortTaskDeleted,
		agent.Causef("paused_on_reload", "reload", "reload"),
		agent.Causef("queued_for_admission", "queue", "queue"),
		agent.Causef("llm_unavailable_queued", "llm", "llm"),
	}
	for _, cause := range recoverable {
		if !taskExecutionPaused(cause) {
			t.Errorf("taskExecutionPaused(%q) = false, want true", cause.Code)
		}
	}
	for _, cause := range []*agent.AbortCause{
		agent.AbortGoalMet,
		agent.AbortSettleDrainTimeout,
		agent.AbortKilledByPlanner,
	} {
		if taskExecutionPaused(cause) {
			t.Errorf("taskExecutionPaused(%q) = true, want false", cause.Code)
		}
	}
	if taskExecutionPaused(errors.New("plain error")) {
		t.Fatal("a plain error was classified as a pause")
	}
}

func TestCancelExecPreservesDistinctTerminalCauses(t *testing.T) {
	for _, testCase := range []struct {
		cause *agent.AbortCause
		code  string
	}{
		{cause: agent.AbortSettleDrainTimeout, code: "settle_drain_timeout"},
		{cause: agent.AbortGoalMet, code: "goal_met"},
	} {
		engine := NewEngine(nil)
		execCtx := engine.execContextFor(context.Background(), "t9")
		engine.cancelExec("t9", testCase.cause)
		if code, _, _, _ := agent.AbortReason(execCtx); code != testCase.code {
			t.Fatalf("cause = %q, want %q", code, testCase.code)
		}
	}
}

func TestExecContextWhilePausedUsesRaceGuard(t *testing.T) {
	engine := NewEngine(nil)
	engine.Pause("t2", agent.AbortPausedByUser)

	execCtx := engine.execContextFor(context.Background(), "t2")
	if execCtx.Err() == nil {
		t.Fatal("paused task received a live context")
	}
	if code, _, _, _ := agent.AbortReason(execCtx); code != "paused_race_guard" {
		t.Fatalf("cause = %q, want paused_race_guard", code)
	}
}

func TestPauseThenResumeYieldsFreshLiveContext(t *testing.T) {
	engine := NewEngine(nil)
	first := engine.execContextFor(context.Background(), "t3")
	engine.Pause("t3", agent.AbortPausedByUser)
	if first.Err() == nil {
		t.Fatal("pause did not cancel the old context")
	}

	engine.paused.Delete("t3")
	second := engine.execContextFor(context.Background(), "t3")
	if second.Err() != nil {
		t.Fatalf("fresh context is already cancelled: %v", context.Cause(second))
	}
}

func TestExecutionCauseSurvivesImmediateResume(t *testing.T) {
	engine := NewEngine(nil)
	task := &Task{ID: "t4", notify: make(chan struct{}, 1)}
	execCtx := engine.execContextFor(context.Background(), task.ID)

	engine.Pause(task.ID, agent.AbortPausedByUser)
	engine.Resume(task)

	if engine.IsPaused(task.ID) {
		t.Fatal("resume left the pause flag set")
	}
	if execCtx.Err() == nil || !taskExecutionPaused(context.Cause(execCtx)) {
		t.Fatalf("cause %v was not retained as a pause", context.Cause(execCtx))
	}
}

func TestResumeLeavesDeleteBarrierAndPauseIntact(t *testing.T) {
	engine := NewEngine(nil)
	task := &Task{ID: "t5", notify: make(chan struct{}, 1)}
	engine.paused.Store(task.ID, true)
	engine.deleting.Store(task.ID, true)

	engine.Resume(task)
	if !engine.IsPaused(task.ID) {
		t.Fatal("resume cleared the pause owned by deletion")
	}
}

func TestBootstrapAdmissionClearsQueuedPause(t *testing.T) {
	engine := NewEngine(nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	task := &Task{ID: "t6", notify: make(chan struct{}, 1)}
	server := &Server{engine: engine, ctx: ctx}
	engine.Pause(task.ID, agent.AbortPausedByUser)

	server.startAdmittedTask(task, "bootstrap")
	if engine.IsPaused(task.ID) {
		t.Fatal("bootstrap admission left the task behind the pause barrier")
	}
}
