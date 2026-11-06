// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// InterceptRule is one tool-call interception rule.
type InterceptRule struct {
	ID             int64     `json:"id"`
	Name           string    `json:"name"`
	Enabled        bool      `json:"enabled"`
	Priority       int       `json:"priority"`
	MatchTarget    string    `json:"match_target"`
	MatchType      string    `json:"match_type"`
	Pattern        string    `json:"pattern"`
	Action         string    `json:"action"`
	Message        string    `json:"message"`
	TimeoutEnabled bool      `json:"timeout_enabled"`
	TimeoutSeconds int       `json:"timeout_seconds"`
	TimeoutAction  string    `json:"timeout_action"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// InterceptPending is one approval request. rule_id, conversation_id and
// task_id are NULL when absent; task_id is text because archived rows may carry
// non-numeric labels.
type InterceptPending struct {
	ID             int64           `json:"id"`
	RuleID         *int64          `json:"rule_id"`
	ConversationID *int64          `json:"conversation_id"`
	TaskID         *string         `json:"task_id"`
	AgentName      string          `json:"agent_name"`
	ToolName       string          `json:"tool_name"`
	ToolInput      json.RawMessage `json:"tool_input"`
	Status         string          `json:"status"`
	DecisionSource string          `json:"decision_source"`
	Reason         string          `json:"reason"`
	DecidedAt      *time.Time      `json:"decided_at"`
	CreatedAt      time.Time       `json:"created_at"`
}

const interceptRuleCols = `id, name, enabled, priority, match_target, match_type, pattern,
	action, message, timeout_enabled, timeout_seconds, timeout_action, created_at, updated_at`

func scanInterceptRule(row ruleScanner) (InterceptRule, error) {
	var rule InterceptRule
	err := row.Scan(&rule.ID, &rule.Name, &rule.Enabled, &rule.Priority,
		&rule.MatchTarget, &rule.MatchType, &rule.Pattern, &rule.Action,
		&rule.Message, &rule.TimeoutEnabled, &rule.TimeoutSeconds,
		&rule.TimeoutAction, &rule.CreatedAt, &rule.UpdatedAt)
	return rule, err
}

// ListInterceptRules returns all rules highest priority first.
func (d *DB) ListInterceptRules() ([]InterceptRule, error) {
	rows, err := d.Query(`SELECT ` + interceptRuleCols + ` FROM intercept_rules ORDER BY priority DESC, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []InterceptRule
	for rows.Next() {
		rule, err := scanInterceptRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rule)
	}
	return out, rows.Err()
}

// CreateInterceptRule inserts a rule.
func (d *DB) CreateInterceptRule(name, matchTarget, matchType, pattern, action, message string, priority int, enabled, timeoutEnabled bool, timeoutSeconds int, timeoutAction string) (InterceptRule, error) {
	return scanInterceptRule(d.QueryRow(`
INSERT INTO intercept_rules(name, enabled, priority, match_target, match_type, pattern, action, message, timeout_enabled, timeout_seconds, timeout_action)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
RETURNING `+interceptRuleCols,
		name, enabled, priority, matchTarget, matchType, pattern, action, message,
		timeoutEnabled, timeoutSeconds, timeoutAction))
}

// UpdateInterceptRule replaces every editable field of a rule.
func (d *DB) UpdateInterceptRule(id int64, name, matchTarget, matchType, pattern, action, message string, priority int, enabled, timeoutEnabled bool, timeoutSeconds int, timeoutAction string) (InterceptRule, error) {
	return scanInterceptRule(d.QueryRow(`
UPDATE intercept_rules
   SET name=$2, enabled=$3, priority=$4, match_target=$5,
       match_type=$6, pattern=$7, action=$8, message=$9,
       timeout_enabled=$10, timeout_seconds=$11, timeout_action=$12
 WHERE id=$1
RETURNING `+interceptRuleCols,
		id, name, enabled, priority, matchTarget, matchType, pattern, action,
		message, timeoutEnabled, timeoutSeconds, timeoutAction))
}

// DeleteInterceptRule removes a rule.
func (d *DB) DeleteInterceptRule(id int64) error {
	_, err := d.Exec(`DELETE FROM intercept_rules WHERE id=$1`, id)
	return err
}

// ToggleInterceptRule sets a rule's enabled flag.
func (d *DB) ToggleInterceptRule(id int64, enabled bool) error {
	_, err := d.Exec(`UPDATE intercept_rules SET enabled=$2 WHERE id=$1`, id, enabled)
	return err
}

