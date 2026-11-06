// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCompareAndSetIntentStateAllowsSingleWinner(t *testing.T) {
	_, es := openExploration(t, "intent CAS", "one controller wins")
	intent, err := es.AddIntent(map[string]any{"summary": "controlled"}, 1, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if claim, err := es.ClaimIntent(intent, "worker"); err != nil || claim == nil {
		t.Fatalf("claim: %v %v", claim, err)
	}

	const contenders = 12
	var winners atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range contenders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			changed, err := es.CompareAndSetIntentState(intent, "running", "paused")
			if err != nil {
				t.Errorf("transition: %v", err)
				return
			}
			if changed {
				winners.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatalf("winners=%d, want 1", winners.Load())
	}
	node, err := es.GetNode(intent)
	if err != nil || node == nil || node.State != "paused" || node.Owner != "worker" {
		t.Fatalf("node=%+v err=%v", node, err)
	}

	// Terminal transitions stamp completion; reopening clears it.
	if err := es.SetIntentState(intent, "done"); err != nil {
		t.Fatal(err)
	}
	if node, _ = es.GetNode(intent); node == nil || node.State != "done" {
		t.Fatalf("done node=%+v", node)
	}
	var completed bool
	if err := es.db.QueryRow(`SELECT completed_at IS NOT NULL FROM exploration_nodes
WHERE id=$1`, intent).Scan(&completed); err != nil || !completed {
		t.Fatalf("terminal state must stamp completed_at: %v", err)
	}
	if changed, err := es.ReopenIntent(intent); err != nil || changed {
		t.Fatalf("done intent must not reopen: %v %v", changed, err)
	}
	if err := es.SetIntentState(intent, "blocked"); err != nil {
		t.Fatal(err)
	}
	if changed, err := es.ReopenIntent(intent); err != nil || !changed {
		t.Fatalf("blocked intent reopen: %v %v", changed, err)
	}
	if err := es.SetIntentState(intent, "running"); err != nil {
		t.Fatal(err)
	}
	if err := es.RecoverRuntimeAgents(); err != nil {
		t.Fatalf("recover running: %v", err)
	}
	if node, _ = es.GetNode(intent); node == nil || node.State != RuntimeStatePaused {
		t.Fatalf("recovered node=%+v", node)
	}
}

