// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/itskaism/kudeta/db"
)

// pgListCommands pages the tool-execution log, optionally narrowed by the
// exploration id and a keyword.
func (s *Server) pgListCommands(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	page := atoiDefault(query.Get("page"), 0)
	size := atoiDefault(query.Get("size"), 50)
	records, total, err := s.m.PG().ListCommands(commandTaskFilter(query.Get("task")), query.Get("q"), page, size)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"commands": records, "total": total})
}

// pgToolStats summarizes tool calls over the whole filtered set, not the page.
func (s *Server) pgToolStats(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	pg := s.m.PG()
	if pg == nil {
		writeJSON(w, http.StatusOK, map[string]any{"stats": []db.ToolStat{}})
		return
	}
	stats, err := pg.ToolStats(commandTaskFilter(query.Get("task")), query.Get("q"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"stats": stats})
}

// commandTaskFilter treats an absent or malformed exploration id as unfiltered,
// matching the history endpoints' lenient contract.
func commandTaskFilter(raw string) *int64 {
	if raw == "" {
		return nil
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil
	}
	return &id
}

func (s *Server) pgListLLMRecords(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	page := atoiDefault(query.Get("page"), 0)
	size := atoiDefault(query.Get("size"), 50)
	records, total, err := s.m.PG().ListLLMRecords(query.Get("model"), query.Get("session"), query.Get("task"), page, size)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"records": records, "total": total})
}

// pgTokenByModel reads the always-on usage ledger, so interrupted, rotated and
// per-agent-bound calls are all included.
func (s *Server) pgTokenByModel(w http.ResponseWriter, r *http.Request) {
	task := strings.TrimSpace(r.URL.Query().Get("task"))
	if task == "" {
		writeErr(w, http.StatusBadRequest, "missing task")
		return
	}
	pg := s.m.PG()
	if pg == nil {
		writeJSON(w, http.StatusOK, map[string]any{"models": []db.ModelTokenStat{}})
		return
	}
	models, err := pg.TokenByModel(task)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}

func (s *Server) pgUsageStats(w http.ResponseWriter, r *http.Request) {
	pg := s.m.PG()
	if pg == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"by_profile": []db.ProfileUsage{}, "daily": []db.ProfileDayUsage{},
		})
		return
	}
	days := atoiDefault(r.URL.Query().Get("days"), 365)
	byProfile, err := pg.UsageByProfile()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	daily, err := pg.UsageDaily(days)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"by_profile": byProfile, "daily": daily})
}

func (s *Server) pgLLMTasks(w http.ResponseWriter, r *http.Request) {
	tasks, err := s.m.PG().LLMTasks()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
}

func (s *Server) pgDeleteLLMRecords(w http.ResponseWriter, r *http.Request) {
	task := strings.TrimSpace(r.URL.Query().Get("task"))
	if task == "" {
		writeErr(w, http.StatusBadRequest, "missing task")
		return
	}
	deleted, err := s.m.PG().DeleteLLMRecords(task)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted})
}

func (s *Server) pgGetLLMRecord(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, errChatUploadBadID)
		return
	}
	record, err := s.m.PG().GetLLMRecord(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, record)
}
