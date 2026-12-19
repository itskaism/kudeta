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
