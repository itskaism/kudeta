// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/llmauth"
)

const maxPendingOAuthSessions = 64

type pendingOAuthTarget struct {
	ProfileID   int64
	ProfileName string
	Model       string
	BaseURL     string
}

type pendingOAuthEntry struct {
	Spec   llmauth.ProviderSpec
	PKCE   *llmauth.PendingPKCE
	Device *llmauth.PendingDevice
	Target pendingOAuthTarget
	Client *http.Client // optional test HTTP client
}

type oauthSessionStore struct {
	mu       sync.Mutex
	sessions map[string]*pendingOAuthEntry
}

func newOAuthSessionStore() *oauthSessionStore {
	return &oauthSessionStore{sessions: map[string]*pendingOAuthEntry{}}
}

func (s *oauthSessionStore) gcLocked(now time.Time) {
	for id, e := range s.sessions {
		var exp time.Time
		if e.PKCE != nil {
			exp = e.PKCE.ExpiresAt
		} else if e.Device != nil {
			exp = e.Device.ExpiresAt
		}
		if !exp.IsZero() && now.After(exp) {
			delete(s.sessions, id)
		}
	}
}

func (s *oauthSessionStore) put(id string, entry *pendingOAuthEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	s.gcLocked(now)
	if len(s.sessions) >= maxPendingOAuthSessions {
		for k := range s.sessions {
			delete(s.sessions, k)
			if len(s.sessions) < maxPendingOAuthSessions {
				break
			}
		}
	}
	s.sessions[id] = entry
}

func (s *oauthSessionStore) get(id string) (*pendingOAuthEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gcLocked(time.Now().UTC())
	e, ok := s.sessions[id]
	return e, ok
}

func (s *oauthSessionStore) take(id string) (*pendingOAuthEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gcLocked(time.Now().UTC())
	e, ok := s.sessions[id]
	if ok {
		delete(s.sessions, id)
	}
	return e, ok
}

func (s *oauthSessionStore) delete(id string) {
	s.mu.Lock()
	delete(s.sessions, id)
	s.mu.Unlock()
}

func (s *Server) oauthSessionsStore() *oauthSessionStore {
	s.oauthMu.Lock()
	defer s.oauthMu.Unlock()
	if s.oauthSessions == nil {
		s.oauthSessions = newOAuthSessionStore()
	}
	return s.oauthSessions
}

func (s *Server) registerLLMOAuthRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/llm/providers", s.pgListLLMProviders)
	mux.HandleFunc("POST /api/llm/oauth/start", s.pgStartLLMOAuth)
	mux.HandleFunc("POST /api/llm/oauth/complete", s.pgCompleteLLMOAuth)
	mux.HandleFunc("POST /api/llm/oauth/poll", s.pgPollLLMOAuth)
	mux.HandleFunc("POST /api/llm/oauth/{id}/refresh", s.pgRefreshLLMOAuth)
	mux.HandleFunc("DELETE /api/llm/oauth/{id}", s.pgDisconnectLLMOAuth)
}

func (s *Server) pgListLLMProviders(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"providers": llmauth.PublicCatalog(),
	})
}

