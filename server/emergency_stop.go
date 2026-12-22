// SPDX-License-Identifier: AGPL-3.0-or-later
// Admin-only emergency stop controls: global tool freeze + immediate pause of active tasks.

package server

import (
	"log"
	"net/http"
	"strings"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/guard"
)

func (s *Server) getEmergencyStop(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, guard.GlobalToolFreeze())
}

// activateEmergencyStop trips the process-wide guard tool freeze and pauses
// every live running task so autonomous activity halts immediately.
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

	pausedTasks := 0
	if s.engine != nil && s.m != nil {
		cause := agent.Causef("emergency_stop", "emergency stop activated", "%s", state.Reason)
		for _, t := range s.m.List() {
			if t == nil || t.Status == "done" || t.Status == "failed" || t.Status == "timeout" || s.engine.IsPaused(t.ID) {
				continue
			}
			s.engine.Pause(t.ID, cause)
			pausedTasks++
		}
	}
	log.Printf("[emergency-stop] activated by %s (paused_tasks=%d, reason=%q)", actor, pausedTasks, state.Reason)
	writeJSON(w, http.StatusOK, map[string]any{
		"freeze":       state,
		"paused_tasks": pausedTasks,
	})
}

// resumeEmergencyStop lifts the process-wide global tool freeze. Tasks paused
// during the freeze remain paused until explicitly resumed by an operator.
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
	log.Printf("[emergency-stop] lifted by %s", actor)
	writeJSON(w, http.StatusOK, map[string]any{"freeze": state})
}
