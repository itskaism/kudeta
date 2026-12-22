// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
)

func TestBroadcasterPublishOmitsIDForEphemeralProgress(t *testing.T) {
	b := NewBroadcaster()
	ch, unsub := b.SubscribeSSE("task-1")
	defer unsub()

	b.Publish("task-1", db.Activity{ID: 12, Kind: "tool_use", Tool: "Bash", Summary: "ls"})
	b.Publish("task-1", db.Activity{ID: 0, Kind: "progress", Tool: "Bash", ToolUseID: "tu_1", Summary: "running", Detail: "running\n"})
	b.Publish("task-1", db.Activity{ID: 99, Kind: "progress", Tool: "Bash", ToolUseID: "tu_1", Summary: "still running"})
	b.Publish("task-1", db.Activity{ID: 0, Kind: "text", Summary: "ephemeral"})

	readFrame := func() string {
		t.Helper()
		select {
		case ev := <-ch:
			return string(ev.SSEFrame)
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for SSE frame")
			return ""
		}
	}

	persisted := readFrame()
	if !strings.HasPrefix(persisted, "id: 12\ndata: ") || !strings.HasSuffix(persisted, "\n\n") {
		t.Fatalf("persisted frame = %q", persisted)
	}
	for i := 0; i < 3; i++ {
		frame := readFrame()
		if strings.Contains(frame, "id:") {
			t.Fatalf("ephemeral frame %d must not include id line: %q", i, frame)
		}
		if !strings.HasPrefix(frame, "data: ") || !strings.HasSuffix(frame, "\n\n") {
			t.Fatalf("ephemeral frame %d bad format: %q", i, frame)
		}
	}
}

