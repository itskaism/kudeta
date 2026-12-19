// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"errors"
	"testing"
)

func TestPlannerTodosPersistenceAndNormalization(t *testing.T) {
	_, es := openExploration(t, "todo-target", "goal")
	got, err := es.LoadPlannerTodos()
	if err != nil {
		t.Fatalf("empty load failed: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected empty todos initially, got %d", len(got))
	}

	input := []PlannerTodo{
		{Content: "Enumerate auth endpoints", Status: "completed"},
		{Content: "Probe JWT verification", Status: "in_progress"},
		{Content: "Verify cross-tenant access", Status: "bogus"},
		{Content: "   ", Status: "pending"},
	}
	if err := es.SavePlannerTodos(input); err != nil {
		t.Fatalf("save todos: %v", err)
	}
	loaded, err := es.LoadPlannerTodos()
	if err != nil {
		t.Fatalf("reload todos: %v", err)
	}
	if len(loaded) != 3 {
		t.Fatalf("expected 3 non-empty todos, got %d: %+v", len(loaded), loaded)
	}
	if loaded[0].Status != "completed" || loaded[1].Status != "in_progress" || loaded[2].Status != "pending" {
		t.Fatalf("unexpected normalized statuses: %+v", loaded)
	}

	// Updating replaces the list atomically.
	if err := es.SavePlannerTodos([]PlannerTodo{{Content: "Done", Status: "completed"}}); err != nil {
		t.Fatalf("overwrite todos: %v", err)
	}
	loaded, err = es.LoadPlannerTodos()
	if err != nil || len(loaded) != 1 || loaded[0].Content != "Done" {
		t.Fatalf("expected replaced todo list, got len=%d err=%v items=%+v", len(loaded), err, loaded)
	}
}

func TestSpawnRuntimeAgentReasoningEffortPersistenceAndReplay(t *testing.T) {
	_, es := openExploration(t, "effort-target", "goal")

	coord := mustCoordinator(t, es)

	// Invalid effort is rejected cleanly.
	if _, _, err := es.SpawnRuntimeAgent(runtimeOperator(), SpawnRuntimeAgentInput{
		Name: "bad-effort", Brief: "b", ParentID: coord.ID, ReasoningEffort: "extreme",
	}); !errors.Is(err, ErrRuntimeInvalid) {
		t.Fatalf("expected ErrRuntimeInvalid for bad effort, got %v", err)
	}

	ag, created, err := es.SpawnRuntimeAgent(runtimeOperator(), SpawnRuntimeAgentInput{
		ClientID: "effort-c1", Name: "fast-recon", Brief: "quick scan", ParentID: coord.ID, ReasoningEffort: "LOW",
	})
	if err != nil || !created {
		t.Fatalf("spawn with effort: created=%v err=%v", created, err)
	}
	if ag.ReasoningEffort != "low" {
		t.Fatalf("expected normalized effort 'low', got %q", ag.ReasoningEffort)
	}

	// Identical client_id replay returns existing row.
	again, created2, err := es.SpawnRuntimeAgent(runtimeOperator(), SpawnRuntimeAgentInput{
		ClientID: "effort-c1", Name: "fast-recon", Brief: "quick scan", ParentID: coord.ID, ReasoningEffort: "low",
	})
	if err != nil || created2 || again.ID != ag.ID {
		t.Fatalf("expected idempotent replay, got id=%d created=%v err=%v", again.ID, created2, err)
	}

	// Conflicting effort on same client_id is rejected.
	if _, _, err := es.SpawnRuntimeAgent(runtimeOperator(), SpawnRuntimeAgentInput{
		ClientID: "effort-c1", Name: "fast-recon", Brief: "quick scan", ParentID: coord.ID, ReasoningEffort: "max",
	}); !errors.Is(err, ErrRuntimeConflict) {
		t.Fatalf("expected ErrRuntimeConflict on mismatched effort replay, got %v", err)
	}

	// ListRuntimeAgents preserves reasoning_effort.
	roster, err := es.ListRuntimeAgents()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range roster {
		if entry.ID == ag.ID {
			found = true
			if entry.ReasoningEffort != "low" {
				t.Fatalf("roster lost reasoning_effort: got %q", entry.ReasoningEffort)
			}
		}
	}
	if !found {
		t.Fatal("spawned agent missing from roster")
	}
}
