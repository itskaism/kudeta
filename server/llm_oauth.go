// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/llmauth"
	"github.com/itskaism/kudeta/selfupdate"
)

const (
	maxPendingOAuthSessions = 64
	maxOAuthRequestBytes    = 1 << 20
)

func decodeOAuthJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxOAuthRequestBytes)
	if err := decode(r, dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeErr(w, http.StatusRequestEntityTooLarge, "request body too large")
			return false
		}
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return false
	}
	return true
}

// oauthInDocker reports whether the backend is running inside a container.
// Overridden in unit tests.
var oauthInDocker = selfupdate.InDocker

func oauthDockerLoopbackBlocked(r *http.Request, listenAddr string) bool {
	if !oauthInDocker() {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("KUDETA_OAUTH_ALLOW_LOOPBACK"))) {
	case "1", "true", "yes":
		return false
	}
	_, cbPort, err := net.SplitHostPort(listenAddr)
	if err != nil || cbPort == "" {
		return true
	}
	if r != nil {
		if _, reqPort, err := net.SplitHostPort(r.Host); err == nil && reqPort != "" && reqPort == cbPort {
			return false
		}
	}
	return true
}

type pendingOAuthTarget struct {
	ProfileID   int64
	ProfileName string
	Model       string
	BaseURL     string
	AddToPool   bool
}

type pendingOAuthEntry struct {
	Spec   llmauth.ProviderSpec
	PKCE   *llmauth.PendingPKCE
	Device *llmauth.PendingDevice
	Target pendingOAuthTarget
	Client *http.Client // optional test HTTP client

	mu             sync.Mutex
	inFlight       bool
	completed      bool
	status         string // pending | completed | denied | error
	errMsg         string
	profile        *db.LLMProfile
	poolAccountID  int64
	loopback       *llmauth.LoopbackCallback
	loopbackCancel context.CancelFunc
}

func (e *pendingOAuthEntry) closeLoopback() {
	if e == nil {
		return
	}
	e.mu.Lock()
	cb := e.loopback
	cancel := e.loopbackCancel
	e.loopback = nil
	e.loopbackCancel = nil
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if cb != nil {
		_ = cb.Close()
	}
}

type oauthSessionStore struct {
	mu       sync.Mutex
	sessions map[string]*pendingOAuthEntry
	pools    map[int64]*llmauth.CredentialPool
}

func newOAuthSessionStore() *oauthSessionStore {
	return &oauthSessionStore{
		sessions: map[string]*pendingOAuthEntry{},
		pools:    map[int64]*llmauth.CredentialPool{},
	}
}

func (s *oauthSessionStore) gcLocked(now time.Time) []*pendingOAuthEntry {
	var expired []*pendingOAuthEntry
	for id, e := range s.sessions {
		var exp time.Time
		if e.PKCE != nil {
			exp = e.PKCE.ExpiresAt
		} else if e.Device != nil {
			exp = e.Device.ExpiresAt
		}
		if !exp.IsZero() && now.After(exp) {
			delete(s.sessions, id)
			expired = append(expired, e)
		}
	}
	return expired
}

func closeEntries(entries []*pendingOAuthEntry) {
	for _, e := range entries {
		e.closeLoopback()
	}
}

func (s *oauthSessionStore) put(id string, entry *pendingOAuthEntry) {
	s.mu.Lock()
	now := time.Now().UTC()
	evicted := s.gcLocked(now)
	if len(s.sessions) >= maxPendingOAuthSessions {
		for k, e := range s.sessions {
			delete(s.sessions, k)
			evicted = append(evicted, e)
			if len(s.sessions) < maxPendingOAuthSessions {
				break
			}
		}
	}
	s.sessions[id] = entry
	s.mu.Unlock()
	closeEntries(evicted)
}

func (s *oauthSessionStore) get(id string) (*pendingOAuthEntry, bool) {
	s.mu.Lock()
	expired := s.gcLocked(time.Now().UTC())
	e, ok := s.sessions[id]
	s.mu.Unlock()
	closeEntries(expired)
	return e, ok
}

