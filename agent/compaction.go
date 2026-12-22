// SPDX-License-Identifier: AGPL-3.0-or-later
// Background compaction of cold exploration nodes into digests.

package agent

// Compaction has two paths. maintain is synchronous bookkeeping on every planner
// round: advance the round, recompute hot/cold and update stamps. minor and
// major run detached: minor folds only the still-uncovered cold set; major
// rebuilds the grouping from source, reuses unchanged bodies and merges changed
// or newly connected blocks. One run per exploration, with a cooldown, and a
// commit-time liveness recheck keep a digest from covering a revived node.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"
	"github.com/itskaism/kudeta/db"
)

// Compactor generates cold-node digests for many explorations.
type Compactor struct {
	prov     llm.Provider
	model    string
	params   coldParams
	n        int
	m        int
	cooldown time.Duration
	maxDur   time.Duration

	mu      sync.Mutex
	running map[int64]bool
	lastRun map[int64]time.Time
}

// NewCompactor builds a compactor using the agent's provider and model. A nil
// compactor is usable as a no-op.
func NewCompactor(prov llm.Provider, model string) *Compactor {
	return &Compactor{
		prov:     prov,
		model:    model,
		params:   defaultColdParams(),
		n:        20,
		m:        8,
		cooldown: 60 * time.Second,
		maxDur:   5 * time.Minute,
		running:  map[int64]bool{},
		lastRun:  map[int64]time.Time{},
	}
}

const maxFoldConcurrency = 3

type maintainSnapshot struct {
	round    int64
	graph    *coldGraph
	nodeByID map[int64]*db.Node
	versions map[int64]int
	stamps   map[int64]*int64
	covered  map[int64]int64
	active   []*db.Node
}

// OnPlannerRound performs the maintain bookkeeping and may start a detached
// compaction when a threshold is reached.
func (c *Compactor) OnPlannerRound(ctx context.Context, ts *db.ExplorationStore) {
	if c == nil || c.prov == nil || ts == nil {
		return
	}
	snap, uncompressed, activeDigests, err := c.maintain(ts)
	if err != nil {
		log.Printf("[compaction] maintain exp=%d: %v", ts.ID(), err)
		return
	}
	needMinor := uncompressed >= c.n
	needMajor := activeDigests >= c.m
	if !needMinor && !needMajor {
		return
	}
	if !c.tryStart(ts.ID()) {
		return
	}
	go func() {
		defer c.finish(ts.ID())
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.maxDur)
		defer cancel()
		// The bare provider call carries no session id; attach a stable one per
		// exploration for session-routing gateways and call attribution.
		bg = transcript.WithSessionID(bg, fmt.Sprintf("exp%d-compactor", ts.ID()))
		if needMajor {
			c.majorWithSnapshot(bg, ts, snap)
			return
		}
		c.minorWithSnapshot(bg, ts, snap)
	}()
}

// maintain advances the round, recomputes stamps, and reports how many eligible
// cold nodes lack a digest and how many active digests exist.
func (c *Compactor) maintain(ts *db.ExplorationStore) (snap *maintainSnapshot, uncompressed, activeDigests int, err error) {
	round, err := ts.BumpRound()
	if err != nil {
		return
	}
	g, nodeByID, versions, err := loadCompressionGraph(ts)
	if err != nil {
		return
	}
	stamps, err := ts.ColdStamps()
	if err != nil {
		return
	}
	structCold := g.structuralCold(g.hotSet())
	ops := computeStampOps(structCold, stamps, round)
	if err = ts.ApplyStampOps(toDBStampOps(ops)); err != nil {
		return
	}
	applyStampsInPlace(stamps, ops)
	eligible := g.eligibleCold(structCold, stamps, round, c.params)
	covered, err := ts.CoveredMembers()
	if err != nil {
		return
	}
	for id := range eligible {
		if _, ok := covered[id]; !ok {
			uncompressed++
		}
	}
	active, err := ts.ActiveDigests()
	if err != nil {
		return
	}
	activeDigests = len(active)
	snap = &maintainSnapshot{
		round:    round,
		graph:    g,
		nodeByID: nodeByID,
		versions: versions,
		stamps:   stamps,
		covered:  covered,
		active:   active,
	}
	return
}

