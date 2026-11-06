// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

// Detail and list must expose the same aggregate metrics for one task.
func TestTaskDetailAndListShareMetrics(t *testing.T) {
	manager, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer manager.Close()

	task, err := manager.CreateTask("metric detail", "inspect metrics", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	taskID, _ := strconv.ParseInt(task.ID, 10, 64)
	defer func() { _ = manager.pg.DeleteTask(taskID) }()

	// Only result rows feed the token aggregate; the tool_result row must be ignored.
	if _, err := manager.pg.Exec(`
INSERT INTO activity(exploration_id, kind, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, created_at)
VALUES ($1,'result',11,7,3,2,now()), ($1,'tool_result',999,999,999,999,now())`, task.ExpID); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.pg.Exec(`
INSERT INTO exploration_nodes(exploration_id, kind, payload, state)
VALUES ($1,'goal','{}','met'), ($1,'goal','{}','open')`, task.ExpID); err != nil {
		t.Fatal(err)
	}

	server := New(context.Background(), manager, t.TempDir(), t.TempDir(), t.TempDir())
	token, err := authTestToken(server)
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Authorization", "Bearer "+token)
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, request)
		return recorder
	}

	type tokenMetrics struct {
		InputTokens      int `json:"input_tokens"`
		OutputTokens     int `json:"output_tokens"`
		CacheReadTokens  int `json:"cache_read_tokens"`
		CacheWriteTokens int `json:"cache_write_tokens"`
	}
	var detail struct {
		Tokens     tokenMetrics `json:"tokens"`
		GoalsMet   int          `json:"goals_met"`
		GoalsTotal int          `json:"goals_total"`
	}
	detailRecorder := get("/api/tasks/" + task.ID)
	if detailRecorder.Code != http.StatusOK {
		t.Fatalf("detail status=%d body=%s", detailRecorder.Code, detailRecorder.Body.String())
	}
	if err := json.Unmarshal(detailRecorder.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Tokens != (tokenMetrics{InputTokens: 11, OutputTokens: 7, CacheReadTokens: 3, CacheWriteTokens: 2}) {
		t.Fatalf("detail tokens = %+v", detail.Tokens)
	}
	if detail.GoalsMet != 1 || detail.GoalsTotal != 2 {
		t.Fatalf("detail goals = %d/%d, want 1/2", detail.GoalsMet, detail.GoalsTotal)
	}

	var listed struct {
		Tasks []struct {
			ID         string       `json:"id"`
			Tokens     tokenMetrics `json:"tokens"`
			GoalsMet   int          `json:"goals_met"`
			GoalsTotal int          `json:"goals_total"`
		} `json:"tasks"`
	}
	listRecorder := get("/api/tasks")
	if listRecorder.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", listRecorder.Code, listRecorder.Body.String())
	}
	if err := json.Unmarshal(listRecorder.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	var listedTask *struct {
		ID         string       `json:"id"`
		Tokens     tokenMetrics `json:"tokens"`
		GoalsMet   int          `json:"goals_met"`
		GoalsTotal int          `json:"goals_total"`
	}
	for i := range listed.Tasks {
		if listed.Tasks[i].ID == task.ID {
			listedTask = &listed.Tasks[i]
			break
		}
	}
	if listedTask == nil {
		t.Fatalf("task %s missing from list", task.ID)
	}
	if listedTask.Tokens != detail.Tokens || listedTask.GoalsMet != detail.GoalsMet || listedTask.GoalsTotal != detail.GoalsTotal {
		t.Fatalf("list metrics %+v/%d/%d differ from detail %+v/%d/%d",
			listedTask.Tokens, listedTask.GoalsMet, listedTask.GoalsTotal,
			detail.Tokens, detail.GoalsMet, detail.GoalsTotal)
	}
}
