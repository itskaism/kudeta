// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"strconv"
	"testing"
	"time"
)

func TestDeleteTerminalTasksBeforeCutoffAndSkip(t *testing.T) {
	d := openTaskDB(t)
	makeTerminal := func(age time.Duration) *Task {
		task, err := d.CreateTask("retention", "retention", nil, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
		if err := d.SetStatus(task.ID, "done"); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(`UPDATE tasks SET completed_at=now()-make_interval(secs => $1) WHERE id=$2`,
			int(age.Seconds()), task.ID); err != nil {
			t.Fatal(err)
		}
		return task
	}

	oldTask := makeTerminal(40 * 24 * time.Hour)
	freshTask := makeTerminal(time.Hour)
	liveTask := makeTerminal(40 * 24 * time.Hour)
	cutoff := time.Now().Add(-30 * 24 * time.Hour)

	listed, err := d.TerminalTasksBefore(cutoff)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64]bool{oldTask.ID: true, liveTask.ID: true}
	for _, task := range listed {
		delete(want, task.ID)
	}
	if len(want) != 0 {
		t.Fatalf("cutoff list missed %v (got %+v)", want, listed)
	}

	deleted, err := d.DeleteTerminalTasksBefore(cutoff, []int64{liveTask.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(deleted) != 1 || deleted[0].ID != oldTask.ID {
		t.Fatalf("deleted = %+v, want only task %d", deleted, oldTask.ID)
	}
	if row, _ := d.GetTask(oldTask.ID); row != nil {
		t.Fatalf("expired task %s survived", strconv.FormatInt(oldTask.ID, 10))
	}
	if row, _ := d.GetTask(freshTask.ID); row == nil {
		t.Fatal("fresh terminal task was deleted")
	}
	if row, _ := d.GetTask(liveTask.ID); row == nil {
		t.Fatal("skipped live task was deleted")
	}
}
