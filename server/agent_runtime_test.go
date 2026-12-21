// SPDX-License-Identifier: AGPL-3.0-or-later
// Durable agent route validation, idempotency and pause semantics.

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
)

func runtimeCall(s *Server, method, taskID, agentID, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/", strings.NewReader(body))
	req.SetPathValue("id", taskID)
	req.SetPathValue("agentID", agentID)
	rec := httptest.NewRecorder()
	if method == http.MethodPost && agentID != "" {
		s.sendRuntimeAgentMessage(rec, req)
	} else if method == http.MethodPost {
		s.spawnRuntimeAgent(rec, req)
	} else if agentID != "" {
		s.listRuntimeAgentMessages(rec, req)
	} else {
		s.listRuntimeAgents(rec, req)
	}
	return rec
}

func TestRuntimeAgentName(t *testing.T) {
	for _, name := range []string{"a", "auth-bypass", "Worker-12", "a.b_c"} {
		if !runtimeAgentName.MatchString(name) {
			t.Errorf("%q rejected", name)
		}
	}
	for _, name := range []string{"", "-lead", "has space", "work#1", strings.Repeat("x", 65)} {
		if runtimeAgentName.MatchString(name) {
			t.Errorf("%q accepted", name)
		}
	}
}

func TestSpawnRuntimeAgentValidation(t *testing.T) {
	s := &Server{m: &Manager{tasks: map[string]*Task{}}, engine: NewEngine(nil)}
	if rec := runtimeCall(s, http.MethodPost, "missing", "", `{}`); rec.Code != http.StatusNotFound {
		t.Fatalf("missing task = %d", rec.Code)
	}
	s.m.tasks["t1"] = &Task{ID: "t1"}
	for _, tc := range []string{
		`{"client_id":"c","name":"","brief":"b"}`,
		`{"client_id":"c","name":"bad name","brief":"b"}`,
		`{"client_id":"c","name":"n","brief":" "}`,
		`{"client_id":"bad id","name":"n","brief":"b"}`,
	} {
		if rec := runtimeCall(s, http.MethodPost, "t1", "", tc); rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d (%s)", tc, rec.Code, rec.Body)
		}
	}
}

