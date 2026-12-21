// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// PlannerTodo mirrors one item of the planner's durable multi-step scratchpad.
type PlannerTodo struct {
	Content string `json:"content"`
	Status  string `json:"status"`
}

const maxPlannerTodos = 128

// LoadPlannerTodos returns the exploration's persisted planner scratchpad, or
// an empty slice when none has been saved yet.
func (s *ExplorationStore) LoadPlannerTodos() ([]PlannerTodo, error) {
	if s == nil || s.db == nil || s.expID <= 0 {
		return nil, nil
	}
	var raw []byte
	err := s.db.QueryRow(`SELECT items FROM planner_todos WHERE exploration_id=$1`, s.expID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var items []PlannerTodo
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	return items, nil
}

func sanitizePlannerTodos(items []PlannerTodo) []PlannerTodo {
	cleaned := make([]PlannerTodo, 0, len(items))
	for _, it := range items {
		content := strings.TrimSpace(utf8Clean(it.Content))
		if content == "" {
			continue
		}
		status := strings.TrimSpace(it.Status)
		switch status {
		case "pending", "in_progress", "completed":
		default:
			status = "pending"
		}
		cleaned = append(cleaned, PlannerTodo{Content: content, Status: status})
		if len(cleaned) >= maxPlannerTodos {
			break
		}
	}
	return cleaned
}

// SavePlannerTodos atomically replaces the exploration's persisted planner
// scratchpad so serial chains survive control-plane restarts.
func (s *ExplorationStore) SavePlannerTodos(items []PlannerTodo) error {
	if s == nil || s.db == nil || s.expID <= 0 {
		return nil
	}
	raw, err := json.Marshal(sanitizePlannerTodos(items))
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`
INSERT INTO planner_todos (exploration_id, items, updated_at)
VALUES ($1, $2, now())
ON CONFLICT (exploration_id) DO UPDATE
SET items = EXCLUDED.items, updated_at = now()`, s.expID, jsonbClean(raw))
	return err
}

// LoadAgentTodos returns the persisted todo scratchpad for ownerKey
// (e.g. "main:<expID>", "worker:<expID>:<agentID>", or "chat:<convID>").
func (d *DB) LoadAgentTodos(ownerKey string) ([]PlannerTodo, error) {
	ownerKey = strings.TrimSpace(ownerKey)
	if d == nil || ownerKey == "" {
		return nil, nil
	}
	var raw []byte
	err := d.QueryRow(`SELECT items FROM agent_todos WHERE owner_key=$1`, ownerKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var items []PlannerTodo
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	return items, nil
}

// SaveAgentTodos atomically replaces the persisted todo scratchpad for ownerKey.
func (d *DB) SaveAgentTodos(ownerKey string, items []PlannerTodo) error {
	ownerKey = strings.TrimSpace(ownerKey)
	if d == nil || ownerKey == "" {
		return nil
	}
	raw, err := json.Marshal(sanitizePlannerTodos(items))
	if err != nil {
		return err
	}
	_, err = d.Exec(`
INSERT INTO agent_todos (owner_key, items, updated_at)
VALUES ($1, $2, now())
ON CONFLICT (owner_key) DO UPDATE
SET items = EXCLUDED.items, updated_at = now()`, ownerKey, jsonbClean(raw))
	return err
}

// LoadAgentTodos delegates to the underlying DB for exploration-scoped agents.
func (s *ExplorationStore) LoadAgentTodos(ownerKey string) ([]PlannerTodo, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	return s.db.LoadAgentTodos(ownerKey)
}

// SaveAgentTodos delegates to the underlying DB for exploration-scoped agents.
func (s *ExplorationStore) SaveAgentTodos(ownerKey string, items []PlannerTodo) error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.SaveAgentTodos(ownerKey, items)
}
