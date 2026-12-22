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

// ComputeTaskBudgetUsage aggregates token spend for explorationID cleanly from
// llm_usage (falling back to deduplicated activity frames when unmetered rows
// exist), computes USD spend per profile using inclusive-input billing
// semantics (cache_read and cache_write are subsets of input_tokens), reports
// prompt-cache hit rate as cache_read / input_tokens clamped to [0, 1], and
// evaluates configured ceilings.
func (d *DB) ComputeTaskBudgetUsage(ctx context.Context, explorationID int64) (*TaskBudgetUsage, error) {
	if explorationID <= 0 {
		return nil, errors.New("exploration_id is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	usage := &TaskBudgetUsage{ExplorationID: explorationID}

	if budget, err := d.GetTaskBudget(ctx, explorationID); err != nil {
		return nil, err
	} else if budget != nil {
		usage.MaxCostUSD = budget.MaxCostUSD
		usage.MaxTotalTokens = budget.MaxTotalTokens
	}

	actTokens, err := d.deduplicatedActivityTokens(ctx, explorationID)
	if err != nil {
		return nil, err
	}

	var (
		taskID          sql.NullString
		profID          sql.NullInt64
		profName        sql.NullString
		priceIn         float64
		priceOut        float64
		priceCacheRead  float64
		priceCacheWrite float64
	)
	err = d.QueryRowContext(ctx, `
SELECT t.id::text, p.id, p.name,
       COALESCE(p.price_input_per_m, 0),
       COALESCE(p.price_output_per_m, 0),
       COALESCE(p.price_cache_read_per_m, 0),
       COALESCE(p.price_cache_write_per_m, 0)
FROM tasks t
LEFT JOIN llm_profiles p ON p.id = COALESCE(t.active_llm_profile_id, t.llm_profile_id)
WHERE t.exploration_id = $1
LIMIT 1`, explorationID).Scan(&taskID, &profID, &profName, &priceIn, &priceOut, &priceCacheRead, &priceCacheWrite)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if !profID.Valid {
		err = d.QueryRowContext(ctx, `
SELECT id, name,
       COALESCE(price_input_per_m, 0),
       COALESCE(price_output_per_m, 0),
       COALESCE(price_cache_read_per_m, 0),
       COALESCE(price_cache_write_per_m, 0)
FROM llm_profiles
WHERE is_default
LIMIT 1`).Scan(&profID, &profName, &priceIn, &priceOut, &priceCacheRead, &priceCacheWrite)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	if profID.Valid {
		usage.ProfileID = profID.Int64
		usage.ProfileName = profName.String
	}

	// Prefer per-profile pricing and token totals from llm_usage when metered
	// rows exist for this exploration or task (including retester runs where
	// exploration_id is NULL and task_id holds the task id string) so
	// multi-profile / rotated / failover tasks price each call accurately
	// without double-billing cached input tokens.
	var (
		llmRows   int64
		llmIn     int64
		llmOut    int64
		llmCR     int64
		llmCW     int64
		llmSpend  float64
		usedMulti bool
	)
	const llmUsageBudgetBase = `
SELECT COUNT(*),
       COALESCE(SUM(u.input_tokens), 0),
       COALESCE(SUM(u.output_tokens), 0),
       COALESCE(SUM(u.cache_read), 0),
       COALESCE(SUM(u.cache_write), 0),
       COALESCE(SUM(
         (GREATEST(u.input_tokens - u.cache_read - u.cache_write, 0) * COALESCE(p.price_input_per_m::double precision, $2) +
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
) p ON u.profile_name IS NOT NULL AND u.profile_name <> ''`
	var multiErr error
	if taskID.Valid && taskID.String != "" {
		multiErr = d.QueryRowContext(ctx, llmUsageBudgetBase+`
WHERE (u.exploration_id = $1 OR u.task_id = $6)`,
			explorationID, priceIn, priceOut, priceCacheRead, priceCacheWrite, taskID.String,
		).Scan(&llmRows, &llmIn, &llmOut, &llmCR, &llmCW, &llmSpend)
	} else {
		multiErr = d.QueryRowContext(ctx, llmUsageBudgetBase+`
WHERE u.exploration_id = $1`,
			explorationID, priceIn, priceOut, priceCacheRead, priceCacheWrite,
		).Scan(&llmRows, &llmIn, &llmOut, &llmCR, &llmCW, &llmSpend)
	}
	if multiErr == nil && llmRows > 0 {
		usedMulti = true
		usage.InputTokens = llmIn
		usage.OutputTokens = llmOut
		usage.CacheReadTokens = llmCR
		usage.CacheWriteTokens = llmCW
		usage.SpendUSD = llmSpend

		// Include only genuinely unmetered tokens from deduplicated final activity
		// rows when activity totals exceed llm_usage.
		var extraIn, extraOut, extraCR, extraCW int64
		if actTokens.input > llmIn {
			extraIn = actTokens.input - llmIn
			usage.InputTokens = actTokens.input
		}
		if actTokens.output > llmOut {
			extraOut = actTokens.output - llmOut
			usage.OutputTokens = actTokens.output
		}
		if actTokens.cacheRead > llmCR {
			extraCR = actTokens.cacheRead - llmCR
			usage.CacheReadTokens = actTokens.cacheRead
		}
		if actTokens.cacheWrite > llmCW {
			extraCW = actTokens.cacheWrite - llmCW
			usage.CacheWriteTokens = actTokens.cacheWrite
		}
		if profID.Valid && (extraIn > 0 || extraOut > 0 || extraCR > 0 || extraCW > 0) {
			usage.SpendUSD += computeInclusiveUSD(extraIn, extraOut, extraCR, extraCW, priceIn, priceOut, priceCacheRead, priceCacheWrite)
		}
	} else if multiErr != nil {
		var pgErr *pgconn.PgError
		if !errors.As(multiErr, &pgErr) || pgErr.Code != "42P01" {
			return nil, multiErr
		}
	}

	if !usedMulti {
		usage.InputTokens = actTokens.input
		usage.OutputTokens = actTokens.output
		usage.CacheReadTokens = actTokens.cacheRead
		usage.CacheWriteTokens = actTokens.cacheWrite
		if profID.Valid {
			usage.SpendUSD = computeInclusiveUSD(
				usage.InputTokens, usage.OutputTokens, usage.CacheReadTokens, usage.CacheWriteTokens,
				priceIn, priceOut, priceCacheRead, priceCacheWrite,
			)
		}
	}

	// Under norma v0.4.4 inclusive-input semantics, cache_read and cache_write
	// are subsets of input_tokens, so total tokens is input + output and cache
	// hit rate is cache_read / input_tokens clamped to [0, 1].
	usage.TotalTokens = usage.InputTokens + usage.OutputTokens
	usage.CacheHitRate = computeCacheHitRate(usage.InputTokens, usage.CacheReadTokens)

	usage.CostExceeded = usage.MaxCostUSD > 0 && usage.SpendUSD >= usage.MaxCostUSD
	usage.TokensExceeded = usage.MaxTotalTokens > 0 && usage.TotalTokens >= usage.MaxTotalTokens
	usage.Exceeded = usage.CostExceeded || usage.TokensExceeded
	return usage, nil
}

type tokenTotals64 struct {
	input      int64
	output     int64
	cacheRead  int64
	cacheWrite int64
}

func (t *tokenTotals64) add(other tokenTotals64) {
	t.input += other.input
	t.output += other.output
	t.cacheRead += other.cacheRead
	t.cacheWrite += other.cacheWrite
}

func computeInclusiveUSD(input, output, cacheRead, cacheWrite int64, priceIn, priceOut, priceCacheRead, priceCacheWrite float64) float64 {
	nonCached := input - cacheRead - cacheWrite
	if nonCached < 0 {
		nonCached = 0
	}
	return (float64(nonCached)*priceIn +
		float64(output)*priceOut +
		float64(cacheRead)*priceCacheRead +
		float64(cacheWrite)*priceCacheWrite) / 1e6
}

func computeCacheHitRate(inputTokens, cacheReadTokens int64) float64 {
	if inputTokens <= 0 || cacheReadTokens <= 0 {
		return 0
	}
	rate := float64(cacheReadTokens) / float64(inputTokens)
	if rate > 1 {
		return 1
	}
	return rate
}

// deduplicatedActivityTokens folds activity rows for explorationID without
// quadratically summing cumulative usage frames. Within each session key
// (node_id, worker, main_seg), usage rows without a tool tag overwrite the
// pending cumulative snapshot and a result row commits the session total once.
// Standalone side-tool usage rows (tool != '') are added directly.
func (d *DB) deduplicatedActivityTokens(ctx context.Context, explorationID int64) (tokenTotals64, error) {
	rows, err := d.QueryContext(ctx, `
SELECT COALESCE(node_id, 0),
       COALESCE(worker, ''),
       COALESCE(main_seg, 0),
       COALESCE(tool, ''),
       kind,
       input_tokens,
       output_tokens,
       cache_read_tokens,
       cache_write_tokens
FROM activity
WHERE exploration_id = $1 AND kind IN ('result', 'usage')
ORDER BY id`, explorationID)
	if err != nil {
		return tokenTotals64{}, err
	}
	defer rows.Close()

	type sessionKey struct {
		nodeID  int64
		worker  string
		mainSeg int
	}
	pending := map[sessionKey]tokenTotals64{}
	var total tokenTotals64

	for rows.Next() {
		var (
			key     sessionKey
			tool    string
			kind    string
			inTok   sql.NullInt64
			outTok  sql.NullInt64
			crTok   sql.NullInt64
			cwTok   sql.NullInt64
		)
		if err := rows.Scan(&key.nodeID, &key.worker, &key.mainSeg, &tool, &kind, &inTok, &outTok, &crTok, &cwTok); err != nil {
			return tokenTotals64{}, err
		}
		hasAny := inTok.Valid || outTok.Valid || crTok.Valid || cwTok.Valid
		cur := tokenTotals64{
			input:      inTok.Int64,
			output:     outTok.Int64,
			cacheRead:  crTok.Int64,
			cacheWrite: cwTok.Int64,
		}

		if kind == "usage" {
			if !hasAny {
				continue
			}
			// Side utility calls such as inspect_image emit standalone delta usage
			// rows carrying their tool name rather than cumulative session totals.
			if tool != "" {
				total.add(cur)
				continue
			}
			// A drop in cumulative counters for the same session key indicates a new
			// run started after an interrupted session that never wrote a result row.
			if prev, exists := pending[key]; exists && (cur.input < prev.input || cur.output < prev.output) {
				total.add(prev)
			}
			pending[key] = cur
			continue
		}

		if hasAny {
			if prev, exists := pending[key]; exists {
				if !inTok.Valid {
					cur.input = prev.input
				}
				if !outTok.Valid {
					cur.output = prev.output
				}
				if !crTok.Valid {
					cur.cacheRead = prev.cacheRead
				}
				if !cwTok.Valid {
					cur.cacheWrite = prev.cacheWrite
				}
			}
			total.add(cur)
		} else if prev, exists := pending[key]; exists {
			total.add(prev)
		}
		delete(pending, key)
	}
	if err := rows.Err(); err != nil {
		return tokenTotals64{}, err
	}
	for _, rem := range pending {
		total.add(rem)
	}
	return total, nil
}
