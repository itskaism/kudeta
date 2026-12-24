// SPDX-License-Identifier: AGPL-3.0-or-later
// HTTP traffic recording list, delete, exchange detail, and blob streaming handlers.

package server

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/itskaism/kudeta/traffic"
)

func (s *Server) getTraffic(w http.ResponseWriter, r *http.Request) {
	tr := s.m.Traffic()
	if tr == nil {
		writeJSON(w, 200, map[string]any{"enabled": false, "exchanges": []any{}})
		return
	}
	q := r.URL.Query()
	page := atoiDefault(q.Get("page"), 0)
	size := atoiDefault(q.Get("size"), 100)
	ex, matched, _ := tr.Page(traffic.PageQuery{
		Host:    q.Get("host"),
		Method:  q.Get("method"),
		Query:   q.Get("q"),
		Body:    q.Get("body"),
		Path:    q.Get("path"),
		Status:  q.Get("status"),
		RespMin: int64(atoiDefault(q.Get("resp_min"), -1)),
		RespMax: int64(atoiDefault(q.Get("resp_max"), -1)),
		Sort:    q.Get("sort"),
		Order:   q.Get("order"),
	}, page, size)
	count, _ := tr.CountNoFlush() // unfiltered global total; Page already flushed
	writeJSON(w, 200, map[string]any{
		"enabled":   s.m.TrafficEnabled(), // mirrors the capture toggle
		"proxy":     s.m.ProxyAddr(),
		"count":     count,   // total recorded, unfiltered
		"total":     matched, // rows matching the filter, for pagination
		"page":      page,
		"size":      size,
		"exchanges": trafficDTOs(ex),
	})
}

// getTrafficHosts lists distinct hosts with counts for the target picker.
func (s *Server) getTrafficHosts(w http.ResponseWriter, r *http.Request) {
	tr := s.m.Traffic()
	if tr == nil {
		writeJSON(w, 200, map[string]any{"hosts": []any{}})
		return
	}
	hosts, err := tr.Hosts()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"hosts": hosts})
}

// getTrafficPassive runs a zero-packet passive security scan over captured
// exchanges filtered by host, task_id, min_severity, and limit.
func (s *Server) getTrafficPassive(w http.ResponseWriter, r *http.Request) {
	tr := s.m.Traffic()
	if tr == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"enabled":  false,
			"count":    0,
			"findings": []traffic.PassiveFinding{},
		})
		return
	}
	q := r.URL.Query()
	host := strings.TrimSpace(q.Get("host"))

	var taskID int64
	if rawTask := strings.TrimSpace(q.Get("task_id")); rawTask != "" {
		n, err := strconv.ParseInt(rawTask, 10, 64)
		if err != nil || n <= 0 {
			writeErr(w, http.StatusBadRequest, "bad task_id")
			return
		}
		taskID = n
	}

	minSev := strings.ToLower(strings.TrimSpace(q.Get("min_severity")))
	switch minSev {
	case "", "high", "medium", "low", "info":
	default:
		writeErr(w, http.StatusBadRequest, "invalid min_severity: expected high, medium, low, or info")
		return
	}

	limit := 50
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		if n, err := strconv.Atoi(rawLimit); err == nil {
			limit = n
		}
	}
	if limit < 1 {
		limit = 1
	} else if limit > 200 {
		limit = 200
	}

	findings, err := tr.PassiveScan(r.Context(), traffic.PassiveScanOptions{
		Host:        host,
		TaskID:      taskID,
		MinSeverity: minSev,
		Limit:       limit,
	})
	if err != nil {
		msg := err.Error()
		if strings.HasPrefix(msg, "invalid ") || strings.HasPrefix(msg, "cannot parse host") {
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
		writeErr(w, http.StatusInternalServerError, msg)
		return
	}
	if findings == nil {
		findings = []traffic.PassiveFinding{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":  true,
		"count":    len(findings),
		"findings": findings,
	})
}

