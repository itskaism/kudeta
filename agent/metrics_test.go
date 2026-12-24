// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"testing"
	"time"
)

func TestDurationHistogramsBoundedRolesAndCumulativeBuckets(t *testing.T) {
	ResetDurationHistograms()
	defer ResetDurationHistograms()

	ObserveLLMCall("planner", 800*time.Millisecond, false)
	ObserveLLMCall("planner", 3*time.Second, false)
	ObserveLLMCall("worker:recon-http", 1500*time.Millisecond, true)
	ObserveLLMCall("my-custom-agent-123", 500*time.Millisecond, false)
	ObserveLLMCall("", -5*time.Millisecond, false)

	ObserveToolExec("worker", 40*time.Millisecond, false)
	ObserveToolExec("worker:sqli", 2*time.Second, true)

	snap := SnapshotDurationHistograms()
	if len(snap.LLM) != 4 {
		t.Fatalf("expected 4 bounded LLM series (custom/planner/unknown/worker), got %d: %+v", len(snap.LLM), snap.LLM)
	}
	var plannerSeries *DurationHistogramSeries
	for i := range snap.LLM {
		if snap.LLM[i].Role == "planner" && snap.LLM[i].Status == "ok" {
			plannerSeries = &snap.LLM[i]
		}
	}
	if plannerSeries == nil {
		t.Fatalf("missing planner ok series in %+v", snap.LLM)
	}
	if plannerSeries.Count != 2 {
		t.Fatalf("planner count=%d, want 2", plannerSeries.Count)
	}
	// 0.8s <= 1.0s (1 hit); 3.0s <= 5.0s (2 cumulative hits)
	for i, b := range plannerSeries.Bounds {
		got := plannerSeries.Buckets[i]
		var want uint64
		switch {
		case b < 0.8:
			want = 0
		case b < 3.0:
			want = 1
		default:
			want = 2
		}
		if got != want {
			t.Fatalf("planner bucket le=%v got %d, want %d", b, got, want)
		}
	}

	if len(snap.Tool) != 2 {
		t.Fatalf("expected 2 tool series (worker ok/error), got %d: %+v", len(snap.Tool), snap.Tool)
	}
	if snap.Tool[0].Role != "worker" || snap.Tool[0].Status != "error" || snap.Tool[1].Status != "ok" {
		t.Fatalf("unexpected tool series ordering: %+v", snap.Tool)
	}
}
