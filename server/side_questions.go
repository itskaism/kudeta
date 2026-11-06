// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/llmrec"
	"github.com/itskaism/kudeta/sidequestion"
)

const (
	sideAskTimeout     = 120 * time.Second
	sideFlushInterval  = 250 * time.Millisecond
	sideRunLimit       = 4
	sideHistoryPage    = 21
	sideHistoryVisible = 20
	sideQuestionRunes  = 4000
	sideBodyBytes      = 32 << 10
)

type sideRun struct {
	key    string
	parent sidequestion.Parent
	cancel context.CancelFunc
	done   chan struct{}
}

// sideQuestionState keeps transient checkpoint and run state. mu guards the
// maps; commands serializes admission/clear only, never model inference.
type sideQuestionState struct {
	mu           sync.Mutex
	commands     sync.Mutex
	pending      map[string]sidequestion.Snapshot
	latest       map[string]sidequestion.Snapshot
	seen         map[string][2]int64
	runs         map[string]sideRun
	done         chan struct{}
	outputTokens int
}

// sideModel fingerprints the persisted model config so a later request can tell
// whether the profile it references still resolves to the same provider.
func sideModel(cfg agent.Config, id int64, name string) sidequestion.Model {
	fingerprint, _ := json.Marshal([]any{
		cfg.Format, cfg.BaseURL, cfg.Model, cfg.ThinkingType, cfg.ReasoningEffort,
		cfg.Stream, cfg.MaxTokensField, cfg.SessionHeaderKey,
	})
	sum := sha256.Sum256(fingerprint)
	return sidequestion.Model{
		ProfileID: id, Name: name, Format: string(cfg.Format), Model: cfg.Model,
		Identity: hex.EncodeToString(sum[:]), Streaming: cfg.Stream,
		WindowTokens: cfg.CompactionWindow(),
	}
}

func bindSideProvider(provider llm.Provider, cfg agent.Config, id int64, name string) llm.Provider {
	return sidequestion.Bind(provider, sideModel(cfg, id, name))
}

func (s *Server) initSideQuestions() {
	s.side = &sideQuestionState{
		pending: map[string]sidequestion.Snapshot{}, latest: map[string]sidequestion.Snapshot{},
		seen: map[string][2]int64{}, runs: map[string]sideRun{}, done: make(chan struct{}),
	}
	if configured, err := strconv.Atoi(os.Getenv("KUDETA_BTW_MAX_OUTPUT_TOKENS")); err == nil && configured >= 256 && configured <= 32768 {
		s.side.outputTokens = configured
	}
	if s.m.pg == nil {
		close(s.side.done)
		return
	}
	if err := s.m.pg.InterruptSideRequests(s.ctx); err != nil {
		log.Printf("[btw] recover: %v", err)
	}
	s.ctx = sidequestion.WithPublisher(s.ctx, func(snapshot sidequestion.Snapshot) {
		s.side.mu.Lock()
		defer s.side.mu.Unlock()
		key := snapshot.Parent.Key()
		if previous, ok := s.side.seen[key]; ok &&
			(previous[0] > snapshot.RunID || previous[0] == snapshot.RunID && previous[1] >= snapshot.Version) {
			return
		}
		s.side.latest[key] = snapshot
		s.side.seen[key] = [2]int64{snapshot.RunID, snapshot.Version}
		s.side.pending[key] = snapshot
	})
	go func() {
		defer close(s.side.done)
		ticker := time.NewTicker(sideFlushInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				s.flushSideSnapshots()
			case <-s.ctx.Done():
				s.flushSideSnapshots()
				return
			}
		}
	}()
}

// flushSideSnapshots persists each queued checkpoint. A failed write is queued
// again only while no newer checkpoint has replaced it.
func (s *Server) flushSideSnapshots() {
	if s.side == nil || s.m.pg == nil {
		return
	}
	s.side.commands.Lock()
	defer s.side.commands.Unlock()
	s.side.mu.Lock()
	pending := s.side.pending
	s.side.pending = map[string]sidequestion.Snapshot{}
	s.side.mu.Unlock()
	for key, snapshot := range pending {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err := s.m.pg.SaveSideSnapshot(ctx, snapshot)
		cancel()
		s.side.mu.Lock()
		if err == nil || errors.Is(err, db.ErrSideParentGone) {
			if current, ok := s.side.latest[key]; ok && current.RunID == snapshot.RunID && current.Version == snapshot.Version {
				delete(s.side.latest, key)
			}
		} else if newer, queued := s.side.pending[key]; !queued ||
			newer.RunID < snapshot.RunID || newer.RunID == snapshot.RunID && newer.Version < snapshot.Version {
			s.side.pending[key] = snapshot
		}
		s.side.mu.Unlock()
		if err != nil && !errors.Is(err, db.ErrSideParentGone) {
			log.Printf("[btw] checkpoint persistence: %v", err)
		}
	}
}

