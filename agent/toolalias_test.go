// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"testing"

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

func TestAugmentToolsRegistersDeferredAliases(t *testing.T) {
	oldPolicy, oldResolve, oldAugment := FindingTrafficBindingEnabled, ToolResolve, ToolAugment
	t.Cleanup(func() { FindingTrafficBindingEnabled, ToolResolve, ToolAugment = oldPolicy, oldResolve, oldAugment })
	FindingTrafficBindingEnabled, ToolResolve, ToolAugment = nil, nil, nil

	tools, def, cleanup := AugmentTools(context.Background(), "worker", actool.DefaultTools())
	defer cleanup()

	byName := map[string]actool.CoreTool{}
	for _, tool := range tools {
		byName[tool.Name()] = tool
	}
	for _, want := range []string{"Bash", "bash", "LS", "ls"} {
		if _, ok := byName[want]; !ok {
			t.Errorf("assembled tools missing %q", want)
		}
	}
	deferred := map[string]bool{}
	for _, name := range def.Deferred {
		deferred[name] = true
	}
	if !deferred["bash"] || !deferred["read"] || !deferred["ls"] {
		t.Errorf("aliases not deferred: %v", def.Deferred)
	}
	if deferred["Bash"] {
		t.Error("canonical Bash must not be deferred")
	}
}
