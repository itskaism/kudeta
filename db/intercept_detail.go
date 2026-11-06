// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"database/sql"
	"encoding/json"
	"time"
)

// InterceptContextEntry is one bounded session event recorded next to a call.
type InterceptContextEntry struct {
	Kind      string `json:"kind"`
	Tool      string `json:"tool,omitempty"`
	ToolUseID string `json:"tool_use_id,omitempty"`
	Text      string `json:"text"`
	IsError   bool   `json:"is_error,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// InterceptAudit is captured when the call is reviewed. Old rows have no audit;
// one is never reconstructed for them.
type InterceptAudit struct {
	RunID            string                  `json:"run_id,omitempty"`
	ToolUseID        string                  `json:"tool_use_id,omitempty"`
	Correlation      string                  `json:"correlation"` // exact | ambiguous | unavailable
	InputDigest      string                  `json:"input_digest"`
	UserMessage      string                  `json:"user_message"`
	UserTruncated    bool                    `json:"user_truncated,omitempty"`
	Context          []InterceptContextEntry `json:"context"`
	ContextTruncated bool                    `json:"context_truncated,omitempty"`
	CapturedAt       time.Time               `json:"captured_at"`
	ModelFallback    bool                    `json:"model_fallback,omitempty"`
	ModelInput       json.RawMessage         `json:"model_input,omitempty"`
	ModelInputDigest string                  `json:"model_input_digest,omitempty"`
	InitialAction    string                  `json:"initial_action"`
	InitialReason    string                  `json:"initial_reason"`
	EffectiveAction  string                  `json:"effective_action,omitempty"`
	DecisionReason   string                  `json:"decision_reason,omitempty"`
	RuleName         string                  `json:"rule_name,omitempty"`
	ConfigDigest     string                  `json:"config_digest,omitempty"`
	ProfileID        int64                   `json:"profile_id,omitempty"`
	ExecutionStatus  string                  `json:"execution_status"`
	Output           string                  `json:"output,omitempty"`
	OutputTruncated  bool                    `json:"output_truncated,omitempty"`
	ExecutionEndedAt *time.Time              `json:"execution_ended_at,omitempty"`
}

// InterceptDetail is an approval row with its stored audit.
type InterceptDetail struct {
	InterceptApprovalRow
	Audit *InterceptAudit `json:"audit"`
}

// GetInterceptDetail returns one approval with its audit, nil when absent.
func (d *DB) GetInterceptDetail(id int64) (*InterceptDetail, error) {
	var detail InterceptDetail
	var raw []byte
	err := d.QueryRow(approvalRowSelectWithAudit+` WHERE ip.id=$1`, id).Scan(
		&detail.ID, &detail.RuleID, &detail.ConversationID, &detail.TaskID,
		&detail.AgentName, &detail.ToolName, &detail.ToolInput, &detail.Status,
		&detail.Reason, &detail.DecidedAt, &detail.CreatedAt,
		&detail.DecisionSource, &detail.ConvTitle, &detail.ConvAgentKey,
		&detail.RuleName, &raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &detail.Audit); err != nil {
			return nil, err
		}
	}
	return &detail, nil
}

// ResolveIntercept settles a pending row exactly once. The audit patch is
// merged in; an allow without an exact call cannot await a result.
func (d *DB) ResolveIntercept(id int64, status, action, reason string) (bool, error) {
	execution := "not_executed"
	if action == "allow" {
		execution = "awaiting_result"
	}
	patch, err := json.Marshal(map[string]any{
		"effective_action": action,
		"decision_reason":  reason,
		"execution_status": execution,
	})
	if err != nil {
		return false, err
	}
	result, err := d.Exec(`
UPDATE intercept_pending
   SET status=$2, decided_at=NOW(),
       audit=CASE WHEN audit IS NULL THEN NULL ELSE audit || $3::jsonb ||
         CASE WHEN $4='allow' AND audit->>'correlation' IS DISTINCT FROM 'exact'
              THEN '{"execution_status":"unknown"}'::jsonb ELSE '{}'::jsonb END END
 WHERE id=$1 AND status='pending'`, id, status, string(patch), action)
	if err != nil {
		return false, err
	}
	updated, err := result.RowsAffected()
	return updated == 1, err
}

// CompleteIntercept records the result of the one exact allowed call. A blocked
// tool result never rewrites a completed execution.
func (d *DB) CompleteIntercept(id int64, runID, toolUseID, status, output string, truncated bool) error {
	patch, err := json.Marshal(map[string]any{
		"execution_status":   status,
		"output":             output,
		"output_truncated":   truncated,
		"execution_ended_at": time.Now().UTC(),
	})
	if err != nil {
		return err
	}
	_, err = d.Exec(`
UPDATE intercept_pending
   SET audit=audit || $4::jsonb
 WHERE id=$1 AND audit->>'run_id'=$2 AND audit->>'tool_use_id'=$3
   AND audit->>'effective_action'='allow'
   AND audit->>'execution_status'='awaiting_result'`,
		id, runID, toolUseID, string(patch))
	return err
}
