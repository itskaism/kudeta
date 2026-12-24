// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/guard"
	"github.com/itskaism/kudeta/intercept"
	"github.com/itskaism/kudeta/llmrec"
	"github.com/itskaism/kudeta/sidequestion"
)

// Conversation requests are small JSON documents; the caps keep a hostile body
// from being buffered whole. Agent keys and titles are user-visible identifiers,
// so they are bounded in runes rather than bytes.
const (
	maxConversationRequestBytes  = 64 << 10
	maxConversationAgentKeyRunes = 120
	maxConversationTitleRunes    = 200
	maxConversationDeleteBatch   = 100
)

func decodeConversationRequest(w http.ResponseWriter, r *http.Request, value any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxConversationRequestBytes)
	if err := decode(r, value); err != nil {
		var overflow *http.MaxBytesError
		if errors.As(err, &overflow) {
			writeErr(w, http.StatusRequestEntityTooLarge, convErrRequestTooLarge)
		} else {
			writeErr(w, http.StatusBadRequest, err.Error())
		}
		return false
	}
	return true
}

// A conversation is a persistent chat thread owned by one agent. Its turns run
// through the chat agent and land in conversation_activities; the browser polls
// that log with a cursor instead of holding an SSE stream per thread.

type conversationListItem struct {
	*db.Conversation
	Running bool `json:"running"`
}

func (s *Server) pgListConversations(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	threads, err := pg.ListConversations()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	items := make([]conversationListItem, 0, len(threads))
	s.chatMu.Lock()
	for _, thread := range threads {
		items = append(items, conversationListItem{
			Conversation: thread,
			Running:      s.chatBusy[s.convBusyKey(thread.ID)],
		})
	}
	s.chatMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"conversations": items})
}

func (s *Server) pgCreateConversation(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var in struct {
		AgentKey     string `json:"agent_key"`
		Title        string `json:"title"`
		LLMProfileID *int64 `json:"llm_profile_id"`
	}
	if !decodeConversationRequest(w, r, &in) {
		return
	}
	in.AgentKey = strings.TrimSpace(in.AgentKey)
	switch {
	case in.AgentKey == "":
		writeErr(w, http.StatusBadRequest, convErrAgentKeyEmpty)
		return
	case utf8.RuneCountInString(in.AgentKey) > maxConversationAgentKeyRunes:
		writeErr(w, http.StatusBadRequest, fmt.Sprintf(convErrAgentKeyTooLong, maxConversationAgentKeyRunes))
		return
	}
	bound, err := pg.GetAgentByKey(in.AgentKey)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if bound == nil {
		writeErr(w, http.StatusNotFound, convErrAgentNotFound)
		return
	}
	if in.LLMProfileID != nil {
		if _, ok := s.loadProfileConfig(*in.LLMProfileID); !ok {
			writeErr(w, http.StatusBadRequest, convErrLLMProfile)
			return
		}
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = convDefaultTitle
	}
	if utf8.RuneCountInString(title) > maxConversationTitleRunes {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf(convErrTitleTooLong, maxConversationTitleRunes))
		return
	}
	thread, err := pg.CreateConversation(in.AgentKey, title, in.LLMProfileID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, thread)
}

