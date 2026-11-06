// SPDX-License-Identifier: AGPL-3.0-or-later
// Task-level deadline and endgame flag carried on the run context.

package agent

import (
	"context"
	"time"
)

// TaskClock gives a worker or planner run its task's absolute deadline so the
// run can shrink its own wall-clock budget to the remaining time and choose the
// right wrap-up wording (per-run budget vs task timeout). The engine attaches it
// to the run context. The zero value is "no task timeout", which keeps the
// pre-deadline behavior.
type TaskClock struct {
	DeadlineUnix int64 // absolute deadline in unix seconds; 0 = none
	Final        bool  // coordinator-driven terminal planner round
}

type taskClockKey struct{}

// WithTaskClock attaches a clock to ctx for the run.
func WithTaskClock(ctx context.Context, tc TaskClock) context.Context {
	return context.WithValue(ctx, taskClockKey{}, tc)
}

// taskClockFrom reads the attached clock; absent means the zero value.
func taskClockFrom(ctx context.Context) TaskClock {
	if v, ok := ctx.Value(taskClockKey{}).(TaskClock); ok {
		return v
	}
	return TaskClock{}
}

// clampMaxDuration combines a task deadline with a run's own budget.
//
//   - ownBudget is the agent's configured run_seconds (0 = unlimited).
//   - It returns the effective MaxDuration and whether the task deadline is the
//     binding constraint (remaining ≤ ownBudget, or no own budget at all). With no
//     deadline both are returned unchanged.
//
// The effective duration never drops to 0 or below: harness reads ≤0 as
// "unlimited", and at the deadline we still want a finite final second.
func clampMaxDuration(deadlineUnix int64, ownBudget time.Duration) (eff time.Duration, clamped bool) {
	if deadlineUnix <= 0 {
		return ownBudget, false
	}
	remaining := time.Until(time.Unix(deadlineUnix, 0))
	if remaining < time.Second {
		remaining = time.Second
	}
	clamped = ownBudget <= 0 || remaining <= ownBudget
	eff = remaining
	if ownBudget > 0 && ownBudget < remaining {
		eff = ownBudget
	}
	return eff, clamped
}
