// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"database/sql"
	"encoding/json"
	"time"
)

// AgentTrigger is one trigger attached to a custom agent. The six conditions
// are independent; ToolNames scopes the tool-call condition.
type AgentTrigger struct {
	ID                 int64      `json:"id"`
	AgentKey           string     `json:"agent_key"`
	Enabled            bool       `json:"enabled"`
	IntervalSec        int        `json:"interval_sec"`
	OnFinding          bool       `json:"on_finding"`
	OnGoalMet          bool       `json:"on_goal_met"`
	OnTaskTimeout      bool       `json:"on_task_timeout"`
	OnToolCall         bool       `json:"on_tool_call"`
	OnTaskCreate       bool       `json:"on_task_create"`
	IntervalMessage    string     `json:"interval_message"`
	FindingMessage     string     `json:"finding_message"`
	GoalMessage        string     `json:"goal_message"`
	TaskTimeoutMessage string     `json:"task_timeout_message"`
	ToolCallMessage    string     `json:"tool_call_message"`
	TaskCreateMessage  string     `json:"task_create_message"`
	ToolNames          []string   `json:"tool_names"`
	LastFire           *time.Time `json:"last_fire,omitempty"`
}

const triggerCols = `id, agent_key, enabled, interval_sec, on_finding, on_goal_met,
on_task_timeout, on_tool_call, on_task_create, interval_message, finding_message,
goal_message, task_timeout_message, tool_call_message, task_create_message,
tool_names, last_fire`

// marshalToolNames stores an empty list as "" rather than "null"/"[]".
func marshalToolNames(names []string) string {
	if len(names) == 0 {
		return ""
	}
	b, err := json.Marshal(names)
	if err != nil {
		return ""
	}
	return string(b)
}

func scanTrigger(row interface{ Scan(...any) error }) (*AgentTrigger, error) {
	var trigger AgentTrigger
	var lastFire sql.NullTime
	var toolNames string
	if err := row.Scan(&trigger.ID, &trigger.AgentKey, &trigger.Enabled, &trigger.IntervalSec,
		&trigger.OnFinding, &trigger.OnGoalMet, &trigger.OnTaskTimeout, &trigger.OnToolCall,
		&trigger.OnTaskCreate, &trigger.IntervalMessage, &trigger.FindingMessage,
		&trigger.GoalMessage, &trigger.TaskTimeoutMessage, &trigger.ToolCallMessage,
		&trigger.TaskCreateMessage, &toolNames, &lastFire); err != nil {
		return nil, err
	}
	trigger.ToolNames = []string{}
	if toolNames != "" {
		_ = json.Unmarshal([]byte(toolNames), &trigger.ToolNames)
	}
	if lastFire.Valid {
		trigger.LastFire = &lastFire.Time
	}
	return &trigger, nil
}

// CreateTrigger inserts a trigger and returns the stored row.
func (d *DB) CreateTrigger(trigger *AgentTrigger) (*AgentTrigger, error) {
	return scanTrigger(d.QueryRow(`
INSERT INTO agent_triggers(agent_key, enabled, interval_sec, on_finding, on_goal_met,
on_task_timeout, on_tool_call, on_task_create, interval_message, finding_message,
goal_message, task_timeout_message, tool_call_message, task_create_message, tool_names)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15) RETURNING `+triggerCols,
		trigger.AgentKey, trigger.Enabled, trigger.IntervalSec, trigger.OnFinding,
		trigger.OnGoalMet, trigger.OnTaskTimeout, trigger.OnToolCall, trigger.OnTaskCreate,
		trigger.IntervalMessage, trigger.FindingMessage, trigger.GoalMessage,
		trigger.TaskTimeoutMessage, trigger.ToolCallMessage, trigger.TaskCreateMessage,
		marshalToolNames(trigger.ToolNames)))
}

