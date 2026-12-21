// SPDX-License-Identifier: AGPL-3.0-or-later
// Task-scoped Server-Sent Events stream multiplexing durable agent roster,
// runtime IRC messages, and live budget telemetry over one shared per-task hub.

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
	"sync"
	"sync/atomic"
	"time"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
)

const (
	defaultTaskEventPollInterval       = 2500 * time.Millisecond
	defaultTaskEventIdlePollInterval   = 15 * time.Second
	defaultTaskEventBudgetFallbackTick = 30 * time.Second
	taskEventMessageRingCap            = 512
	taskEventPendingMsgCap             = 512
)

type taskMsgUpdate struct {
	seq uint64
	msg db.RuntimeMessage
}

var (
	taskEventPollInterval      = defaultTaskEventPollInterval
	taskEventIdlePollInterval  = defaultTaskEventIdlePollInterval
	taskEventHeartbeatInterval = 20 * time.Second

	hubRuntimeActor = db.RuntimeActor{Operator: "task-events-hub"}
)

type taskEventSub struct {
	notify chan struct{}
}

type taskEventChannel struct {
	hub                    *taskEventHub
	taskID                 string
	runningInterval        time.Duration
	idleInterval           time.Duration
	budgetFallbackInterval time.Duration

	// Producer-local state (touched only by ch.run).
	coordinatorEnsured bool
	lastLLMCallGen     int64
	lastBudgetGen      int64
	lastBudgetCheck    time.Time
	emittedMsgStatus   map[int64]string

	// Guarded by hub.mu.
	subs         map[*taskEventSub]struct{}
	closed       bool
	deleted      bool
	hasAgents    bool
	agentsVer    uint64
	agentsData   []byte
	agentsDigest [32]byte
	hasBudget    bool
	budgetVer    uint64
	budgetData   []byte
	budgetDigest [32]byte
	ringBaseID   int64
	maxMsgID     int64
	msgRing      []db.RuntimeMessage
	msgUpdateSeq uint64
	msgUpdates   []taskMsgUpdate

	// Lifecycle signaling.
	wake      chan struct{}
	ready     chan struct{}
	readyOnce sync.Once
	stop      chan struct{}
	deletedCh chan struct{}
	done      chan struct{}
	cancel    context.CancelFunc
}

type taskEventHub struct {
	s *Server

	mu        sync.Mutex
	channels  map[string]*taskEventChannel
	budgetGen map[string]int64

	producersStarted atomic.Int64
	pollsExecuted    atomic.Int64
	budgetQueries    atomic.Int64
}

func newTaskEventHub(s *Server) *taskEventHub {
	return &taskEventHub{
		s:         s,
		channels:  make(map[string]*taskEventChannel),
		budgetGen: make(map[string]int64),
	}
}

func (s *Server) getTaskEventHub() *taskEventHub {
	s.taskEventsMu.Lock()
	defer s.taskEventsMu.Unlock()
	if s.taskEvents == nil {
		s.taskEvents = newTaskEventHub(s)
	}
	return s.taskEvents
}

// bumpTaskBudgetVersion marks taskID's budget configuration dirty so active SSE
// producers recompute ComputeTaskBudgetUsage on their next wake even when no
// LLM call completed.
func (s *Server) bumpTaskBudgetVersion(taskID string) {
	if s == nil || taskID == "" {
		return
	}
	hub := s.getTaskEventHub()
	hub.mu.Lock()
	hub.budgetGen[taskID]++
	hub.mu.Unlock()
}

func (h *taskEventHub) budgetGeneration(taskID string) int64 {
	h.mu.Lock()
	v := h.budgetGen[taskID]
	h.mu.Unlock()
	return v
}

// notifyTaskEvents wakes any active SSE producer goroutine for taskID so
// mutations propagate to connected tabs without waiting for the fallback tick.
func (s *Server) notifyTaskEvents(taskID string) {
	if s == nil || taskID == "" {
		return
	}
	s.taskEventsMu.Lock()
	hub := s.taskEvents
	s.taskEventsMu.Unlock()
	if hub == nil {
		return
	}
	hub.notify(taskID)
}

