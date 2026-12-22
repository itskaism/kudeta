// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"context"
	"math"
	"strconv"
	"testing"
)

func TestTaskBudgetUsageAndCeilings(t *testing.T) {
	pg, es := openExploration(t, "budget-test", "goal")
	ctx := context.Background()

	// Create a priced profile (input=$3/M, output=$15/M, cache_read=$0.30/M, cache_write=$3.75/M)
	// and link a task to this exploration + profile.
	profID, err := pg.SaveProfile(&LLMProfile{
		Name:                "Budget Priced Profile",
		Format:              "anthropic",
		BaseURL:             "https://api.anthropic.com",
		Model:               "claude-sonnet-4-5",
		Streaming:           true,
		PriceInputPerM:      3.0,
		PriceOutputPerM:     15.0,
		PriceCacheReadPerM:  0.30,
		PriceCacheWritePerM: 3.75,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.DeleteProfile(profID) })

	var taskID int64
	if err := pg.QueryRow(`
INSERT INTO tasks(name, description, goal, exploration_id, llm_profile_id, active_llm_profile_id)
VALUES ('budget-task', 'desc', 'goal', $1, $2, $2)
RETURNING id`, es.ID(), profID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskID) })

	// Zero usage initially: cache_hit_rate must be 0 (not NaN).
	u0, err := pg.ComputeTaskBudgetUsage(ctx, es.ID())
	if err != nil {
		t.Fatal(err)
	}
	if u0.TotalTokens != 0 || u0.SpendUSD != 0 || u0.CacheHitRate != 0 || math.IsNaN(u0.CacheHitRate) || u0.Exceeded {
		t.Fatalf("unexpected initial budget usage: %+v", u0)
	}

	// Append two result activity rows and one non-result row (ignored by aggregation).
	// Under norma v0.4.4 inclusive-input semantics, cache_read and cache_write are
	// subsets of input_tokens:
	//   row 1: input=1_000_000 (100k fresh + 800k cache_read + 100k cache_write), output=100_000
	//   row 2: input=250_000   (50k fresh  + 200k cache_read + 0 cache_write),    output=50_000
	in1, out1, cr1, cw1 := 1_000_000, 100_000, 800_000, 100_000
	if _, err := es.AppendActivity(Activity{
		Worker: "work#1", Kind: "result", Summary: "turn 1",
		InputTokens: &in1, OutputTokens: &out1, CacheReadTokens: &cr1, CacheWriteTokens: &cw1,
	}); err != nil {
		t.Fatal(err)
	}
	in2, out2, cr2, cw2 := 250_000, 50_000, 200_000, 0
	if _, err := es.AppendActivity(Activity{
		Worker: "planner", Kind: "result", Summary: "turn 2",
		InputTokens: &in2, OutputTokens: &out2, CacheReadTokens: &cr2, CacheWriteTokens: &cw2,
	}); err != nil {
		t.Fatal(err)
	}
	ignoredIn := 999_999
	if _, err := es.AppendActivity(Activity{
		Worker: "work#1", Kind: "tool_result", Summary: "ignored non-result",
		InputTokens: &ignoredIn,
	}); err != nil {
		t.Fatal(err)
	}

	// Totals (inclusive input):
	// input = 1_250_000 (non_cached = 150_000 -> 0.15M * 3.0 = 0.45)
	// output = 150_000 -> 0.15M * 15.0 = 2.25
	// cache_read = 1_000_000 -> 1.0M * 0.30 = 0.30
	// cache_write = 100_000 -> 0.10M * 3.75 = 0.375
	// total_tokens = input + output = 1_400_000
	// spend_usd = 0.45 + 2.25 + 0.30 + 0.375 = 3.375
	// cache_hit_rate = 1_000_000 / 1_250_000 = 0.80
	if _, err := pg.UpsertTaskBudget(ctx, TaskBudget{
		ExplorationID:  es.ID(),
		MaxCostUSD:     4.00,
		MaxTotalTokens: 2_000_000,
	}); err != nil {
		t.Fatal(err)
	}

	u1, err := pg.ComputeTaskBudgetUsage(ctx, es.ID())
	if err != nil {
		t.Fatal(err)
	}
	if u1.InputTokens != 1_250_000 || u1.OutputTokens != 150_000 || u1.CacheReadTokens != 1_000_000 || u1.CacheWriteTokens != 100_000 {
		t.Fatalf("unexpected token breakdown: %+v", u1)
	}
	if u1.TotalTokens != 1_400_000 {
		t.Fatalf("total_tokens=%d, want 1400000", u1.TotalTokens)
	}
	if math.Abs(u1.SpendUSD-3.375) > 1e-9 {
		t.Fatalf("spend_usd=%v, want 3.375", u1.SpendUSD)
	}
	if math.Abs(u1.CacheHitRate-0.80) > 1e-9 {
		t.Fatalf("cache_hit_rate=%v, want 0.80", u1.CacheHitRate)
	}
	if u1.Exceeded || u1.CostExceeded || u1.TokensExceeded {
		t.Fatalf("expected under ceiling, got %+v", u1)
	}

	// Lower cost ceiling below spend -> CostExceeded & Exceeded.
	if _, err := pg.UpsertTaskBudget(ctx, TaskBudget{
		ExplorationID:  es.ID(),
		MaxCostUSD:     3.20,
		MaxTotalTokens: 2_000_000,
	}); err != nil {
		t.Fatal(err)
	}
	uCost, err := pg.ComputeTaskBudgetUsage(ctx, es.ID())
	if err != nil {
		t.Fatal(err)
	}
	if !uCost.CostExceeded || uCost.TokensExceeded || !uCost.Exceeded {
		t.Fatalf("expected cost_exceeded=true tokens_exceeded=false, got %+v", uCost)
	}

	// Raise cost ceiling, lower token ceiling -> TokensExceeded & Exceeded.
	if _, err := pg.UpsertTaskBudget(ctx, TaskBudget{
		ExplorationID:  es.ID(),
		MaxCostUSD:     10.00,
		MaxTotalTokens: 1_400_000,
	}); err != nil {
		t.Fatal(err)
	}
	uTok, err := pg.ComputeTaskBudgetUsage(ctx, es.ID())
	if err != nil {
		t.Fatal(err)
	}
	if uTok.CostExceeded || !uTok.TokensExceeded || !uTok.Exceeded {
		t.Fatalf("expected cost_exceeded=false tokens_exceeded=true, got %+v", uTok)
	}

	// Negative caps must be rejected.
	if _, err := pg.UpsertTaskBudget(ctx, TaskBudget{ExplorationID: es.ID(), MaxCostUSD: -1}); err == nil {
		t.Fatal("expected error for negative max_cost_usd")
	}
	if _, err := pg.UpsertTaskBudget(ctx, TaskBudget{ExplorationID: es.ID(), MaxTotalTokens: -5}); err == nil {
		t.Fatal("expected error for negative max_total_tokens")
	}
}

