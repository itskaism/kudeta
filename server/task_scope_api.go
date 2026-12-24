// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/scope"
)

// Authorized-scope endpoints. The scope is a program-verified boundary: the
// guard denies tool calls whose targets leave it, independent of the prompt.
// Writes carry the digest the reviewer saw, so a stale tab cannot silently
// replace a newer scope.

type taskScopeDTO struct {
	Source string `json:"source"`
	Digest string `json:"digest"`
	Open   bool   `json:"open"` // lexical policy has no allow rules; network execution still fails closed
}

type taskScopePutDTO struct {
	taskScopeDTO
	Resumed bool `json:"resumed"`
}

func (s *Server) scopeTask(w http.ResponseWriter, r *http.Request) (*Task, bool) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return nil, false
	}
	return t, true
}

// scopeRuleForAsset renders one asset row as a policy rule. Kinds without an
// address (a linked company) contribute nothing here; their own scope rows do.
func scopeRuleForAsset(row db.TaskScope) (string, bool) {
	value := strings.TrimSpace(row.Value)
	switch row.Kind {
	case "cidr":
		value = strings.TrimSpace(row.Net)
	case "subdomain", "root_domain", "domain", "host", "dns":
		value = strings.TrimSpace(row.Domain)
		if value == "" {
			value = strings.TrimSpace(row.Value)
		}
	}
	if value == "" {
		return "", false
	}
	return "allow " + value, true
}

// repinTaskScope folds one rule into the pinned policy. Asset rows are the
// coverage denominator; without this the guard kept deciding on the scope text
// captured at task creation and ignored every later scope edit.
func (s *Server) repinTaskScope(t *Task, rule string, remove bool) error {
	for range 3 {
		source, digest, err := s.m.pg.GetTaskScope(t.ExpID)
		if err != nil {
			return err
		}
		current, err := scope.Compile(source)
		if err != nil {
			return err
		}
		lines := []string{}
		if trimmed := strings.TrimSpace(current.Source()); trimmed != "" {
			lines = strings.Split(trimmed, "\n")
		}
		next := make([]string, 0, len(lines)+1)
		found := false
		for _, line := range lines {
			if line == rule {
				found = true
				if remove {
					continue
				}
			}
			next = append(next, line)
		}
		if !found && !remove {
			next = append(next, rule)
		}
		if remove && !found {
			return nil // already absent
		}
		policy, err := scope.Compile(strings.Join(next, "\n"))
		if err != nil {
			return err
		}
		if policy.Digest() == current.Digest() {
			return nil
		}
		err = s.m.pg.SetTaskScope(t.ExpID, policy.Source(), policy.Digest(), digest)
		if errors.Is(err, db.ErrScopeDigestStale) {
			continue
		}
		if err == nil {
			s.invalidateScopeCache(t.ExpID)
		}
		return err
	}
	return db.ErrScopeDigestStale
}

func (s *Server) getTaskScope(w http.ResponseWriter, r *http.Request) {
	t, ok := s.scopeTask(w, r)
	if !ok {
		return
	}
	source, digest, err := s.m.pg.GetTaskScope(t.ExpID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	p, err := scope.Compile(source)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	// The absent row's empty revision is the token for the first CAS insert.
	writeJSON(w, 200, taskScopeDTO{Source: p.Source(), Digest: digest, Open: p.Open()})
}

func (s *Server) putTaskScope(w http.ResponseWriter, r *http.Request) {
	t, ok := s.scopeTask(w, r)
	if !ok {
		return
	}
	var req struct {
		Source     string `json:"source"`
		Digest     string `json:"digest"`
		AutoResume bool   `json:"auto_resume"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	policy, err := scope.Compile(req.Source)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if !s.engine.beginTaskOperation(t.ID) {
		writeErr(w, 409, "Task is being deleted; scope cannot be saved")
		return
	}
	defer s.engine.decInflight(t.ID)

	priorSource, _, _ := s.m.pg.GetTaskScope(t.ExpID)
	hadEmptyScope := strings.TrimSpace(priorSource) == ""
	if !hadEmptyScope {
		if prev, pErr := scope.Compile(priorSource); pErr == nil && prev.Open() {
			hadEmptyScope = true
		}
	}
	wasPaused := t.lifecycleSnapshot().Paused || (s.engine != nil && s.engine.IsPaused(t.ID))

	if err := s.m.pg.SetTaskScope(t.ExpID, policy.Source(), policy.Digest(), req.Digest); err != nil {
		if err == db.ErrScopeDigestStale {
			writeErr(w, 409, "Scope changed since it was loaded. Reload and try again.")
			return
		}
		writeErr(w, 500, err.Error())
		return
	}
	s.invalidateScopeCache(t.ExpID)

	resumed := false
	if !policy.Open() && (req.AutoResume || (hadEmptyScope && wasPaused)) {
		// Ignore harmless conflicts when the task is already running or terminal.
		if _, rErr := s.applyTaskControl(t, "resume"); rErr == nil {
			resumed = true
		}
	}
	s.notifyTaskEvents(t.ID)
	actor := "admin"
	if op := operatorFrom(r); op != nil && strings.TrimSpace(op.Operator.Username) != "" {
		actor = op.Operator.Username
	}
	s.recordAudit(r.Context(), actor, "task_scope.updated", "task", t.ID, map[string]any{
		"open":    policy.Open(),
		"resumed": resumed,
	})
	writeJSON(w, 200, taskScopePutDTO{
		taskScopeDTO: taskScopeDTO{Source: policy.Source(), Digest: policy.Digest(), Open: policy.Open()},
		Resumed:      resumed,
	})
}
