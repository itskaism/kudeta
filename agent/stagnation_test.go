// SPDX-License-Identifier: AGPL-3.0-or-later
// Stagnation detection: repeated directions without a finding.

package agent

import (
	"encoding/json"
	"testing"

	"github.com/itskaism/kudeta/db"
)

func finishedIntent(id int64, summary string) *db.Node {
	payload, _ := json.Marshal(map[string]any{"summary": summary})
	return &db.Node{ID: id, Kind: db.KindIntent, State: "done", Payload: payload}
}

func findingNode(id int64, summary string) *db.Node {
	payload, _ := json.Marshal(map[string]any{"summary": summary})
	return &db.Node{ID: id, Kind: db.KindFinding, Payload: payload}
}

func TestDetectStagnationFlagsThirdRepeat(t *testing.T) {
	done := []*db.Node{
		finishedIntent(10, "Enumerate endpoints on https://target.example.com/api/v2"),
		finishedIntent(22, "Enumerate endpoints on https://target.example.com/api/v3"),
		finishedIntent(35, "enumerate endpoints on https://target.example.com/api/v9"),
		finishedIntent(40, "Review authentication flow for token replay"),
	}
	flagged := detectStagnation(done, nil)
	if len(flagged) != 1 {
		t.Fatalf("flagged %d directions, want 1: %+v", len(flagged), flagged)
	}
	if flagged[0]["repeats"] != 3 {
		t.Fatalf("repeats = %v, want 3", flagged[0]["repeats"])
	}
	if flagged[0]["since"] != int64(10) {
		t.Fatalf("since = %v, want the first intent 10", flagged[0]["since"])
	}
}

func TestDetectStagnationDisarmedByLaterFinding(t *testing.T) {
	done := []*db.Node{
		finishedIntent(10, "Probe https://target.example.com/api/v2"),
		finishedIntent(20, "Probe https://target.example.com/api/v3"),
		finishedIntent(30, "Probe https://target.example.com/api/v4"),
	}
	if len(detectStagnation(done, nil)) != 1 {
		t.Fatal("direction should be flagged without findings")
	}
	// A finding after the first attempt proves the direction still yields.
	if got := detectStagnation(done, []*db.Node{findingNode(15, "IDOR on v2")}); len(got) != 0 {
		t.Fatalf("finding did not disarm direction: %+v", got)
	}
	// A finding before the first attempt does not count.
	if got := detectStagnation(done, []*db.Node{findingNode(9, "older finding")}); len(got) != 1 {
		t.Fatalf("pre-existing finding disarmed direction: %+v", got)
	}
}

func TestDetectStagnationBelowThreshold(t *testing.T) {
	done := []*db.Node{
		finishedIntent(10, "Map the login flow"),
		finishedIntent(11, "map   the LOGIN flow"),
	}
	if got := detectStagnation(done, nil); len(got) != 0 {
		t.Fatalf("two repeats flagged: %+v", got)
	}
}

func TestDetectStagnationSkipsBlankSummaries(t *testing.T) {
	done := []*db.Node{
		finishedIntent(1, "  "),
		finishedIntent(2, ""),
		finishedIntent(3, "Same direction"),
		finishedIntent(4, "Same direction"),
		finishedIntent(5, "Same direction"),
	}
	got := detectStagnation(done, nil)
	if len(got) != 1 || got[0]["direction"] != "Same direction" {
		t.Fatalf("blank summaries polluted detection: %+v", got)
	}
}
