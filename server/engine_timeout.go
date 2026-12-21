// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
)

// A task with a wall-clock timeout is settled in order: gate new work, let
// running work drain, run one final judgement and write the terminal state.
// The coordinator keeps absolute time across pauses.
const (
	settleDrainGrace     = 90 * time.Second
	deadlinePollInterval = 2 * time.Second
	deadlineMaxSleep     = 30 * time.Second
)

func (e *Engine) isSettling(taskID string) bool {
	value, ok := e.settling.Load(taskID)
	return ok && value.(bool)
}

// markSettling wins once; later callers observe false.
func (e *Engine) markSettling(taskID string) bool {
	_, existed := e.settling.LoadOrStore(taskID, true)
	return !existed
}

func (e *Engine) inflightCounter(taskID string) *int64 {
	slot, _ := e.inflight.LoadOrStore(taskID, new(int64))
	return slot.(*int64)
}

// beginTaskOperation admits a task-owned operation unless deletion has already
// installed its barrier, making the drain check race-free.
func (e *Engine) beginTaskOperation(taskID string) bool {
	e.deleteMu.RLock()
	defer e.deleteMu.RUnlock()
	if e.IsDeleting(taskID) {
		return false
	}
	atomic.AddInt64(e.inflightCounter(taskID), 1)
	return true
}

func (e *Engine) decInflight(taskID string) { atomic.AddInt64(e.inflightCounter(taskID), -1) }

func (e *Engine) inflightCount(taskID string) int64 {
	return atomic.LoadInt64(e.inflightCounter(taskID))
}

// taskDeadline returns the absolute unix deadline, preferring the value stamped
// this process and otherwise seeding from the persisted handle. Zero means no
// timeout or no stamp yet.
func (e *Engine) taskDeadline(t *Task) int64 {
	if value, ok := e.deadline.Load(t.ID); ok {
		return value.(int64)
	}
	if persisted := t.lifecycleSnapshot().DeadlineAt; persisted > 0 {
		e.deadline.Store(t.ID, persisted)
		return persisted
	}
	return 0
}

// resetTimeoutRevival drops the completed run's clock after the database reset
// a timed-out task for another run. The configured timeout stays on the task.
func (e *Engine) resetTimeoutRevival(taskID string) {
	e.settling.Delete(taskID)
	e.deadline.Delete(taskID)
	e.stamped.Delete(taskID)
	e.coordStarted.Delete(taskID)
}

// stampFirstRun records first_run_at (and deadline_at when TimeoutSeconds > 0)
// once per process. A failed write clears the stamp so the next run retries.
func (e *Engine) stampFirstRun(t *Task) {
	if t == nil || e.m == nil || e.m.pg == nil {
		return
	}
	if _, stamped := e.stamped.LoadOrStore(t.ID, true); stamped {
		return
	}
	deadline, err := e.m.StampTaskFirstRun(t.ID)
	if err != nil {
		log.Printf("[deadline] task %s failed to stamp first_run: %v", t.ID, err)
		e.stamped.Delete(t.ID)
		return
	}
	if deadline > 0 {
		e.deadline.Store(t.ID, deadline)
		log.Printf("[deadline] task %s first run, deadline at %s", t.ID, time.Unix(deadline, 0).Format("2006-01-02 15:04:05"))
	}
}

// clockCtx decorates a run with the task deadline. The final round always gets
// a clock so the planner can use the timeout wording even without one.
func (e *Engine) clockCtx(base context.Context, t *Task, final bool) context.Context {
	deadline := e.taskDeadline(t)
	if deadline <= 0 && !final {
		return base
	}
	return agent.WithTaskClock(base, agent.TaskClock{DeadlineUnix: deadline, Final: final})
}

