// SPDX-License-Identifier: AGPL-3.0-or-later
// Pure hot/cold analysis, connectivity grouping and digest signatures.

package agent

// The cold-digest algorithms live here without DB or LLM dependencies. Callers
// translate store rows into cgNode/cgEdge and pass stamps and content versions
// alongside. All edges point parent→child, whatever the relation.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"

	"github.com/itskaism/kudeta/db"
)

// cgNode is the minimal node shape these algorithms need.
type cgNode struct {
	ID    int64
	Kind  string
	State string
}

// cgEdge is one exploration edge; From is upstream, To is downstream.
type cgEdge struct {
	From int64
	Rel  string
	To   int64
}

// coldParams tunes debounce and minimum block size.
type coldParams struct {
	R int
	K int
}

func defaultColdParams() coldParams { return coldParams{R: 6, K: 2} }

// coldGraph holds both adjacency directions. Digest nodes and covers edges are
// derived view data and never participate in causality or grouping.
type coldGraph struct {
	nodes    map[int64]cgNode
	children map[int64][]int64
	parents  map[int64][]int64
}

func newColdGraph(nodes []cgNode, edges []cgEdge) *coldGraph {
	g := &coldGraph{
		nodes:    make(map[int64]cgNode, len(nodes)),
		children: map[int64][]int64{},
		parents:  map[int64][]int64{},
	}
	for _, n := range nodes {
		g.nodes[n.ID] = n
	}
	for _, e := range edges {
		if e.Rel == db.RelCovers {
			continue
		}
		if _, ok := g.nodes[e.From]; !ok {
			continue
		}
		if _, ok := g.nodes[e.To]; !ok {
			continue
		}
		g.children[e.From] = append(g.children[e.From], e.To)
		g.parents[e.To] = append(g.parents[e.To], e.From)
	}
	return g
}

// isLiveIntent reports an intent that can still produce work. Paused intents
// count as live because they may resume; everything else is settled.
func isLiveIntent(n cgNode) bool {
	if n.Kind != db.KindIntent {
		return false
	}
	switch n.State {
	case "open", "running", "paused":
		return true
	}
	return false
}

// foldableKind limits folding to facts and (settled) intents.
func foldableKind(kind string) bool { return kind == db.KindIntent || kind == db.KindFact }

// hotSet marks every ancestor of a live intent, every live intent itself, and
// every direct child of a live intent. The walk is iterative so deep chains and
// cycles are safe.
func (g *coldGraph) hotSet() map[int64]bool {
	hot := map[int64]bool{}
	var stack []int64
	for _, n := range g.nodes {
		if isLiveIntent(n) {
			stack = append(stack, n.ID)
		}
	}
	for len(stack) > 0 {
		id := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if hot[id] {
			continue
		}
		hot[id] = true
		stack = append(stack, g.parents[id]...)
	}
	for _, n := range g.nodes {
		if !isLiveIntent(n) {
			continue
		}
		for _, child := range g.children[n.ID] {
			hot[child] = true
		}
	}
	return hot
}

// structuralCold is every foldable node outside the hot set, before debounce.
func (g *coldGraph) structuralCold(hot map[int64]bool) map[int64]bool {
	cold := map[int64]bool{}
	for id, n := range g.nodes {
		if foldableKind(n.Kind) && !hot[id] {
			cold[id] = true
		}
	}
	return cold
}

// stampOp sets or clears one cold_since_round stamp.
type stampOp struct {
	ID    int64
	Set   bool
	Round int64
}

// computeStampOps stamps first-time cold nodes at roundNo and clears stamps on
// nodes that are no longer cold. An existing stamp is never moved, preserving
// continuous-cold duration. Ops are sorted by id.
func computeStampOps(structCold map[int64]bool, coldSince map[int64]*int64, roundNo int64) []stampOp {
	var ops []stampOp
	cold := make(map[int64]bool, len(structCold))
	for id := range structCold {
		cold[id] = true
		if coldSince[id] == nil {
			ops = append(ops, stampOp{ID: id, Set: true, Round: roundNo})
		}
	}
	for id, stamp := range coldSince {
		if stamp != nil && !cold[id] {
			ops = append(ops, stampOp{ID: id})
		}
	}
	sort.Slice(ops, func(i, j int) bool { return ops[i].ID < ops[j].ID })
	return ops
}

