// SPDX-License-Identifier: AGPL-3.0-or-later
// Merged trigger runs render task context once, however many events coalesce.

package server

import (
	"strings"
	"testing"
)

const repeatedGoal = "Obtain the protected flag of challenge f2-05 and submit it via submit_flag; the ciphertext of this challenge has highly converged, and the flag can only be derived from binary-embedded data..."

func taskFires(n int) []triggeredRun {
	items := make([]triggeredRun, n)
	for i := range items {
		items[i] = triggeredRun{
			agentKey: "tec_benchmark", taskID: 72, taskDesc: "f2-05 reverse engineering", taskGoal: repeatedGoal,
			message: "[Triggered by tool call]\nTool: submit_flag\nArgs: {...}\nResult: {correct:false}", mergeable: true,
		}
	}
	return items
}

func TestMergeAllRendersGoalOnce(t *testing.T) {
	out := mergeAllRuns(taskFires(39))
	if got := strings.Count(out.message, repeatedGoal); got != 1 {
		t.Fatalf("goal repeated %d times in merged-all run", got)
	}
	if strings.Count(out.message, "── trigger ") < 1 || !strings.Contains(out.message, "trigger 39") {
		t.Fatalf("not all event bodies present: %q", out.message)
	}
	// The header is already inline; finalTriggerMessage must not add another.
	if out.taskDesc != "" || out.taskGoal != "" {
		t.Fatalf("merged run kept task context: %+v", out)
	}
	if finalTriggerMessage(out) != out.message {
		t.Fatal("finalTriggerMessage duplicated the merged header")
	}
}

func TestMergeAllGroupsInterleavedTasks(t *testing.T) {
	mk := func(id int64, goal string) triggeredRun {
		return triggeredRun{agentKey: "a", taskID: id, taskDesc: "d", taskGoal: goal, message: "body", mergeable: true}
	}
	out := mergeAllRuns([]triggeredRun{mk(1, "GOAL_A"), mk(2, "GOAL_B"), mk(1, "GOAL_A"), mk(2, "GOAL_B")})
	if got := strings.Count(out.message, "GOAL_A"); got != 1 {
		t.Fatalf("task #1 goal repeated %d times", got)
	}
	if got := strings.Count(out.message, "GOAL_B"); got != 1 {
		t.Fatalf("task #2 goal repeated %d times", got)
	}
	if !strings.Contains(out.message, "across 2 tasks") {
		t.Fatalf("task count missing: %q", out.message)
	}
	if got := strings.Count(out.message, "── trigger "); got != 4 {
		t.Fatalf("bodies=%d, want 4", got)
	}
}

func TestMergeByTaskRendersGoalOnce(t *testing.T) {
	out := mergeTriggeredRuns(taskFires(5))
	if got := strings.Count(out.message, repeatedGoal); got != 1 {
		t.Fatalf("goal repeated %d times in by-task merge", got)
	}
}

func TestSingleFireGetsHeaderOnce(t *testing.T) {
	msg := finalTriggerMessage(taskFires(1)[0])
	if got := strings.Count(msg, repeatedGoal); got != 1 {
		t.Fatalf("goal repeated %d times", got)
	}
	if !strings.HasPrefix(msg, "[Task #72") {
		t.Fatalf("missing task header: %q", msg)
	}
}

func TestIntervalFireHasNoHeader(t *testing.T) {
	if h := taskContextHeader(0, "", ""); h != "" {
		t.Fatalf("header=%q, want empty", h)
	}
	item := triggeredRun{message: "interval trigger body"}
	if finalTriggerMessage(item) != "interval trigger body" {
		t.Fatal("headerless message changed")
	}
}

func TestContextHeaderBoundsLongGoal(t *testing.T) {
	h := taskContextHeader(72, "d", strings.Repeat("x", 5000))
	if runes := len([]rune(h)); runes > 800 {
		t.Fatalf("header is %d runes", runes)
	}
	if !strings.Contains(h, "goal:") {
		t.Fatalf("goal omitted: %q", h)
	}
}