// UpdateTrigger rewrites every field except last_fire.
func (d *DB) UpdateTrigger(trigger *AgentTrigger) error {
	_, err := d.Exec(`UPDATE agent_triggers SET enabled=$2, interval_sec=$3,
on_finding=$4, on_goal_met=$5, on_task_timeout=$6, on_tool_call=$7, on_task_create=$8,
interval_message=$9, finding_message=$10, goal_message=$11, task_timeout_message=$12,
tool_call_message=$13, task_create_message=$14, tool_names=$15 WHERE id=$1`,
		trigger.ID, trigger.Enabled, trigger.IntervalSec, trigger.OnFinding,
		trigger.OnGoalMet, trigger.OnTaskTimeout, trigger.OnToolCall, trigger.OnTaskCreate,
		trigger.IntervalMessage, trigger.FindingMessage, trigger.GoalMessage,
		trigger.TaskTimeoutMessage, trigger.ToolCallMessage, trigger.TaskCreateMessage,
		marshalToolNames(trigger.ToolNames))
	return err
}

// DeleteTrigger removes one trigger.
func (d *DB) DeleteTrigger(id int64) error {
	_, err := d.Exec(`DELETE FROM agent_triggers WHERE id=$1`, id)
	return err
}

// ListTriggersFor returns one agent's triggers in id order.
func (d *DB) ListTriggersFor(agentKey string) ([]*AgentTrigger, error) {
	return d.queryTriggers(`SELECT `+triggerCols+` FROM agent_triggers
WHERE agent_key=$1 ORDER BY id`, agentKey)
}

// ListEnabledTriggers returns enabled triggers in id order for the scheduler.
func (d *DB) ListEnabledTriggers() ([]*AgentTrigger, error) {
	return d.queryTriggers(`SELECT ` + triggerCols + ` FROM agent_triggers WHERE enabled ORDER BY id`)
}

func (d *DB) queryTriggers(query string, args ...any) ([]*AgentTrigger, error) {
	rows, err := d.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*AgentTrigger{}
	for rows.Next() {
		trigger, err := scanTrigger(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, trigger)
	}
	return out, rows.Err()
}

// TouchTriggerFire stamps now() on an interval trigger.
func (d *DB) TouchTriggerFire(id int64) error {
	_, err := d.Exec(`UPDATE agent_triggers SET last_fire=now() WHERE id=$1`, id)
	return err
}

// DeleteTriggersForAgent removes all triggers of an agent.
func (d *DB) DeleteTriggersForAgent(agentKey string) error {
	_, err := d.Exec(`DELETE FROM agent_triggers WHERE agent_key=$1`, agentKey)
	return err
}

// GetSchedState returns a scheduler watermark, or "" when missing.
func (d *DB) GetSchedState(key string) (string, error) {
	var value string
	err := d.QueryRow(`SELECT value FROM scheduler_state WHERE key=$1`, key).Scan(&value)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return value, err
}

// SetSchedState upserts a scheduler watermark.
func (d *DB) SetSchedState(key, value string) error {
	_, err := d.Exec(`INSERT INTO scheduler_state(key,value) VALUES ($1,$2)
ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value`, key, value)
	return err
}

// TaskEvent is one cross-task scheduler event.
type TaskEvent struct {
	NodeID     int64  `json:"node_id"`
	TaskID     int64  `json:"task_id"`
	TaskDesc   string `json:"task_description"`
	TaskGoal   string `json:"task_goal"`
	Summary    string `json:"summary"`
	VulnClass  string `json:"vulnclass"`
	Severity   string `json:"severity"`
	Tool       string `json:"tool"`
	ToolInput  string `json:"tool_input"`
	ToolOutput string `json:"tool_output"`
	ToolIsErr  bool   `json:"tool_is_err"`
}

