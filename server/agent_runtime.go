// SPDX-License-Identifier: AGPL-3.0-or-later
// Durable agent roster, spawn and mailbox HTTP surface.

package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
)

const (
	maxRuntimeSpawnBody     = 512 << 10
	maxRuntimeMessageBody   = 64 << 10
	runtimeRosterPage       = 200
	runtimeToolCatalogueTTL = 15 * time.Second
)

// validWorkerMessageRequestID accepts a bounded, URL-safe correlation id.
func validWorkerMessageRequestID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-', r == '_', r == '.', r == ':':
		default:
			return false
		}
	}
	return true
}

// runtimeAgentName accepts a stable, URL-safe label. Dots and dashes are the
// only punctuation; '#' is avoided so a name never looks like a worker slot.
var runtimeAgentName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// registerAgentRuntimeRoutes mounts the task-scoped durable agent API. Parent
// calls it from server.New; task ownership is enforced by the global
// authorization middleware on /api/tasks/{id}/.
func (s *Server) registerAgentRuntimeRoutes(mux *http.ServeMux) {
	agent.RuntimeToolCatalogue = func(context.Context) map[string]bool { return s.runtimeToolCatalogue() }
	mux.HandleFunc("GET /api/tasks/{id}/agents", s.listRuntimeAgents)
	mux.HandleFunc("POST /api/tasks/{id}/agents", s.spawnRuntimeAgent)
	mux.HandleFunc("GET /api/tasks/{id}/messages", s.listTaskRuntimeMessages)
	mux.HandleFunc("GET /api/tasks/{id}/agents/{agentID}/messages", s.listRuntimeAgentMessages)
	mux.HandleFunc("POST /api/tasks/{id}/agents/{agentID}/messages", s.sendRuntimeAgentMessage)
	mux.HandleFunc("POST /api/tasks/{id}/agents/{agentID}/control", s.controlRuntimeAgent)
}

// runtimeTask resolves the route task and refuses a deleting one.
func (s *Server) runtimeTask(w http.ResponseWriter, r *http.Request) (*Task, bool) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return nil, false
	}
	if s.engine.IsDeleting(t.ID) {
		writeErr(w, http.StatusConflict, errTaskBeingDeleted)
		return nil, false
	}
	return t, true
}

func (s *Server) runtimeAgent(w http.ResponseWriter, t *Task, raw string) (db.RuntimeAgent, bool) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 || t == nil || t.Store == nil {
		writeErr(w, http.StatusNotFound, "agent not found")
		return db.RuntimeAgent{}, false
	}
	ag, err := t.Store.RuntimeAgentByID(id)
	if err != nil {
		aerr(w, err)
		return db.RuntimeAgent{}, false
	}
	return ag, true
}

// aerr maps registry sentinels to HTTP classes.
func aerr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeErr(w, http.StatusNotFound, "agent not found in this task")
	case errors.Is(err, db.ErrRuntimePaused):
		writeErr(w, http.StatusConflict, "recipient is paused; resend with resume=true")
	case errors.Is(err, db.ErrRuntimeLimit):
		writeErr(w, http.StatusTooManyRequests, err.Error())
	case errors.Is(err, db.ErrRuntimeLease):
		writeErr(w, http.StatusConflict, "stale agent generation: "+err.Error())
	case errors.Is(err, db.ErrRuntimeConflict):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, db.ErrRuntimeInvalid):
		writeErr(w, http.StatusBadRequest, err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, err.Error())
	}
}

// invalidateToolCatalogueCache clears the cached runtime tool catalogue and
// assembly caches so the next caller rebuilds from PostgreSQL and skillDir.
func (s *Server) invalidateToolCatalogueCache() {
	invalidateAssemblyCache()
	if s == nil {
		return
	}
	s.toolCatMu.Lock()
	s.toolCat = nil
	s.toolCatExpires = time.Time{}
	s.toolCatMu.Unlock()
}

func (s *Server) withToolCatalogueInvalidation(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h(w, r)
		s.invalidateToolCatalogueCache()
	}
}

