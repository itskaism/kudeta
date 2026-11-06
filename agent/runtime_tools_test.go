// SPDX-License-Identifier: AGPL-3.0-or-later
// Runtime run attribution and executable tool restriction.

package agent

import (
	"context"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/db"
)

func namedTool(name string) actool.CoreTool {
	return actool.Build(actool.Spec{Name: name, Schema: map[string]any{"type": "object"}})
}

func TestRestrictRuntimeToolsAfterAugmentation(t *testing.T) {
	ctx := WithRunInfo(context.Background(), RunInfo{TaskID: 3, AgentID: 9, AgentGeneration: 2, ToolNames: []string{"Bash", "unknown", "spawn_agent"}})
	out := restrictRuntimeTools(ctx, "worker", []actool.CoreTool{
		namedTool("Bash"), namedTool("Read"), namedTool("spawn_agent"), namedTool("send_agent_message"),
	})
	got := map[string]bool{}
	for _, tool := range out {
		got[tool.Name()] = true
	}
	if !got["Bash"] || !got["spawn_agent"] || !got["send_agent_message"] {
		t.Fatalf("allowed/always tools dropped: %v", got)
	}
	if got["Read"] || got["unknown"] {
		t.Fatalf("unrequested or unknown tool survived: %v", got)
	}

	// Planners keep their whole set because RunInfo.ToolNames is empty there.
	if out := restrictRuntimeTools(WithRunInfo(context.Background(), RunInfo{TaskID: 3}), "planner", []actool.CoreTool{namedTool("Read")}); len(out) != 1 {
		t.Fatalf("planner tools restricted: %d", len(out))
	}
	def, global := restrictDeferredInfo(out, []string{"Bash", "mcp__blocked"}, []string{"mcp__blocked", "spawn_agent"})
	if len(def) != 1 || def[0] != "Bash" || len(global) != 1 || global[0] != "spawn_agent" {
		t.Fatalf("deferred metadata = %v %v", def, global)
	}
}

func TestWithRunInfoPreservesRetestAndActor(t *testing.T) {
	ctx := WithRunInfo(context.Background(), RunInfo{TaskID: 7, ExplorationID: 4, RetestID: 55, AgentID: 12, AgentGeneration: 3})
	ctx = WithRunInfo(ctx, RunInfo{SessionID: "retest-55"})
	ri := RunInfoFrom(ctx)
	if ri.TaskID != 7 || ri.ExplorationID != 4 || ri.RetestID != 55 || ri.AgentID != 12 || ri.AgentGeneration != 3 || ri.SessionID != "retest-55" {
		t.Fatalf("nested update lost attribution: %+v", ri)
	}
	actor, ok := RuntimeActorFrom(ctx)
	if !ok || actor.AgentID != 12 || actor.Generation != 3 {
		t.Fatalf("actor = %+v ok=%v", actor, ok)
	}
	if _, ok := RuntimeActorFrom(WithRunInfo(context.Background(), RunInfo{TaskID: 1})); ok {
		t.Fatal("unclaimed run exposed an actor")
	}
}

func TestClampChildBudgets(t *testing.T) {
	if got := clampChildTurns(0, 0); got != childMaxTurns {
		t.Fatalf("default turns = %d", got)
	}
	if got := clampChildTurns(30, 5); got != 5 {
		t.Fatalf("requested turns = %d", got)
	}
	if got := clampChildTurns(7, 12); got != 7 {
		t.Fatalf("configured turns = %d", got)
	}
	if got := clampChildTokens(0); got != childMaxTokens {
		t.Fatalf("default tokens = %d", got)
	}
	if got := clampChildTokens(100000); got != childMaxTokens {
		t.Fatalf("token clamp = %d", got)
	}
	if got := clampChildTokens(2048); got != 2048 {
		t.Fatalf("lower token cap raised to %d", got)
	}
}

func TestRenderMailboxNamesIds(t *testing.T) {
	got := RenderMailbox([]db.RuntimeMessage{
		{ID: 4, SenderID: 2, SenderName: "child", Body: "found it", SenderGeneration: 1},
		{ID: 5, SenderID: 2, SenderName: "child", Body: "done", Kind: "result"},
	})
	if !containsString(got, "#4 from child") || !containsString(got, "completion receipt") || !containsString(got, "found it") {
		t.Fatalf("mailbox render: %q", got)
	}
}

func containsString(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}

func TestWorkerCatalogueIncludesRequestableSearchTools(t *testing.T) {
	names := map[string]bool{}
	for _, name := range WorkerAllowedToolNames() {
		names[name] = true
	}
	for _, want := range []string{"Grep", "Glob", "record_fact", "report_finding"} {
		if !names[want] {
			t.Fatalf("%s missing from the bindable worker catalogue", want)
		}
	}
}

// A requested Grep/Glob must survive the subset filter, otherwise validation
// accepts a name the run then removes.
func TestRequestedGrepSurvivesTheRuntimeSubset(t *testing.T) {
	ctx := WithRunInfo(t.Context(), RunInfo{ToolNames: []string{"Grep", "Bash"}})
	out := restrictRuntimeTools(ctx, "worker", []actool.CoreTool{
		stubTool{name: "Grep"}, stubTool{name: "Bash"}, stubTool{name: "WebFetch"},
	})
	names := map[string]bool{}
	for _, tool := range out {
		names[tool.Name()] = true
	}
	if !names["Grep"] || names["WebFetch"] {
		t.Fatalf("subset = %v, want Grep kept and unrequested WebFetch dropped", names)
	}
}
