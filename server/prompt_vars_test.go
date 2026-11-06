// SPDX-License-Identifier: AGPL-3.0-or-later
// Prompt-variable merging: globals win over stored collisions and stay unique.

package server

import (
	"testing"

	"github.com/itskaism/kudeta/db"
)

func TestWithGlobalVarsPrefersGlobalOnCollision(t *testing.T) {
	t.Parallel()
	stored := []db.PromptVar{
		{Name: "EngagementDescription", Description: "task", Source: "exploration"},
		{Name: "Now", Description: "stale per-agent copy", Source: "runtime"},
	}
	out := withGlobalVars(stored)

	seen := map[string]int{}
	var now db.PromptVar
	for _, v := range out {
		seen[v.Name]++
		if v.Name == "Now" {
			now = v
		}
	}
	if seen["Now"] != 1 {
		t.Fatalf("Now present %d times: %+v", seen["Now"], out)
	}
	if seen["EngagementDescription"] != 1 {
		t.Fatalf("distinct stored var lost: %+v", out)
	}
	if now.Description == "stale per-agent copy" {
		t.Fatalf("stored collision shadowed the global: %+v", now)
	}
	for _, g := range globalPromptVars {
		if seen[g.Name] != 1 {
			t.Fatalf("global %q present %d times", g.Name, seen[g.Name])
		}
	}
}

func TestWithGlobalVarsKeepsOrderAndDistinctVars(t *testing.T) {
	t.Parallel()
	stored := []db.PromptVar{{Name: "Goal", Source: "exploration"}}
	out := withGlobalVars(stored)
	if len(out) != len(stored)+len(globalPromptVars) {
		t.Fatalf("len=%d, want %d", len(out), len(stored)+len(globalPromptVars))
	}
	if out[0].Name != "Goal" {
		t.Fatalf("stored order changed: %+v", out)
	}
}