func (s *Server) sideSnapshot(ctx context.Context, parent sidequestion.Parent) (*sidequestion.Snapshot, error) {
	s.side.mu.Lock()
	snapshot, ok := s.side.latest[parent.Key()]
	s.side.mu.Unlock()
	if ok {
		return &snapshot, nil
	}
	return s.m.pg.SideSnapshot(ctx, parent.Key())
}

func (s *Server) cancelSideWhere(matches func(sidequestion.Parent) bool) []<-chan struct{} {
	if s.side == nil {
		return nil
	}
	s.side.mu.Lock()
	defer s.side.mu.Unlock()
	var settled []<-chan struct{}
	for _, run := range s.side.runs {
		if matches(run.parent) {
			run.cancel()
			settled = append(settled, run.done)
		}
	}
	return settled
}

// drainTaskSideQuestions runs after the task admission barrier closes and must
// observe final persistence before the archive snapshot is taken.
func (s *Server) drainTaskSideQuestions(ctx context.Context, taskID string) error {
	if s.side == nil {
		return nil
	}
	id, _ := strconv.ParseInt(taskID, 10, 64)
	s.side.commands.Lock()
	settled := s.cancelSideWhere(func(parent sidequestion.Parent) bool { return parent.TaskID == id })
	s.side.commands.Unlock()
	for _, done := range settled {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.flushSideSnapshots()
	s.side.mu.Lock()
	defer s.side.mu.Unlock()
	for _, snapshot := range s.side.pending {
		if snapshot.Parent.TaskID == id {
			return errors.New(sideErrCtxNotSaved)
		}
	}
	return nil
}

func (s *Server) cancelWorkerSide(taskID string, expID, iid int64) {
	if s.side == nil {
		return
	}
	id, _ := strconv.ParseInt(taskID, 10, 64)
	parent := sidequestion.Parent{TaskID: id, ExplorationID: expID, IntentID: iid}
	s.side.commands.Lock()
	defer s.side.commands.Unlock()
	s.cancelSideWhere(func(candidate sidequestion.Parent) bool { return candidate == parent })
}

// sideProvider resolves the persisted model reference, revalidating its
// fingerprint even when a provider is cached.
func (s *Server) sideProvider(model sidequestion.Model) (llm.Provider, error) {
	var provider llm.Provider
	var cfg agent.Config
	var available bool
	if model.ProfileID > 0 {
		current, exists := s.loadProfileConfig(model.ProfileID)
		if !exists || sideModel(current, model.ProfileID, model.Name).Identity != model.Identity {
			return nil, errors.New(sideErrModelConfigChanged)
		}
		provider, cfg, available = s.providerForProfile(model.ProfileID)
	} else {
		s.cfgMu.Lock()
		provider, cfg, available = s.llmDirect, s.llmCfg, s.llmOn
		s.cfgMu.Unlock()
	}
	if !available || provider == nil || sideModel(cfg, model.ProfileID, model.Name).Identity != model.Identity {
		return nil, errors.New(sideErrModelConfigChanged)
	}
	return provider, nil
}

func (s *Server) sideParent(w http.ResponseWriter, r *http.Request, kind string) (sidequestion.Parent, bool) {
	parent := sidequestion.Parent{}
	if s.side == nil || s.m.pg == nil {
		writeErr(w, http.StatusServiceUnavailable, sideErrServiceUnavailable)
		return parent, false
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, "bad id")
		return parent, false
	}
	if kind == "conversation" {
		thread, err := s.m.pg.GetConversation(id)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return parent, false
		}
		if thread == nil {
			writeErr(w, http.StatusNotFound, "conversation not found")
			return parent, false
		}
		parent.ConversationID = id
		return parent, true
	}
	task, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return parent, false
	}
	stored, err := s.m.pg.GetTask(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return parent, false
	}
	if stored == nil || s.engine.IsDeleting(task.ID) {
		writeErr(w, http.StatusConflict, sideErrTaskArchived)
		return parent, false
	}
	parent.TaskID, parent.ExplorationID = id, task.ExpID
	if kind == "worker" {
		iid, err := strconv.ParseInt(r.PathValue("iid"), 10, 64)
		if err != nil || iid <= 0 {
			writeErr(w, http.StatusBadRequest, "bad intent id")
			return parent, false
		}
		node, err := task.Store.GetNode(iid)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return parent, false
		}
		if node == nil || node.Kind != db.KindIntent {
			writeErr(w, http.StatusNotFound, "intent not found")
			return parent, false
		}
		if node.State == "stopped" {
			writeErr(w, http.StatusConflict, sideErrWorkerDeleted)
			return parent, false
		}
		parent.IntentID = iid
	}
	return parent, true
}

