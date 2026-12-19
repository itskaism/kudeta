// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
)

func requireOMPPG(t *testing.T) {
	t.Helper()
	if os.Getenv("KUDETA_PG_DSN") == "" {
		t.Skip("KUDETA_PG_DSN unset")
	}
}

func TestOMPSessions_UnifiedIndexSortingScopeQuestionsAndIsolation(t *testing.T) {
	requireOMPPG(t)
	m, s := newTestServer(t)
	s.engine = NewEngine(m)

	taskAlice, err := m.CreateTask("Alice scoped task", "verify scope", nil, 0, 0)
	if err != nil {
		t.Fatalf("CreateTask(alice): %v", err)
	}
	taskAlice.CreatedBy = "alice"
	t.Cleanup(func() { _, _ = m.DeleteTask(taskAlice.ID, DeleteTaskOptions{}) })

	taskBob, err := m.CreateTask("Bob pinned task", "verify isolation", nil, 0, 0)
	if err != nil {
		t.Fatalf("CreateTask(bob): %v", err)
	}
	taskBob.CreatedBy = "bob"
	taskBob.PinnedAt = time.Now().Unix()
	t.Cleanup(func() { _, _ = m.DeleteTask(taskBob.ID, DeleteTaskOptions{}) })

	// Configure authorized scope only on taskAlice.
	if err := m.PG().SetTaskScope(taskAlice.ExpID, "allow example.com", "digest-1", ""); err != nil {
		t.Fatalf("SetTaskScope: %v", err)
	}

	// Add one pending operator question for taskAlice.
	aliceTaskNum, err := strconv.ParseInt(taskAlice.ID, 10, 64)
	if err != nil {
		t.Fatalf("parse taskAlice ID: %v", err)
	}
	qID := fmt.Sprintf("omp-q-%d", time.Now().UnixNano())
	err = m.PG().CreateOperatorQuestion(context.Background(), &db.OperatorQuestion{
		ID:           qID,
		TaskID:       aliceTaskNum,
		RunID:        "run-omp-test",
		WorkspaceKey: "task-" + taskAlice.ID,
		AgentKey:     "worker",
		ToolUseID:    "toolu-" + qID,
		Request: db.OperatorQuestionSpec{
			Question: "Confirm target path",
			Options: []db.OperatorOption{
				{ID: "yes", Label: "Proceed"},
				{ID: "no", Label: "Stop"},
			},
		},
		State:     "pending",
		ExpiresAt: time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateOperatorQuestion: %v", err)
	}
	t.Cleanup(func() { _, _ = m.PG().Exec(`DELETE FROM operator_questions WHERE id=$1`, qID) })

	// Create one pinned conversation and one unpinned conversation.
	convPinned, err := m.PG().CreateConversation("auto", "Pinned OMP chat", nil)
	if err != nil {
		t.Fatalf("CreateConversation(pinned): %v", err)
	}
	if _, err := m.PG().Exec(`UPDATE conversations SET pinned_at=NOW() WHERE id=$1`, convPinned.ID); err != nil {
		t.Fatalf("pin conversation: %v", err)
	}
	t.Cleanup(func() { _, _ = m.PG().Exec(`DELETE FROM conversations WHERE id=$1`, convPinned.ID) })

	convUnpinned, err := m.PG().CreateConversation("auto", "Unpinned OMP chat", nil)
	if err != nil {
		t.Fatalf("CreateConversation(unpinned): %v", err)
	}
	t.Cleanup(func() { _, _ = m.PG().Exec(`DELETE FROM conversations WHERE id=$1`, convUnpinned.ID) })

	fetchSessions := func(identity *authIdentity) []UnifiedSessionItem {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/sessions", nil)
		req = withOperator(req, identity)
		rec := httptest.NewRecorder()
		s.listUnifiedSessions(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/sessions = %d %s", rec.Code, rec.Body.String())
		}
		var payload struct {
			Sessions []UnifiedSessionItem `json:"sessions"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode sessions: %v", err)
		}
		return payload.Sessions
	}

	// Admin sees both tasks and both conversations, with pinned items sorted first.
	adminSessions := fetchSessions(&authIdentity{Operator: db.Operator{Username: "admin"}, Role: db.RoleAdmin})
	byKey := map[string]UnifiedSessionItem{}
	sawUnpinned := false
	for _, item := range adminSessions {
		byKey[item.Key] = item
		if !item.Pinned {
			sawUnpinned = true
		} else if sawUnpinned {
			t.Fatalf("pinned item %q appeared after an unpinned item", item.Key)
		}
	}

	aliceKey := "task:" + taskAlice.ID
	bobKey := "task:" + taskBob.ID
	convPinnedKey := fmt.Sprintf("conversation:%d", convPinned.ID)
	convUnpinnedKey := fmt.Sprintf("conversation:%d", convUnpinned.ID)

	for _, wantKey := range []string{aliceKey, bobKey, convPinnedKey, convUnpinnedKey} {
		if _, ok := byKey[wantKey]; !ok {
			t.Fatalf("admin sessions missing %q", wantKey)
		}
	}

	aliceItem := byKey[aliceKey]
	if aliceItem.AuthorizedScopeConfigured == nil || !*aliceItem.AuthorizedScopeConfigured {
		t.Fatalf("taskAlice authorized_scope_configured = %v, want true", aliceItem.AuthorizedScopeConfigured)
	}
	if aliceItem.PendingQuestions != 1 {
		t.Fatalf("taskAlice pending_questions = %d, want 1", aliceItem.PendingQuestions)
	}

	bobItem := byKey[bobKey]
	if bobItem.AuthorizedScopeConfigured == nil || *bobItem.AuthorizedScopeConfigured {
		t.Fatalf("taskBob authorized_scope_configured = %v, want false", bobItem.AuthorizedScopeConfigured)
	}
	if !bobItem.Pinned {
		t.Fatalf("taskBob pinned = false, want true")
	}
	if !byKey[convPinnedKey].Pinned || byKey[convUnpinnedKey].Pinned {
		t.Fatalf("conversation pin flags mismatch: pinned=%v unpinned=%v", byKey[convPinnedKey].Pinned, byKey[convUnpinnedKey].Pinned)
	}

	// Non-admin operator "alice" sees her own task but NOT Bob's task.
	aliceSessions := fetchSessions(&authIdentity{Operator: db.Operator{Username: "alice"}, Role: db.RoleOperator})
	aliceKeys := map[string]bool{}
	for _, item := range aliceSessions {
		aliceKeys[item.Key] = true
	}
	if !aliceKeys[aliceKey] {
		t.Fatalf("operator alice missing own task %q", aliceKey)
	}
	if aliceKeys[bobKey] {
		t.Fatalf("operator alice leaked Bob's task %q", bobKey)
	}
}

func TestOMPSessions_TaskRuntimeMessagesPagination(t *testing.T) {
	requireOMPPG(t)
	m, s := newTestServer(t)
	s.engine = NewEngine(m)

	task, err := m.CreateTask("IRC timeline", "test task-wide messages", nil, 0, 0)
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })

	if _, err := task.Store.EnsureRuntimeMainAgent(); err != nil {
		t.Fatalf("EnsureRuntimeMainAgent: %v", err)
	}
	mainAg, err := task.Store.ClaimRuntimeMainAgent("mainagent:timeline")
	if err != nil {
		t.Fatalf("ClaimRuntimeMainAgent: %v", err)
	}
	if _, err := task.Store.EnsureRuntimeCoordinator(); err != nil {
		t.Fatalf("EnsureRuntimeCoordinator: %v", err)
	}
	coordAg, err := task.Store.ClaimRuntimeCoordinator("planner:timeline")
	if err != nil {
		t.Fatalf("ClaimRuntimeCoordinator: %v", err)
	}
	workerAg, _, err := task.Store.SpawnRuntimeAgent(
		db.RuntimeActor{AgentID: coordAg.ID, Generation: coordAg.Generation},
		db.SpawnRuntimeAgentInput{ClientID: "spawn-timeline-w1", Name: "recon-1", Brief: "Check ports", ParentID: coordAg.ID},
	)
	if err != nil {
		t.Fatalf("SpawnRuntimeAgent: %v", err)
	}

	// Send 3 messages across different agents in chronological order.
	if _, _, err := task.Store.SendRuntimeMessage(
		db.RuntimeActor{AgentID: mainAg.ID, Generation: mainAg.Generation},
		coordAg.ID, "tl-1", "m1: main to coord", 0, false,
	); err != nil {
		t.Fatalf("send m1: %v", err)
	}
	if _, _, err := task.Store.SendRuntimeMessage(
		db.RuntimeActor{AgentID: coordAg.ID, Generation: coordAg.Generation},
		workerAg.ID, "tl-2", "m2: coord to worker", 0, false,
	); err != nil {
		t.Fatalf("send m2: %v", err)
	}
	if _, _, err := task.Store.SendRuntimeMessage(
		db.RuntimeActor{Operator: "admin"},
		mainAg.ID, "tl-3", "m3: operator to main", 0, false,
	); err != nil {
		t.Fatalf("send m3: %v", err)
	}

	fetchPage := func(after int64, limit int) ([]db.RuntimeMessage, int64) {
		t.Helper()
		url := fmt.Sprintf("/api/tasks/%s/messages?after=%d&limit=%d", task.ID, after, limit)
		req := httptest.NewRequest(http.MethodGet, url, nil)
		req.SetPathValue("id", task.ID)
		req = withOperator(req, &authIdentity{Operator: db.Operator{Username: "admin"}, Role: db.RoleAdmin})
		rec := httptest.NewRecorder()
		s.listTaskRuntimeMessages(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", url, rec.Code, rec.Body.String())
		}
		var payload struct {
			Messages  []db.RuntimeMessage `json:"messages"`
			NextAfter int64               `json:"next_after"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode messages: %v", err)
		}
		return payload.Messages, payload.NextAfter
	}

	page1, next1 := fetchPage(0, 2)
	if len(page1) != 2 {
		t.Fatalf("page1 len = %d, want 2", len(page1))
	}
	if !(page1[0].ID < page1[1].ID) || next1 != page1[1].ID {
		t.Fatalf("page1 order/cursor mismatch: ids=(%d,%d) next_after=%d", page1[0].ID, page1[1].ID, next1)
	}

	page2, next2 := fetchPage(next1, 2)
	if len(page2) != 1 {
		t.Fatalf("page2 len = %d, want 1", len(page2))
	}
	if page2[0].ID <= next1 || next2 != page2[0].ID {
		t.Fatalf("page2 order/cursor mismatch: id=%d prev_next=%d next_after=%d", page2[0].ID, next1, next2)
	}

	gotBodies := []string{page1[0].Body, page1[1].Body, page2[0].Body}
	wantBodies := []string{"m1: main to coord", "m2: coord to worker", "m3: operator to main"}
	for i := range wantBodies {
		if gotBodies[i] != wantBodies[i] {
			t.Fatalf("message[%d] body = %q, want %q", i, gotBodies[i], wantBodies[i])
		}
	}
}

func TestOMPEngine_ShouldLogClaimLimitRateLimiting(t *testing.T) {
	e := NewEngine(nil)

	if !e.shouldLogClaimLimit("task-1", 10) {
		t.Fatal("first claim limit log should be allowed")
	}
	if e.shouldLogClaimLimit("task-1", 10) {
		t.Fatal("immediate duplicate claim limit log for same (task, intent) should be suppressed")
	}
	if !e.shouldLogClaimLimit("task-1", 11) {
		t.Fatal("distinct intent on same task should be allowed")
	}
	if !e.shouldLogClaimLimit("task-2", 10) {
		t.Fatal("same intent on distinct task should be allowed")
	}

	// Simulate elapsed >30s window for (task-1, 10) and verify logging resumes.
	e.claimLimitMu.Lock()
	e.claimLimitLog["task-1:10"] = time.Now().Add(-31 * time.Second)
	e.claimLimitMu.Unlock()

	if !e.shouldLogClaimLimit("task-1", 10) {
		t.Fatal("claim limit log should be allowed again after 30s window")
	}
}
