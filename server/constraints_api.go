// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/itskaism/kudeta/db"
)

// Human editing surface for the overview "Constraint Management" card and the
// two injection switches. Operational constraints share task_constraints with
// the agent tool. Edits deliberately do not wake the planner: the next planning
// round rereads the table. Every mutation holds the task-deletion barrier used
// by goal/intent CRUD, so it cannot race task removal.

const (
	settingConstraintsInjectPlanner = "constraints_inject_planner"
	settingConstraintsInjectWorker  = "constraints_inject_worker"
)

// The switches default to true and are resolved on every planning round.
func (s *Server) constraintInjectPlanner() bool {
	return s.m.pg.GetBool(settingConstraintsInjectPlanner, true)
}

func (s *Server) constraintInjectWorker() bool {
	return s.m.pg.GetBool(settingConstraintsInjectWorker, true)
}

// constraintRequest is the add/edit payload.
type constraintRequest struct {
	Text string `json:"text"`
	Kind string `json:"kind"`
}

// decodeConstraintRequest trims the text and normalizes the kind, writing the
// Korean validation message on failure.
func decodeConstraintRequest(w http.ResponseWriter, r *http.Request) (text, kind string, ok bool) {
	var body constraintRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return "", "", false
	}
	text = strings.TrimSpace(body.Text)
	if text == "" {
		writeErr(w, http.StatusBadRequest, errConstraintTextEmpty)
		return "", "", false
	}
	kind = normalizeConstraintKind(body.Kind)
	if kind == "" {
		writeErr(w, http.StatusBadRequest, errConstraintKindInvalid)
		return "", "", false
	}
	return text, kind, true
}

// parseConstraintID reads the constraint path segment.
func parseConstraintID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("cid"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, "bad constraint id")
		return 0, false
	}
	return id, true
}

// GET /api/tasks/{id}/constraints

func (s *Server) listConstraints(w http.ResponseWriter, r *http.Request) {
	task, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	rows, err := task.Store.ListConstraints()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"constraints": constraintDTOs(rows)})
}

// POST /api/tasks/{id}/constraints

func (s *Server) addConstraint(w http.ResponseWriter, r *http.Request) {
	task, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	if !s.engine.beginTaskOperation(task.ID) {
		writeErr(w, http.StatusConflict, errConstraintTaskDeletingAdd)
		return
	}
	defer s.engine.decInflight(task.ID)

	text, kind, ok := decodeConstraintRequest(w, r)
	if !ok {
		return
	}
	id, err := task.Store.AddConstraint(kind, text, "human")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ConstraintDTO{
		ID: strconv.FormatInt(id, 10), Kind: kind, Text: text, Origin: "human",
	})
}

// PATCH /api/tasks/{id}/constraints/{cid}

func (s *Server) editConstraint(w http.ResponseWriter, r *http.Request) {
	task, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	if !s.engine.beginTaskOperation(task.ID) {
		writeErr(w, http.StatusConflict, errConstraintTaskDeletingEdit)
		return
	}
	defer s.engine.decInflight(task.ID)

	id, ok := parseConstraintID(w, r)
	if !ok {
		return
	}
	text, kind, ok := decodeConstraintRequest(w, r)
	if !ok {
		return
	}
	if err := task.Store.UpdateConstraint(id, kind, text); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ConstraintDTO{
		ID: strconv.FormatInt(id, 10), Kind: kind, Text: text,
	})
}

// DELETE /api/tasks/{id}/constraints/{cid}

func (s *Server) deleteConstraint(w http.ResponseWriter, r *http.Request) {
	task, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	if !s.engine.beginTaskOperation(task.ID) {
		writeErr(w, http.StatusConflict, errConstraintTaskDeletingDelete)
		return
	}
	defer s.engine.decInflight(task.ID)

	id, ok := parseConstraintID(w, r)
	if !ok {
		return
	}
	if err := task.Store.DeleteConstraint(id); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// normalizeConstraintKind returns the lowercased trim of k when it is a valid
// kind, else "".
func normalizeConstraintKind(k string) string {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "allow":
		return "allow"
	case "deny":
		return "deny"
	default:
		return ""
	}
}

// constraintDTOs maps rows to the wire shape with decimal string ids.
func constraintDTOs(rows []db.Constraint) []ConstraintDTO {
	out := make([]ConstraintDTO, 0, len(rows))
	for _, row := range rows {
		out = append(out, ConstraintDTO{
			ID:     strconv.FormatInt(row.ID, 10),
			Kind:   row.Kind,
			Text:   row.Text,
			Origin: row.Origin,
			TS:     rfc3339(row.CreatedAt),
		})
	}
	return out
}
