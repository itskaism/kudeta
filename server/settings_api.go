// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/itskaism/kudeta/agent"
)

// getSettings returns the runtime switches the UI edits. Secret search keys
// only appear as *_key_set booleans so the UI can show "configured" without the
// value being echoed.
func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.settingsPayload())
}

func (s *Server) settingsPayload() map[string]any {
	on, backend, braveKey, tavilyKey, proxy := s.m.WebSearch()
	pyStored, _, _ := s.m.pg.GetSetting(settingPythonInterp)
	concOn, concLimit := s.m.ConcurrencyLimit()
	if concLimit == 0 {
		concLimit = defaultConcurrencyLimit // echo a sane default while off
	}
	targetRPS, targetBurst := s.targetRateLimit()
	// Surface the stored backlink base and the effective digest interval, the
	// latter as its default so the input shows a usable value.
	notifyBase, _, _ := s.m.pg.GetSetting(settingNotifyPublicBaseURL)
	digest := notifyDefaultDigestMinutes
	if v, ok, _ := s.m.pg.GetSetting(settingNotifyDigestMinutes); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
			digest = n
		}
	}
	refreshHours := opsecRefreshDefaultHours
	if v, ok, _ := s.m.pg.GetSetting(settingOpsecPoolRefreshHours); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 {
			refreshHours = n
		}
	}
	return map[string]any{
		"traffic_capture":          s.m.TrafficEnabled(),
		"agent_traffic_binding":    s.m.pg.GetBool(settingAgentTrafficBinding, false),
		"finding_retest_auto":      s.m.pg.GetBool(settingFindingRetestAuto, true),
		"llm_record":               s.m.LLMRecordEnabled(),
		"web_search_enabled":       on,
		"web_search_backend":       backend,
		"brave_key_set":            strings.TrimSpace(braveKey) != "",
		"tavily_key_set":           strings.TrimSpace(tavilyKey) != "",
		"web_search_searxng_url":   s.m.WebSearchSearXNGURL(),
		"web_search_proxy":         proxy,                       // dedicated egress proxy; empty = direct
		"global_proxy":             s.m.GlobalProxy(),           // fixed target-traffic route; empty fails closed without deployment opt-in
		"python_interpreter":       strings.TrimSpace(pyStored), // empty = runtime detection
		"workers":                  s.m.Workers(),               // worker concurrency for tasks started later
		"task_concurrency_enabled": concOn,                      // task cap switch, off by default
		"task_concurrency_limit":   concLimit,                   // cap while on, 5 by default
		// Per-host target throttle. Zero on either value disables it.
		"target_rps":   targetRPS,
		"target_burst": targetBurst,
		// Retention: days of terminal workspaces to keep (0 disables), and whether
		// the database rows go with their files.
		"retention_days":  s.retentionDays(),
		"retention_tasks": s.retentionTasks(),
		// Failover pool (off by default). While on, agents on the active profile
		// move to the next one when it is unavailable; bind_fallback only matters
		// then and is off by default.
		"llm_pool_enabled":       s.m.LLMPoolEnabled(),
		"llm_pool_bind_fallback": s.m.LLMPoolBindFallback(),
		// Constraint injection scope (both on by default): splices this task's
		// allow/deny constraints into the matching agent prompts.
		"constraints_inject_planner": s.constraintInjectPlanner(),
		"constraints_inject_worker":  s.constraintInjectWorker(),
		// Experimental noa context compaction (off by default): noa takes over
		// compaction for the four agent kinds; read per run, so later runs only.
		"noa_compaction":     s.m.NoaCompactionEnabled(),
		"antislop_responses": s.m.AntiSlopResponsesEnabled(),
		"opsec_mode":       s.m.OpsecEnabled(),
		"opsec_proxy_pool": s.opsecPool(),
		"opsec_chain_len":  s.opsecChainLen(),
		"opsec_strict":     os.Getenv("OPSEC_STRICT") == "1",
		"opsec_vpn":        s.m.OpsecVPN(),
		// Pool refresh period in hours; 0 disables the background refresh.
		"opsec_pool_refresh_hours": refreshHours,
		// IM push globals. Channels are resources under /api/notify/*; only these
		// three apply to every channel and live here.
		"notify_enabled":             s.m.pg.GetBool(settingNotifyEnabled, true),
		"notify_public_base_url":     notifyBase,
		"notify_digest_interval_min": digest,
	}
}