// decidedSource classifies where a stored decision came from.
func decidedSource(ruleID int64, reason string) string {
	switch {
	case ruleID != 0:
		return "rule"
	case strings.HasPrefix(strings.ToLower(reason), "[model]"):
		return "model"
	default:
		return "unknown"
	}
}

func nullableID(id int64) *int64 {
	if id == 0 {
		return nil
	}
	return &id
}

func nullableText(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func pendingInput(input []byte) json.RawMessage {
	if len(input) == 0 {
		return json.RawMessage("{}")
	}
	return json.RawMessage(input)
}

func firstAudit(audits []*InterceptAudit) any {
	if len(audits) == 0 || audits[0] == nil {
		return nil
	}
	raw, err := json.Marshal(audits[0])
	if err != nil {
		return nil
	}
	return raw
}

// CreateInterceptPending inserts a pending approval and returns its id.
func (d *DB) CreateInterceptPending(ruleID, convID int64, taskID, agentName, toolName string, input []byte, reason string, audits ...*InterceptAudit) (int64, error) {
	var id int64
	err := d.QueryRow(`
INSERT INTO intercept_pending(rule_id, conversation_id, task_id, agent_name, tool_name, tool_input, reason, decision_source, audit)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING id`,
		nullableID(ruleID), nullableID(convID), nullableText(taskID), agentName,
		toolName, pendingInput(input), reason, decidedSource(ruleID, reason),
		firstAudit(audits)).Scan(&id)
	return id, err
}

// CreateDecidedIntercept inserts an approval that is already settled.
func (d *DB) CreateDecidedIntercept(ruleID, convID int64, taskID, agentName, toolName string, input []byte, status, reason string, audits ...*InterceptAudit) (int64, error) {
	var id int64
	err := d.QueryRow(`
INSERT INTO intercept_pending(rule_id, conversation_id, task_id, agent_name, tool_name, tool_input, status, reason, decided_at, decision_source, audit)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NOW(), $9, $10) RETURNING id`,
		nullableID(ruleID), nullableID(convID), nullableText(taskID), agentName,
		toolName, pendingInput(input), status, reason, decidedSource(ruleID, reason),
		firstAudit(audits)).Scan(&id)
	return id, err
}

// DecideInterceptPending sets a row's status and decision time.
func (d *DB) DecideInterceptPending(id int64, status string) error {
	_, err := d.Exec(`UPDATE intercept_pending SET status=$2, decided_at=NOW() WHERE id=$1`, id, status)
	return err
}

const interceptPendingCols = `id, rule_id, conversation_id, task_id, agent_name, tool_name,
	tool_input, status, reason, decided_at, created_at, decision_source`

func scanInterceptPending(row ruleScanner, pending *InterceptPending) error {
	return row.Scan(&pending.ID, &pending.RuleID, &pending.ConversationID,
		&pending.TaskID, &pending.AgentName, &pending.ToolName, &pending.ToolInput,
		&pending.Status, &pending.Reason, &pending.DecidedAt, &pending.CreatedAt,
		&pending.DecisionSource)
}

// ListPendingIntercepts returns unresolved approvals newest first.
func (d *DB) ListPendingIntercepts() ([]InterceptPending, error) {
	rows, err := d.Query(`SELECT ` + interceptPendingCols +
		` FROM intercept_pending WHERE status='pending' ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []InterceptPending
	for rows.Next() {
		var pending InterceptPending
		if err := scanInterceptPending(rows, &pending); err != nil {
			return nil, err
		}
		out = append(out, pending)
	}
	return out, rows.Err()
}

// GetInterceptPending returns one approval, nil when absent.
func (d *DB) GetInterceptPending(id int64) (*InterceptPending, error) {
	var pending InterceptPending
	err := scanInterceptPending(d.QueryRow(`SELECT `+interceptPendingCols+
		` FROM intercept_pending WHERE id=$1`, id), &pending)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return &pending, err
}

// InterceptApprovalRow is an approval joined with its conversation and rule.
type InterceptApprovalRow struct {
	InterceptPending
	ConvTitle    string `json:"conv_title"`
	ConvAgentKey string `json:"conv_agent_key"`
	RuleName     string `json:"rule_name"`
}

func scanInterceptApprovalRow(row ruleScanner, approval *InterceptApprovalRow) error {
	return row.Scan(&approval.ID, &approval.RuleID, &approval.ConversationID,
		&approval.TaskID, &approval.AgentName, &approval.ToolName,
		&approval.ToolInput, &approval.Status, &approval.Reason,
		&approval.DecidedAt, &approval.CreatedAt, &approval.DecisionSource,
		&approval.ConvTitle, &approval.ConvAgentKey, &approval.RuleName)
}

// Rows stored before decision_source existed derive it on read.
const approvalDecisionSource = `COALESCE(NULLIF(ip.decision_source,''), CASE
	WHEN ip.rule_id IS NOT NULL THEN 'rule'
	WHEN lower(ip.reason) LIKE '[model]%' THEN 'model' ELSE 'unknown' END)`

const approvalRowColumns = `ip.id, ip.rule_id, ip.conversation_id, ip.task_id,
	ip.agent_name, ip.tool_name, ip.tool_input, ip.status, ip.reason,
	ip.decided_at, ip.created_at, ` + approvalDecisionSource + `,
	COALESCE(c.title,'') AS conv_title,
	COALESCE(c.agent_key,'') AS conv_agent_key,
	COALESCE(ir.name,'') AS rule_name`

const approvalRowJoins = `
FROM intercept_pending ip
LEFT JOIN conversations c ON c.id = ip.conversation_id
LEFT JOIN intercept_rules ir ON ir.id = ip.rule_id`

const approvalRowSelect = `SELECT ` + approvalRowColumns + approvalRowJoins
const approvalRowSelectWithAudit = `SELECT ` + approvalRowColumns + `, ip.audit` + approvalRowJoins

func scanApprovalRows(rows *sql.Rows) ([]InterceptApprovalRow, error) {
	defer rows.Close()
	out := []InterceptApprovalRow{}
	for rows.Next() {
		var approval InterceptApprovalRow
		if err := scanInterceptApprovalRow(rows, &approval); err != nil {
			return nil, err
		}
		out = append(out, approval)
	}
	return out, rows.Err()
}

// ListAllIntercepts returns up to limit approvals, newest first.
func (d *DB) ListAllIntercepts(limit int) ([]InterceptApprovalRow, error) {
	rows, err := d.Query(approvalRowSelect+` ORDER BY ip.created_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return scanApprovalRows(rows)
}

// InterceptApprovalFilter narrows an approval listing. Empty fields match all.
type InterceptApprovalFilter struct {
	Status         string
	DecisionSource string
}

// ListTaskIntercepts returns every approval for one task id, newest first.
func (d *DB) ListTaskIntercepts(taskID string) ([]InterceptApprovalRow, error) {
	rows, err := d.Query(approvalRowSelect+` WHERE ip.task_id=$1 ORDER BY ip.created_at DESC`, taskID)
	if err != nil {
		return nil, err
	}
	return scanApprovalRows(rows)
}

// ListAllInterceptsPage returns one 1-based page and the matching total.
func (d *DB) ListAllInterceptsPage(page, size int, filter InterceptApprovalFilter) ([]InterceptApprovalRow, int, error) {
	return d.listInterceptsPage("", page, size, filter)
}

// ListTaskInterceptsPage is the paged variant of ListTaskIntercepts.
func (d *DB) ListTaskInterceptsPage(taskID string, page, size int, filter InterceptApprovalFilter) ([]InterceptApprovalRow, int, error) {
	return d.listInterceptsPage(taskID, page, size, filter)
}

func (d *DB) listInterceptsPage(taskID string, page, size int, filter InterceptApprovalFilter) ([]InterceptApprovalRow, int, error) {
	page = max(page, 1)
	if size <= 0 {
		size = 20
	}
	if size > 100 {
		size = 100
	}

	var conditions []string
	var args []any
	addCondition := func(column, value string) {
		if value == "" {
			return
		}
		args = append(args, value)
		conditions = append(conditions, fmt.Sprintf("%s=$%d", column, len(args)))
	}
	addCondition("ip.task_id", taskID)
	addCondition("ip.status", filter.Status)
	addCondition(approvalDecisionSource, filter.DecisionSource)
	where := ""
	if len(conditions) > 0 {
		where = " WHERE " + strings.Join(conditions, " AND ")
	}

	var total int
	if err := d.QueryRow("SELECT COUNT(*) FROM intercept_pending ip"+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	args = append(args, size, (page-1)*size)
	rows, err := d.Query(approvalRowSelect+where+
		fmt.Sprintf(" ORDER BY ip.created_at DESC, ip.id DESC LIMIT $%d OFFSET $%d", len(args)-1, len(args)),
		args...)
	if err != nil {
		return nil, 0, err
	}
	items, err := scanApprovalRows(rows)
	if err != nil {
		return nil, 0, err
	}
	return items, total, nil
}