func TestCancelIntentPreservesTokenMeteringWithoutDoubleCount(t *testing.T) {
	d, es := openExploration(t, "cancel token rollup", "preserve consumed tokens")
	intent, err := es.AddIntent(map[string]any{"summary": "cancelled"}, 1, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if claim, err := es.ClaimIntent(intent, "work#1"); err != nil || claim == nil {
		t.Fatalf("claim: %v %v", claim, err)
	}

	baselineDaily, err := d.TokenDailyAll(30)
	if err != nil {
		t.Fatal(err)
	}
	baseline := dailyTokenBuckets(baselineDaily)

	appendUsage := func(kind string, at time.Time, input, output, read, write *int) {
		t.Helper()
		activityID, err := es.AppendActivity(Activity{NodeID: &intent, Worker: "work#1",
			Kind: kind, InputTokens: input, OutputTokens: output,
			CacheReadTokens: read, CacheWriteTokens: write})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(`UPDATE activity SET created_at=$1 WHERE id=$2`, at, activityID); err != nil {
			t.Fatal(err)
		}
	}
	values := func(input, output, read, write int) (*int, *int, *int, *int) {
		return &input, &output, &read, &write
	}
	now := time.Now().UTC()
	atNoon := func(daysAgo int) time.Time {
		at := now.AddDate(0, 0, -daysAgo)
		return time.Date(at.Year(), at.Month(), at.Day(), 12, 0, 0, 0, time.UTC)
	}
	authoritativeDay, fallbackDay, trailingDay := atNoon(6), atNoon(4), atNoon(2)

	i, o, r, w := values(100, 100, 100, 100)
	appendUsage("usage", atNoon(7), i, o, r, w)
	i, o, r, w = values(10, 11, 12, 13)
	appendUsage("result", authoritativeDay, i, o, r, w)
	i, o, r, w = values(20, 21, 22, 23)
	appendUsage("usage", atNoon(5), i, o, r, w)
	appendUsage("result", fallbackDay, nil, nil, nil, nil)
	i, o, r, w = values(30, 31, 32, 33)
	appendUsage("usage", trailingDay, i, o, r, w)

	if err := es.SetIntentState(intent, "paused"); err != nil {
		t.Fatal(err)
	}
	cleanup, err := es.CancelIntent(intent)
	if err != nil {
		t.Fatal(err)
	}
	if cleanup.Activities != 5 {
		t.Fatalf("deleted activities=%d, want 5", cleanup.Activities)
	}
	total, err := es.TokenTotal()
	if err != nil {
		t.Fatal(err)
	}
	assertTokenUsage(t, total, 60, 63, 66, 69)

	after, err := d.TokenDailyAll(30)
	if err != nil {
		t.Fatal(err)
	}
	got := dailyTokenBuckets(after)
	assertDailyTokenDelta(t, got, baseline, authoritativeDay, 10, 11, 12)
	assertDailyTokenDelta(t, got, baseline, fallbackDay, 20, 21, 22)
	assertDailyTokenDelta(t, got, baseline, trailingDay, 30, 31, 32)
	assertDailyTokenDelta(t, got, baseline, now, 0, 0, 0)

	var rollups int
	if err := d.QueryRow(`SELECT COUNT(*) FROM activity
WHERE exploration_id=$1 AND worker='token-ledger' AND kind='result'
  AND metadata->>'cancelled_intent_id'=$2`, es.ID(), fmt.Sprint(intent)).Scan(&rollups); err != nil {
		t.Fatal(err)
	}
	if rollups != 3 {
		t.Fatalf("rollup rows=%d, want 3", rollups)
	}
	if sessions, err := es.TokenStatsBySession(); err != nil || len(sessions) != 0 {
		t.Fatalf("cancelled sessions=%+v err=%v", sessions, err)
	}

	if _, err := es.CancelIntent(intent); err == nil {
		t.Fatal("second cancellation must fail")
	}
	retryTotal, _ := es.TokenTotal()
	assertTokenUsage(t, retryTotal, 60, 63, 66, 69)
	afterRetry, _ := d.TokenDailyAll(30)
	assertDailyTokenBucketsEqual(t, dailyTokenBuckets(afterRetry), got)
}

func TestCancelIntentPreservesOutputsYieldedByAnotherIntent(t *testing.T) {
	_, es := openExploration(t, "shared output", "keep shared facts")
	first, err := es.AddIntent(map[string]any{"summary": "first"}, 1, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	second, err := es.AddIntent(map[string]any{"summary": "second"}, 1, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	fact, err := es.AddNode(KindFact, map[string]any{"text": "shared"}, 1, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	finding, err := es.AddNode(KindFinding, map[string]any{"summary": "shared"}, 1, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, intent := range []int64{first, second} {
		if err := es.Link(intent, RelYields, fact); err != nil {
			t.Fatal(err)
		}
		if err := es.Link(intent, RelYields, finding); err != nil {
			t.Fatal(err)
		}
	}
	if claim, err := es.ClaimIntent(first, "work#1"); err != nil || claim == nil {
		t.Fatalf("claim: %v %v", claim, err)
	}
	if err := es.SetIntentState(first, "paused"); err != nil {
		t.Fatal(err)
	}

	cleanup, err := es.CancelIntent(first)
	if err != nil {
		t.Fatal(err)
	}
	if cleanup != (IntentCleanup{Intents: 1}) {
		t.Fatalf("cleanup=%+v", cleanup)
	}
	for _, nodeID := range []int64{fact, finding} {
		if node, err := es.GetNode(nodeID); err != nil || node == nil {
			t.Fatalf("shared node %d removed: %v", nodeID, err)
		}
	}
}

func dailyTokenBuckets(items []DailyTokenBucket) map[string]DailyTokenBucket {
	out := make(map[string]DailyTokenBucket, len(items))
	for _, item := range items {
		out[item.Day] = item
	}
	return out
}

func assertDailyTokenDelta(t *testing.T, got, baseline map[string]DailyTokenBucket, at time.Time, input, output, read int) {
	t.Helper()
	day := at.UTC().Format(time.DateOnly)
	actual, initial := got[day], baseline[day]
	if actual.InputTokens-initial.InputTokens != input ||
		actual.OutputTokens-initial.OutputTokens != output ||
		actual.CacheReadTokens-initial.CacheReadTokens != read {
		t.Fatalf("delta %s = %d/%d/%d", day,
			actual.InputTokens-initial.InputTokens, actual.OutputTokens-initial.OutputTokens,
			actual.CacheReadTokens-initial.CacheReadTokens)
	}
}

func assertDailyTokenBucketsEqual(t *testing.T, got, want map[string]DailyTokenBucket) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("buckets changed: got=%+v want=%+v", got, want)
	}
	for day, expected := range want {
		if actual, ok := got[day]; !ok || actual != expected {
			t.Fatalf("bucket %s changed: got=%+v want=%+v", day, actual, expected)
		}
	}
}

func assertTokenUsage(t *testing.T, got TokenUsage, input, output, read, write int) {
	t.Helper()
	if got.InputTokens != input || got.OutputTokens != output ||
		got.CacheReadTokens != read || got.CacheWriteTokens != write {
		t.Fatalf("usage=%+v, want %d/%d/%d/%d", got, input, output, read, write)
	}
}