func (s *Server) pgUpdateConversation(w http.ResponseWriter, r *http.Request) {
	pg, thread, ok := s.convByID(w, r)
	if !ok {
		return
	}
	var in struct {
		LLMProfileID *int64 `json:"llm_profile_id"`
	}
	if !decodeConversationRequest(w, r, &in) {
		return
	}
	if in.LLMProfileID != nil {
		if _, ok := s.loadProfileConfig(*in.LLMProfileID); !ok {
			writeErr(w, http.StatusBadRequest, convErrLLMProfile)
			return
		}
	}
	if err := pg.UpdateConversationProfile(thread.ID, in.LLMProfileID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// convByID is the shared {id} resolver used by every thread endpoint.
func (s *Server) convByID(w http.ResponseWriter, r *http.Request) (*db.DB, *db.Conversation, bool) {
	pg := s.pg(w)
	if pg == nil {
		return nil, nil, false
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, http.StatusBadRequest, convErrBadConvID)
		return nil, nil, false
	}
	thread, err := pg.GetConversation(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return nil, nil, false
	}
	if thread == nil {
		writeErr(w, http.StatusNotFound, "conversation not found")
		return nil, nil, false
	}
	return pg, thread, true
}

func (s *Server) pgRenameConversation(w http.ResponseWriter, r *http.Request) {
	pg, thread, ok := s.convByID(w, r)
	if !ok {
		return
	}
	var in struct {
		Title  *string `json:"title"`
		Pinned *bool   `json:"pinned"`
	}
	if !decodeConversationRequest(w, r, &in) {
		return
	}
	if in.Title == nil && in.Pinned == nil {
		writeErr(w, http.StatusBadRequest, convErrTitleOrPinned)
		return
	}
	if in.Title != nil {
		title := strings.TrimSpace(*in.Title)
		if title == "" {
			writeErr(w, http.StatusBadRequest, convErrTitleEmpty)
			return
		}
		if utf8.RuneCountInString(title) > maxConversationTitleRunes {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf(convErrTitleTooLong, maxConversationTitleRunes))
			return
		}
		in.Title = &title
	}
	updated, err := pg.UpdateConversation(thread.ID, db.ConversationPatch{Title: in.Title, Pinned: in.Pinned})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if updated == nil {
		writeErr(w, http.StatusNotFound, "conversation not found")
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) pgDeleteConversation(w http.ResponseWriter, r *http.Request) {
	pg, thread, ok := s.convByID(w, r)
	if !ok {
		return
	}
	s.cancelConversation(thread.ID)
	s.cancelSideWhere(func(parent sidequestion.Parent) bool { return parent.ConversationID == thread.ID })
	if err := pg.DeleteConversation(thread.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": thread.ID})
}

type conversationDeleteItem struct {
	ID    int64  `json:"id"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// cancelConversation aborts the live turn, if any, with the user-stop cause so
// the agent records a clean stop rather than a transport failure.
func (s *Server) cancelConversation(id int64) {
	busyKey := s.convBusyKey(id)
	s.chatMu.Lock()
	cancel := s.chatCancel[busyKey]
	s.chatMu.Unlock()
	if cancel != nil {
		cancel(agent.AbortChatStoppedByUser)
	}
}

func (s *Server) pgDeleteConversationsBatch(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var in struct {
		IDs []int64 `json:"ids"`
	}
	if !decodeConversationRequest(w, r, &in) {
		return
	}
	ids := make([]int64, 0, len(in.IDs))
	seen := make(map[int64]struct{}, len(in.IDs))
	for _, id := range in.IDs {
		if id <= 0 {
			writeErr(w, http.StatusBadRequest, convErrBadConvID)
			return
		}
		if _, duplicate := seen[id]; duplicate {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 || len(ids) > maxConversationDeleteBatch {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf(convErrIDsCount, maxConversationDeleteBatch))
		return
	}
	for _, id := range ids {
		s.cancelConversation(id)
		s.cancelSideWhere(func(parent sidequestion.Parent) bool { return parent.ConversationID == id })
	}
	removed, err := pg.DeleteConversations(ids)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	removedSet := make(map[int64]struct{}, len(removed))
	for _, id := range removed {
		removedSet[id] = struct{}{}
	}
	items := make([]conversationDeleteItem, 0, len(ids))
	for _, id := range ids {
		item := conversationDeleteItem{ID: id, OK: true}
		if _, exists := removedSet[id]; !exists {
			item.OK = false
			item.Error = "conversation not found"
		}
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) convBusyKey(id int64) string { return "conv-" + strconv.FormatInt(id, 10) }

func (s *Server) pgConversationMessages(w http.ResponseWriter, r *http.Request) {
	pg, thread, ok := s.convByID(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	limit := atoiDefault(query.Get("limit"), 200)
	s.chatMu.Lock()
	running := s.chatBusy[s.convBusyKey(thread.ID)]
	s.chatMu.Unlock()

	if raw := query.Get("since"); raw != "" {
		since, _ := strconv.ParseInt(raw, 10, 64)
		items, cursor, err := pg.ConvActivityList(thread.ID, since, max(limit, 1000))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"items": activityDTOs(items), "cursor": cursor, "running": running, "hasMore": false,
		})
		return
	}

	before, _ := strconv.ParseInt(query.Get("before"), 10, 64)
	items, more, err := pg.ConvActivityPage(thread.ID, before, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	cursor := before
	if len(items) > 0 {
		cursor = items[len(items)-1].ID
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": activityDTOs(items), "cursor": cursor, "running": running, "hasMore": more,
	})
}

func (s *Server) pgConversationMsgDetail(w http.ResponseWriter, r *http.Request) {
	pg, thread, ok := s.convByID(w, r)
	if !ok {
		return
	}
	seq, ok := pathInt(r, "seq")
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad seq")
		return
	}
	detail, err := pg.ConvActivityDetail(thread.ID, seq)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"detail": detail})
}

func (s *Server) pgStopConversation(w http.ResponseWriter, r *http.Request) {
	_, thread, ok := s.convByID(w, r)
	if !ok {
		return
	}
	busyKey := s.convBusyKey(thread.ID)
	s.chatMu.Lock()
	cancel := s.chatCancel[busyKey]
	s.chatMu.Unlock()
	if cancel == nil {
		// A pending auto/manual row can outlive its launch attempt without a
		// runner; an idle stop still seals it instead of leaving it active.
		if thread.AgentKey == db.FindingRetestAgentKey {
			if err := s.m.pg.StopPendingRetestForConversation(thread.ID, convRetestStoppedOrClosed); err != nil {
				log.Printf("[conv %d] stop idle retest: %v", thread.ID, err)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "idle"})
		return
	}
	cancel(agent.AbortChatStoppedByUser)
	// Seal the retest before answering: a stop that wins the race against the
	// runner goroutine must not leave the durable row pending/running. The
	// runner's deferred finish then no-ops on the terminal row.
	if thread.AgentKey == db.FindingRetestAgentKey {
		if err := s.m.pg.StopPendingRetestForConversation(thread.ID, convRetestStoppedOrClosed); err != nil {
			log.Printf("[conv %d] stop retest: %v", thread.ID, err)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "stopping"})
}

func (s *Server) pgSendConversationMessage(w http.ResponseWriter, r *http.Request) {
	if s.rejectIfEmergencyStopped(w) {
		return
	}
	pg, thread, ok := s.convByID(w, r)
	if !ok {
		return
	}
	var in struct {
		Message     string           `json:"message"`
		Attachments []chatAttachment `json:"attachments,omitempty"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	text := strings.TrimSpace(in.Message)
	if text == "" && len(in.Attachments) == 0 {
		writeErr(w, http.StatusBadRequest, convErrMessageEmpty)
		return
	}
	agentText, ok := s.prepareChatMentionMessage(w, text)
	if !ok {
		return
	}
	if s.resolveChatAgent(thread) == nil {
		writeErr(w, http.StatusServiceUnavailable, s.chatUnavailableReason())
		return
	}

	busyKey := s.convBusyKey(thread.ID)
	s.chatMu.Lock()
	if s.chatBusy[busyKey] {
		s.chatMu.Unlock()
		writeErr(w, http.StatusConflict, convErrBusy)
		return
	}
	s.chatBusy[busyKey] = true
	s.chatMu.Unlock()

	human := userActivityWithAttachments(thread.AgentKey, text, in.Attachments)
	human.Summary = firstLine(text, 200)
	if human.Detail == "" {
		human.Detail = text
	}
	if _, err := pg.AppendConvActivity(thread.ID, human); err != nil {
		log.Printf("[conv %d] append user message: %v", thread.ID, err)
	}
	if isDefaultConversationTitle(thread.Title) {
		title := firstLine(text, 40)
		if title == "" {
			title = convAttachmentTitle
		}
		_ = pg.RenameConversation(thread.ID, title)
	}
	_ = pg.TouchConversation(thread.ID)

	// The session working directory is the same one chatUpload lands files in.
	baseDir := filepath.Join(s.m.dir, "sessions", busyKey)
	s.runConversation(thread, composeAgentMessage(agentText, in.Attachments, baseDir), busyKey, text)
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "accepted"})
}

