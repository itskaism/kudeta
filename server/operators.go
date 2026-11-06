// SPDX-License-Identifier: AGPL-3.0-or-later
// Operator accounts, API tokens and the role gate: authentication resolves a
// concrete operator row, admin-only routes are refused for operators, and task
// creation records its author.

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/itskaism/kudeta/db"
	"golang.org/x/crypto/bcrypt"
)

const (
	apiTokenNameMaxLen  = 100
	operatorRequestBody = 16 << 10
)

const (
	errOperatorNameInvalid   = "The username must be 1-64 characters of letters, digits, dots, underscores or hyphens"
	errOperatorRoleInvalid   = "The role must be admin or operator"
	errOperatorExists        = "That username already exists"
	errOperatorNotFound      = "Operator not found"
	errOperatorLastAdmin     = "The last administrator account cannot be demoted or deleted"
	errOperatorSelfDelete    = "The account you are signed in with cannot be deleted"
	errOperatorPasswordEmpty = "Enter a new password"
	errAPITokenNameEmpty     = "Enter a token name"
	errAPITokenNameTooLong   = "The token name is too long"
	errAPITokenNotFound      = "Token not found"
	errAPITokenRoleTooHigh   = "The token role cannot exceed the operator role"
	errAccountDisabled       = "This account is disabled"
)

var operatorNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// authIdentity is the authenticated caller, injected by requireAuth.
type authIdentity struct {
	Operator db.Operator
	Role     string
	TokenID  int64 // API-token id, 0 for a JWT session
}

type operatorContextKey struct{}

// operatorFrom returns the authenticated identity, or nil outside the gate.
func operatorFrom(r *http.Request) *authIdentity {
	identity, _ := r.Context().Value(operatorContextKey{}).(*authIdentity)
	return identity
}

func withOperator(r *http.Request, identity *authIdentity) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), operatorContextKey{}, identity))
}

// effectiveRole narrows a token role to its operator: a demoted operator's
// tokens lose admin immediately, and a token minted as operator never gains it.
func effectiveRole(operatorRole, tokenRole string) string {
	if operatorRole == db.RoleAdmin && tokenRole == db.RoleAdmin {
		return db.RoleAdmin
	}
	return db.RoleOperator
}