func (s *oauthSessionStore) take(id string) (*pendingOAuthEntry, bool) {
	s.mu.Lock()
	expired := s.gcLocked(time.Now().UTC())
	e, ok := s.sessions[id]
	if ok {
		delete(s.sessions, id)
	}
	s.mu.Unlock()
	closeEntries(expired)
	return e, ok
}

func (s *oauthSessionStore) delete(id string) {
	s.mu.Lock()
	e := s.sessions[id]
	delete(s.sessions, id)
	s.mu.Unlock()
	if e != nil {
		e.closeLoopback()
	}
}

func (s *oauthSessionStore) getOrCreatePool(profileID int64, providerID string, store llmauth.PoolStore, client *http.Client) *llmauth.CredentialPool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pools == nil {
		s.pools = map[int64]*llmauth.CredentialPool{}
	}
	if p, ok := s.pools[profileID]; ok {
		return p
	}
	p := llmauth.NewCredentialPool(providerID, store, client)
	s.pools[profileID] = p
	return p
}

func (s *oauthSessionStore) existingPool(profileID int64) *llmauth.CredentialPool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pools[profileID]
}

func (s *oauthSessionStore) dropPool(profileID int64) {
	s.mu.Lock()
	delete(s.pools, profileID)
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

func (s *Server) oauthBaseContext() context.Context {
	if s != nil && s.ctx != nil {
		return s.ctx
	}
	return context.Background()
}

func (s *Server) registerLLMOAuthRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/llm/providers", s.pgListLLMProviders)
	mux.HandleFunc("POST /api/llm/oauth/start", s.pgStartLLMOAuth)
	mux.HandleFunc("POST /api/llm/oauth/complete", s.pgCompleteLLMOAuth)
	mux.HandleFunc("POST /api/llm/oauth/poll", s.pgPollLLMOAuth)
	mux.HandleFunc("POST /api/llm/oauth/{id}/refresh", s.pgRefreshLLMOAuth)
	mux.HandleFunc("DELETE /api/llm/oauth/{id}", s.pgDisconnectLLMOAuth)
	mux.HandleFunc("GET /api/llm/oauth/{id}/accounts", s.pgListLLMOAuthAccounts)
	mux.HandleFunc("POST /api/llm/oauth/{id}/accounts/{accountID}/refresh", s.pgRefreshLLMOAuthAccount)
	mux.HandleFunc("POST /api/llm/oauth/{id}/accounts/{accountID}/clear-cooldown", s.pgClearLLMOAuthAccountCooldown)
	mux.HandleFunc("DELETE /api/llm/oauth/{id}/accounts/{accountId}", s.pgDeleteLLMOAuthPoolAccount)
}

func (s *Server) oauthPoolForProfile(ctx context.Context, pg *db.DB, profileID int64) (*llmauth.CredentialPool, error) {
	if pg == nil || profileID <= 0 {
		return nil, nil
	}
	if pool := s.oauthSessionsStore().existingPool(profileID); pool != nil {
		return pool, nil
	}
	store := &pgOAuthPoolStore{pg: pg, profileID: profileID}
	loaded, err := store.LoadPool(ctx)
	if err != nil {
		return nil, err
	}
	if len(loaded) == 0 {
		return nil, nil
	}
	return s.oauthSessionsStore().getOrCreatePool(profileID, loaded[0].Credentials.ProviderID, store, s.oauthHTTPClient), nil
}

func (s *Server) pgListLLMProviders(w http.ResponseWriter, r *http.Request) {
	inDocker := oauthInDocker()
	providers := llmauth.PublicCatalog()
	if inDocker {
		for i := range providers {
			if spec, ok := llmauth.Lookup(providers[i].ID); ok && spec.PKCE != nil {
				redir := spec.PKCE.RedirectURI
				for _, envName := range spec.PKCE.RedirectURIEnv {
					if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
						redir = v
						break
					}
				}
				if listenAddr, _, isLoopback := llmauth.ParseLoopbackRedirectURI(redir); isLoopback && oauthDockerLoopbackBlocked(r, listenAddr) {
					providers[i].LoopbackBlocked = true
				}
			}
			if providers[i].AuthMode == llmauth.AuthGatewayBridge && strings.HasPrefix(providers[i].BaseURL, "http://127.0.0.1:") {
				providers[i].BaseURL = strings.Replace(providers[i].BaseURL, "http://127.0.0.1:", "http://host.docker.internal:", 1)
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"providers": providers,
		"in_docker": inDocker,
	})
}