func cloneBoolMap(src map[string]bool) map[string]bool {
	out := make(map[string]bool, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// runtimeToolCatalogue is the executable surface the caller may put in
// tool_names: compiled worker tools plus enabled catalog rows bound to the
// worker role. Results are cached briefly on Server so periodic SSE ticks do
// not recursively walk skills/ from disk.
func (s *Server) runtimeToolCatalogue() map[string]bool {
	if s == nil {
		return map[string]bool{}
	}
	now := time.Now()
	s.toolCatMu.Lock()
	if s.toolCat != nil && now.Before(s.toolCatExpires) {
		out := cloneBoolMap(s.toolCat)
		s.toolCatMu.Unlock()
		return out
	}
	s.toolCatMu.Unlock()

	allowed, cacheable := s.computeRuntimeToolCatalogue()
	if cacheable {
		s.toolCatMu.Lock()
		s.toolCat = allowed
		s.toolCatExpires = time.Now().Add(runtimeToolCatalogueTTL)
		out := cloneBoolMap(allowed)
		s.toolCatMu.Unlock()
		return out
	}
	return allowed
}

func (s *Server) computeRuntimeToolCatalogue() (map[string]bool, bool) {
	allowed := map[string]bool{}
	for _, name := range agent.WorkerAllowedToolNames() {
		allowed[name] = true
	}
	if s.m == nil || s.m.pg == nil {
		return allowed, false
	}
	rows, err := cachedListTools(s.m.pg)
	if err != nil {
		return allowed, false
	}
	for _, row := range rows {
		if !row.Enabled {
			continue
		}
		for _, key := range row.Agents {
			if key == "worker" {
				allowed[row.Key] = true
				break
			}
		}
	}
	worker, err := s.m.pg.GetAgentByKey("worker")
	if err != nil || worker == nil {
		return allowed, err == nil
	}
	skillMCPs := map[string]bool{}
	if reg := visibleSkills(s.m.pg, worker.ID, s.skillDir); reg != nil {
		allowed[reg.Tool().Name()] = true
		for _, skill := range reg.List() {
			for _, name := range skill.MCPs {
				skillMCPs[name] = true
			}
		}
	}
	ids, err := s.m.pg.AgentVisible(worker.ID, "mcp")
	if err != nil {
		return allowed, false
	}
	visible := idSet(ids)
	servers, err := s.m.pg.ListMCP()
	if err != nil {
		return allowed, false
	}
	for _, m := range servers {
		if isIsolatedBrowserMCP(m) && m.Enabled && (visible[m.ID] || skillMCPs[m.Name]) {
			for _, tool := range m.Tools {
				allowed[tool] = true
			}
		}
	}
	return allowed, true
}

type runtimeMessageSummary struct {
	Queued       int `json:"queued"`
	Delivered    int `json:"delivered"`
	Acknowledged int `json:"acknowledged"`
}

type runtimeAgentEntry struct {
	db.RuntimeAgent
	Summary runtimeMessageSummary `json:"message_summary"`
	LastAt  *time.Time            `json:"last_message_at"`
}

func (s *Server) listRuntimeAgents(w http.ResponseWriter, r *http.Request) {
	t, ok := s.runtimeTask(w, r)
	if !ok {
		return
	}
	if _, err := t.Store.EnsureRuntimeCoordinator(); err != nil {
		aerr(w, err)
		return
	}
	rows, err := t.Store.ListRuntimeAgents()
	if err != nil {
		aerr(w, err)
		return
	}
	entries := make([]runtimeAgentEntry, 0, len(rows))
	for _, ag := range rows {
		entries = append(entries, runtimeAgentEntry{
			RuntimeAgent: ag,
			Summary: runtimeMessageSummary{
				Queued: ag.QueuedMessages, Delivered: ag.DeliveredMessages, Acknowledged: ag.Acknowledged,
			},
			LastAt: ag.LastMessageAt,
		})
	}
	tools := make([]string, 0, 16)
	for name := range s.runtimeToolCatalogue() {
		tools = append(tools, name)
	}
	sort.Strings(tools)
	writeJSON(w, http.StatusOK, map[string]any{
		"agents": entries, "limits": db.DefaultRuntimeLimits(), "spawn_tools": tools,
	})
}

func (s *Server) spawnRuntimeAgent(w http.ResponseWriter, r *http.Request) {
	t, ok := s.runtimeTask(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRuntimeSpawnBody)
	var input db.SpawnRuntimeAgentInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	input.Brief = strings.TrimSpace(input.Brief)
	input.ClientID = strings.TrimSpace(input.ClientID)
	if !runtimeAgentName.MatchString(input.Name) {
		writeErr(w, http.StatusBadRequest, "name must be 1-64 letters, digits, dot, dash or underscore and start alphanumeric")
		return
	}
	if input.Brief == "" {
		writeErr(w, http.StatusBadRequest, "brief is required")
		return
	}
	if !validWorkerMessageRequestID(input.ClientID) {
		writeErr(w, http.StatusBadRequest, "client_id is required (URL-safe, max 128)")
		return
	}
	limits := db.DefaultRuntimeLimits()
	if len([]byte(input.Brief)) > limits.MaxContextBytes || len([]byte(input.Context)) > limits.MaxContextBytes {
		writeErr(w, http.StatusBadRequest, "brief or context exceeds the byte budget")
		return
	}
	if input.MaxTurns <= 0 || input.MaxTurns > limits.MaxTurns {
		input.MaxTurns = limits.MaxTurns
	}
	effort, err := db.NormalizeRuntimeEffort(input.ReasoningEffort)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	input.ReasoningEffort = effort
	allowed := s.runtimeToolCatalogue()

	var bad []string
	for _, name := range input.ToolNames {
		if !allowed[name] {
			bad = append(bad, name)
		}
	}
	if len(bad) > 0 {
		writeErr(w, http.StatusBadRequest, "unknown or unbindable tool_names: "+strings.Join(bad, ", "))
		return
	}
	for _, id := range input.ContextNodeIDs {
		if _, err := t.Store.GetNode(id); err != nil {
			writeErr(w, http.StatusBadRequest, "context_node_ids must belong to this task")
			return
		}
	}
	if input.ParentID == 0 {
		coord, err := t.Store.EnsureRuntimeCoordinator()
		if err != nil {
			aerr(w, err)
			return
		}
		input.ParentID = coord.ID
	} else if _, err := t.Store.RuntimeAgentByID(input.ParentID); err != nil {
		aerr(w, err)
		return
	}
	actor := db.RuntimeActor{Operator: operatorNameFrom(r)}
	ag, created, err := t.Store.SpawnRuntimeAgent(actor, input)
	if err != nil {
		aerr(w, err)
		return
	}
	if created {
		if isTerminalStatus(t.lifecycleSnapshot().Status) {
			s.reviveTask(t)
		} else {
			t.Notify()
		}
		if s.engine != nil {
			s.engine.WakeWorkers(t.ID)
		}
		s.notifyTaskEvents(t.ID)
		agent.NotifyRuntimeEvent(t.ExpID)
	}
	code := http.StatusOK
	if created {
		code = http.StatusCreated
	}
	writeJSON(w, code, map[string]any{"agent": ag, "created": created})
}

// reviveAfterMessage admits a terminal task whose agent was requeued. A paused
// task stays parked for its owner's explicit task resume.
func (s *Server) reviveAfterMessage(t *Task) {
	if t == nil {
		return
	}
	lifecycle := t.lifecycleSnapshot()
	if isTerminalStatus(lifecycle.Status) {
		s.reviveTask(t)
		return
	}
	if !lifecycle.Paused && !s.engine.IsPaused(t.ID) {
		t.Notify()
	}
}

// listTaskRuntimeMessages returns the chronological engagement-wide IRC
// timeline across every runtime agent in the task (MainAgent, Coordinator,
// workers/subagents, and operator messages).
func (s *Server) listTaskRuntimeMessages(w http.ResponseWriter, r *http.Request) {
	t, ok := s.runtimeTask(w, r)
	if !ok {
		return
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	if after < 0 {
		after = 0
	}
	limit := atoiDefault(r.URL.Query().Get("limit"), 100)
	if limit <= 0 || limit > runtimeRosterPage {
		limit = 100
	}
	msgs, err := t.Store.RuntimeMessages(db.RuntimeActor{Operator: operatorNameFrom(r)}, after, limit)
	if err != nil {
		aerr(w, err)
		return
	}
	if msgs == nil {
		msgs = []db.RuntimeMessage{}
	}
	next := after
	for _, m := range msgs {
		if m.ID > next {
			next = m.ID
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": msgs, "next_after": next})
}

func (s *Server) listRuntimeAgentMessages(w http.ResponseWriter, r *http.Request) {
	t, ok := s.runtimeTask(w, r)
	if !ok {
		return
	}
	ag, ok := s.runtimeAgent(w, t, r.PathValue("agentID"))
	if !ok {
		return
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	if after < 0 {
		after = 0
	}
	limit := atoiDefault(r.URL.Query().Get("limit"), 50)
	if limit <= 0 || limit > runtimeRosterPage {
		limit = 50
	}
	msgs, err := t.Store.RuntimeMessages(db.RuntimeActor{AgentID: ag.ID, Operator: operatorNameFrom(r)}, after, limit)
	if err != nil {
		aerr(w, err)
		return
	}
	next := after
	for _, m := range msgs {
		if m.ID > next {
			next = m.ID
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": msgs, "next_after": next})
}

// validateMentionOwnership keeps finding references inside the route task.
// Assets and companies are engagement-global by design.
func (s *Server) validateMentionOwnership(w http.ResponseWriter, t *Task, body string) bool {
	refs, err := parseChatMentions(body)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return false
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	for _, ref := range refs {
		if ref.Kind != "finding" {
			continue
		}
		finding, err := s.m.pg.GetFinding(ref.ID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return false
		}
		if finding == nil || finding.TaskID == nil || *finding.TaskID != taskID {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf(errChatMentionNotFoundFmt, chatMentionKindLabel["finding"], ref.ID))
			return false
		}
	}
	return true
}

// sendRuntimeAgentMessage sends durable operator mail and revives a terminal
// task so a requeued idle agent actually runs. Paused tasks stay paused unless
// the owner resumes them.
func (s *Server) sendRuntimeAgentMessage(w http.ResponseWriter, r *http.Request) {
	t, ok := s.runtimeTask(w, r)
	if !ok {
		return
	}
	ag, ok := s.runtimeAgent(w, t, r.PathValue("agentID"))
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRuntimeMessageBody)
	var input struct {
		ClientID  string `json:"client_id"`
		Body      string `json:"body"`
		ReplyToID int64  `json:"reply_to_id"`
		Resume    bool   `json:"resume"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	input.ClientID = strings.TrimSpace(input.ClientID)
	input.Body = strings.TrimSpace(input.Body)
	if input.Body == "" {
		writeErr(w, http.StatusBadRequest, "body is required")
		return
	}
	if !validWorkerMessageRequestID(input.ClientID) {
		writeErr(w, http.StatusBadRequest, "client_id is required (URL-safe, max 128)")
		return
	}
	if utf8.RuneCountInString(input.Body) == 0 {
		writeErr(w, http.StatusBadRequest, "body is required")
		return
	}
	limit := db.DefaultRuntimeLimits().MaxMessageBytes
	if len([]byte(input.Body)) > limit {
		writeErr(w, http.StatusBadRequest, "raw body exceeds the byte budget")
		return
	}
	if !s.validateMentionOwnership(w, t, input.Body) {
		return
	}
	expanded, err := composeChatMentionMessageBounded(s.m.pg, input.Body, limit)
	if err != nil {
		status := http.StatusInternalServerError
		var inputErr *chatMentionInputError
		if errors.As(err, &inputErr) {
			status = http.StatusBadRequest
		}
		writeErr(w, status, err.Error())
		return
	}
	input.Body = expanded
	actor := db.RuntimeActor{Operator: operatorNameFrom(r)}
	msg, created, err := t.Store.SendRuntimeMessage(actor, ag.ID, input.ClientID, input.Body, input.ReplyToID, input.Resume)
	if err != nil {
		aerr(w, err)
		return
	}
	if created {
		if input.Resume || (ag.AgentKey == db.RuntimeKeyWorker && ag.State == db.RuntimeStateIdle) {
			s.reviveAfterMessage(t)
		} else {
			t.Notify()
		}
		if s.engine != nil {
			s.engine.WakeWorkers(t.ID)
		}
		s.notifyTaskEvents(t.ID)
		agent.NotifyRuntimeEvent(t.ExpID)
	}
	code := http.StatusOK
	if created {
		code = http.StatusCreated
	}
	writeJSON(w, code, map[string]any{"message": msg, "created": created})
}

func randomSteerClientID() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("steer-%d", time.Now().UnixNano())
	}
	return "steer-" + hex.EncodeToString(buf[:])
}

func (s *Server) transitionRuntimeAgentControlState(ctx context.Context, t *Task, ag db.RuntimeAgent, targetState string) error {
	if s.m == nil || s.m.pg == nil {
		return fmt.Errorf("%w: database unavailable", db.ErrRuntimeInvalid)
	}
	tx, err := s.m.pg.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if targetState == db.RuntimeStatePaused {
		res, err := tx.ExecContext(ctx, `UPDATE runtime_agents
SET state=$3, lease_owner='', lease_expires_at=NULL, updated_at=now()
WHERE exploration_id=$1 AND id=$2 AND state <> $4`,
			t.ExpID, ag.ID, db.RuntimeStatePaused, db.RuntimeStateStopped)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("%w: agent %s is stopped", db.ErrRuntimeConflict, ag.Name)
		}
		if ag.IntentID > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE exploration_nodes
SET state='paused', owner=NULL, content_version=content_version+1
WHERE exploration_id=$1 AND id=$2 AND kind=$3 AND state IN ('open','running')`,
				t.ExpID, ag.IntentID, db.KindIntent); err != nil {
				return err
			}
		}
	} else {
		if _, err := tx.ExecContext(ctx, `UPDATE runtime_agents
SET state=$3, lease_owner='', lease_expires_at=NULL, updated_at=now()
WHERE exploration_id=$1 AND id=$2`,
			t.ExpID, ag.ID, db.RuntimeStateStopped); err != nil {
			return err
		}
		if ag.IntentID > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE exploration_nodes
SET state='stopped', owner=NULL, completed_at=COALESCE(completed_at, now()), content_version=content_version+1
WHERE exploration_id=$1 AND id=$2 AND kind=$3 AND state IN ('open','running','paused')`,
				t.ExpID, ag.IntentID, db.KindIntent); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// controlRuntimeAgent handles operator lifecycle control for one runtime agent:
// mid-flight steer (plus durable mailbox message), pause, or permanent stop.
func (s *Server) controlRuntimeAgent(w http.ResponseWriter, r *http.Request) {
	t, ok := s.runtimeTask(w, r)
	if !ok {
		return
	}
	ag, ok := s.runtimeAgent(w, t, r.PathValue("agentID"))
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRuntimeMessageBody)
	var req struct {
		Action  string `json:"action"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	switch action {
	case "steer":
		msgText := strings.TrimSpace(req.Message)
		if msgText == "" {
			writeErr(w, http.StatusBadRequest, "message is required for steer")
			return
		}
		limit := db.DefaultRuntimeLimits().MaxMessageBytes
		if len([]byte(msgText)) > limit {
			writeErr(w, http.StatusBadRequest, "message exceeds the byte budget")
			return
		}
		if !s.validateMentionOwnership(w, t, msgText) {
			return
		}
		expanded := msgText
		if s.m != nil && s.m.pg != nil {
			var err error
			expanded, err = composeChatMentionMessageBounded(s.m.pg, msgText, limit)
			if err != nil {
				status := http.StatusInternalServerError
				var inputErr *chatMentionInputError
				if errors.As(err, &inputErr) {
					status = http.StatusBadRequest
				}
				writeErr(w, status, err.Error())
				return
			}
		}
		actor := db.RuntimeActor{Operator: operatorNameFrom(r)}
		msg, created, err := t.Store.SendRuntimeMessage(actor, ag.ID, randomSteerClientID(), expanded, 0, false)
		if err != nil {
			aerr(w, err)
			return
		}
		steeredLive := false
		if ag.IntentID > 0 && s.engine != nil {
			if sErr := s.engine.SteerIntent(ag.IntentID, expanded); sErr == nil {
				steeredLive = true
			}
		}
		if created {
			db.MarkRuntimeMailboxDirty(ag.ID)
			if ag.AgentKey == db.RuntimeKeyWorker && ag.State == db.RuntimeStateIdle {
				s.reviveAfterMessage(t)
			} else {
				t.Notify()
			}
			if s.engine != nil {
				s.engine.WakeWorkers(t.ID)
			}
			s.notifyTaskEvents(t.ID)
			agent.NotifyRuntimeEvent(t.ExpID)
		}
		updated, uErr := t.Store.RuntimeAgentByID(ag.ID)
		if uErr != nil {
			updated = ag
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":           true,
			"agent":        updated,
			"message":      msg,
			"steered_live": steeredLive,
		})

	case "pause", "stop":
		if action == "pause" && ag.State == db.RuntimeStateStopped {
			writeErr(w, http.StatusConflict, "cannot pause a stopped agent")
			return
		}
		if s.engine != nil {
			if !s.engine.beginTaskOperation(t.ID) {
				writeErr(w, http.StatusConflict, errTaskBeingDeleted)
				return
			}
			defer s.engine.decInflight(t.ID)
		}
		if ag.AgentKey == db.RuntimeKeyMainAgent {
			s.cancelTaskChat(t.ID, agent.AbortChatStoppedByUser)
		} else if ag.IntentID > 0 && s.engine != nil {
			if err := s.engine.StopIntent(r.Context(), ag.IntentID, action == "pause"); err != nil && !errors.Is(err, errWorkControlConflict) {
				writeErr(w, http.StatusConflict, err.Error())
				return
			}
		}
		targetState := db.RuntimeStatePaused
		if action == "stop" {
			targetState = db.RuntimeStateStopped
		}
		if err := s.transitionRuntimeAgentControlState(r.Context(), t, ag, targetState); err != nil {
			aerr(w, err)
			return
		}
		if action == "stop" {
			t.Notify()
		}
		s.notifyTaskEvents(t.ID)
		agent.NotifyRuntimeEvent(t.ExpID)
		updated, uErr := t.Store.RuntimeAgentByID(ag.ID)
		if uErr != nil {
			updated = ag
			updated.State = targetState
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "agent": updated})

	default:
		writeErr(w, http.StatusBadRequest, "action must be pause, stop, or steer")
	}
}

// recoverAgentRuntime is the startup helper for restoreTaskRuntimes: running
// identities and their intents become paused, queued mail survives, and legacy
// running intents without an identity reopen.
func (s *Server) recoverAgentRuntime(t *Task) {
	if t == nil || t.Store == nil {
		return
	}
	if err := t.Store.RecoverRuntimeAgents(); err != nil {
		log.Printf("[engine] task %s runtime agent recovery: %v", t.ID, err)
	}
	// Any paused intent after recovery is uncertain interrupted work. Do not let
	// the planner see an empty frontier and manufacture replacements: park the
	// engagement until its owner explicitly resumes it.
	paused := false
	if nodes, err := t.Store.ListByKind(db.KindIntent, 500); err == nil {
		for _, node := range nodes {
			if node.State == "paused" {
				paused = true
				break
			}
		}
	} else {
		log.Printf("[engine] task %s runtime recovery intent scan: %v", t.ID, err)
	}
	if !paused {
		return
	}
	if err := s.m.SetTaskPaused(t.ID, true); err != nil {
		log.Printf("[engine] task %s failed to persist conservative pause: %v", t.ID, err)
	}
	s.engine.Pause(t.ID, agent.AbortPausedOnReload)
	log.Printf("[engine] task %s paused after interrupted runtime work; owner resume required", t.ID)
}
