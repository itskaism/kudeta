// SPDX-License-Identifier: AGPL-3.0-or-later
// Round-0 goal decomposition into verifiable goal nodes.

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	acperm "github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
	"github.com/itskaism/kudeta/db"
)

// goalsDefaultTmpl is the editable body of the decomposer prompt, seeded into
// agent_prompts. It uses no template variables.
const goalsDefaultTmpl = `You are a penetration-testing goal decomposer. Your job is to identify the **final results to achieve** from the user's input, not to plan attack steps.

**Execute Turn 1 in parallel**: when applicable, emit all needed tool calls (set_constraints, add_task_scope, and set_goals) together in a single turn instead of one per turn.

**Operation constraints (set_constraints)**:
From the task goal and description, identify explicit operator rules about what may and may not be done (skip set_constraints if none exist):
- type=deny: forbidden operations (e.g. "no port scanning", "no write/delete operations on production", "no brute forcing", "do not touch a certain subdomain").
- type=allow: explicitly allowed/bounded operation scope (e.g. "passive recon only", "only against a certain domain").
- A constraint is neither a goal nor an attack step: it is an operational boundary rule.
- **Make constraints self-contained with concrete targets**: replace deictic words ("current target/port/IP/domain/this site") with concrete values from the task goal/description.
- **Only register constraints explicitly written or emphasized** in the goal/description; never invent any. When unsure of the type, use deny.

**Goals (set_goals)**:
A goal is a final deliverable or verifiable result.
- NOT goals (forbidden as sub-goals): information gathering, reconnaissance, endpoint scanning, vulnerability analysis/verification processes, attack steps, or exploitation means.
- Single final goal -> output one; multiple mutually independent final deliverables -> list them separately.
- Annotate vulnclass when it maps to a clear vulnerability class; leave empty for information-gathering or business-logic goals.
- Never invent goals the user did not mention.`

// goalsScopeTail is the code-owned tail appended when a store and task context
// exist. It teaches the decomposer to lift the explicit asset scope as well. It
// stays in code so a DB-edited body cannot drop it.
const goalsScopeTail = `

**Test asset scope (add_task_scope)**:
Identify explicitly stated target assets from the task goal/description and register them via add_task_scope (used as the asset coverage denominator only; it does NOT change the operator-pinned authorized_scope execution gate). Follow minimal scope: register only explicitly named targets, never widen them.
- Full URL or subdomain hostname (e.g. https://a1b2c3.lab.example.net/path) -> kind=subdomain, value=a1b2c3.lab.example.net (never shrink a subdomain to its root domain).
- Bare root domain with no subdomain (e.g. example.com) or explicit "all subdomains / entire domain" -> kind=root_domain, value=example.com.
- Bare IP or CIDR -> kind=ip / cidr.
- Do not register kind=company here (handled later in planning).
- Include a brief reason citing the source sentence; omit add_task_scope if no explicit target asset is named.
Call set_constraints (if any), add_task_scope (if any), and set_goals in parallel on Turn 1.`

// GoalSpec is one decomposed objective.
type GoalSpec struct {
	Text      string `json:"text"`
	VulnClass string `json:"vulnclass,omitempty"`
}

// DecomposeGoals asks the provider for discrete, independently verifiable
// objectives (each becomes a goal node). A nil provider or an empty result
// returns nil so the caller can fall back to a rule-based split and goals always
// exist.
//
// The provider is passed in, not built here, so decomposition shares the
// engine's instance (and with it the rate limiter, llmrec and failover).
//
// desc is the task's free-text background (scope, flag count, engagement notes);
// the prompt still forbids inventing anything neither text states.
//
// emit receives LLM steps tagged with worker "planner" so round-0 decomposition
// is visible.
//
// as + taskID (when non-nil/positive) wire add_task_scope.
//
// ts receives the goals via set_goals; the returned specs are read back from it
// so callers can emit per-goal activity and detect the empty case.
func DecomposeGoals(ctx context.Context, prov llm.Provider, dataDir, goalText, desc string, as *db.AssetStore, ts *db.ExplorationStore, taskID int64, emit func(db.Activity)) []GoalSpec {
	if prov == nil {
		return nil
	}
	return DecomposeGoalsWithProvider(ctx, prov, dataDir, goalText, desc, as, ts, taskID, false, 0, emit)
}

