// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import "context"

// TaskOutcome* are the production and cost counters of one task. The card is
// the baseline a later harness or lesson change can be measured against.

type TaskOutcomeFindings struct {
	Total         int `json:"total"`
	Confirmed     int `json:"confirmed"`
	Open          int `json:"open"`
	FalsePositive int `json:"false_positive"`
	Duplicate     int `json:"duplicate"`
	Critical      int `json:"critical"`
	High          int `json:"high"`
	Medium        int `json:"medium"`
	Low           int `json:"low"`
}

type TaskOutcomeRetests struct {
	Reproduced   int `json:"reproduced"`
	Fixed        int `json:"fixed"`
	Inconclusive int `json:"inconclusive"`
}

type TaskOutcomeTokens struct {
	InputTokens      int `json:"input_tokens"`
	OutputTokens     int `json:"output_tokens"`
	CacheReadTokens  int `json:"cache_read_tokens"`
	CacheWriteTokens int `json:"cache_write_tokens"`
}

type TaskOutcome struct {
	TaskID      int64               `json:"task_id"`
	Status      string              `json:"status"`
	CategoryID  int64               `json:"category_id"`
	CompanyID   int64               `json:"company_id"`
	Findings    TaskOutcomeFindings `json:"findings"`
	Retests     TaskOutcomeRetests  `json:"retests"`
	Tokens      TaskOutcomeTokens   `json:"tokens"`
	ToolCalls   int                 `json:"tool_calls"`
	SkillMisses int                 `json:"skill_misses"`
	WallSeconds int64               `json:"wall_seconds"`
}

// TaskOutcome returns the card for one live task. sql.ErrNoRows means the task
// is missing or deleted.
func (d *DB) TaskOutcome(ctx context.Context, taskID int64) (TaskOutcome, error) {
	var out TaskOutcome
	err := d.QueryRowContext(ctx, `
SELECT task.id, task.status,
       COALESCE(task.category_id,0), COALESCE(task.company_id,0),
       COALESCE(finding.total,0), COALESCE(finding.confirmed,0), COALESCE(finding.open,0),
       COALESCE(finding.false_positive,0), COALESCE(finding.duplicate,0),
       COALESCE(finding.critical,0), COALESCE(finding.high,0),
       COALESCE(finding.medium,0), COALESCE(finding.low,0),
       COALESCE(retest.reproduced,0), COALESCE(retest.fixed,0), COALESCE(retest.inconclusive,0),
       COALESCE(result.input_tokens,0), COALESCE(result.output_tokens,0),
       COALESCE(result.cache_read_tokens,0), COALESCE(result.cache_write_tokens,0),
       COALESCE(calls.n,0), COALESCE(miss.n,0),
       GREATEST(0, EXTRACT(EPOCH FROM
           (COALESCE(task.completed_at, now()) - COALESCE(task.first_run_at, task.created_at)))::bigint)
FROM tasks task
LEFT JOIN LATERAL (
    SELECT COUNT(*) AS total,
           COUNT(*) FILTER (WHERE status IN ('confirmed','resolved','fixed')) AS confirmed,
           COUNT(*) FILTER (WHERE status IN ('pending','in_progress')) AS open,
           COUNT(*) FILTER (WHERE status='false_positive') AS false_positive,
           COUNT(*) FILTER (WHERE status='duplicate') AS duplicate,
           COUNT(*) FILTER (WHERE status IN ('confirmed','resolved','fixed') AND severity='critical') AS critical,
           COUNT(*) FILTER (WHERE status IN ('confirmed','resolved','fixed') AND severity='high') AS high,
           COUNT(*) FILTER (WHERE status IN ('confirmed','resolved','fixed') AND severity='medium') AS medium,
           COUNT(*) FILTER (WHERE status IN ('confirmed','resolved','fixed') AND severity='low') AS low
    FROM findings WHERE task_id=task.id
) finding ON true
LEFT JOIN LATERAL (
    SELECT COUNT(*) FILTER (WHERE retest.verdict='reproduced') AS reproduced,
           COUNT(*) FILTER (WHERE retest.verdict='fixed') AS fixed,
           COUNT(*) FILTER (WHERE retest.verdict='inconclusive') AS inconclusive
    FROM finding_retests retest
    JOIN findings source ON source.id=retest.finding_id
    WHERE source.task_id=task.id
) retest ON true
LEFT JOIN LATERAL (
    SELECT SUM(input_tokens) AS input_tokens, SUM(output_tokens) AS output_tokens,
           SUM(cache_read_tokens) AS cache_read_tokens, SUM(cache_write_tokens) AS cache_write_tokens
    FROM activity WHERE exploration_id=task.exploration_id AND kind='result'
) result ON true
LEFT JOIN LATERAL (
    SELECT COUNT(*) AS n FROM tool_usage WHERE task_id=task.id
) calls ON true
LEFT JOIN LATERAL (
    SELECT COUNT(*) AS n FROM skill_usage WHERE task_id=task.id AND NOT found
) miss ON true
WHERE task.id=$1 AND task.deleted_at IS NULL`, taskID).Scan(
		&out.TaskID, &out.Status, &out.CategoryID, &out.CompanyID,
		&out.Findings.Total, &out.Findings.Confirmed, &out.Findings.Open,
		&out.Findings.FalsePositive, &out.Findings.Duplicate,
		&out.Findings.Critical, &out.Findings.High, &out.Findings.Medium, &out.Findings.Low,
		&out.Retests.Reproduced, &out.Retests.Fixed, &out.Retests.Inconclusive,
		&out.Tokens.InputTokens, &out.Tokens.OutputTokens,
		&out.Tokens.CacheReadTokens, &out.Tokens.CacheWriteTokens,
		&out.ToolCalls, &out.SkillMisses, &out.WallSeconds)
	return out, err
}