func (s *Server) pgStartLLMOAuth(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req struct {
		ProviderID  string          `json:"provider_id"`
		ProfileID   json.RawMessage `json:"profile_id"`
		ProfileName string          `json:"profile_name"`
		Model       string          `json:"model"`
		BaseURL     string          `json:"base_url"`
		Domain      string          `json:"domain"`
		ClientID    string          `json:"client_id"`
		RedirectURI string          `json:"redirect_uri"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	spec, ok := llmauth.Lookup(req.ProviderID)
	if !ok {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("unknown provider %q", req.ProviderID))
		return
	}
	if spec.AuthMode != llmauth.AuthOAuthPKCE && spec.AuthMode != llmauth.AuthDeviceCode {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("provider %q uses %s authentication, not interactive OAuth/device login", spec.ID, spec.AuthMode))
		return
	}
	profileID := parseProfileID(req.ProfileID)
	if profileID > 0 {
		existing, err := pg.ProfileByID(profileID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if existing == nil {
			writeErr(w, http.StatusNotFound, "LLM profile not found")
			return
		}
	}
	opts := llmauth.StartOptions{
		Domain:      req.Domain,
		ClientID:    req.ClientID,
		RedirectURI: req.RedirectURI,
	}
	target := pendingOAuthTarget{
		ProfileID:   profileID,
		ProfileName: strings.TrimSpace(req.ProfileName),
		Model:       strings.TrimSpace(req.Model),
		BaseURL:     strings.TrimSpace(req.BaseURL),
	}

	if spec.AuthMode == llmauth.AuthOAuthPKCE {
		sess, err := llmauth.StartPKCE(spec, opts)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		s.oauthSessionsStore().put(sess.SessionID, &pendingOAuthEntry{
			Spec: spec, PKCE: sess, Target: target, Client: s.oauthHTTPClient,
		})
		writeJSON(w, http.StatusOK, map[string]any{
			"session_id":    sess.SessionID,
			"provider_id":   spec.ID,
			"provider_name": spec.Name,
			"auth_mode":     spec.AuthMode,
			"authorize_url": sess.AuthorizeURL,
			"redirect_uri":  sess.RedirectURI,
			"instructions":  sess.Instructions,
			"expires_at":    sess.ExpiresAt.Format(time.RFC3339),
		})
		return
	}

	sess, err := llmauth.StartDeviceCode(r.Context(), s.oauthHTTPClient, spec, opts)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	s.oauthSessionsStore().put(sess.SessionID, &pendingOAuthEntry{
		Spec: spec, Device: sess, Target: target, Client: s.oauthHTTPClient,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":                sess.SessionID,
		"provider_id":               spec.ID,
		"provider_name":             spec.Name,
		"auth_mode":                 spec.AuthMode,
		"user_code":                 sess.UserCode,
		"verification_uri":          sess.VerificationURI,
		"verification_uri_complete": sess.VerificationURIComplete,
		"interval_seconds":          sess.IntervalSeconds,
		"instructions":              sess.Instructions,
		"expires_at":                sess.ExpiresAt.Format(time.RFC3339),
	})
}

func (s *Server) pgCompleteLLMOAuth(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req struct {
		SessionID string `json:"session_id"`
		Code      string `json:"code"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	req.SessionID = strings.TrimSpace(req.SessionID)
	if req.SessionID == "" {
		writeErr(w, http.StatusBadRequest, "session_id is required")
		return
	}
	entry, ok := s.oauthSessionsStore().get(req.SessionID)
	if !ok || entry.PKCE == nil {
		writeErr(w, http.StatusNotFound, "OAuth sign-in session not found or expired")
		return
	}
	creds, err := llmauth.ExchangePKCE(r.Context(), entry.Client, entry.Spec, entry.PKCE, req.Code)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// Consume session immediately after successful exchange so codes cannot replay.
	s.oauthSessionsStore().delete(req.SessionID)
	prof, err := s.persistConnectedOAuthProfile(r.Context(), pg, entry.Spec, entry.Target, *creds)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "completed",
		"profile": llmProfileDTO(prof),
	})
}

