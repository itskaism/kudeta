// SPDX-License-Identifier: AGPL-3.0-or-later
// Interception rules, approval queue, model fallback judge and guard wiring.

package server

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/guard"
	"github.com/itskaism/kudeta/intercept"
	"github.com/itskaism/kudeta/llmrec"
	"github.com/itskaism/kudeta/scope"
)

// judgeWorkerLane labels judge usage rows so this spend can be queried apart
// from the worker, planner and main lanes.
const judgeWorkerLane = "judge"

// chatGuard builds a guard bound to the manager's interceptor for chat
// conversations. A fresh guard is created per applyLLM so a config change never
// keeps an old interceptor.
func (s *Server) chatGuard() *guard.Guard {
	g := guard.NewWithInterceptor(s.m.interceptor)
	g.WithScope(s.scopeForContext)
	return g
}

const (
	scopeCacheMaxEntries = 256
	scopeCacheTTL        = 3 * time.Second
)

type scopeCacheEntry struct {
	expID    int64
	source   string
	digest   string
	policy   *scope.Policy
	loadedAt time.Time
}

// scopePolicyCache is a bounded LRU cache of compiled task scopes with a short
// safety TTL and explicit invalidation on scope writes and task deletes. Zero
// value is ready to use.
type scopePolicyCache struct {
	mu      sync.Mutex
	max     int
	ttl     time.Duration
	entries map[int64]*list.Element
	lru     *list.List
}

func (c *scopePolicyCache) initLocked() {
	if c.max <= 0 {
		c.max = scopeCacheMaxEntries
	}
	if c.ttl <= 0 {
		c.ttl = scopeCacheTTL
	}
	if c.entries == nil {
		c.entries = make(map[int64]*list.Element, c.max)
	}
	if c.lru == nil {
		c.lru = list.New()
	}
}

func (c *scopePolicyCache) get(expID int64, now time.Time) (scopeCacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		return scopeCacheEntry{}, false
	}
	elem, ok := c.entries[expID]
	if !ok {
		return scopeCacheEntry{}, false
	}
	entry := elem.Value.(scopeCacheEntry)
	if now.Sub(entry.loadedAt) >= c.ttl {
		c.lru.Remove(elem)
		delete(c.entries, expID)
		return scopeCacheEntry{}, false
	}
	c.lru.MoveToFront(elem)
	return entry, true
}

func (c *scopePolicyCache) put(entry scopeCacheEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.initLocked()
	if elem, ok := c.entries[entry.expID]; ok {
		elem.Value = entry
		c.lru.MoveToFront(elem)
		return
	}
	for len(c.entries) >= c.max {
		oldest := c.lru.Back()
		if oldest == nil {
			break
		}
		oldEntry := oldest.Value.(scopeCacheEntry)
		c.lru.Remove(oldest)
		delete(c.entries, oldEntry.expID)
	}
	c.entries[entry.expID] = c.lru.PushFront(entry)
}

func (c *scopePolicyCache) invalidate(expID int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		return
	}
	if elem, ok := c.entries[expID]; ok {
		c.lru.Remove(elem)
		delete(c.entries, expID)
	}
}

func (s *Server) invalidateScopeCache(expID int64) {
	if s == nil || expID <= 0 {
		return
	}
	s.scopeCache.invalidate(expID)
}

// loadTaskScopeCached reads and compiles the task's pinned scope using the
// bounded LRU cache. Empty scopes are not negatively cached so an immediate
// first pin is visible without waiting for TTL expiry.
func (s *Server) loadTaskScopeCached(expID int64) (string, string, *scope.Policy, error) {
	now := time.Now()
	if entry, ok := s.scopeCache.get(expID, now); ok {
		return entry.source, entry.digest, entry.policy, nil
	}
	source, digest, err := s.m.pg.GetTaskScope(expID)
	if err != nil {
		return "", "", nil, err
	}
	policy, err := scope.Compile(source)
	if err != nil {
		return source, digest, nil, err
	}
	if strings.TrimSpace(source) != "" {
		s.scopeCache.put(scopeCacheEntry{
			expID:    expID,
			source:   source,
			digest:   digest,
			policy:   policy,
			loadedAt: now,
		})
	}
	return source, digest, policy, nil
}

