// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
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

// ComputeTaskBudgetUsage aggregates result and usage-row tokens for
// explorationID (including side vision/utility calls), computes USD spend per
// profile when llm_usage rows exist (falling back to the task's linked or
// default LLM profile), calculates prompt-cache hit rate as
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
WHERE exploration_id = $1 AND kind IN ('result', 'usage')`, explorationID).Scan(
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
	}

	// Prefer per-profile pricing from llm_usage when metered rows exist for this
	// exploration so multi-profile / rotated / failover tasks price each call at
	// the profile that actually served it.
	var (
		llmRows   int64
		llmIn     int64
		llmOut    int64
		llmCR     int64
		llmCW     int64
		llmSpend  float64
		usedMulti bool
	)
	multiErr := d.QueryRowContext(ctx, `
SELECT COUNT(*),
       COALESCE(SUM(u.input_tokens), 0),
       COALESCE(SUM(u.output_tokens), 0),
       COALESCE(SUM(u.cache_read), 0),
       COALESCE(SUM(u.cache_write), 0),
       COALESCE(SUM(
         (u.input_tokens * COALESCE(p.price_input_per_m::double precision, $2) +
          u.output_tokens * COALESCE(p.price_output_per_m::double precision, $3) +
          u.cache_read * COALESCE(p.price_cache_read_per_m::double precision, $4) +
          u.cache_write * COALESCE(p.price_cache_write_per_m::double precision, $5)) / 1000000.0
       ), 0)::double precision
FROM llm_usage u
LEFT JOIN LATERAL (
    SELECT price_input_per_m, price_output_per_m, price_cache_read_per_m, price_cache_write_per_m
    FROM llm_profiles
    WHERE name = u.profile_name
    ORDER BY id DESC
    LIMIT 1
) p ON u.profile_name IS NOT NULL AND u.profile_name <> ''
WHERE u.exploration_id = $1`,
		explorationID, priceIn, priceOut, priceCacheRead, priceCacheWrite,
	).Scan(&llmRows, &llmIn, &llmOut, &llmCR, &llmCW, &llmSpend)
	if multiErr == nil && llmRows > 0 {
		usedMulti = true
		usage.SpendUSD = llmSpend
		// Price any unmetered activity tokens (e.g. side usage rows without an
		// llm_usage entry) at the task's active profile rate without double-counting.
		if profID.Valid {
			var extraIn, extraOut, extraCR, extraCW int64
			if usage.InputTokens > llmIn {
				extraIn = usage.InputTokens - llmIn
			}
			if usage.OutputTokens > llmOut {
				extraOut = usage.OutputTokens - llmOut
			}
			if usage.CacheReadTokens > llmCR {
				extraCR = usage.CacheReadTokens - llmCR
			}
			if usage.CacheWriteTokens > llmCW {
				extraCW = usage.CacheWriteTokens - llmCW
			}
			usage.SpendUSD += (float64(extraIn)*priceIn +
				float64(extraOut)*priceOut +
				float64(extraCR)*priceCacheRead +
				float64(extraCW)*priceCacheWrite) / 1e6
		}
	} else if multiErr != nil {
		var pgErr *pgconn.PgError
		if !errors.As(multiErr, &pgErr) || pgErr.Code != "42P01" {
			return nil, multiErr
		}
	}

	if !usedMulti && profID.Valid {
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