func TestBudgetMathHelpersInclusiveSemantics(t *testing.T) {
	// 95% cache hit must report 0.95, not 0.95/(1+0.95)=0.487.
	if got := computeCacheHitRate(1_000_000, 950_000); math.Abs(got-0.95) > 1e-9 {
		t.Fatalf("cache hit rate = %v, want 0.95", got)
	}
	// Clamped to [0, 1] and 0 on zero input.
	if got := computeCacheHitRate(0, 500); got != 0 {
		t.Fatalf("zero input cache hit rate = %v, want 0", got)
	}
	if got := computeCacheHitRate(100, 200); got != 1 {
		t.Fatalf("over-100%% cache hit rate = %v, want 1", got)
	}
	// Cached tokens must never be double-billed at the input rate.
	// 1M total input = 50k uncached + 900k cache_read + 50k cache_write; 100k output.
	// Cost = 0.05*3.0 + 0.90*0.30 + 0.05*3.75 + 0.10*15.0 = 0.15 + 0.27 + 0.1875 + 1.50 = 2.1075.
	gotUSD := computeInclusiveUSD(1_000_000, 100_000, 900_000, 50_000, 3.0, 15.0, 0.30, 3.75)
	if math.Abs(gotUSD-2.1075) > 1e-9 {
		t.Fatalf("inclusive USD = %v, want 2.1075", gotUSD)
	}
	// Disjoint / over-reported cache tokens clamp nonCached to 0 (never negative).
	clampedUSD := computeInclusiveUSD(100_000, 0, 120_000, 0, 3.0, 15.0, 0.30, 3.75)
	if math.Abs(clampedUSD-0.036) > 1e-9 {
		t.Fatalf("clamped USD = %v, want 0.036", clampedUSD)
	}
}

