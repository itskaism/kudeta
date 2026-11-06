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

func TestTaskControlApplyResponses(t *testing.T) {
	cases := []struct {
		name  string
		task  *Task
		setup func(*Server, *Task)
	}{
		{"terminal", &Task{ID: "1", Status: "done"}, nil},
		{"already-paused", &Task{ID: "1", Status: "running", Paused: true}, nil},
		{"deleting", &Task{ID: "1", Status: "running"}, func(s *Server, _ *Task) {
			s.engine.deleting.Store("1", true)
		}},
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
		})
	}
}

// The batch endpoint: an empty id list is a 400 before any manager access, and a
// per-item failure travels into the 200 JSON items[].error field.
func TestControlTasksBatchResponses(t *testing.T) {
	t.Run("size-error", func(t *testing.T) {
		rec := httptest.NewRecorder()
		(&Server{}).controlTasksBatch(rec, httptest.NewRequest(http.MethodPost, "/api/tasks/control",
			strings.NewReader(`{"task_ids":[],"action":"pause"}`)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (%q)", rec.Code, rec.Body.String())
		}
		got := decodeErrorField(t, rec.Body.Bytes())
		if !strings.Contains(got, fmt.Sprint(maxBatchControlIDs)) {
			t.Fatalf("batch limit %d missing from error: %q", maxBatchControlIDs, got)
		}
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
				ID    string  `json:"id"`
				OK    *bool   `json:"ok"`
				Error *string `json:"error"`
			} `json:"items"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("bad JSON: %v (%q)", err, rec.Body.String())
		}
		if len(out.Items) != 1 {
			t.Fatalf("items = %d, want 1", len(out.Items))
		}
		if out.Items[0].ID != tk.ID || out.Items[0].OK == nil || *out.Items[0].OK || out.Items[0].Error == nil {
			t.Fatalf("items[0] = %+v, want the task's failed control result", out.Items[0])
		}
	})
}

func TestIntentStateConflictWrapsSentinel(t *testing.T) {
	err := fmt.Errorf(errIntentCtrlStateConflictFmt, db.ErrIntentStateConflict)
	if !errors.Is(err, db.ErrIntentStateConflict) {
		t.Fatalf("errors.Is broke: %q", err.Error())
	}
}
