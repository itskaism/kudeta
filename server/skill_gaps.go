// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"log"
	"net/http"
	"strconv"
)

// skillGaps reports skills the agent requested but the platform did not ship,
// aggregated from skill_usage misses. Read-only: it creates nothing.
func (s *Server) skillGaps(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 500 {
			writeErr(w, 400, "limit must be an integer between 1 and 500")
			return
		}
		limit = n
	}
	gaps, err := s.m.PG().SkillGaps(r.Context(), limit)
	if err != nil {
		log.Printf("[skills] gap query failed: %v", err)
		writeErr(w, 500, "skill gap query failed")
		return
	}
	writeJSON(w, 200, map[string]any{"gaps": gaps, "count": len(gaps)})
}
