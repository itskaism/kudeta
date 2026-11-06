// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"encoding/json"
	"fmt"
	"testing"
)

func openExploration(t *testing.T, description, goal string) (*DB, *ExplorationStore) {
	t.Helper()
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { d.Close() })
	expID, err := d.CreateExploration(description, goal)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM explorations WHERE id=$1`, expID) })
	return d, d.Exploration(expID)
}

func TestExplorationGraphFlow(t *testing.T) {
	d, es := openExploration(t, "graph flow", "take down the target")

	goal, err := es.AddGoal(map[string]any{"text": "getadmin", "vulnclass": "authz"}, "human")
	if err != nil {
		t.Fatal(err)
	}
	first, err := es.AddIntent(map[string]any{"summary": "enumerate endpoints"}, 5, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := es.AddIntent(map[string]any{"summary": "test idor"}, 8, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if first == 0 || second == 0 {
		t.Fatal("intent ids must be assigned")
	}

	frontier, err := es.Frontier(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(frontier) != 2 || frontier[0].ID != second || frontier[0].Origin != "planner" {
		t.Fatalf("frontier=%+v, want priority order and default origin", frontier)
	}

	claim, err := es.ClaimIntent(second, "worker-1")
	if err != nil || claim == nil {
		t.Fatalf("first claim: claim=%v err=%v", claim, err)
	}
	if claim, _ = es.ClaimIntent(second, "worker-2"); claim != nil {
		t.Fatal("second claim must lose")
	}

	finding, err := es.AddNode(KindFinding, map[string]any{"vulnclass": "idor", "severity": "high"},
		9, "confirmed", "worker-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := es.Link(second, RelYields, finding); err != nil {
		t.Fatal(err)
	}
	if err := es.Link(finding, RelProves, goal); err != nil {
		t.Fatal(err)
	}
	if err := es.SetNodeState(goal, "met"); err != nil {
		t.Fatal(err)
	}

	nodes, edges, err := es.FindingLineage(finding)
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 2 || len(edges) != 1 || edges[0].From != second ||
		edges[0].To != finding || edges[0].Rel != RelYields {
		t.Fatalf("lineage nodes=%+v edges=%+v", nodes, edges)
	}
	for _, node := range nodes {
		if node.ID == goal {
			t.Fatal("downstream goal must not be part of the lineage")
		}
	}

	stepID, err := es.AppendActivity(Activity{Worker: "worker-1", Kind: "tool_use",
		Tool: "Bash", Summary: "ran curl", Detail: "full output"})
	if err != nil {
		t.Fatal(err)
	}
	steps, cursor, err := es.ActivityList(nil, 0, 100)
	if err != nil || len(steps) != 1 || cursor != stepID {
		t.Fatalf("activity list: steps=%d cursor=%d err=%v", len(steps), cursor, err)
	}
	if detail, err := es.ActivityDetail(stepID); err != nil || detail != "full output" {
		t.Fatalf("detail=%q err=%v", detail, err)
	}
	if more, _, err := es.ActivityList(nil, cursor, 100); err != nil || len(more) != 0 {
		t.Fatalf("incremental poll: %d err=%v", len(more), err)
	}

	stats, err := es.Stats()
	if err != nil {
		t.Fatal(err)
	}
	if stats[KindIntent] != 2 || stats[KindGoal] != 1 || stats[KindFinding] != 1 {
		t.Fatalf("stats=%+v", stats)
	}

	if err := es.UpdateGoalPayload(goal, "new text", "authz"); err != nil {
		t.Fatal(err)
	}
	updated, err := es.GetNode(goal)
	if err != nil || updated == nil {
		t.Fatalf("goal read: %+v %v", updated, err)
	}
	var payload map[string]string
	if err := json.Unmarshal(updated.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["text"] != "new text" || payload["vulnclass"] != "authz" {
		t.Fatalf("payload=%s", updated.Payload)
	}
	if err := es.UpdateGoalPayload(second, "x", ""); err == nil {
		t.Fatal("updating an intent as goal must fail")
	}
	if err := es.DeleteGoal(goal); err != nil {
		t.Fatal(err)
	}
	if err := es.DeleteGoal(goal); err == nil {
		t.Fatal("deleting a missing goal must fail")
	}
	if _, err := d.Query(`SELECT 1`); err != nil {
		t.Fatal(err)
	}
}

func TestIntentPauseResumeAndCancelCleanup(t *testing.T) {
	d, es := openExploration(t, "control cleanup", "worker control")

	assetID, err := d.Assets().UpsertRootDomain(UpsertRootDomainReq{
		Domain: fmt.Sprintf("cancel-intent-%d.invalid", es.ID()),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM assets WHERE id=$1`, assetID) })

	other, err := es.AddIntent(map[string]any{"summary": "keep"}, 1, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	target, err := es.AddIntent(map[string]any{"summary": "cancel"}, 10, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if claim, err := es.ClaimIntent(target, "worker"); err != nil || claim == nil {
		t.Fatalf("claim: %v %v", claim, err)
	}
	if err := es.SetIntentState(target, "paused"); err != nil {
		t.Fatal(err)
	}
	if frontier, err := es.Frontier(10); err != nil {
		t.Fatal(err)
	} else {
		for _, node := range frontier {
			if node.ID == target {
				t.Fatal("paused intent entered the frontier")
			}
		}
	}
	if claim, _ := es.ClaimIntent(target, "other"); claim != nil {
		t.Fatal("paused intent was claimed")
	}
	if err := es.SetIntentState(target, "open"); err != nil {
		t.Fatal(err)
	}
	if claim, err := es.ClaimIntent(target, "worker"); err != nil || claim == nil {
		t.Fatalf("resume claim: %v %v", claim, err)
	}
	if err := es.SetIntentState(target, "paused"); err != nil {
		t.Fatal(err)
	}

	fact, err := es.AddNode(KindFact, map[string]any{"summary": "remove fact"}, 0,
		"confirmed", "worker", []int64{assetID})
	if err != nil {
		t.Fatal(err)
	}
	finding, err := es.AddNode(KindFinding, map[string]any{"summary": "remove finding"}, 0,
		"confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	keptFact, err := es.AddNode(KindFact, map[string]any{"summary": "keep fact"}, 0,
		"confirmed", "other", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range []int64{fact, finding} {
		if err := es.Link(target, RelYields, node); err != nil {
			t.Fatal(err)
		}
	}
	findingRow, err := es.AddStandaloneFinding(0, finding, "test", "cancelled finding",
		SeverityHigh, "summary", "evidence", "worker", []int64{assetID})
	if err != nil {
		t.Fatal(err)
	}
	removedActivity, err := es.AppendActivity(Activity{NodeID: &target, Worker: "worker",
		Kind: "result", Summary: "remove"})
	if err != nil {
		t.Fatal(err)
	}
	keptActivity, err := es.AppendActivity(Activity{NodeID: &other, Worker: "other",
		Kind: "result", Summary: "keep"})
	if err != nil {
		t.Fatal(err)
	}

	cleanup, err := es.CancelIntent(target)
	if err != nil {
		t.Fatal(err)
	}
	if cleanup != (IntentCleanup{Intents: 1, Facts: 1, Findings: 1, Activities: 1}) {
		t.Fatalf("cleanup=%+v", cleanup)
	}
	for _, nodeID := range []int64{target, fact, finding} {
		if node, err := es.GetNode(nodeID); err != nil || node != nil {
			t.Fatalf("node %d survived: %+v %v", nodeID, node, err)
		}
	}
	for _, nodeID := range []int64{other, keptFact} {
		if node, err := es.GetNode(nodeID); err != nil || node == nil {
			t.Fatalf("node %d removed: %+v %v", nodeID, node, err)
		}
	}
	assertCount := func(query string, want int, args ...any) {
		t.Helper()
		var got int
		if err := d.QueryRow(query, args...).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("%s = %d, want %d", query, got, want)
		}
	}
	assertCount(`SELECT COUNT(*) FROM findings WHERE id=$1`, 0, findingRow)
	assertCount(`SELECT COUNT(*) FROM activity WHERE id=$1`, 0, removedActivity)
	assertCount(`SELECT COUNT(*) FROM activity WHERE id=$1`, 1, keptActivity)
	assertCount(`SELECT COUNT(*) FROM exploration_edges WHERE exploration_id=$1
AND (src_id=$2 OR dst_id=$2)`, 0, es.ID(), target)
	assertCount(`SELECT COUNT(*) FROM exploration_anchors WHERE node_id=$1`, 0, fact)
	assertCount(`SELECT COUNT(*) FROM assets WHERE id=$1`, 1, assetID)
	if _, err := es.CancelIntent(target); err == nil {
		t.Fatal("second cancellation must fail")
	}
}

func TestNodesPageQueryMatchesID(t *testing.T) {
	_, es := openExploration(t, "id search", "find nodes")
	target, err := es.AddNode(KindFact, map[string]any{"summary": "needle-alpha"}, 0,
		"confirmed", "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := es.AddNode(KindFact, map[string]any{"summary": "unrelated-beta"}, 0,
		"confirmed", "b", nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, query := range []string{fmt.Sprint(target), "#" + fmt.Sprint(target), "needle-alpha"} {
		nodes, total, err := es.NodesPage(NodeFilter{Query: query}, 1, 50)
		if err != nil {
			t.Fatal(err)
		}
		if total != 1 || len(nodes) != 1 || nodes[0].ID != target {
			t.Fatalf("q=%q total=%d nodes=%+v", query, total, nodes)
		}
	}
	nodes, total, err := es.NodesPage(NodeFilter{Query: fmt.Sprint(target + other + 1000)}, 1, 50)
	if err != nil || total != 0 || len(nodes) != 0 {
		t.Fatalf("missing id: total=%d nodes=%+v err=%v", total, nodes, err)
	}

	nodes, total, err = es.NodesPage(NodeFilter{Kinds: []string{KindFact}, Asc: true}, 1, 1)
	if err != nil || total != 2 || len(nodes) != 1 || nodes[0].ID != target {
		t.Fatalf("ascending page: total=%d nodes=%+v err=%v", total, nodes, err)
	}
}

func TestMainSessionsAndActivityMaxID(t *testing.T) {
	_, es := openExploration(t, "sessions", "segments")

	if seg, err := es.CurrentMainSeg(); err != nil || seg != 0 {
		t.Fatalf("initial segment=%d err=%v", seg, err)
	}
	first, err := es.NewMainSession()
	if err != nil || first.Seq != 1 {
		t.Fatalf("first session=%+v err=%v", first, err)
	}
	second, err := es.NewMainSession()
	if err != nil || second.Seq != 2 {
		t.Fatalf("second session=%+v err=%v", second, err)
	}
	sessions, err := es.ListMainSessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 3 || sessions[0].Seq != 2 || sessions[1].Seq != 1 || sessions[2].Seq != 0 {
		t.Fatalf("sessions=%+v", sessions)
	}
	if seg, err := es.CurrentMainSeg(); err != nil || seg != 2 {
		t.Fatalf("current segment=%d err=%v", seg, err)
	}

	firstStep, _ := es.AppendActivity(Activity{Worker: "mainagent", Kind: "text", MainSeg: &first.Seq})
	secondStep, _ := es.AppendActivity(Activity{Worker: "mainagent", Kind: "text", MainSeg: &second.Seq})
	maxID, err := es.ActivityMaxID()
	if err != nil || maxID != secondStep {
		t.Fatalf("max id=%d err=%v", maxID, err)
	}
	page, _, err := es.ActivityPage(ActivitySessionFilter{Main: true, MainSeg: &first.Seq}, 0, 10)
	if err != nil || len(page) != 1 || page[0].ID != firstStep {
		t.Fatalf("segment page=%+v err=%v", page, err)
	}
	page, _, err = es.ActivityPage(ActivitySessionFilter{Main: true}, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 0 {
		t.Fatalf("segment zero must not include explicit segments: %+v", page)
	}
}
