// SPDX-License-Identifier: AGPL-3.0-or-later
// Per-task production and cost baseline endpoint.

package server

import (
	"database/sql"
	"errors"
	"log"
	"net/http"
	"strconv"
)

// taskOutcome answers with one task's outcome record: finding and retest
// counts, token totals, tool calls, skill misses and wall time. It is the
// measurement input for later RSI comparisons and never influences the agent.
func (s *Server) taskOutcome(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 400, "invalid task id")
		return
	}
	outcome, err := s.m.PG().TaskOutcome(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, 404, "task not found")
		return
	}
	if err != nil {
		log.Printf("[tasks] outcome query failed for %d: %v", id, err)
		writeErr(w, 500, "outcome query failed")
		return
	}
	writeJSON(w, 200, outcome)
}
