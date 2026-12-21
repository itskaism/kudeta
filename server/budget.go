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

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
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