func (h *taskEventHub) notify(taskID string) {
	h.mu.Lock()
	ch := h.channels[taskID]
	if ch != nil && !ch.closed {
		select {
		case ch.wake <- struct{}{}:
		default:
		}
	}
	h.mu.Unlock()
}

func (h *taskEventHub) activeChannels() int {
	h.mu.Lock()
	n := len(h.channels)
	h.mu.Unlock()
	return n
}

func (h *taskEventHub) subscriberCount(taskID string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	ch := h.channels[taskID]
	if ch == nil {
		return 0
	}
	return len(ch.subs)
}

func snapshotTaskEventIntervals() (running, idle time.Duration) {
	running = taskEventPollInterval
	if running <= 0 {
		running = defaultTaskEventPollInterval
	}
	idle = taskEventIdlePollInterval
	if idle <= 0 {
		idle = defaultTaskEventIdlePollInterval
	}
	// If a caller/test lowered taskEventPollInterval below the production
	// default, honor that cadence for idle tasks too so fast tests stay fast.
	if running < defaultTaskEventPollInterval && idle > running {
		idle = running
	}
	return running, idle
}

func (h *taskEventHub) subscribe(t *Task) (*taskEventChannel, *taskEventSub) {
	running, idle := snapshotTaskEventIntervals()
	sub := &taskEventSub{notify: make(chan struct{}, 1)}

	h.mu.Lock()
	ch := h.channels[t.ID]
	if ch != nil && !ch.closed {
		ch.subs[sub] = struct{}{}
		h.mu.Unlock()
		return ch, sub
	}

	baseCtx := context.Background()
	if h.s != nil && h.s.ctx != nil {
		baseCtx = h.s.ctx
	}
	pollCtx, pollCancel := context.WithCancel(baseCtx)
	budgetFallback := defaultTaskEventBudgetFallbackTick
	if running < defaultTaskEventPollInterval {
		budgetFallback = running * 2
	}
	ch = &taskEventChannel{
		hub:                    h,
		taskID:                 t.ID,
		runningInterval:        running,
		idleInterval:           idle,
		budgetFallbackInterval: budgetFallback,
		subs:                   map[*taskEventSub]struct{}{sub: {}},
		wake:                   make(chan struct{}, 1),
		ready:                  make(chan struct{}),
		stop:                   make(chan struct{}),
		deletedCh:              make(chan struct{}),
		done:                   make(chan struct{}),
		cancel:                 pollCancel,
	}
	h.channels[t.ID] = ch
	h.producersStarted.Add(1)
	h.mu.Unlock()

	go ch.run(pollCtx, t)
	return ch, sub
}

func (h *taskEventHub) unsubscribe(ch *taskEventChannel, sub *taskEventSub) {
	h.mu.Lock()
	delete(ch.subs, sub)
	var (
		waitDone chan struct{}
		cancelFn context.CancelFunc
	)
	if len(ch.subs) == 0 && !ch.closed {
		ch.closed = true
		if h.channels[ch.taskID] == ch {
			delete(h.channels, ch.taskID)
		}
		close(ch.stop)
		cancelFn = ch.cancel
		waitDone = ch.done
	}
	h.mu.Unlock()

	if cancelFn != nil {
		cancelFn()
	}
	if waitDone != nil {
		<-waitDone
	}
}

func (ch *taskEventChannel) markDeleted() {
	h := ch.hub
	h.mu.Lock()
	if !ch.deleted {
		ch.deleted = true
		close(ch.deletedCh)
	}
	if !ch.closed {
		ch.closed = true
		if h.channels[ch.taskID] == ch {
			delete(h.channels, ch.taskID)
		}
		close(ch.stop)
	}
	for sub := range ch.subs {
		select {
		case sub.notify <- struct{}{}:
		default:
		}
	}
	h.mu.Unlock()
}

