// SPDX-License-Identifier: AGPL-3.0-or-later
// Task ownership isolation: an operator may read and mutate only tasks it
// created, and only that engagement's data behind them. Tasks without a
// created_by (legacy rows) stay admin-only. requireAuth calls this after the
// role gate and before every handler; admins bypass it entirely.
//
// The decision is made on the request surface, never in the handlers, so a new
// handler registered under an enforced prefix cannot quietly skip the check.
// Everything under /api that is not recognized here falls back to admin-only.

package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
)

const (
	// taskBodyLimit bounds the bodies this file inspects and replays.
	taskBodyLimit = 8 << 20
	// taskIDListLimit bounds batch id lists read before the handler runs.
	taskIDListLimit = 256 << 10
)

// operatorOwns reports whether identity created t. An empty author is a legacy
// task and belongs to nobody, so only admins reach it.
func (s *Server) operatorOwns(identity *authIdentity, t *Task) bool {
	return t != nil && t.CreatedBy != "" && t.CreatedBy == identity.Operator.Username
}

// defaultOwnedTask picks the caller's implicit task: the active one when it is
// owned, otherwise the newest owned task. nil means the operator has no task
// scope at all.
func (s *Server) defaultOwnedTask(identity *authIdentity) *Task {
	if t := s.m.ActiveTask(); s.operatorOwns(identity, t) {
		return t
	}
	for _, t := range s.m.List() {
		if s.operatorOwns(identity, t) {
			return t
		}
	}
	return nil
}

// writeTaskForbidden is the ownership error: it names the owner so a client can
// explain the refusal and distinguishes legacy tasks.
func writeTaskForbidden(w http.ResponseWriter, t *Task) {
	msg := authErrTaskForbidden
	if t == nil || t.CreatedBy == "" {
		msg = authErrLegacyTaskAdminOnly
	}
	owner := ""
	if t != nil {
		owner = t.CreatedBy
	}
	writeJSON(w, http.StatusForbidden, map[string]any{"error": msg, "owner": owner})
}

// authorizeTaskRequest is the per-request scope gate. It returns false after
// writing the refusal. true means the request may reach its handler, possibly
// with an injected task query parameter.
func (s *Server) authorizeTaskRequest(w http.ResponseWriter, r *http.Request, identity *authIdentity) bool {
	path := r.URL.Path
	if strings.HasPrefix(path, "/api/auth/") {
		return true // every operator manages its own session and tokens
	}
	switch path {
	case "/api/health", "/api/tasks", "/api/sessions":
		return true
	case "/api/system/emergency-stop":
		return r.Method == http.MethodGet || denyAdminOnly(w)

	case "/api/tasks/category/batch", "/api/tasks/control/batch", "/api/tasks/archive/batch":
		return s.authorizeTaskIDsBody(w, r, identity, "task_ids")
	case "/api/task-archives":
		return s.writeOwnedArchives(w, r, identity)
	case "/api/task-archives/restore/batch", "/api/task-archives/delete/batch":
		return s.authorizeArchiveIDsBody(w, r, identity)
	case "/api/active":
		return s.authorizeTaskIDsBody(w, r, identity, "id")
	case "/api/assets":
		return s.authorizeAssets(w, r, identity)
	case "/api/assets/counts":
		return s.injectOwnedQuery(w, r, identity, "task_id")
	case "/api/chat/upload", "/api/chat/attachment":
		return s.authorizeChatUpload(w, r, identity)
	case "/api/traffic/passive", "/api/traffic/export/har":
		if r.Method != http.MethodGet {
			return denyAdminOnly(w)
		}
		return s.injectOwnedQuery(w, r, identity, "task_id")
	case "/api/traffic/replay":
		if r.Method != http.MethodPost {
			return denyAdminOnly(w)
		}
		return s.authorizeTrafficReplay(w, r, identity)
	case "/api/traffic/diff-identity":
		if r.Method != http.MethodPost {
			return denyAdminOnly(w)
		}
		return s.authorizeTrafficDiffIdentity(w, r, identity)
	}
	if id, ok := pathSegment(path, "/api/tasks/"); ok {
		return s.authorizeTaskID(w, identity, id)
	}
	if id, ok := pathSegment(path, "/api/task-archives/"); ok {
		return s.authorizeArchiveID(w, identity, id)
	}
	if id, ok := pathSegment(path, "/api/intercept/task/"); ok {
		return s.authorizeTaskID(w, identity, id)
	}
	if strings.HasPrefix(path, "/api/side-questions/") {
		return s.authorizeSideRequest(w, r, identity)
	}
	if strings.HasPrefix(path, "/api/exploration/findings") {
		return s.authorizeFindings(w, r, identity)
	}
	switch path {
	case "/api/stats", "/api/report", "/api/audit", "/api/chat",
		"/api/exploration/frontier", "/api/exploration/intents",
		"/api/exploration/graph", "/api/exploration/nodes",
		"/api/exploration/activity", "/api/exploration/activity/history",
		"/api/exploration/activity/stream", "/api/exploration/tokens",
		"/api/exploration/main-sessions", "/api/exploration/main-session/new":
		return s.injectOwnedQuery(w, r, identity, "task")
	}
	if strings.HasPrefix(path, "/api/exploration/activity/") { // one step by seq
		return s.injectOwnedQuery(w, r, identity, "task")
	}
	switch path {
	case "/api/commands", "/api/commands/stats":
		// These filters take an exploration id, not a task id.
		return s.injectOwnedExploration(w, r, identity)
	}
	// Categories and templates are shared read-only metadata; their writes are
	// admin-only. Everything else reaches the admin-only remainder below.
	if path == "/api/task-categories" || path == "/api/task-templates" ||
		strings.HasPrefix(path, "/api/task-categories/") || strings.HasPrefix(path, "/api/task-templates/") {
		if r.Method != http.MethodGet {
			return denyAdminOnly(w)
		}
		return true
	}
	return denyAdminOnly(w)
}