// startDeadlineCoordinator starts the per-task timer once, both for live runs
// and for restored tasks that still need a settlement.
func (e *Engine) startDeadlineCoordinator(ctx context.Context, t *Task) {
	if t == nil || t.TimeoutSeconds <= 0 {
		return
	}
	e.deleteMu.RLock()
	if e.IsDeleting(t.ID) {
		e.deleteMu.RUnlock()
		return
	}
	if _, started := e.coordStarted.LoadOrStore(t.ID, true); started {
		e.deleteMu.RUnlock()
		return
	}
	runtime := e.registerTaskRoutines(ctx, t.ID, 1)
	e.deleteMu.RUnlock()
	runTaskRoutine(runtime, func(loopCtx context.Context) { e.deadlineCoordinator(loopCtx, t) })
}

func (e *Engine) deadlineCoordinator(ctx context.Context, t *Task) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		if isTerminalStatus(e.m.TaskStatus(t.ID)) {
			return
		}
		deadline := e.taskDeadline(t)
		if deadline <= 0 {
			// Not stamped until the task really runs.
			if sleepCtx(ctx, deadlinePollInterval) {
				return
			}
			continue
		}
		if remaining := time.Until(time.Unix(deadline, 0)); remaining > 0 {
			if sleepCtx(ctx, min(remaining, deadlineMaxSleep)) {
				return
			}
			continue
		}
		e.settleTask(ctx, t)
		return
	}
}

func (e *Engine) settleTask(ctx context.Context, t *Task) {
	if !e.markSettling(t.ID) {
		return
	}
	log.Printf("[deadline] task %s reached the timeout limit, entering the settle sequence", t.ID)

	hardStop := time.Now().Add(settleDrainGrace)
	for e.inflightCount(t.ID) > 0 {
		if time.Now().After(hardStop) {
			log.Printf("[deadline] task %s drain timed out (%s), hard-cancelling running runs", t.ID, settleDrainGrace)
			e.cancelExec(t.ID, agent.AbortSettleDrainTimeout)
			_ = sleepCtx(ctx, 3*time.Second)
			break
		}
		if sleepCtx(ctx, 500*time.Millisecond) {
			return
		}
	}

	met := e.runFinalPlannerRound(ctx, t)
	if !e.beginTaskOperation(t.ID) {
		return
	}
	defer e.decInflight(t.ID)

	status := "timeout"
	if met {
		status = "done"
	}
	won, err := e.m.SetTaskStatusGuarded(t.ID, status)
	switch {
	case err != nil:
		log.Printf("[deadline] task %s failed to settle the terminal state: %v", t.ID, err)
	case won:
		log.Printf("[deadline] task %s settle complete, terminal state=%s", t.ID, status)
	default:
		log.Printf("[deadline] task %s was already terminal when settling, keeping the original state", t.ID)
	}
}

// runFinalPlannerRound performs one last goal judgement with the timeout
// wording. It waits, bounded by ctx, for a model to become resolvable.
func (e *Engine) runFinalPlannerRound(ctx context.Context, t *Task) (met bool) {
	if e.IsDeleting(t.ID) {
		return false
	}
	planner, _ := e.snapshotFor(t)
	for planner == nil {
		if sleepCtx(ctx, deadlinePollInterval) {
			return false
		}
		if isTerminalStatus(e.m.TaskStatus(t.ID)) || e.IsDeleting(t.ID) {
			return false
		}
		planner, _ = e.snapshotFor(t)
	}

	// Not tied to execCancel: a pause or hard drain must not abort the final
	// judgement.
	finalCtx := e.clockCtx(ctx, t, true)
	if !e.beginTaskOperation(t.ID) {
		return false
	}
	defer e.decInflight(t.ID)

	emit := func(activity db.Activity) { e.emitActivity(t, activity) }
	e.emitActivity(t, db.Activity{Worker: "planner", Kind: "round",
		Summary: fmt.Sprintf(timeoutFinalRoundSummaryFmt, e.nextPlannerRound(t.ID))})
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	e.BeginLLMCall(t.ID)
	met, reason, err := planner.Plan(finalCtx, taskID, e.m.assets, t.Store, t.Goal, t.drainTriggers(), emit)
	e.EndLLMCall(t.ID)
	if err != nil {
		log.Printf("[deadline] task %s final planning error: %v", t.ID, err)
	} else if met {
		log.Printf("[deadline] task %s final judgment: goal met: %s", t.ID, reason)
	}
	return met
}