func (ch *taskEventChannel) nextInterval(t *Task) time.Duration {
	if ch.hub.s.isTaskEventActive(t) {
		return ch.runningInterval
	}
	return ch.idleInterval
}

func (ch *taskEventChannel) run(ctx context.Context, initialTask *Task) {
	defer close(ch.done)
	defer ch.readyOnce.Do(func() { close(ch.ready) })

	current, ok := ch.pollInitial(ctx, initialTask)
	ch.readyOnce.Do(func() { close(ch.ready) })
	if !ok {
		return
	}

	timer := time.NewTimer(ch.nextInterval(current))
	defer timer.Stop()

	for {
		select {
		case <-ch.stop:
			return
		case <-ctx.Done():
			select {
			case <-ch.stop:
			default:
				ch.markDeleted()
			}
			return
		case <-timer.C:
			nextTask, alive := ch.pollIncremental(ctx, true)
			if !alive {
				return
			}
			timer.Reset(ch.nextInterval(nextTask))
		case <-ch.wake:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			nextTask, alive := ch.pollIncremental(ctx, false)
			if !alive {
				return
			}
			timer.Reset(ch.nextInterval(nextTask))
		}
	}
}

func (ch *taskEventChannel) pollInitial(ctx context.Context, fallback *Task) (*Task, bool) {
	s := ch.hub.s
	t, exists := s.m.Task(ch.taskID)
	if !exists || (s.engine != nil && s.engine.IsDeleting(ch.taskID)) {
		ch.markDeleted()
		return nil, false
	}
	if t == nil {
		t = fallback
	}

	ch.hub.pollsExecuted.Add(1)

	agentsPayload, agentsDigest, agentsErr := s.buildTaskAgentsEventPayload(t, !ch.coordinatorEnsured)
	if agentsErr == nil && t.Store != nil {
		ch.coordinatorEnsured = true
	}

	curLLMGen := int64(0)
	if s.engine != nil {
		curLLMGen = s.engine.llmCallGeneration(t.ID)
	}
	curBudgetGen := ch.hub.budgetGeneration(t.ID)
	budgetPayload, budgetDigest, budgetOK := ch.queryBudget(ctx, t)
	if budgetOK {
		ch.lastLLMCallGen = curLLMGen
		ch.lastBudgetGen = curBudgetGen
		ch.lastBudgetCheck = time.Now()
	}

	var maxID int64
	if t.Store != nil && s.m != nil && s.m.pg != nil {
		_ = s.m.pg.QueryRowContext(ctx,
			`SELECT COALESCE(MAX(id), 0) FROM runtime_agent_messages WHERE exploration_id=$1`,
			t.ExpID,
		).Scan(&maxID)
		if maxID > 0 {
			rows, qerr := s.m.pg.QueryContext(ctx,
				`SELECT id, state FROM runtime_agent_messages WHERE exploration_id=$1 AND state IN ($2,$3) ORDER BY id DESC LIMIT $4`,
				t.ExpID, db.RuntimeMessageQueued, db.RuntimeMessageDelivered, taskEventPendingMsgCap,
			)
			if qerr == nil {
				for rows.Next() {
					var (
						id    int64
						state string
					)
					if err := rows.Scan(&id, &state); err == nil {
						ch.trackPendingMsgState(id, state)
					}
				}
				_ = rows.Close()
			}
		}
	}

	h := ch.hub
	h.mu.Lock()
	if agentsErr == nil {
		ch.hasAgents = true
		ch.agentsDigest = agentsDigest
		ch.agentsData = agentsPayload
		ch.agentsVer = 1
	}
	if budgetOK {
		ch.hasBudget = true
		ch.budgetDigest = budgetDigest
		ch.budgetData = budgetPayload
		ch.budgetVer = 1
	}
	ch.ringBaseID = maxID
	ch.maxMsgID = maxID
	h.mu.Unlock()

	if agentsErr != nil && ctx.Err() == nil {
		log.Printf("[task-events] task=%s initial agents: %v", t.ID, agentsErr)
	}
	return t, true
}

