// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
)

func toolProperties(t *testing.T, tool actool.CoreTool) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(tool.InputSchema())
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	props, _ := schema["properties"].(map[string]any)
	return props
}

// Every role sees the same switch: with binding off, the traffic surface is
// removed from schemas and guidance while user text and resolved descriptions
// stay untouched; with it on, the handoff contract appears. Tools removed by
// resolution are never resurrected.
func TestFindingWorkflowSharedAssemblyAndSwitch(t *testing.T) {
	savedPolicy, savedResolve, savedAugment := FindingTrafficBindingEnabled, ToolResolve, ToolAugment
	t.Cleanup(func() {
		FindingTrafficBindingEnabled, ToolResolve, ToolAugment = savedPolicy, savedResolve, savedAugment
	})
	ToolAugment = nil
	on := false
	FindingTrafficBindingEnabled = func() bool { return on }
	ts := NewToolSet(nil, "fixture")
	ToolResolve = func(_ context.Context, _ string, base []actool.CoreTool) []actool.CoreTool {
		out := make([]actool.CoreTool, len(base))
		for i, tool := range base {
			out[i] = DecorateTool(tool, "CUSTOM DESCRIPTION", tool.InputSchema())
		}
		return out
	}

	for _, role := range []string{"worker", "planner", "mainagent", "auto", "pentest", "custom-agent"} {
		for _, enabled := range []bool{false, true, false} {
			on = enabled
			out, def, cleanup := AugmentTools(t.Context(), role, []actool.CoreTool{ts.addFinding(), ts.addHint()})
			cleanup()
			system, _ := deferredSystem("USER CUSTOM PROMPT", def)
			if !strings.HasPrefix(system[0], "USER CUSTOM PROMPT") {
				t.Fatal("custom prompt replaced")
			}
			if strings.Contains(system[0], "traffic_refs") != on {
				t.Fatalf("%s: guidance ignored switch: %v", role, on)
			}
			if on && (!strings.Contains(system[0], "TCP") || !strings.Contains(system[0], "evidence_hint_id")) {
				t.Fatal("missing optional/handoff contract")
			}
			seenReport, seenHint := false, false
			for _, tool := range out {
				// WebFetch prose is owned by the execution boundary (it replaces
				// the SDK direct fetch); everything else keeps catalog prose.
				if executionName(tool.Name()) != "webfetch" && !strings.HasPrefix(tool.Description(), "CUSTOM DESCRIPTION") {
					t.Fatal("custom description replaced")
				}
				props := toolProperties(t, tool)
				name := executionName(tool.Name())
				if name == "reportfinding" {
					seenReport = true
					if (props["traffic_refs"] != nil) != on {
						t.Fatalf("%s: report_finding binding schema ignored switch (on=%v)", role, on)
					}
					if (props["evidence_hint_id"] != nil) != on {
						t.Fatalf("%s: report_finding evidence_hint_id schema ignored switch (on=%v)", role, on)
					}
				}
				if name == "addhint" {
					seenHint = true
					if (props["traffic_refs"] != nil) != on {
						t.Fatalf("%s: add_hint binding schema ignored switch (on=%v)", role, on)
					}
					hints := props["hints"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)
					if (hints["traffic_refs"] != nil) != on {
						t.Fatalf("%s: nested hint schema ignored switch (on=%v)", role, on)
					}
				}
			}
			if !seenReport || !seenHint {
				t.Fatalf("%s: missing expected tools (report_finding=%v add_hint=%v)", role, seenReport, seenHint)
			}
		}
	}

	on = true
	ToolResolve = func(context.Context, string, []actool.CoreTool) []actool.CoreTool { return nil }
	out, def, cleanup := AugmentTools(t.Context(), "planner", []actool.CoreTool{ts.addFinding()})
	defer cleanup()
	if len(out) != 0 || def.FindingGuidance != "" {
		t.Fatal("reintroduced disabled tool or its guidance")
	}
}