// eligibleCold keeps cold nodes whose stamp has aged at least R rounds. An
// unstamped or recently cooled node waits, biasing toward the hot region.
func (g *coldGraph) eligibleCold(structCold map[int64]bool, coldSince map[int64]*int64, roundNo int64, p coldParams) map[int64]bool {
	out := map[int64]bool{}
	for id := range structCold {
		stamp := coldSince[id]
		if stamp != nil && roundNo-*stamp >= int64(p.R) {
			out[id] = true
		}
	}
	return out
}

// block is one prospective digest: members to cover plus external parents kept
// only as compression context.
type block struct {
	Members []int64
	Anchors []int64
}

// group partitions cold nodes into foldable blocks. Real cold↔cold edges join
// first. Remaining singletons sharing a real parent join second, rescuing flat
// fan-outs under a hot hub without disturbing existing multi-node components.
// Components below K are dropped. Members, anchors and blocks are sorted.
func (g *coldGraph) group(set map[int64]bool, p coldParams) []block {
	uf := newUnionFind(set)
	for from := range set {
		for _, to := range g.children[from] {
			if set[to] {
				uf.union(from, to)
			}
		}
	}
	byParent := map[int64][]int64{}
	for _, ids := range uf.components() {
		if len(ids) != 1 {
			continue
		}
		child := ids[0]
		for _, parent := range g.parents[child] {
			if g.nodes[parent].Kind == db.KindDigest {
				continue
			}
			byParent[parent] = append(byParent[parent], child)
		}
	}
	for _, siblings := range byParent {
		for i := 1; i < len(siblings); i++ {
			uf.union(siblings[0], siblings[i])
		}
	}

	var blocks []block
	for _, ids := range uf.components() {
		if len(ids) < p.K {
			continue
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		members := make(map[int64]bool, len(ids))
		for _, id := range ids {
			members[id] = true
		}
		anchorSet := map[int64]bool{}
		for _, id := range ids {
			for _, parent := range g.parents[id] {
				if members[parent] {
					continue
				}
				pn, ok := g.nodes[parent]
				if !ok || pn.Kind == db.KindDigest {
					continue
				}
				anchorSet[parent] = true
			}
		}
		anchors := make([]int64, 0, len(anchorSet))
		for id := range anchorSet {
			anchors = append(anchors, id)
		}
		sort.Slice(anchors, func(i, j int) bool { return anchors[i] < anchors[j] })
		blocks = append(blocks, block{Members: ids, Anchors: anchors})
	}
	sort.Slice(blocks, func(i, j int) bool { return blocks[i].Members[0] < blocks[j].Members[0] })
	return blocks
}

// blockSignature hashes sorted members and anchors with content versions, so
// unchanged blocks can reuse a digest body and changed ones recompress.
func blockSignature(b block, contentVer map[int64]int) string {
	h := sha256.New()
	for _, id := range b.Members {
		fmt.Fprintf(h, "m:%d:%d;", id, contentVer[id])
	}
	for _, id := range b.Anchors {
		fmt.Fprintf(h, "a:%d:%d;", id, contentVer[id])
	}
	return hex.EncodeToString(h.Sum(nil))
}

type unionFind struct{ parent map[int64]int64 }

func newUnionFind(set map[int64]bool) *unionFind {
	uf := &unionFind{parent: make(map[int64]int64, len(set))}
	for id := range set {
		uf.parent[id] = id
	}
	return uf
}

func (u *unionFind) find(x int64) int64 {
	for u.parent[x] != x {
		u.parent[x] = u.parent[u.parent[x]]
		x = u.parent[x]
	}
	return x
}

func (u *unionFind) union(a, b int64) {
	ra, rb := u.find(a), u.find(b)
	if ra != rb {
		u.parent[ra] = rb
	}
}

func (u *unionFind) components() map[int64][]int64 {
	out := map[int64][]int64{}
	for id := range u.parent {
		root := u.find(id)
		out[root] = append(out[root], id)
	}
	return out
}
