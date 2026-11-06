// SPDX-License-Identifier: AGPL-3.0-or-later
// Terminal reasons, abort causes and interruption rendering.

package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
)

func TestEveryTerminalReasonHasHint(t *testing.T) {
	reasons := []harness.TerminalReason{
		harness.ReasonCompleted, harness.ReasonMaxTurns, harness.ReasonTimeout,
		harness.ReasonModelError, harness.ReasonBlockingLimit, harness.ReasonPromptTooLong,
		harness.ReasonImageError, harness.ReasonStopHookPrevented, harness.ReasonHookStopped,
		harness.ReasonAbortedStreaming, harness.ReasonAbortedTools,
	}
	for _, r := range reasons {
		if strings.TrimSpace(reasonHint[r]) == "" {
			t.Errorf("terminal reason %q lacks a hint", r)
		}
	}
}

func TestAbortCausesAreUniqueAndDescribed(t *testing.T) {
	causes := []*AbortCause{
		AbortPausedByUser, AbortPausedByOrchestrator, AbortTaskDeleted, AbortPausedOnReload,
		AbortGoalMet, AbortSettleDrainTimeout, AbortKilledByPlanner, AbortWorkPausedByUser,
		AbortWorkCancelledByUser, AbortWorkFinished, AbortPausedRaceGuard,
		AbortChatStoppedByUser, AbortChatPausedWithTask, AbortChatTurnFinished,
		AbortShutdown, AbortRunHardTimeout,
	}
	seen := map[string]bool{}
	for _, c := range causes {
		if c.Code == "" || seen[c.Code] {
			t.Errorf("empty or duplicate code %q", c.Code)
		}
		seen[c.Code] = true
		if c.Short == "" || utf8.RuneCountInString(c.Short) > 40 {
			t.Errorf("%s short text invalid: %q", c.Code, c.Short)
		}
		if utf8.RuneCountInString(c.Text) <= utf8.RuneCountInString(c.Short) {
			t.Errorf("%s detail is not longer than its label", c.Code)
		}
	}
}

func TestAbortReasonSurvivesNestedContexts(t *testing.T) {
	type marker struct{}
	taskCtx, cancelTask := context.WithCancelCause(context.Background())
	defer cancelTask(nil)
	withValue := context.WithValue(taskCtx, marker{}, true)
	runCtx, cancelRun := context.WithTimeoutCause(withValue, time.Hour, AbortRunHardTimeout)
	defer cancelRun()

	cancelTask(AbortGoalMet)
	code, short, text, ok := AbortReason(runCtx)
	if !ok || code != "goal_met" {
		t.Fatalf("code=%q ok=%v, want goal_met", code, ok)
	}
	if short != AbortGoalMet.Short || !strings.Contains(text, "stopped") {
		t.Fatalf("cause text lost: %q / %q", short, text)
	}
}

func TestAbortReasonFallbacks(t *testing.T) {
	if _, _, _, ok := AbortReason(context.Background()); ok {
		t.Fatal("live context reported a cause")
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if code, _, _, ok := AbortReason(cancelled); !ok || code != "canceled_no_cause" {
		t.Fatalf("code=%q ok=%v, want canceled_no_cause", code, ok)
	}

	expired, cancelExpired := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancelExpired()
	<-expired.Done()
	if code, _, _, _ := AbortReason(expired); code != "deadline_exceeded" {
		t.Fatalf("code=%q, want deadline_exceeded", code)
	}
}

func TestTerminalTextAbortNamesCauseAndPendingTool(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(AbortKilledByPlanner)
	trace := &runTrace{startedAt: time.Now().Add(-2 * time.Minute)}
	trace.start("tu-9", "Bash", `{"command":"nmap -p- 10.0.0.1"}`)
	term := &harness.Terminal{
		Reason: harness.ReasonAbortedTools,
		Err:    context.Canceled,
		Turns:  4,
		Usage:  llm.Usage{InputTokens: 900, OutputTokens: 75},
	}
	summary, detail := terminalText(ctx, term, trace)
	if !strings.Contains(summary, "planner terminated") || strings.Contains(summary, "\n") {
		t.Fatalf("summary = %q", summary)
	}
	for _, want := range []string{"killed_by_planner", "aborted_tools", "4 turns", "Bash", "no result returned", "900"} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail lacks %q:\n%s", want, detail)
		}
	}
}

func TestTerminalTextDirectCancelKeepsCause(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(AbortChatStoppedByUser)
	summary, detail := terminalText(ctx, &harness.Terminal{Err: context.Canceled}, &runTrace{startedAt: time.Now()})
	if !strings.Contains(summary, "user stopped") || !strings.Contains(detail, "chat_stopped_by_user") {
		t.Fatalf("cause lost: %q\n%s", summary, detail)
	}
	if !strings.Contains(detail, "context_canceled") {
		t.Fatalf("synthesized terminal label missing:\n%s", detail)
	}
}

func TestTerminalTextAbortKeepsPartialText(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(AbortPausedByUser)
	summary, detail := terminalText(ctx, &harness.Terminal{
		Reason: harness.ReasonAbortedStreaming,
		Text:   "partial answer so far",
	}, &runTrace{startedAt: time.Now()})
	if !strings.Contains(summary, "user paused") {
		t.Fatalf("summary lacks cause: %q", summary)
	}
	if !strings.Contains(detail, "partial answer so far") {
		t.Fatalf("partial output lost:\n%s", detail)
	}
}

func TestTerminalTextCompletedToolNotBlamed(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(AbortShutdown)
	trace := &runTrace{startedAt: time.Now()}
	trace.start("tu-1", "Read", `{"path":"/etc/hosts"}`)
	trace.done("tu-1")
	_, detail := terminalText(ctx, &harness.Terminal{Reason: harness.ReasonAbortedStreaming}, trace)
	if strings.Contains(detail, "no result returned") || !strings.Contains(detail, "returned normally") {
		t.Fatalf("completed tool treated as pending:\n%s", detail)
	}
}

func TestTerminalTextBudgetAndErrorReasons(t *testing.T) {
	trace := &runTrace{startedAt: time.Now()}
	summary, _ := terminalText(context.Background(), &harness.Terminal{Reason: harness.ReasonMaxTurns}, trace)
	if !strings.Contains(summary, "run budget cap") || strings.Contains(summary, "interrupted") {
		t.Fatalf("max_turns summary = %q", summary)
	}
	_, detail := terminalText(context.Background(), &harness.Terminal{
		Reason: harness.ReasonModelError, Err: errors.New("429 slow down"),
	}, trace)
	if !strings.Contains(detail, "429 slow down") || !strings.Contains(detail, "model_error") {
		t.Fatalf("model error detail incomplete:\n%s", detail)
	}
}

func TestFirstLineStopsAtNewlineAndNeverSplitsRunes(t *testing.T) {
	if got := firstLine("head\ntail", 100); got != "head" {
		t.Fatalf("newline not cut: %q", got)
	}
	if got := firstLine(strings.Repeat("αβ", 10), 5); got != "αβαβα…" {
		t.Fatalf("rune split: %q", got)
	}
}
