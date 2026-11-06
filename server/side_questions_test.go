// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/sidequestion"
)

// sideHTTPProvider streams a partial answer, then waits for release or
// cancellation. Summary calls are routed to the optional summary hook.
type sideHTTPProvider struct {
	started chan llm.CompletionRequest
	release chan struct{}
	summary func(context.Context, llm.CompletionRequest) (llm.Message, llm.Usage, error)
}

func (p *sideHTTPProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		p.started <- req
		if !yield(llm.StreamEvent{Type: llm.SEMessageStart, Usage: llm.Usage{InputTokens: 19}}, nil) {
			return
		}
		if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "partial answer"}, nil) {
			return
		}
		select {
		case <-p.release:
			yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
		case <-ctx.Done():
			yield(llm.StreamEvent{}, ctx.Err())
		}
	}
}

func (p *sideHTTPProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if req.Thinking == "disabled" && p.summary != nil {
		message, usage, err := p.summary(ctx, req)
		return message, "end_turn", usage, err
	}
	for _, err := range p.Stream(ctx, req) {
		if err != nil {
			return llm.Message{}, "", llm.Usage{}, err
		}
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("atomic answer")}}, "end_turn", llm.Usage{InputTokens: 19}, nil
}

type sideHTTPFixture struct {
	s        *Server
	m        *Manager
	provider *sideHTTPProvider
	handler  http.Handler
	token    string
}

func newSideHTTPFixture(t *testing.T) *sideHTTPFixture {
	t.Helper()
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{
		m: m, engine: NewEngine(m), ctx: ctx,
		jwtKey: []byte("btw-test-signing-key-only"), chatBusy: map[string]bool{},
	}
	s.initSideQuestions()
	provider := &sideHTTPProvider{started: make(chan llm.CompletionRequest, 16), release: make(chan struct{})}
	cfg := agent.Config{Format: llm.FormatOpenAI, BaseURL: "http://fixture.invalid", Model: "fixture", Stream: true}
	s.cfgMu.Lock()
	s.llmCfg = cfg
	s.llmOn = true
	s.llmDirect = bindSideProvider(provider, cfg, 0, "fixture")
	s.cfgMu.Unlock()
	token, err := authTestToken(s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		for _, done := range s.cancelSideWhere(func(sidequestion.Parent) bool { return true }) {
			<-done
		}
		<-s.side.done
		s.flushSideSnapshots()
		m.Close()
	})
	return &sideHTTPFixture{s: s, m: m, provider: provider, handler: s.Handler(), token: token}
}

func (f *sideHTTPFixture) call(t *testing.T, method, path string, body any, want int) *httptest.ResponseRecorder {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+f.token)
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	if rec.Code != want {
		t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, rec.Code, want, rec.Body)
	}
	return rec
}

func (f *sideHTTPFixture) conversation(t *testing.T) (sidequestion.Parent, string) {
	t.Helper()
	thread, err := f.m.pg.CreateConversation("mainagent", "side HTTP", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.m.pg.DeleteConversation(thread.ID) })
	return sidequestion.Parent{ConversationID: thread.ID}, fmt.Sprintf("/api/conversations/%d/side-questions", thread.ID)
}

