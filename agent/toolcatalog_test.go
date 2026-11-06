// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
)

func TestBuiltinToolSeedsMergeAndBind(t *testing.T) {
	seeds := BuiltinToolSeeds()
	if len(seeds) == 0 {
		t.Fatal("no seeds")
	}
	byKey := map[string]ToolSeed{}
	for _, seed := range seeds {
		if seed.Key == "" || seed.Desc == "" {
			t.Errorf("seed %q lacks key/description", seed.Key)
		}
		byKey[seed.Key] = seed
	}
	// record_fact is shared by worker and mainagent; the merge keeps one row
	// with the union.
	fact, ok := byKey["record_fact"]
	if !ok || !contains(fact.Agents, "worker") || !contains(fact.Agents, "mainagent") {
		t.Errorf("record_fact agents=%v, want worker+mainagent", fact.Agents)
	}
	if scope, ok := byKey["add_task_scope"]; !ok || !contains(scope.Agents, "planner") {
		t.Errorf("add_task_scope missing or not planner-bound: %v", scope.Agents)
	}
	// goal_met enters the catalog but ships unbound, as an empty non-nil slice.
	goals, ok := byKey["goal_met"]
	if !ok || goals.Agents == nil || len(goals.Agents) != 0 {
		t.Errorf("goal_met binding=%v, want present and empty", goals.Agents)
	}
	for _, key := range []string{"Bash", "Read", "Write", "Edit", "Grep", "sleep"} {
		if _, ok := byKey[key]; ok {
			t.Errorf("SDK tool %q must not be seeded", key)
		}
	}
}

func TestDecorateToolInjectsScalarDefaultsOnlyWhenMissing(t *testing.T) {
	var seen map[string]any
	base := actool.Build(actool.Spec{
		Name: "probe", Description: "original",
		Run: func(_ context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			_ = json.Unmarshal(in, &seen)
			return actool.Text("ok"), nil
		},
	})
	schema := map[string]any{"type": "object", "properties": map[string]any{
		"limit": map[string]any{"type": "integer", "description": "n", "default": float64(3)},
		"q":     map[string]any{"type": "string", "description": "query"},
	}}
	decorated := DecorateTool(base, "new description", schema)
	if decorated.Description() != "new description" {
		t.Errorf("description=%q", decorated.Description())
	}
	if _, err := decorated.Call(context.Background(), json.RawMessage(`{"q":"x"}`), nil); err != nil {
		t.Fatal(err)
	}
	if seen["limit"] != float64(3) || seen["q"] != "x" {
		t.Errorf("injected=%v, want limit=3 q=x", seen)
	}
	if _, err := decorated.Call(context.Background(), json.RawMessage(`{"limit":9}`), nil); err != nil {
		t.Fatal(err)
	}
	if seen["limit"] != float64(9) {
		t.Errorf("limit=%v, want explicit 9", seen["limit"])
	}
}

func TestDecorateToolFallsBackToOriginalSurface(t *testing.T) {
	base := actool.Build(actool.Spec{
		Name: "probe", Description: "original", Schema: map[string]any{"type": "object"},
		Run: func(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
			return actool.Text(""), nil
		},
	})
	decorated := DecorateTool(base, "", nil)
	if decorated.Description() != "original" {
		t.Errorf("description=%q, want original", decorated.Description())
	}
	if decorated.InputSchema()["type"] != "object" {
		t.Errorf("schema=%v, want original", decorated.InputSchema())
	}
}

func TestInjectDefaultsLeavesNonObjectInputAlone(t *testing.T) {
	schema := map[string]any{"properties": map[string]any{
		"n": map[string]any{"type": "integer", "default": 1},
	}}
	in := json.RawMessage(`[1,2]`)
	if got := injectDefaults(in, schema); string(got) != string(in) {
		t.Fatalf("injectDefaults(%s)=%s, want unchanged", in, got)
	}
}
