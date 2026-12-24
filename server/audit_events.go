// SPDX-License-Identifier: AGPL-3.0-or-later
// Persistent security audit trail, Prometheus operational metrics, and
// non-secret global configuration snapshot export/import endpoints.

package server

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/egress"
	"github.com/itskaism/kudeta/guard"
)

func (s *Server) listAuditEvents(w http.ResponseWriter, r *http.Request) {
	if s.m == nil || s.m.pg == nil {
		writeErr(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	q := r.URL.Query()
	action := strings.TrimSpace(q.Get("action"))
	limit := atoiDefault(q.Get("limit"), 50)
	offset := atoiDefault(q.Get("offset"), 0)
	items, total, err := s.m.pg.ListAuditEvents(r.Context(), action, limit, offset)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": items,
		"total": total,
	})
}

// getSystemMetrics emits Prometheus text exposition operational telemetry
// (admin-only, never leaks secrets or engagement payloads).
func (s *Server) getSystemMetrics(w http.ResponseWriter, _ *http.Request) {
	var b strings.Builder
	writeMetric := func(help, typ, name string, lines ...string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
		for _, ln := range lines {
			b.WriteString(ln)
			b.WriteByte('\n')
		}
	}

	freezeVal := 0
	if guard.GlobalToolFreeze().Active {
		freezeVal = 1
	}
	writeMetric("Whether the global emergency stop freeze is active (1=active, 0=inactive).", "gauge",
		"kudeta_emergency_stop_active",
		fmt.Sprintf("kudeta_emergency_stop_active %d", freezeVal))

	uptime := 0.0
	if !s.startedAt.IsZero() {
		uptime = time.Since(s.startedAt).Seconds()
	}
	writeMetric("Process uptime in seconds.", "gauge",
		"kudeta_uptime_seconds",
		fmt.Sprintf("kudeta_uptime_seconds %.3f", uptime))

	byStatus := map[string]int{
		"created": 0, "running": 0, "paused": 0, "done": 0, "failed": 0, "timeout": 0,
	}
	pausedCount := 0
	if s.m != nil {
		for _, t := range s.m.List() {
			if t == nil {
				continue
			}
			life := t.lifecycleSnapshot()
			byStatus[life.Status]++
			if life.Paused || (s.engine != nil && s.engine.IsPaused(t.ID)) {
				pausedCount++
			}
		}
	}
	statusKeys := make([]string, 0, len(byStatus))
	for k := range byStatus {
		statusKeys = append(statusKeys, k)
	}
	sort.Strings(statusKeys)
	taskLines := make([]string, 0, len(statusKeys))
	for _, k := range statusKeys {
		taskLines = append(taskLines, fmt.Sprintf(`kudeta_tasks_total{status=%q} %d`, k, byStatus[k]))
	}
	writeMetric("Current tasks partitioned by status.", "gauge", "kudeta_tasks_total", taskLines...)
	writeMetric("Current number of paused tasks.", "gauge", "kudeta_tasks_paused",
		fmt.Sprintf("kudeta_tasks_paused %d", pausedCount))

	wUse, wCap, rUse, rCap := agent.BrowserSlotStats()
	writeMetric("Browser-MCP concurrent slots currently in use by role bucket.", "gauge",
		"kudeta_browser_slots_in_use",
		fmt.Sprintf(`kudeta_browser_slots_in_use{role="worker"} %d`, wUse),
		fmt.Sprintf(`kudeta_browser_slots_in_use{role="reserved"} %d`, rUse))
	writeMetric("Browser-MCP configured slot capacity by role bucket.", "gauge",
		"kudeta_browser_slots_capacity",
		fmt.Sprintf(`kudeta_browser_slots_capacity{role="worker"} %d`, wCap),
		fmt.Sprintf(`kudeta_browser_slots_capacity{role="reserved"} %d`, rCap))

	writeMetric("Total synthetic 429 stagnant-loop preemptions issued by egress gateways.", "counter",
		"kudeta_egress_loop_preemptions_total",
		fmt.Sprintf("kudeta_egress_loop_preemptions_total %d", egress.TotalLoopPreemptions()))

	profileCount := 0
	if s.m != nil && s.m.pg != nil {
		if profs, err := s.m.pg.ListProfiles(); err == nil {
			profileCount = len(profs)
		}
	}
	writeMetric("Configured LLM profiles.", "gauge", "kudeta_llm_profiles_total",
		fmt.Sprintf("kudeta_llm_profiles_total %d", profileCount))

	writeHistogram := func(help, name string, series []agent.DurationHistogramSeries) {
		if len(series) == 0 {
			return
		}
		lines := make([]string, 0, len(series)*13)
		for _, ser := range series {
			for i, bound := range ser.Bounds {
				lines = append(lines, fmt.Sprintf(`%s_bucket{role=%q,status=%q,le="%g"} %d`, name, ser.Role, ser.Status, bound, ser.Buckets[i]))
			}
			lines = append(lines, fmt.Sprintf(`%s_bucket{role=%q,status=%q,le="+Inf"} %d`, name, ser.Role, ser.Status, ser.Count))
			lines = append(lines, fmt.Sprintf(`%s_sum{role=%q,status=%q} %.6f`, name, ser.Role, ser.Status, ser.Sum))
			lines = append(lines, fmt.Sprintf(`%s_count{role=%q,status=%q} %d`, name, ser.Role, ser.Status, ser.Count))
		}
		writeMetric(help, "histogram", name, lines...)
	}
	hists := agent.SnapshotDurationHistograms()
	writeHistogram("LLM turn latency in seconds partitioned by role and outcome.", "kudeta_llm_call_duration_seconds", hists.LLM)
	writeHistogram("Tool execution duration in seconds partitioned by role and outcome.", "kudeta_tool_exec_duration_seconds", hists.Tool)

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(b.String()))
}

