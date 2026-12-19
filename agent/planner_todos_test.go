// SPDX-License-Identifier: AGPL-3.0-or-later
package agent

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/itskaism/kudeta/db"
)

func TestPlannerTodosHydrateAndPersistAcrossRestart(t *testing.T) {
	dsn := os.Getenv("KUDETA_PG_DSN")
	if dsn == "" {
		t.Skip("KUDETA_PG_DSN unset")
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	expID, err := pg.CreateExploration("planner-todo-restart", "goal")
	if err != nil {
		t.Fatal(err)
	}
	es := pg.Exploration(expID)


	// Simulate Planner #1 writing todos and persisting at end of round.
	p1 := NewPlanner(nil, "m", t.TempDir(), nil, 0, 1)
	store1 := p1.todoFor(es)
	raw, _ := json.Marshal(map[string]any{
		"todos": []map[string]string{
			{"content": "Step 1: map routes", "status": "completed"},
			{"content": "Step 2: test IDOR", "status": "in_progress"},
		},
	})
	if _, err := store1.Tool().Call(context.Background(), raw, nil); err != nil {
		t.Fatal(err)
	}
	persistPlannerTodos(es, store1)

	// Simulate restart: brand-new Planner instance hydrates from Postgres.
	p2 := NewPlanner(nil, "m", t.TempDir(), nil, 0, 1)
	store2 := p2.todoFor(es)
	items := store2.List()
	if len(items) != 2 {
		t.Fatalf("expected 2 hydrated todos after restart, got %d", len(items))
	}
	if items[0].Content != "Step 1: map routes" || items[0].Status != "completed" {
		t.Fatalf("unexpected item[0]: %+v", items[0])
	}
	if items[1].Content != "Step 2: test IDOR" || items[1].Status != "in_progress" {
		t.Fatalf("unexpected item[1]: %+v", items[1])
	}
}

func TestRunInfoPreservesReasoningEffort(t *testing.T) {
	ctx := WithRunInfo(context.Background(), RunInfo{TaskID: 5, ReasoningEffort: "low"})
	nested := WithRunInfo(ctx, RunInfo{IntentID: 99})
	if got := ReasoningEffortFrom(nested); got != "low" {
		t.Fatalf("nested WithRunInfo dropped ReasoningEffort: got %q", got)
	}
	override := WithRunInfo(nested, RunInfo{ReasoningEffort: "max"})
	if got := ReasoningEffortFrom(override); got != "max" {
		t.Fatalf("explicit override failed: got %q", got)
	}
}
