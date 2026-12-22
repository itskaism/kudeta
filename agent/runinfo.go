// SPDX-License-Identifier: AGPL-3.0-or-later
// Run attribution carried on the context into tool assembly.

package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/itskaism/kudeta/db"
)

// RunInfo tells tool assembly which run a call belongs to. Assembly only sees
// (ctx, agentKey) — task, exploration and intent ids ride in tool arguments, not
// in ctx — so code wired at assembly time (the Skill ledger in
// server/assembly.go is the current example) cannot attribute a call to a task
// by itself. A run attaches its RunInfo before AugmentTools and the wiring
// closure captures it, which keeps attribution per-run without threading extra
// parameters through the tool layer. TaskClock follows the same pattern.
//
// The zero value means "unknown"; consumers must treat every field as optional.
type RunInfo struct {
	RunID         string // unique tool-assembly instance; never reused by a resumed run
	AgentKey      string // role selected by the host, not tool arguments
	TaskID        int64  // task registry id; 0 for non-task runs such as chat
	ExplorationID int64  // exploration id; 0 when unknown
	IntentID      int64  // claimed intent of a worker; 0 for planner/mainagent/chat
	SessionID     string // chat conversation id; empty for task runs
	// AgentID/AgentGeneration identify the durable runtime agent that owns this
	// run. They are set only by the engine after a successful claim and are the
	// sole sender identity model tools trust.
	AgentID         int64
	AgentGeneration int64
	// RetestID binds a retest conversation to the finding retest run. It is
	// carried through nested run-info updates so worker/planner sub-runs keep it.
	RetestID int64
	// ToolNames is the executable tool restriction requested at spawn. Empty
	// means the role's full permitted set.
	ToolNames []string
	// ReasoningEffort is an optional per-child reasoning effort override
	// ("low"|"medium"|"high"|"max"); empty inherits the resolved LLM profile.
	ReasoningEffort string
}

// ReasoningEffortFrom returns the per-run reasoning effort override attached
// via RunInfo, or "" when inheriting the profile default.
func ReasoningEffortFrom(ctx context.Context) string {
	return RunInfoFrom(ctx).ReasoningEffort
}

// RuntimeActorFrom returns the model actor carried by the run. A non-positive
// agent id or generation means model tools cannot act.
func RuntimeActorFrom(ctx context.Context) (db.RuntimeActor, bool) {
	ri := RunInfoFrom(ctx)
	if ri.AgentID <= 0 || ri.AgentGeneration <= 0 {
		return db.RuntimeActor{}, false
	}
	return db.RuntimeActor{AgentID: ri.AgentID, Generation: ri.AgentGeneration}, true
}

// explorationID is a nil-tolerant read of a store's exploration id; planner and
// worker runs are driven without a store in tests.
func explorationID(ts *db.ExplorationStore) int64 {
	if ts == nil {
		return 0
	}
	return ts.ID()
}

type runInfoKey struct{}

// WithRunInfo attaches run attribution to ctx. Nested updates keep every base
// field the new value leaves zero, so a child run cannot silently drop the
// task, exploration, retest or agent identity of its parent.
func WithRunInfo(ctx context.Context, ri RunInfo) context.Context {
	base := RunInfoFrom(ctx)
	if ri.RunID == "" {
		ri.RunID = base.RunID
	}
	if ri.AgentKey == "" {
		ri.AgentKey = base.AgentKey
	}
	if ri.TaskID == 0 {
		ri.TaskID = base.TaskID
	}
	if ri.ExplorationID == 0 {
		ri.ExplorationID = base.ExplorationID
	}
	if ri.IntentID == 0 {
		ri.IntentID = base.IntentID
	}
	if ri.SessionID == "" {
		ri.SessionID = base.SessionID
	}
	if ri.AgentID == 0 {
		ri.AgentID = base.AgentID
	}
	if ri.AgentGeneration == 0 {
		ri.AgentGeneration = base.AgentGeneration
	}
	if ri.RetestID == 0 {
		ri.RetestID = base.RetestID
	}
	if len(ri.ToolNames) == 0 {
		ri.ToolNames = base.ToolNames
	}
	if ri.ReasoningEffort == "" {
		ri.ReasoningEffort = base.ReasoningEffort
	}
	return context.WithValue(ctx, runInfoKey{}, ri)

}

// RunInfoFrom reads the attribution; an unattached or nil context yields the zero value.
func RunInfoFrom(ctx context.Context) RunInfo {
	if ctx == nil {
		return RunInfo{}
	}
	if v, ok := ctx.Value(runInfoKey{}).(RunInfo); ok {
		return v
	}
	return RunInfo{}
}

// WorkspaceKey separates durable state by owner, role, intent and thread.
func (info RunInfo) WorkspaceKey() string {
	owner := "task:" + strconv.FormatInt(info.TaskID, 10)
	if strings.HasPrefix(info.SessionID, "conv-") {
		owner = "conversation:" + strings.TrimPrefix(info.SessionID, "conv-")
	}
	if info.SessionID != "" && !strings.HasPrefix(info.SessionID, "conv-") {
		sum := sha256.Sum256([]byte(info.SessionID))
		owner += ":session:" + hex.EncodeToString(sum[:])
	}
	return owner + ":role:" + info.AgentKey + ":intent:" + strconv.FormatInt(info.IntentID, 10)
}