func (ch *taskEventChannel) queryBudget(ctx context.Context, t *Task) ([]byte, [32]byte, bool) {
	s := ch.hub.s
	if s.m == nil || s.m.pg == nil {
		return nil, [32]byte{}, false
	}
	ch.hub.budgetQueries.Add(1)
	return s.buildTaskBudgetEventPayload(ctx, t)
}

func isPendingMessageState(state string) bool {
	return state == db.RuntimeMessageQueued || state == db.RuntimeMessageDelivered
}

func (ch *taskEventChannel) trackPendingMsgState(id int64, state string) {
	if id <= 0 {
		return
	}
	if !isPendingMessageState(state) {
		delete(ch.emittedMsgStatus, id)
		return
	}
	if ch.emittedMsgStatus == nil {
		ch.emittedMsgStatus = make(map[int64]string)
	}
	if _, exists := ch.emittedMsgStatus[id]; !exists && len(ch.emittedMsgStatus) >= taskEventPendingMsgCap {
		var oldestID int64
		for k := range ch.emittedMsgStatus {
			if oldestID == 0 || k < oldestID {
				oldestID = k
			}
		}
		if oldestID != 0 {
			delete(ch.emittedMsgStatus, oldestID)
		}
	}
	ch.emittedMsgStatus[id] = state
}

func (ch *taskEventChannel) pollRuntimeMessages(t *Task, prevMaxMsgID int64) (newMsgs, updatedMsgs []db.RuntimeMessage, err error) {
	if t.Store == nil {
		return nil, nil, nil
	}
	if len(ch.emittedMsgStatus) == 0 {
		newMsgs, err = t.Store.RuntimeMessages(hubRuntimeActor, prevMaxMsgID, runtimeRosterPage)
		if err != nil {
			return nil, nil, err
		}
		for _, m := range newMsgs {
			ch.trackPendingMsgState(m.ID, m.State)
		}
		return newMsgs, nil, nil
	}

	var minTracked int64
	for id := range ch.emittedMsgStatus {
		if minTracked == 0 || id < minTracked {
			minTracked = id
		}
	}

	cursor := minTracked - 1
	const maxPendingScanPages = 10
	for range maxPendingScanPages {
		page, perr := t.Store.RuntimeMessages(hubRuntimeActor, cursor, runtimeRosterPage)
		if perr != nil {
			return nil, nil, perr
		}
		if len(page) == 0 {
			cursor = prevMaxMsgID
			break
		}
		for _, m := range page {
			if m.ID <= prevMaxMsgID {
				if prevState, tracked := ch.emittedMsgStatus[m.ID]; tracked && m.State != prevState {
					updatedMsgs = append(updatedMsgs, m)
					ch.trackPendingMsgState(m.ID, m.State)
				}
			} else {
				newMsgs = append(newMsgs, m)
				ch.trackPendingMsgState(m.ID, m.State)
			}
		}
		lastID := page[len(page)-1].ID
		cursor = lastID
		if len(page) < runtimeRosterPage || lastID > prevMaxMsgID {
			break
		}
	}
	if cursor < prevMaxMsgID {
		tail, terr := t.Store.RuntimeMessages(hubRuntimeActor, prevMaxMsgID, runtimeRosterPage)
		if terr != nil {
			return nil, updatedMsgs, terr
		}
		for _, m := range tail {
			newMsgs = append(newMsgs, m)
			ch.trackPendingMsgState(m.ID, m.State)
		}
	}
	return newMsgs, updatedMsgs, nil
}

