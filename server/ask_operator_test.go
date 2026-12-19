// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/intercept"
)

func startOperatorQuestion(t *testing.T, s *Server, ctx context.Context, info agent.RunInfo, call string, input string) <-chan actool.Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	t.Cleanup(cancel)
	result := make(chan actool.Result, 1)
	go func() {
		value, err := s.toolAskOperator().Call(agent.WithRunInfo(ctx, info), json.RawMessage(input), &actool.ToolContext{ToolUseID: call, WorkingDir: s.m.dir})
		if err != nil {
			value = actool.Errorf(err.Error())
		}
		result <- value
	}()
	return result
}

func awaitOperatorQuestion(t *testing.T, pg *db.DB, taskID, convID int64, call string) *db.OperatorQuestion {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rows, err := pg.ListOperatorQuestions(context.Background(), taskID, convID)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range rows {
			if q.ToolUseID == call {
				return q
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("question was not persisted")
	return nil
}

func operatorAnswerRequest(s *Server, owner string, id int64, q *db.OperatorQuestion, body string) *httptest.ResponseRecorder {
	path := "/api/" + owner + "/" + strconv.FormatInt(id, 10) + "/operator-questions/" + q.ID + "/answer"
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.SetPathValue("id", strconv.FormatInt(id, 10))
	r.SetPathValue("questionID", q.ID)
	r = withOperator(r, &authIdentity{Operator: db.Operator{Username: "fixture-operator"}, Role: db.RoleAdmin})
	w := httptest.NewRecorder()
	s.answerOperatorQuestion(w, r)
	return w
}

func TestOperatorQuestionReturnsSelectionsAndNoteToOriginatingRun(t *testing.T) {
	m, s := newTestServer(t)
	task, err := m.CreateTask("operator decision", "fixture", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID) })
	id := taskNum(t, task.ID)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := startOperatorQuestion(t, s, ctx, agent.RunInfo{RunID: "decision-run", AgentKey: "worker", TaskID: id}, "decision-call", `{"question":"Choose the fixture operation","options":[{"id":"read","label":"Read only"},{"id":"write","label":"Write fixture"}],"recommended":"read"}`)
	q := awaitOperatorQuestion(t, m.pg, id, 0, "decision-call")
	for _, body := range []string{
		`{"run_id":"old-run","choices":["read"]}`,
		`{"run_id":"decision-run","choices":["not-an-option"]}`,
		`{"run_id":"decision-run","choices":["read","write"]}`,
	} {
		w := operatorAnswerRequest(s, "tasks", id, q, body)
		if w.Code != 400 && w.Code != 409 {
			t.Fatalf("invalid answer accepted: %d %s", w.Code, w.Body)
		}
	}
	select {
	case got := <-result:
		t.Fatalf("invalid answers resumed run: %s", got.Flatten())
	default:
	}
	body := `{"run_id":"decision-run","choices":["read"],"note":"Keep fixture untouched."}`
	if w := operatorAnswerRequest(s, "tasks", id, q, body); w.Code != 200 {
		t.Fatalf("answer = %d %s", w.Code, w.Body)
	}
	select {
	case got := <-result:
		if got.IsError {
			t.Fatal(got.Flatten())
		}
		var delivered struct {
			RunID        string            `json:"run_id"`
			Answer       db.OperatorAnswer `json:"answer"`
			ScopeChanged bool              `json:"scope_changed"`
			ToolApproval bool              `json:"tool_approval_granted"`
		}
		if err := json.Unmarshal([]byte(got.Flatten()), &delivered); err != nil {
			t.Fatal(err)
		}
		if delivered.RunID != "decision-run" || len(delivered.Answer.Choices) != 1 || delivered.Answer.Choices[0] != "read" || delivered.Answer.Note != "Keep fixture untouched." || delivered.ScopeChanged || delivered.ToolApproval {
			t.Fatalf("wrong delivery: %+v", delivered)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("saved answer did not resume blocked tool")
	}
	stored, err := m.pg.GetOperatorQuestion(context.Background(), q.ID, id, 0)
	if err != nil || stored.State != "delivered" || stored.DeliveredAt == nil {
		t.Fatalf("delivery not persisted: %+v %v", stored, err)
	}
	if w := operatorAnswerRequest(s, "tasks", id, q, body); w.Code != 409 {
		t.Fatalf("duplicate answer = %d", w.Code)
	}
}

func TestOperatorQuestionReconcileAfterDelivery(t *testing.T) {
	m, s := newTestServer(t)
	conv, err := m.pg.CreateConversation("auto", "stale question list", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM conversations WHERE id=$1`, conv.ID) })
	ctx := intercept.WithConvID(t.Context(), conv.ID)
	result := startOperatorQuestion(t, s, ctx, agent.RunInfo{RunID: "reconcile", AgentKey: "auto", SessionID: "conv-" + strconv.FormatInt(conv.ID, 10)}, "reconcile-call", `{"question":"Which fixture?"}`)
	stale := awaitOperatorQuestion(t, m.pg, 0, conv.ID, "reconcile-call")
	if stale.State != "pending" {
		t.Fatalf("unexpected initial state: %s", stale.State)
	}
	if w := operatorAnswerRequest(s, "conversations", conv.ID, stale, `{"run_id":"reconcile","note":"use the first"}`); w.Code != 200 {
		t.Fatalf("answer = %d %s", w.Code, w.Body)
	}
	if got := <-result; got.IsError {
		t.Fatal(got.Flatten())
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.reconcileOperatorQuestion(cancelled, stale); err == nil || stale.State != "pending" {
		t.Fatal("failed transition was reported as successful")
	}
	if err := s.reconcileOperatorQuestion(ctx, stale); err != nil {
		t.Fatal(err)
	}
	if stale.State != "delivered" || stale.DeliveredAt == nil || stale.Answer == nil || stale.Answer.Note != "use the first" {
		t.Fatalf("stale list replaced the canonical answer: %+v", stale)
	}
}

func TestOperatorQuestionConversationDeclineAndIsolation(t *testing.T) {
	m, s := newTestServer(t)
	conv, err := m.pg.CreateConversation("auto", "question fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := m.pg.CreateConversation("auto", "other fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM conversations WHERE id IN ($1,$2)`, conv.ID, other.ID) })
	ctx := intercept.WithConvID(context.Background(), conv.ID)
	result := startOperatorQuestion(t, s, ctx, agent.RunInfo{RunID: "chat-question", AgentKey: "auto", SessionID: "conv-" + strconv.FormatInt(conv.ID, 10)}, "chat-call", `{"question":"Proceed with the fixture?"}`)
	q := awaitOperatorQuestion(t, m.pg, 0, conv.ID, "chat-call")
	body := `{"run_id":"chat-question","decline":true,"note":"Do not perform this step."}`
	if w := operatorAnswerRequest(s, "conversations", other.ID, q, body); w.Code != 404 {
		t.Fatalf("foreign conversation = %d", w.Code)
	}
	if w := operatorAnswerRequest(s, "conversations", conv.ID, q, body); w.Code != 200 {
		t.Fatalf("decline = %d %s", w.Code, w.Body)
	}
	select {
	case got := <-result:
		if !got.IsError || !strings.Contains(got.Flatten(), "Do not perform this step.") {
			t.Fatalf("decline lost: %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("decline left tool blocked")
	}
}

func TestOperatorQuestionCancellationTimeoutAndInterruptedRun(t *testing.T) {
	m, s := newTestServer(t)
	task, err := m.CreateTask("question lifecycle", "fixture", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	id := taskNum(t, task.ID)
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, id) })
	for _, state := range []string{"cancelled", "timed_out"} {
		t.Run(state, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			if state == "timed_out" {
				ctx, cancel = context.WithTimeout(context.Background(), 300*time.Millisecond)
			}
			defer cancel()
			result := startOperatorQuestion(t, s, ctx, agent.RunInfo{RunID: state, AgentKey: "mainagent", TaskID: id}, state, `{"question":"Continue?"}`)
			q := awaitOperatorQuestion(t, m.pg, id, 0, state)
			if state == "cancelled" {
				cancel()
			}
			select {
			case got := <-result:
				if !got.IsError {
					t.Fatal("aborted request returned success")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("request did not end")
			}
			stored, err := m.pg.GetOperatorQuestion(context.Background(), q.ID, id, 0)
			if err != nil || stored.State != state || stored.DeliveredAt != nil {
				t.Fatalf("state=%+v error=%v", stored, err)
			}
			if w := operatorAnswerRequest(s, "tasks", id, q, `{"run_id":"`+state+`","note":"late"}`); w.Code != 409 {
				t.Fatalf("late answer accepted: %d", w.Code)
			}
		})
	}
	q := &db.OperatorQuestion{ID: "interrupted-" + task.ID, TaskID: id, RunID: "ended-process", AgentKey: "worker", ToolUseID: "orphan-call", Request: db.OperatorQuestionSpec{Question: "Old request"}, ExpiresAt: time.Now().Add(time.Hour)}
	if err := m.pg.CreateOperatorQuestion(context.Background(), q); err != nil {
		t.Fatal(err)
	}
	if w := operatorAnswerRequest(s, "tasks", id, q, `{"run_id":"ended-process","note":"late"}`); w.Code != 409 {
		t.Fatalf("orphan answer accepted: %d", w.Code)
	}
	stored, err := m.pg.GetOperatorQuestion(context.Background(), q.ID, id, 0)
	if err != nil || stored.State != "interrupted" {
		t.Fatalf("orphan state=%+v %v", stored, err)
	}
}

