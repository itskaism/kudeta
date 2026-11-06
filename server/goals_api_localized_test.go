// SPDX-License-Identifier: AGPL-3.0-or-later
// Goal CRUD responses are Korean on every barrier and validation path.

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGoalErrorMessagesAreKorean(t *testing.T) {
	for label, msg := range map[string]string{
		"task_deleting_add":    errGoalTaskDeletingAdd,
		"task_deleting_edit":   errGoalTaskDeletingEdit,
		"task_deleting_delete": errGoalTaskDeletingDelete,
		"text_empty":           errGoalTextEmpty,
		"not_found":            errGoalNotFound,
		"read_after_add":       errGoalReadAfterAdd,
		"read_after_edit":      errGoalReadAfterEdit,
	} {
		assertKoreanError(t, label, msg)
	}
}

// These paths stop before the exploration store, so a task map plus an empty
// Engine (for the deletion barrier) is enough.
func TestGoalHandlerResponses(t *testing.T) {
	deleting := func() *Server {
		s := &Server{m: &Manager{tasks: map[string]*Task{"t1": {ID: "t1"}}}, engine: &Engine{}}
		s.engine.deleting.Store("t1", true)
		return s
	}
	live := func() *Server {
		return &Server{m: &Manager{tasks: map[string]*Task{"t1": {ID: "t1"}}}, engine: &Engine{}}
	}
	request := func(body, gid string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/api/tasks/t1/goals", strings.NewReader(body))
		req.SetPathValue("id", "t1")
		if gid != "" {
			req.SetPathValue("gid", gid)
		}
		return req
	}

	cases := []struct {
		name    string
		handler func(*Server) http.HandlerFunc
		server  func() *Server
		body    string
		gid     string
		code    int
		want    string
	}{
		{"add/deleting", func(s *Server) http.HandlerFunc { return s.addGoal }, deleting, `{"text":"SQL 인젝션 입증"}`, "", http.StatusConflict, errGoalTaskDeletingAdd},
		{"add/blank", func(s *Server) http.HandlerFunc { return s.addGoal }, live, `{"text":"   "}`, "", http.StatusBadRequest, errGoalTextEmpty},
		{"add/bad-json", func(s *Server) http.HandlerFunc { return s.addGoal }, live, `{`, "", http.StatusBadRequest, "invalid JSON"},
		{"edit/deleting", func(s *Server) http.HandlerFunc { return s.editGoal }, deleting, `{"text":"수정된 목표"}`, "5", http.StatusConflict, errGoalTaskDeletingEdit},
		{"edit/blank", func(s *Server) http.HandlerFunc { return s.editGoal }, live, `{"text":"  "}`, "5", http.StatusBadRequest, errGoalTextEmpty},
		{"edit/bad-id", func(s *Server) http.HandlerFunc { return s.editGoal }, live, `{"text":"x"}`, "abc", http.StatusBadRequest, "bad goal id"},
		{"delete/deleting", func(s *Server) http.HandlerFunc { return s.deleteGoal }, deleting, ``, "5", http.StatusConflict, errGoalTaskDeletingDelete},
		{"delete/bad-id", func(s *Server) http.HandlerFunc { return s.deleteGoal }, live, ``, "-1", http.StatusBadRequest, "bad goal id"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c.handler(c.server())(rec, request(c.body, c.gid))
			if rec.Code != c.code {
				t.Fatalf("status=%d, want %d (body %q)", rec.Code, c.code, rec.Body.String())
			}
			got := decodeErrorField(t, rec.Body.Bytes())
			if got != c.want {
				t.Fatalf("message=%q, want %q", got, c.want)
			}
			assertKoreanError(t, c.name, got)
		})
	}
}

// Missing task ids answer 404 before any barrier.
func TestGoalHandlersUnknownTask(t *testing.T) {
	s := &Server{m: &Manager{tasks: map[string]*Task{}}, engine: &Engine{}}
	for _, handler := range []http.HandlerFunc{s.addGoal, s.editGoal, s.deleteGoal, s.listGoals} {
		req := httptest.NewRequest(http.MethodPost, "/api/tasks/missing/goals", strings.NewReader(`{}`))
		req.SetPathValue("id", "missing")
		rec := httptest.NewRecorder()
		handler(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status=%d, want 404", rec.Code)
		}
	}
}

// Full goal CRUD against a real exploration store.
func TestGoalCRUDRoundTrip(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer m.Close()
	task, err := m.CreateTask("goal crud", "exercise the goal endpoints", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })
	s := &Server{m: m, engine: NewEngine(m), ctx: context.Background()}

	call := func(handler func(http.ResponseWriter, *http.Request), method, gid, body string) (int, map[string]any) {
		req := httptest.NewRequest(method, "/api/tasks/"+task.ID+"/goals", strings.NewReader(body))
		req.SetPathValue("id", task.ID)
		if gid != "" {
			req.SetPathValue("gid", gid)
		}
		rec := httptest.NewRecorder()
		handler(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	code, created := call(s.addGoal, http.MethodPost, "", `{"text":"prove SQL injection","vulnclass":"sqli"}`)
	if code != http.StatusOK {
		t.Fatalf("add status=%d body=%v", code, created)
	}
	if created["text"] != "prove SQL injection" || created["vulnclass"] != "sqli" {
		t.Fatalf("add body=%v", created)
	}
	gid := fmt.Sprint(created["id"])

	code, listed := call(s.listGoals, http.MethodGet, "", "")
	if code != http.StatusOK {
		t.Fatalf("list status=%d", code)
	}
	goals, _ := listed["goals"].([]any)
	if len(goals) != 1 {
		t.Fatalf("list=%v", listed)
	}

	code, edited := call(s.editGoal, http.MethodPut, gid, `{"text":"prove blind SQL injection"}`)
	if code != http.StatusOK || edited["text"] != "prove blind SQL injection" {
		t.Fatalf("edit status=%d body=%v", code, edited)
	}

	code, _ = call(s.editGoal, http.MethodPut, gid, `{"text":"  "}`)
	if code != http.StatusBadRequest {
		t.Fatalf("blank edit status=%d", code)
	}

	code, deleted := call(s.deleteGoal, http.MethodDelete, gid, "")
	if code != http.StatusOK || deleted["ok"] != true {
		t.Fatalf("delete status=%d body=%v", code, deleted)
	}
	code, listed = call(s.listGoals, http.MethodGet, "", "")
	if code != http.StatusOK {
		t.Fatalf("post-delete list status=%d", code)
	}
	if goals, _ := listed["goals"].([]any); len(goals) != 0 {
		t.Fatalf("goals remain after delete: %v", listed)
	}
}
