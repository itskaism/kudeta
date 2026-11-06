// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"testing"
	"time"
)

func TestQueueKeepsBootstrapModeAndFIFOPlace(t *testing.T) {
	d := openTaskDB(t)
	task, err := d.CreateTask("queue metadata", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })

	if err := d.Enqueue(task.ID, "bootstrap"); err != nil {
		t.Fatal(err)
	}
	first, err := d.GetTask(task.ID)
	if err != nil || first == nil || first.QueuedAt == nil {
		t.Fatalf("first enqueue=%+v err=%v", first, err)
	}

	time.Sleep(time.Millisecond)
	if err := d.Enqueue(task.ID, "resume"); err != nil {
		t.Fatal(err)
	}
	second, err := d.GetTask(task.ID)
	if err != nil || second == nil {
		t.Fatalf("second enqueue=%+v err=%v", second, err)
	}
	if second.QueueMode != "bootstrap" {
		t.Fatalf("mode=%q, want bootstrap", second.QueueMode)
	}
	if second.QueuedAt == nil || !second.QueuedAt.Equal(*first.QueuedAt) {
		t.Fatalf("repeat enqueue moved position: %v -> %v", first.QueuedAt, second.QueuedAt)
	}

	// Pausing drops the hold but retains the startup mode.
	if err := d.Dequeue(task.ID, false); err != nil {
		t.Fatal(err)
	}
	paused, err := d.GetTask(task.ID)
	if err != nil || paused == nil || paused.Queued || paused.QueueMode != "bootstrap" {
		t.Fatalf("paused metadata=%+v err=%v", paused, err)
	}
	time.Sleep(time.Millisecond)
	if err := d.Enqueue(task.ID, "bootstrap"); err != nil {
		t.Fatal(err)
	}
	requeued, err := d.GetTask(task.ID)
	if err != nil || requeued == nil || requeued.QueuedAt == nil {
		t.Fatalf("requeue=%+v err=%v", requeued, err)
	}
	if !requeued.QueuedAt.After(*first.QueuedAt) {
		t.Fatalf("requeue stayed at old position: %v", requeued.QueuedAt)
	}

	if err := d.Enqueue(task.ID, "bogus"); err == nil {
		t.Fatal("unknown queue mode accepted")
	}
	// Clearing the hold also forgets the mode when asked.
	if err := d.Dequeue(task.ID, true); err != nil {
		t.Fatal(err)
	}
	cleared, _ := d.GetTask(task.ID)
	if cleared.QueueMode != "" {
		t.Fatalf("queue mode=%q, want empty", cleared.QueueMode)
	}
}
