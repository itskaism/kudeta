// SPDX-License-Identifier: AGPL-3.0-or-later

package intercept

import (
	"fmt"
	"strings"
	"testing"
)

// User-facing approval and judge messages must be Korean.
func TestDecisionMessagesAreKorean(t *testing.T) {
	for _, c := range []struct{ name, text string }{
		{"review context incomplete", msgReviewContextIncomplete},
		{"model approval failed", msgModelApprovalFailed},
		{"model output unparsable", msgModelOutputUnparsable},
		{"work cancelled", reasonWorkCanceled},
		{"work cancelled before execution", reasonWorkCanceledPreExec},
		{"approval timeout", reasonApprovalTimeout},
		{"manual deny", reasonManualDeny},
		{"manual allow", reasonManualAllow},
		{"already decided", ErrAlreadyDecided.Error()},
	} {
		assertKorean(t, c.name, c.text)
	}
}

// The verdict labels are externally visible on approval rows.
func TestJudgeActionLabelsAreKorean(t *testing.T) {
	useLanguage(t, "ko")
	for _, action := range []string{"allow", "deny", "ask"} {
		assertKorean(t, action, judgeActionLabel(action))
	}
	if got := judgeActionLabel("weird"); got != "weird" {
		t.Errorf("unknown action = %q, want passthrough", got)
	}
}

// An unknown language still falls back to the Korean table.
func TestJudgeActionLabelsFallBackToKorean(t *testing.T) {
	useLanguage(t, "xx")
	if got := judgeActionLabel("allow"); got != "허용" {
		t.Errorf("fallback label = %q", got)
	}
}

func TestDefaultMessagesCarryTheRuleName(t *testing.T) {
	for _, action := range []string{"deny", "ask"} {
		msg := defaultMessage(action, "R7")
		assertKorean(t, action, msg)
		if !strings.Contains(msg, "R7") {
			t.Errorf("%s message lost the rule name: %q", action, msg)
		}
	}
	if got := defaultMessage("allow", "R7"); got != "" {
		t.Errorf("allow message = %q, want empty", got)
	}
}

// The activity summary must keep the markers the transcript UI parses:
// `(#<id>)` for the pending id and `도구 <tool> 승인` for the tool name.
func TestToolApprovalSummaryKeepsUIParsers(t *testing.T) {
	s := fmt.Sprintf(msgToolApprovalRequestFmt, "Bash", 42)
	assertKorean(t, "approval summary", s)
	if !strings.Contains(s, "(#42)") {
		t.Errorf("summary lost the (#N) marker: %q", s)
	}
	if !strings.Contains(s, "도구 Bash 승인") {
		t.Errorf("summary lost the tool phrase: %q", s)
	}
}
