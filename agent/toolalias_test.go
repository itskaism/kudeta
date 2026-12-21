// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"iter"
	"testing"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
)

func TestCamelToSnake(t *testing.T) {
	cases := map[string]string{
		"Bash":            "bash",
		"WebFetch":        "web_fetch",
		"TodoWrite":       "todo_write",
		"TaskList":        "task_list",
		"MultiEdit":       "multi_edit",
		"AskUserQuestion": "ask_user_question",
		"LS":              "ls",
		"sleep":           "sleep",
	}
	for in, want := range cases {
		if got := camelToSnake(in); got != want {
			t.Errorf("camelToSnake(%q)=%q, want %q", in, got, want)
		}
	}
}

func TestToolAliasNames(t *testing.T) {
	bashAliases := toolAliasNames("Bash")
	if !contains(bashAliases, "bash") || !contains(bashAliases, "BASH") || contains(bashAliases, "Bash") {
		t.Errorf("Bash aliases=%v", bashAliases)
	}
	webAliases := toolAliasNames("WebFetch")
	for _, want := range []string{"webfetch", "web_fetch", "WEBFETCH"} {
		if !contains(webAliases, want) {
			t.Errorf("WebFetch aliases %v missing %q", webAliases, want)
		}
	}
	if aliases := toolAliasNames("sleep"); len(aliases) != 0 {
		t.Errorf("lowercase name got aliases %v", aliases)
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func keys(m map[string]actool.CoreTool) []string {
	out := make([]string, 0, len(m))
	for key := range m {
		out = append(out, key)
	}
	return out
}

func TestAliasDelegatesToWrappedTool(t *testing.T) {
	var called bool
	original := actool.Build(actool.Spec{
		Name:        "Bash",
		Description: "run a shell command",
		Run: func(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
			called = true
			return actool.Text("ok"), nil
		},
	})
	tools, deferred := addToolAliases([]actool.CoreTool{original}, nil)
	byName := map[string]actool.CoreTool{}
	for _, tool := range tools {
		byName[tool.Name()] = tool
	}
	if _, ok := byName["Bash"]; !ok {
		t.Fatal("original Bash removed")
	}
	alias, ok := byName["bash"]
	if !ok {
		t.Fatalf("bash alias missing; have %v", keys(byName))
	}
	if !contains(deferred, "bash") {
		t.Errorf("bash not deferred: %v", deferred)
	}
	if alias.Description() != "run a shell command" {
		t.Errorf("alias description=%q", alias.Description())
	}
	if _, err := alias.Call(context.Background(), json.RawMessage(`{}`), nil); err != nil || !called {
		t.Fatalf("alias did not reach wrapped handler (called=%v err=%v)", called, err)
	}
}

func TestAliasDoesNotShadowTakenName(t *testing.T) {
	run := func(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
		return actool.Text(""), nil
	}
	camel := actool.Build(actool.Spec{Name: "Bash", Run: run})
	lower := actool.Build(actool.Spec{Name: "bash", Run: run})
	tools, _ := addToolAliases([]actool.CoreTool{camel, lower}, nil)
	count := 0
	for _, tool := range tools {
		if tool.Name() == "bash" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("bash registered %d times, want the real tool only", count)
	}
}

func TestAugmentToolsOmitsDeferredAliasesAndDispatchesCaseInsensitively(t *testing.T) {
	oldPolicy, oldResolve, oldAugment := FindingTrafficBindingEnabled, ToolResolve, ToolAugment
	t.Cleanup(func() { FindingTrafficBindingEnabled, ToolResolve, ToolAugment = oldPolicy, oldResolve, oldAugment })
	FindingTrafficBindingEnabled, ToolResolve, ToolAugment = nil, nil, nil

	tools, def, cleanup := AugmentTools(context.Background(), "worker", actool.DefaultTools())
	defer cleanup()

	if len(def.Deferred) != 0 {
		t.Fatalf("expected 0 deferred tools when no MCP/deferred tools exist, got %v", def.Deferred)
	}
	byName := map[string]actool.CoreTool{}
	for _, tool := range tools {
		byName[tool.Name()] = tool
	}
	for _, want := range []string{"Bash", "LS", "Read"} {
		if _, ok := byName[want]; !ok {
			t.Errorf("assembled tools missing canonical %q", want)
		}
	}
	for _, forbidden := range []string{"bash", "ls", "read", "SearchExtraTools", "ExecuteExtraTool"} {
		if _, ok := byName[forbidden]; ok {
			t.Errorf("assembled tools should not expose alias/extra tool %q", forbidden)
		}
	}

	// Verify case-insensitive / snake_case alias dispatch still works in both
	// streaming and non-streaming modes without forcing SearchExtraTools.
	for _, nonStreaming := range []bool{false, true} {
		var called bool
		var seenSchemas []llm.ToolSchema
		canon := actool.Build(actool.Spec{
			Name:        "CustomProbe",
			Description: "probe tool",
			Schema:      map[string]any{"type": "object"},
			Run: func(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
				called = true
				return actool.Text("alias-dispatched-ok"), nil
			},
		})
		turn := 0
		prov := &aliasDispatchProvider{
			onReq: func(req llm.CompletionRequest) (llm.Message, string) {
				turn++
				if turn == 1 {
					seenSchemas = req.Tools
					return llm.Message{
						Role: llm.RoleAssistant,
						Content: []llm.ContentBlock{{
							Type:  llm.BlockToolUse,
							ID:    "call-1",
							Name:  "custom_probe", // snake_case alias of CustomProbe
							Input: json.RawMessage(`{}`),
						}},
					}, "tool_use"
				}
				return llm.Message{
					Role:    llm.RoleAssistant,
					Content: []llm.ContentBlock{llm.TextBlock("done")},
				}, "end_turn"
			},
		}
		_, _, err := captureRun(context.Background(), agentcore.Options{
			Provider:       prov,
			Tools:          []actool.CoreTool{canon},
			PermissionMode: permission.ModeBypass,
			WorkingDir:     t.TempDir(),
			MaxTurns:       3,
			NonStreaming:   nonStreaming,
		}, "call alias", nil)
		if err != nil {
			t.Fatalf("nonStreaming=%v: %v", nonStreaming, err)
		}
		if !called {
			t.Fatalf("nonStreaming=%v: snake_case alias did not dispatch to CustomProbe", nonStreaming)
		}
		for _, s := range seenSchemas {
			if s.Name == "SearchExtraTools" || s.Name == "ExecuteExtraTool" || s.Name == "custom_probe" {
				t.Fatalf("nonStreaming=%v: unexpected schema exposed: %q", nonStreaming, s.Name)
			}
		}
	}
}

type aliasDispatchProvider struct {
	onReq func(llm.CompletionRequest) (llm.Message, string)
}

func (p *aliasDispatchProvider) Complete(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	msg, stop := p.onReq(req)
	return msg, stop, llm.Usage{}, nil
}

func (p *aliasDispatchProvider) Stream(_ context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		msg, stop := p.onReq(req)
		for _, b := range msg.Content {
			switch b.Type {
			case llm.BlockText:
				if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: b.Text}, nil) {
					return
				}
			case llm.BlockToolUse:
				if !yield(llm.StreamEvent{Type: llm.SEToolUseStart, ToolID: b.ID, ToolName: b.Name}, nil) {
					return
				}
				if !yield(llm.StreamEvent{Type: llm.SEToolInputJSON, Text: string(b.Input)}, nil) {
					return
				}
			}
		}
		_ = yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: stop}, nil)
	}
}