// denyAdminOnly writes the role refusal for surfaces with no task scope.
func denyAdminOnly(w http.ResponseWriter) bool {
	writeErr(w, http.StatusForbidden, authErrForbidden)
	return false
}

// pathSegment returns the first path segment after prefix.
func pathSegment(path, prefix string) (string, bool) {
	if !strings.HasPrefix(path, prefix) {
		return "", false
	}
	seg, _, _ := strings.Cut(path[len(prefix):], "/")
	return seg, seg != ""
}

func (s *Server) authorizeTaskID(w http.ResponseWriter, identity *authIdentity, id string) bool {
	t, ok := s.m.Task(id)
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return false
	}
	if !s.operatorOwns(identity, t) {
		writeTaskForbidden(w, t)
		return false
	}
	return true
}

// ownedTaskParam resolves a caller-supplied task selector. Empty and "active"
// fall back to the caller's own implicit task; an unknown id is a 404 and a
// foreign one a 403.
func (s *Server) ownedTaskParam(w http.ResponseWriter, identity *authIdentity, raw string) (*Task, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "active" {
		t := s.defaultOwnedTask(identity)
		if t == nil {
			writeErr(w, http.StatusForbidden, authErrTaskScopeRequired)
			return nil, false
		}
		return t, true
	}
	t, ok := s.m.Task(raw)
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return nil, false
	}
	if !s.operatorOwns(identity, t) {
		writeTaskForbidden(w, t)
		return nil, false
	}
	return t, true
}

// injectOwnedQuery enforces param as a task selector and writes the resolved
// canonical id back, so handlers that treat an empty value as "global" are
// implicitly scoped for operators.
func (s *Server) injectOwnedQuery(w http.ResponseWriter, r *http.Request, identity *authIdentity, param string) bool {
	q := r.URL.Query()
	t, ok := s.ownedTaskParam(w, identity, q.Get(param))
	if !ok {
		return false
	}
	q.Set(param, t.ID)
	r.URL.RawQuery = q.Encode()
	return true
}

