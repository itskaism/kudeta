// SPDX-License-Identifier: AGPL-3.0-or-later

package sidequestion

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode"
)

// korean asserts that a user-facing literal is non-empty, contains Hangul and
// has no Han ideograph (which would mean leftover untranslated Chinese).
func korean(t *testing.T, label, text string) {
	t.Helper()
	if text == "" {
		t.Fatalf("%s: 빈 메시지", label)
	}
	hangul := false
	for _, r := range text {
		if unicode.Is(unicode.Han, r) {
			t.Fatalf("%s: 중국어 한자가 남아 있습니다: %q", label, text)
		}
		hangul = hangul || unicode.Is(unicode.Hangul, r)
	}
	if !hangul {
		t.Fatalf("%s: 한글이 없습니다: %q", label, text)
	}
}

// TestSideQuestionOutputsLocalized guards the user-visible error and notice
// literals surfaced through the 곁질문 panel.
func TestSideQuestionOutputsLocalized(t *testing.T) {
	korean(t, "ErrContextBudget", ErrContextBudget.Error())
	korean(t, "errSideModelInterrupted", errSideModelInterrupted.Error())
	korean(t, "errSideNoAnswer", errSideNoAnswer.Error())
	korean(t, "msgSideToolUnavailable", msgSideToolUnavailable)
	korean(t, "errSideSummaryCallCap", errSideSummaryCallCap.Error())
	korean(t, "sideSummaryFailedPrefix", sideSummaryFailedPrefix)
	korean(t, "errSideSummaryIncomplete", errSideSummaryIncomplete.Error())
	korean(t, "errSideSummaryOverBudget", errSideSummaryOverBudget.Error())
	korean(t, "errSideHistoryCursor", errSideHistoryCursor.Error())
	korean(t, "errSideCompactionStalled", errSideCompactionStalled.Error())
}

// TestSideQuestionBudgetSentinelPreserved keeps the exported sentinel
// identifiable through wrapping.
func TestSideQuestionBudgetSentinelPreserved(t *testing.T) {
	if !errors.Is(fmt.Errorf("prepare: %w", ErrContextBudget), ErrContextBudget) {
		t.Fatal("ErrContextBudget 센티넬 식별(errors.Is)이 깨졌습니다")
	}
}

// TestSideQuestionBrainPromptsPreserved: the answering and summary prompts are
// the benchmarked English brain text; only user-facing output is localized.
func TestSideQuestionBrainPromptsPreserved(t *testing.T) {
	for _, c := range []struct{ label, text, opening string }{
		{"instruction", instruction, "This is an independent side question."},
		{"summaryInstruction", summaryInstruction, "You only produce a short summary"},
	} {
		if c.text == "" || !strings.HasPrefix(c.text, c.opening) {
			t.Errorf("%s: 두뇌 프롬프트가 바뀌었습니다", c.label)
		}
	}
}