func (ch *taskEventChannel) pollIncremental(ctx context.Context, fromTimer bool) (*Task, bool) {
	s := ch.hub.s
	t, exists := s.m.Task(ch.taskID)
	if !exists || (s.engine != nil && s.engine.IsDeleting(ch.taskID)) {
		ch.markDeleted()
		return nil, false
	}

	ch.hub.pollsExecuted.Add(1)

	h := ch.hub
	h.mu.Lock()
	prevMaxMsgID := ch.maxMsgID
	hasBudget := ch.hasBudget
	h.mu.Unlock()

	agentsPayload, agentsDigest, agentsErr := s.buildTaskAgentsEventPayload(t, !ch.coordinatorEnsured)
	if agentsErr == nil && t.Store != nil {
		ch.coordinatorEnsured = true
	}
	newMsgs, updatedMsgs, msgsErr := ch.pollRuntimeMessages(t, prevMaxMsgID)

	curLLMGen := int64(0)
	if s.engine != nil {
		curLLMGen = s.engine.llmCallGeneration(t.ID)
	}
	curBudgetGen := h.budgetGeneration(t.ID)
	needBudget := !hasBudget || curLLMGen != ch.lastLLMCallGen || curBudgetGen != ch.lastBudgetGen
	if !needBudget && fromTimer && ch.budgetFallbackInterval > 0 && time.Since(ch.lastBudgetCheck) >= ch.budgetFallbackInterval {
		needBudget = true
	}
	var (
		budgetPayload []byte
		budgetDigest  [32]byte
		budgetOK      bool
	)
	if needBudget {
		budgetPayload, budgetDigest, budgetOK = ch.queryBudget(ctx, t)
		if budgetOK {
			ch.lastLLMCallGen = curLLMGen
			ch.lastBudgetGen = curBudgetGen
			ch.lastBudgetCheck = time.Now()
		}
	}

	h.mu.Lock()
	changed := false
	if agentsErr == nil && (!ch.hasAgents || agentsDigest != ch.agentsDigest) {
		ch.hasAgents = true
		ch.agentsDigest = agentsDigest
		ch.agentsData = agentsPayload
		ch.agentsVer++
		changed = true
	}
	if msgsErr == nil && len(updatedMsgs) > 0 {
		for _, m := range updatedMsgs {
			for i := range ch.msgRing {
				if ch.msgRing[i].ID == m.ID {
					ch.msgRing[i] = m
					break
				}
			}
			ch.msgUpdateSeq++
			ch.msgUpdates = append(ch.msgUpdates, taskMsgUpdate{seq: ch.msgUpdateSeq, msg: m})
		}
		if len(ch.msgUpdates) > taskEventMessageRingCap {
			drop := len(ch.msgUpdates) - taskEventMessageRingCap
			trimmed := make([]taskMsgUpdate, taskEventMessageRingCap)
			copy(trimmed, ch.msgUpdates[drop:])
			ch.msgUpdates = trimmed
		}
		changed = true
	}
	if msgsErr == nil && len(newMsgs) > 0 {
		for _, m := range newMsgs {
			if m.ID > ch.maxMsgID {
				ch.msgRing = append(ch.msgRing, m)
				ch.maxMsgID = m.ID
			}
		}
		if len(ch.msgRing) > taskEventMessageRingCap {
			drop := len(ch.msgRing) - taskEventMessageRingCap
			ch.ringBaseID = ch.msgRing[drop-1].ID
			trimmed := make([]db.RuntimeMessage, taskEventMessageRingCap)
			copy(trimmed, ch.msgRing[drop:])
			ch.msgRing = trimmed
		}
		changed = true
	}
	if budgetOK && (!ch.hasBudget || budgetDigest != ch.budgetDigest) {
		ch.hasBudget = true
		ch.budgetDigest = budgetDigest
		ch.budgetData = budgetPayload
		ch.budgetVer++
		changed = true
	}
	if changed {
		for sub := range ch.subs {
			select {
			case sub.notify <- struct{}{}:
			default:
			}
		}
	}
	h.mu.Unlock()

	if agentsErr != nil && ctx.Err() == nil {
		log.Printf("[task-events] task=%s poll agents: %v", t.ID, agentsErr)
	}
	if msgsErr != nil && ctx.Err() == nil {
		log.Printf("[task-events] task=%s poll messages: %v", t.ID, msgsErr)
	}
	return t, true
}