func TestOperatorQuestionRejectsSupersededAgentGeneration(t *testing.T) {
	m, s := newTestServer(t)
	task, err := m.CreateTask("generation question", "fixture", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	id := taskNum(t, task.ID)
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, id) })
	if _, err := task.Store.EnsureRuntimeCoordinator(); err != nil {
		t.Fatal(err)
	}
	actor, err := task.Store.ClaimRuntimeCoordinator("question-fixture")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := startOperatorQuestion(t, s, ctx, agent.RunInfo{RunID: "generation-run", AgentKey: "planner", TaskID: id, AgentID: actor.ID, AgentGeneration: actor.Generation}, "generation-call", `{"question":"Proceed?"}`)
	q := awaitOperatorQuestion(t, m.pg, id, 0, "generation-call")
	if _, err := task.Store.ClaimRuntimeCoordinator("question-fixture"); err != nil {
		t.Fatal(err)
	}
	if w := operatorAnswerRequest(s, "tasks", id, q, `{"run_id":"generation-run","note":"obsolete answer"}`); w.Code != 409 {
		t.Fatalf("superseded answer = %d %s", w.Code, w.Body)
	}
	select {
	case got := <-result:
		t.Fatalf("old generation received answer: %s", got.Flatten())
	default:
	}
	cancel()
	<-result
}