// adminOnlyRequest reports the route groups reserved for admins. Operators
// keep tasks, findings, assets, traffic and their own tokens.
func adminOnlyRequest(r *http.Request) bool {
	path := r.URL.Path
	for _, prefix := range []string{
		"/api/operators",
		"/api/settings",
		"/api/llm",
		"/api/mcp",
		"/api/notify",
		"/api/agents",
		"/api/tools",
		"/api/update",
	} {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

// operatorLoginHash picks the stored hash used for token signing. KUDETA keeps
// auth.password_hash authoritative so reset-password.sh and older tooling stay
// effective; the operator row is the fallback.
func (s *Server) operatorLoginHash(op *db.Operator) string {
	if op.Username == db.LegacyOperatorUsername {
		// The cache window keeps an out-of-process reset from killing the
		// running process's sessions immediately (reset-password.sh).
		if hash, err := s.cachedPassHash(); err == nil && hash != "" {
			return hash
		}
	}
	return op.PasswordHash
}

// authenticate resolves a JWT or API token to an operator. It returns an HTTP
// status and user-facing message on failure.
func (s *Server) authenticate(r *http.Request) (*authIdentity, int, string) {
	tok := extractToken(r)
	if tok == "" {
		return nil, http.StatusUnauthorized, authErrUnauthorized
	}
	if strings.HasPrefix(tok, db.APITokenPrefix) {
		if s.m == nil || s.m.pg == nil {
			return nil, http.StatusUnauthorized, authErrTokenInvalid
		}
		row, op, err := s.m.pg.GetAPITokenByHash(db.HashAPIToken(tok))
		if err != nil {
			return nil, http.StatusUnauthorized, authErrTokenInvalid
		}
		if op.Disabled {
			return nil, http.StatusUnauthorized, errAccountDisabled
		}
		s.m.pg.TouchAPIToken(row.ID)
		return &authIdentity{Operator: *op, Role: effectiveRole(op.Role, row.Role), TokenID: row.ID}, 0, ""
	}
	claims, err := parseJWTClaims(tok)
	if err != nil {
		return nil, http.StatusUnauthorized, authErrTokenInvalid
	}
	subject := claims.Subject
	if subject == "" {
		subject = db.LegacyOperatorUsername
	}
	// DB-less rigs exercise token binding without operator rows.
	if s.m == nil || s.m.pg == nil {
		if !verifyJWT(tok, s.jwtKey, r.UserAgent()) {
			return nil, http.StatusUnauthorized, authErrTokenInvalid
		}
		return &authIdentity{Operator: db.Operator{Username: subject, Role: db.RoleAdmin}, Role: db.RoleAdmin}, 0, ""
	}
	op, err := s.m.pg.GetOperatorByUsername(subject)
	if errors.Is(err, db.ErrOperatorNotFound) && subject == db.LegacyOperatorUsername {
		// Databases bootstrapped before the first password write have no row yet.
		hash, _, _ := s.m.pg.GetSetting(authPassKey)
		if op, err = s.m.pg.EnsureLegacyOperator(hash); err != nil {
			return nil, http.StatusServiceUnavailable, authErrDataSourceUnavailable
		}
	}
	if err != nil {
		return nil, http.StatusUnauthorized, authErrTokenInvalid
	}
	if op.Disabled {
		return nil, http.StatusUnauthorized, errAccountDisabled
	}
	if !verifyJWT(tok, s.signingKey(s.operatorLoginHash(op)), r.UserAgent()) {
		return nil, http.StatusUnauthorized, authErrTokenInvalid
	}
	return &authIdentity{Operator: *op, Role: op.Role}, 0, ""
}

// optionalIdentity authenticates when a token is present and otherwise returns
// nil, for handlers outside the gate (the self-verifying auth routes).
func (s *Server) optionalIdentity(r *http.Request) *authIdentity {
	if extractToken(r) == "" {
		return nil
	}
	identity, status, _ := s.authenticate(r)
	if status != 0 {
		return nil
	}
	return identity
}

// currentOperator resolves the caller, falling back to the legacy KUDETA row
// for auth routes that predate per-operator accounts.
func (s *Server) currentOperator(r *http.Request) (*db.Operator, bool) {
	if s.m == nil || s.m.pg == nil {
		return nil, false
	}
	if identity := operatorFrom(r); identity != nil && identity.Role != db.RoleAdmin {
		op := identity.Operator
		return &op, true
	}
	if identity := s.optionalIdentity(r); identity != nil {
		op := identity.Operator
		return &op, true
	}
	op, err := s.m.pg.GetOperatorByUsername(db.LegacyOperatorUsername)
	if err != nil {
		return nil, false
	}
	return op, true
}

// operatorNameFrom returns the attribution name for the caller.
func operatorNameFrom(r *http.Request) string {
	if identity := operatorFrom(r); identity != nil && identity.Role != db.RoleAdmin {
		return identity.Operator.Username
	}
	return db.LegacyOperatorUsername
}

// --- operator handlers -----------------------------------------------------

type operatorRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Role     string `json:"role"`
}

func decodeOperatorBody(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, operatorRequestBody)
	if err := decode(r, v); err != nil {
		writeErr(w, http.StatusBadRequest, authErrBadRequest)
		return false
	}
	return true
}

func (s *Server) listOperators(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	operators, err := pg.ListOperators()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"operators": operators})
}

func (s *Server) createOperator(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req operatorRequest
	if !decodeOperatorBody(w, r, &req) {
		return
	}
	username := strings.TrimSpace(req.Username)
	if !operatorNamePattern.MatchString(username) {
		writeErr(w, http.StatusBadRequest, errOperatorNameInvalid)
		return
	}
	if req.Password == "" {
		writeErr(w, http.StatusBadRequest, authErrPasswordEmpty)
		return
	}
	if msg := validatePassword(req.Password); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	role := db.NormalizeRole(req.Role)
	if !db.ValidRole(role) {
		writeErr(w, http.StatusBadRequest, errOperatorRoleInvalid)
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, authErrPasswordHash)
		return
	}
	op, err := pg.CreateOperator(username, string(hash), role)
	if errors.Is(err, db.ErrOperatorUsernameTaken) {
		writeErr(w, http.StatusConflict, errOperatorExists)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Printf("[auth] created operator %q (role=%s)", op.Username, op.Role)
	writeJSON(w, http.StatusCreated, op)
}

