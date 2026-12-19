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

// SavePlannerTodos atomically replaces the exploration's persisted planner
// scratchpad so serial chains survive control-plane restarts.
func (s *ExplorationStore) SavePlannerTodos(items []PlannerTodo) error {
	if s == nil || s.db == nil || s.expID <= 0 {
		return nil
	}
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
	raw, err := json.Marshal(cleaned)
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