func TestOperatorQuestionRoutesEnforceTaskOwner(t *testing.T) {
	rig := newRBACRig(t)
	_, ownToken := rig.createOperator(authzName(t, "question-owner"), "operator")
	_, otherToken := rig.createOperator(authzName(t, "question-other"), "operator")
	id := rig.createTaskAs(ownToken, "owned question", nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := startOperatorQuestion(t, rig.s, ctx, agent.RunInfo{RunID: "owned-run", AgentKey: "worker", TaskID: taskNum(t, id)}, "owned-call", `{"question":"Supply a fixture note"}`)
	q := awaitOperatorQuestion(t, rig.s.m.pg, taskNum(t, id), 0, "owned-call")
	base := "/api/tasks/" + id + "/operator-questions"
	for _, token := range []string{"", otherToken} {
		code, _ := rig.do("GET", base, token, nil)
		if code != 401 && code != 403 {
			t.Fatalf("foreign list = %d", code)
		}
		code, _ = rig.do("POST", base+"/"+q.ID+"/answer", token, map[string]any{"run_id": q.RunID, "note": "foreign"})
		if code != 401 && code != 403 {
			t.Fatalf("foreign answer = %d", code)
		}
	}
	if code, body := rig.do("GET", base, ownToken, nil); code != 200 {
		t.Fatalf("owner list = %d %v", code, body)
	}
	if code, body := rig.do("POST", base+"/"+q.ID+"/answer", ownToken, map[string]any{"run_id": q.RunID, "note": "owned answer"}); code != 200 {
		t.Fatalf("owner answer = %d %v", code, body)
	}
	if got := <-result; got.IsError || !strings.Contains(got.Flatten(), "owned answer") {
		t.Fatalf("owner did not resume run: %s", got.Flatten())
	}
}

func TestOperatorScreenshotRejectsFIFO(t *testing.T) {
	work := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(work, "pipe.png"), 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := readOperatorImage(work, "pipe.png")
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("accepted a FIFO as a screenshot")
		}
	case <-time.After(time.Second):
		t.Fatal("screenshot open waited for a FIFO writer")
	}
}

func TestOperatorScreenshotWorkspaceAndBytes(t *testing.T) {
	work := t.TempDir()
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewNRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "shot.png"), encoded.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	got, mime, err := readOperatorImage(work, "shot.png")
	if err != nil || mime != "image/png" || !bytes.Equal(got, encoded.Bytes()) {
		t.Fatalf("valid screenshot changed: %s %v", mime, err)
	}
	outside := filepath.Join(t.TempDir(), "other.png")
	if err := os.WriteFile(outside, encoded.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(work, "escape.png")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "fake.png"), []byte("<script>not an image</script>"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{outside, "escape.png", "fake.png", "missing.png", work} {
		if _, _, err := readOperatorImage(work, path); err == nil {
			t.Fatalf("unsafe screenshot accepted: %s", path)
		}
	}
}