func (s *Server) runConversation(thread *db.Conversation, message, busyKey string, userMessage ...string) {
	ctx, cancel := s.conversationRunContext(thread.ID, busyKey)
	if len(userMessage) == 1 {
		ctx = intercept.WithReviewContext(ctx, "", intercept.ReviewBackground{
			Source: intercept.BackgroundUserMessage,
			Text:   userMessage[0],
		})
	}
	go s.runConversationTurn(ctx, cancel, thread, message, busyKey)
}

func (s *Server) runConversationSync(thread *db.Conversation, message, busyKey string) {
	ctx, cancel := s.conversationRunContext(thread.ID, busyKey)
	s.runConversationTurn(ctx, cancel, thread, message, busyKey)
}

// conversationRunContext registers the cancel function before the handler can
// answer, closing the race between acceptance and an immediate stop/delete.
func (s *Server) conversationRunContext(id int64, busyKey string) (context.Context, context.CancelCauseFunc) {
	ctx, cancel := context.WithCancelCause(intercept.WithConvID(s.ctx, id))
	s.chatMu.Lock()
	s.chatCancel[busyKey] = cancel
	s.chatMu.Unlock()
	return ctx, cancel
}

// shouldPersistConversationActivity filters out ephemeral streaming progress
// chunks so polling-backed conversation logs do not bloat with transient rows.
func shouldPersistConversationActivity(activity db.Activity) bool {
	return activity.Kind != "progress"
}

