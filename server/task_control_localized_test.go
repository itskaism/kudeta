// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itskaism/kudeta/db"
)

// Task/intent control responses must stay Korean, and the intent state-conflict
// message must keep wrapping its sentinel with %w.

func TestTaskControlErrorConstantsLocalized(t *testing.T) {
	cases := map[string]string{
		"task_deleting":          errTaskCtrlDeleting,
		"task_terminal_pause":    errTaskCtrlTerminalPause,
		"task_already_paused":    errTaskCtrlAlreadyPaused,
		"batch_size":             errTaskCtrlBatchSizeFmt,
		"intent_inherited":       errIntentCtrlInheritedReadonly,
		"intent_only_running":    errIntentCtrlOnlyRunningPause,
		"intent_only_paused":     errIntentCtrlOnlyPausedResume,
		"intent_state_conflict":  errIntentCtrlStateConflictFmt,
		"intent_only_deletable":  errIntentCtrlOnlyDeletable,
		"intent_reason_required": errIntentCtrlReasonRequired,
	}
	for label, msg := range cases {
		assertKoreanError(t, label, msg)
	}
}

// Each pause branch returns before ApplyTaskPause, so a task map entry and an empty
// Engine suffice: terminal status, already paused, and an active delete barrier.
func TestTaskControlApplyResponsesLocalized(t *testing.T) {
	cases := []struct {
		name  string
		task  *Task
		setup func(*Server, *Task)
		want  string
	}{
		{"terminal", &Task{ID: "1", Status: "done"}, nil, errTaskCtrlTerminalPause},
		{"already-paused", &Task{ID: "1", Status: "running", Paused: true}, nil, errTaskCtrlAlreadyPaused},
		{"deleting", &Task{ID: "1", Status: "running"}, func(s *Server, _ *Task) {
			s.engine.deleting.Store("1", true)
		}, errTaskCtrlDeleting},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := &Server{m: &Manager{tasks: map[string]*Task{c.task.ID: c.task}}, engine: &Engine{}}
			if c.setup != nil {
				c.setup(s, c.task)
			}
			_, err := s.applyTaskControl(c.task, "pause")
			if err == nil {
				t.Fatal("expected an error")
			}
			if err.Error() != c.want {
				t.Fatalf("error = %q, want %q", err.Error(), c.want)
			}
			assertKoreanError(t, c.name, err.Error())
		})
	}
}

// The batch endpoint: an empty id list is a 400 before any manager access, and a
// per-item failure travels into the 200 JSON items[].error field.
func TestControlTasksBatchResponsesLocalized(t *testing.T) {
	t.Run("size-error", func(t *testing.T) {
		rec := httptest.NewRecorder()
		(&Server{}).controlTasksBatch(rec, httptest.NewRequest(http.MethodPost, "/api/tasks/control",
			strings.NewReader(`{"task_ids":[],"action":"pause"}`)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (%q)", rec.Code, rec.Body.String())
		}
		got := decodeErrorField(t, rec.Body.Bytes())
		if want := fmt.Sprintf(errTaskCtrlBatchSizeFmt, maxBatchControlIDs); got != want {
			t.Fatalf("message = %q, want %q", got, want)
		}
		if !strings.Contains(got, "100") {
			t.Fatalf("cap 100 not reflected: %q", got)
		}
		assertKoreanError(t, "size-error", got)
	})

	t.Run("item-error-surfaces", func(t *testing.T) {
		tk := &Task{ID: "1", Status: "done"}
		s := &Server{m: &Manager{tasks: map[string]*Task{"1": tk}}, engine: &Engine{}}
		rec := httptest.NewRecorder()
		s.controlTasksBatch(rec, httptest.NewRequest(http.MethodPost, "/api/tasks/control",
			strings.NewReader(`{"task_ids":["1"],"action":"pause"}`)))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (%q)", rec.Code, rec.Body.String())
		}
		var out struct {
			Items []struct {
				ID    string `json:"id"`
				OK    bool   `json:"ok"`
				Error string `json:"error"`
			} `json:"items"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("bad JSON: %v (%q)", err, rec.Body.String())
		}
		if len(out.Items) != 1 {
			t.Fatalf("items = %d, want 1", len(out.Items))
		}
		if out.Items[0].OK || out.Items[0].Error != errTaskCtrlTerminalPause {
			t.Fatalf("items[0] = %+v, error want %q", out.Items[0], errTaskCtrlTerminalPause)
		}
		assertKoreanError(t, "item-error", out.Items[0].Error)
	})
}

func TestIntentStateConflictWrapsSentinel(t *testing.T) {
	err := fmt.Errorf(errIntentCtrlStateConflictFmt, db.ErrIntentStateConflict)
	if !errors.Is(err, db.ErrIntentStateConflict) {
		t.Fatalf("errors.Is broke: %q", err.Error())
	}
	if !strings.Contains(err.Error(), "paused") {
		t.Fatalf("enum paused lost: %q", err.Error())
	}
	assertKoreanError(t, "state-conflict", err.Error())
}
