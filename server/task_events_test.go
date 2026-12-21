// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
)

type sseFrame struct {
	Event string
	ID    string
	Data  string
}

func readSSEFrame(ctx context.Context, r *bufio.Reader) (sseFrame, error) {
	type result struct {
		frame sseFrame
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		var frame sseFrame
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				ch <- result{frame: frame, err: err}
				return
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				if frame.Event != "" || frame.Data != "" || frame.ID != "" {
					ch <- result{frame: frame}
					return
				}
				continue
			}
			switch {
			case strings.HasPrefix(line, "event:"):
				frame.Event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "id:"):
				frame.ID = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
			case strings.HasPrefix(line, "data:"):
				chunk := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				if frame.Data != "" {
					frame.Data += "\n" + chunk
				} else {
					frame.Data = chunk
				}
			}
		}
	}()
	select {
	case <-ctx.Done():
		return sseFrame{}, ctx.Err()
	case res := <-ch:
		return res.frame, res.err
	}
}

func TestTaskEventsNotFoundAndHeaders(t *testing.T) {
	origPoll := taskEventPollInterval
	origPing := taskEventHeartbeatInterval
	taskEventPollInterval = 25 * time.Millisecond
	taskEventHeartbeatInterval = 40 * time.Millisecond
	t.Cleanup(func() {
		taskEventPollInterval = origPoll
		taskEventHeartbeatInterval = origPing
	})

	s := &Server{
		m: &Manager{
			dir: t.TempDir(),
			tasks: map[string]*Task{
				"42": {ID: "42", ExpID: 42},
			},
		},
	}

	mux := http.NewServeMux()
	s.registerTaskEventRoutes(mux)

	// 1. Unknown task returns 404.
	req404 := httptest.NewRequest(http.MethodGet, "/api/tasks/999/events", nil)
	rec404 := httptest.NewRecorder()
	mux.ServeHTTP(rec404, req404)
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("unknown task status=%d, want 404 (body=%s)", rec404.Code, rec404.Body.String())
	}

	// 2. Valid task emits SSE headers, initial agents + messages, heartbeat ping, and exits on cancel.
	handlerDone := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		mux.ServeHTTP(w, r)
	}))
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/tasks/42/events?after=7", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type=%q, want text/event-stream", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("Cache-Control=%q, want no-cache", cc)
	}
	if xb := resp.Header.Get("X-Accel-Buffering"); xb != "no" {
		t.Fatalf("X-Accel-Buffering=%q, want no", xb)
	}

	reader := bufio.NewReader(resp.Body)

	f1, err := readSSEFrame(ctx, reader)
	if err != nil {
		t.Fatalf("read initial agents: %v", err)
	}
	if f1.Event != "agents" {
		t.Fatalf("first event=%q, want agents", f1.Event)
	}
	var agentsPayload struct {
		Agents []runtimeAgentEntry `json:"agents"`
		Limits db.RuntimeLimits    `json:"limits"`
	}
	if err := json.Unmarshal([]byte(f1.Data), &agentsPayload); err != nil {
		t.Fatalf("unmarshal agents: %v (%s)", err, f1.Data)
	}
	if agentsPayload.Limits.MaxConcurrentWorkers <= 0 {
		t.Fatalf("expected default runtime limits, got %+v", agentsPayload.Limits)
	}

	f2, err := readSSEFrame(ctx, reader)
	if err != nil {
		t.Fatalf("read initial messages: %v", err)
	}
	if f2.Event != "messages" {
		t.Fatalf("second event=%q, want messages", f2.Event)
	}
	var msgsPayload struct {
		Messages  []db.RuntimeMessage `json:"messages"`
		NextAfter int64               `json:"next_after"`
	}
	if err := json.Unmarshal([]byte(f2.Data), &msgsPayload); err != nil {
		t.Fatalf("unmarshal messages: %v (%s)", err, f2.Data)
	}
	if msgsPayload.NextAfter != 7 {
		t.Fatalf("next_after=%d, want 7", msgsPayload.NextAfter)
	}

	// Wait for heartbeat ping event.
	f3, err := readSSEFrame(ctx, reader)
	if err != nil {
		t.Fatalf("read ping: %v", err)
	}
	if f3.Event != "ping" {
		t.Fatalf("third event=%q, want ping", f3.Event)
	}

	// Cancel client context and verify clean handler shutdown.
	cancel()
	_ = resp.Body.Close()

	select {
	case <-handlerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("streamTaskEvents did not shut down cleanly on context cancel")
	}
}