// pgDetectPython re-runs interpreter detection and stores the result.
func (s *Server) pgDetectPython(w http.ResponseWriter, r *http.Request) {
	p := detectPython()
	if p == "" {
		writeErr(w, 404, "no python detected (neither python3 nor python is on PATH)")
		return
	}
	if err := s.m.pg.SetSetting(settingPythonInterp, p); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"python_interpreter": p})
}

// putSettings applies a partial settings update. A traffic_capture change
// rebuilds the agents through applyLLM so the new proxy, tools and prompt state
// take hold: off means no proxy config, no traffic tools and no proxy prompt.
func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TrafficCapture      *bool `json:"traffic_capture"`
		AgentTrafficBinding *bool `json:"agent_traffic_binding"`
		FindingRetestAuto   *bool `json:"finding_retest_auto"`
		LLMRecord           *bool `json:"llm_record"` // LLM recording, off by default, takes effect immediately
		// Web search. The enabled/backend pair toggles the tool; the keys are
		// optional — null keeps a stored key, "" clears it.
		WebSearchEnabled    *bool   `json:"web_search_enabled"`
		WebSearchBackend    *string `json:"web_search_backend"`
		BraveKey            *string `json:"brave_search_api_key"`
		TavilyKey           *string `json:"tavily_search_api_key"`
		WebSearchSearXNGURL *string `json:"web_search_searxng_url"` // self-hosted SearXNG base URL; null keeps, "" clears
		WebSearchProxy      *string `json:"web_search_proxy"`       // dedicated egress proxy; null keeps, "" clears
		GlobalProxy      *string `json:"global_proxy"`       // fixed egress route; null keeps, empty fails closed without deployment opt-in
		PythonInterp     *string `json:"python_interpreter"` // interpreter path for the custom script tool
		Workers          *int    `json:"workers"`            // worker concurrency (>0), for tasks started later
		// Per-host target throttle; zero on either value disables it.
		TargetRPS   *float64 `json:"target_rps"`
		TargetBurst *float64 `json:"target_burst"`
		// Retention window in days (0 disables) and row deletion switch.
		RetentionDays  *int  `json:"retention_days"`
		RetentionTasks *bool `json:"retention_tasks"`
		// Task concurrency cap. Off is unlimited; on, extra tasks queue and start
		// as slots free.
		ConcurrencyEnabled *bool `json:"task_concurrency_enabled"`
		ConcurrencyLimit   *int  `json:"task_concurrency_limit"`
		// Failover pool switches. Both reshape the provider chain and go through
		// the applyLLM path below.
		LLMPoolEnabled      *bool `json:"llm_pool_enabled"`
		LLMPoolBindFallback *bool `json:"llm_pool_bind_fallback"`
		// Constraint injection scope (both on by default): agents read these every
		// round, so no rebuild is needed.
		ConstraintsInjectPlanner *bool `json:"constraints_inject_planner"`
		ConstraintsInjectWorker  *bool `json:"constraints_inject_worker"`
		// Experimental noa compaction, off by default: read per run, later runs only.
		NoaCompaction *bool `json:"noa_compaction"`
		// Runtime Anti Slop v4.1.2 prose filter, on by default: read per run.
		AntiSlopResponses *bool `json:"antislop_responses"`
		// Rotating HTTP identity and the noise doctrine.
		Opsec          *bool   `json:"opsec_mode"`
		OpsecProxyPool *string `json:"opsec_proxy_pool"`
		OpsecStrict    *bool   `json:"opsec_strict"`
		OpsecChainLen  *int    `json:"opsec_chain_len"`
		OpsecVPN       *bool   `json:"opsec_vpn"`
		// Zero disables the pool refresh; the default is six hours.
		OpsecPoolRefresh *int `json:"opsec_pool_refresh_hours"`
		// IM push globals: the delivery engine re-reads them every round, so they
		// apply immediately without a rebuild or restart.
		NotifyEnabled    *bool   `json:"notify_enabled"`
		NotifyBaseURL    *string `json:"notify_public_base_url"`
		NotifyDigestMins *int    `json:"notify_digest_interval_min"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if req.Opsec != nil {
		if err := s.m.SetOpsec(*req.Opsec); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if *req.Opsec {
			s.startStealth()
		} else {
			s.stopStealth()
		}
	}
	if req.OpsecVPN != nil {
		if err := s.m.SetOpsecVPN(*req.OpsecVPN); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if *req.OpsecVPN {
			s.startWarp()
		} else {
			_ = os.Remove(filepath.Join(s.m.dir, ".opsec", "warp", "enabled"))
			if out, err := exec.Command("/bin/sh", "/usr/local/opsec/bin/opsec-warp", "stop").CombinedOutput(); err != nil {
				log.Printf("[opsec] warp stop: %v (%s)", err, strings.TrimSpace(string(out)))
			}
		}
	}
	if req.OpsecStrict != nil {
		v := "0"
		if *req.OpsecStrict {
			v = "1"
		}
		if err := s.m.pg.SetSetting(settingOpsecStrict, v); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		_ = os.Setenv("OPSEC_STRICT", v)
	}
	if req.OpsecChainLen != nil {
		n := *req.OpsecChainLen
		if n < 0 || n > 5 {
			writeErr(w, 400, "opsec_chain_len must be 0..5")
			return
		}
		if n == 0 {
			n = 1
		}
		if err := s.m.pg.SetSetting(settingOpsecChainLen, strconv.Itoa(n)); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		s.applyOpsecPool()
	}
	if req.OpsecProxyPool != nil {
		if err := s.m.pg.SetSetting(settingOpsecProxyPool, strings.TrimSpace(*req.OpsecProxyPool)); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		s.applyOpsecPool()
	}
	if req.OpsecPoolRefresh != nil {
		if *req.OpsecPoolRefresh < 0 {
			writeErr(w, 400, "opsec_pool_refresh_hours must be >= 0")
			return
		}
		if err := s.m.pg.SetSetting(settingOpsecPoolRefreshHours, strconv.Itoa(*req.OpsecPoolRefresh)); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.ConstraintsInjectPlanner != nil {
		if err := s.m.pg.SetBool(settingConstraintsInjectPlanner, *req.ConstraintsInjectPlanner); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.ConstraintsInjectWorker != nil {
		if err := s.m.pg.SetBool(settingConstraintsInjectWorker, *req.ConstraintsInjectWorker); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.NoaCompaction != nil {
		// Read per run: later runs pick it up without applyLLM.
		if err := s.m.SetNoaCompaction(*req.NoaCompaction); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.AntiSlopResponses != nil {
		// Read per run: later runs pick it up without applyLLM.
		if err := s.m.SetAntiSlopResponses(*req.AntiSlopResponses); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	// Push globals are re-read every delivery round, so no restart is needed.
	if req.NotifyEnabled != nil {
		if err := s.m.pg.SetBool(settingNotifyEnabled, *req.NotifyEnabled); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.NotifyBaseURL != nil {
		// Trim trailing slashes: backlinks are joined as "%s/function/...", so a
		// trailing slash would produce "//function/...".
		base := trimTrailingSlash(strings.TrimSpace(*req.NotifyBaseURL))
		if base != "" && !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
			writeErr(w, 400, "backlink base URL must start with http:// or https://")
			return
		}
		if err := s.m.pg.SetSetting(settingNotifyPublicBaseURL, base); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.NotifyDigestMins != nil {
		// One minute is the floor; anything shorter is effectively realtime, which
		// the channel should use instead.
		if *req.NotifyDigestMins < 1 || *req.NotifyDigestMins > 24*60 {
			writeErr(w, 400, "digest interval must be between 1 and 1440 minutes")
			return
		}
		if err := s.m.pg.SetSetting(settingNotifyDigestMinutes, strconv.Itoa(*req.NotifyDigestMins)); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.Workers != nil {
		if err := s.m.SetWorkers(*req.Workers); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
	}
	if req.TargetRPS != nil || req.TargetBurst != nil {
		rps, burst := s.targetRateLimit()
		if req.TargetRPS != nil {
			if *req.TargetRPS < 0 {
				writeErr(w, 400, "target_rps must be >= 0")
				return
			}
			rps = *req.TargetRPS
		}
		if req.TargetBurst != nil {
			if *req.TargetBurst < 0 {
				writeErr(w, 400, "target_burst must be >= 0")
				return
			}
			burst = *req.TargetBurst
		}
		if err := s.m.pg.SetSetting(settingTargetRPS, strconv.FormatFloat(rps, 'f', -1, 64)); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if err := s.m.pg.SetSetting(settingTargetBurst, strconv.FormatFloat(burst, 'f', -1, 64)); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		s.applyTargetRateLimit()
	}
	if req.RetentionDays != nil {
		if *req.RetentionDays < 0 {
			writeErr(w, 400, "retention_days must be >= 0")
			return
		}
		if err := s.m.pg.SetSetting(settingRetentionDays, strconv.Itoa(*req.RetentionDays)); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.RetentionTasks != nil {
		if err := s.m.pg.SetBool(settingRetentionTasks, *req.RetentionTasks); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.RetentionDays != nil || req.RetentionTasks != nil {
		go func() { _ = s.runRetention(time.Now()) }()
	}
	if req.ConcurrencyEnabled != nil || req.ConcurrencyLimit != nil {
		// Partial PUT: missing fields keep their current values so one does not
		// reset the other.
		curOn, curLimit := s.m.ConcurrencyLimit()
		if curLimit == 0 {
			curLimit = defaultConcurrencyLimit
		}
		on, limit := curOn, curLimit
		if req.ConcurrencyEnabled != nil {
			on = *req.ConcurrencyEnabled
		}
		if req.ConcurrencyLimit != nil {
			limit = *req.ConcurrencyLimit
		}
		if err := s.m.SetConcurrency(on, limit); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		// Reconcile right away: turning off releases the queue and raising the cap
		// backfills starts, so there is no reason to wait for the next tick.
		go s.reconcileConcurrency()
	}
	if req.PythonInterp != nil {
		if err := s.m.pg.SetSetting(settingPythonInterp, strings.TrimSpace(*req.PythonInterp)); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.LLMRecord != nil {
		// The recorder reads the flag per call; no rebuild needed.
		if err := s.m.SetLLMRecordEnabled(*req.LLMRecord); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	changed := false
	if req.LLMPoolEnabled != nil {
		if err := s.m.SetLLMPoolEnabled(*req.LLMPoolEnabled); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		changed = true // the chain shape changes → rebuild
	}
	if req.LLMPoolBindFallback != nil {
		if err := s.m.SetLLMPoolBindFallback(*req.LLMPoolBindFallback); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		changed = true
	}
	if req.LLMPoolEnabled != nil || req.LLMPoolBindFallback != nil {
		// Pinned task agents and per-profile chat runners hold providers built
		// under the old switch; drop them so they pick up the new state.
		s.invalidateProfileAgents()
	}
	if req.AgentTrafficBinding != nil {
		if err := s.m.pg.SetBool(settingAgentTrafficBinding, *req.AgentTrafficBinding); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.FindingRetestAuto != nil {
		if err := s.m.pg.SetBool(settingFindingRetestAuto, *req.FindingRetestAuto); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.TrafficCapture != nil {
		if err := s.m.SetTrafficEnabled(*req.TrafficCapture); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		changed = true
	}
	if req.GlobalProxy != nil {
		// A bad scheme or host is the client's error, not a 500.
		if err := s.m.SetGlobalProxy(*req.GlobalProxy); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		changed = true // capture-off egress is baked into agents at build time
	}
	if req.WebSearchSearXNGURL != nil {
		if err := s.m.SetWebSearchSearXNGURL(*req.WebSearchSearXNGURL); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		changed = true
	}
	if req.WebSearchEnabled != nil || req.WebSearchBackend != nil || req.BraveKey != nil || req.TavilyKey != nil || req.WebSearchProxy != nil {
		// Fill missing fields from current state so a partial PUT does not reset them.
		on, backend, _, _, _ := s.m.WebSearch()
		if req.WebSearchEnabled != nil {
			on = *req.WebSearchEnabled
		}
		if req.WebSearchBackend != nil {
			if !validWebSearchBackend(*req.WebSearchBackend) {
				writeErr(w, 400, "invalid web_search_backend (expected ddgs, public, brave-free, tavily, deepseek, or searxng)")
				return
			}
			backend = *req.WebSearchBackend
		}
		if err := s.m.SetWebSearch(on, backend, req.BraveKey, req.TavilyKey, req.WebSearchProxy); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		changed = true
	}
	if changed {
		// Task-bound profiles also cache search settings without a global LLM.
		s.invalidateTaskAgents()
		// Rebuild the global agents only when their LLM is configured.
		s.cfgMu.Lock()
		cfg, on := s.llmCfg, s.llmOn
		s.cfgMu.Unlock()
		if on {
			if err := s.applyLLM(cfg); err != nil {
				writeErr(w, 500, err.Error())
				return
			}
		}
	}
	invalidateAssemblyCache()
	actor := "admin"
	if op := operatorFrom(r); op != nil && strings.TrimSpace(op.Operator.Username) != "" {
		actor = op.Operator.Username
	}
	s.recordAudit(r.Context(), actor, "settings.updated", "system", "settings", map[string]any{"reloaded_llm": changed})
	writeJSON(w, 200, s.settingsPayload())
}

var probeWebSearchFn = agent.ProbeWebSearch

// testWebSearch runs one real search against the submitted (or saved) backend,
// proxy, SearXNG URL and key, mirroring testLLM. Submitted fields override
// saved values so unsaved edits can be tested; omitted fields fall back to
// stored values, while explicit empty strings test direct/cleared values.
// Always 200 with {ok, error?, count?, backend?}.
func (s *Server) testWebSearch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Backend    string  `json:"web_search_backend"`
		Proxy      *string `json:"web_search_proxy"`
		SearXNGURL *string `json:"web_search_searxng_url"`
		BraveKey   string  `json:"brave_search_api_key"`
		TavilyKey  string  `json:"tavily_search_api_key"`
	}
	// An empty body is fine and falls back entirely to the saved config.
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
		writeErr(w, 400, err.Error())
		return
	}
	_, backend, storedBraveKey, storedTavilyKey, storedProxy := s.m.WebSearch()
	if strings.TrimSpace(req.Backend) != "" {
		backend = strings.ToLower(strings.TrimSpace(req.Backend))
	}
	if !validWebSearchBackend(backend) {
		writeJSON(w, 200, map[string]any{"ok": false, "error": "invalid web_search_backend (expected ddgs, public, brave-free, tavily, deepseek, or searxng)", "backend": backend})
		return
	}
	// Omitted proxy falls back to the stored proxy; explicit "" tests direct.
	proxy := storedProxy
	if req.Proxy != nil {
		proxy = strings.TrimSpace(*req.Proxy)
	}
	searxngURL := s.m.WebSearchSearXNGURL()
	if req.SearXNGURL != nil {
		searxngURL = strings.TrimSpace(*req.SearXNGURL)
	}
	// Keys are hidden once stored, so fall back to them.
	braveKey := storedBraveKey
	if strings.TrimSpace(req.BraveKey) != "" {
		braveKey = req.BraveKey
	}
	tavilyKey := storedTavilyKey
	if strings.TrimSpace(req.TavilyKey) != "" {
		tavilyKey = req.TavilyKey
	}
	opts := agent.WebSearchOpts{
		Enabled:    true,
		Backend:    backend,
		BraveKey:   braveKey,
		TavilyKey:  tavilyKey,
		SearXNGURL: searxngURL,
		Proxy:      proxy,
	}
	// A hard wall keeps a stuck proxy from hanging the request.
	wall := 30 * time.Second
	// DeepSeek credentials are not in the form; they come from the active
	// profile. Each search also runs an inference, so the generic cap is tight and
	// is relaxed here only. The profile is not pre-checked: this test exists so the
	// user can confirm, and a real error says more than any pre-check.
	probeQuery := "test"
	if backend == deepSeekWebSearchBackend {
		opts.DeepSeekBaseURL, opts.DeepSeekAPIKey, opts.DeepSeekModel = s.m.deepSeekSearchCreds()
		wall = 120 * time.Second
		// The model picks the actual term; "test" is too vague and it would skip
		// the search.
		probeQuery = "DeepSeek company official website"
	}
	ctx, cancel := context.WithTimeout(r.Context(), wall)
	defer cancel()
	resp, err := probeWebSearchFn(ctx, opts, probeQuery, 3)
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error(), "backend": backend})
		return
	}
	if len(resp.Results) == 0 {
		writeJSON(w, 200, map[string]any{"ok": false, "error": "search returned 0 results (possibly rate-limited or the proxy is unreachable)", "backend": backend})
		return
	}
	payload := map[string]any{"ok": true, "count": len(resp.Results), "backend": backend}
	if resp.UsedProvider != "" {
		payload["provider"] = resp.UsedProvider
	}
	if len(resp.Notes) > 0 {
		payload["notes"] = resp.Notes
	}
	writeJSON(w, 200, payload)
}
