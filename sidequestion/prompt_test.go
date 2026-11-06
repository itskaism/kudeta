// SPDX-License-Identifier: AGPL-3.0-or-later

package sidequestion

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// TestSideQuestionBudgetSentinelPreserved keeps the exported sentinel
// identifiable through wrapping.
func TestSideQuestionBudgetSentinelPreserved(t *testing.T) {
	if !errors.Is(fmt.Errorf("prepare: %w", ErrContextBudget), ErrContextBudget) {
		t.Fatal("ErrContextBudget is no longer identifiable through errors.Is")
	}
}

// TestSideQuestionBrainPromptsPreserved: the answering and summary prompts are
// the benchmarked English brain text.
func TestSideQuestionBrainPromptsPreserved(t *testing.T) {
	for _, c := range []struct{ label, text, opening string }{
		{"instruction", instruction, "This is an independent side question."},
		{"summaryInstruction", summaryInstruction, "You only produce a short summary"},
	} {
		if c.text == "" || !strings.HasPrefix(c.text, c.opening) {
			t.Errorf("%s: the brain prompt changed", c.label)
		}
	}
}
