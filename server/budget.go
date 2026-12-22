// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
)

const (
	defaultContextWindowTokens = 200_000
	promptCacheTTLSeconds      = 300
)

var abortBudgetExceeded = agent.Causef(
	"budget_exceeded",
	"Task paused: budget ceiling reached",
	"The task reached its configured USD cost or total-token budget ceiling and was paused automatically",
)

// registerBudgetRoutes registers per-task budget configuration and live usage
// telemetry endpoints on mux.
func (s *Server) registerBudgetRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/tasks/{id}/budget", s.getTaskBudget)
	mux.HandleFunc("PUT /api/tasks/{id}/budget", s.updateTaskBudget)
	mux.HandleFunc("GET /api/tasks/{id}/usage-breakdown", s.getTaskUsageBreakdown)
}

type taskUsageBreakdownResponse struct {
	TaskID                    string           `json:"task_id"`
	ByWorker                  []db.WorkerUsage `json:"by_worker"`
	ByRole                    []db.RoleUsage   `json:"by_role"`
	ContextWindowTokens       int              `json:"context_window_tokens"`
	LastInputTokens           int              `json:"last_input_tokens"`
	ContextFillPct            float64          `json:"context_fill_pct"`
	LastLLMAt                 string           `json:"last_llm_at"`
	CacheTTLSeconds           int              `json:"cache_ttl_seconds"`
	CacheWarmRemainingSeconds int              `json:"cache_warm_remaining_seconds"`
}

func (s *Server) taskContextWindowTokens(t *Task) int {
	if s != nil && t != nil && s.m != nil && s.m.pg != nil {
		state := t.llmStateSnapshot()
		var profID int64
		switch {
		case state.ActiveID != nil && *state.ActiveID > 0:
			profID = *state.ActiveID
		case state.ProfileID != nil && *state.ProfileID > 0:
			profID = *state.ProfileID
		case len(state.ProfileIDs) > 0 && state.ProfileIDs[0] > 0:
			profID = state.ProfileIDs[0]
		}
		if profID > 0 {
			if cfg, _ := s.loadProfileConfig(profID); cfg.ContextWindowK > 0 {
				return cfg.ContextWindowK * 1000
			}
		}
	}
	if s != nil {
		s.cfgMu.Lock()
		k := s.llmCfg.ContextWindowK
		s.cfgMu.Unlock()
		if k > 0 {
			return k * 1000
		}
		if s.m != nil && s.m.pg != nil {
			if active, err := s.m.pg.ActiveProfile(); err == nil && active != nil && active.ContextWindowK > 0 {
				return active.ContextWindowK * 1000
			}
		}
	}
	return defaultContextWindowTokens
}

func buildTaskUsageBreakdown(
	taskID string,
	byWorker []db.WorkerUsage,
	byRole []db.RoleUsage,
	tel *db.TaskLLMTelemetry,
	contextWindowTokens int,
	now time.Time,
) taskUsageBreakdownResponse {
	if byWorker == nil {
		byWorker = []db.WorkerUsage{}
	}
	if byRole == nil {
		byRole = []db.RoleUsage{}
	}
	if contextWindowTokens <= 0 {
		contextWindowTokens = defaultContextWindowTokens
	}
	resp := taskUsageBreakdownResponse{
		TaskID:              taskID,
		ByWorker:            byWorker,
		ByRole:              byRole,
		ContextWindowTokens: contextWindowTokens,
		CacheTTLSeconds:     promptCacheTTLSeconds,
	}
	if tel == nil {
		return resp
	}
	resp.LastInputTokens = tel.LastInputTokens
	if tel.LastInputTokens > 0 {
		pct := math.Round(float64(tel.LastInputTokens)/float64(contextWindowTokens)*1000) / 10
		if pct < 0 {
			pct = 0
		} else if pct > 100 {
			pct = 100
		}
		resp.ContextFillPct = pct
	}
	if !tel.LastLLMAt.IsZero() {
		resp.LastLLMAt = tel.LastLLMAt.UTC().Format(time.RFC3339)
		if tel.LastCacheRead > 0 || tel.LastCacheWrite > 0 || tel.LastInputTokens > 0 {
			ttl := time.Duration(promptCacheTTLSeconds) * time.Second
			elapsed := now.Sub(tel.LastLLMAt)
			if elapsed < ttl {
				rem := int((ttl - elapsed) / time.Second)
				if rem < 0 {
					rem = 0
				} else if rem > promptCacheTTLSeconds {
					rem = promptCacheTTLSeconds
				}
				resp.CacheWarmRemainingSeconds = rem
			}
		}
	}
	return resp
}