// minor folds only eligible cold nodes that no digest covers yet.
func (c *Compactor) minor(ctx context.Context, ts *db.ExplorationStore) {
	c.minorWithSnapshot(ctx, ts, nil)
}

func (c *Compactor) minorWithSnapshot(ctx context.Context, ts *db.ExplorationStore, snap *maintainSnapshot) {
	var (
		round    int64
		g        *coldGraph
		nodeByID map[int64]*db.Node
		versions map[int64]int
		stamps   map[int64]*int64
		covered  map[int64]int64
		err      error
	)
	if snap != nil {
		round, g, nodeByID, versions, stamps, covered = snap.round, snap.graph, snap.nodeByID, snap.versions, snap.stamps, snap.covered
	} else {
		round, err = ts.RoundNo()
		if err != nil {
			return
		}
		g, nodeByID, versions, err = loadCompressionGraph(ts)
		if err != nil {
			return
		}
		stamps, err = ts.ColdStamps()
		if err != nil {
			return
		}
		covered, err = ts.CoveredMembers()
		if err != nil {
			return
		}
	}
	eligible := g.eligibleCold(g.structuralCold(g.hotSet()), stamps, round, c.params)
	uncovered := map[int64]bool{}
	for id := range eligible {
		if _, ok := covered[id]; !ok {
			uncovered[id] = true
		}
	}
	blocks := g.group(uncovered, c.params)
	if len(blocks) == 0 {
		return
	}
	c.foldBlocksConcurrent(ctx, blocks, func(b block) {
		c.foldBlock(ctx, ts, g, b, nodeByID, versions, c.generationFor(b, nil))
	})
	if active, err := ts.ActiveDigests(); err == nil && len(active) >= c.m {
		c.major(ctx, ts)
	}
}

// major rebuilds the grouping from all eligible nodes, keeps digests whose
// signature still matches, supersedes the rest, and folds new or changed blocks.
func (c *Compactor) major(ctx context.Context, ts *db.ExplorationStore) {
	c.majorWithSnapshot(ctx, ts, nil)
}

func (c *Compactor) majorWithSnapshot(ctx context.Context, ts *db.ExplorationStore, snap *maintainSnapshot) {
	var (
		round    int64
		g        *coldGraph
		nodeByID map[int64]*db.Node
		versions map[int64]int
		stamps   map[int64]*int64
		active   []*db.Node
		err      error
	)
	if snap != nil {
		round, g, nodeByID, versions, stamps, active = snap.round, snap.graph, snap.nodeByID, snap.versions, snap.stamps, snap.active
	} else {
		round, err = ts.RoundNo()
		if err != nil {
			return
		}
		g, nodeByID, versions, err = loadCompressionGraph(ts)
		if err != nil {
			return
		}
		stamps, err = ts.ColdStamps()
		if err != nil {
			return
		}
		active, err = ts.ActiveDigests()
		if err != nil {
			return
		}
	}
	eligible := g.eligibleCold(g.structuralCold(g.hotSet()), stamps, round, c.params)

	activeBySig := map[string]*db.Node{}
	for _, digest := range active {
		sig, _ := digestSigGen(digest)
		activeBySig[sig] = digest
	}
	desired := map[string]bool{}
	var toCreate []block
	for _, b := range g.group(eligible, c.params) {
		sig := blockSignature(b, versions)
		desired[sig] = true
		if _, ok := activeBySig[sig]; !ok {
			toCreate = append(toCreate, b)
		}
	}
	var staleDigests []*db.Node
	for _, digest := range active {
		sig, _ := digestSigGen(digest)
		if !desired[sig] {
			staleDigests = append(staleDigests, digest)
		}
	}
	var failMu sync.Mutex
	failedMembers := map[int64]bool{}
	c.foldBlocksConcurrent(ctx, toCreate, func(b block) {
		if !c.foldBlock(ctx, ts, g, b, nodeByID, versions, c.generationFor(b, active)) {
			failMu.Lock()
			for _, id := range b.Members {
				failedMembers[id] = true
			}
			failMu.Unlock()
		}
	})
	var stale []int64
	for _, digest := range staleDigests {
		if len(failedMembers) > 0 && digestOverlapsMembers(digest, failedMembers) {
			continue
		}
		stale = append(stale, digest.ID)
	}
	if len(stale) > 0 {
		if err := ts.SupersedeDigests(stale); err != nil {
			log.Printf("[compaction] supersede exp=%d: %v", ts.ID(), err)
		}
	}
}