func (s *Server) pgPollLLMOAuth(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req struct {
		SessionID string `json:"session_id"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	req.SessionID = strings.TrimSpace(req.SessionID)
	if req.SessionID == "" {
		writeErr(w, http.StatusBadRequest, "session_id is required")
		return
	}
	entry, ok := s.oauthSessionsStore().get(req.SessionID)
	if !ok || entry.Device == nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": "expired", "message": "Device sign-in session not found or expired."})
		return
	}
	res, err := llmauth.PollDeviceCode(r.Context(), entry.Client, entry.Spec, entry.Device)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	switch res.Status {
	case "pending", "slow_down":
		if res.IntervalSeconds > 0 {
			entry.Device.IntervalSeconds = res.IntervalSeconds
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":           res.Status,
			"interval_seconds": entry.Device.IntervalSeconds,
		})
	case "expired", "denied":
		s.oauthSessionsStore().delete(req.SessionID)
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  res.Status,
			"message": res.Message,
		})
	case "completed":
		s.oauthSessionsStore().delete(req.SessionID)
		if res.Credentials == nil {
			writeErr(w, http.StatusBadGateway, "provider completed without credentials")
			return
		}
		prof, err := s.persistConnectedOAuthProfile(r.Context(), pg, entry.Spec, entry.Target, *res.Credentials)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "completed",
			"profile": llmProfileDTO(prof),
		})
	default:
		writeErr(w, http.StatusBadGateway, "unexpected device poll state: "+res.Status)
	}
}

func (s *Server) pgRefreshLLMOAuth(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	profileID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || profileID <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid profile id")
		return
	}
	acc, err := pg.GetLLMOAuthAccount(r.Context(), profileID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if acc == nil {
		writeErr(w, http.StatusNotFound, "profile has no OAuth account linked")
		return
	}
	spec, ok := llmauth.Lookup(acc.ProviderID)
	if !ok {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("unknown OAuth provider %q", acc.ProviderID))
		return
	}
	refreshed, err := llmauth.RefreshToken(r.Context(), s.oauthHTTPClient, spec, dbAccountToCreds(*acc))
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if err := pg.UpsertLLMOAuthAccount(r.Context(), credsToDBAccount(profileID, *refreshed)); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.invalidateProfileAgents()
	s.reapplyActiveProfile()
	prof, err := pg.ProfileByID(profileID)
	if err != nil || prof == nil {
		writeErr(w, http.StatusInternalServerError, "failed to reload refreshed profile")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "profile": llmProfileDTO(prof)})
}


func (s *Server) pgDisconnectLLMOAuth(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	profileID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || profileID <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid profile id")
		return
	}
	if err := pg.DeleteLLMOAuthAccount(r.Context(), profileID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.invalidateProfileAgents()
	s.reapplyActiveProfile()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) persistConnectedOAuthProfile(ctx context.Context, pg *db.DB, spec llmauth.ProviderSpec, target pendingOAuthTarget, creds llmauth.Credentials) (*db.LLMProfile, error) {
	baseURL := target.BaseURL
	if baseURL == "" {
		if creds.APIEndpoint != "" {
			baseURL = creds.APIEndpoint
		} else {
			baseURL = spec.BaseURL
		}
	}
	model := target.Model
	if model == "" {
		model = spec.DefaultModel
	}

	profileID := target.ProfileID
	if profileID > 0 {
		existing, err := pg.ProfileByID(profileID)
		if err != nil || existing == nil {
			return nil, fmt.Errorf("profile #%d not found", profileID)
		}
		if target.BaseURL != "" || (existing.BaseURL == "" && baseURL != "") {
			existing.BaseURL = baseURL
		}
		if target.Model != "" || (existing.Model == "" && model != "") {
			existing.Model = model
		}
		if target.ProfileName != "" {
			existing.Name = target.ProfileName
		}
		existing.APIKey = "" // keep existing static key untouched if any
		if _, err := pg.SaveProfile(existing); err != nil {
			return nil, err
		}
	} else {
		name := target.ProfileName
		if name == "" {
			name = spec.Name
			if creds.Email != "" {
				name = fmt.Sprintf("%s (%s)", spec.Name, creds.Email)
			}
		}
		// Deduplicate profile name if needed.
		if profiles, err := pg.ListProfiles(); err == nil {
			taken := map[string]bool{}
			for _, p := range profiles {
				taken[p.Name] = true
			}
			if taken[name] {
				baseName := name
				for i := 2; taken[name]; i++ {
					name = fmt.Sprintf("%s #%d", baseName, i)
				}
			}
		}
		newProf := &db.LLMProfile{
			Name:      name,
			Format:    spec.Format,
			BaseURL:   baseURL,
			Model:     model,
			Streaming: true,
		}
		id, err := pg.SaveProfile(newProf)
		if err != nil {
			return nil, err
		}
		profileID = id
	}

	if err := pg.UpsertLLMOAuthAccount(ctx, credsToDBAccount(profileID, creds)); err != nil {
		return nil, err
	}
	// If no active profile exists yet, activate this newly connected one.
	if active, err := pg.ActiveProfile(); err == nil && active == nil {
		_ = pg.SetActiveProfile(profileID)
	}
	s.invalidateProfileAgents()
	s.reapplyActiveProfile()

	prof, err := pg.ProfileByID(profileID)
	if err != nil || prof == nil {
		return nil, fmt.Errorf("reload profile #%d: %v", profileID, err)
	}
	prof.APIKey = ""
	return prof, nil
}

type pgOAuthStore struct {
	pg        *db.DB
	profileID int64
}

func (p *pgOAuthStore) Load(ctx context.Context) (*llmauth.Credentials, error) {
	acc, err := p.pg.GetLLMOAuthAccount(ctx, p.profileID)
	if err != nil || acc == nil {
		return nil, err
	}
	creds := dbAccountToCreds(*acc)
	return &creds, nil
}

func (p *pgOAuthStore) Save(ctx context.Context, creds llmauth.Credentials) error {
	return p.pg.UpsertLLMOAuthAccount(ctx, credsToDBAccount(p.profileID, creds))
}

// attachProfileOAuth wires AuthInjector onto cfg when profileID has a linked
// OAuth/device-code account in PostgreSQL.
func (s *Server) attachProfileOAuth(ctx context.Context, profileID int64, cfg *agent.Config) bool {
	if s.m == nil || s.m.pg == nil || profileID <= 0 {
		return false
	}
	acc, err := s.m.pg.GetLLMOAuthAccount(ctx, profileID)
	if err != nil || acc == nil || strings.TrimSpace(acc.AccessToken) == "" {
		return false
	}
	if acc.APIEndpoint != "" && (strings.TrimSpace(cfg.BaseURL) == "" || cfg.BaseURL == "https://api.githubcopilot.com") {
		cfg.BaseURL = acc.APIEndpoint
	}
	cfg.AuthInjector = llmauth.NewAuthInjector(acc.ProviderID, &pgOAuthStore{pg: s.m.pg, profileID: profileID}, s.oauthHTTPClient)
	return true
}

func dbAccountToCreds(acc db.LLMOAuthAccount) llmauth.Credentials {
	c := llmauth.Credentials{
		ProviderID:    acc.ProviderID,
		AuthMode:      llmauth.AuthMode(acc.AuthMode),
		AccessToken:   acc.AccessToken,
		RefreshToken:  acc.RefreshToken,
		AccountID:     acc.AccountID,
		Email:         acc.Email,
		EnterpriseURL: acc.EnterpriseURL,
		APIEndpoint:   acc.APIEndpoint,
	}
	if acc.ExpiresAt != nil {
		c.ExpiresAt = acc.ExpiresAt.UTC()
	}
	if acc.ExtraJSON != "" {
		var extra map[string]string
		if json.Unmarshal([]byte(acc.ExtraJSON), &extra) == nil {
			c.Extra = extra
		}
	}
	return c
}

func credsToDBAccount(profileID int64, creds llmauth.Credentials) db.LLMOAuthAccount {
	acc := db.LLMOAuthAccount{
		ProfileID:     profileID,
		ProviderID:    creds.ProviderID,
		AuthMode:      string(creds.AuthMode),
		AccessToken:   creds.AccessToken,
		RefreshToken:  creds.RefreshToken,
		AccountID:     creds.AccountID,
		Email:         creds.Email,
		EnterpriseURL: creds.EnterpriseURL,
		APIEndpoint:   creds.APIEndpoint,
	}
	if !creds.ExpiresAt.IsZero() {
		t := creds.ExpiresAt.UTC()
		acc.ExpiresAt = &t
	}
	if len(creds.Extra) > 0 {
		if b, err := json.Marshal(creds.Extra); err == nil {
			acc.ExtraJSON = string(b)
		}
	}
	return acc
}