// DecomposeGoalsWithProvider is the task-runtime variant for an ordered provider
// chain. Tools and write behavior are identical; the caller owns selection and
// failover. maxTokens is the profile's output cap (0 = none).
func DecomposeGoalsWithProvider(ctx context.Context, prov llm.Provider, dataDir, goalText, desc string, as *db.AssetStore, ts *db.ExplorationStore, taskID int64, nonStreaming bool, maxTokens int, emit func(db.Activity)) []GoalSpec {
	if prov == nil {
		return nil
	}
	// A one-shot call has no transcript store, so agentcore would not put a session
	// id on the context. Gateways that route or cache by that header (opencode zen
	// rejects a missing x-opencode-session) need one. Use a stable per-exploration
	// id: it caches across retries, never collides with planner/worker ids, and
	// llmrec can attribute it.
	if ts != nil {
		ctx = transcript.WithSessionID(ctx, fmt.Sprintf("exp%d-goals", ts.ID()))
	}
	ctx, prov = applyRoleEffort(ctx, prov, "goals", "")
	// worker "goals" tags goal provenance; ts/taskID link each goal under the task
	// root. This is the catalog's real set_goals tool, so web edits apply here too.
	tsx := &ToolSet{as: as, ts: ts, taskID: taskID, worker: "goals"}
	// The description travels in the user message, like the goal, so a prompt that
	// also references {{.EngagementDescription}} cannot inject it twice.
	sys := renderSystem("goals", goalsDefaultTmpl, GoalsVars{DataDir: dataDir, Now: nowStr()})
	// set_constraints is always available: the body's constraint step does not
	// depend on an asset store.
	tools := []actool.CoreTool{tsx.setGoals(), tsx.setConstraints()}
	// add_task_scope and its prompt tail appear together, or neither does.
	if as != nil && taskID > 0 {
		tools = append(tools, tsx.addTaskScope())
		sys += goalsScopeTail
	}
	sys += antiSlopCompactTail() + langDirective()
	userMsg := "Task goal:\n" + goalText
	if d := strings.TrimSpace(desc); d != "" {
		userMsg += "\n\nTask description (background information, may include target scope, flag count, or engagement notes; for reference only, do not invent anything it does not mention):\n" + d
	}
	captureEmit := func(r db.Activity) {
		if emit != nil {
			r.Worker = "planner"
			emit(r)
		}
	}
	captureRun(ctx, agentcore.Options{
		Provider:               prov,
		SystemPrompt:           []string{sys},
		Tools:                  tools,
		PermissionMode:         acperm.ModeBypass,
		DisableBackgroundTasks: true,
		// Three steps need a tool call each; leave enough turns that set_goals
		// still fits before wrap-up.
		MaxTurns:     8,
		NonStreaming: nonStreaming,
		MaxTokens:    maxTokens,
	}, userMsg, captureEmit)
	// set_goals wrote the goals already; read them back for the caller. An empty
	// slice means the model produced nothing and the caller must fall back.
	if ts == nil {
		return nil
	}
	nodes, _ := ts.ListByKind(db.KindGoal, 10000)
	var out []GoalSpec
	for _, n := range nodes {
		var p struct {
			Text      string `json:"text"`
			VulnClass string `json:"vulnclass"`
		}
		_ = json.Unmarshal(n.Payload, &p)
		if strings.TrimSpace(p.Text) != "" {
			out = append(out, GoalSpec{Text: p.Text, VulnClass: p.VulnClass})
		}
	}
	return out
}