func (s *Server) updateOperator(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, http.StatusBadRequest, authErrBadRequest)
		return
	}
	var req struct {
		Role     *string `json:"role"`
		Disabled *bool   `json:"disabled"`
	}
	if !decodeOperatorBody(w, r, &req) {
		return
	}
	if req.Role == nil && req.Disabled == nil {
		writeErr(w, http.StatusBadRequest, authErrBadRequest)
		return
	}
	if req.Role != nil {
		role := db.NormalizeRole(*req.Role)
		if !db.ValidRole(role) {
			writeErr(w, http.StatusBadRequest, errOperatorRoleInvalid)
			return
		}
		req.Role = &role
	}
	// Losing the last enabled admin would lock the installation out.
	losingAdmin := false
	target, err := pg.GetOperator(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, errOperatorNotFound)
		return
	}
	if target.Role == db.RoleAdmin && !target.Disabled {
		if (req.Role != nil && *req.Role != db.RoleAdmin) || (req.Disabled != nil && *req.Disabled) {
			losingAdmin = true
		}
	}
	if losingAdmin {
		others, err := pg.CountEnabledAdmins(id)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if others == 0 {
			writeErr(w, http.StatusConflict, errOperatorLastAdmin)
			return
		}
	}
	op, err := pg.UpdateOperator(id, req.Role, req.Disabled)
	if errors.Is(err, db.ErrOperatorNotFound) {
		writeErr(w, http.StatusNotFound, errOperatorNotFound)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, op)
}

func (s *Server) deleteOperator(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, http.StatusBadRequest, authErrBadRequest)
		return
	}
	if identity := operatorFrom(r); identity != nil && identity.Operator.ID == id {
		writeErr(w, http.StatusConflict, errOperatorSelfDelete)
		return
	}
	target, err := pg.GetOperator(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, errOperatorNotFound)
		return
	}
	if target.Role == db.RoleAdmin && !target.Disabled {
		others, err := pg.CountEnabledAdmins(id)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if others == 0 {
			writeErr(w, http.StatusConflict, errOperatorLastAdmin)
			return
		}
	}
	if err := pg.DeleteOperator(id); err != nil {
		if errors.Is(err, db.ErrOperatorNotFound) {
			writeErr(w, http.StatusNotFound, errOperatorNotFound)
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Printf("[auth] deleted operator %q", target.Username)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// resetOperatorPassword is the admin reset path. The generated hash changes the
// signing key, so the target's existing sessions die.
func (s *Server) resetOperatorPassword(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, http.StatusBadRequest, authErrBadRequest)
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if !decodeOperatorBody(w, r, &req) {
		return
	}
	if req.Password == "" {
		writeErr(w, http.StatusBadRequest, errOperatorPasswordEmpty)
		return
	}
	if msg := validatePassword(req.Password); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, authErrPasswordHash)
		return
	}
	op, err := pg.GetOperator(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, errOperatorNotFound)
		return
	}
	if err := pg.SetOperatorPassword(id, string(hash)); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if op.Username == db.LegacyOperatorUsername {
		_ = pg.SetSetting(authPassKey, string(hash))
		s.setPassHash(string(hash))
	}
	log.Printf("[auth] reset the password of operator %q", op.Username)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- API token handlers ----------------------------------------------------

func (s *Server) listAPITokens(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	identity := operatorFrom(r)
	var filter *int64
	if identity.Role == db.RoleAdmin {
		if raw := r.URL.Query().Get("operator_id"); raw != "" {
			if id, ok := parsePositiveInt(raw); ok {
				filter = &id
			}
		}
	} else {
		id := identity.Operator.ID
		filter = &id
	}
	tokens, err := pg.ListAPITokens(filter)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": tokens})
}

