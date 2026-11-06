// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itskaism/kudeta/guard"
)

// oldTerminalTask creates a task, marks it terminal and backdates its
// completion. The returned path is its workspace with one file in it.
func oldTerminalTask(t *testing.T, m *Manager) (*Task, string, time.Time) {
	t.Helper()
	task, err := m.CreateTask("retention", "retention", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	id, err := strconv.ParseInt(task.ID, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.pg.DeleteTask(id) })
	if err := m.pg.SetStatus(id, "done"); err != nil {
		t.Fatal(err)
	}
	task.updateLifecycle(func(state *taskLifecycleState) { state.Status = "done" })
	if _, err := m.pg.Exec(`UPDATE tasks SET completed_at=now()-interval '40 days' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(m.dir, "tasks", task.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workspace.txt"), []byte("retention payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	return task, dir, time.Now()
}

func TestRetentionRemovesExpiredFilesAndRows(t *testing.T) {
	m, s := newTestServer(t)
	task, dir, now := oldTerminalTask(t, m)
	transcript := filepath.Join(m.dir, "transcripts", fmt.Sprintf("exp%d-run.jsonl", task.ExpID))
	if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte("transcript"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.pg.SetSetting(settingRetentionDays, "30"); err != nil {
		t.Fatal(err)
	}
	if err := m.pg.SetSetting(settingRetentionTasks, "true"); err != nil {
		t.Fatal(err)
	}

	if err := s.runRetention(now); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dir, transcript} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s still exists", path)
		}
	}
	id, _ := strconv.ParseInt(task.ID, 10, 64)
	if row, err := m.pg.GetTask(id); err != nil || row != nil {
		t.Fatalf("task row survived: row=%v err=%v", row, err)
	}
	if _, live := m.Task(task.ID); live {
		t.Fatal("deleted task stayed in the manager")
	}
}

func TestRetentionProtectsRunningTask(t *testing.T) {
	m, s := newTestServer(t)
	task, dir, now := oldTerminalTask(t, m)
	if err := m.pg.SetSetting(settingRetentionDays, "30"); err != nil {
		t.Fatal(err)
	}
	if err := m.pg.SetSetting(settingRetentionTasks, "true"); err != nil {
		t.Fatal(err)
	}
	// The database says terminal, but the live handle is still running.
	task.updateLifecycle(func(state *taskLifecycleState) { state.Status = "running" })

	if err := s.runRetention(now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("running task workspace removed: %v", err)
	}
	id, _ := strconv.ParseInt(task.ID, 10, 64)
	if row, err := m.pg.GetTask(id); err != nil || row == nil {
		t.Fatalf("running task row removed: row=%v err=%v", row, err)
	}

	task.updateLifecycle(func(state *taskLifecycleState) { state.Status = "done" })
	if err := s.runRetention(now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("terminal task workspace survived the second sweep")
	}
}

func TestRetentionKeepsRowsWhenTaskDeletionOff(t *testing.T) {
	m, s := newTestServer(t)
	task, dir, now := oldTerminalTask(t, m)
	if err := m.pg.SetSetting(settingRetentionDays, "30"); err != nil {
		t.Fatal(err)
	}
	if err := m.pg.SetSetting(settingRetentionTasks, "false"); err != nil {
		t.Fatal(err)
	}
	if err := s.runRetention(now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("workspace survived with retention enabled")
	}
	id, _ := strconv.ParseInt(task.ID, 10, 64)
	if row, err := m.pg.GetTask(id); err != nil || row == nil {
		t.Fatalf("task row removed while retention_tasks was off: row=%v err=%v", row, err)
	}
}

func TestRetentionDisabledByZeroDays(t *testing.T) {
	m, s := newTestServer(t)
	_, dir, now := oldTerminalTask(t, m)
	if err := m.pg.SetSetting(settingRetentionDays, "0"); err != nil {
		t.Fatal(err)
	}
	if err := s.runRetention(now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("zero days should keep the workspace: %v", err)
	}
}

func TestDiskFreeBytes(t *testing.T) {
	free, err := diskFreeBytes(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if free <= 0 {
		t.Fatalf("disk_free_bytes = %d, want > 0", free)
	}
}

func TestHealthReportsDiskFree(t *testing.T) {
	_, s := newTestServer(t)
	recorder := httptest.NewRecorder()
	s.health(recorder, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if free, ok := body["disk_free_bytes"].(float64); !ok || free <= 0 {
		t.Fatalf("disk_free_bytes missing or invalid: %v", body["disk_free_bytes"])
	}
	if body["ok"] != true {
		t.Fatalf("health failed: %v", body)
	}
}

func TestSettingsPersistLimitAndRetention(t *testing.T) {
	m, s := newTestServer(t)
	t.Cleanup(func() { guard.SetTargetLimiter(nil) })
	s.applyTargetRateLimit()

	recorder := httptest.NewRecorder()
	body := strings.NewReader(`{"target_rps":4,"target_burst":6,"retention_days":7,"retention_tasks":true}`)
	s.putSettings(recorder, httptest.NewRequest(http.MethodPut, "/api/settings", body))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	if v, _, _ := m.pg.GetSetting(settingTargetRPS); v != "4" {
		t.Fatalf("target_rps stored %q", v)
	}
	if v, _, _ := m.pg.GetSetting(settingTargetBurst); v != "6" {
		t.Fatalf("target_burst stored %q", v)
	}
	if !guard.DefaultTargetLimiter().Enabled() {
		t.Fatal("saved settings did not install a limiter")
	}
	if s.retentionDays() != 7 || !s.retentionTasks() {
		t.Fatalf("retention settings = %d/%v", s.retentionDays(), s.retentionTasks())
	}

	recorder = httptest.NewRecorder()
	s.putSettings(recorder, httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{"target_rps":0}`)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("disable status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	if guard.DefaultTargetLimiter().Enabled() {
		t.Fatal("target_rps=0 still left a limiter enabled")
	}
}
