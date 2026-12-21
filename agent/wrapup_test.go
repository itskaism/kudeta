// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"strings"
	"testing"
	"unicode"

	"github.com/Autumn-27/norma/harness"
)

// Wrap-up text is the last thing a user reads, so it is English and keeps every
// tool name and the one-sentence plain-text instruction.
func TestWrapupPromptsEnglish(t *testing.T) {
	prompts := map[string]string{
		"settleWrapUpPrompt":        settleWrapUpPrompt,
		"plannerWrapUpDefault":      plannerWrapUpDefault,
		"mainAgentWrapUpDefault":    mainAgentWrapUpDefault,
		"genericWrapUpDefault":      genericWrapUpDefault,
		"workerTaskTimeoutDefault":  workerTaskTimeoutDefault,
		"plannerTaskTimeoutDefault": plannerTaskTimeoutDefault,
	}
	inTable := func(s string, table *unicode.RangeTable) bool {
		for _, r := range s {
			if unicode.Is(table, r) {
				return true
			}
		}
		return false
	}
	hasLatin := func(s string) bool {
		for _, r := range s {
			if r < unicode.MaxASCII && unicode.IsLetter(r) {
				return true
			}
		}
		return false
	}
	for name, prompt := range prompts {
		if !hasLatin(prompt) {
			t.Errorf("%s has no English text", name)
		}
		if inTable(prompt, unicode.Hangul) || inTable(prompt, unicode.Han) {
			t.Errorf("%s still contains Hangul or Han characters", name)
		}
	}
	require := func(name, prompt string, fragments ...string) {
		for _, fragment := range fragments {
			if !strings.Contains(prompt, fragment) {
				t.Errorf("%s lost %q", name, fragment)
			}
		}
	}
	require("settleWrapUpPrompt", settleWrapUpPrompt,
		"insert_assets", "record_fact", "report_finding", "single", "plain text")
	require("workerTaskTimeoutDefault", workerTaskTimeoutDefault,
		"insert_assets", "record_fact", "report_finding", "single", "plain text")
	require("genericWrapUpDefault", genericWrapUpDefault, "single", "plain text")
	require("mainAgentWrapUpDefault", mainAgentWrapUpDefault, "single", "plain text")
	require("plannerWrapUpDefault", plannerWrapUpDefault, "add_intent", "prove_goal", "TodoWrite")
	require("plannerTaskTimeoutDefault", plannerTaskTimeoutDefault, "prove_goal")
}

func TestWrapupDefaultRouting(t *testing.T) {
	cases := []struct {
		key  string
		want string
	}{
		{"worker", settleWrapUpPrompt},
		{"planner", plannerWrapUpDefault},
		{"mainagent", mainAgentWrapUpDefault},
		{"custom", genericWrapUpDefault},
	}
	for _, tc := range cases {
		if got := WrapupDefault(tc.key); got != tc.want {
			t.Errorf("WrapupDefault(%q) = %q, want %q", tc.key, got, tc.want)
		}
	}

	if TaskTimeoutWrapupDefault("worker") != workerTaskTimeoutDefault {
		t.Error("worker timeout default mismatched")
	}
	if TaskTimeoutWrapupDefault("planner") != plannerTaskTimeoutDefault {
		t.Error("planner timeout default mismatched")
	}
	if TaskTimeoutWrapupDefault("mainagent") != "" {
		t.Error("mainagent must have no task-timeout prompt")
	}
	if workerTaskTimeoutDefault == settleWrapUpPrompt {
		t.Error("worker per-run and timeout prompts must differ")
	}
	if plannerTaskTimeoutDefault == plannerWrapUpDefault {
		t.Error("planner per-run and timeout prompts must differ")
	}
}

func TestWrapupOverrides(t *testing.T) {
	prevPrompt, prevTurns := WrapupOverride, WrapupMaxTurnsOverride
	t.Cleanup(func() { WrapupOverride, WrapupMaxTurnsOverride = prevPrompt, prevTurns })

	WrapupOverride = func(key string) (string, bool) {
		if key == "worker" {
			return "  custom settle  ", true
		}
		return "", true
	}
	WrapupMaxTurnsOverride = func(key string) (int, bool) { return 3, true }

	if got := resolveWrapup("worker"); got != "  custom settle  " {
		t.Fatalf("stored prompt must win, got %q", got)
	}
	if got := resolveWrapup("planner"); got != plannerWrapUpDefault {
		t.Fatalf("an empty stored prompt must fall back to the default, got %q", got)
	}
	if got := resolveWrapupTurns("worker"); got != 3 {
		t.Fatalf("positive turn override must win, got %d", got)
	}

	WrapupMaxTurnsOverride = func(string) (int, bool) { return 0, true }
	if got := resolveWrapupTurns("worker"); got != 4 {
		t.Fatalf("non-positive turns must use the worker default 4, got %d", got)
	}
	if got := WrapupTurnsDefault("planner"); got != 3 {
		t.Fatalf("planner wrapup default = %d, want 3", got)
	}
	if got := WrapupTurnsDefault("mainagent"); got != 2 {
		t.Fatalf("mainagent wrapup default = %d, want 2", got)
	}
}

func TestWrapupSettlementRouting(t *testing.T) {
	prevPrompt, prevTurns := WrapupTaskTimeoutOverride, WrapupTaskTimeoutTurnsOverride
	t.Cleanup(func() { WrapupTaskTimeoutOverride, WrapupTaskTimeoutTurnsOverride = prevPrompt, prevTurns })

	perRun := wrapupSettlementForTask("worker", []string{"Bash"}, false)
	if perRun.Prompt != settleWrapUpPrompt {
		t.Fatalf("unclamped run must use the per-run prompt, got %q", perRun.Prompt)
	}
	if len(perRun.PromptByReason) != 0 {
		t.Fatal("unclamped run must not select prompts by reason")
	}

	clamped := wrapupSettlementForTask("worker", []string{"Bash"}, true)
	if clamped.PromptByReason[harness.ReasonTimeout] != workerTaskTimeoutDefault {
		t.Error("timeout reason must select the task-timeout prompt")
	}
	if clamped.PromptByReason[harness.ReasonMaxTurns] != settleWrapUpPrompt {
		t.Error("MaxTurns reason must keep the per-run prompt")
	}

	// Agents without a timeout prompt degrade to the ordinary settlement.
	plain := wrapupSettlementForTask("mainagent", nil, true)
	if len(plain.PromptByReason) != 0 || plain.Prompt != mainAgentWrapUpDefault {
		t.Fatalf("mainagent must keep the per-run settlement, got %+v", plain)
	}

	WrapupTaskTimeoutTurnsOverride = func(string) (int, bool) { return 2, true }
	if got := wrapupSettlementForTask("worker", nil, true).MaxTurns; got != 2 {
		t.Fatalf("timeout turn override must apply, got %d", got)
	}
}