func (s *Server) createAPIToken(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	identity := operatorFrom(r)
	var req struct {
		Name       string `json:"name"`
		Role       string `json:"role"`
		OperatorID *int64 `json:"operator_id"`
	}
	if !decodeOperatorBody(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeErr(w, http.StatusBadRequest, errAPITokenNameEmpty)
		return
	}
	if len([]rune(name)) > apiTokenNameMaxLen {
		writeErr(w, http.StatusBadRequest, errAPITokenNameTooLong)
		return
	}
	target := identity.Operator
	if req.OperatorID != nil && *req.OperatorID > 0 {
		if identity.Role != db.RoleAdmin {
			writeErr(w, http.StatusForbidden, authErrForbidden)
			return
		}
		op, err := pg.GetOperator(*req.OperatorID)
		if err != nil {
			writeErr(w, http.StatusNotFound, errOperatorNotFound)
			return
		}
		target = *op
	}
	role := strings.TrimSpace(req.Role)
	if role == "" {
		if target.ID == identity.Operator.ID {
			role = identity.Role
		} else {
			role = target.Role
		}
	}
	role = db.NormalizeRole(role)
	if !db.ValidRole(role) {
		writeErr(w, http.StatusBadRequest, errOperatorRoleInvalid)
		return
	}
	if role == db.RoleAdmin && target.Role != db.RoleAdmin {
		writeErr(w, http.StatusBadRequest, errAPITokenRoleTooHigh)
		return
	}
	raw, err := db.GenerateAPIToken(randomToken)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, authErrTokenGen)
		return
	}
	row, err := pg.CreateAPIToken(target.ID, name, role, db.HashAPIToken(raw))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Printf("[auth] created API token %q for operator %q (role=%s)", target.Username, name, role)
	row.OperatorName = target.Username
	writeJSON(w, http.StatusCreated, map[string]any{"token": raw, "record": row})
}

func (s *Server) revokeAPIToken(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, http.StatusBadRequest, authErrBadRequest)
		return
	}
	identity := operatorFrom(r)
	tokens, err := pg.ListAPITokens(nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	found := false
	for _, token := range tokens {
		if token.ID != id {
			continue
		}
		if identity.Role != db.RoleAdmin && token.OperatorID != identity.Operator.ID {
			writeErr(w, http.StatusForbidden, authErrForbidden)
			return
		}
		found = true
		break
	}
	if !found {
		writeErr(w, http.StatusNotFound, errAPITokenNotFound)
		return
	}
	if err := pg.RevokeAPIToken(id); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// parsePositiveInt parses a base-10 id from a query value.
func parsePositiveInt(raw string) (int64, bool) {
	var n int64
	for _, r := range raw {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int64(r-'0')
	}
	return n, n > 0
}

// --- task attribution ------------------------------------------------------

// captureWriter records the status and body of a handler whose created task id
// is needed for attribution.
type captureWriter struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (w *captureWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *captureWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.body.Write(p)
	return w.ResponseWriter.Write(p)
}

// auditTaskAction appends one audit row attributed to the operator. A write
// failure only logs: the HTTP response is already decided.
func (s *Server) auditTaskAction(t *Task, r *http.Request, summary string) {
	actor := operatorNameFrom(r)
	activity := db.Activity{Worker: actor, Kind: "audit", Summary: summary}
	id, err := t.Store.AppendActivity(activity)
	if err != nil {
		log.Printf("[task] audit row for task %s: %v", t.ID, err)
		return
	}
	activity.ID = id
	activity.CreatedAt = time.Now()
	s.engine.Broadcaster().Publish(t.ID, activity)
}

// createTaskAttributed wraps createTask: operators may inherit only their own
// tasks, on a 201 the author is stored on the task, and one audit row is
// appended. A created_by in the payload is not part of createTaskReq, so the
// server-side author always wins.
func (s *Server) createTaskAttributed(w http.ResponseWriter, r *http.Request) {
	if identity := operatorFrom(r); identity != nil && identity.Role != db.RoleAdmin {
		if raw, err := io.ReadAll(io.LimitReader(r.Body, taskBodyLimit)); err == nil {
			r.Body = io.NopCloser(bytes.NewReader(raw))
			var probe struct {
				SourceTaskIDs []string `json:"source_task_ids"`
			}
			if json.Unmarshal(raw, &probe) == nil {
				for _, rawID := range probe.SourceTaskIDs {
					source, ok := s.m.Task(strings.TrimSpace(rawID))
					if !ok {
						continue // createTask reports unknown sources itself
					}
					if !s.operatorOwns(identity, source) {
						writeTaskForbidden(w, source)
						return
					}
				}
			}
		}
	}
	rec := &captureWriter{ResponseWriter: w}
	s.createTask(rec, r)
	if rec.status != http.StatusCreated {
		return
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.body.Bytes(), &created); err != nil || created.ID == "" {
		return
	}
	actor := operatorNameFrom(r)
	if err := s.m.pg.SetTaskCreatedBy(created.ID, actor); err != nil {
		log.Printf("[task] created_by for task %s: %v", created.ID, err)
		return
	}
	t, ok := s.m.Task(created.ID)
	if !ok {
		return
	}
	t.CreatedBy = actor
	s.auditTaskAction(t, r, "Created task: "+t.Description)
}