func (s *Server) registerSideRoutes(mux *http.ServeMux) {
	for _, route := range []struct{ path, kind string }{
		{"/api/conversations/{id}", "conversation"},
		{"/api/tasks/{id}/chat", "main"},
		{"/api/tasks/{id}/intents/{iid}", "worker"},
	} {
		for _, method := range []string{"GET", "POST", "DELETE"} {
			mux.HandleFunc(method+" "+route.path+"/side-questions", func(w http.ResponseWriter, r *http.Request) {
				if parent, ok := s.sideParent(w, r, route.kind); ok {
					s.handleSideQuestions(w, r, parent)
				}
			})
		}
	}
	mux.HandleFunc("GET /api/side-questions/{requestID}/events", s.sideEvents)
	mux.HandleFunc("POST /api/side-questions/{requestID}/cancel", s.cancelSideRequest)
}

func (s *Server) handleSideQuestions(w http.ResponseWriter, r *http.Request, parent sidequestion.Parent) {
	key := parent.Key()
	if r.Method == http.MethodDelete {
		s.side.commands.Lock()
		defer s.side.commands.Unlock()
		s.side.mu.Lock()
		for _, run := range s.side.runs {
			if run.key == key {
				run.cancel()
			}
		}
		s.side.mu.Unlock()
		if err := s.m.pg.ClearSideHistory(r.Context(), key); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"cleared": true})
		return
	}
	snapshot, err := s.sideSnapshot(r.Context(), parent)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if r.Method == http.MethodGet {
		before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
		items, err := s.m.pg.SideHistory(r.Context(), key, before, sideHistoryPage)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		var next int64
		if len(items) > sideHistoryVisible {
			items = items[:sideHistoryVisible]
			next = items[len(items)-1].Ordinal
		}
		current, err := s.m.pg.CurrentSideRequest(r.Context(), key)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		var meta any
		if snapshot != nil {
			_, modelErr := s.sideProvider(snapshot.Model)
			reason := ""
			if modelErr != nil {
				reason = modelErr.Error()
			}
			meta = map[string]any{
				"captured_at": snapshot.CapturedAt, "model": snapshot.Model,
				"available": modelErr == nil, "reason": reason,
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"items": items, "current": current, "next_cursor": next, "snapshot": meta,
		})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, sideBodyBytes)
	var in struct {
		Question string `json:"question"`
		ClientID string `json:"client_request_id"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		writeErr(w, http.StatusBadRequest, "bad json")
		return
	}
	in.Question = strings.TrimSpace(in.Question)
	if in.Question == "" || len([]rune(in.Question)) > sideQuestionRunes || !validWorkerMessageRequestID(in.ClientID) {
		writeErr(w, http.StatusBadRequest, sideErrBadQuestion)
		return
	}
	s.side.commands.Lock()
	defer s.side.commands.Unlock()
	if parent.TaskID > 0 && s.engine.IsDeleting(strconv.FormatInt(parent.TaskID, 10)) {
		writeErr(w, http.StatusConflict, sideErrTaskArchiving)
		return
	}
	existing, err := s.m.pg.ExistingSideRequest(r.Context(), key, in.ClientID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if existing != nil {
		if existing.Question != in.Question {
			writeErr(w, http.StatusConflict, sideErrRequestIDReused)
			return
		}
		writeJSON(w, http.StatusOK, existing)
		return
	}
	if snapshot == nil {
		writeErr(w, http.StatusConflict, sideErrNoSnapshot)
		return
	}
	provider, err := s.sideProvider(snapshot.Model)
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	s.side.mu.Lock()
	atCapacity := len(s.side.runs) >= sideRunLimit
	busy := false
	for _, run := range s.side.runs {
		if run.key == key {
			busy = true
		}
	}
	s.side.mu.Unlock()
	if busy {
		writeErr(w, http.StatusConflict, db.ErrSideBusy.Error())
		return
	}
	if atCapacity {
		writeErr(w, http.StatusTooManyRequests, sideErrConcurrencyLimit)
		return
	}
	agentQuestion, ok := s.prepareChatMentionMessage(w, in.Question)
	if !ok {
		return
	}
	if err := s.m.pg.SaveSideSnapshot(r.Context(), *snapshot); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	exchange, created, err := s.m.pg.StartSideRequest(r.Context(), *snapshot, in.ClientID, in.Question)
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	if created {
		ctx, cancel := context.WithTimeout(s.ctx, sideAskTimeout)
		s.side.mu.Lock()
		s.side.runs[exchange.ID] = sideRun{key: key, parent: parent, cancel: cancel, done: make(chan struct{})}
		s.side.mu.Unlock()
		go s.runSide(ctx, cancel, *exchange, parent, provider, *snapshot, agentQuestion)
	}
	writeJSON(w, http.StatusAccepted, exchange)
}

func (s *Server) runSide(ctx context.Context, cancel context.CancelFunc, exchange sidequestion.Exchange, parent sidequestion.Parent, provider llm.Provider, snapshot sidequestion.Snapshot, agentQuestion string) {
	defer cancel()
	defer func() {
		s.side.mu.Lock()
		if run, ok := s.side.runs[exchange.ID]; ok {
			close(run.done)
		}
		delete(s.side.runs, exchange.ID)
		s.side.mu.Unlock()
	}()
	ctx = transcript.WithSessionID(ctx, fmt.Sprintf("exp%d-btw-%s", parent.ExplorationID, exchange.ID))
	if parent.TaskID > 0 {
		ctx = llmrec.WithTaskID(ctx, strconv.FormatInt(parent.TaskID, 10))
	}
	// A delete can land between insertion and registration; follow the persisted
	// status even while the provider is blocked with no output.
	go func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				row, err := s.m.pg.SideRequest(ctx, exchange.ID)
				if err == nil && (row == nil || !row.Running()) {
					cancel()
					return
				}
			}
		}
	}()
	lastSave := time.Now()
	persist := func() (bool, error) {
		exchange.Sequence++
		writeCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		ok, err := s.m.pg.UpdateSideRequest(writeCtx, exchange)
		if err != nil {
			log.Printf("[btw] answer persistence: %v", err)
			return true, err
		}
		return ok, nil
	}
	memory, runErr := s.m.pg.SideMemory(ctx, exchange)
	var answer sidequestion.Answer
	if runErr == nil {
		answer, exchange.Context, runErr = (sidequestion.SideQuestionService{Provider: provider}).Respond(ctx, snapshot, agentQuestion, sidequestion.Replay{
			Memory: memory,
			Load: func(ctx context.Context, after int64) ([]sidequestion.Exchange, error) {
				return s.m.pg.SideReplayPage(ctx, exchange, after)
			},
			Save: func(ctx context.Context, memory sidequestion.Memory) error {
				return s.m.pg.SaveSideMemory(ctx, exchange, memory)
			},
		}, sidequestion.ContextOptions{OutputTokens: s.side.outputTokens}, func(next sidequestion.Answer, info sidequestion.ContextInfo) {
			phaseChanged := exchange.Context.Phase != info.Phase
			exchange.Answer, exchange.Usage, exchange.Context = next.Text, next.Usage, info
			if phaseChanged || time.Since(lastSave) >= sideFlushInterval {
				lastSave = time.Now()
				if ok, _ := persist(); !ok {
					cancel()
				}
			}
		})
	}
	exchange.Answer, exchange.Usage = answer.Text, answer.Usage
	exchange.Status = "completed"
	if ctx.Err() != nil {
		exchange.Status, exchange.Error = "cancelled", sideErrAnswerStopped
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			exchange.Status, exchange.Error = "failed", sideErrAnswerTimeout
		}
	} else if runErr != nil {
		exchange.Status, exchange.Error = "failed", runErr.Error()
	}
	for attempt := range 3 {
		if _, err := persist(); err == nil {
			break
		}
		if attempt < 2 {
			time.Sleep(100 * time.Millisecond)
		}
	}
}

func (s *Server) cancelSideRequest(w http.ResponseWriter, r *http.Request) {
	exchange, err := s.m.pg.SideRequest(r.Context(), r.PathValue("requestID"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if exchange == nil {
		writeErr(w, http.StatusNotFound, "side question not found")
		return
	}
	s.side.mu.Lock()
	if run, ok := s.side.runs[exchange.ID]; ok {
		run.cancel()
	}
	s.side.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]bool{"cancelled": true})
}

func (s *Server) sideEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unavailable")
		return
	}
	id := r.PathValue("requestID")
	first, err := s.m.pg.SideRequest(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if first == nil {
		writeErr(w, http.StatusNotFound, "side question not found")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	seq := int64(-1)
	ticker := time.NewTicker(sideFlushInterval)
	defer ticker.Stop()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		exchange := first
		first = nil
		if exchange == nil {
			exchange, err = s.m.pg.SideRequest(r.Context(), id)
		}
		if err != nil {
			return
		}
		if exchange == nil {
			fmt.Fprint(w, "event: cleared\ndata: {}\n\n")
			flusher.Flush()
			return
		}
		if exchange.Sequence > seq {
			blob, _ := json.Marshal(exchange)
			fmt.Fprintf(w, "id: %d\nevent: snapshot\ndata: %s\n\n", exchange.Sequence, blob)
			flusher.Flush()
			seq = exchange.Sequence
		}
		if !exchange.Running() {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-s.ctx.Done():
			return
		case <-ticker.C:
		case <-heartbeat.C:
			fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		}
	}
}