func (f *sideHTTPFixture) checkpoint(t *testing.T, parent sidequestion.Parent) sidequestion.Snapshot {
	t.Helper()
	snapshot := sidequestion.Snapshot{
		Parent: parent, RunID: time.Now().UnixNano(), Version: 1, CapturedAt: time.Now().UTC(),
		Model:   sideModel(f.s.llmCfg, 0, "fixture"),
		Request: llm.CompletionRequest{MaxTokens: 128, Messages: []llm.Message{llm.UserText("main context marker")}},
	}
	if err := f.m.pg.SaveSideSnapshot(t.Context(), snapshot); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func decodeSide(t *testing.T, rec *httptest.ResponseRecorder) sidequestion.Exchange {
	t.Helper()
	var exchange sidequestion.Exchange
	if err := json.Unmarshal(rec.Body.Bytes(), &exchange); err != nil {
		t.Fatal(err)
	}
	return exchange
}

func waitSide(t *testing.T, database *db.DB, id, status string) *sidequestion.Exchange {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		exchange, err := database.SideRequest(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if exchange != nil && exchange.Status == status {
			return exchange
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("side request %s never reached %s", id, status)
	return nil
}

func TestSideHTTPPreparationCancellationAndClear(t *testing.T) {
	for _, clear := range []bool{false, true} {
		t.Run(fmt.Sprint(clear), func(t *testing.T) {
			f := newSideHTTPFixture(t)
			parent, path := f.conversation(t)
			snapshot := f.checkpoint(t, parent)
			for i := range 21 {
				exchange, _, err := f.m.pg.StartSideRequest(t.Context(), snapshot, fmt.Sprint(i), "past question")
				if err != nil {
					t.Fatal(err)
				}
				exchange.Answer, exchange.Sequence, exchange.Status = "old answer", 1, "completed"
				if _, err := f.m.pg.UpdateSideRequest(t.Context(), *exchange); err != nil {
					t.Fatal(err)
				}
			}
			started := make(chan struct{})
			f.provider.summary = func(ctx context.Context, req llm.CompletionRequest) (llm.Message, llm.Usage, error) {
				if len(req.Tools) != 0 {
					t.Error("summary carries tools")
				}
				close(started)
				<-ctx.Done()
				return llm.UserText("late summary"), llm.Usage{InputTokens: 17}, nil
			}
			exchange := decodeSide(t, f.call(t, "POST", path, map[string]string{"question": "follow-up", "client_request_id": "new"}, http.StatusAccepted))
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("summary never started")
			}
			row, err := f.m.pg.SideRequest(t.Context(), exchange.ID)
			if err != nil || row.Context.Phase != "summarizing_history" {
				t.Fatalf("phase not persisted: %+v %v", row, err)
			}

			// A blocked summary must not hold the global admission mutex.
			other, otherPath := f.conversation(t)
			f.checkpoint(t, other)
			f.call(t, "POST", otherPath, map[string]string{"question": "other session", "client_request_id": "independent"}, http.StatusAccepted)

			f.s.side.mu.Lock()
			done := f.s.side.runs[exchange.ID].done
			f.s.side.mu.Unlock()
			if clear {
				f.call(t, "DELETE", path, nil, http.StatusOK)
			} else {
				f.call(t, "POST", "/api/side-questions/"+exchange.ID+"/cancel", nil, http.StatusOK)
			}
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("cancellation did not settle")
			}
			row, err = f.m.pg.SideRequest(t.Context(), exchange.ID)
			if err != nil {
				t.Fatal(err)
			}
			if clear {
				if row != nil {
					t.Fatal("cleared request reappeared")
				}
			} else if row.Status != "cancelled" || row.Usage.InputTokens != 17 {
				t.Fatalf("cancel lost usage: %+v", row)
			}
			var memory string
			if err := f.m.pg.QueryRow(`SELECT memory::text FROM side_question_sessions WHERE session_key=$1`, parent.Key()).Scan(&memory); err != nil || memory != "{}" {
				t.Fatalf("late summary saved: %q %v", memory, err)
			}
		})
	}
}

func TestSideHTTPBusyIsolationClearAndReconnect(t *testing.T) {
	f := newSideHTTPFixture(t)
	parent, path := f.conversation(t)
	f.call(t, "POST", path, map[string]string{"question": "old session", "client_request_id": "old"}, http.StatusConflict)
	f.checkpoint(t, parent)

	f.s.chatMu.Lock()
	f.s.chatBusy[fmt.Sprintf("conv-%d", parent.ConversationID)] = true
	f.s.chatMu.Unlock()
	exchange := decodeSide(t, f.call(t, "POST", path, map[string]string{"question": "question", "client_request_id": "one"}, http.StatusAccepted))
	select {
	case req := <-f.provider.started:
		if !strings.Contains(req.Messages[0].Text(), "main context marker") {
			t.Fatal("checkpoint missing from request")
		}
	case <-time.After(time.Second):
		t.Fatal("main busy blocked the side request")
	}
	replayed := decodeSide(t, f.call(t, "POST", path, map[string]string{"question": "question", "client_request_id": "one"}, http.StatusOK))
	if replayed.ID != exchange.ID {
		t.Fatal("duplicate request ran again")
	}
	f.call(t, "POST", path, map[string]string{"question": "another", "client_request_id": "two"}, http.StatusConflict)

	server := httptest.NewServer(f.handler)
	defer server.Close()
	for range 2 {
		req, _ := http.NewRequest("GET", server.URL+"/api/side-questions/"+exchange.ID+"/events", nil)
		req.Header.Set("Authorization", "Bearer "+f.token)
		req.Header.Set("Last-Event-ID", "999")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		scanner := bufio.NewScanner(resp.Body)
		found := false
		for scanner.Scan() {
			if strings.HasPrefix(scanner.Text(), "data: ") {
				found = strings.Contains(scanner.Text(), exchange.ID)
				break
			}
		}
		resp.Body.Close()
		if err := scanner.Err(); err != nil {
			t.Fatal(err)
		}
		if !found {
			t.Fatal("reconnect did not resend the cumulative snapshot")
		}
	}

	f.call(t, "POST", "/api/side-questions/"+exchange.ID+"/cancel", nil, http.StatusOK)
	finished := waitSide(t, f.m.pg, exchange.ID, "cancelled")
	if finished.Answer != "partial answer" || finished.Usage.InputTokens != 19 {
		t.Fatalf("cancel lost partial answer or usage: %+v", finished)
	}
	f.s.chatMu.Lock()
	mainBusy := f.s.chatBusy[fmt.Sprintf("conv-%d", parent.ConversationID)]
	f.s.chatMu.Unlock()
	if !mainBusy {
		t.Fatal("side cancellation stopped the main run")
	}
	f.call(t, "DELETE", path, nil, http.StatusOK)
	if history, err := f.m.pg.SideHistory(t.Context(), parent.Key(), 0, 20); err != nil || len(history) != 0 {
		t.Fatalf("clear: %+v %v", history, err)
	}
	if snapshot, err := f.m.pg.SideSnapshot(t.Context(), parent.Key()); err != nil || snapshot == nil {
		t.Fatal("clear dropped the main snapshot")
	}
	var activities int
	if err := f.m.pg.QueryRow(`SELECT count(*) FROM conversation_activities WHERE conversation_id=$1`, parent.ConversationID).Scan(&activities); err != nil || activities != 0 {
		t.Fatalf("side contaminated main activity %d %v", activities, err)
	}
	f.s.cfgMu.Lock()
	f.s.llmCfg.Model = "changed"
	f.s.cfgMu.Unlock()
	f.call(t, "GET", path, nil, http.StatusOK)
	f.call(t, "POST", path, map[string]string{"question": "changed config", "client_request_id": "new"}, http.StatusConflict)
}

func TestSideHTTPGlobalLimitTaskWorkerAndDeletion(t *testing.T) {
	f := newSideHTTPFixture(t)
	var requests []sidequestion.Exchange
	for i := range 20 {
		parent, path := f.conversation(t)
		f.checkpoint(t, parent)
		want := http.StatusAccepted
		if i >= sideRunLimit {
			want = http.StatusTooManyRequests
		}
		rec := f.call(t, "POST", path, map[string]string{"question": "blocked", "client_request_id": "id"}, want)
		if want == http.StatusAccepted {
			requests = append(requests, decodeSide(t, rec))
		}
	}
	for _, exchange := range requests {
		f.call(t, "POST", "/api/side-questions/"+exchange.ID+"/cancel", nil, http.StatusOK)
		waitSide(t, f.m.pg, exchange.ID, "cancelled")
	}
	close(f.provider.release)

	task, err := f.m.CreateTask("side route task", "context", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := strconv.ParseInt(task.ID, 10, 64)
	t.Cleanup(func() { _ = f.m.pg.DeleteTask(id) })
	iid, err := task.Store.AddNode(db.KindIntent, map[string]any{"summary": "own worker"}, 1, "paused", "planner", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, intent := range []int64{0, iid} {
		parent := sidequestion.Parent{TaskID: id, ExplorationID: task.ExpID, IntentID: intent}
		f.checkpoint(t, parent)
		path := "/api/tasks/" + task.ID + "/chat/side-questions"
		if intent > 0 {
			path = fmt.Sprintf("/api/tasks/%s/intents/%d/side-questions", task.ID, intent)
		}
		exchange := decodeSide(t, f.call(t, "POST", path, map[string]string{"question": "which context", "client_request_id": "own"}, http.StatusAccepted))
		waitSide(t, f.m.pg, exchange.ID, "completed")
	}
	f.call(t, "GET", fmt.Sprintf("/api/tasks/%s/intents/%d/side-questions", task.ID, iid+1000000), nil, http.StatusNotFound)
	if _, err := f.s.applyIntentControl(t.Context(), task, iid, "cancel", "cleanup", ""); err != nil {
		t.Fatal(err)
	}
	if snapshot, err := f.m.pg.SideSnapshot(t.Context(), (sidequestion.Parent{TaskID: id, ExplorationID: task.ExpID, IntentID: iid}).Key()); err != nil || snapshot != nil {
		t.Fatal("stopped intent kept its side snapshot")
	}
}

func TestSideCheckpointPersistsBeforeAdmissionAndRestart(t *testing.T) {
	f := newSideHTTPFixture(t)
	parent, path := f.conversation(t)
	bound := bindSideProvider(f.provider, f.s.llmCfg, 0, "fixture")
	ctx, deps := sidequestion.Attach(f.s.ctx, parent, harness.QueryDeps{}, bound)
	mainCtx, stopMain := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range deps.CallModel(mainCtx, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("live checkpoint")}, MaxTokens: 128}) {
		}
	}()
	select {
	case <-f.provider.started:
	case <-time.After(time.Second):
		t.Fatal("main never started")
	}
	exchange := decodeSide(t, f.call(t, "POST", path, map[string]string{"question": "side", "client_request_id": "live"}, http.StatusAccepted))
	snapshot, err := f.m.pg.SideSnapshot(t.Context(), parent.Key())
	if err != nil || snapshot == nil || snapshot.Request.Messages[0].Text() != "live checkpoint" {
		t.Fatalf("admission checkpoint not durable: %+v %v", snapshot, err)
	}
	stopMain()
	<-done
	f.call(t, "POST", "/api/side-questions/"+exchange.ID+"/cancel", nil, http.StatusOK)
	waitSide(t, f.m.pg, exchange.ID, "cancelled")

	// Simulate a crash: a running row survives, the in-memory registry does not.
	orphan, _, err := f.m.pg.StartSideRequest(t.Context(), *snapshot, "orphan", "restart")
	if err != nil {
		t.Fatal(err)
	}
	orphan.Answer, orphan.Sequence = "saved before crash", 1
	if _, err := f.m.pg.UpdateSideRequest(t.Context(), *orphan); err != nil {
		t.Fatal(err)
	}
	ctx2, cancel := context.WithCancel(t.Context())
	defer cancel()
	restarted := &Server{m: f.m, ctx: ctx2, llmCfg: f.s.llmCfg, llmDirect: bound, llmOn: true}
	restarted.initSideQuestions()
	if got := waitSide(t, f.m.pg, orphan.ID, "interrupted"); got.Answer != "saved before crash" {
		t.Fatal("restart discarded the partial answer")
	}
	restored, err := restarted.sideSnapshot(t.Context(), parent)
	if err != nil || restored == nil {
		t.Fatal("restart lost the snapshot")
	}
	if _, err := restarted.sideProvider(restored.Model); err != nil {
		t.Fatal(err)
	}
	if req, err := sidequestion.BuildRequest(*restored, nil, "continue after restart"); err != nil || req.Messages[0].Text() != "live checkpoint" {
		t.Fatalf("restart cannot ask from context: %v", err)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated side route: %d", rec.Code)
	}
}

