// SPDX-License-Identifier: AGPL-3.0-or-later
// Planner quiet-mode edge gating and its mid-run switch.

package server

import (
	"testing"

	"github.com/itskaism/kudeta/db"
)

func newQuietManager(t *testing.T) *Manager {
	t.Helper()
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	if m.pg == nil {
		t.Skip("no postgres for this run")
	}
	return m
}

func newQuietTask(t *testing.T, m *Manager, name, goal string) *Task {
	t.Helper()
	created, err := m.CreateTaskWithOptions(name, goal, db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	tt, ok := m.Task(created.ID)
	if !ok {
		t.Fatal("task not found after creation")
	}
	return tt
}

// Quiet mode (#79) drops an edge round only when both conditions hold: the
// open-goal fingerprint still matches the last completed round and some intent
// is open or running. Any other combination has to plan.
func TestPlannerQuietSkipEdge(t *testing.T) {
	m := newQuietManager(t)
	tt := newQuietTask(t, m, "quiet-mode probe", "probe goal")
	store := tt.Store
	e := NewEngine(m)

	gid, err := store.AddGoal(map[string]any{"summary": "g1"}, "seed")
	if err != nil {
		t.Fatal(err)
	}
	iid, err := store.AddIntent(map[string]any{"summary": "i1"}, 0, nil, "seed")
	if err != nil {
		t.Fatal(err)
	}
	fp, err := store.OpenGoalFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if fp == "" {
		t.Fatal("fingerprint must not be empty with an open goal")
	}
	e.goalFP.Store(tt.ID, fp)
	if !e.quietSkipEdge(tt) {
		t.Fatal("unchanged goals + active intent must skip the edge round")
	}

	// Closing the goal moves the fingerprint, so the next round plans.
	if err := store.SetNodeState(gid, "met"); err != nil {
		t.Fatal(err)
	}
	if e.quietSkipEdge(tt) {
		t.Fatal("a closed goal must allow planning")
	}

	// Reopening with the intent drained leaves no active work, so it plans.
	if err := store.SetNodeState(gid, "open"); err != nil {
		t.Fatal(err)
	}
	fp2, err := store.OpenGoalFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	e.goalFP.Store(tt.ID, fp2)
	if err := store.SetIntentState(iid, "done"); err != nil {
		t.Fatal(err)
	}
	if e.quietSkipEdge(tt) {
		t.Fatal("no active intent must allow planning")
	}
}

// The switch stays editable while a task runs (#86): a plan_quiet_mode PATCH has
// to reach both the stored row and the live Task the engine consults each round.
func TestPlannerQuietModeToggleMidRun(t *testing.T) {
	m := newQuietManager(t)
	tt := newQuietTask(t, m, "quiet-toggle probe", "goal")
	if !tt.PlanQuietMode {
		t.Fatal("quiet mode must default on")
	}

	off := false
	updated, err := m.UpdateTaskMetadata(tt.ID, db.TaskPatch{PlanQuietMode: &off})
	if err != nil || updated == nil {
		t.Fatalf("UpdateTaskMetadata: %v %v", updated, err)
	}
	live, ok := m.Task(tt.ID)
	if !ok || live.PlanQuietMode {
		t.Fatal("mid-run toggle must turn the live flag off")
	}
	stored, err := m.pg.GetTask(mustTaskID(t, tt.ID))
	if err != nil || stored == nil || stored.PlanQuietMode {
		t.Fatalf("stored row must reflect the toggle: %v %v", stored, err)
	}

	on := true
	if _, err := m.UpdateTaskMetadata(tt.ID, db.TaskPatch{PlanQuietMode: &on}); err != nil {
		t.Fatal(err)
	}
	live, _ = m.Task(tt.ID)
	if !live.PlanQuietMode {
		t.Fatal("toggle back on failed")
	}
}
