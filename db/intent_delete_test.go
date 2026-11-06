// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import "testing"

func mustIntent(t *testing.T, es *ExplorationStore, summary string) int64 {
	t.Helper()
	id, err := es.AddIntent(map[string]any{"summary": summary}, 1, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func mustNode(t *testing.T, es *ExplorationStore, kind, summary string) int64 {
	t.Helper()
	id, err := es.AddNode(kind, map[string]any{"summary": summary}, 1, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func mustLink(t *testing.T, es *ExplorationStore, from int64, rel string, to int64) {
	t.Helper()
	if err := es.Link(from, rel, to); err != nil {
		t.Fatal(err)
	}
}

func nodeGone(t *testing.T, es *ExplorationStore, id int64) bool {
	t.Helper()
	node, err := es.GetNode(id)
	if err != nil {
		t.Fatal(err)
	}
	return node == nil
}

func TestSoftDeleteIntent(t *testing.T) {
	_, es := openExploration(t, "soft delete", "soft delete")

	intent := mustIntent(t, es, "intent to delete")
	if err := es.SetIntentState(intent, "paused"); err != nil {
		t.Fatal(err)
	}
	summary, err := es.SoftDeleteIntent(intent, "wrong direction")
	if err != nil || summary != "intent to delete" {
		t.Fatalf("summary=%q err=%v", summary, err)
	}
	node, err := es.GetNode(intent)
	if err != nil || node == nil {
		t.Fatalf("soft delete removed the node: %+v %v", node, err)
	}
	if node.State != StateIntentDeleted || node.DeleteReason != "wrong direction" {
		t.Fatalf("state=%q reason=%q", node.State, node.DeleteReason)
	}

	open := mustIntent(t, es, "open intent")
	if _, err := es.SoftDeleteIntent(open, "no longer needed"); err != nil {
		t.Fatalf("open soft delete: %v", err)
	}
	if node, _ = es.GetNode(open); node == nil || node.State != StateIntentDeleted {
		t.Fatalf("open node=%+v", node)
	}

	if _, err := es.SoftDeleteIntent(intent, "again"); err == nil {
		t.Fatal("already deleted intent was deleted twice")
	}
	missing := mustIntent(t, es, "missing")
	if err := es.SetIntentState(missing, "done"); err != nil {
		t.Fatal(err)
	}
	if _, err := es.SoftDeleteIntent(missing, "done"); err == nil {
		t.Fatal("done intent must not soft delete")
	}
}

func TestHardDeleteCascadesExclusiveDescendants(t *testing.T) {
	_, es := openExploration(t, "hard cascade", "cascade delete")

	intent1 := mustIntent(t, es, "root")
	fact1 := mustNode(t, es, KindFact, "fact1")
	mustLink(t, es, intent1, RelYields, fact1)
	intent2 := mustIntent(t, es, "derived")
	mustLink(t, es, fact1, RelDerivedFrom, intent2)
	fact2 := mustNode(t, es, KindFact, "fact2")
	mustLink(t, es, intent2, RelYields, fact2)

	cleanup, err := es.CancelIntent(intent1)
	if err != nil {
		t.Fatal(err)
	}
	if cleanup != (IntentCleanup{Intents: 2, Facts: 2}) {
		t.Fatalf("cleanup=%+v", cleanup)
	}
	for _, id := range []int64{intent1, fact1, intent2, fact2} {
		if !nodeGone(t, es, id) {
			t.Fatalf("node %d survived", id)
		}
	}
}

func TestHardDeletePreservesSharedAndGoal(t *testing.T) {
	_, es := openExploration(t, "hard preserve", "keep shared")
	goal, err := es.AddGoal(map[string]any{"text": "backend"}, "human")
	if err != nil {
		t.Fatal(err)
	}
	intent1 := mustIntent(t, es, "delete")
	intentX := mustIntent(t, es, "bypass")
	finding := mustNode(t, es, KindFinding, "vuln")
	mustLink(t, es, intent1, RelYields, finding)
	mustLink(t, es, finding, RelProves, goal)
	shared := mustNode(t, es, KindFact, "shared")
	mustLink(t, es, intent1, RelYields, shared)
	mustLink(t, es, intentX, RelYields, shared)
	intent2 := mustIntent(t, es, "derived")
	mustLink(t, es, shared, RelDerivedFrom, intent2)

	cleanup, err := es.CancelIntent(intent1)
	if err != nil {
		t.Fatal(err)
	}
	if cleanup != (IntentCleanup{Intents: 1, Findings: 1}) {
		t.Fatalf("cleanup=%+v", cleanup)
	}
	if !nodeGone(t, es, intent1) || !nodeGone(t, es, finding) {
		t.Fatal("exclusive nodes survived")
	}
	for _, id := range []int64{goal, intentX, shared, intent2} {
		if nodeGone(t, es, id) {
			t.Fatalf("protected/shared node %d removed", id)
		}
	}
}

func TestDiscardOpenIntent(t *testing.T) {
	_, es := openExploration(t, "admission rollback", "discard")
	intent := mustIntent(t, es, "rollback")
	step, err := es.AppendActivity(Activity{NodeID: &intent, Worker: "worker", Kind: "text"})
	if err != nil {
		t.Fatal(err)
	}
	if err := es.DiscardOpenIntent(intent); err != nil {
		t.Fatal(err)
	}
	if !nodeGone(t, es, intent) {
		t.Fatal("discarded intent survived")
	}
	var steps int
	if err := es.db.QueryRow(`SELECT COUNT(*) FROM activity WHERE id=$1`, step).Scan(&steps); err != nil {
		t.Fatal(err)
	}
	if steps != 0 {
		t.Fatal("discard left activity behind")
	}

	claimed := mustIntent(t, es, "claimed")
	if claim, err := es.ClaimIntent(claimed, "worker"); err != nil || claim == nil {
		t.Fatalf("claim: %v %v", claim, err)
	}
	if err := es.DiscardOpenIntent(claimed); err == nil {
		t.Fatal("running intent must not discard")
	}
	if nodeGone(t, es, claimed) {
		t.Fatal("running intent removed by discard")
	}
}
