// SPDX-License-Identifier: AGPL-3.0-or-later
// Admin-only emergency stop controls: durable global tool freeze, admission
// gate, durable pause of active tasks, and active chat cancellation.

package server

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strings"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/guard"
)

const settingEmergencyStopState = "emergency_stop_state"

// restoreEmergencyStop reloads a persisted emergency-stop freeze on startup so
// an active incident halt survives process restarts.
func (s *Server) restoreEmergencyStop() {
	if s == nil || s.m == nil || s.m.pg == nil {
		return
	}
	raw, ok, err := s.m.pg.GetSetting(settingEmergencyStopState)
	if err != nil || !ok || strings.TrimSpace(raw) == "" {
		return
	}
	var st guard.FreezeState
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return
	}
	if st.Active {
		guard.SetGlobalToolFreeze(true, st.Reason, st.UpdatedBy)
		log.Printf("[emergency-stop] restored active freeze from database (actor=%q, reason=%q)", st.UpdatedBy, st.Reason)
	}
}

func (s *Server) persistEmergencyStopState(state guard.FreezeState) {
	if s == nil || s.m == nil || s.m.pg == nil {
		return
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return
	}
	if err := s.m.pg.SetSetting(settingEmergencyStopState, string(raw)); err != nil {
		log.Printf("[emergency-stop] failed to persist freeze state: %v", err)
	}
}

// rejectIfEmergencyStopped returns true after writing 423 Locked when an
// emergency stop is active, blocking new tasks, resumes, and chat launches.
func (s *Server) rejectIfEmergencyStopped(w http.ResponseWriter) bool {
	st := guard.GlobalToolFreeze()
	if !st.Active {
		return false
	}
	msg := "emergency stop is active; lift it before starting or resuming operations"
	if strings.TrimSpace(st.Reason) != "" {
		msg += " (reason: " + st.Reason + ")"
	}
	writeErr(w, http.StatusLocked, msg)
	return true
}

func (s *Server) getEmergencyStop(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, guard.GlobalToolFreeze())
}

// activateEmergencyStop trips the durable global guard tool freeze, durably
// pauses every live non-terminal task, and cancels active chat sessions.
func (s *Server) activateEmergencyStop(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Reason string `json:"reason"`
	}
	_ = decodeBody(w, r, &req)
	actor := "admin"
	if id := operatorFrom(r); id != nil && strings.TrimSpace(id.Operator.Username) != "" {
		actor = id.Operator.Username
	}
	state := guard.SetGlobalToolFreeze(true, req.Reason, actor)
	s.persistEmergencyStopState(state)

	cause := agent.Causef("emergency_stop", "emergency stop activated", "%s", state.Reason)
	pausedTasks := 0
	if s.engine != nil && s.m != nil {
		for _, t := range s.m.List() {
			if t == nil {
				continue
			}
			life := t.lifecycleSnapshot()
			if isTerminalStatus(life.Status) || (life.Paused && s.engine.IsPaused(t.ID)) {
				continue
			}
			if _, err := s.applyTaskControlWithCause(t, "pause", cause); err == nil {
				pausedTasks++
			} else if !s.engine.IsPaused(t.ID) {
				s.engine.Pause(t.ID, cause)
				_ = s.m.ApplyTaskPause(t.ID)
				pausedTasks++
			}
		}
	}
	cancelledChats := s.cancelAllChats(cause)
	s.recordAudit(r.Context(), actor, "emergency_stop.activated", "system", "global", map[string]any{
		"reason":          state.Reason,
		"paused_tasks":    pausedTasks,
		"cancelled_chats": cancelledChats,
	})
	log.Printf("[emergency-stop] activated by %s (paused_tasks=%d, cancelled_chats=%d, reason=%q)", actor, pausedTasks, cancelledChats, state.Reason)
	writeJSON(w, http.StatusOK, map[string]any{
		"freeze":          state,
		"paused_tasks":    pausedTasks,
		"cancelled_chats": cancelledChats,
	})
}

// resumeEmergencyStop lifts the durable global tool freeze. Tasks paused during
// the freeze stay paused until explicitly resumed by an operator.
func (s *Server) resumeEmergencyStop(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Reason string `json:"reason"`
	}
	_ = decodeBody(w, r, &req)
	actor := "admin"
	if id := operatorFrom(r); id != nil && strings.TrimSpace(id.Operator.Username) != "" {
		actor = id.Operator.Username
	}
	state := guard.SetGlobalToolFreeze(false, req.Reason, actor)
	s.persistEmergencyStopState(state)
	s.recordAudit(r.Context(), actor, "emergency_stop.resumed", "system", "global", map[string]any{
		"reason": strings.TrimSpace(req.Reason),
	})
	log.Printf("[emergency-stop] lifted by %s", actor)
	writeJSON(w, http.StatusOK, map[string]any{"freeze": state})
}

func (s *Server) recordAudit(ctx context.Context, actor, action, resourceType, resourceID string, detail any) {
	if s == nil || s.m == nil || s.m.pg == nil {
		return
	}
	if err := s.m.pg.RecordAuditEvent(ctx, actor, action, resourceType, resourceID, detail); err != nil {
		log.Printf("[audit] failed to record %s: %v", action, err)
	}
}