func TestTaskEventsLiveStreamAndIncrementalMessages(t *testing.T) {
	m, s := newTestServer(t)
	s.engine = NewEngine(m)

	origPoll := taskEventPollInterval
	origPing := taskEventHeartbeatInterval
	taskEventPollInterval = 25 * time.Millisecond
	taskEventHeartbeatInterval = 30 * time.Second
	t.Cleanup(func() {
		taskEventPollInterval = origPoll
		taskEventHeartbeatInterval = origPing
	})

	task, err := m.CreateTask("SSE live events", "verify incremental updates", nil, 0, 300)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })

	mux := http.NewServeMux()
	s.registerTaskEventRoutes(mux)

	handlerDone := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		mux.ServeHTTP(w, r)
	}))
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/tasks/"+task.ID+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)

	// Expect initial agents, messages, budget frames in order.
	fAgents, err := readSSEFrame(ctx, reader)
	if err != nil || fAgents.Event != "agents" {
		t.Fatalf("initial agents frame=%+v err=%v", fAgents, err)
	}
	fMsgs, err := readSSEFrame(ctx, reader)
	if err != nil || fMsgs.Event != "messages" {
		t.Fatalf("initial messages frame=%+v err=%v", fMsgs, err)
	}
	fBudget, err := readSSEFrame(ctx, reader)
	if err != nil || fBudget.Event != "budget" {
		t.Fatalf("initial budget frame=%+v err=%v", fBudget, err)
	}
	var initialBudget db.TaskBudgetUsage
	if err := json.Unmarshal([]byte(fBudget.Data), &initialBudget); err != nil {
		t.Fatalf("unmarshal initial budget: %v", err)
	}
	if initialBudget.ExplorationID != task.ExpID {
		t.Fatalf("budget exploration_id=%d, want %d", initialBudget.ExplorationID, task.ExpID)
	}

	// Spawn a runtime agent and send a runtime message.
	spawnRec := runtimeCall(s, http.MethodPost, task.ID, "", `{"client_id":"sse-spawn-1","name":"sse-worker","brief":"check live stream","tool_names":["Bash"]}`)
	if spawnRec.Code != http.StatusCreated {
		t.Fatalf("spawn status=%d body=%s", spawnRec.Code, spawnRec.Body.String())
	}
	var spawned struct {
		Agent db.RuntimeAgent `json:"agent"`
	}
	if err := json.Unmarshal(spawnRec.Body.Bytes(), &spawned); err != nil {
		t.Fatal(err)
	}
	sendRec := runtimeCall(s, http.MethodPost, task.ID, fmt.Sprint(spawned.Agent.ID), `{"client_id":"sse-msg-1","body":"live ping to worker"}`)
	if sendRec.Code != http.StatusCreated {
		t.Fatalf("send message status=%d body=%s", sendRec.Code, sendRec.Body.String())
	}

	// Also append token activity so budget updates.
	inTok, outTok := 1200, 300
	if _, err := task.Store.AppendActivity(db.Activity{
		Worker: "work#1", Kind: "result", Summary: "token step",
		InputTokens: &inTok, OutputTokens: &outTok,
	}); err != nil {
		t.Fatal(err)
	}

	var gotUpdatedAgents, gotNewMessage, gotUpdatedBudget bool
	for !(gotUpdatedAgents && gotNewMessage && gotUpdatedBudget) {
		frame, err := readSSEFrame(ctx, reader)
		if err != nil {
			t.Fatalf("waiting for incremental events (agents=%v msg=%v budget=%v): %v",
				gotUpdatedAgents, gotNewMessage, gotUpdatedBudget, err)
		}
		switch frame.Event {
		case "agents":
			if strings.Contains(frame.Data, "sse-worker") {
				gotUpdatedAgents = true
			}
		case "messages":
			var page struct {
				Messages  []db.RuntimeMessage `json:"messages"`
				NextAfter int64               `json:"next_after"`
			}
			if err := json.Unmarshal([]byte(frame.Data), &page); err != nil {
				t.Fatalf("unmarshal messages: %v", err)
			}
			for _, msg := range page.Messages {
				if msg.Body == "live ping to worker" && page.NextAfter >= msg.ID && frame.ID != "" {
					gotNewMessage = true
				}
			}
		case "budget":
			var b db.TaskBudgetUsage
			if err := json.Unmarshal([]byte(frame.Data), &b); err != nil {
				t.Fatalf("unmarshal budget: %v", err)
			}
			if b.TotalTokens >= 1500 {
				gotUpdatedBudget = true
			}
		}
	}

	cancel()
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	select {
	case <-handlerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("streamTaskEvents did not exit after client cancel")
	}
}