func (s *Server) pgStartLLMOAuth(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req struct {
		ProviderID   string          `json:"provider_id"`
		ProfileID    json.RawMessage `json:"profile_id"`
		ProfileName  string          `json:"profile_name"`
		Model        string          `json:"model"`
		BaseURL      string          `json:"base_url"`
		Domain       string          `json:"domain"`
		ClientID     string          `json:"client_id"`
		RedirectURI  string          `json:"redirect_uri"`
		AutoCallback *bool           `json:"auto_callback"`
		AddToPool    bool            `json:"add_to_pool"`
	}
	if !decodeOAuthJSON(w, r, &req) {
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
	if req.AddToPool && profileID <= 0 {
		writeErr(w, http.StatusBadRequest, "profile_id is required when add_to_pool is true")
		return
	}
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
		AddToPool:   req.AddToPool,
	}

	if spec.AuthMode == llmauth.AuthOAuthPKCE {
		sess, err := llmauth.StartPKCE(spec, opts)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		entry := &pendingOAuthEntry{
			Spec:   spec,
			PKCE:   sess,
			Target: target,
			Client: s.oauthHTTPClient,
			status: "pending",
		}
		s.oauthSessionsStore().put(sess.SessionID, entry)

		autoCallbackActive := false
		autoCallbackReason := ""
		callbackURL := ""
		wantAuto := req.AutoCallback == nil || *req.AutoCallback
		if wantAuto {
			if listenAddr, cbPath, isLoopback := sess.LoopbackTarget(); isLoopback {
				if oauthDockerLoopbackBlocked(r, listenAddr) {
					autoCallbackReason = "docker_loopback_unreachable"
				} else {
					cbCtx, cbCancel := context.WithDeadline(s.oauthBaseContext(), sess.ExpiresAt)
					cb, cbErr := llmauth.StartLoopbackCallback(cbCtx, listenAddr, cbPath, sess.State, func(res llmauth.LoopbackCallbackResult) {
						s.completePKCEFromLoopback(pg, entry, res)
					})
					if cbErr == nil {
						entry.mu.Lock()
						entry.loopback = cb
						entry.loopbackCancel = cbCancel
						entry.mu.Unlock()
						autoCallbackActive = true
						callbackURL = cb.URL
					} else {
						cbCancel()
					}
				}
			}
		}

		resp := map[string]any{
			"session_id":    sess.SessionID,
			"provider_id":   spec.ID,
			"provider_name": spec.Name,
			"auth_mode":     spec.AuthMode,
			"authorize_url": sess.AuthorizeURL,
			"redirect_uri":  sess.RedirectURI,
			"instructions":  sess.Instructions,
			"expires_at":    sess.ExpiresAt.Format(time.RFC3339),
			"auto_callback": autoCallbackActive,
		}
		if autoCallbackReason != "" {
			resp["auto_callback_reason"] = autoCallbackReason
			if autoCallbackReason == "docker_loopback_unreachable" && spec.RecommendedAlternative != "" {
				resp["recommended_alternative"] = spec.RecommendedAlternative
			}
		}
		if callbackURL != "" {
			resp["callback_url"] = callbackURL
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}

	sess, err := llmauth.StartDeviceCode(r.Context(), s.oauthHTTPClient, spec, opts)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	s.oauthSessionsStore().put(sess.SessionID, &pendingOAuthEntry{
		Spec: spec, Device: sess, Target: target, Client: s.oauthHTTPClient, status: "pending",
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

func (s *Server) completePKCEFromLoopback(pg *db.DB, entry *pendingOAuthEntry, res llmauth.LoopbackCallbackResult) {
	entry.mu.Lock()
	if entry.completed || entry.inFlight {
		entry.mu.Unlock()
		return
	}
	if res.Error != "" {
		msg := "provider denied authorization: " + res.Error
		if res.ErrorDescription != "" {
			msg += ": " + res.ErrorDescription
		}
		entry.completed = true
		entry.status = "denied"
		entry.errMsg = msg
		entry.mu.Unlock()
		return
	}
	entry.inFlight = true
	entry.mu.Unlock()

	ctx, cancel := context.WithTimeout(s.oauthBaseContext(), 30*time.Second)
	defer cancel()

	input := res.RawURL
	if input == "" {
		input = res.Code
	}
	creds, err := llmauth.ExchangePKCE(ctx, entry.Client, entry.Spec, entry.PKCE, input)
	if err != nil {
		entry.mu.Lock()
		entry.inFlight = false
		entry.status = "error"
		entry.errMsg = err.Error()
		entry.mu.Unlock()
		return
	}
	prof, poolAccountID, err := s.persistConnectedOAuthProfile(ctx, pg, entry.Spec, entry.Target, *creds)
	if err != nil {
		entry.mu.Lock()
		entry.inFlight = false
		entry.status = "error"
		entry.errMsg = err.Error()
		entry.mu.Unlock()
		return
	}
	entry.mu.Lock()
	entry.inFlight = false
	entry.completed = true
	entry.status = "completed"
	entry.profile = prof
	entry.poolAccountID = poolAccountID
	entry.mu.Unlock()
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
	if !decodeOAuthJSON(w, r, &req) {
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

	entry.mu.Lock()
	if entry.completed {
		entry.mu.Unlock()
		writeErr(w, http.StatusNotFound, "OAuth sign-in session not found or expired")
		return
	}
	if entry.inFlight {
		entry.mu.Unlock()
		writeErr(w, http.StatusConflict, "OAuth sign-in completion already in progress")
		return
	}
	entry.inFlight = true
	entry.mu.Unlock()

	creds, err := llmauth.ExchangePKCE(r.Context(), entry.Client, entry.Spec, entry.PKCE, req.Code)
	if err != nil {
		entry.mu.Lock()
		entry.inFlight = false
		entry.mu.Unlock()
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	prof, poolAccountID, err := s.persistConnectedOAuthProfile(r.Context(), pg, entry.Spec, entry.Target, *creds)
	if err != nil {
		entry.mu.Lock()
		entry.inFlight = false
		entry.mu.Unlock()
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	entry.mu.Lock()
	entry.inFlight = false
	entry.completed = true
	entry.status = "completed"
	entry.profile = prof
	entry.poolAccountID = poolAccountID
	entry.mu.Unlock()

	// Consume session and close any active loopback listener so codes cannot replay.
	s.oauthSessionsStore().delete(req.SessionID)

	resp := map[string]any{
		"status":  "completed",
		"profile": llmProfileDTO(prof),
	}
	if poolAccountID > 0 {
		resp["pool_account_id"] = fmt.Sprintf("pool:%d", poolAccountID)
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) pgPollLLMOAuth(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req struct {
		SessionID string `json:"session_id"`
	}
	if !decodeOAuthJSON(w, r, &req) {
		return
	}
	req.SessionID = strings.TrimSpace(req.SessionID)
	if req.SessionID == "" {
		writeErr(w, http.StatusBadRequest, "session_id is required")
		return
	}
	entry, ok := s.oauthSessionsStore().get(req.SessionID)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"status": "expired", "message": "OAuth sign-in session not found or expired."})
		return
	}
	if entry.PKCE != nil {
		entry.mu.Lock()
		status := entry.status
		errMsg := entry.errMsg
		prof := entry.profile
		poolAccountID := entry.poolAccountID
		autoCB := entry.loopback != nil
		expired := time.Now().UTC().After(entry.PKCE.ExpiresAt)
		entry.mu.Unlock()

		switch status {
		case "completed":
			s.oauthSessionsStore().delete(req.SessionID)
			resp := map[string]any{
				"status":  "completed",
				"profile": llmProfileDTO(prof),
			}
			if poolAccountID > 0 {
				resp["pool_account_id"] = fmt.Sprintf("pool:%d", poolAccountID)
			}
			writeJSON(w, http.StatusOK, resp)
		case "denied", "error":
			s.oauthSessionsStore().delete(req.SessionID)
			writeJSON(w, http.StatusOK, map[string]any{
				"status":  status,
				"message": errMsg,
			})
		default:
			if expired {
				s.oauthSessionsStore().delete(req.SessionID)
				writeJSON(w, http.StatusOK, map[string]any{"status": "expired", "message": "OAuth sign-in session expired."})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status":        "pending",
				"auto_callback": autoCB,
			})
		}
		return
	}
	if entry.Device == nil {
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
		prof, poolAccountID, err := s.persistConnectedOAuthProfile(r.Context(), pg, entry.Spec, entry.Target, *res.Credentials)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		resp := map[string]any{
			"status":  "completed",
			"profile": llmProfileDTO(prof),
		}
		if poolAccountID > 0 {
			resp["pool_account_id"] = fmt.Sprintf("pool:%d", poolAccountID)
		}
		writeJSON(w, http.StatusOK, resp)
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
	pool, err := s.oauthPoolForProfile(r.Context(), pg, profileID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if pool == nil {
		writeErr(w, http.StatusNotFound, "profile has no OAuth account linked")
		return
	}
	// Route manual refresh through the shared pool so rotating refresh tokens
	// stay serialized against automatic background refreshes.
	if _, err := pool.ForceRefresh(r.Context(), "primary"); err != nil {
		if errors.Is(err, llmauth.ErrAccountNotFound) {
			writeErr(w, http.StatusNotFound, "profile has no OAuth account linked")
			return
		}
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	ClearEffortProviderCache()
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
	s.oauthSessionsStore().dropPool(profileID)
	ClearEffortProviderCache()
	s.invalidateProfileAgents()
	s.reapplyActiveProfile()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) pgListLLMOAuthAccounts(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	profileID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || profileID <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid profile id")
		return
	}
	existing, err := pg.ProfileByID(profileID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if existing == nil {
		writeErr(w, http.StatusNotFound, "LLM profile not found")
		return
	}

	pool, err := s.oauthPoolForProfile(r.Context(), pg, profileID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if pool == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"profile_id": strconv.FormatInt(profileID, 10),
			"accounts":   []llmauth.PoolAccountStatus{},
		})
		return
	}
	statuses, err := pool.Status(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if statuses == nil {
		statuses = []llmauth.PoolAccountStatus{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"profile_id": strconv.FormatInt(profileID, 10),
		"accounts":   statuses,
	})
}

func (s *Server) pgRefreshLLMOAuthAccount(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	profileID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || profileID <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid profile id")
		return
	}
	accountID, err := normalizeOAuthPoolAccountID(oauthAccountPathValue(r))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid pool account id")
		return
	}
	pool, err := s.oauthPoolForProfile(r.Context(), pg, profileID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if pool == nil {
		writeErr(w, http.StatusNotFound, "profile has no OAuth account linked")
		return
	}
	if _, err := pool.ForceRefresh(r.Context(), accountID); err != nil {
		if errors.Is(err, llmauth.ErrAccountNotFound) {
			writeErr(w, http.StatusNotFound, "pool account not found")
			return
		}
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	ClearEffortProviderCache()
	s.invalidateProfileAgents()
	s.reapplyActiveProfile()

	statuses, err := pool.Status(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if statuses == nil {
		statuses = []llmauth.PoolAccountStatus{}
	}
	resp := map[string]any{
		"ok":         true,
		"account_id": accountID,
		"accounts":   statuses,
	}
	if prof, err := pg.ProfileByID(profileID); err == nil && prof != nil {
		resp["profile"] = llmProfileDTO(prof)
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) pgClearLLMOAuthAccountCooldown(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	profileID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || profileID <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid profile id")
		return
	}
	accountID, err := normalizeOAuthPoolAccountID(oauthAccountPathValue(r))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid pool account id")
		return
	}
	pool, err := s.oauthPoolForProfile(r.Context(), pg, profileID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if pool == nil {
		writeErr(w, http.StatusNotFound, "profile has no OAuth account linked")
		return
	}
	statuses, err := pool.Status(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	found := false
	for _, st := range statuses {
		if st.ID == accountID {
			found = true
			break
		}
	}
	if !found {
		writeErr(w, http.StatusNotFound, "pool account not found")
		return
	}
	pool.ClearCooldown(accountID)
	statuses, err = pool.Status(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if statuses == nil {
		statuses = []llmauth.PoolAccountStatus{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"account_id": accountID,
		"accounts":   statuses,
	})
}

func oauthAccountPathValue(r *http.Request) string {
	if v := strings.TrimSpace(r.PathValue("accountID")); v != "" {
		return v
	}
	return strings.TrimSpace(r.PathValue("accountId"))
}

func normalizeOAuthPoolAccountID(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("empty pool account id")
	}
	if strings.EqualFold(trimmed, "primary") {
		return "primary", nil
	}
	id, err := parsePoolAccountID(trimmed)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pool:%d", id), nil
}

func (s *Server) pgDeleteLLMOAuthPoolAccount(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	profileID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || profileID <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid profile id")
		return
	}
	rawAccountID := strings.TrimSpace(r.PathValue("accountId"))
	if rawAccountID == "" || strings.EqualFold(rawAccountID, "primary") {
		writeErr(w, http.StatusBadRequest, "primary account cannot be removed here; use DELETE /api/llm/oauth/{id}")
		return
	}
	poolID, err := parsePoolAccountID(rawAccountID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid pool account id")
		return
	}
	deleted, err := pg.DeleteLLMOAuthPoolAccount(r.Context(), profileID, poolID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !deleted {
		writeErr(w, http.StatusNotFound, "pool account not found")
		return
	}
	if pool := s.oauthSessionsStore().existingPool(profileID); pool != nil {
		_ = pool.Reload(r.Context())
	}
	ClearEffortProviderCache()
	s.invalidateProfileAgents()
	s.reapplyActiveProfile()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func parsePoolAccountID(raw string) (int64, error) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(raw), "pool:")
	id, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid pool account id %q", raw)
	}
	return id, nil
}

func (s *Server) persistConnectedOAuthProfile(ctx context.Context, pg *db.DB, spec llmauth.ProviderSpec, target pendingOAuthTarget, creds llmauth.Credentials) (*db.LLMProfile, int64, error) {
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
	if target.AddToPool && profileID > 0 {
		existing, err := pg.ProfileByID(profileID)
		if err != nil || existing == nil {
			return nil, 0, fmt.Errorf("profile #%d not found", profileID)
		}
		primary, err := pg.GetLLMOAuthAccount(ctx, profileID)
		if err != nil {
			return nil, 0, err
		}
		var poolID int64
		if primary != nil {
			poolID, err = pg.AddLLMOAuthPoolAccount(ctx, credsToDBPoolAccount(profileID, creds))
			if err != nil {
				return nil, 0, err
			}
		} else {
			if err := pg.UpsertLLMOAuthAccount(ctx, credsToDBAccount(profileID, creds)); err != nil {
				return nil, 0, err
			}
		}
		if pool := s.oauthSessionsStore().existingPool(profileID); pool != nil {
			_ = pool.Reload(ctx)
		}
		ClearEffortProviderCache()
		s.invalidateProfileAgents()
		s.reapplyActiveProfile()
		prof, err := pg.ProfileByID(profileID)
		if err != nil || prof == nil {
			return nil, 0, fmt.Errorf("reload profile #%d: %v", profileID, err)
		}
		prof.APIKey = ""
		return prof, poolID, nil
	}

	if profileID > 0 {
		existing, err := pg.ProfileByID(profileID)
		if err != nil || existing == nil {
			return nil, 0, fmt.Errorf("profile #%d not found", profileID)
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
			return nil, 0, err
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
			return nil, 0, err
		}
		profileID = id
	}

	if err := pg.UpsertLLMOAuthAccount(ctx, credsToDBAccount(profileID, creds)); err != nil {
		return nil, 0, err
	}
	if pool := s.oauthSessionsStore().existingPool(profileID); pool != nil {
		pool.ClearCooldown("primary")
		_ = pool.Reload(ctx)
	}
	// If no active profile exists yet, activate this newly connected one.
	if active, err := pg.ActiveProfile(); err == nil && active == nil {
		_ = pg.SetActiveProfile(profileID)
	}
	ClearEffortProviderCache()
	s.invalidateProfileAgents()
	s.reapplyActiveProfile()

	prof, err := pg.ProfileByID(profileID)
	if err != nil || prof == nil {
		return nil, 0, fmt.Errorf("reload profile #%d: %v", profileID, err)
	}
	prof.APIKey = ""
	return prof, 0, nil
}

type pgOAuthPoolStore struct {
	pg        *db.DB
	profileID int64
}

var _ llmauth.PoolCooldownStore = (*pgOAuthPoolStore)(nil)

func (p *pgOAuthPoolStore) LoadPool(ctx context.Context) ([]llmauth.PoolAccount, error) {
	var out []llmauth.PoolAccount
	primary, err := p.pg.GetLLMOAuthAccount(ctx, p.profileID)
	if err != nil {
		return nil, err
	}
	if primary != nil && strings.TrimSpace(primary.AccessToken) != "" {
		out = append(out, llmauth.PoolAccount{
			ID:          "primary",
			IsPrimary:   true,
			Credentials: dbAccountToCreds(*primary),
		})
	}
	secondaries, err := p.pg.ListLLMOAuthPoolAccounts(ctx, p.profileID)
	if err != nil {
		return nil, err
	}
	for _, sec := range secondaries {
		if strings.TrimSpace(sec.AccessToken) == "" {
			continue
		}
		pa := llmauth.PoolAccount{
			ID:          fmt.Sprintf("pool:%d", sec.ID),
			IsPrimary:   false,
			Credentials: dbPoolAccountToCreds(sec),
			LastError:   sec.LastError,
		}
		if sec.CooldownUntil != nil {
			pa.CooldownUntil = sec.CooldownUntil.UTC()
		}
		out = append(out, pa)
	}
	return out, nil
}

func (p *pgOAuthPoolStore) SaveAccount(ctx context.Context, accountID string, creds llmauth.Credentials) error {
	if accountID == "primary" {
		return p.pg.UpsertLLMOAuthAccount(ctx, credsToDBAccount(p.profileID, creds))
	}
	poolID, err := parsePoolAccountID(accountID)
	if err != nil {
		return err
	}
	acc := credsToDBPoolAccount(p.profileID, creds)
	acc.ID = poolID
	return p.pg.UpdateLLMOAuthPoolAccount(ctx, acc)
}

func (p *pgOAuthPoolStore) SaveCooldown(ctx context.Context, accountID string, until *time.Time, lastErr string) error {
	if p == nil || p.pg == nil || accountID == "primary" {
		// Primary credentials stay in llm_oauth_accounts, which has no cooldown columns.
		return nil
	}
	poolID, err := parsePoolAccountID(accountID)
	if err != nil {
		return err
	}
	return p.pg.SetLLMOAuthPoolCooldown(ctx, p.profileID, poolID, until, lastErr)
}

// attachProfileOAuth wires a session-sticky CredentialPool AuthInjector and
// TransportWrapper onto cfg when profileID has one or more linked OAuth/device
// accounts, enabling automatic 429/402 multi-account failover.
func (s *Server) attachProfileOAuth(ctx context.Context, profileID int64, cfg *agent.Config) bool {
	if s.m == nil || s.m.pg == nil || profileID <= 0 {
		return false
	}
	store := &pgOAuthPoolStore{pg: s.m.pg, profileID: profileID}
	accounts, err := store.LoadPool(ctx)
	if err != nil || len(accounts) == 0 {
		return false
	}
	first := accounts[0].Credentials
	if first.APIEndpoint != "" && (strings.TrimSpace(cfg.BaseURL) == "" || cfg.BaseURL == "https://api.githubcopilot.com") {
		cfg.BaseURL = first.APIEndpoint
	}
	pool := s.oauthSessionsStore().getOrCreatePool(profileID, first.ProviderID, store, s.oauthHTTPClient)
	_ = pool.Reload(ctx)
	cfg.ProfileID = profileID
	cfg.AuthInjector = pool.AuthInjector()
	cfg.TransportWrapper = pool.WrapTransport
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

func dbPoolAccountToCreds(acc db.LLMOAuthPoolAccount) llmauth.Credentials {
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

func credsToDBPoolAccount(profileID int64, creds llmauth.Credentials) db.LLMOAuthPoolAccount {
	acc := db.LLMOAuthPoolAccount{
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