// TestRuntimeAgentMailboxRoute exercises the consumer-visible contract: roster
// includes the Coordinator, spawn is idempotent, messages replay identically,
// and a paused recipient needs an explicit resume.
func TestRuntimeAgentMailboxRoute(t *testing.T) {
	m, s := newTestServer(t)
	s.engine = NewEngine(m)
	task, err := m.CreateTask("Agent mailbox", "coordinate", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := m.DeleteTask(task.ID, DeleteTaskOptions{}); err != nil {
			t.Logf("delete task: %v", err)
		}
	})
	coord, err := task.Store.EnsureRuntimeCoordinator()
	if err != nil {
		t.Fatal(err)
	}
	spawnBody := `{"client_id":"spawn-1","name":"mailbox-child","brief":"do one thing","tool_names":["Bash"]}`
	rec := runtimeCall(s, http.MethodPost, task.ID, "", spawnBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("spawn = %d %s", rec.Code, rec.Body)
	}
	var spawned struct {
		Agent   db.RuntimeAgent `json:"agent"`
		Created bool            `json:"created"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &spawned); err != nil {
		t.Fatal(err)
	}
	if !spawned.Created || spawned.Agent.ID == 0 {
		t.Fatalf("spawn response: %+v", spawned)
	}
	if rec := runtimeCall(s, http.MethodPost, task.ID, "", spawnBody); rec.Code != http.StatusOK {
		t.Fatalf("spawn replay = %d %s", rec.Code, rec.Body)
	}

	roster := runtimeCall(s, http.MethodGet, task.ID, "", "")
	if roster.Code != http.StatusOK {
		t.Fatalf("roster = %d %s", roster.Code, roster.Body)
	}
	var body struct {
		Agents []map[string]any `json:"agents"`
		Limits db.RuntimeLimits `json:"limits"`
		Tools  []string         `json:"spawn_tools"`
	}
	if err := json.Unmarshal(roster.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Limits.MaxConcurrentWorkers != 4 || len(body.Agents) != 2 || len(body.Tools) == 0 {
		t.Fatalf("roster body: %+v", body)
	}
	if body.Agents[0]["id"] == nil || body.Agents[0]["message_summary"] == nil {
		t.Fatalf("roster entry lacks coordinator/summary: %+v", body.Agents[0])
	}
	_ = coord

	msgBody := fmt.Sprintf(`{"client_id":"m1","body":"hello child","reply_to_id":0}`)
	first := runtimeCall(s, http.MethodPost, task.ID, fmt.Sprint(spawned.Agent.ID), msgBody)
	if first.Code != http.StatusCreated {
		t.Fatalf("send = %d %s", first.Code, first.Body)
	}
	var sent struct {
		Message db.RuntimeMessage `json:"message"`
		Created bool              `json:"created"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &sent); err != nil {
		t.Fatal(err)
	}
	replay := runtimeCall(s, http.MethodPost, task.ID, fmt.Sprint(spawned.Agent.ID), msgBody)
	if replay.Code != http.StatusOK {
		t.Fatalf("replay = %d %s", replay.Code, replay.Body)
	}
	var replayed struct {
		Message db.RuntimeMessage `json:"message"`
		Created bool              `json:"created"`
	}
	_ = json.Unmarshal(replay.Body.Bytes(), &replayed)
	if replayed.Created || replayed.Message.ID != sent.Message.ID {
		t.Fatalf("replay changed row: %+v vs %+v", replayed, sent)
	}

	inbox := runtimeCall(s, http.MethodGet, task.ID, fmt.Sprint(spawned.Agent.ID), "")
	if inbox.Code != http.StatusOK || !strings.Contains(inbox.Body.String(), `"state":"queued"`) {
		t.Fatalf("inbox = %d %s", inbox.Code, inbox.Body)
	}

	// Claiming runs the identity; recovery pauses it, then resume is required.
	claim, err := task.Store.ClaimIntent(spawned.Agent.IntentID, "test")
	if err != nil || claim == nil {
		t.Fatalf("claim: %v", err)
	}
	if err := task.Store.RecoverRuntimeAgents(); err != nil {
		t.Fatal(err)
	}
	paused := runtimeCall(s, http.MethodPost, task.ID, fmt.Sprint(spawned.Agent.ID), `{"client_id":"m2","body":"again"}`)
	if paused.Code != http.StatusConflict || !strings.Contains(paused.Body.String(), "resume") {
		t.Fatalf("paused send = %d %s", paused.Code, paused.Body)
	}
	resumed := runtimeCall(s, http.MethodPost, task.ID, fmt.Sprint(spawned.Agent.ID), `{"client_id":"m2","body":"again","resume":true}`)
	if resumed.Code != http.StatusCreated {
		t.Fatalf("resumed send = %d %s", resumed.Code, resumed.Body)
	}

	other, err := m.CreateTask("Other agent task", "other", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(other.ID, DeleteTaskOptions{}) })
	if rec := runtimeCall(s, http.MethodGet, other.ID, fmt.Sprint(spawned.Agent.ID), ""); rec.Code != http.StatusNotFound {
		t.Fatalf("cross-task agent = %d %s", rec.Code, rec.Body)
	}
}

