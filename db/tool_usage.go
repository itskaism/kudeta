// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"context"
	"fmt"
	"strings"
)

// ToolUsage records one catalog invocation by attribution dimension only.
type ToolUsage struct {
	ToolKey       string `json:"tool_key"`
	AgentKey      string `json:"agent_key"`
	TaskID        int64  `json:"task_id"`
	ExplorationID int64  `json:"exploration_id"`
	IntentID      int64  `json:"intent_id"`
	SessionID     string `json:"session_id"`
}

// InsertToolUsage appends a ledger row; empty strings and zero ids become NULL.
func (d *DB) InsertToolUsage(u *ToolUsage) error {
	_, err := d.Exec(`INSERT INTO tool_usage(tool_key, agent_key, task_id, exploration_id, intent_id, session_id)
VALUES ($1, NULLIF($2,''), $3, $4, $5, NULLIF($6,''))`,
		u.ToolKey, u.AgentKey, nullIfZero(u.TaskID), nullIfZero(u.ExplorationID),
		nullIfZero(u.IntentID), u.SessionID)
	return err
}

// InsertToolUsageBatch appends multiple ledger rows in one multi-row INSERT.
func (d *DB) InsertToolUsageBatch(ctx context.Context, rows []*ToolUsage) error {
	if len(rows) == 0 {
		return nil
	}
	var sb strings.Builder
	sb.WriteString(`INSERT INTO tool_usage(tool_key, agent_key, task_id, exploration_id, intent_id, session_id) VALUES `)
	args := make([]any, 0, len(rows)*6)
	for i, u := range rows {
		if i > 0 {
			sb.WriteByte(',')
		}
		base := i*6 + 1
		fmt.Fprintf(&sb, "($%d,NULLIF($%d,''),$%d,$%d,$%d,NULLIF($%d,''))", base, base+1, base+2, base+3, base+4, base+5)
		args = append(args, u.ToolKey, u.AgentKey, nullIfZero(u.TaskID), nullIfZero(u.ExplorationID), nullIfZero(u.IntentID), u.SessionID)
	}
	_, err := d.ExecContext(ctx, sb.String(), args...)
	return err
}

// ToolUsageCounts totals calls per tool, including archived task aggregates.
func (d *DB) ToolUsageCounts() (map[string]int, error) {
	rows, err := d.Query(`SELECT tool_key, COUNT(*) FROM tool_usage GROUP BY tool_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var key string
		var calls int
		if err := rows.Scan(&key, &calls); err != nil {
			return nil, err
		}
		out[key] = calls
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	archived, err := d.archivedTaskAggregates()
	if err != nil {
		return nil, err
	}
	for _, a := range archived {
		for key, calls := range a.Tools {
			out[key] += calls
		}
	}
	return out, nil
}
