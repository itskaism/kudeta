// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itskaism/kudeta/db"
)

func TestTaskBudgetRoutesAndAutoPause(t *testing.T) {
	m, s := newTestServer(t)
	s.engine = NewEngine(m)
	chatCancelled := false
	s.engine.SetChatCanceler(func(taskID string, cause error) bool {
		chatCancelled = true
		return s.cancelTaskChat(taskID, cause)
	})

	profID, err := m.pg.SaveProfile(&db.LLMProfile{
		Name:                "Server Budget Profile",
		Format:              "anthropic",
		BaseURL:             "https://api.anthropic.com",
		Model:               "claude-sonnet-4-5",
		Streaming:           true,
		PriceInputPerM:      4.0,
		PriceOutputPerM:     16.0,
		PriceCacheReadPerM:  0.40,
		PriceCacheWritePerM: 5.0,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.pg.DeleteProfile(profID) })

	task, err := m.CreateTask("budget server test", "verify budget ceiling", &profID, 0, 300)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })

	// 1. Configure budget via PUT /api/tasks/{id}/budget.
	putReq := httptest.NewRequest(http.MethodPut, "/api/tasks/"+task.ID+"/budget",
		strings.NewReader(`{"max_cost_usd":1.50,"max_total_tokens":1000000}`))
	putReq.SetPathValue("id", task.ID)
	putRec := httptest.NewRecorder()
	s.updateTaskBudget(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT budget status=%d body=%s", putRec.Code, putRec.Body)
	}
	var usage db.TaskBudgetUsage
	if err := json.Unmarshal(putRec.Body.Bytes(), &usage); err != nil {
		t.Fatal(err)
	}
	if usage.MaxCostUSD != 1.50 || usage.MaxTotalTokens != 1_000_000 || usage.Exceeded {
		t.Fatalf("unexpected initial PUT usage: %+v", usage)
	}

	// 2. Append result tokens that push cost above $1.50 (inclusive input semantics):
	// input=400k (100k non-cached=$0.40 + 300k cache_read=$0.12) + output=100k ($1.60) = $2.12,
	// total=input+output=500k, cache_hit=300k/400k=0.75.
	inTok, outTok, crTok := 400_000, 100_000, 300_000
	if _, err := task.Store.AppendActivity(db.Activity{
		Worker: "work#1", Kind: "result", Summary: "heavy turn",
		InputTokens: &inTok, OutputTokens: &outTok, CacheReadTokens: &crTok,
	}); err != nil {
		t.Fatal(err)
	}

	// 3. GET /api/tasks/{id}/budget reports exact spend and cache hit rate.
	getReq := httptest.NewRequest(http.MethodGet, "/api/tasks/"+task.ID+"/budget", nil)
	getReq.SetPathValue("id", task.ID)
	getRec := httptest.NewRecorder()
	s.getTaskBudget(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET budget status=%d body=%s", getRec.Code, getRec.Body)
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &usage); err != nil {
		t.Fatal(err)
	}
	if math.Abs(usage.SpendUSD-2.12) > 1e-9 || math.Abs(usage.CacheHitRate-0.75) > 1e-9 || !usage.CostExceeded || usage.TokensExceeded {
		t.Fatalf("unexpected GET usage: %+v", usage)
	}

	// 4. Engine checkTaskBudget pauses the task cleanly and emits ONE budget_exceeded event.
	exceeded, _, err := s.engine.checkTaskBudget(context.Background(), task.ID)
	if err != nil || !exceeded {
		t.Fatalf("checkTaskBudget #1 exceeded=%v err=%v", exceeded, err)
	}
	// Second check while already paused must not duplicate the activity event.
	exceeded2, _, err := s.engine.checkTaskBudget(context.Background(), task.ID)
	if err != nil || !exceeded2 {
		t.Fatalf("checkTaskBudget #2 exceeded=%v err=%v", exceeded2, err)
	}
	if !s.engine.IsPaused(task.ID) || !task.lifecycleSnapshot().Paused {
		t.Fatalf("expected task paused in engine and manager: engine=%v lifecycle=%v",
			s.engine.IsPaused(task.ID), task.lifecycleSnapshot().Paused)
	}
	if !chatCancelled {
		t.Fatal("expected budget auto-pause to invoke chat canceler")
	}

	// MainAgent chat turns must be blocked while budget is exceeded.
	chatReq := httptest.NewRequest(http.MethodPost, "/api/chat?task="+task.ID, strings.NewReader(`{"message":"hello"}`))
	chatRec := httptest.NewRecorder()
	s.chat(chatRec, chatReq)
	if chatRec.Code != http.StatusConflict {
		t.Fatalf("chat while budget exceeded status=%d want 409 (body=%s)", chatRec.Code, chatRec.Body.String())
	}

	acts, _, err := task.Store.ActivityList(nil, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	var budgetEvents []db.Activity
	for _, a := range acts {
		if a.Kind == "budget_exceeded" {
			budgetEvents = append(budgetEvents, a)
		}
	}
	if len(budgetEvents) != 1 {
		t.Fatalf("expected exactly 1 budget_exceeded activity, got %d (%+v)", len(budgetEvents), budgetEvents)
	}
	if !strings.Contains(budgetEvents[0].Summary, "$2.1200") || !strings.Contains(budgetEvents[0].Summary, "$1.5000") {
		t.Fatalf("budget_exceeded summary missing exact spend/cap: %q", budgetEvents[0].Summary)
	}

	// 5. Resume and raise cost cap while lowering token cap via PUT -> immediate auto-pause on tokens_exceeded.
	_ = m.SetTaskPaused(task.ID, false)
	s.engine.Resume(task)
	putReq2 := httptest.NewRequest(http.MethodPut, "/api/tasks/"+task.ID+"/budget",
		strings.NewReader(`{"max_cost_usd":10.00,"max_total_tokens":400000}`))
	putReq2.SetPathValue("id", task.ID)
	putRec2 := httptest.NewRecorder()
	s.updateTaskBudget(putRec2, putReq2)
	if putRec2.Code != http.StatusOK {
		t.Fatalf("PUT #2 status=%d body=%s", putRec2.Code, putRec2.Body)
	}
	if !s.engine.IsPaused(task.ID) {
		t.Fatal("expected immediate auto-pause when lowering token cap below current usage")
	}

	// 6. Reject invalid negative ceiling with 400.
	badReq := httptest.NewRequest(http.MethodPut, "/api/tasks/"+task.ID+"/budget",
		strings.NewReader(`{"max_cost_usd":-5}`))
	badReq.SetPathValue("id", task.ID)
	badRec := httptest.NewRecorder()
	s.updateTaskBudget(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on negative max_cost_usd, got %d", badRec.Code)
	}
}

func TestBudgetRoutesDirectRegistrationAndFormatting(t *testing.T) {
	s := &Server{m: &Manager{tasks: map[string]*Task{}}, engine: NewEngine(nil)}
	mux := http.NewServeMux()
	s.registerBudgetRoutes(mux)

	req := httptest.NewRequest(http.MethodGet, "/api/tasks/999/budget", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("without pg expected 503, got %d", rec.Code)
	}

	summary, detail, meta := formatBudgetExceededEvent(&db.TaskBudgetUsage{
		SpendUSD:       2.5,
		MaxCostUSD:     1.0,
		TotalTokens:    120_000,
		MaxTotalTokens: 100_000,
		CostExceeded:   true,
		TokensExceeded: true,
	})
	if !strings.Contains(summary, "$2.5000") || !strings.Contains(summary, "120000") {
		t.Fatalf("unexpected summary: %q", summary)
	}
	if !strings.Contains(detail, "spend_usd=2.500000") || len(meta) == 0 {
		t.Fatalf("unexpected detail/meta: %q %s", detail, meta)
	}
}
