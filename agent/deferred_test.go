// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
)

func TestDeferredSystemWithoutGlobalBlock(t *testing.T) {
	system, boundary := deferredSystem("SYS", DeferredInfo{})
	if len(system) != 1 || system[0] != "SYS" || boundary != 1 {
		t.Fatalf("system=%v boundary=%d, want one cached segment and 1", system, boundary)
	}
}

func TestDeferredSystemAddsCachedLastSegment(t *testing.T) {
	def := DeferredInfo{
		Deferred:    []string{"mcp__browser__navigate", "mcp__browser__click"},
		GlobalNames: []string{"mcp__browser__navigate", "mcp__browser__click"},
	}
	system, boundary := deferredSystem("SYS", def)
	if len(system) != 2 || system[0] != "SYS" {
		t.Fatalf("system=%v, want [SYS block]", system)
	}
	if !strings.Contains(system[1], "<available-deferred-tools>") || !strings.Contains(system[1], "mcp__browser__navigate") {
		t.Fatalf("block lacks marker/name:\n%s", system[1])
	}
	if boundary != len(system) {
		t.Fatalf("boundary=%d, want %d so the whole prompt is cached", boundary, len(system))
	}
}

func TestDeferredSystemOmitsSkillGatedNames(t *testing.T) {
	def := DeferredInfo{
		Deferred:    []string{"mcp__browser__navigate", "mcp__secret__do"},
		GlobalNames: []string{"mcp__browser__navigate"},
	}
	system, _ := deferredSystem("SYS", def)
	if strings.Contains(system[1], "mcp__secret__do") {
		t.Fatalf("skill-gated tool leaked into the global block:\n%s", system[1])
	}
	if !strings.Contains(system[1], "mcp__browser__navigate") {
		t.Fatal("global tool missing from block")
	}
}

func TestSeedUnlockFromHistoryReplaysOnlySkills(t *testing.T) {
	skillUse := func(name string) llm.ContentBlock {
		return llm.ContentBlock{Type: llm.BlockToolUse, Name: "Skill", Input: json.RawMessage(`{"name":"` + name + `"}`)}
	}
	msgs := []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.ContentBlock{skillUse("browsing")}},
		{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
			{Type: llm.BlockToolUse, Name: "Bash", Input: json.RawMessage(`{}`)},
			skillUse("recon"),
		}},
	}
	var unlocked []string
	seedUnlockFromHistory(msgs, func(name string) { unlocked = append(unlocked, name) })
	if strings.Join(unlocked, ",") != "browsing,recon" {
		t.Fatalf("unlocked=%v, want browsing,recon", unlocked)
	}
	seedUnlockFromHistory(msgs, nil)
}

func TestUnlockGateStartsClosedAndOpensBySkill(t *testing.T) {
	gate := actool.NewUnlockSet("mcp__browser__navigate")
	unlock := func(name string) {
		if name == "unlock-secret" {
			gate.Add("mcp__secret__do")
		}
	}
	if gate.Has("mcp__secret__do") {
		t.Fatal("skill-gated tool started unlocked")
	}
	unlock("unlock-secret")
	if !gate.Has("mcp__secret__do") {
		t.Fatal("skill load did not unlock the tool")
	}
}