func TestRuntimeMessageEscapedUTF8Boundary(t *testing.T) {
	m, s := newTestServer(t)
	s.engine = NewEngine(m)
	task, err := m.CreateTask("Unicode mailbox", "Boundary probe", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })
	if _, err := task.Store.EnsureRuntimeCoordinator(); err != nil {
		t.Fatal(err)
	}
	child, _, err := task.Store.SpawnRuntimeAgent(db.RuntimeActor{Operator: "operator"}, db.SpawnRuntimeAgentInput{
		ClientID: "unicode-child", Name: "UnicodeProbe", Brief: "Do not execute", MaxTurns: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name  string
		runes int
		code  int
	}{
		{"boundary", 4096, http.StatusCreated},
		{"over-boundary", 4097, http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			wire := `{"client_id":"` + test.name + `","body":"` + strings.Repeat(`\u00e9`, test.runes) + `"}`
			rec := runtimeCall(s, http.MethodPost, task.ID, strconv.FormatInt(child.ID, 10), wire)
			if rec.Code != test.code {
				t.Fatalf("UTF-8 bytes=%d HTTP=%d want=%d %s", test.runes*2, rec.Code, test.code, rec.Body)
			}
		})
	}
	rec := runtimeCall(s, http.MethodGet, task.ID, strconv.FormatInt(child.ID, 10), "")
	var mailbox struct {
		Messages []db.RuntimeMessage `json:"messages"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &mailbox); err != nil || rec.Code != http.StatusOK || len(mailbox.Messages) != 1 || len(mailbox.Messages[0].Body) != 8192 {
		t.Fatalf("mailbox boundary persisted incorrectly: HTTP=%d err=%v", rec.Code, err)
	}
}

// TestRuntimeAgentDeliveryReceiptAndAck proves the launch mailbox is injected,
// acknowledged only by the terminal transition and answered with one receipt.
func TestRuntimeAgentDeliveryReceiptAndAck(t *testing.T) {
	m, s := newTestServer(t)
	s.engine = NewEngine(m)
	task, err := m.CreateTask("Agent delivery", "coordinate", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	t.Cleanup(func() {
		drainCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = s.waitTaskQuiescent(drainCtx, task.ID)
		_, _ = m.DeleteTask(task.ID, DeleteTaskOptions{})
	})
	coord, err := task.Store.EnsureRuntimeCoordinator()
	if err != nil {
		t.Fatal(err)
	}
	ag, _, err := task.Store.SpawnRuntimeAgent(db.RuntimeActor{Operator: "operator"}, db.SpawnRuntimeAgentInput{
		ParentID: coord.ID, ClientID: "delivery-spawn", Name: "delivery-child", Brief: "read the mailbox", MaxTurns: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := task.Store.SendRuntimeMessage(db.RuntimeActor{Operator: "operator"}, ag.ID, "delivery-msg", "injected body", 0, false); err != nil {
		t.Fatal(err)
	}
	requests := make(chan llm.CompletionRequest, 4)
	worker := agent.NewWorker(retestProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		requests <- req
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("child conclusion")}}, "end_turn", llm.Usage{}, nil
	}}, "test", m.dir, nil, 10000, 2)
	worker.SetNonStreaming(func() bool { return true })
	s.engine.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) { return nil, worker })
	s.engine.Run(ctx, task)

	select {
	case req := <-requests:
		blob, _ := json.Marshal(req.Messages)
		if !strings.Contains(string(blob), "injected body") {
			t.Fatalf("mailbox not injected: %s", blob)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("worker never ran")
	}
	drainCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if err := s.waitTaskQuiescent(drainCtx, task.ID); err != nil {
		t.Fatal(err)
	}

	msgs, err := task.Store.RuntimeMessages(db.RuntimeActor{AgentID: ag.ID, Operator: "operator"}, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	var injected *db.RuntimeMessage
	for i := range msgs {
		if msgs[i].ClientID == "delivery-msg" {
			injected = &msgs[i]
		}
	}
	if injected == nil || injected.State != "acknowledged" {
		t.Fatalf("message not acknowledged after completion: %+v", injected)
	}
	parentMsgs, err := task.Store.RuntimeMessages(db.RuntimeActor{AgentID: coord.ID, Operator: "operator"}, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	receipts := 0
	for _, m := range parentMsgs {
		if m.Kind == "result" && m.SenderID == ag.ID {
			receipts++
			if m.Body != "child conclusion" {
				t.Fatalf("receipt body = %q", m.Body)
			}
		}
	}
	if receipts != 1 {
		t.Fatalf("receipts = %d, want 1", receipts)
	}
}

// TestRuntimePreTurnFailureKeepsMailQueued proves a provider failure before the
// first model turn does not acknowledge the launch batch.
func TestRuntimePreTurnFailureKeepsMailQueued(t *testing.T) {
	m, s := newTestServer(t)
	s.engine = NewEngine(m)
	task, err := m.CreateTask("Pre-turn failure", "coordinate", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	t.Cleanup(func() {
		drainCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = s.waitTaskQuiescent(drainCtx, task.ID)
		_, _ = m.DeleteTask(task.ID, DeleteTaskOptions{})
	})
	coord, err := task.Store.EnsureRuntimeCoordinator()
	if err != nil {
		t.Fatal(err)
	}
	ag, _, err := task.Store.SpawnRuntimeAgent(db.RuntimeActor{Operator: "operator"}, db.SpawnRuntimeAgentInput{
		ParentID: coord.ID, ClientID: "pre-fail-spawn", Name: "pre-fail-child", Brief: "fail early", MaxTurns: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := task.Store.SendRuntimeMessage(db.RuntimeActor{Operator: "operator"}, ag.ID, "pre-fail-msg", "unconsumed", 0, false); err != nil {
		t.Fatal(err)
	}
	worker := agent.NewWorker(retestProvider{complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		return llm.Message{}, "", llm.Usage{}, errors.New("provider down")
	}}, "test", m.dir, nil, 10000, 1)
	worker.SetNonStreaming(func() bool { return true })
	s.engine.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) { return nil, worker })
	s.engine.Run(ctx, task)
	drainCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	if err := s.waitTaskQuiescent(drainCtx, task.ID); err != nil {
		t.Fatal(err)
	}
	msgs, err := task.Store.RuntimeMessages(db.RuntimeActor{AgentID: ag.ID, Operator: "operator"}, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range msgs {
		if msg.ClientID == "pre-fail-msg" && msg.State == "acknowledged" {
			t.Fatalf("message acked without a model turn: %+v", msg)
		}
	}
}

// TestRuntimeRecoveryPausesEngagement proves interrupted work parks the task
// instead of letting the planner manufacture replacements.
func TestRuntimeRecoveryPausesEngagement(t *testing.T) {
	m, s := newTestServer(t)
	s.engine = NewEngine(m)
	task, err := m.CreateTask("Recovery pause", "coordinate", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })
	coord, err := task.Store.EnsureRuntimeCoordinator()
	if err != nil {
		t.Fatal(err)
	}
	ag, _, err := task.Store.SpawnRuntimeAgent(db.RuntimeActor{Operator: "operator"}, db.SpawnRuntimeAgentInput{
		ParentID: coord.ID, ClientID: "recovery-spawn", Name: "recovery-child", Brief: "interrupted", MaxTurns: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.Store.ClaimIntent(ag.IntentID, "worker"); err != nil {
		t.Fatal(err)
	}
	s.recoverAgentRuntime(task)
	current, ok := m.Task(task.ID)
	if !ok || !current.lifecycleSnapshot().Paused {
		t.Fatal("recovery did not persist the conservative task pause")
	}
	recovered, err := task.Store.RuntimeAgentByID(ag.ID)
	if err != nil || recovered.State != "paused" {
		t.Fatalf("agent state after recovery = %+v (%v)", recovered, err)
	}
	node, err := task.Store.GetNode(ag.IntentID)
	if err != nil || node.State != "paused" {
		t.Fatalf("intent state after recovery = %+v (%v)", node, err)
	}
}

// TestRuntimeModelCanReplyToOperator proves recipient 0 with a reply id reaches
// the operator instead of being rejected by the tool.
func TestRuntimeModelCanReplyToOperator(t *testing.T) {
	m, _ := newTestServer(t)
	task, err := m.CreateTask("Operator reply", "coordinate", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })
	coord, err := task.Store.EnsureRuntimeCoordinator()
	if err != nil {
		t.Fatal(err)
	}
	ag, _, err := task.Store.SpawnRuntimeAgent(db.RuntimeActor{Operator: "operator"}, db.SpawnRuntimeAgentInput{
		ParentID: coord.ID, ClientID: "operator-reply-spawn", Name: "operator-reply", Brief: "answer", MaxTurns: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	question, _, err := task.Store.SendRuntimeMessage(db.RuntimeActor{Operator: "operator"}, ag.ID, "operator-question", "status?", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := task.Store.ClaimIntent(ag.IntentID, "worker")
	if err != nil || claim == nil {
		t.Fatal(err)
	}
	ctx := agent.WithRunInfo(context.Background(), agent.RunInfo{
		TaskID: 1, ExplorationID: task.ExpID, IntentID: ag.IntentID,
		AgentID: claim.Agent.ID, AgentGeneration: claim.Agent.Generation,
	})
	tsx := agent.NewToolSet(task.Store, ag.Name)
	raw, _ := json.Marshal(map[string]any{"recipient_id": 0, "reply_to_id": question.ID, "body": "done"})
	res, err := tsx.SendAgentMessageTool().Call(ctx, raw, nil)
	if err != nil || res.IsError {
		t.Fatalf("reply tool: %v %s", err, res.Flatten())
	}
	msgs, err := task.Store.RuntimeMessages(db.RuntimeActor{Operator: "operator"}, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, msg := range msgs {
		if msg.SenderID == ag.ID && msg.RecipientID == 0 && msg.ReplyToID == question.ID && msg.Body == "done" {
			found = true
		}
	}
	if !found {
		t.Fatalf("operator reply missing: %+v", msgs)
	}
}

// TestRuntimeAwaitPaginatesPastInbox proves a receipt beyond the first 200 rows
// is found by the monotonic cursor instead of timing out forever.
func TestRuntimeAwaitPaginatesPastInbox(t *testing.T) {
	m, _ := newTestServer(t)
	task, err := m.CreateTask("Await pagination", "coordinate", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })
	coord, err := task.Store.EnsureRuntimeCoordinator()
	if err != nil {
		t.Fatal(err)
	}
	child, _, err := task.Store.SpawnRuntimeAgent(db.RuntimeActor{Operator: "operator"}, db.SpawnRuntimeAgentInput{
		ParentID: coord.ID, ClientID: "paginate-spawn", Name: "paginate-child", Brief: "finish", MaxTurns: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := range db.DefaultRuntimeLimits().MaxAdmittedMessages {
		if _, _, err := task.Store.SendRuntimeMessage(db.RuntimeActor{Operator: "operator"}, coord.ID, fmt.Sprintf("fill-%d", i), "filler", 0, false); err != nil {
			t.Fatal(err)
		}
	}
	claim, err := task.Store.ClaimIntent(child.IntentID, "worker")
	if err != nil || claim == nil {
		t.Fatal(err)
	}
	if err := task.Store.CompleteRuntimeAgent(db.RuntimeActor{AgentID: claim.Agent.ID, Generation: claim.Agent.Generation}, "done", "finished", nil); err != nil {
		t.Fatal(err)
	}
	coordClaim, err := task.Store.ClaimRuntimeCoordinator("test")
	if err != nil {
		t.Fatal(err)
	}
	ctx := agent.WithRunInfo(context.Background(), agent.RunInfo{
		TaskID: 1, ExplorationID: task.ExpID, AgentID: coordClaim.ID, AgentGeneration: coordClaim.Generation,
	})
	tsx := agent.NewToolSet(task.Store, "Coordinator")
	raw, _ := json.Marshal(map[string]any{"agent_id": child.ID, "timeout_seconds": 10})
	res, err := tsx.AwaitAgentTool().Call(ctx, raw, nil)
	if err != nil || res.IsError {
		t.Fatalf("await: %v %s", err, res.Flatten())
	}
	var out struct {
		State string `json:"state"`
	}
	_ = json.Unmarshal([]byte(res.Flatten()), &out)
	if out.State != "done" {
		t.Fatalf("await state = %q (%s)", out.State, res.Flatten())
	}
}

// TestRuntimeAckReportsActual proves the ack tool does not claim ids that were
// never delivered.
func TestRuntimeAckReportsActual(t *testing.T) {
	m, _ := newTestServer(t)
	task, err := m.CreateTask("Ack report", "coordinate", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })
	coord, err := task.Store.EnsureRuntimeCoordinator()
	if err != nil {
		t.Fatal(err)
	}
	ag, _, err := task.Store.SpawnRuntimeAgent(db.RuntimeActor{Operator: "operator"}, db.SpawnRuntimeAgentInput{
		ParentID: coord.ID, ClientID: "ack-spawn", Name: "ack-child", Brief: "ack", MaxTurns: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	claim, err := task.Store.ClaimIntent(ag.IntentID, "worker")
	if err != nil || claim == nil {
		t.Fatal(err)
	}
	ctx := agent.WithRunInfo(context.Background(), agent.RunInfo{TaskID: 1, AgentID: claim.Agent.ID, AgentGeneration: claim.Agent.Generation})
	tsx := agent.NewToolSet(task.Store, ag.Name)
	raw, _ := json.Marshal(map[string]any{"ids": []int64{999999}})
	res, err := tsx.AckAgentMessagesTool().Call(ctx, raw, nil)
	if err != nil || res.IsError {
		t.Fatalf("ack: %v %s", err, res.Flatten())
	}
	var out struct {
		Acked   []int64 `json:"acknowledged"`
		Missing []int64 `json:"not_acknowledged"`
	}
	_ = json.Unmarshal([]byte(res.Flatten()), &out)
	if len(out.Acked) != 0 || len(out.Missing) != 1 {
		t.Fatalf("ack report = %s", res.Flatten())
	}
}

// TestRuntimeModelSpawnRejectsUnknownTool proves the model path shares the API
// catalogue instead of creating a child with silently missing tools.
func TestRuntimeModelSpawnRejectsUnknownTool(t *testing.T) {
	m, _ := newTestServer(t)
	task, err := m.CreateTask("Tool validation", "coordinate", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })
	coord, err := task.Store.EnsureRuntimeCoordinator()
	if err != nil {
		t.Fatal(err)
	}
	parent, _, err := task.Store.SpawnRuntimeAgent(db.RuntimeActor{Operator: "operator"}, db.SpawnRuntimeAgentInput{
		ParentID: coord.ID, ClientID: "tool-validation-parent", Name: "tool-parent", Brief: "spawn", MaxTurns: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	claim, err := task.Store.ClaimIntent(parent.IntentID, "worker")
	if err != nil || claim == nil {
		t.Fatal(err)
	}
	old := agent.RuntimeToolCatalogue
	agent.RuntimeToolCatalogue = func(context.Context) map[string]bool { return map[string]bool{"Bash": true} }
	defer func() { agent.RuntimeToolCatalogue = old }()
	ctx := agent.WithRunInfo(context.Background(), agent.RunInfo{TaskID: 1, AgentID: claim.Agent.ID, AgentGeneration: claim.Agent.Generation})
	tsx := agent.NewToolSet(task.Store, parent.Name)
	raw, _ := json.Marshal(map[string]any{"name": "bad-tool-child", "brief": "child", "tool_names": []string{"Bashh"}})
	res, err := tsx.SpawnAgentTool().Call(ctx, raw, nil)
	if err != nil || !res.IsError {
		t.Fatalf("unknown tool name accepted: %v %s", err, res.Flatten())
	}
	before, _ := task.Store.ListRuntimeAgents()
	if len(before) != 2 {
		t.Fatalf("rejected spawn created an agent: %d", len(before))
	}
	raw, _ = json.Marshal(map[string]any{"name": "good-tool-child", "brief": "child", "tool_names": []string{"Bash"}})
	res, err = tsx.SpawnAgentTool().Call(ctx, raw, nil)
	if err != nil || res.IsError {
		t.Fatalf("valid spawn: %v %s", err, res.Flatten())
	}
}

// TestRuntimeMentionFitsMessageBudget proves a real finding snapshot is bounded
// to the mailbox cap while the raw user text survives.
func TestRuntimeMentionFitsMessageBudget(t *testing.T) {
	m, s := newTestServer(t)
	s.engine = NewEngine(m)
	task, err := m.CreateTask("Mention budget", "coordinate", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })
	coord, err := task.Store.EnsureRuntimeCoordinator()
	if err != nil {
		t.Fatal(err)
	}
	ag, _, err := task.Store.SpawnRuntimeAgent(db.RuntimeActor{Operator: "operator"}, db.SpawnRuntimeAgentInput{
		ParentID: coord.ID, ClientID: "mention-budget-spawn", Name: "mention-budget", Brief: "read", MaxTurns: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	large := strings.Repeat("x", 12000)
	taskID, _ := strconv.ParseInt(task.ID, 10, 64)
	fid, err := m.pg.AddFinding(taskID, 0, "xss", "large", "low", "summary", large, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.DeleteFinding(fid) })
	raw := fmt.Sprintf("lihat @[finding#%d label] lalu lanjut", fid)
	rec := runtimeCall(s, http.MethodPost, task.ID, fmt.Sprint(ag.ID), fmt.Sprintf(`{"client_id":"mention-budget-msg","body":%q}`, raw))
	if rec.Code != http.StatusCreated {
		t.Fatalf("mention send = %d %s", rec.Code, rec.Body)
	}
	msgs, err := task.Store.RuntimeMessages(db.RuntimeActor{AgentID: ag.ID, Operator: "operator"}, 0, 10)
	if err != nil || len(msgs) == 0 {
		t.Fatal(err)
	}
	stored := msgs[len(msgs)-1].Body
	if len([]byte(stored)) > db.DefaultRuntimeLimits().MaxMessageBytes {
		t.Fatalf("stored body %d bytes exceeds cap", len([]byte(stored)))
	}
	if !strings.HasPrefix(stored, raw) || !strings.Contains(stored, "mention snapshot truncated") {
		t.Fatalf("raw text lost or no truncation marker: %.120q", stored)
	}
}

func TestSpawnRuntimeAgentHTTPValidatesAndPersistsReasoningEffort(t *testing.T) {
	m, s := newTestServer(t)
	s.engine = NewEngine(m)
	task, err := m.CreateTask("Effort HTTP", "coordinate", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })

	bad := runtimeCall(s, http.MethodPost, task.ID, "", `{"client_id":"effort-bad-1","name":"bad-tier","brief":"scan","reasoning_effort":"turbo"}`)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("invalid reasoning_effort status = %d want 400: %s", bad.Code, bad.Body)
	}

	okRec := runtimeCall(s, http.MethodPost, task.ID, "", `{"client_id":"effort-ok-1","name":"fast-tier","brief":"scan","reasoning_effort":"LOW"}`)
	if okRec.Code != http.StatusCreated {
		t.Fatalf("valid reasoning_effort status = %d want 201: %s", okRec.Code, okRec.Body)
	}
	var resp struct {
		Agent db.RuntimeAgent `json:"agent"`
	}
	if err := json.Unmarshal(okRec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Agent.ReasoningEffort != "low" {
		t.Fatalf("expected normalized reasoning_effort=low, got %q", resp.Agent.ReasoningEffort)
	}
}

func TestControlRuntimeAgentValidation(t *testing.T) {
	s := &Server{m: &Manager{tasks: map[string]*Task{"t1": {ID: "t1"}}}, engine: NewEngine(nil)}
	call := func(taskID, agentID, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		req.SetPathValue("id", taskID)
		req.SetPathValue("agentID", agentID)
		rec := httptest.NewRecorder()
		s.controlRuntimeAgent(rec, req)
		return rec
	}
	if rec := call("missing", "1", `{"action":"pause"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("missing task=%d want 404", rec.Code)
	}
	if rec := call("t1", "bad", `{"action":"pause"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("bad agentID=%d want 404", rec.Code)
	}
}

func TestControlRuntimeAgentSteerPauseStop(t *testing.T) {
	m, s := newTestServer(t)
	s.engine = NewEngine(m)
	task, err := m.CreateTask("Agent control", "coordinate", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })

	spawnRec := runtimeCall(s, http.MethodPost, task.ID, "", `{"client_id":"ctrl-spawn-1","name":"ctrl-worker","brief":"work","tool_names":["Bash"]}`)
	if spawnRec.Code != http.StatusCreated {
		t.Fatalf("spawn status=%d body=%s", spawnRec.Code, spawnRec.Body)
	}
	var spawned struct {
		Agent db.RuntimeAgent `json:"agent"`
	}
	if err := json.Unmarshal(spawnRec.Body.Bytes(), &spawned); err != nil {
		t.Fatal(err)
	}

	ctrl := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		req.SetPathValue("id", task.ID)
		req.SetPathValue("agentID", strconv.FormatInt(spawned.Agent.ID, 10))
		rec := httptest.NewRecorder()
		s.controlRuntimeAgent(rec, req)
		return rec
	}

	// Bad action and empty steer message must return 400.
	if rec := ctrl(`{"action":"invalid"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid action=%d want 400", rec.Code)
	}
	if rec := ctrl(`{"action":"steer","message":"   "}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty steer=%d want 400", rec.Code)
	}

	// Steer records a durable message AND delivers into Engine steerBox when running.
	_, cancel := context.WithCancelCause(context.Background())
	s.engine.registerWork(spawned.Agent.IntentID, cancel)
	defer s.engine.detachWork(spawned.Agent.IntentID)

	steerRec := ctrl(`{"action":"steer","message":"pivot to /api/v2"}`)
	if steerRec.Code != http.StatusOK {
		t.Fatalf("steer status=%d body=%s", steerRec.Code, steerRec.Body)
	}
	var steerResp struct {
		OK          bool            `json:"ok"`
		Agent       db.RuntimeAgent `json:"agent"`
		SteeredLive bool            `json:"steered_live"`
	}
	if err := json.Unmarshal(steerRec.Body.Bytes(), &steerResp); err != nil {
		t.Fatal(err)
	}
	if !steerResp.OK || !steerResp.SteeredLive || steerResp.Agent.ID != spawned.Agent.ID {
		t.Fatalf("unexpected steer response: %+v", steerResp)
	}
	if got, ok := s.engine.drainSteer(spawned.Agent.IntentID); !ok || got != "pivot to /api/v2" {
		t.Fatalf("engine steerBox=(%q,%v), want live steer", got, ok)
	}
	msgs, err := task.Store.RuntimeMessages(db.RuntimeActor{AgentID: spawned.Agent.ID, Operator: "operator"}, 0, 10)
	if err != nil || len(msgs) == 0 || msgs[len(msgs)-1].Body != "pivot to /api/v2" {
		t.Fatalf("durable steer message missing: err=%v msgs=%+v", err, msgs)
	}
	s.engine.detachWork(spawned.Agent.IntentID)

	// Pause transitions runtime agent and intent to paused.
	pauseRec := ctrl(`{"action":"pause"}`)
	if pauseRec.Code != http.StatusOK {
		t.Fatalf("pause status=%d body=%s", pauseRec.Code, pauseRec.Body)
	}
	var pauseResp struct {
		OK    bool            `json:"ok"`
		Agent db.RuntimeAgent `json:"agent"`
	}
	if err := json.Unmarshal(pauseRec.Body.Bytes(), &pauseResp); err != nil {
		t.Fatal(err)
	}
	if !pauseResp.OK || pauseResp.Agent.State != db.RuntimeStatePaused {
		t.Fatalf("unexpected pause response: %+v", pauseResp)
	}

	// Stop transitions runtime agent and intent permanently to stopped.
	stopRec := ctrl(`{"action":"stop"}`)
	if stopRec.Code != http.StatusOK {
		t.Fatalf("stop status=%d body=%s", stopRec.Code, stopRec.Body)
	}
	var stopResp struct {
		OK    bool            `json:"ok"`
		Agent db.RuntimeAgent `json:"agent"`
	}
	if err := json.Unmarshal(stopRec.Body.Bytes(), &stopResp); err != nil {
		t.Fatal(err)
	}
	if !stopResp.OK || stopResp.Agent.State != db.RuntimeStateStopped {
		t.Fatalf("unexpected stop response: %+v", stopResp)
	}

	// Pausing an already stopped agent must fail with 409.
	if rec := ctrl(`{"action":"pause"}`); rec.Code != http.StatusConflict {
		t.Fatalf("pause stopped agent=%d want 409 (body=%s)", rec.Code, rec.Body)
	}
}

func TestComputeRuntimeToolCatalogueIncludesNodriver(t *testing.T) {
	m, s := newTestServer(t)

	worker, err := m.pg.GetAgentByKey("worker")
	if err != nil || worker == nil {
		t.Fatalf("worker agent missing: %v", err)
	}

	var nodriver *db.MCPServer
	servers, err := m.pg.ListMCP()
	if err != nil {
		t.Fatal(err)
	}
	for _, srv := range servers {
		if srv.Name == "nodriver" {
			nodriver = srv
			break
		}
	}
	if nodriver == nil {
		t.Fatal("nodriver mcp row missing")
	}
	origEnabled := nodriver.Enabled
	origCached := append([]db.MCPTool(nil), nodriver.CachedTools...)
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`UPDATE mcp_servers SET enabled=$1 WHERE id=$2`, origEnabled, nodriver.ID)
		_ = m.pg.SaveMCPTools(nodriver.ID, origCached)
		_ = m.pg.ToggleVisibility(worker.ID, "mcp", nodriver.ID, false)
		s.invalidateToolCatalogueCache()
	})

	const toolName = "nodriver__browse_url"
	if _, err := m.pg.Exec(`UPDATE mcp_servers SET enabled=true WHERE id=$1`, nodriver.ID); err != nil {
		t.Fatal(err)
	}
	if err := m.pg.SaveMCPTools(nodriver.ID, []db.MCPTool{{Name: toolName, Description: "browse via nodriver"}}); err != nil {
		t.Fatal(err)
	}
	if err := m.pg.ToggleVisibility(worker.ID, "mcp", nodriver.ID, true); err != nil {
		t.Fatal(err)
	}
	s.invalidateToolCatalogueCache()

	cat, cacheable := s.computeRuntimeToolCatalogue()
	if !cacheable {
		t.Fatal("expected cacheable catalogue")
	}
	if !cat[toolName] {
		t.Fatalf("enabled visible nodriver tool %q missing from runtime tool catalogue", toolName)
	}

	// Disabling nodriver removes its tools from the catalogue.
	if _, err := m.pg.Exec(`UPDATE mcp_servers SET enabled=false WHERE id=$1`, nodriver.ID); err != nil {
		t.Fatal(err)
	}
	s.invalidateToolCatalogueCache()
	cat, _ = s.computeRuntimeToolCatalogue()
	if cat[toolName] {
		t.Fatalf("disabled nodriver tool %q leaked into runtime tool catalogue", toolName)
	}
}