// injectOwnedExploration is injectOwnedQuery for the surfaces that filter by
// exploration id (tool and LLM history). A task id is accepted too and mapped
// to its exploration, because clients use both spellings there.
func (s *Server) injectOwnedExploration(w http.ResponseWriter, r *http.Request, identity *authIdentity) bool {
	q := r.URL.Query()
	raw := strings.TrimSpace(q.Get("task"))
	if raw != "" && raw != "active" {
		if _, ok := s.m.Task(raw); !ok {
			var found *Task
			for _, t := range s.m.List() {
				if strconv.FormatInt(t.ExpID, 10) == raw {
					found = t
					break
				}
			}
			if found != nil {
				raw = found.ID
			}
		}
	}
	t, ok := s.ownedTaskParam(w, identity, raw)
	if !ok {
		return false
	}
	q.Set("task", strconv.FormatInt(t.ExpID, 10))
	r.URL.RawQuery = q.Encode()
	return true
}

// readReplayBody reads a bounded body and puts it back for the handler.
func readReplayBody(r *http.Request, limit int64) ([]byte, bool) {
	if r.Body == nil {
		return nil, true
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit))
	r.Body = io.NopCloser(bytes.NewReader(raw))
	return raw, err == nil
}

// authorizeTrafficReplay inspects the replay JSON body's task_id (restoring
// r.Body for the handler) and enforces ownership via authorizeTaskID.
func (s *Server) authorizeTrafficReplay(w http.ResponseWriter, r *http.Request, identity *authIdentity) bool {
	raw, ok := readReplayBody(r, taskBodyLimit)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	var body struct {
		TaskID string `json:"task_id"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		if int64(len(raw)) >= taskBodyLimit {
			writeErr(w, http.StatusRequestEntityTooLarge, "request payload exceeds maximum allowed size")
			return false
		}
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return false
	}
	taskID := strings.TrimSpace(body.TaskID)
	if taskID == "" {
		writeErr(w, http.StatusBadRequest, "task_id is required")
		return false
	}
	return s.authorizeTaskID(w, identity, taskID)
}

// authorizeTrafficDiffIdentity ensures a non-admin operator can compare two
// exchanges only when BOTH captures belong to hosts of tasks that operator owns.
func (s *Server) authorizeTrafficDiffIdentity(w http.ResponseWriter, r *http.Request, identity *authIdentity) bool {
	raw, ok := readReplayBody(r, taskBodyLimit)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	var body struct {
		ExchangeIDA string `json:"exchange_id_a"`
		ExchangeIDB string `json:"exchange_id_b"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return false
	}
	idA := strings.TrimSpace(body.ExchangeIDA)
	idB := strings.TrimSpace(body.ExchangeIDB)
	if idA == "" || idB == "" {
		writeErr(w, http.StatusBadRequest, "exchange_id_a and exchange_id_b are required")
		return false
	}
	if s.m == nil || s.m.Traffic() == nil || s.m.assets == nil {
		writeErr(w, http.StatusServiceUnavailable, "traffic authorization store unavailable")
		return false
	}
	hostA, err := s.m.Traffic().HostOf(idA)
	if err != nil {
		writeErr(w, http.StatusNotFound, "exchange_id_a not found")
		return false
	}
	hostB, err := s.m.Traffic().HostOf(idB)
	if err != nil {
		writeErr(w, http.StatusNotFound, "exchange_id_b not found")
		return false
	}
	allowed := make(map[string]struct{})
	for _, t := range s.m.List() {
		if !s.operatorOwns(identity, t) {
			continue
		}
		tid, perr := strconv.ParseInt(t.ID, 10, 64)
		if perr != nil || tid <= 0 {
			continue
		}
		hosts, herr := s.taskHostsForExport(tid)
		if herr != nil {
			continue
		}
		for h := range hosts {
			allowed[h] = struct{}{}
		}
	}
	_, okA := allowed[strings.ToLower(strings.TrimSpace(hostA))]
	_, okB := allowed[strings.ToLower(strings.TrimSpace(hostB))]
	if !okA || !okB {
		return denyAdminOnly(w)
	}
	return true
}