// scopeForContext resolves the pinned scope of the calling task. Calls outside
// a task (chat, side questions) have none and stay unchecked.
func (s *Server) scopeForContext(ctx context.Context) (*scope.Policy, bool) {
	taskID, ok := intercept.TaskIDFromContext(ctx)
	if !ok || s.m == nil || s.m.pg == nil {
		return nil, false
	}
	task, ok := s.m.Task(strconv.FormatInt(taskID, 10))
	if !ok {
		return nil, false
	}
	source, _, policy, err := s.loadTaskScopeCached(task.ExpID)
	if err != nil || source == "" || policy == nil {
		return nil, false
	}
	return policy, true
}

// wireInterceptReviewer installs the model fallback used when no rule matches.
// Profile 0 resolves to the active profile; the reviewer tags its usage as the
// judge lane, asks for a strict verdict and converts it to a Decision.
func (s *Server) wireInterceptReviewer() {
	s.m.interceptor.SetReviewer(func(ctx context.Context, profileID int64, prompt string, input intercept.ReviewInput) (intercept.Decision, error) {
		if profileID == 0 {
			if profile, err := s.m.pg.ActiveProfile(); err == nil && profile != nil {
				profileID = profile.ID
			}
		}
		if profileID == 0 {
			return intercept.Decision{}, errors.New("no usable judge model is configured")
		}
		provider, _, ok := s.providerForProfile(profileID)
		if !ok {
			return intercept.Decision{ProfileID: profileID}, fmt.Errorf("judge model profile %d is unavailable", profileID)
		}
		ctx = llmrec.WithWorker(ctx, judgeWorkerLane)
		reply, err := reviewCompletion(ctx, provider, prompt, input)
		if err != nil {
			return intercept.Decision{ProfileID: profileID}, err
		}
		verdict := intercept.ParseVerdict(reply)
		if verdict.Action == "" {
			return intercept.Decision{ProfileID: profileID}, errors.New("invalid model verdict format: it must contain the decision, actual action, consequence if successful, and matched rule")
		}
		return intercept.Decision{Action: verdict.Action, Message: verdict.Reason, ProfileID: profileID}, nil
	})
}

// reviewCompletion sends the review envelope as the single user turn.
func reviewCompletion(ctx context.Context, provider llm.Provider, prompt string, input intercept.ReviewInput) (string, error) {
	envelope, err := json.Marshal(input)
	if err != nil {
		return "", err
	}
	return streamCollectText(ctx, provider, prompt, string(envelope))
}

// streamCollectText collects one low-temperature completion with thinking off.
// The token budget is sized for the explanation and the closing JSON delimiters.
func streamCollectText(ctx context.Context, provider llm.Provider, system, user string) (string, error) {
	temperature := 0.0
	request := llm.CompletionRequest{
		System:      []string{system},
		Messages:    []llm.Message{llm.UserText(user)},
		MaxTokens:   1024,
		Temperature: &temperature,
		Thinking:    "disabled",
	}
	var text strings.Builder
	for event, err := range provider.Stream(ctx, request) {
		if err != nil {
			return "", err
		}
		if event.Type == llm.SETextDelta {
			text.WriteString(event.Text)
		}
	}
	return text.String(), nil
}

// --- rule CRUD ---

func (s *Server) interceptListRules(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	rules, err := pg.ListInterceptRules()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if rules == nil {
		rules = []db.InterceptRule{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": rules})
}

func (s *Server) interceptCreateRule(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req interceptRuleReq
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateInterceptRuleReq(req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	rule, err := pg.CreateInterceptRule(req.Name, req.MatchTarget, req.MatchType, req.Pattern,
		req.Action, req.Message, req.Priority, req.Enabled, req.TimeoutEnabled, req.TimeoutSeconds, req.TimeoutAction)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.m.interceptor.Invalidate()
	writeJSON(w, http.StatusOK, rule)
}

func (s *Server) interceptUpdateRule(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad rule id")
		return
	}
	var req interceptRuleReq
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateInterceptRuleReq(req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	rule, err := pg.UpdateInterceptRule(id, req.Name, req.MatchTarget, req.MatchType, req.Pattern,
		req.Action, req.Message, req.Priority, req.Enabled, req.TimeoutEnabled, req.TimeoutSeconds, req.TimeoutAction)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.m.interceptor.Invalidate()
	writeJSON(w, http.StatusOK, rule)
}

func (s *Server) interceptDeleteRule(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad rule id")
		return
	}
	if err := pg.DeleteInterceptRule(id); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.m.interceptor.Invalidate()
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

func (s *Server) interceptToggleRule(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad rule id")
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := pg.ToggleInterceptRule(id, req.Enabled); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.m.interceptor.Invalidate()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "enabled": req.Enabled})
}

// --- pending approvals ---

func (s *Server) interceptListPending(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	pending, err := pg.ListPendingIntercepts()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if pending == nil {
		pending = []db.InterceptPending{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"pending": pending})
}

func (s *Server) interceptGetOne(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad pending id")
		return
	}
	pending, err := pg.GetInterceptPending(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if pending == nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, pending)
}