func (s *Server) getTaskUsageBreakdown(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	byWorker, err := pg.UsageByWorker(t.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	byRole, err := pg.UsageByRole(t.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	tel, err := pg.LatestTaskLLMTelemetry(r.Context(), t.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	resp := buildTaskUsageBreakdown(
		t.ID,
		byWorker,
		byRole,
		tel,
		s.taskContextWindowTokens(t),
		time.Now(),
	)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) getTaskBudget(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	usage, err := pg.ComputeTaskBudgetUsage(r.Context(), t.ExpID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, usage)
}

func (s *Server) updateTaskBudget(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	var req struct {
		MaxCostUSD     *float64 `json:"max_cost_usd"`
		MaxTotalTokens *int64   `json:"max_total_tokens"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if req.MaxCostUSD != nil && (math.IsNaN(*req.MaxCostUSD) || math.IsInf(*req.MaxCostUSD, 0) || *req.MaxCostUSD < 0) {
		writeErr(w, http.StatusBadRequest, "max_cost_usd must be a finite number >= 0")
		return
	}
	if req.MaxTotalTokens != nil && *req.MaxTotalTokens < 0 {
		writeErr(w, http.StatusBadRequest, "max_total_tokens must be >= 0")
		return
	}

	cur, err := pg.GetTaskBudget(r.Context(), t.ExpID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	next := db.TaskBudget{
		ExplorationID:  t.ExpID,
		MaxCostUSD:     cur.MaxCostUSD,
		MaxTotalTokens: cur.MaxTotalTokens,
	}
	if req.MaxCostUSD != nil {
		next.MaxCostUSD = *req.MaxCostUSD
	}
	if req.MaxTotalTokens != nil {
		next.MaxTotalTokens = *req.MaxTotalTokens
	}
	if _, err := pg.UpsertTaskBudget(r.Context(), next); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	usage, err := pg.ComputeTaskBudgetUsage(r.Context(), t.ExpID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if usage.Exceeded && s.engine != nil && !isTerminalStatus(t.lifecycleSnapshot().Status) {
		_, _, _ = s.engine.checkTaskBudget(r.Context(), t.ID)
	}
	s.bumpTaskBudgetVersion(t.ID)
	s.notifyTaskEvents(t.ID)
	writeJSON(w, http.StatusOK, usage)
}

// checkTaskBudget evaluates the task's configured USD and token ceilings.
// When exceeded, it pauses the task atomically once and emits an explicit
// budget_exceeded activity record with the exact spend and ceiling numbers.
func (s *Server) checkTaskBudget(ctx context.Context, taskID string) (bool, *db.TaskBudgetUsage, error) {
	if s == nil || s.engine == nil {
		return false, nil, nil
	}
	return s.engine.checkTaskBudget(ctx, taskID)
}

func (e *Engine) checkTaskBudget(ctx context.Context, taskID string) (bool, *db.TaskBudgetUsage, error) {
	if e == nil || e.m == nil || e.m.pg == nil {
		return false, nil, nil
	}
	t, ok := e.m.Task(taskID)
	if !ok {
		return false, nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	usage, err := e.m.pg.ComputeTaskBudgetUsage(ctx, t.ExpID)
	if err != nil {
		log.Printf("[budget] task %s usage check failed: %v", taskID, err)
		return false, nil, err
	}
	if !usage.Exceeded {
		return false, usage, nil
	}

	// Atomically claim the pause transition so concurrent planner/worker loops
	// emit only one budget_exceeded event per pause.
	if _, alreadyPaused := e.paused.LoadOrStore(t.ID, true); !alreadyPaused {
		summary, detail, meta := formatBudgetExceededEvent(usage)
		e.emitActivity(t, db.Activity{
			Worker:   "system",
			Kind:     "budget_exceeded",
			Summary:  summary,
			Detail:   detail,
			Metadata: meta,
		})
		if err := e.m.SetTaskPaused(t.ID, true); err != nil {
			log.Printf("[budget] task %s failed to persist budget pause: %v", t.ID, err)
		}
		e.Pause(t.ID, abortBudgetExceeded)
		if e.cancelChat != nil {
			e.cancelChat(t.ID, abortBudgetExceeded)
		}
		e.notifyTaskEvent(t.ID)
		log.Printf("[budget] task %s paused: %s", t.ID, summary)
	} else {
		// Ensure any straggler execution context or MainAgent turn is still cancelled.
		e.cancelExec(t.ID, abortBudgetExceeded)
		if e.cancelChat != nil {
			e.cancelChat(t.ID, abortBudgetExceeded)
		}
	}
	return true, usage, nil
}

func formatBudgetExceededEvent(u *db.TaskBudgetUsage) (summary, detail string, meta json.RawMessage) {
	var triggers []string
	if u.CostExceeded {
		triggers = append(triggers, fmt.Sprintf("cost $%.4f / $%.4f", u.SpendUSD, u.MaxCostUSD))
	}
	if u.TokensExceeded {
		triggers = append(triggers, fmt.Sprintf("tokens %d / %d", u.TotalTokens, u.MaxTotalTokens))
	}
	if len(triggers) == 0 {
		triggers = append(triggers, "budget ceiling reached")
	}
	summary = fmt.Sprintf("Task paused: budget exceeded (%s)", strings.Join(triggers, "; "))
	detail = fmt.Sprintf(
		"spend_usd=%.6f max_cost_usd=%.6f total_tokens=%d max_total_tokens=%d input_tokens=%d output_tokens=%d cache_read_tokens=%d cache_write_tokens=%d cache_hit_rate=%.4f",
		u.SpendUSD, u.MaxCostUSD, u.TotalTokens, u.MaxTotalTokens,
		u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheWriteTokens, u.CacheHitRate,
	)
	raw, _ := json.Marshal(map[string]any{
		"reason":             "budget_exceeded",
		"spend_usd":          u.SpendUSD,
		"max_cost_usd":       u.MaxCostUSD,
		"total_tokens":       u.TotalTokens,
		"max_total_tokens":   u.MaxTotalTokens,
		"input_tokens":       u.InputTokens,
		"output_tokens":      u.OutputTokens,
		"cache_read_tokens":  u.CacheReadTokens,
		"cache_write_tokens": u.CacheWriteTokens,
		"cache_hit_rate":     u.CacheHitRate,
		"cost_exceeded":      u.CostExceeded,
		"tokens_exceeded":    u.TokensExceeded,
		"profile_id":         u.ProfileID,
		"profile_name":       u.ProfileName,
	})
	return summary, detail, raw
}
