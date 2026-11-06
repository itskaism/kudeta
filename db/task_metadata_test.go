// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"fmt"
	"testing"
	"time"
)

func TestTaskPinOrderingAndRename(t *testing.T) {
	d := openTaskDB(t)
	stamp := time.Now().UnixNano()
	first, err := d.CreateTask(fmt.Sprintf("pin-one-%d", stamp), "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	second, err := d.CreateTask(fmt.Sprintf("pin-two-%d", stamp), "goal", nil, 0, 0)
	if err != nil {
		_ = d.DeleteTask(first.ID)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = d.DeleteTask(first.ID)
		_ = d.DeleteTask(second.ID)
	})

	on := true
	first, err = d.UpdateTask(first.ID, TaskPatch{Pinned: &on})
	if err != nil || first == nil || !first.Pinned || first.PinnedAt == nil {
		t.Fatalf("pin first=%+v err=%v", first, err)
	}
	firstPin := *first.PinnedAt
	time.Sleep(5 * time.Millisecond)
	second, err = d.UpdateTask(second.ID, TaskPatch{Pinned: &on})
	if err != nil || second == nil || !second.Pinned {
		t.Fatalf("pin second=%+v err=%v", second, err)
	}

	name := "renamed while pinned"
	first, err = d.UpdateTask(first.ID, TaskPatch{Name: &name, Pinned: &on})
	if err != nil || first == nil {
		t.Fatal(err)
	}
	if first.Name != name || first.PinnedAt == nil || !first.PinnedAt.Equal(firstPin) {
		t.Fatalf("repeat pin moved the pin time: %+v", first)
	}
	tasks, err := d.ListTasks()
	if err != nil {
		t.Fatal(err)
	}
	positions := map[int64]int{}
	for index, task := range tasks {
		positions[task.ID] = index
	}
	if positions[second.ID] >= positions[first.ID] {
		t.Fatalf("newer pin sorts later: second=%d first=%d", positions[second.ID], positions[first.ID])
	}

	off := false
	first, err = d.UpdateTask(first.ID, TaskPatch{Pinned: &off})
	if err != nil || first == nil || first.Pinned || first.PinnedAt != nil {
		t.Fatalf("unpin first=%+v err=%v", first, err)
	}
	if missing, err := d.UpdateTask(1<<62, TaskPatch{Name: &name}); err != nil || missing != nil {
		t.Fatalf("missing update=%+v err=%v", missing, err)
	}
}

func TestDeleteConversationsReturnsOnlyPresentIDs(t *testing.T) {
	d := openTaskDB(t)
	first, err := d.CreateConversation("mainagent", "batch one", nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := d.CreateConversation("mainagent", "batch two", nil)
	if err != nil {
		_ = d.DeleteConversation(first.ID)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = d.DeleteConversation(first.ID)
		_ = d.DeleteConversation(second.ID)
	})
	missing := int64(1<<62 - 1)
	deleted, err := d.DeleteConversations([]int64{first.ID, missing, second.ID})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int64]bool{}
	for _, id := range deleted {
		seen[id] = true
	}
	if !seen[first.ID] || !seen[second.ID] || seen[missing] || len(deleted) != 2 {
		t.Fatalf("deleted=%v", deleted)
	}
	if empty, err := d.DeleteConversations(nil); err != nil || len(empty) != 0 {
		t.Fatalf("empty delete=%v err=%v", empty, err)
	}
}
