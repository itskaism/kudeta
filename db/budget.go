// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"time"
)

// TaskBudget configures optional cost (USD) and total-token ceilings for one
// exploration. Zero values disable that cap.
type TaskBudget struct {
	ExplorationID  int64     `json:"exploration_id"`
	MaxCostUSD     float64   `json:"max_cost_usd"`
	MaxTotalTokens int64     `json:"max_total_tokens"`
	UpdatedAt      time.Time `json:"updated_at,omitempty"`
}

// TaskBudgetUsage captures live aggregated token spend, USD cost computed from
// the linked profile's pricing rates, prompt-cache hit rate, and ceiling state.
type TaskBudgetUsage struct {
	ExplorationID    int64   `json:"exploration_id"`
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	TotalTokens      int64   `json:"total_tokens"`
	SpendUSD         float64 `json:"spend_usd"`
	CacheHitRate     float64 `json:"cache_hit_rate"`
	MaxCostUSD       float64 `json:"max_cost_usd"`
	MaxTotalTokens   int64   `json:"max_total_tokens"`
	CostExceeded     bool    `json:"cost_exceeded"`
	TokensExceeded   bool    `json:"tokens_exceeded"`
	Exceeded         bool    `json:"exceeded"`
	ProfileID        int64   `json:"profile_id,omitempty"`
	ProfileName      string  `json:"profile_name,omitempty"`
}

// GetTaskBudget returns the persisted budget ceiling for explorationID, or a
// zero-valued TaskBudget (no ceiling) when none has been configured.
func (d *DB) GetTaskBudget(ctx context.Context, explorationID int64) (*TaskBudget, error) {
	if explorationID <= 0 {
		return nil, errors.New("exploration_id is required")
	}
	b := &TaskBudget{ExplorationID: explorationID}
	err := d.QueryRowContext(ctx, `
SELECT max_cost_usd, max_total_tokens, updated_at
FROM task_budgets
WHERE exploration_id = $1`, explorationID).Scan(&b.MaxCostUSD, &b.MaxTotalTokens, &b.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return b, nil
	}
	if err != nil {
		return nil, err
	}
	return b, nil
}

// UpsertTaskBudget persists the USD and token ceilings for b.ExplorationID.
func (d *DB) UpsertTaskBudget(ctx context.Context, b TaskBudget) (*TaskBudget, error) {
	if b.ExplorationID <= 0 {
		return nil, errors.New("exploration_id is required")
	}
	if math.IsNaN(b.MaxCostUSD) || math.IsInf(b.MaxCostUSD, 0) || b.MaxCostUSD < 0 {
		return nil, errors.New("max_cost_usd must be a finite number >= 0")
	}
	if b.MaxTotalTokens < 0 {
		return nil, errors.New("max_total_tokens must be >= 0")
	}
	out := &TaskBudget{}
	err := d.QueryRowContext(ctx, `
INSERT INTO task_budgets(exploration_id, max_cost_usd, max_total_tokens, updated_at)
VALUES ($1, $2, $3, now())
ON CONFLICT (exploration_id) DO UPDATE SET
  max_cost_usd     = EXCLUDED.max_cost_usd,
  max_total_tokens = EXCLUDED.max_total_tokens,
  updated_at       = now()
RETURNING exploration_id, max_cost_usd, max_total_tokens, updated_at`,
		b.ExplorationID, b.MaxCostUSD, b.MaxTotalTokens,
	).Scan(&out.ExplorationID, &out.MaxCostUSD, &out.MaxTotalTokens, &out.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ComputeTaskBudgetUsage aggregates result-row tokens for explorationID,
// computes USD spend from the linked LLM profile's per-million token rates
// (falling back to the default profile), calculates prompt-cache hit rate as
// cache_read / (input + cache_read), and evaluates configured ceilings.
func (d *DB) ComputeTaskBudgetUsage(ctx context.Context, explorationID int64) (*TaskBudgetUsage, error) {
	if explorationID <= 0 {
		return nil, errors.New("exploration_id is required")
	}
	usage := &TaskBudgetUsage{ExplorationID: explorationID}

	if budget, err := d.GetTaskBudget(ctx, explorationID); err != nil {
		return nil, err
	} else if budget != nil {
		usage.MaxCostUSD = budget.MaxCostUSD
		usage.MaxTotalTokens = budget.MaxTotalTokens
	}

	if err := d.QueryRowContext(ctx, `
SELECT COALESCE(SUM(input_tokens), 0),
       COALESCE(SUM(output_tokens), 0),
       COALESCE(SUM(cache_read_tokens), 0),
       COALESCE(SUM(cache_write_tokens), 0)
FROM activity
WHERE exploration_id = $1 AND kind = 'result'`, explorationID).Scan(
		&usage.InputTokens,
		&usage.OutputTokens,
		&usage.CacheReadTokens,
		&usage.CacheWriteTokens,
	); err != nil {
		return nil, err
	}

	usage.TotalTokens = usage.InputTokens + usage.OutputTokens + usage.CacheReadTokens + usage.CacheWriteTokens
	if denom := usage.InputTokens + usage.CacheReadTokens; denom > 0 {
		usage.CacheHitRate = float64(usage.CacheReadTokens) / float64(denom)
	}

	var (
		profID          sql.NullInt64
		profName        sql.NullString
		priceIn         float64
		priceOut        float64
		priceCacheRead  float64
		priceCacheWrite float64
	)
	err := d.QueryRowContext(ctx, `
SELECT p.id, p.name,
       COALESCE(p.price_input_per_m, 0),
       COALESCE(p.price_output_per_m, 0),
       COALESCE(p.price_cache_read_per_m, 0),
       COALESCE(p.price_cache_write_per_m, 0)
FROM tasks t
JOIN llm_profiles p ON p.id = COALESCE(t.active_llm_profile_id, t.llm_profile_id)
WHERE t.exploration_id = $1
LIMIT 1`, explorationID).Scan(&profID, &profName, &priceIn, &priceOut, &priceCacheRead, &priceCacheWrite)
	if errors.Is(err, sql.ErrNoRows) {
		err = d.QueryRowContext(ctx, `
SELECT id, name,
       COALESCE(price_input_per_m, 0),
       COALESCE(price_output_per_m, 0),
       COALESCE(price_cache_read_per_m, 0),
       COALESCE(price_cache_write_per_m, 0)
FROM llm_profiles
WHERE is_default
LIMIT 1`).Scan(&profID, &profName, &priceIn, &priceOut, &priceCacheRead, &priceCacheWrite)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if profID.Valid {
		usage.ProfileID = profID.Int64
		usage.ProfileName = profName.String
		usage.SpendUSD = (float64(usage.InputTokens)*priceIn +
			float64(usage.OutputTokens)*priceOut +
			float64(usage.CacheReadTokens)*priceCacheRead +
			float64(usage.CacheWriteTokens)*priceCacheWrite) / 1e6
	}

	usage.CostExceeded = usage.MaxCostUSD > 0 && usage.SpendUSD >= usage.MaxCostUSD
	usage.TokensExceeded = usage.MaxTotalTokens > 0 && usage.TotalTokens >= usage.MaxTotalTokens
	usage.Exceeded = usage.CostExceeded || usage.TokensExceeded
	return usage, nil
}