func (s *Server) conversationActivityEmitter(convID int64) func(db.Activity) {
	pg := s.m.pg
	return func(activity db.Activity) {
		if !shouldPersistConversationActivity(activity) {
			return
		}
		if _, err := pg.AppendConvActivity(convID, activity); err != nil {
			log.Printf("[conv %d] append activity: %v", convID, err)
		}
	}
}

func (s *Server) runConversationTurn(ctx context.Context, cancel context.CancelCauseFunc, thread *db.Conversation, message, busyKey string) {
	defer func() {
		cancel(agent.AbortChatTurnFinished)
		s.chatMu.Lock()
		delete(s.chatBusy, busyKey)
		delete(s.chatCancel, busyKey)
		s.chatMu.Unlock()
	}()

	status, reason := "failed", convRetestFailedToStart
	if thread.AgentKey != "" {
		// Conversation session ids ("conv-N") do not encode an agent lane, so
		// bind the agent key explicitly for llm_usage and llm_records.
		ctx = llmrec.WithWorker(ctx, thread.AgentKey)
	}
	if thread.AgentKey == db.FindingRetestAgentKey {
		retest, err := s.m.pg.FindingRetestForConversation(context.Background(), thread.ID)
		if err != nil {
			log.Printf("[conv %d] load retest: %v", thread.ID, err)
			if sealErr := s.m.pg.FailPendingRetestForConversation(thread.ID, convRetestStatusReadFailed); sealErr != nil {
				log.Printf("[conv %d] seal retest: %v", thread.ID, sealErr)
			}
			return
		}
		if retest != nil {
			if finding, ferr := s.m.pg.GetFinding(retest.FindingID); ferr == nil && finding != nil && finding.TaskID != nil {
				ctx = llmrec.WithTaskID(ctx, strconv.FormatInt(*finding.TaskID, 10))
				var expID int64
				if err := s.m.pg.QueryRow(`SELECT exploration_id FROM tasks WHERE id=$1`, *finding.TaskID).Scan(&expID); err == nil {
					ctx = agent.WithRunInfo(ctx, agent.RunInfo{TaskID: *finding.TaskID, ExplorationID: expID, RetestID: retest.ID})
				}
			}
		}
		// Only the runner that wins Start (or consumes a launcher claim for a
		// running row) may seal the retest. A rejoin loser must leave the
		// winner's terminal verdict alone.
		owned := false
		if retest != nil {
			switch retest.Status {
			case "pending":
				// A claim marker can only belong to another runner; this branch
				// owns the row itself once the start below commits.
				retestOwned.Delete(retest.ID)
				// The pending→running claim must survive an immediate user stop:
				// the run context is already canceled when the stop wins the race
				// against this goroutine. The deferred seal below then persists
				// stopped instead of leaving a runner-less pending row.
				started, err := s.m.pg.StartFindingRetest(context.WithoutCancel(ctx), retest.ID)
				if err != nil {
					reason = err.Error()
					return
				}
				if !started {
					return
				}
				owned = true
			case "running":
				_, owned = retestOwned.LoadAndDelete(retest.ID)
			default:
				// A claim whose row went terminal before this goroutine loaded
				// it (for example a deleted conversation) must not leak the
				// process-local ownership marker.
				retestOwned.Delete(retest.ID)
			}
		}
		if retest != nil && owned {
			defer func() {
				if ctx.Err() != nil {
					status, reason = "stopped", convRetestStoppedOrClosed
				}
				s.finishRetest(retest.ID, status, reason)
			}()
		}
	}
	if ctx.Err() != nil {
		return
	}

	chatAgent := s.resolveChatAgent(thread)
	if chatAgent == nil {
		reason = s.chatUnavailableReason()
		return
	}
	pg := s.m.pg
	maxTurns := s.agentMaxTurns(thread.AgentKey)
	maxDuration := time.Duration(s.agentRunSeconds(thread.AgentKey)) * time.Second
	webSearch := false
	if agentRow, err := pg.GetAgentByKey(thread.AgentKey); err == nil && agentRow != nil {
		webSearch = agentRow.WebSearch
	}
	emit := s.conversationActivityEmitter(thread.ID)
	if _, err := chatAgent.Chat(ctx, thread.AgentKey, s.convBusyKey(thread.ID), message, maxTurns, maxDuration, webSearch, emit); err != nil {
		reason = err.Error()
		if ctx.Err() == nil {
			_, _ = pg.AppendConvActivity(thread.ID, db.Activity{
				Worker: thread.AgentKey, Kind: "text", IsError: true,
				Summary: transcriptErrorSummary("", err.Error()), Detail: err.Error(),
			})
		}
	} else {
		status, reason = "completed", ""
	}
	_ = pg.TouchConversation(thread.ID)
}

