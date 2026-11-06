// SPDX-License-Identifier: AGPL-3.0-or-later
// Fixed and formatted runtime activity summaries remain Korean.

package server

import (
	"fmt"
	"strings"
	"testing"
)

// The runtime activity summaries below are display-only dashboard transcript
// rows without node ids, so they never feed back into an agent context. They are
// therefore required to stay Korean; summaries that do feed the brain (seed
// intent and default description text) keep their original wording and are out
// of scope. Korean-ness is judged through assertKoreanError.
func TestRuntimeActivitySummariesLocalized(t *testing.T) {
	plain := map[string]string{
		"goalless_task_done": goallessTaskDoneSummary,
		"goal_breakdown_r0":  goalBreakdownRound0Summary,
		"queued_no_llm":      queuedNoLLMSummary,
		"queued_fifo":        queuedFIFOSummary,
	}
	for label, msg := range plain {
		assertKoreanError(t, label, msg)
	}

	fmtCases := map[string]string{
		"planner_round":       plannerRoundSummaryFmt,
		"timeout_final_round": timeoutFinalRoundSummaryFmt,
		"queued_conc_limit":   queuedConcurrencyLimitSummaryFmt,
	}
	for label, format := range fmtCases {
		assertKoreanIntPlaceholder(t, label, format, 7)
	}
}

// assertKoreanIntPlaceholder checks that a "%d" summary still carries its verb,
// renders Korean and actually substitutes the numeric argument.
func assertKoreanIntPlaceholder(t *testing.T, label, format string, value int) {
	t.Helper()
	if !strings.Contains(format, "%d") {
		t.Fatalf("%s: 포맷 인자 %%d 가 사라졌습니다: %q", label, format)
	}
	rendered := fmt.Sprintf(format, value)
	assertKoreanError(t, label, rendered)
	if !strings.Contains(rendered, fmt.Sprint(value)) {
		t.Fatalf("%s: 포맷 인자가 결과에 반영되지 않았습니다: %q", label, rendered)
	}
}
