// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
)

// Any domain tool can be bound to an agent that never enters a task (Auto,
// custom agents, side questions). Every handler must therefore survive nil
// stores, because it runs outside the server's recover scope.
func TestDomainToolsSurviveNilStores(t *testing.T) {
	inputs := []string{
		`{}`,
		`{"id":379,"asset_id":1,"goal_id":1,"evidence_id":1,"intent_id":1,"node_id":1,"work_id":1,` +
			`"summary":"x","reason":"x","name":"x","severity":"low","vulnclass":"x","text":"x","q":"x"}`,
	}
	for _, tool := range NewToolSet(nil, "").AllDomainTools() {
		for _, input := range inputs {
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("%s panicked with nil stores on %s: %v", tool.Name(), input, r)
					}
				}()
				if _, err := tool.Call(context.Background(), json.RawMessage(input), nil); err != nil {
					t.Fatalf("%s returned a transport error: %v", tool.Name(), err)
				}
			}()
		}
	}
}

func TestNodeDetailRefusesWithoutTaskContext(t *testing.T) {
	result, err := NewToolSet(nil, "").NodeDetailTool().Call(context.Background(), json.RawMessage(`{"id":379}`), nil)
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	if !result.IsError || !strings.Contains(result.Flatten(), "task context") {
		t.Fatalf("expected an explanatory tool error, got IsError=%v %q", result.IsError, result.Flatten())
	}
}

func TestGuardPanicConvertsPanicToToolError(t *testing.T) {
	boom := actool.Build(actool.Spec{
		Name: "boom",
		Run: func(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
			panic("nil map write")
		},
	})
	result, err := guardPanic(boom).Call(context.Background(), json.RawMessage(`{}`), nil)
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	if !result.IsError || !strings.Contains(result.Flatten(), "nil map write") {
		t.Fatalf("panic not converted: IsError=%v %q", result.IsError, result.Flatten())
	}
}
