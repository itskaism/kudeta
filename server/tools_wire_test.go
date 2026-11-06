// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"encoding/json"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
)

func toolNames(tools []actool.CoreTool) map[string]actool.CoreTool {
	m := make(map[string]actool.CoreTool, len(tools))
	for _, t := range tools {
		m[t.Name()] = t
	}
	return m
}

// Live-PG contract: wiring seeds, ToolResolve keeps record_fact for a bound worker,
// drops it for an unbound planner, and an edited description plus injected default
// reach the resolved tool. Non-catalog SDK tools pass through untouched.
func TestWireTools(t *testing.T) {
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skipf("no database config (%v)", err)
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer pg.Close()

	wireTools(pg, nil)
	t.Cleanup(func() { agent.ToolResolve = nil })
	t.Setenv("AGENT_CORE_DISABLE_INTERACTIVE_SHELL", "1")

	rf, err := pg.GetTool("record_fact")
	if err != nil || rf == nil {
		t.Fatalf("record_fact not seeded: %v", err)
	}

	ts := agent.NewToolSet(nil, "")
	base := append(ts.WorkerTools(), actool.DefaultTools()...)
	ctx := context.Background()

	worker := toolNames(agent.ToolResolve(ctx, "worker", base))
	if _, ok := worker["record_fact"]; !ok {
		t.Error("worker lost record_fact")
	}
	if bash, ok := worker["Bash"]; !ok {
		t.Error("worker lost the pass-through Bash tool")
	} else if bash.Description() != actool.NewBash().Description() {
		t.Error("Bash description was decorated")
	}

	planner := toolNames(agent.ToolResolve(ctx, "planner", base))
	if _, ok := planner["record_fact"]; ok {
		t.Error("planner got an unbound record_fact")
	}

	t.Cleanup(func() { _ = pg.UpsertToolForce(rf.Key, rf.Description, rf.Schema, mustJSON(rf.Agents)) })
	var schema map[string]any
	_ = json.Unmarshal(rf.Schema, &schema)
	if props, ok := schema["properties"].(map[string]any); ok {
		if conf, ok := props["confidence"].(map[string]any); ok {
			conf["default"] = "inferred"
		}
	}
	if err := pg.UpdateTool(rf.Key, "EDITED DESC", mustJSON(schema), mustJSON([]string{"worker"}), true); err != nil {
		t.Fatal(err)
	}

	got := toolNames(agent.ToolResolve(ctx, "worker", base))["record_fact"]
	if got == nil {
		t.Fatal("record_fact vanished after edit")
	}
	if got.Description() != "EDITED DESC" {
		t.Errorf("description = %q, want EDITED DESC", got.Description())
	}
	conf := got.InputSchema()["properties"].(map[string]any)["confidence"].(map[string]any)
	if conf["default"] != "inferred" {
		t.Errorf("confidence.default = %v, want inferred", conf["default"])
	}
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