func TestTaskEventsSharedHubThreeClientsSingleProducer(t *testing.T) {
	origPoll := taskEventPollInterval
	origIdle := taskEventIdlePollInterval
	origPing := taskEventHeartbeatInterval
	// Use a long fallback interval so wakeup latency proves notifyTaskEvents works.
	taskEventPollInterval = 10 * time.Second
	taskEventIdlePollInterval = 10 * time.Second
	taskEventHeartbeatInterval = 30 * time.Second
	t.Cleanup(func() {
		taskEventPollInterval = origPoll
		taskEventIdlePollInterval = origIdle
		taskEventHeartbeatInterval = origPing
	})

	s := &Server{
		m: &Manager{
			dir: t.TempDir(),
			tasks: map[string]*Task{
				"77": {ID: "77", ExpID: 77},
			},
		},
	}

	mux := http.NewServeMux()
	s.registerTaskEventRoutes(mux)

	ts := httptest.NewServer(mux)
	defer ts.Close()

	const clientCount = 3
	cancels := make([]context.CancelFunc, clientCount)
	resps := make([]*http.Response, clientCount)
	readers := make([]*bufio.Reader, clientCount)

	for i := range clientCount {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		cancels[i] = cancel
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/tasks/77/events", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resps[i] = resp
		readers[i] = bufio.NewReader(resp.Body)

		// Each subscriber must receive initial agents + messages hydration.
		f1, err := readSSEFrame(ctx, readers[i])
		if err != nil || f1.Event != "agents" {
			t.Fatalf("client %d initial agents frame=%+v err=%v", i, f1, err)
		}
		f2, err := readSSEFrame(ctx, readers[i])
		if err != nil || f2.Event != "messages" {
			t.Fatalf("client %d initial messages frame=%+v err=%v", i, f2, err)
		}
	}

	hub := s.getTaskEventHub()
	if got := hub.producersStarted.Load(); got != 1 {
		t.Fatalf("producersStarted=%d, want 1 across %d concurrent clients", got, clientCount)
	}
	if got := hub.activeChannels(); got != 1 {
		t.Fatalf("activeChannels=%d, want 1", got)
	}
	if got := hub.subscriberCount("77"); got != clientCount {
		t.Fatalf("subscriberCount=%d, want %d", got, clientCount)
	}

	// Trigger immediate wakeup via notifyTaskEvents and assert sub-200ms poll.
	pollsBefore := hub.pollsExecuted.Load()
	start := time.Now()
	s.notifyTaskEvents("77")
	deadline := time.Now().Add(500 * time.Millisecond)
	for hub.pollsExecuted.Load() <= pollsBefore {
		if time.Now().After(deadline) {
			t.Fatalf("notifyTaskEvents did not wake producer within 500ms (polls=%d)", hub.pollsExecuted.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
		t.Fatalf("notifyTaskEvents wakeup took %v, expected < 250ms", elapsed)
	}

	// Disconnect first two clients: producer must stay alive for the third.
	for i := range 2 {
		cancels[i]()
		_ = resps[i].Body.Close()
	}
	deadline = time.Now().Add(2 * time.Second)
	for hub.subscriberCount("77") != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("subscriberCount=%d, want 1 after 2 disconnects", hub.subscriberCount("77"))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := hub.activeChannels(); got != 1 {
		t.Fatalf("activeChannels=%d, want 1 while 1 subscriber remains", got)
	}

	// Disconnect final client: producer must shut down and remove channel automatically.
	cancels[2]()
	_ = resps[2].Body.Close()
	deadline = time.Now().Add(2 * time.Second)
	for hub.activeChannels() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("activeChannels=%d, want 0 after last subscriber disconnected", hub.activeChannels())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTaskEventsSharedHubTaskDeletionShutdown(t *testing.T) {
	origPoll := taskEventPollInterval
	origIdle := taskEventIdlePollInterval
	origPing := taskEventHeartbeatInterval
	taskEventPollInterval = 10 * time.Second
	taskEventIdlePollInterval = 10 * time.Second
	taskEventHeartbeatInterval = 30 * time.Second
	t.Cleanup(func() {
		taskEventPollInterval = origPoll
		taskEventIdlePollInterval = origIdle
		taskEventHeartbeatInterval = origPing
	})

	m := &Manager{
		dir: t.TempDir(),
		tasks: map[string]*Task{
			"88": {ID: "88", ExpID: 88},
		},
	}
	s := &Server{m: m}

	mux := http.NewServeMux()
	s.registerTaskEventRoutes(mux)

	doneCh := make(chan struct{}, 2)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { doneCh <- struct{}{} }()
		mux.ServeHTTP(w, r)
	}))
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var resps []*http.Response
	for range 2 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/tasks/88/events", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resps = append(resps, resp)
		reader := bufio.NewReader(resp.Body)
		if f, err := readSSEFrame(ctx, reader); err != nil || f.Event != "agents" {
			t.Fatalf("initial agents frame=%+v err=%v", f, err)
		}
		if f, err := readSSEFrame(ctx, reader); err != nil || f.Event != "messages" {
			t.Fatalf("initial messages frame=%+v err=%v", f, err)
		}
	}
	defer func() {
		for _, resp := range resps {
			_ = resp.Body.Close()
		}
	}()

	// Remove the task and notify the hub; both HTTP handlers must exit promptly.
	m.mu.Lock()
	delete(m.tasks, "88")
	m.mu.Unlock()
	s.notifyTaskEvents("88")

	for i := range 2 {
		select {
		case <-doneCh:
		case <-time.After(2 * time.Second):
			t.Fatalf("subscriber %d did not exit after task deletion", i)
		}
	}
	if got := s.getTaskEventHub().activeChannels(); got != 0 {
		t.Fatalf("activeChannels=%d after task deletion, want 0", got)
	}
}

