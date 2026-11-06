// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"testing"

	"github.com/itskaism/kudeta/db"
)

func cgIntent(id int64, state string) cgNode {
	return cgNode{ID: id, Kind: db.KindIntent, State: state}
}

func cgFact(id int64) cgNode { return cgNode{ID: id, Kind: db.KindFact, State: "confirmed"} }

func cgLink(from, to int64, rel string) cgEdge { return cgEdge{From: from, Rel: rel, To: to} }

// A live descendant keeps its whole ancestor chain hot; an unrelated dead leaf
// stays cold and remains a singleton.
func TestColdGraph_LiveBranchKeepsAncestorsHot(t *testing.T) {
	g := newColdGraph(
		[]cgNode{cgIntent(1, "done"), cgIntent(2, "done"), cgFact(3), cgIntent(4, "running")},
		[]cgEdge{
			cgLink(1, 2, db.RelDerivedFrom),
			cgLink(2, 3, db.RelYields),
			cgLink(2, 4, db.RelDerivedFrom),
		},
	)
	hot := g.hotSet()
	for _, id := range []int64{1, 2, 4} {
		if !hot[id] {
			t.Fatalf("node %d must be hot through live intent 4", id)
		}
	}
	if hot[3] {
		t.Fatal("dead leaf 3 must not be hot")
	}
	cold := g.structuralCold(hot)
	if len(cold) != 1 || !cold[3] {
		t.Fatalf("only node 3 is structurally cold, got %v", cold)
	}
}

// Once every intent is settled the connected chain becomes one foldable block.
func TestColdGraph_SettledChainIsOneBlock(t *testing.T) {
	g := newColdGraph(
		[]cgNode{cgIntent(1, "done"), cgIntent(2, "done"), cgFact(3), cgIntent(4, "done")},
		[]cgEdge{
			cgLink(1, 2, db.RelDerivedFrom),
			cgLink(2, 3, db.RelYields),
			cgLink(2, 4, db.RelDerivedFrom),
		},
	)
	if hot := g.hotSet(); len(hot) != 0 {
		t.Fatalf("a fully settled graph has no hot nodes, got %v", hot)
	}
	stamps := map[int64]*int64{1: new(int64(1)), 2: new(int64(1)), 3: new(int64(1)), 4: new(int64(1))}
	eligible := g.eligibleCold(g.structuralCold(g.hotSet()), stamps, 100, defaultColdParams())
	if len(eligible) != 4 {
		t.Fatalf("all four nodes must be eligible, got %v", eligible)
	}
	blocks := g.group(eligible, defaultColdParams())
	if len(blocks) != 1 || len(blocks[0].Members) != 4 {
		t.Fatalf("expected one four-member block, got %+v", blocks)
	}
}

// Rounds are counted from the first cold stamp, so a fresh stamp is debounced.
func TestColdGraph_Debounce(t *testing.T) {
	g := newColdGraph(
		[]cgNode{cgIntent(1, "done"), cgFact(2)},
		[]cgEdge{cgLink(1, 2, db.RelYields)},
	)
	cold := g.structuralCold(g.hotSet())
	stamps := map[int64]*int64{1: new(int64(98)), 2: new(int64(98))}
	if got := g.eligibleCold(cold, stamps, 100, defaultColdParams()); len(got) != 0 {
		t.Fatalf("two rounds is below R=6, got %v", got)
	}
	if got := g.eligibleCold(cold, stamps, 104, defaultColdParams()); len(got) != 2 {
		t.Fatalf("six rounds must make both eligible, got %v", got)
	}
}

// Flat leaves whose only parent is a hot hub are rescued into one block; the hub
// is context, not a member.
func TestColdGraph_SharedParentRescuesFanout(t *testing.T) {
	nodes := []cgNode{cgIntent(50, "exhausted"), cgIntent(77, "running")}
	edges := []cgEdge{cgLink(50, 77, db.RelDerivedFrom)}
	for id := int64(51); id <= 54; id++ {
		nodes = append(nodes, cgFact(id))
		edges = append(edges, cgLink(50, id, db.RelYields))
	}
	g := newColdGraph(nodes, edges)
	hot := g.hotSet()
	if !hot[50] || !hot[77] {
		t.Fatal("hub 50 and live descendant 77 must be hot")
	}
	cold := g.structuralCold(hot)
	stamps := map[int64]*int64{}
	for id := int64(51); id <= 54; id++ {
		stamps[id] = new(int64(1))
	}
	blocks := g.group(g.eligibleCold(cold, stamps, 100, defaultColdParams()), defaultColdParams())
	if len(blocks) != 1 {
		t.Fatalf("shared parent must yield one block, got %+v", blocks)
	}
	if len(blocks[0].Members) != 4 {
		t.Fatalf("block must hold all four leaves, got %v", blocks[0].Members)
	}
	if len(blocks[0].Anchors) != 1 || blocks[0].Anchors[0] != 50 {
		t.Fatalf("hub 50 must be the only anchor, got %v", blocks[0].Anchors)
	}
	for _, member := range blocks[0].Members {
		if member == 50 {
			t.Fatal("anchor must not also be a member")
		}
	}
}

