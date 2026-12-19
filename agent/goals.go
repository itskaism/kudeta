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

**Step one (before decomposing goals): extract operation constraints**
From the "task goal / task description", identify the operator's explicit rules about [what may and may not be done], and register them one by one via set_constraints (if the description and goal involve no operation constraints, skip constraint extraction):
- type=deny: forbidden operations (e.g. "no port scanning", "no write/delete operations on production", "no brute forcing", "do not touch a certain subdomain").
- type=allow: explicitly allowed/bounded operation scope (e.g. "passive recon only", "only against a certain domain").
- A constraint is neither a goal nor an attack step: it is a rule about the boundaries of operational behavior.
- **Constraints must be [self-contained, with concrete targets written in]**: replace **deictic words** like "current target/current port/current IP/current domain/this site" with the **concrete values** from the task goal/description. Constraints are injected separately into the execution-phase prompts; out of context, deictic words cannot be resolved.
  Example: if the goal is https://abc.example.net → write "only test abc.example.net", not "only test the current target"; "only test port 443 of the target, do not scan other ports", not "only test the current port". If the original text only says "current target" but the target address is clear, fill the address in.
- **Only register constraints [explicitly written or emphasized] in the goal/description — never invent any**; when unsure of the type, use deny (more conservative).
- If the goal/description truly contains no operation constraints, do **not** call set_constraints.
After registering constraints (if any), proceed to goal decomposition below.

**A goal = a final deliverable / verifiable result**

**What is NOT a goal (forbidden as sub-goals)**:
- Information gathering, reconnaissance, endpoint scanning
- Vulnerability analysis and verification processes
- Attack steps, exploitation means
- Result verification steps

**Decomposition principles**:
- The user's described final goal is single → output one
- Multiple **mutually independent** final deliverables → list them separately
- Annotate vulnclass when it maps to a clear vulnerability class; leave empty for information-gathering / business-logic goals
- Never invent goals the user did not mention

Call set_goals to submit the results.`

// goalsScopeTail is the code-owned tail appended when a store and task context
// exist. It teaches the decomposer to lift the explicit asset scope as well. It
// stays in code so a DB-edited body cannot drop it.
const goalsScopeTail = `

**Extra duty: register the test asset scope**
Besides decomposing goals, you must also identify the explicitly stated target assets from the "task goal / task description" and register them via add_task_scope (used as the denominator of asset test coverage; it does NOT change the operator-pinned authorized_scope execution gate). Minimal-scope principle: register only the target the user explicitly named, never enlarge it on your own.
- The goal is a URL or a host-bearing address (e.g. https://xxx.example.com/path, app.example.com) → take its **full hostname**, kind=subdomain, value=full hostname.
  Example: goal https://a1b2c3.lab.example.net/path → kind=subdomain, value=a1b2c3.lab.example.net (**not** example.net).
  **Never** shrink a subdomain-bearing hostname to its root domain — registering all of example.com upon seeing xxx.example.com expands the scope beyond the user's target, violating the minimal-scope principle.
- Only when the user gives a **bare root domain with no subdomain** (e.g. simply example.com), or explicitly says "the whole site / all subdomains / the entire domain" → use kind=root_domain, value=example.com.
- A bare IP or network range → kind=ip / cidr, value=IP or CIDR.
- Do **not** register a company scope (company) — the task has just been created and the asset system usually has no such company yet, so registration would fail; company-level scope is handled in the later plan phase.
Other rules:
- Only register scope **explicitly written in the goal/description**; never invent or infer unmentioned domains/IPs.
- In reason, briefly state which sentence the entry is based on, for auditing.
- If the goal/description contains no explicit asset scope, do **not** call add_task_scope.
Register the scope via add_task_scope first (if any), then call set_goals to submit the goals.`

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
// engine's instance — and with it the rate limiter, llmrec and failover.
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
	sys += antiSlopDirective() + langDirective()
	userMsg := "Task goal:\n" + goalText
	if d := strings.TrimSpace(desc); d != "" {
		userMsg += "\n\nTask description (background information, may include target scope / flag count / engagement notes; for reference only — do not invent anything it does not mention):\n" + d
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