func TestTaskEventsSharedHubMultiClientLivePG(t *testing.T) {
	m, s := newTestServer(t)
	s.engine = NewEngine(m)

	origPoll := taskEventPollInterval
	origIdle := taskEventIdlePollInterval
	origPing := taskEventHeartbeatInterval
	// Long fallback poll proves spawn/message fan-out arrives immediately via notifyTaskEvents.
	taskEventPollInterval = 10 * time.Second
	taskEventIdlePollInterval = 10 * time.Second
	taskEventHeartbeatInterval = 30 * time.Second
	t.Cleanup(func() {
		taskEventPollInterval = origPoll
		taskEventIdlePollInterval = origIdle
		taskEventHeartbeatInterval = origPing
	})

	task, err := m.CreateTask("SSE fanout test", "3 clients 1 producer", nil, 0, 300)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })

	mux := http.NewServeMux()
	s.registerTaskEventRoutes(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	const clientCount = 3
	ctxs := make([]context.Context, clientCount)
	cancels := make([]context.CancelFunc, clientCount)
	resps := make([]*http.Response, clientCount)
	readers := make([]*bufio.Reader, clientCount)

	for i := range clientCount {
		ctxs[i], cancels[i] = context.WithTimeout(context.Background(), 5*time.Second)
		req, err := http.NewRequestWithContext(ctxs[i], http.MethodGet, ts.URL+"/api/tasks/"+task.ID+"/events", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resps[i] = resp
		readers[i] = bufio.NewReader(resp.Body)

		for _, want := range []string{"agents", "messages", "budget"} {
			f, err := readSSEFrame(ctxs[i], readers[i])
			if err != nil || f.Event != want {
				t.Fatalf("client %d initial %s frame=%+v err=%v", i, want, f, err)
			}
		}
	}

	hub := s.getTaskEventHub()
	if got := hub.producersStarted.Load(); got != 1 {
		t.Fatalf("producersStarted=%d, want 1", got)
	}

	// Mutate via HTTP handlers (which call s.notifyTaskEvents) and assert all 3 tabs receive both updates.
	spawnRec := runtimeCall(s, http.MethodPost, task.ID, "", `{"client_id":"fanout-spawn-1","name":"fanout-worker","brief":"shared hub check","tool_names":["Bash"]}`)
	if spawnRec.Code != http.StatusCreated {
		t.Fatalf("spawn status=%d body=%s", spawnRec.Code, spawnRec.Body.String())
	}
	var spawned struct {
		Agent db.RuntimeAgent `json:"agent"`
	}
	if err := json.Unmarshal(spawnRec.Body.Bytes(), &spawned); err != nil {
		t.Fatal(err)
	}
	sendRec := runtimeCall(s, http.MethodPost, task.ID, fmt.Sprint(spawned.Agent.ID), `{"client_id":"fanout-msg-1","body":"hello all 3 tabs"}`)
	if sendRec.Code != http.StatusCreated {
		t.Fatalf("send status=%d body=%s", sendRec.Code, sendRec.Body.String())
	}

	for i := range clientCount {
		var gotAgents, gotMsg bool
		for !(gotAgents && gotMsg) {
			f, err := readSSEFrame(ctxs[i], readers[i])
			if err != nil {
				t.Fatalf("client %d waiting for fanout (agents=%v msg=%v): %v", i, gotAgents, gotMsg, err)
			}
			switch f.Event {
			case "agents":
				if strings.Contains(f.Data, "fanout-worker") {
					gotAgents = true
				}
			case "messages":
				if strings.Contains(f.Data, "hello all 3 tabs") && f.ID != "" {
					gotMsg = true
				}
			}
		}
	}

	for i := range clientCount {
		cancels[i]()
		_, _ = io.Copy(io.Discard, resps[i].Body)
		_ = resps[i].Body.Close()
	}

	deadline := time.Now().Add(2 * time.Second)
	for hub.activeChannels() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("activeChannels=%d, want 0 after disconnect", hub.activeChannels())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTaskEventsBudgetSkippedWhenUnchangedOnWake(t *testing.T) {
	m, s := newTestServer(t)
	s.engine = NewEngine(m)

	origPoll := taskEventPollInterval
	origIdle := taskEventIdlePollInterval
	origPing := taskEventHeartbeatInterval
	taskEventPollInterval = 10 * time.Second
	taskEventIdlePollInterval = 10 * time.Second
	taskEventHeartbeatInterval = 30 * time.Second
	t.Cleanup(func() {
		taskEventPollInterval = origPoll
		taskEventIdlePollInterval = origIdle
		taskEventHeartbeatInterval = origPing
	})

	task, err := m.CreateTask("SSE budget query skip", "verify query cuts", nil, 0, 300)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })

	mux := http.NewServeMux()
	s.registerTaskEventRoutes(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/tasks/"+task.ID+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	for _, want := range []string{"agents", "messages", "budget"} {
		f, err := readSSEFrame(ctx, reader)
		if err != nil || f.Event != want {
			t.Fatalf("initial %s frame=%+v err=%v", want, f, err)
		}
	}

	hub := s.getTaskEventHub()
	if got := hub.budgetQueries.Load(); got != 1 {
		t.Fatalf("initial budgetQueries=%d, want 1", got)
	}

	// Non-budget wakes must not re-run ComputeTaskBudgetUsage.
	pollsBefore := hub.pollsExecuted.Load()
	s.notifyTaskEvents(task.ID)
	deadline := time.Now().Add(time.Second)
	for hub.pollsExecuted.Load() <= pollsBefore {
		if time.Now().After(deadline) {
			t.Fatal("wake poll did not execute")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := hub.budgetQueries.Load(); got != 1 {
		t.Fatalf("budgetQueries=%d after non-budget wake, want 1", got)
	}

	// Bumping budget version or LLM call generation triggers an immediate budget query.
	pollsBefore = hub.pollsExecuted.Load()
	s.bumpTaskBudgetVersion(task.ID)
	s.notifyTaskEvents(task.ID)
	deadline = time.Now().Add(time.Second)
	for hub.pollsExecuted.Load() <= pollsBefore {
		if time.Now().After(deadline) {
			t.Fatal("budget-version wake poll did not execute")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := hub.budgetQueries.Load(); got != 2 {
		t.Fatalf("budgetQueries=%d after bumpTaskBudgetVersion, want 2", got)
	}
}

func TestTaskEventsCatchupReSignalsUnreadMessages(t *testing.T) {
	origPoll := taskEventPollInterval
	origIdle := taskEventIdlePollInterval
	origPing := taskEventHeartbeatInterval
	taskEventPollInterval = 10 * time.Second
	taskEventIdlePollInterval = 10 * time.Second
	taskEventHeartbeatInterval = 30 * time.Second
	t.Cleanup(func() {
		taskEventPollInterval = origPoll
		taskEventIdlePollInterval = origIdle
		taskEventHeartbeatInterval = origPing
	})

	s := &Server{
		m: &Manager{
			dir:   t.TempDir(),
			tasks: map[string]*Task{"91": {ID: "91", ExpID: 91}},
		},
	}

	// Pre-seed a hub channel with ringBaseID=10 and maxMsgID=12 so a client
	// connecting at after=10 receives ring messages [11, 12], while a client
	// connecting at after=5 enters the DB catch-up path without stalling.
	hub := s.getTaskEventHub()
	pollCtx, pollCancel := context.WithCancel(context.Background())
	defer pollCancel()
	ch := &taskEventChannel{
		hub:             hub,
		taskID:          "91",
		runningInterval: 10 * time.Second,
		idleInterval:    10 * time.Second,
		subs:            map[*taskEventSub]struct{}{},
		hasAgents:       true,
		agentsVer:       1,
		agentsData:      []byte(`{"agents":[],"limits":{},"spawn_tools":[]}`),
		ringBaseID:      10,
		maxMsgID:        12,
		msgRing: []db.RuntimeMessage{
			{ID: 11, Body: "ring-11"},
			{ID: 12, Body: "ring-12"},
		},
		wake:      make(chan struct{}, 1),
		ready:     make(chan struct{}),
		stop:      make(chan struct{}),
		deletedCh: make(chan struct{}),
		done:      make(chan struct{}),
		cancel:    pollCancel,
	}
	close(ch.ready)
	close(ch.done)
	_ = pollCtx
	hub.mu.Lock()
	hub.channels["91"] = ch
	hub.mu.Unlock()

	mux := http.NewServeMux()
	s.registerTaskEventRoutes(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/tasks/91/events?after=10", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	if f, err := readSSEFrame(ctx, reader); err != nil || f.Event != "agents" {
		t.Fatalf("agents frame=%+v err=%v", f, err)
	}
	fMsgs, err := readSSEFrame(ctx, reader)
	if err != nil || fMsgs.Event != "messages" {
		t.Fatalf("messages frame=%+v err=%v", fMsgs, err)
	}
	if !strings.Contains(fMsgs.Data, "ring-11") || !strings.Contains(fMsgs.Data, "ring-12") {
		t.Fatalf("expected ring messages 11..12, got %s", fMsgs.Data)
	}
}

func TestTaskEventsPushesMessageStateTransitions(t *testing.T) {
	m, s := newTestServer(t)
	s.engine = NewEngine(m)

	origPoll := taskEventPollInterval
	origIdle := taskEventIdlePollInterval
	origPing := taskEventHeartbeatInterval
	taskEventPollInterval = 10 * time.Second
	taskEventIdlePollInterval = 10 * time.Second
	taskEventHeartbeatInterval = 30 * time.Second
	t.Cleanup(func() {
		taskEventPollInterval = origPoll
		taskEventIdlePollInterval = origIdle
		taskEventHeartbeatInterval = origPing
	})

	task, err := m.CreateTask("SSE message transitions", "verify queued delivered acknowledged push", nil, 0, 300)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(task.ID, DeleteTaskOptions{}) })

	mux := http.NewServeMux()
	s.registerTaskEventRoutes(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/tasks/"+task.ID+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	for _, want := range []string{"agents", "messages", "budget"} {
		f, err := readSSEFrame(ctx, reader)
		if err != nil || f.Event != want {
			t.Fatalf("initial %s frame=%+v err=%v", want, f, err)
		}
	}

	spawnRec := runtimeCall(s, http.MethodPost, task.ID, "", `{"client_id":"trans-spawn-1","name":"trans-worker","brief":"check transitions","tool_names":["Bash"]}`)
	if spawnRec.Code != http.StatusCreated {
		t.Fatalf("spawn status=%d body=%s", spawnRec.Code, spawnRec.Body.String())
	}
	var spawned struct {
		Agent db.RuntimeAgent `json:"agent"`
	}
	if err := json.Unmarshal(spawnRec.Body.Bytes(), &spawned); err != nil {
		t.Fatal(err)
	}

	sendRec := runtimeCall(s, http.MethodPost, task.ID, fmt.Sprint(spawned.Agent.ID), `{"client_id":"trans-msg-1","body":"track my state"}`)
	if sendRec.Code != http.StatusCreated {
		t.Fatalf("send status=%d body=%s", sendRec.Code, sendRec.Body.String())
	}
	var sent struct {
		Message db.RuntimeMessage `json:"message"`
	}
	if err := json.Unmarshal(sendRec.Body.Bytes(), &sent); err != nil {
		t.Fatal(err)
	}

	waitForMsgState := func(wantState string) {
		t.Helper()
		for {
			f, err := readSSEFrame(ctx, reader)
			if err != nil {
				t.Fatalf("waiting for message %d state=%q: %v", sent.Message.ID, wantState, err)
			}
			if f.Event != "messages" {
				continue
			}
			var page struct {
				Messages []db.RuntimeMessage `json:"messages"`
			}
			if err := json.Unmarshal([]byte(f.Data), &page); err != nil {
				t.Fatalf("unmarshal messages: %v", err)
			}
			for _, msg := range page.Messages {
				if msg.ID == sent.Message.ID && msg.State == wantState {
					return
				}
			}
		}
	}

	// 1. Initial queued message arrives over SSE.
	waitForMsgState(db.RuntimeMessageQueued)

	// 2. Claim intent & deliver message -> SSE pushes state="delivered".
	claim, err := task.Store.ClaimIntent(spawned.Agent.IntentID, "test-worker")
	if err != nil || claim == nil {
		t.Fatalf("ClaimIntent: %v", err)
	}
	actor := db.RuntimeActor{AgentID: spawned.Agent.ID, Generation: claim.Agent.Generation}
	if _, err := task.Store.DeliverRuntimeMessages(actor, 10); err != nil {
		t.Fatalf("DeliverRuntimeMessages: %v", err)
	}
	s.notifyTaskEvents(task.ID)
	waitForMsgState(db.RuntimeMessageDelivered)

	// 3. Acknowledge message -> SSE pushes state="acknowledged".
	if err := task.Store.AckRuntimeMessages(actor, []int64{sent.Message.ID}); err != nil {
		t.Fatalf("AckRuntimeMessages: %v", err)
	}
	s.notifyTaskEvents(task.ID)
	waitForMsgState(db.RuntimeMessageAcknowledged)
}

