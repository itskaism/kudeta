// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"errors"
	"fmt"
	"strconv"
)

var ErrInterceptTaskDeleted = errors.New("task has been deleted or archived")

var ErrInterceptSessionDeleted = errors.New("the corresponding session or execution record has been deleted or does not exist")

var ErrInterceptExecutionUnavailable = errors.New("no uniquely relatable original tool call found; the record may have been deleted, or a legacy approval did not store the correlation ID")

// InterceptExecution is the original call (and paired result) behind an
// approval, located in the recorded activity stream.
type InterceptExecution struct {
	ConversationID *int64     `json:"conversation_id,omitempty"`
	TaskID         *string    `json:"task_id,omitempty"`
	Session        string     `json:"session"`
	Seq            int64      `json:"seq"`
	Items          []Activity `json:"-"`
}

const conversationExecutionQuery = `
SELECT id, NULL::bigint, COALESCE(worker,''), kind, COALESCE(tool,''),
       tool_use_id, is_error, COALESCE(summary,''), created_at, NULL::integer
  FROM conversation_activities WHERE conversation_id=$1`

const taskExecutionQuery = `
SELECT id, node_id, COALESCE(worker,''), kind, COALESCE(tool,''),
       tool_use_id, is_error, COALESCE(summary,''), created_at, main_seg
  FROM activity
 WHERE exploration_id=(SELECT exploration_id FROM tasks
                        WHERE id=$1 AND archived_at IS NULL AND deleted_at IS NULL)`

// GetInterceptExecution navigates from an approval to its recorded call. Only
// an exact correlation with exactly one matching call is navigable.
func (d *DB) GetInterceptExecution(id int64) (*InterceptExecution, error) {
	approval, err := d.GetInterceptDetail(id)
	if err != nil || approval == nil {
		return nil, err
	}
	audit := approval.Audit
	if audit == nil || audit.Correlation != "exact" || audit.ToolUseID == "" {
		return nil, ErrInterceptExecutionUnavailable
	}

	var query string
	var scope any
	switch {
	case approval.ConversationID != nil:
		scope = *approval.ConversationID
		query = conversationExecutionQuery
	case approval.TaskID != nil:
		taskID, err := strconv.ParseInt(*approval.TaskID, 10, 64)
		if err != nil || taskID <= 0 {
			return nil, ErrInterceptExecutionUnavailable
		}
		var live bool
		if err := d.QueryRow(`SELECT EXISTS(SELECT 1 FROM tasks
			WHERE id=$1 AND archived_at IS NULL AND deleted_at IS NULL)`, taskID).Scan(&live); err != nil {
			return nil, err
		}
		if !live {
			return nil, ErrInterceptTaskDeleted
		}
		scope = taskID
		query = taskExecutionQuery
	default:
		return nil, ErrInterceptExecutionUnavailable
	}

	// Three matches are enough to detect a duplicated tool-use id.
	rows, err := d.Query(query+` AND tool_use_id=$2 AND kind IN ('tool_use','tool_result')
		ORDER BY id LIMIT 3`, scope, audit.ToolUseID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	execution := &InterceptExecution{ConversationID: approval.ConversationID, TaskID: approval.TaskID}
	for rows.Next() {
		var item Activity
		if err := rows.Scan(&item.ID, &item.NodeID, &item.Worker, &item.Kind,
			&item.Tool, &item.ToolUseID, &item.IsError, &item.Summary,
			&item.CreatedAt, &item.MainSeg); err != nil {
			return nil, err
		}
		execution.Items = append(execution.Items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	switch len(execution.Items) {
	case 0:
		return nil, ErrInterceptSessionDeleted
	case 1, 2:
	default:
		return nil, ErrInterceptExecutionUnavailable
	}
	call := execution.Items[0]
	if call.Kind != "tool_use" || call.Tool != approval.ToolName {
		return nil, ErrInterceptExecutionUnavailable
	}
	if len(execution.Items) == 2 {
		result := execution.Items[1]
		if result.Kind != "tool_result" ||
			result.Worker != call.Worker ||
			(result.Tool != "" && result.Tool != call.Tool) ||
			!sameOptionalInt64(call.NodeID, result.NodeID) ||
			!sameMainSegment(call.MainSeg, result.MainSeg) {
			return nil, ErrInterceptExecutionUnavailable
		}
	}
	execution.Seq = call.ID
	if approval.ConversationID == nil {
		switch {
		case call.Worker == "mainagent":
			segment := 0
			if call.MainSeg != nil {
				segment = *call.MainSeg
			}
			execution.Session = fmt.Sprintf("main:%d", segment)
		case call.Worker == "planner":
			execution.Session = "plan"
		case call.NodeID != nil:
			execution.Session = fmt.Sprintf("intent:%d", *call.NodeID)
		default:
			return nil, ErrInterceptExecutionUnavailable
		}
	}
	return execution, nil
}

func sameOptionalInt64(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func sameMainSegment(a, b *int) bool {
	left, right := 0, 0
	if a != nil {
		left = *a
	}
	if b != nil {
		right = *b
	}
	return left == right
}
