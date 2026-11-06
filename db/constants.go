// SPDX-License-Identifier: AGPL-3.0-or-later

package db

// Node kinds stored in exploration_nodes.kind.
const (
	KindBegin   = "begin"   // legacy task root; new tasks seed a KindFact with StateOrigin
	KindGoal    = "goal"    // task objective
	KindIntent  = "intent"  // exploration direction produced by the planner
	KindFact    = "fact"    // worker conclusion, including negative results
	KindFinding = "finding" // confirmed vulnerability, unlike a plain fact
	KindHint    = "hint"
	KindDigest  = "digest" // lossless fold of cold nodes; members stay addressable by id
)

// Digest states. A digest renders while active; compaction retires the merged
// segment to superseded and moves its covers edges to the replacement.
const (
	StateDigestActive     = "active"
	StateDigestSuperseded = "superseded"
)

// StateOrigin marks the task's root fact: the graph origin every intent traces
// back to. Worker facts use "confirmed", so the states never collide.
const StateOrigin = "origin"

// StateIntentDeleted is the user-delete soft state: the intent leaves the
// frontier while node and lineage stay; delete_reason holds the reason.
const StateIntentDeleted = "deleted"

// Edge relations stored in exploration_edges.rel. covers points from a digest
// to a folded member and is the source of truth for that membership.
const (
	RelSpawns      = "spawns"
	RelDerivedFrom = "derived_from"
	RelYields      = "yields"
	RelProves      = "proves"
	RelCovers      = "covers"
)
