// SPDX-License-Identifier: AGPL-3.0-or-later
// Task-scoped Server-Sent Events stream multiplexing durable agent roster,
// runtime IRC messages, and live budget telemetry over one connection.

package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
)

var (
	taskEventPollInterval      = 1500 * time.Millisecond
	taskEventHeartbeatInterval = 20 * time.Second
)

// registerTaskEventRoutes mounts the live task-events SSE stream. Task
// ownership is enforced by the global authorization middleware on
// /api/tasks/{id}/.
func (s *Server) registerTaskEventRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/tasks/{id}/events", s.streamTaskEvents)
}

func (s *Server) streamTaskEvents(w http.ResponseWriter, r *http.Request) {
	if s.m == nil {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	if s.engine != nil && s.engine.IsDeleting(t.ID) {
		writeErr(w, http.StatusConflict, errTaskBeingDeleted)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	after, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("after")), 10, 64)
	if after < 0 {
		after = 0
	}
	if le := strings.TrimSpace(r.Header.Get("Last-Event-ID")); le != "" {
		if n, err := strconv.ParseInt(le, 10, 64); err == nil && n > after {
			after = n
		}
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	writeEvent := func(event string, id int64, data []byte) {
		fmt.Fprintf(w, "event: %s\n", event)
		if id > 0 {
			fmt.Fprintf(w, "id: %d\n", id)
		}
		fmt.Fprintf(w, "data: %s\n\n", data)
		flusher.Flush()
	}

	ctx := r.Context()
	actor := db.RuntimeActor{Operator: operatorNameFrom(r)}

	var (
		lastAgentsDigest [32]byte
		hasAgentsDigest  bool
		lastBudgetDigest [32]byte
		hasBudgetDigest  bool
		lastMsgID        = after
	)

	// Push initial snapshots immediately so the client hydrates without waiting
	// for the first poll tick.
	if payload, digest, err := s.buildTaskAgentsEventPayload(t); err == nil {
		lastAgentsDigest = digest
		hasAgentsDigest = true
		writeEvent("agents", 0, payload)
	} else if ctx.Err() == nil {
		log.Printf("[task-events] task=%s initial agents: %v", t.ID, err)
	}

	if payload, nextAfter, count, err := s.buildTaskMessagesEventPayload(t, actor, lastMsgID); err == nil {
		lastMsgID = nextAfter
		var eventID int64
		if count > 0 {
			eventID = nextAfter
		}
		writeEvent("messages", eventID, payload)
	} else if ctx.Err() == nil {
		log.Printf("[task-events] task=%s initial messages: %v", t.ID, err)
	}

	if payload, digest, ok := s.buildTaskBudgetEventPayload(ctx, t); ok {
		lastBudgetDigest = digest
		hasBudgetDigest = true
		writeEvent("budget", 0, payload)
	}

	// Ensure response headers are flushed even if every initial query failed.
	flusher.Flush()

	poll := time.NewTicker(taskEventPollInterval)
	defer poll.Stop()
	ping := time.NewTicker(taskEventHeartbeatInterval)
	defer ping.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
			current, exists := s.m.Task(t.ID)
			if !exists || (s.engine != nil && s.engine.IsDeleting(t.ID)) {
				return
			}
			t = current

			if payload, digest, err := s.buildTaskAgentsEventPayload(t); err == nil {
				if !hasAgentsDigest || digest != lastAgentsDigest {
					lastAgentsDigest = digest
					hasAgentsDigest = true
					writeEvent("agents", 0, payload)
				}
			} else if ctx.Err() == nil {
				log.Printf("[task-events] task=%s poll agents: %v", t.ID, err)
			}

			if payload, nextAfter, count, err := s.buildTaskMessagesEventPayload(t, actor, lastMsgID); err == nil {
				if count > 0 {
					lastMsgID = nextAfter
					writeEvent("messages", nextAfter, payload)
				}
			} else if ctx.Err() == nil {
				log.Printf("[task-events] task=%s poll messages: %v", t.ID, err)
			}

			if payload, digest, ok := s.buildTaskBudgetEventPayload(ctx, t); ok {
				if !hasBudgetDigest || digest != lastBudgetDigest {
					lastBudgetDigest = digest
					hasBudgetDigest = true
					writeEvent("budget", 0, payload)
				}
			}
		case <-ping.C:
			pingData, _ := json.Marshal(map[string]int64{"ts": time.Now().Unix()})
			writeEvent("ping", 0, pingData)
		}
	}
}

func (s *Server) buildTaskAgentsEventPayload(t *Task) ([]byte, [32]byte, error) {
	entries := []runtimeAgentEntry{}
	if t.Store != nil {
		if _, err := t.Store.EnsureRuntimeCoordinator(); err != nil {
			return nil, [32]byte{}, err
		}
		rows, err := t.Store.ListRuntimeAgents()
		if err != nil {
			return nil, [32]byte{}, err
		}
		entries = make([]runtimeAgentEntry, 0, len(rows))
		for _, ag := range rows {
			entries = append(entries, runtimeAgentEntry{
				RuntimeAgent: ag,
				Summary: runtimeMessageSummary{
					Queued:       ag.QueuedMessages,
					Delivered:    ag.DeliveredMessages,
					Acknowledged: ag.Acknowledged,
				},
				LastAt: ag.LastMessageAt,
			})
		}
	}

	var tools []string
	if s.m != nil && s.m.pg != nil {
		cat := s.runtimeToolCatalogue()
		tools = make([]string, 0, len(cat))
		for name := range cat {
			tools = append(tools, name)
		}
	} else {
		tools = append([]string(nil), agent.WorkerAllowedToolNames()...)
	}
	sort.Strings(tools)

	payload, err := json.Marshal(map[string]any{
		"agents":      entries,
		"limits":      db.DefaultRuntimeLimits(),
		"spawn_tools": tools,
	})
	if err != nil {
		return nil, [32]byte{}, err
	}
	return payload, sha256.Sum256(payload), nil
}

func (s *Server) buildTaskMessagesEventPayload(t *Task, actor db.RuntimeActor, after int64) ([]byte, int64, int, error) {
	msgs := []db.RuntimeMessage{}
	if t.Store != nil {
		rows, err := t.Store.RuntimeMessages(actor, after, runtimeRosterPage)
		if err != nil {
			return nil, after, 0, err
		}
		if rows != nil {
			msgs = rows
		}
	}
	next := after
	for _, m := range msgs {
		if m.ID > next {
			next = m.ID
		}
	}
	payload, err := json.Marshal(map[string]any{
		"messages":   msgs,
		"next_after": next,
	})
	if err != nil {
		return nil, after, 0, err
	}
	return payload, next, len(msgs), nil
}

func (s *Server) buildTaskBudgetEventPayload(ctx context.Context, t *Task) ([]byte, [32]byte, bool) {
	if s.m == nil || s.m.pg == nil {
		return nil, [32]byte{}, false
	}
	usage, err := s.m.pg.ComputeTaskBudgetUsage(ctx, t.ExpID)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("[task-events] task=%s budget: %v", t.ID, err)
		}
		return nil, [32]byte{}, false
	}
	if usage == nil {
		return nil, [32]byte{}, false
	}
	payload, err := json.Marshal(usage)
	if err != nil {
		return nil, [32]byte{}, false
	}
	return payload, sha256.Sum256(payload), true
}
