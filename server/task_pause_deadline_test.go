// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"database/sql"
	"strconv"
	"testing"
	"time"
)

// Pausing freezes the wall-clock budget: resume credits the paused interval
// back onto deadline_at, so an overnight pause does not turn into a timeout.
func TestResumeCreditsPausedTimeToDeadline(t *testing.T) {
	server, _, _ := trafficEvidenceServer(t)
	manager := server.m
	pg := manager.pg

	task, err := manager.CreateTask("pause deadline", "freeze the timeout clock while paused", nil, 3600, 0)
	if err != nil {
		t.Fatal(err)
	}
	taskID, err := strconv.ParseInt(task.ID, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskID) })

	if _, err := manager.StampTaskFirstRun(task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(`UPDATE tasks SET status='running' WHERE id=$1`, taskID); err != nil {
		t.Fatal(err)
	}
	var originalDeadline time.Time
	if err := pg.QueryRow(`SELECT deadline_at FROM tasks WHERE id=$1`, taskID).Scan(&originalDeadline); err != nil {
		t.Fatal(err)
	}

	if err := manager.ApplyTaskPause(task.ID); err != nil {
		t.Fatal(err)
	}
	var pausedAt sql.NullTime
	if err := pg.QueryRow(`SELECT paused_at FROM tasks WHERE id=$1`, taskID).Scan(&pausedAt); err != nil {
		t.Fatal(err)
	}
	if !pausedAt.Valid || pausedAt.Time.After(time.Now()) {
		t.Fatalf("pause did not stamp a current paused_at: %v", pausedAt.Time)
	}

	const pauseDuration = 1100 * time.Millisecond
	time.Sleep(pauseDuration)

	if err := manager.ApplyTaskAdmission(task.ID, "running", "running", false, "resume", false); err != nil {
		t.Fatal(err)
	}

	var resumedDeadline time.Time
	var clearedPause sql.NullTime
	if err := pg.QueryRow(`SELECT deadline_at, paused_at FROM tasks WHERE id=$1`, taskID).Scan(&resumedDeadline, &clearedPause); err != nil {
		t.Fatal(err)
	}
	if credit := resumedDeadline.Sub(originalDeadline); credit < pauseDuration-100*time.Millisecond {
		t.Fatalf("deadline shift = %v, want at least %v", credit, pauseDuration-100*time.Millisecond)
	}
	if clearedPause.Valid {
		t.Fatalf("admission left paused_at set: %v", clearedPause.Time)
	}
	if live := task.lifecycleSnapshot().DeadlineAt; live != resumedDeadline.Unix() {
		t.Fatalf("live deadline = %d, want %d", live, resumedDeadline.Unix())
	}
}