func (c *Compactor) foldBlocksConcurrent(ctx context.Context, blocks []block, fn func(block)) {
	if len(blocks) == 0 {
		return
	}
	sem := make(chan struct{}, maxFoldConcurrency)
	var wg sync.WaitGroup
	for _, b := range blocks {
		if ctx.Err() != nil {
			break
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(blk block) {
			defer wg.Done()
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			fn(blk)
		}(b)
	}
	wg.Wait()
}

func digestOverlapsMembers(digest *db.Node, members map[int64]bool) bool {
	for _, id := range digestMemberIDs(digest) {
		if members[id] {
			return true
		}
	}
	return false
}

// Read versions first so a concurrent edit cannot pair an old body with its
// newer version and pass the publication check.
func loadCompressionGraph(ts *db.ExplorationStore) (*coldGraph, map[int64]*db.Node, map[int64]int, error) {
	versions, err := ts.ContentVersions()
	if err != nil {
		return nil, nil, nil, err
	}
	g, nodes, err := loadColdGraph(ts)
	return g, nodes, versions, err
}

// foldBlock publishes only the exact block the model saw and reports whether
// a replacement digest was persisted.
func (c *Compactor) foldBlock(ctx context.Context, ts *db.ExplorationStore, g *coldGraph, b block, nodeByID map[int64]*db.Node, versions map[int64]int, generation int) bool {
	body, err := c.compress(ctx, g, b, nodeByID)
	if err != nil {
		log.Printf("[compaction] compress exp=%d block=%v: %v", ts.ID(), b.Members, err)
		return false
	}
	payload := digestPayload(body, b, nodeByID, generation, blockSignature(b, versions))
	if _, err := ts.AddDigestChecked(payload, b.Members, versions); err != nil {
		if !errors.Is(err, db.ErrDigestStale) {
			log.Printf("[compaction] add digest exp=%d: %v", ts.ID(), err)
		}
		return false
	}
	return true
}

// generationFor returns 1 for a fresh fold, or one above the highest generation
// of an overlapping active digest for a merge.
func (c *Compactor) generationFor(b block, active []*db.Node) int {
	if len(active) == 0 {
		return 1
	}
	members := make(map[int64]bool, len(b.Members))
	for _, id := range b.Members {
		members[id] = true
	}
	best := 0
	for _, digest := range active {
		_, generation := digestSigGen(digest)
		if generation <= best {
			continue
		}
		for _, id := range digestMemberIDs(digest) {
			if members[id] {
				best = generation
				break
			}
		}
	}
	return best + 1
}

func (c *Compactor) tryStart(expID int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running[expID] {
		return false
	}
	if last, ok := c.lastRun[expID]; ok && time.Since(last) < c.cooldown {
		return false
	}
	c.running[expID] = true
	return true
}

func (c *Compactor) finish(expID int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.running[expID] = false
	c.lastRun[expID] = time.Now()
}

// loadColdGraph reads the whole graph and returns its view plus an id index.
func loadColdGraph(ts *db.ExplorationStore) (*coldGraph, map[int64]*db.Node, error) {
	const allRows = 1 << 30
	nodes, err := ts.Nodes(allRows)
	if err != nil {
		return nil, nil, err
	}
	edges, err := ts.Edges(allRows)
	if err != nil {
		return nil, nil, err
	}
	cgNodes := make([]cgNode, 0, len(nodes))
	byID := make(map[int64]*db.Node, len(nodes))
	for _, n := range nodes {
		cgNodes = append(cgNodes, cgNode{ID: n.ID, Kind: n.Kind, State: n.State})
		byID[n.ID] = n
	}
	cgEdges := make([]cgEdge, 0, len(edges))
	for _, e := range edges {
		cgEdges = append(cgEdges, cgEdge{From: e.From, Rel: e.Rel, To: e.To})
	}
	return newColdGraph(cgNodes, cgEdges), byID, nil
}

func toDBStampOps(ops []stampOp) []db.StampOp {
	out := make([]db.StampOp, len(ops))
	for i, op := range ops {
		out[i] = db.StampOp{ID: op.ID, Set: op.Set, Round: op.Round}
	}
	return out
}

func applyStampsInPlace(stamps map[int64]*int64, ops []stampOp) {
	for _, op := range ops {
		if !op.Set {
			stamps[op.ID] = nil
			continue
		}
		round := op.Round
		stamps[op.ID] = &round
	}
}

// digestPayload creates the digest node payload. Member ids are a restore cache;
// covers edges remain the source of truth.
func digestPayload(body string, b block, nodeByID map[int64]*db.Node, generation int, signature string) map[string]any {
	var facts, intents []int64
	for _, id := range b.Members {
		if n := nodeByID[id]; n != nil && n.Kind == db.KindIntent {
			intents = append(intents, id)
			continue
		}
		facts = append(facts, id)
	}
	return map[string]any{
		"body":       body,
		"member_ids": map[string]any{"facts": facts, "intents": intents},
		"anchor_ids": b.Anchors,
		"generation": generation,
		"signature":  signature,
	}
}

func digestSigGen(n *db.Node) (string, int) {
	var payload struct {
		Signature  string `json:"signature"`
		Generation int    `json:"generation"`
	}
	_ = json.Unmarshal(n.Payload, &payload)
	return payload.Signature, payload.Generation
}

func digestMemberIDs(n *db.Node) []int64 {
	var payload struct {
		MemberIDs struct {
			Facts   []int64 `json:"facts"`
			Intents []int64 `json:"intents"`
		} `json:"member_ids"`
	}
	_ = json.Unmarshal(n.Payload, &payload)
	return append(append([]int64{}, payload.MemberIDs.Facts...), payload.MemberIDs.Intents...)
}

func nodeSummary(n *db.Node) string {
	if n == nil {
		return ""
	}
	var payload map[string]any
	if json.Unmarshal(n.Payload, &payload) != nil {
		return ""
	}
	if summary, ok := payload["summary"].(string); ok {
		return summary
	}
	if text, ok := payload["text"].(string); ok {
		return text
	}
	return ""
}

func nodeConfidence(n *db.Node) string {
	if n == nil {
		return ""
	}
	var payload map[string]any
	if json.Unmarshal(n.Payload, &payload) != nil {
		return ""
	}
	confidence, _ := payload["confidence"].(string)
	return confidence
}

// buildCompressionInput renders members, their internal lineage edges and any
// shared-parent anchors for the compression prompt.
func buildCompressionInput(g *coldGraph, b block, nodeByID map[int64]*db.Node) string {
	members := make(map[int64]bool, len(b.Members))
	for _, id := range b.Members {
		members[id] = true
	}
	var out strings.Builder
	out.WriteString("[Member nodes (to be compressed)]:\n")
	for _, id := range b.Members {
		n := nodeByID[id]
		kind := "fact"
		if n != nil && n.Kind == db.KindIntent {
			kind = "intent"
		}
		state := ""
		if n != nil {
			state = n.State
		}
		fmt.Fprintf(&out, "- #%d [%s/%s] %s", id, kind, state, nodeSummary(n))
		if confidence := nodeConfidence(n); confidence != "" {
			fmt.Fprintf(&out, " (confidence=%s)", confidence)
		}
		out.WriteByte('\n')
	}
	var internal []string
	for _, id := range b.Members {
		for _, child := range g.children[id] {
			if members[child] {
				internal = append(internal, fmt.Sprintf("- #%d yields/derives→ #%d", id, child))
			}
		}
	}
	if len(internal) > 0 {
		out.WriteString("\n[Lineage edges between members (parent→child)]:\n")
		sort.Strings(internal)
		out.WriteString(strings.Join(internal, "\n"))
		out.WriteByte('\n')
	}
	if len(b.Anchors) > 0 {
		out.WriteString("\n[Common parents / context anchors (not members; only used to understand which intent these results were explored from)]:\n")
		for _, id := range b.Anchors {
			n := nodeByID[id]
			state := ""
			if n != nil {
				state = n.State
			}
			fmt.Fprintf(&out, "- #%d [%s] %s\n", id, state, nodeSummary(n))
		}
	}
	return out.String()
}

type compactorVars struct{ DataDir, Now string }

func compactorSystem() string {
	return renderSystem("compactor", compressionSystemPrompt, compactorVars{Now: nowStr()}) + antiSlopCompactNote()
}

// compress makes the body call on the agent's model with thinking disabled.
func (c *Compactor) compress(ctx context.Context, g *coldGraph, b block, nodeByID map[int64]*db.Node) (string, error) {
	ctx, prov := applyRoleEffort(ctx, c.prov, "compactor", "")
	message, _, _, err := prov.Complete(ctx, llm.CompletionRequest{
		System:    []string{compactorSystem()},
		Messages:  []llm.Message{llm.UserText(buildCompressionInput(g, b, nodeByID))},
		MaxTokens: 1500,
		Thinking:  "disabled",
	})
	if err != nil {
		return "", err
	}
	body := strings.TrimSpace(message.Text())
	if body == "" {
		return "", fmt.Errorf("empty body from model")
	}
	return body, nil
}

const compressionSystemPrompt = `You are compressing a group of [interconnected] exploration nodes into one consolidated conclusion (body), so the planner can quickly grasp "what this area has already established".

The input is a connected sub-graph:
- Nodes: each line is the summary (one sentence) of an intent or a fact, with id, kind (intent/fact), state, and confidence (if any).
- Relations: lineage edges between nodes (A derived from B / A yields B), explaining how they chain together.
- If nodes share no direct lineage edge but belong to the same upstream intent (given separately as "common parent #p"), consolidate them as "what this intent (#p) explored"; common parents are only context anchors, not members to compress.

Write the body accordingly:
1. Synthesize, don't enumerate: follow the relations to chain the causality (which fact spawned which intent, which intent produced which conclusion), telling "what this area of exploration concluded". Do not copy each summary verbatim.
2. Preserve distinctions: state differing conclusions separately; don't blend them into one vague sentence.
3. Preserve evidence strength: mark conclusions carrying confidence as observed / inferred; for inferred negative/doubtful conclusions, point out they are only inferences and can be rechecked rather than settled facts.
4. Include ids: annotate each conclusion with its source node ids (e.g. "...(#12,#28)"), so the planner can restore the original nodes by id.
5. State positively, write only what the input contains: no speculation, no judgments absent from the input.
6. Length adapts to content: short when there are few conclusions, long enough when there are many distinct ones, and overall significantly shorter than the sum of all input summaries.

Output only the body text itself.`