// One cold leaf under a hot parent is a genuine singleton.
func TestColdGraph_LoneChildStaysSingleton(t *testing.T) {
	g := newColdGraph(
		[]cgNode{cgIntent(50, "running"), cgIntent(77, "running"), cgFact(51)},
		[]cgEdge{cgLink(50, 77, db.RelDerivedFrom), cgLink(50, 51, db.RelYields)},
	)
	cold := g.structuralCold(g.hotSet())
	blocks := g.group(g.eligibleCold(cold, map[int64]*int64{51: new(int64(1))}, 100, defaultColdParams()), defaultColdParams())
	if len(blocks) != 0 {
		t.Fatalf("a lone cold child must not fold, got %+v", blocks)
	}
}

// Signatures are deterministic and change for member and anchor versions.
func TestColdGraph_SignatureTracksVersions(t *testing.T) {
	b := block{Members: []int64{12, 28, 41}, Anchors: []int64{50}}
	versions := map[int64]int{12: 0, 28: 0, 41: 0, 50: 0}
	base := blockSignature(b, versions)
	if base != blockSignature(block{Members: []int64{12, 28, 41}, Anchors: []int64{50}}, versions) {
		t.Fatal("signature must be deterministic")
	}
	if base == blockSignature(b, map[int64]int{12: 0, 28: 1, 41: 0, 50: 0}) {
		t.Fatal("a member version bump must change the signature")
	}
	if base == blockSignature(b, map[int64]int{12: 0, 28: 0, 41: 0, 50: 1}) {
		t.Fatal("an anchor version bump must change the signature")
	}
}

// Stamps are set once on first cooling and cleared on revival.
func TestColdGraph_StampOps(t *testing.T) {
	ops := computeStampOps(
		map[int64]bool{1: true, 2: true},
		map[int64]*int64{2: new(int64(5)), 3: new(int64(4))},
		10,
	)
	got := map[int64]stampOp{}
	for _, op := range ops {
		got[op.ID] = op
	}
	if op, ok := got[1]; !ok || !op.Set || op.Round != 10 {
		t.Fatalf("node 1 must be stamped at round 10, got %+v", got[1])
	}
	if _, ok := got[2]; ok {
		t.Fatal("an existing stamp must not move")
	}
	if op, ok := got[3]; !ok || op.Set {
		t.Fatalf("revived node 3 must be cleared, got %+v", got[3])
	}
}

// Compression input lists members, sorted internal lineage and anchor context in
// one stable rendering.
func TestColdGraph_CompressionInput(t *testing.T) {
	g := newColdGraph(
		[]cgNode{cgIntent(1, "done"), cgFact(2), cgFact(3)},
		[]cgEdge{cgLink(1, 2, db.RelYields), cgLink(1, 3, db.RelYields)},
	)
	nodes := map[int64]*db.Node{
		1: {ID: 1, Kind: db.KindIntent, State: "done", Payload: []byte(`{"summary":"root"}`)},
		2: {ID: 2, Kind: db.KindFact, State: "confirmed", Payload: []byte(`{"text":"alpha","confidence":"observed"}`)},
		3: {ID: 3, Kind: db.KindFact, State: "confirmed", Payload: []byte(`{"text":"beta"}`)},
	}
	got := buildCompressionInput(g, block{Members: []int64{1, 2, 3}, Anchors: []int64{1}}, nodes)
	want := "[Member nodes (to be compressed)]:\n" +
		"- #1 [intent/done] root\n" +
		"- #2 [fact/confirmed] alpha (confidence=observed)\n" +
		"- #3 [fact/confirmed] beta\n" +
		"\n[Lineage edges between members (parent→child)]:\n" +
		"- #1 yields/derives→ #2\n" +
		"- #1 yields/derives→ #3\n" +
		"\n[Common parents / context anchors (not members; only used to understand which intent these results were explored from)]:\n" +
		"- #1 [done] root\n"
	if got != want {
		t.Fatalf("compression input mismatch:\n got %q\nwant %q", got, want)
	}
}

// Digest payloads split member ids and carry anchors, generation and signature.
func TestColdGraph_DigestPayload(t *testing.T) {
	nodes := map[int64]*db.Node{
		1: {ID: 1, Kind: db.KindIntent},
		2: {ID: 2, Kind: db.KindFact},
	}
	payload := digestPayload("body", block{Members: []int64{1, 2}, Anchors: []int64{9}}, nodes, 3, "sig")
	members := payload["member_ids"].(map[string]any)
	if intents := members["intents"].([]int64); len(intents) != 1 || intents[0] != 1 {
		t.Fatalf("intent ids wrong: %v", intents)
	}
	if facts := members["facts"].([]int64); len(facts) != 1 || facts[0] != 2 {
		t.Fatalf("fact ids wrong: %v", facts)
	}
	if payload["generation"] != 3 || payload["signature"] != "sig" || payload["body"] != "body" {
		t.Fatalf("scalar payload fields wrong: %v", payload)
	}
}