// interceptListTaskItems lists approvals of one task. Unfiltered and unpaged
// requests keep the legacy full-list shape.
func (s *Server) interceptListTaskItems(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	taskID := r.PathValue("taskID")
	if taskID == "" {
		writeErr(w, http.StatusBadRequest, "bad task id")
		return
	}
	query := r.URL.Query()
	filter, err := interceptFilterParams(query)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !filteredPage(query, filter) {
		items, err := pg.ListTaskIntercepts(taskID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if items == nil {
			items = []db.InterceptApprovalRow{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
		return
	}
	writeApprovalPage(w, func(page, size int, filter db.InterceptApprovalFilter) ([]db.InterceptApprovalRow, int, error) {
		return pg.ListTaskInterceptsPage(taskID, page, size, filter)
	}, query, filter)
}

// interceptHistory lists approvals across tasks, with the same paging contract.
func (s *Server) interceptHistory(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	query := r.URL.Query()
	filter, err := interceptFilterParams(query)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !filteredPage(query, filter) {
		items, err := pg.ListAllIntercepts(200)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if items == nil {
			items = []db.InterceptApprovalRow{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
		return
	}
	writeApprovalPage(w, func(page, size int, filter db.InterceptApprovalFilter) ([]db.InterceptApprovalRow, int, error) {
		return pg.ListAllInterceptsPage(page, size, filter)
	}, query, filter)
}

// approvalPageReader is the paged store read shared by both list endpoints.
type approvalPageReader func(page, size int, filter db.InterceptApprovalFilter) ([]db.InterceptApprovalRow, int, error)

func writeApprovalPage(w http.ResponseWriter, read approvalPageReader, query url.Values, filter db.InterceptApprovalFilter) {
	page, size := interceptPageParams(query)
	items, total, err := read(page, size, filter)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if items == nil {
		items = []db.InterceptApprovalRow{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total, "page": page, "page_size": size})
}

// filteredPage reports whether a request needs the paged reader: any page/size
// parameter or a non-empty filter.
func filteredPage(query url.Values, filter db.InterceptApprovalFilter) bool {
	return query.Get("page") != "" || query.Get("size") != "" || filter != (db.InterceptApprovalFilter{})
}

// interceptFilterParams validates the approval filter query values.
func interceptFilterParams(query url.Values) (db.InterceptApprovalFilter, error) {
	filter := db.InterceptApprovalFilter{Status: query.Get("status"), DecisionSource: query.Get("decision_source")}
	switch filter.Status {
	case "", "pending", "allowed", "denied", "timeout":
	default:
		return filter, errors.New("status must be pending, allowed, denied or timeout")
	}
	switch filter.DecisionSource {
	case "", "model", "rule", "unknown":
	default:
		return filter, errors.New("decision_source must be model, rule or unknown")
	}
	return filter, nil
}

// interceptPageParams clamps page/size into the accepted range.
func interceptPageParams(query url.Values) (int, int) {
	page := atoiDefault(query.Get("page"), 1)
	size := atoiDefault(query.Get("size"), 20)
	if page < 1 {
		page = 1
	}
	if size < 1 {
		size = 20
	}
	if size > 100 {
		size = 100
	}
	return page, size
}

func (s *Server) interceptDecide(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad pending id")
		return
	}
	var req struct {
		Decision string `json:"decision"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Decision != "allowed" && req.Decision != "denied" {
		writeErr(w, http.StatusBadRequest, "decision must be allowed or denied")
		return
	}
	if err := s.m.interceptor.Decide(id, req.Decision == "allowed"); err != nil {
		if errors.Is(err, intercept.ErrAlreadyDecided) {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- tool configuration ---

func (s *Server) interceptGetToolConfig(w http.ResponseWriter, r *http.Request) {
	tools, err := s.m.interceptor.GetEnabledTools()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled_tools": tools})
}

func (s *Server) interceptSetToolConfig(w http.ResponseWriter, r *http.Request) {
	var req struct {
		EnabledTools []string `json:"enabled_tools"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.EnabledTools == nil {
		req.EnabledTools = []string{}
	}
	if err := s.m.interceptor.SetEnabledTools(req.EnabledTools); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- judge configuration and usage ---

func (s *Server) interceptGetJudgeConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.m.interceptor.GetJudgeConfig())
}

func (s *Server) interceptSetJudgeConfig(w http.ResponseWriter, r *http.Request) {
	var req intercept.JudgeConfig
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	switch req.FailAction {
	case "allow", "ask", "deny":
	default:
		writeErr(w, http.StatusBadRequest, "fail_action must be allow, ask or deny")
		return
	}
	switch req.AskTimeoutAction {
	case "allow", "deny":
	default:
		writeErr(w, http.StatusBadRequest, "ask_timeout_action must be allow or deny")
		return
	}
	if err := s.m.interceptor.SetJudgeConfig(req); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// interceptJudgeUsage reports cumulative judge spend and a daily series. The
// response stays 200 with empty data when no database is attached, so the
// configuration page still renders.
func (s *Server) interceptJudgeUsage(w http.ResponseWriter, r *http.Request) {
	pg := s.m.PG()
	if pg == nil {
		writeJSON(w, http.StatusOK, db.JudgeUsage{Daily: []db.JudgeDayUsage{}})
		return
	}
	usage, err := pg.JudgeUsageStats(atoiDefault(r.URL.Query().Get("days"), 30))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, usage)
}

// --- helpers ---

type interceptRuleReq struct {
	Name           string `json:"name"`
	Enabled        bool   `json:"enabled"`
	Priority       int    `json:"priority"`
	MatchTarget    string `json:"match_target"`
	MatchType      string `json:"match_type"`
	Pattern        string `json:"pattern"`
	Action         string `json:"action"`
	Message        string `json:"message"`
	TimeoutEnabled bool   `json:"timeout_enabled"`
	TimeoutSeconds int    `json:"timeout_seconds"`
	TimeoutAction  string `json:"timeout_action"`
}

// validateInterceptRuleReq checks one rule body and returns the first failure.
func validateInterceptRuleReq(req interceptRuleReq) error {
	if req.Name == "" {
		return errors.New("name cannot be empty")
	}
	switch req.MatchTarget {
	case "tool_name", "tool_input":
	default:
		return errors.New("match_target must be tool_name or tool_input")
	}
	switch req.MatchType {
	case "string", "regex":
	default:
		return errors.New("match_type must be string or regex")
	}
	if req.Pattern == "" {
		return errors.New("pattern cannot be empty")
	}
	switch req.Action {
	case "allow", "deny", "ask":
	default:
		return errors.New("action must be allow, deny or ask")
	}
	if req.MatchType == "regex" {
		if _, err := regexp.Compile(req.Pattern); err != nil {
			return fmt.Errorf("pattern is not a valid regular expression: %w", err)
		}
	}
	return nil
}

func (s *Server) interceptDetail(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok || id <= 0 {
		writeErr(w, http.StatusBadRequest, "bad approval id")
		return
	}
	detail, err := pg.GetInterceptDetail(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if detail == nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

// interceptExecution returns only the original call and its paired result.
func (s *Server) interceptExecution(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok || id <= 0 {
		writeErr(w, http.StatusBadRequest, "bad approval id")
		return
	}
	target, err := pg.GetInterceptExecution(id)
	if errors.Is(err, db.ErrInterceptTaskDeleted) || errors.Is(err, db.ErrInterceptSessionDeleted) {
		writeErr(w, http.StatusGone, err.Error())
		return
	}
	if errors.Is(err, db.ErrInterceptExecutionUnavailable) {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if target == nil {
		// Approval rows cascade with their conversation. A stale source link
		// still names the conversation, so its absence can be reported precisely.
		if conversationID, parseErr := strconv.ParseInt(r.URL.Query().Get("conversation"), 10, 64); parseErr == nil && conversationID > 0 {
			conversation, getErr := pg.GetConversation(conversationID)
			if getErr != nil {
				writeErr(w, http.StatusInternalServerError, getErr.Error())
				return
			}
			if conversation == nil {
				writeErr(w, http.StatusGone, "The conversation has been deleted")
				return
			}
		}
		writeErr(w, http.StatusNotFound, "The approval record has been deleted or does not exist")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"conversation_id": target.ConversationID,
		"task_id":         target.TaskID,
		"session":         target.Session,
		"seq":             target.Seq,
		"items":           activityDTOs(target.Items),
	})
}