// authorizeTaskIDsBody checks every task id in one batch body before anything
// runs, so a mixed batch cannot half-apply to another operator's task.
func (s *Server) authorizeTaskIDsBody(w http.ResponseWriter, r *http.Request, identity *authIdentity, field string) bool {
	raw, ok := readReplayBody(r, taskIDListLimit)
	if !ok {
		return true // let the handler report the body error
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(raw, &body) != nil {
		return true
	}
	var ids []string
	if field == "id" {
		var id string
		if json.Unmarshal(body["id"], &id) == nil && id != "" {
			ids = append(ids, id)
		}
	} else {
		_ = json.Unmarshal(body[field], &ids)
	}
	for _, rawID := range ids {
		rawID = strings.TrimSpace(rawID)
		t, exists := s.m.Task(rawID)
		if !exists {
			continue // the handler reports the unknown id per item
		}
		if !s.operatorOwns(identity, t) {
			writeTaskForbidden(w, t)
			return false
		}
	}
	return true
}

// authorizeArchiveIDsBody checks every archive in a restore/delete batch.
func (s *Server) authorizeArchiveIDsBody(w http.ResponseWriter, r *http.Request, identity *authIdentity) bool {
	raw, ok := readReplayBody(r, taskIDListLimit)
	if !ok {
		return true
	}
	var body struct {
		ArchiveIDs []int64 `json:"archive_ids"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return true
	}
	for _, id := range body.ArchiveIDs {
		if !s.authorizeArchive(w, identity, id) {
			return false
		}
	}
	return true
}

// authorizeArchive resolves an archive to its task and enforces ownership. A
// missing archive is a 404; a missing task row means the archive lost its owner
// and is therefore admin-only.
func (s *Server) authorizeArchive(w http.ResponseWriter, identity *authIdentity, id int64) bool {
	if s.m.pg == nil {
		writeErr(w, http.StatusServiceUnavailable, "management console data source (PostgreSQL) is not connected")
		return false
	}
	archive, err := s.m.pg.GetTaskArchive(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return false
	}
	if archive == nil {
		writeErr(w, http.StatusNotFound, "Archive not found")
		return false
	}
	managed, err := s.m.pg.GetTask(archive.TaskID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return false
	}
	if managed == nil {
		writeTaskForbidden(w, nil)
		return false
	}
	t := &Task{ID: strconv.FormatInt(managed.ID, 10), CreatedBy: managed.CreatedBy}
	if !s.operatorOwns(identity, t) {
		writeTaskForbidden(w, t)
		return false
	}
	return true
}

func (s *Server) authorizeArchiveID(w http.ResponseWriter, identity *authIdentity, raw string) bool {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, "The archive id is invalid")
		return false
	}
	return s.authorizeArchive(w, identity, id)
}

// writeOwnedArchives serves the archive list for operators with the response
// filtered to their tasks; the handler's page window is kept.
func (s *Server) writeOwnedArchives(w http.ResponseWriter, r *http.Request, identity *authIdentity) bool {
	if s.m.pg == nil {
		writeErr(w, http.StatusServiceUnavailable, "management console data source (PostgreSQL) is not connected")
		return false
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	size, _ := strconv.Atoi(r.URL.Query().Get("size"))
	result, err := s.m.pg.ListTaskArchives(r.URL.Query().Get("q"), r.URL.Query().Get("state"), page, size)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return false
	}
	rows, err := s.m.pg.Query(`SELECT id, COALESCE(created_by,'') FROM tasks WHERE deleted_at IS NULL`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return false
	}
	defer rows.Close()
	owners := map[int64]string{}
	for rows.Next() {
		var id int64
		var owner string
		if err := rows.Scan(&id, &owner); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return false
		}
		owners[id] = owner
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return false
	}
	kept := result.Items[:0]
	for _, item := range result.Items {
		if owner := owners[item.TaskID]; owner != "" && owner == identity.Operator.Username {
			kept = append(kept, item)
		}
	}
	result.Items = kept
	result.Total = len(kept)
	writeJSON(w, http.StatusOK, result)
	return false // the response is already written
}

// authorizeAssets covers the three asset shapes: reads filter by task_id,
// inserts carry a task_id in the body, and deletes name ids.
func (s *Server) authorizeAssets(w http.ResponseWriter, r *http.Request, identity *authIdentity) bool {
	switch r.Method {
	case http.MethodGet:
		q := r.URL.Query()
		// The handler prefers company_id over task_id; dropping it keeps an
		// operator inside its own engagement instead of the company-wide view.
		q.Del("company_id")
		r.URL.RawQuery = q.Encode()
		return s.injectOwnedQuery(w, r, identity, "task_id")
	case http.MethodPost:
		raw, ok := readReplayBody(r, taskBodyLimit)
		if !ok {
			return true
		}
		var body map[string]json.RawMessage
		if json.Unmarshal(raw, &body) != nil {
			return true
		}
		var taskID int64
		if json.Unmarshal(body["task_id"], &taskID) == nil && taskID > 0 {
			t, ok := s.ownedTaskParam(w, identity, strconv.FormatInt(taskID, 10))
			if !ok {
				return false
			}
			taskID, _ = strconv.ParseInt(t.ID, 10, 64)
		} else {
			if s.m.Assets() == nil {
				writeErr(w, http.StatusServiceUnavailable, "database unavailable")
				return false
			}
			t := s.defaultOwnedTask(identity)
			if t == nil {
				writeErr(w, http.StatusForbidden, authErrTaskScopeRequired)
				return false
			}
			taskID, _ = strconv.ParseInt(t.ID, 10, 64)
		}
		body["task_id"], _ = json.Marshal(taskID)
		rewritten, err := json.Marshal(body)
		if err != nil {
			return true
		}
		r.Body = io.NopCloser(bytes.NewReader(rewritten))
		r.ContentLength = int64(len(rewritten))
		return true
	case http.MethodDelete:
		raw, ok := readReplayBody(r, taskBodyLimit)
		if !ok {
			return true
		}
		var body struct {
			IDs []int64 `json:"ids"`
		}
		if json.Unmarshal(raw, &body) != nil || len(body.IDs) == 0 {
			return true
		}
		if s.m.Assets() == nil {
			writeErr(w, http.StatusServiceUnavailable, "database unavailable")
			return false
		}
		assets, err := s.m.Assets().GetByIDs(body.IDs)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return false
		}
		for _, asset := range assets {
			owners := 0
			for _, taskID := range asset.TaskIDs {
				managed, err := s.m.pg.GetTask(taskID)
				if err != nil {
					writeErr(w, http.StatusInternalServerError, err.Error())
					return false
				}
				owner := ""
				if managed != nil {
					owner = managed.CreatedBy
				}
				if owner == "" || owner != identity.Operator.Username {
					writeTaskForbidden(w, &Task{ID: strconv.FormatInt(taskID, 10), CreatedBy: owner})
					return false
				}
				owners++
			}
			if owners == 0 {
				writeTaskForbidden(w, nil) // unscoped asset: admin-only
				return false
			}
		}
		return true
	}
	return true
}

// authorizeChatUpload scopes the upload endpoint: task scope follows the id,
// while session/staging scopes stay admin-only.
func (s *Server) authorizeChatUpload(w http.ResponseWriter, r *http.Request, identity *authIdentity) bool {
	if r.URL.Query().Get("scope") != "task" {
		return denyAdminOnly(w)
	}
	return s.injectOwnedQuery(w, r, identity, "id")
}

// authorizeSideRequest maps a side-question id back to its session key. Task
// sessions follow the task; conversation sessions are conversation-scoped and
// therefore admin-only.
func (s *Server) authorizeSideRequest(w http.ResponseWriter, r *http.Request, identity *authIdentity) bool {
	if s.m.pg == nil {
		writeErr(w, http.StatusServiceUnavailable, "management console data source (PostgreSQL) is not connected")
		return false
	}
	id, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/side-questions/"), "/")
	exchange, err := s.m.pg.SideRequest(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return false
	}
	if exchange == nil {
		writeErr(w, http.StatusNotFound, "side question not found")
		return false
	}
	if taskID, ok := taskIDFromSessionKey(exchange.SessionKey); ok {
		return s.authorizeTaskID(w, identity, taskID)
	}
	return denyAdminOnly(w) // conversation session
}

// taskIDFromSessionKey extracts the task id from a task side-question key
// ("task-<id>-exp-..."). Conversation keys start "conv-".
func taskIDFromSessionKey(key string) (string, bool) {
	rest, ok := strings.CutPrefix(key, "task-")
	if !ok {
		return "", false
	}
	id, _, ok := strings.Cut(rest, "-exp-")
	if !ok || id == "" {
		return "", false
	}
	return id, true
}

// authorizeFindings covers the finding family: list filters, the export path
// and single-finding reads and mutations.
func (s *Server) authorizeFindings(w http.ResponseWriter, r *http.Request, identity *authIdentity) bool {
	path := r.URL.Path
	if strings.HasPrefix(path, "/api/auth/") {
		return true // every operator manages its own session and tokens
	}
	switch path {
	case "/api/exploration/findings":
		// The task branch reads that engagement's store; the task_id filter only
		// exists on the paged global branch, so an unspecific operator request
		// defaults to the task view.
		if r.URL.Query().Get("task") == "" && r.URL.Query().Get("task_id") != "" {
			return s.injectOwnedQuery(w, r, identity, "task_id")
		}
		return s.injectOwnedQuery(w, r, identity, "task")
	case "/api/exploration/findings/groups", "/api/exploration/findings/asset-tree":
		return s.injectOwnedQuery(w, r, identity, "task_id")
	case "/api/exploration/findings/stats", "/api/exploration/findings/retests/active":
		return denyAdminOnly(w) // global aggregates
	case "/api/exploration/findings/export":
		return s.authorizeFindingsExport(w, r, identity)
	}
	id, ok := pathSegment(path, "/api/exploration/findings/")
	if !ok {
		return denyAdminOnly(w)
	}
	return s.authorizeFindingID(w, r, identity, id)
}

// authorizeFindingsExport scopes bulk exports. A selection is checked id by
// id; any other scope is pinned to one owned task so the export cannot sweep
// another engagement.
func (s *Server) authorizeFindingsExport(w http.ResponseWriter, r *http.Request, identity *authIdentity) bool {
	q := r.URL.Query()
	if q.Get("scope") == "selected" {
		for _, part := range strings.Split(q.Get("ids"), ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			if !s.authorizeFindingID(w, r, identity, part) {
				return false
			}
		}
		return true
	}
	raw := q.Get("task_id")
	if raw == "" {
		raw = q.Get("task")
	}
	t, ok := s.ownedTaskParam(w, identity, raw)
	if !ok {
		return false
	}
	q.Set("task_id", t.ID)
	q.Set("scope", "filtered")
	r.URL.RawQuery = q.Encode()
	return true
}

// authorizeFindingID resolves a finding to its task and enforces ownership. A
// finding without a task row, or from a legacy task, stays admin-only.
func (s *Server) authorizeFindingID(w http.ResponseWriter, r *http.Request, identity *authIdentity, raw string) bool {
	if s.m.pg == nil {
		writeErr(w, http.StatusServiceUnavailable, "management console data source (PostgreSQL) is not connected")
		return false
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, "bad finding id")
		return false
	}
	finding, err := s.m.pg.GetFinding(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return false
	}
	if finding == nil {
		writeErr(w, http.StatusNotFound, "finding not found")
		return false
	}
	if finding.TaskID == nil {
		writeTaskForbidden(w, nil)
		return false
	}
	owner := ""
	if t, ok := s.m.Task(strconv.FormatInt(*finding.TaskID, 10)); ok {
		owner = t.CreatedBy
	} else if managed, err := s.m.pg.GetTask(*finding.TaskID); err == nil && managed != nil {
		owner = managed.CreatedBy
	}
	t := &Task{ID: strconv.FormatInt(*finding.TaskID, 10), CreatedBy: owner}
	if !s.operatorOwns(identity, t) {
		writeTaskForbidden(w, t)
		return false
	}
	// The optional context task is a second scope the handler relies on.
	if context := r.URL.Query().Get("context_task"); context != "" {
		if _, ok := s.ownedTaskParam(w, identity, context); !ok {
			return false
		}
	}
	return true
}