// triggerBehavior caches the agent's trigger policy for one queue so the pump
// never reads the database under queueMu.
type triggerBehavior struct {
	runMode     string
	mergeMode   string
	maxParallel int
}

func (s *Server) readTriggerBehavior(agentKey string) triggerBehavior {
	behavior := triggerBehavior{runMode: "serial", mergeMode: "all", maxParallel: 5}
	if s.m.pg == nil {
		return behavior
	}
	agentRow, err := s.m.pg.GetAgentByKey(agentKey)
	if err != nil || agentRow == nil {
		return behavior
	}
	if agentRow.TriggerRunMode == "parallel" {
		behavior.runMode = "parallel"
	}
	switch agentRow.TriggerMergeMode {
	case "by_task", "all", "none":
		behavior.mergeMode = agentRow.TriggerMergeMode
	}
	behavior.maxParallel = agentRow.TriggerMaxParallel
	return behavior
}

func (s *Server) StartTriggeredRun(agentKey, title, message string, taskID int64, mergeable bool, taskDesc, taskGoal string) {
	if guard.GlobalToolFreeze().Active || s.m.pg == nil || s.resolveChatAgent(&db.Conversation{AgentKey: agentKey}) == nil {
		return
	}
	behavior := s.readTriggerBehavior(agentKey)
	s.queueMu.Lock()
	if s.triggerCfg == nil {
		s.triggerCfg = map[string]triggerBehavior{}
	}
	if s.triggerQ == nil {
		s.triggerQ = map[string][]triggeredRun{}
	}
	if s.triggerActive == nil {
		s.triggerActive = map[string]int{}
	}
	s.triggerCfg[agentKey] = behavior
	s.triggerQ[agentKey] = append(s.triggerQ[agentKey], triggeredRun{
		agentKey: agentKey, title: title, message: message,
		taskID: taskID, taskDesc: taskDesc, taskGoal: taskGoal, mergeable: mergeable,
	})
	s.pumpLocked(agentKey)
	s.queueMu.Unlock()
}

func (s *Server) pumpLocked(agentKey string) {
	if s.ctx.Err() != nil {
		return
	}
	behavior := s.triggerCfg[agentKey]
	limit := 1
	if behavior.runMode == "parallel" {
		if behavior.maxParallel <= 0 {
			limit = math.MaxInt
		} else {
			limit = behavior.maxParallel
		}
	}
	for s.triggerActive[agentKey] < limit && len(s.triggerQ[agentKey]) > 0 {
		item := s.nextTriggerRun(agentKey, behavior)
		s.triggerActive[agentKey]++
		go s.runAndPump(agentKey, item)
	}
}

func (s *Server) runAndPump(agentKey string, item triggeredRun) {
	s.runTriggeredRun(item)
	s.queueMu.Lock()
	s.triggerActive[agentKey]--
	if s.triggerActive[agentKey] <= 0 && len(s.triggerQ[agentKey]) == 0 {
		delete(s.triggerActive, agentKey)
		delete(s.triggerQ, agentKey)
		delete(s.triggerCfg, agentKey)
	} else {
		s.pumpLocked(agentKey)
	}
	s.queueMu.Unlock()
}

