// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"fmt"
	"testing"
)

func TestTokenStatsBySessionUsesCompleteIntentHistory(t *testing.T) {
	_, es := openExploration(t, "token sessions", "aggregate history")

	intent, err := es.AddIntent(map[string]any{"summary": "worker"}, 1, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	fact, err := es.AddNode(KindFact, map[string]any{"summary": "not a worker"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	foreignExp, err := es.db.CreateExploration("foreign", "foreign intent")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = es.db.Exec(`DELETE FROM explorations WHERE id=$1`, foreignExp) })
	foreign, err := es.db.Exploration(foreignExp).AddIntent(map[string]any{"summary": "foreign"}, 1, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}

	appendResult := func(nodeID *int64, worker string, input, output, read, write int) {
		t.Helper()
		if _, err := es.AppendActivity(Activity{NodeID: nodeID, Worker: worker, Kind: "result",
			InputTokens: &input, OutputTokens: &output, CacheReadTokens: &read,
			CacheWriteTokens: &write}); err != nil {
			t.Fatal(err)
		}
	}

	appendResult(nil, "mainagent", 11, 12, 13, 14)
	appendResult(nil, "planner", 21, 22, 23, 24)
	const runs = 205
	for i := range runs {
		appendResult(&intent, fmt.Sprintf("work#%d", i%3+1), 1, 2, 3, 4)
	}
	appendResult(&fact, "work#fact", 31, 32, 33, 34)
	appendResult(nil, "work#orphan", 41, 42, 43, 44)
	appendResult(&foreign, "work#foreign", 51, 52, 53, 54)
	ignored := 1000
	if _, err := es.AppendActivity(Activity{NodeID: &intent, Worker: "work#1", Kind: "usage",
		InputTokens: &ignored}); err != nil {
		t.Fatal(err)
	}

	sessions, err := es.TokenStatsBySession()
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]SessionTokenUsage, len(sessions))
	for _, usage := range sessions {
		got[usage.Session] = usage
	}
	if len(got) != 3 {
		t.Fatalf("sessions=%+v, want main, plan, intent", sessions)
	}
	assertSession(t, got["main:0"], "main:0", 11, 12, 13, 14)
	assertSession(t, got["plan"], "plan", 21, 22, 23, 24)
	assertSession(t, got[fmt.Sprintf("intent:%d", intent)], fmt.Sprintf("intent:%d", intent),
		runs, runs*2, runs*3, runs*4)

	workers, err := es.TokenStatsByWorker()
	if err != nil {
		t.Fatal(err)
	}
	if len(workers) != 8 {
		t.Fatalf("workers=%d: %+v", len(workers), workers)
	}
	total, err := es.TokenTotal()
	if err != nil {
		t.Fatal(err)
	}
	assertTokenUsage(t, total, 11+21+runs+31+41+51, 12+22+runs*2+32+42+52,
		13+23+runs*3+33+43+53, 14+24+runs*4+34+44+54)

	// ActivityPage keeps its bounded page while the session aggregate reads all rows.
	page, _, err := es.ActivityPage(ActivitySessionFilter{NodeID: &intent}, 0, 50)
	if err != nil || len(page) != 50 {
		t.Fatalf("page=%d err=%v", len(page), err)
	}
}

func assertSession(t *testing.T, got SessionTokenUsage, session string, input, output, read, write int) {
	t.Helper()
	if got.Session != session || got.InputTokens != input || got.OutputTokens != output ||
		got.CacheReadTokens != read || got.CacheWriteTokens != write {
		t.Fatalf("session %q=%+v, want %d/%d/%d/%d", session, got, input, output, read, write)
	}
}
