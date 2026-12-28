// SPDX-License-Identifier: AGPL-3.0-or-later
// LLM profile CRUD, activation, retry policy, pool status/reset and model discovery HTTP handlers.

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/llmauth"
)

// ---------- llm profiles ----------

// pgListProfiles lists the stored LLM profiles as DTOs (keys stripped).
func (s *Server) pgListProfiles(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	ps, err := pg.ListProfiles()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"profiles": llmProfileDTOs(ps)})
}

// pgSaveProfile inserts or updates an LLM profile. db.LLMProfile hides APIKey
// from JSON, so create/update accepts it through a sibling field. Streaming is a
// shadowing *bool: absent must mean streaming on, which a plain bool's zero value
// would get backwards for legacy clients that never send it.
func (s *Server) pgSaveProfile(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var body struct {
		db.LLMProfile
		APIKey    string `json:"api_key"`
		Streaming *bool  `json:"streaming"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	p := body.LLMProfile
	p.APIKey = body.APIKey
	p.Streaming = body.Streaming == nil || *body.Streaming
	// A negative output cap is meaningless: clamp to zero, meaning "do not send
	// it". The field name only applies to Chat Completions — anthropic and
	// openai-responses hard-code theirs — so it is cleared for every other format
	// (unknown formats too, which also avoids tripping DB CHECK constraints).
	if p.MaxTokens < 0 {
		p.MaxTokens = 0
	}
	if p.Format != "openai" || p.MaxTokensField != llm.MaxTokensFieldCompletion {
		p.MaxTokensField = ""
	}
	id, err := pg.SaveProfile(&p)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	// Tasks pinned to the profile rebuild on their next round. Reapplying the
	// active profile also repopulates the shared provider-cache entry for the
	// global fallback and task chains, which keeps them on one limiter.
	s.invalidateProfileAgents()
	// Hot-apply even when the edited profile is not the active one: with failover
	// on, any key/model/priority/pool_exclude edit reshapes the chain.
	s.reapplyActiveProfile()
	actor := "admin"
	if op := operatorFrom(r); op != nil && strings.TrimSpace(op.Operator.Username) != "" {
		actor = op.Operator.Username
	}
	s.recordAudit(r.Context(), actor, "llm_profile.saved", "llm_profile", strconv.FormatInt(id, 10), map[string]any{
		"name":   p.Name,
		"format": p.Format,
		"model":  p.Model,
	})
	writeJSON(w, 200, map[string]any{"id": id})
}

// pgGetLLMRetryPolicy returns the global retry policy. Never configured means all
// zeros, which the UI reads as "default".
func (s *Server) pgGetLLMRetryPolicy(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	writeJSON(w, 200, pg.LLMRetryPolicy())
}

// pgSaveLLMRetryPolicy stores the retry policy. The three per-endpoint layers are
// provider build/call parameters, so cached providers are rebuilt; the
// circuit-breaker knobs go straight to the process-wide registry.
func (s *Server) pgSaveLLMRetryPolicy(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var pol db.LLMRetryPolicy
	if err := decode(r, &pol); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := pg.SetLLMRetryPolicy(pol); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.applyRetryPolicy()
	s.invalidateProfileAgents()
	s.reapplyActiveProfile()
	writeJSON(w, 200, pg.LLMRetryPolicy())
}

// pgDeleteProfile deletes a profile, mapping the concurrency outcomes to 409 and a
// missing row to 404. Afterwards its cached agents and breaker state are dropped
// and tasks are resynced.
func (s *Server) pgDeleteProfile(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, _ := pathInt(r, "id")
	if err := pg.DeleteProfileContext(r.Context(), id); err != nil {
		switch {
		case errors.Is(err, db.ErrActiveLLMProfileDelete):
			writeErr(w, 409, "the currently active LLM profile cannot be deleted; activate another profile first")
		case errors.Is(err, db.ErrLLMProfileReferencesChanged):
			writeErr(w, 409, "the LLM profile is being modified by a task or session; retry")
		case errors.Is(err, context.DeadlineExceeded):
			writeErr(w, 409, "timed out waiting for LLM profile references to be released; retry")
		case errors.Is(err, db.ErrLLMProfileNotFound):
			writeErr(w, 404, err.Error())
		default:
			writeErr(w, 500, err.Error())
		}
		return
	}
	s.invalidateProfileAgents() // drop agents cached for the removed profile
	s.llmHealth.Reset(id)       // the FK cascade removed its row, so the breaker is stale
	s.restoreTasksAfterProfileDelete(pg)
	// Invalidation also dropped the active profile's shared provider entry; after
	// the task sync, reapply so the wake-up sees the post-delete chain.
	s.reapplyActiveProfile()
	actor := "admin"
	if op := operatorFrom(r); op != nil && strings.TrimSpace(op.Operator.Username) != "" {
		actor = op.Operator.Username
	}
	s.recordAudit(r.Context(), actor, "llm_profile.deleted", "llm_profile", strconv.FormatInt(id, 10), nil)
	writeJSON(w, 200, map[string]any{"deleted": id})
}

// restoreTasksAfterProfileDelete resyncs every live task against its stored row
// and resumes intents that were blocked on quota. Deleting the active entry may
// advance a task to a ready successor or restore its agent/global fallback; paused
// tasks stay paused and terminal tasks stay untouched.
func (s *Server) restoreTasksAfterProfileDelete(pg *db.DB) {
	for _, task := range s.m.List() {
		if taskID, err := strconv.ParseInt(task.ID, 10, 64); err == nil {
			if pt, err := pg.GetTask(taskID); err == nil && pt != nil {
				s.syncTaskLLMState(pt)
				if !isTerminalStatus(task.lifecycleSnapshot().Status) && s.taskRuntimeAvailable(task, "planner", "worker") {
					if _, reopenErr := task.Store.ReopenIntentsByBlockedReason(db.IntentBlockedLLMQuota); reopenErr != nil {
						log.Printf("[llm-profile] task %s reopen quota-blocked intents after profile delete: %v", task.ID, reopenErr)
					}
				}
				task.Notify()
			}
		}
	}
}

// pgActivateProfile makes one profile the global active one.
func (s *Server) pgActivateProfile(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var body struct {
		ID int64 `json:"id"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := pg.SetActiveProfile(body.ID); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.invalidateProfileAgents() // an active change can alter pinned-task fallbacks
	s.reapplyActiveProfile()    // move the running engine onto the new profile
	actor := "admin"
	if op := operatorFrom(r); op != nil && strings.TrimSpace(op.Operator.Username) != "" {
		actor = op.Operator.Username
	}
	s.recordAudit(r.Context(), actor, "llm_profile.activated", "llm_profile", strconv.FormatInt(body.ID, 10), nil)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// pgLLMPoolStatus reports the failover switches, the resolved chain order and each
// profile's breaker state — the data behind the round-robin strip and health
// badges on the LLM page.
func (s *Server) pgLLMPoolStatus(w http.ResponseWriter, r *http.Request) {
	if s.pg(w) == nil {
		return
	}
	writeJSON(w, 200, s.llmPoolStatus())
}

// pgLLMPoolReset clears a tripped profile's breaker so the next call retries it
// right away. id=0 (or omitted) clears every profile.
func (s *Server) pgLLMPoolReset(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var body struct {
		ID int64 `json:"id"` // 0 / omitted = all
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if body.ID > 0 {
		s.llmHealth.Reset(body.ID)
	} else {
		for id := range s.llmHealth.Snapshot() {
			s.llmHealth.Reset(id)
		}
	}
	writeJSON(w, 200, s.llmPoolStatus())
}

// pgListModels probes a provider for its model list. OpenAI-format providers use
// GET /models, Anthropic GET /v1/models and Ollama a keyless /v1/models on the
// local server. Anthropic-compatible third parties (DeepSeek, for example) only
// publish a list on the OpenAI path, so that endpoint is tried at the stripped
// root as a fallback.
func (s *Server) pgListModels(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Provider  string `json:"provider"` // "openai" | "anthropic" | "ollama"
		BaseURL   string `json:"base_url"`
		APIKey    string `json:"api_key"`
		Proxy     string `json:"proxy"`
		ProfileID *int64 `json:"profile_id"` // fallback: use stored key from this profile
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	// Key precedence: the form value, then the stored profile key or shared OAuth pool.
	apiKey := strings.TrimSpace(req.APIKey)
	var oauthPool *llmauth.CredentialPool
	var storedProfile *db.LLMProfile
	var storedBaseURL, storedProxy string
	usedStoredSecret := false
	if apiKey == "" && req.ProfileID != nil && *req.ProfileID > 0 && s.m != nil && s.m.pg != nil {
		if p, err := s.m.pg.ProfileByID(*req.ProfileID); err == nil && p != nil {
			storedProfile = p
			storedBaseURL = p.BaseURL
			storedProxy = p.Proxy
			if strings.TrimSpace(req.Provider) == "" {
				req.Provider = p.Format
			}
			if strings.TrimSpace(req.BaseURL) == "" {
				req.BaseURL = p.BaseURL
			}
			if strings.TrimSpace(req.Proxy) == "" {
				req.Proxy = p.Proxy
			}
			apiKey = p.APIKey
			if apiKey != "" {
				usedStoredSecret = true
			}
		}
		if apiKey == "" {
			if pool, err := s.oauthPoolForProfile(r.Context(), s.m.pg, *req.ProfileID); err == nil && pool != nil {
				oauthPool = pool
				usedStoredSecret = true
				if sel, err := pool.Select(r.Context(), ""); err == nil && sel.Credentials.APIEndpoint != "" {
					if strings.TrimSpace(storedBaseURL) == "" {
						storedBaseURL = sel.Credentials.APIEndpoint
					}
					if strings.TrimSpace(req.BaseURL) == "" {
						req.BaseURL = sel.Credentials.APIEndpoint
					}
				}
			}
		}
	}
	_ = storedProfile
	provider := strings.TrimSpace(req.Provider)
	// Ollama and OAuth-linked profiles serve the list without a static key.
	if apiKey == "" && oauthPool == nil && provider != "ollama" {
		writeJSON(w, 200, map[string]any{"ok": false, "error": errMgmtNoAPIKey})
		return
	}
	if usedStoredSecret {
		if err := validateStoredLLMDestination(storedBaseURL, storedProxy, req.BaseURL, req.Proxy, provider); err != nil {
			writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error()})
			return
		}
	}

	baseURL := strings.TrimRight(strings.TrimSpace(req.BaseURL), "/")

	// Candidates are tried in order. Anthropic gets the OpenAI fallback because
	// some compatible providers serve /v1/messages under /anthropic but expose the
	// model list only on the stripped OpenAI root.
	type candidate struct {
		url string
		hdr http.Header
	}
	bearerHdr := func() http.Header {
		h := http.Header{}
		h.Set("Accept", "application/json")
		if apiKey != "" {
			h.Set("Authorization", "Bearer "+apiKey)
		}
		return h
	}
	anthropicHdr := func() http.Header {
		h := http.Header{}
		if apiKey != "" {
			h.Set("x-api-key", apiKey)
		}
		h.Set("anthropic-version", "2023-06-01")
		return h
	}

	var candidates []candidate
	switch provider {
	case "openai", "openai-responses":
		// The Responses API shares the OpenAI list at /v1/models; a full endpoint
		// URL of either format is tolerated.
		if baseURL == "" {
			baseURL = "https://api.openai.com/v1"
		}
		b := strings.TrimRight(strings.TrimSuffix(strings.TrimSuffix(baseURL, "/chat/completions"), "/responses"), "/")
		candidates = append(candidates, candidate{b + "/models", bearerHdr()})
	case "ollama":
		// Keyless OpenAI-compatible list at {base}/v1/models, accepting base URLs
		// with or without /v1 and full endpoint URLs. A key, if one was given, is
		// sent as Bearer and ignored by Ollama.
		if baseURL == "" {
			baseURL = agent.DefaultOllamaBaseURL
		}
		b := strings.TrimSuffix(baseURL, "/chat/completions")
		if !strings.HasSuffix(b, "/v1") {
			b += "/v1"
		}
		hdr := http.Header{}
		if apiKey != "" {
			hdr.Set("Authorization", "Bearer "+apiKey)
		}
		candidates = append(candidates, candidate{b + "/models", hdr})
	default: // anthropic
		if baseURL == "" {
			baseURL = "https://api.anthropic.com"
		}
		b := strings.TrimRight(strings.TrimSuffix(baseURL, "/v1/messages"), "/")
		candidates = append(candidates, candidate{b + "/v1/models", anthropicHdr()})
		// A trailing /anthropic marks a third party with an OpenAI-format list;
		// strip it and try the OpenAI endpoints at the root.
		if root := strings.TrimRight(strings.TrimSuffix(b, "/anthropic"), "/"); root != b {
			candidates = append(candidates,
				candidate{root + "/models", bearerHdr()},
				candidate{root + "/v1/models", bearerHdr()},
			)
		}
	}

	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	if p := strings.TrimSpace(req.Proxy); p != "" {
		if pu, err := url.Parse(p); err == nil {
			transport.Proxy = http.ProxyURL(pu)
		}
	}
	var rt http.RoundTripper = transport
	if oauthPool != nil {
		rt = oauthPool.WrapTransport(transport)
	}
	client := &http.Client{Transport: rt, Timeout: 30 * time.Second}
	if usedStoredSecret {
		if expectedOrigin, err := canonicalLLMOrigin(storedBaseURL, provider); err == nil {
			client.CheckRedirect = sameOriginRedirectPolicy(expectedOrigin)
		}
	}

	// First non-empty list wins.
	var lastErr string
	emptyOK := false
	for _, c := range candidates {
		httpReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, c.url, nil)
		if err != nil {
			lastErr = "failed to build request: " + err.Error()
			continue
		}
		httpReq.Header = c.hdr.Clone()
		resp, err := client.Do(httpReq)
		if err != nil {
			lastErr = "request failed: " + err.Error()
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Sprintf("API returned %d: %s", resp.StatusCode, string(body[:min(len(body), 512)]))
			continue
		}
		// OpenAI and Anthropic answer {"data": [{"id": "..."},...]};
		// Codex endpoints may also return {"models": [{"slug": "..."},...]}.
		var parsed struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
			Models []struct {
				Slug string `json:"slug"`
				ID   string `json:"id"`
			} `json:"models"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			lastErr = "failed to parse response: " + err.Error()
			continue
		}
		models := make([]string, 0, len(parsed.Data)+len(parsed.Models))
		for _, m := range parsed.Data {
			if m.ID != "" {
				models = append(models, m.ID)
			}
		}
		if len(models) == 0 {
			for _, m := range parsed.Models {
				id := strings.TrimSpace(m.Slug)
				if id == "" {
					id = strings.TrimSpace(m.ID)
				}
				if id != "" {
					models = append(models, id)
				}
			}
		}
		if len(models) > 0 {
			writeJSON(w, 200, map[string]any{"ok": true, "models": models})
			return
		}
		emptyOK = true // a 200 without ids: keep trying the other candidates
	}
	if emptyOK {
		writeJSON(w, 200, map[string]any{"ok": true, "models": []string{}})
		return
	}
	if lastErr == "" {
		lastErr = "no model list received"
	}
	writeJSON(w, 200, map[string]any{"ok": false, "error": lastErr})
}

type localLLMProbe struct {
	Name    string
	Format  string
	BaseURL string
	Path    string
}

var defaultLocalLLMProbes = []localLLMProbe{
	{Name: "Ollama", Format: "ollama", BaseURL: "http://127.0.0.1:11434/v1", Path: "/models"},
	{Name: "LM Studio", Format: "openai", BaseURL: "http://127.0.0.1:1234/v1", Path: "/models"},
	{Name: "vLLM", Format: "openai", BaseURL: "http://127.0.0.1:8000/v1", Path: "/models"},
}

// pgDiscoverLocalLLMs probes well-known loopback local LLM gateways (Ollama,
// LM Studio, vLLM) with a tight timeout and reports reachable endpoints and
// discovered model IDs for one-click profile setup.
func (s *Server) pgDiscoverLocalLLMs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"gateways": discoverLocalLLMs(r.Context(), defaultLocalLLMProbes, nil),
	})
}

type discoveredLocalLLM struct {
	Name    string   `json:"name"`
	Format  string   `json:"format"`
	BaseURL string   `json:"base_url"`
	Models  []string `json:"models"`
}

func discoverLocalLLMs(ctx context.Context, probes []localLLMProbe, client *http.Client) []discoveredLocalLLM {
	if client == nil {
		client = &http.Client{Timeout: 1500 * time.Millisecond}
	}
	out := make([]discoveredLocalLLM, 0, len(probes))
	for _, probe := range probes {
		pCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		req, err := http.NewRequestWithContext(pCtx, http.MethodGet, strings.TrimRight(probe.BaseURL, "/")+probe.Path, nil)
		if err != nil {
			cancel()
			continue
		}
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		cancel()
		if resp.StatusCode != http.StatusOK {
			continue
		}
		var parsed struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			continue
		}
		models := make([]string, 0, len(parsed.Data))
		for _, m := range parsed.Data {
			if id := strings.TrimSpace(m.ID); id != "" {
				models = append(models, id)
			}
		}
		out = append(out, discoveredLocalLLM{
			Name:    probe.Name,
			Format:  probe.Format,
			BaseURL: probe.BaseURL,
			Models:  models,
		})
	}
	return out
}
