// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"context"
	"math"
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
	in1, out1, cr1, cw1 := 200_000, 100_000, 800_000, 100_000
	if _, err := es.AppendActivity(Activity{
		Worker: "work#1", Kind: "result", Summary: "turn 1",
		InputTokens: &in1, OutputTokens: &out1, CacheReadTokens: &cr1, CacheWriteTokens: &cw1,
	}); err != nil {
		t.Fatal(err)
	}
	in2, out2, cr2, cw2 := 50_000, 50_000, 200_000, 0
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

	// Totals:
	// input = 250_000 -> 0.25M * 3.0 = 0.75
	// output = 150_000 -> 0.15M * 15.0 = 2.25
	// cache_read = 1_000_000 -> 1.0M * 0.30 = 0.30
	// cache_write = 100_000 -> 0.10M * 3.75 = 0.375
	// total_tokens = 1_500_000
	// spend_usd = 3.675
	// cache_hit_rate = 1_000_000 / (250_000 + 1_000_000) = 0.80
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
	if u1.InputTokens != 250_000 || u1.OutputTokens != 150_000 || u1.CacheReadTokens != 1_000_000 || u1.CacheWriteTokens != 100_000 {
		t.Fatalf("unexpected token breakdown: %+v", u1)
	}
	if u1.TotalTokens != 1_500_000 {
		t.Fatalf("total_tokens=%d, want 1500000", u1.TotalTokens)
	}
	if math.Abs(u1.SpendUSD-3.675) > 1e-9 {
		t.Fatalf("spend_usd=%v, want 3.675", u1.SpendUSD)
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
		MaxCostUSD:     3.50,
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
		MaxTotalTokens: 1_500_000,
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