func (s *Server) isTaskEventActive(t *Task) bool {
	if s == nil || t == nil {
		return false
	}
	if s.engine != nil && s.resolvedTaskStatus(t) == "running" {
		return true
	}
	s.chatMu.Lock()
	busy := s.chatBusy[t.ID]
	s.chatMu.Unlock()
	return busy
}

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
	if actor.Operator == "" {
		actor = hubRuntimeActor
	}

	hub := s.getTaskEventHub()
	ch, sub := hub.subscribe(t)
	defer hub.unsubscribe(ch, sub)

	select {
	case <-ch.ready:
	case <-ch.deletedCh:
		return
	case <-ctx.Done():
		return
	}

	var (
		sentAgentsVer uint64
		sentBudgetVer uint64
		lastMsgID     = after
		lastUpdateSeq uint64
	)

	// Initial snapshot hydration from the shared channel state.
	var (
		initAgents     []byte
		initBudget     []byte
		initRingMsgs   []db.RuntimeMessage
		needInitialDB  bool
		alreadyDeleted bool
	)
	hub.mu.Lock()
	alreadyDeleted = ch.deleted
	if !alreadyDeleted {
		if ch.hasAgents {
			sentAgentsVer = ch.agentsVer
			initAgents = ch.agentsData
		}
		if ch.hasBudget {
			sentBudgetVer = ch.budgetVer
			initBudget = ch.budgetData
		}
		lastUpdateSeq = ch.msgUpdateSeq
		if lastMsgID < ch.ringBaseID {
			needInitialDB = true
		} else if ch.maxMsgID > lastMsgID {
			for _, m := range ch.msgRing {
				if m.ID > lastMsgID {
					initRingMsgs = append(initRingMsgs, m)
				}
			}
		}
	}
	hub.mu.Unlock()
	if alreadyDeleted {
		return
	}

	if initAgents != nil {
		writeEvent("agents", 0, initAgents)
	}

	if needInitialDB {
		if payload, nextAfter, count, err := s.buildTaskMessagesEventPayload(t, actor, lastMsgID); err == nil {
			prevLast := lastMsgID
			lastMsgID = nextAfter
			var eventID int64
			if count > 0 {
				eventID = nextAfter
			}
			writeEvent("messages", eventID, payload)
			hub.mu.Lock()
			moreUnread := !ch.deleted && lastMsgID < ch.maxMsgID
			hub.mu.Unlock()
			if count == runtimeRosterPage || (nextAfter > prevLast && moreUnread) {
				select {
				case sub.notify <- struct{}{}:
				default:
				}
			}
		} else if ctx.Err() == nil {
			log.Printf("[task-events] task=%s initial messages: %v", t.ID, err)
		}
	} else {
		if payload, nextAfter, err := marshalTaskMessagesPayload(initRingMsgs, lastMsgID); err == nil {
			lastMsgID = nextAfter
			var eventID int64
			if len(initRingMsgs) > 0 {
				eventID = nextAfter
			}
			writeEvent("messages", eventID, payload)
		}
	}

	if initBudget != nil {
		writeEvent("budget", 0, initBudget)
	}

	// Ensure response headers are flushed even if every initial query failed.
	flusher.Flush()

	ping := time.NewTicker(taskEventHeartbeatInterval)
	defer ping.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ch.deletedCh:
			return
		case <-sub.notify:
			var (
				sendAgents   []byte
				sendBudget   []byte
				ringMsgs     []db.RuntimeMessage
				stateUpdates []db.RuntimeMessage
				needDBPage   bool
				isDeleted    bool
			)
			hub.mu.Lock()
			isDeleted = ch.deleted
			if !isDeleted {
				if ch.hasAgents && ch.agentsVer != sentAgentsVer {
					sentAgentsVer = ch.agentsVer
					sendAgents = ch.agentsData
				}
				if ch.msgUpdateSeq > lastUpdateSeq {
					seen := make(map[int64]int)
					for _, u := range ch.msgUpdates {
						if u.seq <= lastUpdateSeq || u.msg.ID > lastMsgID {
							continue
						}
						if idx, ok := seen[u.msg.ID]; ok {
							stateUpdates[idx] = u.msg
						} else {
							seen[u.msg.ID] = len(stateUpdates)
							stateUpdates = append(stateUpdates, u.msg)
						}
					}
					lastUpdateSeq = ch.msgUpdateSeq
				}
				if ch.maxMsgID > lastMsgID {
					if lastMsgID >= ch.ringBaseID {
						for _, m := range ch.msgRing {
							if m.ID > lastMsgID {
								ringMsgs = append(ringMsgs, m)
							}
						}
					} else {
						needDBPage = true
					}
				}
				if ch.hasBudget && ch.budgetVer != sentBudgetVer {
					sentBudgetVer = ch.budgetVer
					sendBudget = ch.budgetData
				}
			}
			hub.mu.Unlock()
			if isDeleted {
				return
			}

			if sendAgents != nil {
				writeEvent("agents", 0, sendAgents)
			}
			if needDBPage {
				if len(stateUpdates) > 0 {
					if payload, nextAfter, err := marshalTaskMessagesPayload(stateUpdates, lastMsgID); err == nil {
						writeEvent("messages", nextAfter, payload)
					}
				}
				if current, exists := s.m.Task(t.ID); exists {
					t = current
					if payload, nextAfter, count, err := s.buildTaskMessagesEventPayload(t, actor, lastMsgID); err == nil {
						if count > 0 {
							prevLast := lastMsgID
							lastMsgID = nextAfter
							writeEvent("messages", nextAfter, payload)
							hub.mu.Lock()
							moreUnread := !ch.deleted && lastMsgID < ch.maxMsgID
							hub.mu.Unlock()
							if count == runtimeRosterPage || (nextAfter > prevLast && moreUnread) {
								select {
								case sub.notify <- struct{}{}:
								default:
								}
							}
						}
					} else if ctx.Err() == nil {
						log.Printf("[task-events] task=%s catchup messages: %v", t.ID, err)
					}
				}
			} else if len(stateUpdates) > 0 || len(ringMsgs) > 0 {
				batch := make([]db.RuntimeMessage, 0, len(stateUpdates)+len(ringMsgs))
				batch = append(batch, stateUpdates...)
				batch = append(batch, ringMsgs...)
				if payload, nextAfter, err := marshalTaskMessagesPayload(batch, lastMsgID); err == nil {
					lastMsgID = nextAfter
					writeEvent("messages", nextAfter, payload)
				}
			}
			if sendBudget != nil {
				writeEvent("budget", 0, sendBudget)
			}
		case <-ping.C:
			pingData, _ := json.Marshal(map[string]int64{"ts": time.Now().Unix()})
			writeEvent("ping", 0, pingData)
		}
	}
}

func marshalTaskMessagesPayload(msgs []db.RuntimeMessage, after int64) ([]byte, int64, error) {
	if msgs == nil {
		msgs = []db.RuntimeMessage{}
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
		return nil, after, err
	}
	return payload, next, nil
}

func (s *Server) buildTaskAgentsEventPayload(t *Task, ensureCoordinator bool) ([]byte, [32]byte, error) {
	entries := []runtimeAgentEntry{}
	if t.Store != nil {
		if ensureCoordinator {
			if _, err := t.Store.EnsureRuntimeCoordinator(); err != nil {
				return nil, [32]byte{}, err
			}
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
	payload, next, err := marshalTaskMessagesPayload(msgs, after)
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