func TestSideRejectsDeletedOrChangedCachedProfile(t *testing.T) {
	f := newSideHTTPFixture(t)
	profile := &db.LLMProfile{Name: "btw-cached-profile", Format: "openai", BaseURL: "http://fixture.invalid", APIKey: "test-only", Model: "fixture", Streaming: true}
	id, err := f.m.pg.SaveProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.m.pg.DeleteProfile(id) })
	cfg, ok := f.s.loadProfileConfig(id)
	if !ok {
		t.Fatal("profile unavailable")
	}
	f.s.provByProfile = map[int64]*provEntry{id: {prov: f.provider, cfg: cfg}}
	model := sideModel(cfg, id, profile.Name)
	if _, err := f.s.sideProvider(model); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.pg.Exec(`UPDATE llm_profiles SET model='changed' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.sideProvider(model); err == nil {
		t.Fatal("cached profile bypassed the identity check")
	}
	if err := f.m.pg.DeleteProfile(id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.sideProvider(model); err == nil {
		t.Fatal("deleted profile stayed usable")
	}
}

func TestSideTaskDrainPersistsBeforeArchive(t *testing.T) {
	f := newSideHTTPFixture(t)
	task, err := f.m.CreateTask("side archive drain", "context", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := strconv.ParseInt(task.ID, 10, 64)
	t.Cleanup(func() { _ = f.m.pg.DeleteTask(id) })
	parent := sidequestion.Parent{TaskID: id, ExplorationID: task.ExpID}
	f.checkpoint(t, parent)
	path := "/api/tasks/" + task.ID + "/chat/side-questions"
	exchange := decodeSide(t, f.call(t, "POST", path, map[string]string{"question": "answer before archive", "client_request_id": "drain"}, http.StatusAccepted))
	select {
	case <-f.provider.started:
	case <-time.After(time.Second):
		t.Fatal("side never started")
	}
	if !f.s.beginTaskDelete(task.ID) {
		t.Fatal("cannot close task admission")
	}
	defer f.s.abortTaskDelete(task.ID)
	f.call(t, "POST", path, map[string]string{"question": "too late", "client_request_id": "late"}, http.StatusConflict)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := f.s.drainTaskSideQuestions(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	row, err := f.m.pg.SideRequest(t.Context(), exchange.ID)
	if err != nil || row == nil || row.Status != "cancelled" || row.Answer != "partial answer" || row.Usage.InputTokens != 19 {
		t.Fatalf("drain returned before persistence: %+v %v", row, err)
	}
	archive, err := f.m.pg.SnapshotTaskArchive(id)
	if err != nil {
		t.Fatal(err)
	}
	var rows []sidequestion.Exchange
	if err := json.Unmarshal(archive.Tables["side_question_requests"], &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Status != "cancelled" || rows[0].Usage.InputTokens != 19 {
		t.Fatalf("archive lost the drained answer: %+v", rows)
	}
}

func TestSideRestoredWorkerRuntimePublishesNewCheckpoint(t *testing.T) {
	f := newSideHTTPFixture(t)
	task, err := f.m.CreateTask("restore side publisher", "context", nil, 3600, 0)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := strconv.ParseInt(task.ID, 10, 64)
	t.Cleanup(func() { _ = f.m.pg.DeleteTask(id) })
	if err := f.m.pg.SetPaused(id, true); err != nil {
		t.Fatal(err)
	}
	iid, err := task.Store.AddNode(db.KindIntent, map[string]any{"summary": "restored worker"}, 1, "paused", "planner", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.s.restoreTaskRuntimes()
	t.Cleanup(func() {
		for _, listed := range f.m.List() {
			f.s.engine.StopTask(listed.ID)
		}
	})
	f.s.engine.runtimeMu.Lock()
	runtime := f.s.engine.runtimes[task.ID]
	f.s.engine.runtimeMu.Unlock()
	if runtime == nil {
		t.Fatal("restored runtime missing")
	}
	parent := sidequestion.Parent{TaskID: id, ExplorationID: task.ExpID, IntentID: iid}
	close(f.provider.release)
	bound := bindSideProvider(f.provider, f.s.llmCfg, 0, "fixture")
	ctx, deps := sidequestion.Attach(runtime.ctx, parent, harness.QueryDeps{}, bound)
	if _, _, _, err := deps.CallModelSync(ctx, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("after restart context")}}); err != nil {
		t.Fatal(err)
	}
	f.s.flushSideSnapshots()
	snapshot, err := f.m.pg.SideSnapshot(t.Context(), parent.Key())
	if err != nil || snapshot == nil || snapshot.Request.Messages[0].Text() != "after restart context" {
		t.Fatalf("restored runtime lost the publisher: %+v %v", snapshot, err)
	}
}