func TestTaskBudgetNoQuadraticOvercountAndNoDoubleCacheBilling(t *testing.T) {
	pg, es := openExploration(t, "budget-no-overcount", "goal")
	if err := pg.EnsureLLMUsageTable(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	profName := "Budget No Overcount Profile"
	profID, err := pg.SaveProfile(&LLMProfile{
		Name:                profName,
		Format:              "openai",
		BaseURL:             "https://api.openai.com",
		Model:               "gpt-5",
		Streaming:           true,
		PriceInputPerM:      2.0,
		PriceOutputPerM:     10.0,
		PriceCacheReadPerM:  0.20,
		PriceCacheWritePerM: 2.50,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.DeleteProfile(profID) })

	var taskID int64
	if err := pg.QueryRow(`
INSERT INTO tasks(name, description, goal, exploration_id, llm_profile_id, active_llm_profile_id)
VALUES ('budget-overcount-task', 'desc', 'goal', $1, $2, $2)
RETURNING id`, es.ID(), profID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM llm_usage WHERE exploration_id=$1`, es.ID())
		_, _ = pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskID)
	})

	intentID, err := es.AddIntent(map[string]any{"summary": "multi-turn worker"}, 1, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}

	// Simulate a 15-turn worker session: each turn appends a per-turn llm_usage
	// row AND a cumulative activity(kind='usage') snapshot, ending with a final
	// cumulative activity(kind='result') row. Each turn has 100k input with 95k
	// cached (95% hit rate) and 2k output.
	const turns = 15
	cumIn, cumOut, cumCR := 0, 0, 0
	for range turns {
		turnIn, turnOut, turnCR := 100_000, 2_000, 95_000
		cumIn += turnIn
		cumOut += turnOut
		cumCR += turnCR
		if err := pg.InsertLLMUsage(&LLMUsage{
			ExplorationID: es.ID(),
			Worker:        "Worker-1",
			Model:         "gpt-5",
			ProfileName:   profName,
			InputTokens:   turnIn,
			OutputTokens:  turnOut,
			CacheRead:     turnCR,
			Status:        "ok",
		}); err != nil {
			t.Fatal(err)
		}
		inSnap, outSnap, crSnap := cumIn, cumOut, cumCR
		if _, err := es.AppendActivity(Activity{
			NodeID: &intentID, Worker: "Worker-1", Kind: "usage", Summary: "turn usage",
			InputTokens: &inSnap, OutputTokens: &outSnap, CacheReadTokens: &crSnap,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Final cumulative result row for the same session.
	finalIn, finalOut, finalCR := cumIn, cumOut, cumCR
	if _, err := es.AppendActivity(Activity{
		NodeID: &intentID, Worker: "Worker-1", Kind: "result", Summary: "done",
		InputTokens: &finalIn, OutputTokens: &finalOut, CacheReadTokens: &finalCR,
	}); err != nil {
		t.Fatal(err)
	}

	// Expected true totals (15 turns):
	//   input = 1_500_000 (non_cached = 75_000 -> 0.075 * 2.0 = 0.15)
	//   cache_read = 1_425_000 -> 1.425 * 0.20 = 0.285
	//   output = 30_000 -> 0.03 * 10.0 = 0.30
	//   total_tokens = 1_530_000 (NOT 12x-17x inflated!)
	//   cache_hit_rate = 0.95 (NOT 0.487!)
	//   spend_usd = 0.15 + 0.285 + 0.30 = 0.735 (NOT double-billed!)
	u, err := pg.ComputeTaskBudgetUsage(ctx, es.ID())
	if err != nil {
		t.Fatal(err)
	}
	if u.InputTokens != 1_500_000 || u.OutputTokens != 30_000 || u.CacheReadTokens != 1_425_000 {
		t.Fatalf("overcounted tokens: %+v (want in=1500000 out=30000 cr=1425000)", u)
	}
	if u.TotalTokens != 1_530_000 {
		t.Fatalf("total_tokens=%d, want 1530000", u.TotalTokens)
	}
	if math.Abs(u.CacheHitRate-0.95) > 1e-9 {
		t.Fatalf("cache_hit_rate=%v, want 0.95", u.CacheHitRate)
	}
	if math.Abs(u.SpendUSD-0.735) > 1e-9 {
		t.Fatalf("spend_usd=%v, want 0.735", u.SpendUSD)
	}

	// Also verify pure activity fallback (without llm_usage rows) deduplicates
	// cumulative usage + result frames cleanly without quadratic multiplication.
	if _, err := pg.Exec(`DELETE FROM llm_usage WHERE exploration_id=$1`, es.ID()); err != nil {
		t.Fatal(err)
	}
	uAct, err := pg.ComputeTaskBudgetUsage(ctx, es.ID())
	if err != nil {
		t.Fatal(err)
	}
	if uAct.InputTokens != 1_500_000 || uAct.OutputTokens != 30_000 || uAct.CacheReadTokens != 1_425_000 {
		t.Fatalf("activity fallback overcounted: %+v", uAct)
	}
	if uAct.TotalTokens != 1_530_000 || math.Abs(uAct.CacheHitRate-0.95) > 1e-9 || math.Abs(uAct.SpendUSD-0.735) > 1e-9 {
		t.Fatalf("activity fallback math mismatch: %+v", uAct)
	}
}

func TestTaskBudgetIncludesRetesterTaskIDRows(t *testing.T) {
	pg, es := openExploration(t, "budget-retester", "goal")
	if err := pg.EnsureLLMUsageTable(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	profName := "Budget Retester Profile"
	profID, err := pg.SaveProfile(&LLMProfile{
		Name:                profName,
		Format:              "anthropic",
		BaseURL:             "https://api.anthropic.com",
		Model:               "claude-sonnet-4-5",
		Streaming:           true,
		PriceInputPerM:      4.0,
		PriceOutputPerM:     20.0,
		PriceCacheReadPerM:  0.40,
		PriceCacheWritePerM: 5.0,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.DeleteProfile(profID) })

	var taskID int64
	if err := pg.QueryRow(`
INSERT INTO tasks(name, description, goal, exploration_id, llm_profile_id, active_llm_profile_id)
VALUES ('budget-retester-task', 'desc', 'goal', $1, $2, $2)
RETURNING id`, es.ID(), profID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	taskIDStr := strconv.FormatInt(taskID, 10)
	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM llm_usage WHERE exploration_id=$1 OR task_id=$2`, es.ID(), taskIDStr)
		_, _ = pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskID)
	})

	// Worker row carries both exploration_id and task_id (must be counted once).
	if err := pg.InsertLLMUsage(&LLMUsage{
		TaskID:        taskIDStr,
		ExplorationID: es.ID(),
		Worker:        "worker:Worker-1",
		Model:         "claude-sonnet-4-5",
		ProfileName:   profName,
		InputTokens:   500_000,
		OutputTokens:  50_000,
		CacheRead:     400_000,
		Status:        "ok",
	}); err != nil {
		t.Fatal(err)
	}
	// Retester row carries task_id only (exploration_id IS NULL).
	if err := pg.InsertLLMUsage(&LLMUsage{
		TaskID:        taskIDStr,
		ExplorationID: 0,
		Worker:        "retester",
		Model:         "claude-sonnet-4-5",
		ProfileName:   profName,
		InputTokens:   200_000,
		OutputTokens:  25_000,
		CacheRead:     100_000,
		Status:        "ok",
	}); err != nil {
		t.Fatal(err)
	}

	// Expected combined totals:
	//   input = 700_000 (non_cached = 200_000 -> 0.20 * 4.0 = 0.80)
	//   cache_read = 500_000 -> 0.50 * 0.40 = 0.20
	//   output = 75_000 -> 0.075 * 20.0 = 1.50
	//   total_tokens = 775_000, spend_usd = 2.50
	u, err := pg.ComputeTaskBudgetUsage(ctx, es.ID())
	if err != nil {
		t.Fatal(err)
	}
	if u.InputTokens != 700_000 || u.OutputTokens != 75_000 || u.CacheReadTokens != 500_000 || u.TotalTokens != 775_000 {
		t.Fatalf("retester tokens mismatch: %+v", u)
	}
	if math.Abs(u.SpendUSD-2.50) > 1e-9 {
		t.Fatalf("spend_usd=%v, want 2.50", u.SpendUSD)
	}
}