func (s *Server) nextTriggerRun(agentKey string, behavior triggerBehavior) triggeredRun {
	queue := s.triggerQ[agentKey]
	if behavior.runMode == "parallel" || behavior.mergeMode == "none" {
		s.triggerQ[agentKey] = queue[1:]
		return queue[0]
	}
	if behavior.mergeMode == "all" {
		s.triggerQ[agentKey] = queue[:0:0]
		return mergeAllRuns(queue)
	}
	head := queue[0]
	if !head.mergeable || head.taskID == 0 {
		s.triggerQ[agentKey] = queue[1:]
		return head
	}
	batch := []triggeredRun{head}
	rest := queue[:0:0]
	for _, item := range queue[1:] {
		if item.mergeable && item.taskID == head.taskID {
			batch = append(batch, item)
		} else {
			rest = append(rest, item)
		}
	}
	s.triggerQ[agentKey] = rest
	return mergeTriggeredRuns(batch)
}

func taskContextHeader(taskID int64, desc, goal string) string {
	if desc == "" && goal == "" {
		return ""
	}
	if goal != "" {
		return fmt.Sprintf("[Task #%d %s (goal: %s)]", taskID, trunc(desc, 200), trunc(goal, 500))
	}
	return fmt.Sprintf("[Task #%d %s]", taskID, trunc(desc, 200))
}

func finalTriggerMessage(item triggeredRun) string {
	if header := taskContextHeader(item.taskID, item.taskDesc, item.taskGoal); header != "" {
		return header + "\n" + item.message
	}
	return item.message
}

func mergeTriggeredRuns(items []triggeredRun) triggeredRun {
	if len(items) == 1 {
		return items[0]
	}
	first := items[0]
	var body strings.Builder
	fmt.Fprintf(&body, "[This conversation merges task #%d's %d trigger events; handle them together]\n", first.taskID, len(items))
	if header := taskContextHeader(first.taskID, first.taskDesc, first.taskGoal); header != "" {
		fmt.Fprintf(&body, "%s\n", header)
	}
	for i, item := range items {
		fmt.Fprintf(&body, "\n── trigger %d ──\n%s\n", i+1, item.message)
	}
	return triggeredRun{
		agentKey:  first.agentKey,
		title:     fmt.Sprintf("Merged triggers · task#%d · %d items", first.taskID, len(items)),
		message:   body.String(),
		taskID:    first.taskID,
		mergeable: true,
	}
}

func mergeAllRuns(items []triggeredRun) triggeredRun {
	if len(items) == 1 {
		return items[0]
	}
	first := items[0]
	var order []int64
	groups := map[int64][]triggeredRun{}
	for _, item := range items {
		if _, known := groups[item.taskID]; !known {
			order = append(order, item.taskID)
		}
		groups[item.taskID] = append(groups[item.taskID], item)
	}
	var body strings.Builder
	fmt.Fprintf(&body, "[This conversation merges %d queued trigger events across %d tasks; handle them together]\n", len(items), len(order))
	seq := 0
	for _, taskID := range order {
		group := groups[taskID]
		if header := taskContextHeader(taskID, group[0].taskDesc, group[0].taskGoal); header != "" {
			fmt.Fprintf(&body, "\n%s\n", header)
		}
		for _, item := range group {
			seq++
			fmt.Fprintf(&body, "\n── trigger %d (task#%d) ──\n%s\n", seq, taskID, item.message)
		}
	}
	return triggeredRun{
		agentKey:  first.agentKey,
		title:     fmt.Sprintf("Merged triggers · all · %d items", len(items)),
		message:   body.String(),
		taskID:    first.taskID,
		mergeable: true,
	}
}

func (s *Server) runTriggeredRun(item triggeredRun) {
	if guard.GlobalToolFreeze().Active {
		return
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Printf("[trigger] run for %s panicked: %v", item.agentKey, recovered)
		}
	}()
	pg := s.m.pg
	thread, err := pg.CreateConversation(item.agentKey, firstLine(item.title, 60), nil)
	if err != nil {
		log.Printf("[trigger] create conversation for %s: %v", item.agentKey, err)
		return
	}
	message := finalTriggerMessage(item)
	if _, err := pg.AppendConvActivity(thread.ID, db.Activity{
		Worker: item.agentKey, Kind: "user", Summary: firstLine(message, 200), Detail: message,
	}); err != nil {
		log.Printf("[trigger] append message: %v", err)
	}
	busyKey := s.convBusyKey(thread.ID)
	s.chatMu.Lock()
	s.chatBusy[busyKey] = true
	s.chatMu.Unlock()
	s.runConversationSync(thread, message, busyKey)
}

func firstLine(text string, limit int) string {
	text = strings.TrimSpace(text)
	if cut := strings.IndexAny(text, "\r\n"); cut >= 0 {
		text = text[:cut]
	}
	runes := []rune(text)
	if len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return text
}