// NewFindingsSince returns findings above the watermark for live tasks.
func (d *DB) NewFindingsSince(lastID int64) ([]TaskEvent, error) {
	rows, err := d.Query(`SELECT n.id, t.id, t.description, t.goal, n.payload
FROM exploration_nodes n JOIN tasks t ON t.exploration_id = n.exploration_id
WHERE n.kind='finding' AND n.id > $1 AND t.deleted_at IS NULL ORDER BY n.id`, lastID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskEvent{}
	for rows.Next() {
		var event TaskEvent
		var payload []byte
		if err := rows.Scan(&event.NodeID, &event.TaskID, &event.TaskDesc, &event.TaskGoal,
			&payload); err != nil {
			return nil, err
		}
		var fields struct{ Summary, Vulnclass, Severity string }
		_ = json.Unmarshal(payload, &fields)
		event.Summary, event.VulnClass, event.Severity = fields.Summary, fields.Vulnclass, fields.Severity
		out = append(out, event)
	}
	return out, rows.Err()
}

func (d *DB) taskEventsAbove(query string, lastID int64) ([]TaskEvent, error) {
	rows, err := d.Query(query, lastID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskEvent{}
	for rows.Next() {
		var event TaskEvent
		if err := rows.Scan(&event.NodeID, &event.TaskDesc, &event.TaskGoal); err != nil {
			return nil, err
		}
		event.TaskID = event.NodeID
		event.Summary = event.TaskGoal
		out = append(out, event)
	}
	return out, rows.Err()
}

// TimedOutTasksSince returns timeout tasks above the watermark.
func (d *DB) TimedOutTasksSince(lastID int64) ([]TaskEvent, error) {
	return d.taskEventsAbove(`SELECT id, description, goal FROM tasks
WHERE status='timeout' AND deleted_at IS NULL AND id > $1 ORDER BY id`, lastID)
}

// NewTasksSince returns live tasks above the watermark.
func (d *DB) NewTasksSince(lastID int64) ([]TaskEvent, error) {
	return d.taskEventsAbove(`SELECT id, description, goal FROM tasks
WHERE deleted_at IS NULL AND id > $1 ORDER BY id`, lastID)
}

// NewToolCallsSince returns completed tool calls above the watermark with their
// input from the paired tool_use row.
func (d *DB) NewToolCallsSince(lastID int64) ([]TaskEvent, error) {
	rows, err := d.Query(`SELECT r.id, t.id, t.description, t.goal, r.tool,
COALESCE(u.detail,''), COALESCE(r.detail,''), r.is_error
FROM activity r
JOIN tasks t ON t.exploration_id = r.exploration_id
LEFT JOIN activity u ON u.exploration_id = r.exploration_id
  AND u.tool_use_id = r.tool_use_id AND u.kind='tool_use'
WHERE r.kind='tool_result' AND r.id > $1 AND r.tool <> '' AND t.deleted_at IS NULL
ORDER BY r.id`, lastID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskEvent{}
	for rows.Next() {
		var event TaskEvent
		if err := rows.Scan(&event.NodeID, &event.TaskID, &event.TaskDesc, &event.TaskGoal,
			&event.Tool, &event.ToolInput, &event.ToolOutput, &event.ToolIsErr); err != nil {
			return nil, err
		}
		out = append(out, event)
	}
	return out, rows.Err()
}

// MetGoals returns every met goal of a live task.
func (d *DB) MetGoals() ([]TaskEvent, error) {
	rows, err := d.Query(`SELECT n.id, t.id, t.description, t.goal, n.payload
FROM exploration_nodes n JOIN tasks t ON t.exploration_id = n.exploration_id
WHERE n.kind='goal' AND n.state='met' AND t.deleted_at IS NULL ORDER BY n.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskEvent{}
	for rows.Next() {
		var event TaskEvent
		var payload []byte
		if err := rows.Scan(&event.NodeID, &event.TaskID, &event.TaskDesc, &event.TaskGoal,
			&payload); err != nil {
			return nil, err
		}
		var fields struct{ Text, Summary string }
		_ = json.Unmarshal(payload, &fields)
		if fields.Text != "" {
			event.Summary = fields.Text
		} else {
			event.Summary = fields.Summary
		}
		out = append(out, event)
	}
	return out, rows.Err()
}
