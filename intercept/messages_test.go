// SPDX-License-Identifier: AGPL-3.0-or-later

package intercept

import (
	"fmt"
	"strings"
	"testing"
)

// An unknown action is passed through instead of being replaced by a label.
func TestJudgeActionLabelPassesUnknownActions(t *testing.T) {
	for _, action := range []string{"allow", "deny", "ask"} {
		if got := judgeActionLabel(action); got != action {
			t.Errorf("judgeActionLabel(%q) = %q", action, got)
		}
	}
	if got := judgeActionLabel("weird"); got != "weird" {
		t.Errorf("unknown action = %q, want passthrough", got)
	}
}

func TestDefaultMessagesCarryTheRuleName(t *testing.T) {
	for _, action := range []string{"deny", "ask"} {
		msg := defaultMessage(action, "R7")
		if msg == "" {
			t.Fatalf("%s message is empty", action)
		}
		if !strings.Contains(msg, "R7") {
			t.Errorf("%s message lost the rule name: %q", action, msg)
		}
	}
	if got := defaultMessage("allow", "R7"); got != "" {
		t.Errorf("allow message = %q, want empty", got)
	}
}

// The activity summary must keep the markers the transcript UI parses:
// `(#<id>)` for the pending id and `tool <tool> requests approval` for the
// tool name.
func TestToolApprovalSummaryKeepsUIParsers(t *testing.T) {
	s := fmt.Sprintf(msgToolApprovalRequestFmt, "Bash", 42)
	if !strings.Contains(s, "(#42)") {
		t.Errorf("summary lost the (#N) marker: %q", s)
	}
	if !strings.Contains(s, "tool Bash requests approval") {
		t.Errorf("summary lost the tool phrase: %q", s)
	}
}