type configSnapshotDoc struct {
	Version    string                     `json:"version"`
	ExportedAt string                     `json:"exported_at"`
	Settings   map[string]string          `json:"settings"`
	Categories []string                   `json:"task_categories,omitempty"`
	Profiles   []configSnapshotLLMProfile `json:"llm_profiles,omitempty"`
}

type configSnapshotLLMProfile struct {
	Name            string  `json:"name"`
	Format          string  `json:"format"`
	BaseURL         string  `json:"base_url,omitempty"`
	Proxy           string  `json:"proxy,omitempty"`
	Model           string  `json:"model"`
	RatePerSecond   float64 `json:"rate_per_second"`
	RatePerMinute   float64 `json:"rate_per_minute"`
	MaxConcurrency  int     `json:"max_concurrency"`
	ContextWindowK  int     `json:"context_window_k"`
	ReasoningEffort string  `json:"reasoning_effort,omitempty"`
	ThinkingType    string  `json:"thinking_type,omitempty"`
	Priority        int     `json:"priority"`
	PoolExclude     bool    `json:"pool_exclude"`
	Streaming       bool    `json:"streaming"`
	MaxTokens       int     `json:"max_tokens"`
}

func isSnapshotSafeSetting(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	if k == "" {
		return false
	}
	for _, blocked := range []string{
		"pass", "secret", "token", "key", "jwt", "auth", "cookie",
		"schema_digest", "backfill", "upgrade", "hot_indexes", "emergency_stop",
	} {
		if strings.Contains(k, blocked) {
			return false
		}
	}
	return true
}

// exportConfigSnapshot exports non-secret global system configuration (safe
// operational settings, task categories, and redacted LLM profile metadata).
func (s *Server) exportConfigSnapshot(w http.ResponseWriter, r *http.Request) {
	if s.m == nil || s.m.pg == nil {
		writeErr(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	allSettings, err := s.m.pg.AllSettings()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	safeSettings := make(map[string]string)
	for k, v := range allSettings {
		if isSnapshotSafeSetting(k) {
			safeSettings[k] = v
		}
	}
	var categories []string
	if cats, err := s.m.pg.ListTaskCategories(); err == nil {
		for _, c := range cats {
			categories = append(categories, c.Name)
		}
	}
	var profiles []configSnapshotLLMProfile
	if profs, err := s.m.pg.ListProfiles(); err == nil {
		for _, p := range profs {
			profiles = append(profiles, configSnapshotLLMProfile{
				Name:            p.Name,
				Format:          p.Format,
				BaseURL:         p.BaseURL,
				Proxy:           p.Proxy,
				Model:           p.Model,
				RatePerSecond:   p.RatePerSecond,
				RatePerMinute:   p.RatePerMinute,
				MaxConcurrency:  p.MaxConcurrency,
				ContextWindowK:  p.ContextWindowK,
				ReasoningEffort: p.ReasoningEffort,
				ThinkingType:    p.ThinkingType,
				Priority:        p.Priority,
				PoolExclude:     p.PoolExclude,
				Streaming:       p.Streaming,
				MaxTokens:       p.MaxTokens,
			})
		}
	}

	actor := "admin"
	if id := operatorFrom(r); id != nil && strings.TrimSpace(id.Operator.Username) != "" {
		actor = id.Operator.Username
	}
	s.recordAudit(r.Context(), actor, "config_snapshot.exported", "system", "global", map[string]any{
		"settings":   len(safeSettings),
		"categories": len(categories),
		"profiles":   len(profiles),
	})

	w.Header().Set("Content-Disposition", `attachment; filename="kudeta-config-snapshot.json"`)
	writeJSON(w, http.StatusOK, configSnapshotDoc{
		Version:    "1",
		ExportedAt: time.Now().UTC().Format(time.RFC3339),
		Settings:   safeSettings,
		Categories: categories,
		Profiles:   profiles,
	})
}

// importConfigSnapshot restores safe operational settings and task categories
// from a previously exported snapshot without touching credentials or keys.
func (s *Server) importConfigSnapshot(w http.ResponseWriter, r *http.Request) {
	if s.m == nil || s.m.pg == nil {
		writeErr(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	var doc configSnapshotDoc
	if err := decodeBody(w, r, &doc); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid config snapshot: "+err.Error())
		return
	}
	if doc.Version != "1" {
		writeErr(w, http.StatusBadRequest, "unsupported snapshot version (expected \"1\")")
		return
	}
	appliedSettings := 0
	skippedSettings := 0
	for k, v := range doc.Settings {
		if !isSnapshotSafeSetting(k) {
			skippedSettings++
			continue
		}
		if err := s.m.pg.SetSetting(k, v); err != nil {
			writeErr(w, http.StatusInternalServerError, "failed to restore setting "+k+": "+err.Error())
			return
		}
		appliedSettings++
	}
	createdCategories := 0
	for _, cat := range doc.Categories {
		name := strings.TrimSpace(cat)
		if name == "" {
			continue
		}
		if _, err := s.m.pg.CreateTaskCategory(name); err == nil {
			createdCategories++
		}
	}

	actor := "admin"
	if id := operatorFrom(r); id != nil && strings.TrimSpace(id.Operator.Username) != "" {
		actor = id.Operator.Username
	}
	s.recordAudit(r.Context(), actor, "config_snapshot.imported", "system", "global", map[string]any{
		"applied_settings":   appliedSettings,
		"skipped_settings":   skippedSettings,
		"created_categories": createdCategories,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"applied_settings":   appliedSettings,
		"skipped_settings":   skippedSettings,
		"created_categories": createdCategories,
	})
}
