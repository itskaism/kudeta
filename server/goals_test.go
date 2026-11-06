// SPDX-License-Identifier: AGPL-3.0-or-later
// Goal decomposition and concurrency-slot edge cases.

package server

import (
	"context"
	"testing"
)

func TestCreateGoalsNilTask(t *testing.T) {
	if got := (&Server{}).createGoals(context.Background(), nil, nil); len(got) != 0 {
		t.Fatalf("nil task produced goals: %+v", got)
	}
}

func TestOccupiesConcurrencySlot(t *testing.T) {
	engine := &Engine{}
	s := &Server{engine: engine}

	if s.occupiesConcurrencySlot(nil) {
		t.Fatal("nil task occupies a slot")
	}
	for name, task := range map[string]*Task{
		"queued":   {ID: "queued", Queued: true},
		"paused":   {ID: "paused", Paused: true},
		"terminal": {ID: "terminal", Status: "done"},
	} {
		if s.occupiesConcurrencySlot(task) {
			t.Fatalf("%s task occupies a slot", name)
		}
	}

	// A deleting task keeps its slot while the barrier resolves.
	deleting := &Task{ID: "deleting"}
	engine.deleting.Store("deleting", true)
	if !s.occupiesConcurrencySlot(deleting) {
		t.Fatal("deleting task released its slot")
	}

	// An unpaused task with a live LLM call occupies a slot.
	busy := &Task{ID: "busy"}
	engine.BeginLLMCall("busy")
	if !s.occupiesConcurrencySlot(busy) {
		t.Fatal("task with a live LLM call released its slot")
	}
	engine.EndLLMCall("busy")
	if s.occupiesConcurrencySlot(busy) {
		t.Fatal("idle task without readiness still occupies a slot")
	}

	// Pausing drops a busy task from the count.
	engine.BeginLLMCall("busy")
	engine.Pause("busy", context.Canceled)
	if s.occupiesConcurrencySlot(busy) {
		t.Fatal("paused task occupies a slot")
	}
}

func TestRunningTaskCountExcludesSelf(t *testing.T) {
	engine := &Engine{}
	a := &Task{ID: "a"}
	b := &Task{ID: "b"}
	engine.BeginLLMCall("a")
	engine.BeginLLMCall("b")
	s := &Server{engine: engine, m: &Manager{tasks: map[string]*Task{"a": a, "b": b}}}

	if got := s.runningTaskCount(""); got != 2 {
		t.Fatalf("count=%d, want 2", got)
	}
	if got := s.runningTaskCount("a"); got != 1 {
		t.Fatalf("exclusion count=%d, want 1", got)
	}
}

func TestGoalSpecCarriesVulnClass(t *testing.T) {
	spec := goalSpec{Text: "prove SQLi", VulnClass: "sqli"}
	if spec.Text == "" || spec.VulnClass != "sqli" {
		t.Fatalf("unexpected spec: %+v", spec)
	}
}