// deleteTraffic removes every host containing the query substring — the page
// filter is substring-based, so what was filtered is what goes: index rows and
// each host's tree, then a blob GC for unreferenced bodies. Empty host → 400.
// Returns the deletion count.
func (s *Server) deleteTraffic(w http.ResponseWriter, r *http.Request) {
	tr := s.m.Traffic()
	if tr == nil {
		writeErr(w, 404, "traffic disabled")
		return
	}
	host := strings.TrimSpace(r.URL.Query().Get("host"))
	if host == "" {
		writeErr(w, 400, "missing host")
		return
	}
	n, err := tr.DeleteHost(host)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"deleted": n})
}

// deleteTrafficHosts removes a set of exact hosts from the JSON body
// {"hosts": [...]}, the multi-select path. Exact matching keeps
// "api.example.com" from sweeping "api.example.com.cn".
func (s *Server) deleteTrafficHosts(w http.ResponseWriter, r *http.Request) {
	tr := s.m.Traffic()
	if tr == nil {
		writeErr(w, 404, "traffic disabled")
		return
	}
	var req struct {
		Hosts []string `json:"hosts"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "invalid body")
		return
	}
	hosts := make([]string, 0, len(req.Hosts))
	for _, h := range req.Hosts {
		if h = strings.TrimSpace(h); h != "" {
			hosts = append(hosts, h)
		}
	}
	if len(hosts) == 0 {
		writeErr(w, 400, "missing hosts")
		return
	}
	n, err := tr.DeleteHostsExact(hosts)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"deleted": n})
}

// deleteAllTraffic purges every exchange and compacts the index so the space
// returns to the filesystem — an empty index is the cheapest moment to rewrite
// it. Evidence already bound to findings lives elsewhere and stays. Returns the
// deletion count and reclaimed index bytes.
func (s *Server) deleteAllTraffic(w http.ResponseWriter, r *http.Request) {
	tr := s.m.Traffic()
	if tr == nil {
		writeErr(w, 404, "traffic disabled")
		return
	}
	n, reclaimed, err := tr.DeleteAll()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	actor := "admin"
	if op := operatorFrom(r); op != nil && strings.TrimSpace(op.Operator.Username) != "" {
		actor = op.Operator.Username
	}
	s.recordAudit(r.Context(), actor, "traffic.deleted_all", "traffic", "all", map[string]any{
		"deleted":   n,
		"reclaimed": reclaimed,
	})
	writeJSON(w, 200, map[string]any{"deleted": n, "reclaimed": reclaimed})
}

// getTrafficExchange reads one full raw exchange on demand; bodies are not part
// of the paged list.
func (s *Server) getTrafficExchange(w http.ResponseWriter, r *http.Request) {
	tr := s.m.Traffic()
	if tr == nil {
		writeErr(w, 404, "traffic disabled")
		return
	}
	id := r.URL.Query().Get("id")
	if id == "" {
		writeErr(w, 400, "missing id")
		return
	}
	req, resp, err := tr.Get(id)
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"req": req, "resp": resp})
}

// getTrafficBlob streams an oversized body by sha256. Past the inline
// threshold an exchange carries only a preview plus an "@blob sha256:<hash>"
// pointer, and this is how the UI fetches the whole thing. It streams because
// these bodies are too large to hold in memory.
func (s *Server) getTrafficBlob(w http.ResponseWriter, r *http.Request) {
	tr := s.m.Traffic()
	if tr == nil {
		writeErr(w, 404, "traffic disabled")
		return
	}
	hash := strings.TrimSpace(r.URL.Query().Get("hash"))
	if hash == "" {
		writeErr(w, 400, "missing hash")
		return
	}
	f, size, err := tr.Blob(hash)
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", hash+".bin"))
	if _, err := io.Copy(w, f); err != nil {
		log.Printf("[traffic] blob %s download interrupted: %v", hash, err)
	}
}