func TestEngineEmitActivityProgressBypassesPersistence(t *testing.T) {
	e := NewEngine(nil)
	task := &Task{ID: "7", Store: nil}

	ch, unsub := e.Broadcaster().SubscribeSSE(task.ID)
	defer unsub()

	got := e.emitActivity(task, db.Activity{
		ID:        55,
		Kind:      "progress",
		Tool:      "Bash",
		ToolUseID: "tu_9",
		Summary:   "line 1",
		Detail:    "line 1\nline 2",
	})
	if got.ID != 0 {
		t.Fatalf("progress ID = %d, want 0", got.ID)
	}
	if got.CreatedAt.IsZero() {
		t.Fatal("progress CreatedAt was not populated")
	}
	if e.LastActivity(task.ID) == 0 {
		t.Fatal("LastActivity was not touched")
	}

	select {
	case ev := <-ch:
		frame := string(ev.SSEFrame)
		if strings.Contains(frame, "id:") {
			t.Fatalf("progress SSE frame must omit id line: %q", frame)
		}
		if ev.Activity.Kind != "progress" || ev.Activity.Detail != "line 1\nline 2" {
			t.Fatalf("unexpected broadcast activity: %+v", ev.Activity)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for progress broadcast")
	}
}

type sseMessage struct {
	id   string
	data ActivityDTO
}

func readSSEMessages(t *testing.T, resp *http.Response, count int) []sseMessage {
	t.Helper()
	type result struct {
		msgs []sseMessage
		err  error
	}
	done := make(chan result, 1)
	go func() {
		scanner := bufio.NewScanner(resp.Body)
		var (
			msgs []sseMessage
			cur  sseMessage
		)
		for scanner.Scan() {
			line := scanner.Text()
			if line == "" {
				if cur.data.Kind != "" {
					msgs = append(msgs, cur)
					cur = sseMessage{}
					if len(msgs) >= count {
						done <- result{msgs: msgs}
						return
					}
				}
				continue
			}
			if strings.HasPrefix(line, "id: ") {
				cur.id = strings.TrimPrefix(line, "id: ")
			} else if strings.HasPrefix(line, "data: ") {
				raw := strings.TrimPrefix(line, "data: ")
				if err := json.Unmarshal([]byte(raw), &cur.data); err != nil {
					done <- result{err: err}
					return
				}
			}
		}
		done <- result{msgs: msgs, err: scanner.Err()}
	}()

	select {
	case res := <-done:
		if res.err != nil {
			t.Fatalf("read SSE stream: %v", res.err)
		}
		if len(res.msgs) != count {
			t.Fatalf("got %d SSE messages, want %d: %+v", len(res.msgs), count, res.msgs)
		}
		return res.msgs
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %d SSE messages", count)
		return nil
	}
}

func newProgressStreamTestServer(taskID string) (*Server, *httptest.Server) {
	m := &Manager{
		tasks: map[string]*Task{
			taskID: {ID: taskID},
		},
	}
	e := NewEngine(m)
	s := &Server{m: m, engine: e}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/exploration/activity/stream", s.streamActivity)
	return s, httptest.NewServer(mux)
}

func TestStreamActivityProgressForwardsPastSinceWithoutResettingCursor(t *testing.T) {
	s, ts := newProgressStreamTestServer("42")
	defer ts.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/exploration/activity/stream?task=42&since=10", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	// Publish ephemeral progress (ID=0 <= since=10), a stale persisted event (ID=8 <= 10),
	// and a fresh persisted event (ID=11 > 10).
	task := s.m.ResolveTask("42")
	s.engine.emitActivity(task, db.Activity{Kind: "progress", Tool: "Bash", ToolUseID: "tu_1", Summary: "chunk 1", Detail: "chunk 1\n"})
	s.engine.Broadcaster().Publish("42", db.Activity{ID: 8, Kind: "text", Summary: "stale", CreatedAt: time.Now()})
	s.engine.Broadcaster().Publish("42", db.Activity{ID: 11, Kind: "tool_result", Tool: "Bash", Summary: "done", CreatedAt: time.Now()})

	msgs := readSSEMessages(t, resp, 2)
	cancel()

	if msgs[0].id != "" || msgs[0].data.Kind != "progress" || msgs[0].data.Detail != "chunk 1\n" {
		t.Fatalf("first message = %+v, want progress without id", msgs[0])
	}
	if msgs[1].id != "11" || msgs[1].data.Kind != "tool_result" || msgs[1].data.Seq != 11 {
		t.Fatalf("second message = %+v, want persisted id=11 (stale id=8 must be skipped)", msgs[1])
	}
}

func TestStreamActivityProgressHonorsIntentFilter(t *testing.T) {
	s, ts := newProgressStreamTestServer("42")
	defer ts.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/exploration/activity/stream?task=42&since=20&intent=55", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	otherIntent := int64(99)
	targetIntent := int64(55)
	task := s.m.ResolveTask("42")

	// These two must be filtered out by intent=55.
	s.engine.emitActivity(task, db.Activity{Kind: "progress", Summary: "no node id", Detail: "no node id"})
	s.engine.emitActivity(task, db.Activity{Kind: "progress", NodeID: &otherIntent, Summary: "other intent", Detail: "other intent"})
	// These two belong to intent=55 and must pass through.
	s.engine.emitActivity(task, db.Activity{Kind: "progress", NodeID: &targetIntent, Tool: "Bash", ToolUseID: "tu_55", Summary: "matching chunk", Detail: "matching chunk"})
	s.engine.Broadcaster().Publish("42", db.Activity{ID: 21, Kind: "text", NodeID: &targetIntent, Summary: "after progress", CreatedAt: time.Now()})

	msgs := readSSEMessages(t, resp, 2)
	cancel()

	if msgs[0].id != "" || msgs[0].data.Kind != "progress" || msgs[0].data.IntentID != "55" || msgs[0].data.Detail != "matching chunk" {
		t.Fatalf("first message = %+v, want intent=55 progress without id", msgs[0])
	}
	if msgs[1].id != "21" || msgs[1].data.Kind != "text" || msgs[1].data.IntentID != "55" {
		t.Fatalf("second message = %+v, want intent=55 persisted id=21", msgs[1])
	}
}
