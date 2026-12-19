// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestCheckpointRuntimeGenerationAndLease(t *testing.T) {
	d := openTaskDB(t)
	task, err := d.CreateTask("checkpoint generations", "retain unfinished work", nil, 300, 30)
	if err != nil {
		t.Fatal(err)
	}
	es := d.Exploration(task.ExplorationID)
	mustCoordinator(t, es)
	first, err := es.ClaimRuntimeCoordinator("checkpoint-first")
	if err != nil {
		t.Fatal(err)
	}
	key := fmt.Sprintf("task:%d:role:planner:intent:0", task.ID)
	started := time.Now().UTC()
	initial, err := d.ClaimRunCheckpoint(t.Context(), key, "first-run", started, task.ID, 0, first.ID, first.Generation)
	if err != nil {
		t.Fatal(err)
	}
	notes := json.RawMessage(`{"summary":"Partial observation","evidence":["artifact-one"],"decisions":["keep target scope"],"remaining":["inspect control response"]}`)
	saved, err := d.SaveRunCheckpoint(t.Context(), key, "first-run", initial.Revision, notes, first.ID, first.Generation)
	if err != nil {
		t.Fatal(err)
	}
	if err := es.CompleteRuntimeAgent(actorOf(first), "idle", "checkpoint saved", nil); err != nil {
		t.Fatal(err)
	}
	second, err := es.ClaimRuntimeCoordinator("checkpoint-second")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.SaveRunCheckpoint(t.Context(), key, "first-run", saved.Revision, notes, first.ID, first.Generation); !errors.Is(err, ErrCheckpointStale) {
		t.Fatalf("stale generation wrote notes: %v", err)
	}
	if _, err := d.ClaimRunCheckpoint(t.Context(), key, "first-run", started, task.ID, 0, first.ID, first.Generation); !errors.Is(err, ErrCheckpointStale) {
		t.Fatalf("stale generation reclaimed context: %v", err)
	}
	resumed, err := d.ClaimRunCheckpoint(t.Context(), key, "second-run", started.Add(time.Second), task.ID, 0, second.ID, second.Generation)
	if err != nil {
		t.Fatal(err)
	}
	if resumed.SourceRunID != "first-run" || resumed.Revision != saved.Revision {
		t.Fatal("claim erased the preceding handoff")
	}
	updated, err := d.SaveRunCheckpoint(t.Context(), key, "second-run", resumed.Revision, notes, second.ID, second.Generation)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE runtime_agents SET lease_expires_at=now()-interval '1 second' WHERE id=$1`, second.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SaveRunCheckpoint(t.Context(), key, "second-run", updated.Revision, notes, second.ID, second.Generation); !errors.Is(err, ErrCheckpointStale) {
		t.Fatalf("expired lease wrote notes: %v", err)
	}
}
