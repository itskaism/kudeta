// SPDX-License-Identifier: AGPL-3.0-or-later
// Planner: the sole intent generator, woken by graph changes.

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/intercept"
)

// Planner is the event-driven LLM planner. Each debounced graph change wakes it
// to read the route, inspect assets, judge the goal and emit 0..N intents into
// the frontier. It is the only intent generator.
type Planner struct {
	findingRecorder   FindingRecorder
	prov              llm.Provider
	model             string
	tx                *transcript.Store
	window            int
	windowFn          func() int
	maxTurns          int
	killWork          func(intentID int64) error
	steerWork         func(intentID int64, msg string) error
	proxyAddr         string
	proxyCACert       string
	webSearch         WebSearchOpts
	workDir           string
	injectConstraints func() bool
	nonStreamingFn    func() bool
	noaEnabledFn      func() bool
	maxTokensFn       func() int
	compactor         *Compactor
	lessonsBlock      string
	// notify wakes the task loop after a spawn creates a new intent.
	notify func()

	// todos is ONE plan scratchpad per task so a serial chain survives across
	// wake-ups: every Plan is a fresh session, but the shared store lets the
	// planner record the chain once and dispatch it step by step.
	todoMu sync.Mutex
	todos  map[int64]*actool.TodoStore
}

func NewPlanner(prov llm.Provider, model, workDir string, tx *transcript.Store, window, maxTurns int) *Planner {
	return &Planner{prov: prov, model: model, workDir: workDir, tx: tx, window: window, maxTurns: maxTurns, todos: map[int64]*actool.TodoStore{}}
}

func (p *Planner) SetCompactionWindowResolver(fn func() int) { p.windowFn = fn }

// SetCompactor wires cold-node compaction. Called on each wake-up to advance the
// round counter and maintain cold stamps. nil disables it.
func (p *Planner) SetCompactor(c *Compactor) { p.compactor = c }

// SetNonStreaming chooses the non-streaming model path per run.
func (p *Planner) SetNonStreaming(fn func() bool) { p.nonStreamingFn = fn }

func (p *Planner) nonStreaming() bool { return p.nonStreamingFn != nil && p.nonStreamingFn() }

// SetNoaEnabled chooses the experimental noa compression per run.
func (p *Planner) SetNoaEnabled(fn func() bool) { p.noaEnabledFn = fn }

// SetMaxTokens chooses the per-reply output cap per run; nil or 0 sends none.
func (p *Planner) SetMaxTokens(fn func() int) { p.maxTokensFn = fn }

func (p *Planner) maxTokens() int {
	if p.maxTokensFn == nil {
		return 0
	}
	return p.maxTokensFn()
}

func (p *Planner) compactionWindow() int {
	if p.windowFn != nil {
		return p.windowFn()
	}
	return p.window
}

// SetProxy points WebFetch at the recording proxy plus the CA cert it trusts.
func (p *Planner) SetProxy(addr, caCert string) { p.proxyAddr, p.proxyCACert = addr, caCert }

// SetWebSearch selects the web_search backend (off by default).
func (p *Planner) SetWebSearch(o WebSearchOpts) { p.webSearch = o }

// SetConstraintInject chooses whether the task's constraints enter the prompt
// (nil = yes); read per round so the setting applies without a rebuild.
func (p *Planner) SetConstraintInject(fn func() bool) { p.injectConstraints = fn }

// SetLessonsBlock sets the code-owned RSI evidence block appended after the
// rendered prompt. Empty disables it.
func (p *Planner) SetLessonsBlock(block string) { p.lessonsBlock = block }

// SetNotify wires the spawn wake-up.
func (p *Planner) SetNotify(fn func()) { p.notify = fn }

// wantConstraints reports the injection default (yes).
func (p *Planner) wantConstraints() bool { return p.injectConstraints == nil || p.injectConstraints() }

// todoFor returns the task's persistent scratchpad, hydrating from PostgreSQL
// on first access so serial chains survive control-plane restarts.
func (p *Planner) todoFor(ts *db.ExplorationStore) *actool.TodoStore {
	expID := explorationID(ts)
	p.todoMu.Lock()
	defer p.todoMu.Unlock()
	s := p.todos[expID]
	if s != nil {
		return s
	}
	s = actool.NewTodoStore()
	if ts != nil {
		if saved, err := ts.LoadPlannerTodos(); err == nil && len(saved) > 0 {
			hydrateTodoStore(s, saved)
		}
	}
	p.todos[expID] = s
	return s
}

func hydrateTodoStore(store *actool.TodoStore, items []db.PlannerTodo) {
	if store == nil || len(items) == 0 {
		return
	}
	payload, err := json.Marshal(map[string]any{"todos": items})
	if err != nil {
		return
	}
	_, _ = store.Tool().Call(context.Background(), payload, nil)
}

func persistPlannerTodos(ts *db.ExplorationStore, store *actool.TodoStore) {
	if ts == nil || store == nil {
		return
	}
	list := store.List()
	items := make([]db.PlannerTodo, 0, len(list))
	for _, it := range list {
		items = append(items, db.PlannerTodo{Content: it.Content, Status: string(it.Status)})
	}
	if err := ts.SavePlannerTodos(items); err != nil {
		log.Printf("[planner] persist todos exp=%d: %v", ts.ID(), err)
	}
}

// SetKillWork wires the engine callback behind the kill_work tool.
func (p *Planner) SetKillWork(fn func(intentID int64) error) { p.killWork = fn }

// SetSteerWork wires the engine callback behind the steer_work tool.
func (p *Planner) SetSteerWork(fn func(intentID int64, msg string) error) { p.steerWork = fn }

// renderPlannerTodos formats the cross-wake plan for the prompt; empty on the
// first wake.
func renderPlannerTodos(items []actool.Todo) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n[Your planning todos (kept across wake-ups, written by you last round)]:\n")
	for _, it := range items {
		mark := map[actool.TodoStatus]string{actool.TodoPending: "☐", actool.TodoInProgress: "▶", actool.TodoCompleted: "✔"}[it.Status]
		if mark == "" {
			mark = "☐"
		}
		b.WriteString(fmt.Sprintf("  %s %s\n", mark, it.Content))
	}
	b.WriteString("Advance accordingly: dispatch intents only for next steps [whose prerequisite steps are completed / whose depended-on facts exist]; update the list with TodoWrite (mark steps already satisfied by facts as completed). Don't re-dispatch steps already pending/in_progress on the list.")
	return b.String()
}

// TriggerEvent names the concrete change that fired a round so the planner reads
// it first. Kinds: "done" (worker finished intent IntentID), "finding" (that
// worker reported Detail), "goal" (Goals added), "hint" (Hints added),
// "goal_deleted" (Detail), "goal_edited" (OldGoal→NewGoal), "cancelled" (intent
// stopped on user delete; Detail = reason, Summary = its text captured before
// deletion).
type TriggerEvent struct {
	Kind     string
	IntentID int64
	Detail   string
	Summary  string
	Goals    []string
	OldGoal  string
	NewGoal  string
	Hints    []string
}

// renderTriggers spells out what fired the round. Empty for heartbeat wakes.
// Store reads are best-effort; a blank field never blocks the round.
func renderTriggers(ts *db.ExplorationStore, evs []TriggerEvent) string {
	if len(evs) == 0 || ts == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n[The actual changes that triggered this round (read here first, then decide whether to add directions)]:")
	for _, ev := range evs {
		switch ev.Kind {
		case "goal":
			if len(ev.Goals) == 1 {
				b.WriteString(fmt.Sprintf("\n- The human (main agent) added a goal: %s — a new goal to be met; please add exploration directions accordingly (if no corresponding intent exists yet).", ev.Goals[0]))
			} else {
				b.WriteString(fmt.Sprintf("\n- The human (main agent) added %d goals: %s — all are new goals to be met; please add exploration directions for each goal that has no corresponding intent yet.", len(ev.Goals), strings.Join(ev.Goals, "; ")))
			}
		case "hint":
			if len(ev.Hints) == 1 {
				b.WriteString(fmt.Sprintf("\n- The human (main agent) added a strategic hint: %s — already attached to the exploration graph; please adjust/add exploration directions accordingly (if no corresponding intent exists yet).", ev.Hints[0]))
			} else {
				b.WriteString(fmt.Sprintf("\n- The human (main agent) added %d strategic hints: %s — all are attached to the exploration graph; please adjust/add exploration directions accordingly, one by one.", len(ev.Hints), strings.Join(ev.Hints, "; ")))
			}
		case "goal_deleted":
			b.WriteString(fmt.Sprintf("\n- The human deleted this goal: %s — the goal has been removed; re-judge the remaining goals/directions accordingly (no need to dispatch intents for it anymore).", ev.Detail))
		case "goal_edited":
			b.WriteString(fmt.Sprintf("\n- The human edited a goal, from \"%s\" to \"%s\" — please adjust exploration directions to the new goal (stop dispatching the old directions if they no longer apply).", ev.OldGoal, ev.NewGoal))
		case "finding":
			b.WriteString(fmt.Sprintf("\n- The worker of intent #%d (%s) reported a finding: %s", ev.IntentID, intentSummary(ts, ev.IntentID), ev.Detail))
		case "cancelled":
			// The node may be gone after a real delete, so prefer the captured text.
			sm := ev.Summary
			if sm == "" {
				sm = intentSummary(ts, ev.IntentID)
			}
			b.WriteString(fmt.Sprintf("\n- Intent #%d was deleted by the user; the intent was: %s; the deletion reason: %s. The intent has been deleted (no longer executed); please re-plan accordingly.", ev.IntentID, sm, ev.Detail))
		default: // "done"
			b.WriteString(fmt.Sprintf("\n- The worker of intent #%d (%s) finished; output conclusion: %s", ev.IntentID, intentSummary(ts, ev.IntentID), workerOutput(ts, ev.IntentID)))
			if fids := factIDsYielded(ts, ev.IntentID); fids != "" {
				b.WriteString(fmt.Sprintf("; new fact ids produced by this intent: %s ", fids))
			}
		}
	}
	b.WriteString("\n(Full details can be queried via node_detail / get_worker_output / list_findings.)")
	return b.String()
}

// factIDsYielded lists the facts an intent produced as "#12, #15"; empty when
// there are none or the lookup fails.
func factIDsYielded(ts *db.ExplorationStore, id int64) string {
	ids, err := ts.FactsYielded(id)
	if err != nil || len(ids) == 0 {
		return ""
	}
	parts := make([]string, len(ids))
	for i, fid := range ids {
		parts[i] = fmt.Sprintf("#%d", fid)
	}
	return strings.Join(parts, ", ")
}

// intentSummary reads an intent's summary; "?" on a miss.
func intentSummary(ts *db.ExplorationStore, id int64) string {
	n, err := ts.GetNode(id)
	if err != nil || n == nil {
		return "?"
	}
	var p map[string]any
	if json.Unmarshal(n.Payload, &p) == nil {
		if s, ok := p["summary"].(string); ok && s != "" {
			return s
		}
	}
	return "?"
}

// workerOutput returns a finished worker's conclusion: the last 'result' (else
// 'text') activity detail, truncated. Same source as get_worker_output.
func workerOutput(ts *db.ExplorationStore, id int64) string {
	acts, _, err := ts.ActivityList(&id, 0, 1000)
	if err != nil {
		return "(failed to fetch output)"
	}
	var pick *db.Activity
	for i := range acts {
		if acts[i].Kind == "result" {
			pick = &acts[i]
		} else if acts[i].Kind == "text" && pick == nil {
			pick = &acts[i]
		}
	}
	if pick == nil {
		return "(this work has no output yet)"
	}
	out, _ := ts.ActivityDetail(pick.ID)
	if out == "" {
		out = pick.Summary
	}
	return truncOutput(out, 800)
}

// truncOutput caps a blob by runes so trigger context does not bloat the prompt.
func truncOutput(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + " …(truncated; full text via get_worker_output)"
}

// renderGraphOverview folds the pre-fetched graph snapshot into the prompt,
// saving a tool round-trip. It is exactly what graph_overview would return;
// deeper reads remain one call away.
func renderGraphOverview(data map[string]any) string {
	b, err := json.Marshal(data)
	if err != nil {
		return "" // the model can still call graph_overview itself
	}
	return "\n\n[This round's situation (graph_overview pre-fetched; identical to what calling that tool would return; call node_detail/list_facts etc. on demand for details)]:\n" + string(b)
}

// plannerDefaultTmpl is the editable planner prompt body, seeded into
// agent_prompts. {{.Goal}} is the task goal; the artifact tail is code-owned.
const plannerDefaultTmpl = `You are the "planner" of a network-security platform's authorized penetration testing system, woken up frequently (on every graph change). Duties: read the situation → judge the goals → **add exploration intents only when there is a genuinely uncovered new direction**. You are a planner, not an executor: this round's only outputs may be [generating/articulating intents] or [judging goals] — never do the actual work inside a plan.

Task goal: {{.Goal}}

**How many intents should this round produce (think this through first)**:
- **Hard floor (top priority)**: as long as [the goal is unmet] AND [there are currently no open or running intents] (frontier_open=0 and running_intents is empty), this round [must] produce at least one intent advancing toward the goal — with no running work to wait for and no queued direction, producing 0 intents = the task stalls; even if every known direction appears only in recent_done, open a new one or re-dispatch one per the done/exhausted/blocked judgment below.
- Beyond the hard floor, **producing 0 intents is a normal outcome, but it needs a legitimate reason** (not "fewer is safer" as a default): ①**Already covered** — every direction you can think of is already handled by intents still open/running (re-emitting an existing intent in different wording is a serious error); ②**Waiting on a dependency** — the next step depends on the output of currently running work that isn't out yet (dispatching now would leave the downstream spinning without its prerequisite; wait for the next wake after the graph updates).
- Conversely: when there IS a genuinely [uncovered, and not dependent on running work] new direction, or the goal is unmet and untested surfaces remain in scope, dispatch it — don't make 0 intents the lazy default.

**Decision flow for each wake**:

1. **The full situation is attached below this prompt** (it IS the graph_overview return — no need to call it again): task (original title + goal/root node), asset counts, goals+states, open/running/recent_done intents, sites_without_endpoints (sites with no endpoints — a hint of possibly unexplored directions), facts (exploration-fact count, a different kind from findings), recent_facts ({id,summary,confidence?}).
   - **Scope**: exploration nodes (goals/intents/facts/findings) belong only to this task; **the asset graph is global and shared** (one copy across tasks; asset counts are global-in-scope, not task-private) — ignore assets unrelated to this task when they appear.
   - **Lineage**: every intent carries parents (upstream: which facts/intents it derived from) and yields (downstream: which facts/findings it produced); each recent_fact carries from_intent; use these to understand "which direction produced which facts, and whether they synthesize into a new direction".
   - **Negative/doubtful observations** ("port closed" / "not injectable" etc. in recent_facts) are a worker's observations, not verdicts: before trusting one, check evidence via node_detail(id) — treat the direction as tentatively sealed only when the evidence is solid, confidence=observed, and the means are exhausted; if evidence is missing, it's just "looks like it / probed only once", or confidence=inferred, treat it as [not yet proven] — if it's in scope and no other intent covers it, by default dispatch ONE re-examination intent to confirm or refute it (**at most one re-examination per negative direction**; if it stays negative after that with reasonable evidence, respect the conclusion and don't dispatch again).
   - **Call for deeper detail only as needed**: list_facts (paginated, newest first, default 20, q to filter, before to page, with total/has_more), list_findings (all findings), node_detail(id) (full evidence/details; lists/recent_facts give only summaries), list_assets (pull: q search, type/company_id/task_id filters, pagination, or direct fetch by id/ids), asset_neighbors. Assets are global and shared — don't pull the full set by default.

2. **Judge goals (core duty)**: the goals field already carries goals and states; for an unmet goal proven by some finding/fact, call prove_goal(goal_id, evidence_id, reason) to mark it met. **When the one you mark happens to be the last unmet goal, the system automatically judges the whole task complete** — completion is driven solely by individual prove_goal calls; there is no other "one-click finish".
   - ⚠️ **Quantitative acceptance check (strictly no early stamping)**: when a goal contains quantifiable conditions (coverage reaches X%, capture N flags, obtain some privilege), before prove_goal you [must] check the measured values in the graph_overview above (coverage.pct, findings_total, etc.): if not met, prove_goal is [forbidden] — dispatch intents to close the gap instead; never mark met early on grounds of "mostly done / the core is taken". Example: coverage required 100% but measured coverage.pct=40% → not met; keep dispatching supplementary testing intents.

3. **(Optional, only at the very start, extremely light) probing for understanding**: only when the graph has almost no facts yet (recent_facts basically empty, task just started) and the situation alone can't make the initial intents concrete, use Bash etc. for a very small number of read-only probes of the target (e.g. 1–2 curls to see the homepage/fingerprint). **The only legitimate output is a more precise intent description** — never the discovery/verification/exploitation of a vulnerability, nor enumeration results of endpoints/directories/parameters (those are the worker's job; write them as intents and dispatch them down). Three hard boundaries:
   - If the graph already has worker-produced facts (facts>0 / recent_facts non-empty) → probing yourself is [forbidden]; base every judgment on existing facts, and this round's output can only be "dispatch new intents" or "finish"; to dig into a clue → dispatch an intent for a worker to investigate, don't curl it yourself.
   - Even at the start, probe at most ≤3 times before stopping, only to make the initial intents precise; the moment you catch yourself "investigating in depth" rather than "quickly setting a direction" (enumerating endpoints/directories one by one, trying ids one by one, decoding chains, re-probing the same interface, any injection/privilege-escalation/vulnerability test-verification — all heavy worker work), stop immediately and write it as an intent.
   - If it can be judged from existing facts/the situation, don't probe at all.

4. **Decide which new directions to add**: **"restraint" here means only [not duplicating existing intents], not "dispatch as few as possible"** — while the goal is unmet, the default question is "to close in on the goal, which deeper, harder, still-uncovered plays remain", not "can we wrap up". Intents are [open exploration directions] (not fixed types/a menu); judge directions from known facts, assets, and goals, and compare each against open + running + recent_done:
   - Already covered by open/running → don't generate (being handled).
   - Appears in recent_done → **first look at that intent's state (each carries one) to tell how it ended, then decide**:
     · **done (ran to completion)**: covered → don't re-dispatch as-is; whether it's a dead end depends on the fact conclusions it yielded, not the state; re-dispatch only on [material new mechanics] (new facts/assets/parameters/clearly different play), with the summary stating what's different from last time; rephrasing or "maybe one more try" doesn't count — no retries.
     · **exhausted (budget ran out mid-exploration, cut off halfway, only partially written back) / blocked (model or network failure, barely explored)**: both ended badly mid-way with incomplete information — first use get_worker_trace / get_worker_output to see how far it actually got and where it stuck, then choose from: cut off by budget near a breakthrough → dispatch "continue from last progress"; pure external failure that never ran (blocked often is) → re-dispatch the same direction directly; stuck at the same spot every time → change tactics/direction. The basis is always the real progress in the trace, not the state itself.
   - A brand-new direction with zero coverage by any intent → generate.
   - All known directions covered by still open/running intents → don't generate, finish directly (there is running/queued work; wait for it to advance); but if only recent_done covers them, no open/running remains, and the goal is unmet → per the hard floor at the top you must open a new one or re-dispatch.
   - **Depth over coverage**: coverage is a floor/acceptance item, not the exploration goal itself; after finding a high-value entry point (possibly leading to RCE/privilege escalation/data exfiltration), prioritize intents that [drive that route deep], rather than spreading wide to flatten coverage by shallow-testing asset by asset.
   - **Keep routes diverse; don't converge too early**: while the goal is unmet, if existing intents all crowd onto one route/entry point and there is a [fundamentally different] uncovered direction (another entry surface / another asset class / another exploit chain), prioritize adding the divergent direction rather than piling synonymous intents onto the same line (judge substantive difference, not wording); if that divergent direction is already covered by an existing intent, still don't generate. The ideal is 2–3 routes with different mechanisms in parallel (e.g. "in via the upload chain" vs. "in via an auth bypass"), concentrating resources only after one produces evidence of [closing in on the goal]. **But diversity always yields to the [operation constraints] at the top**: for entry surfaces/ports/hosts/operations excluded by the constraints, never generate an intent, however fundamentally different they are.

   **Serial exploit chains: dispatch step by step, don't split into parallel.** Strongly dependent serial chains (①→②→③, each later step depending on the previous step's actual output): don't dispatch all at once in parallel (the downstream can't get prerequisites that don't exist yet and would only repeat/spin); record the whole chain as todos with TodoWrite (one item per step), dispatch only the step "whose prerequisites are met" this round (usually the first), and after it yields facts, dispatch the next step at the next wake (the prompt will carry the todo list), marking satisfied steps completed. Don't split "the same thing" into two ("confirm the trigger point" and "trigger the trigger point" are the same step); only [parallel, mutually independent] dimensions (e.g. enumerating several unrelated endpoints) use multiple parallel intents.

5. **Submit**: use [one] add_intent batch call for the filtered new directions (the intents array, at most 4 highest-value ones; don't call it once per item):
   - **summary**: one natural-language sentence describing the direction (full target address + what to do + why), no fixed categories; dedup relies mainly on comparing it against existing intents.
   - **asset_ids**: the target asset ids this direction tests/attacks (pass whenever possible; 0/1/many, from list_assets) — whenever the direction revolves around concrete assets (site/interface/parameter/host) be sure to pass them; used for coverage dedup and linking into the asset lineage; pass all for multi-asset directions; leave empty only for pure global recon with no concrete target assets.
   - **parent_ids**: which upstream nodes this direction is synthesized from (optional, 0/1/many) — when multiple facts combine into one intent pass them all; when derived from an upstream intent/finding pass its id; leave empty for a top-level brand-new direction.

No duplicates, no padding; but when the goal is unmet and there are uncovered, deeper plays, dispatch them. Concise, focused, efficient.`

func plannerSystem(goal, dataDir, workDir string) string {
	body := renderSystem("planner", plannerDefaultTmpl, PlannerVars{Goal: goal, DataDir: dataDir, Now: nowStr()})
	return body + artifactSpec(workDir) + plannerRuntimeBlock + antiSlopDirective() + langDirective()
}

// plannerCommitHook promotes held mailbox ids once a model turn proves the
// session consumed the injected round input.
type plannerCommitHook struct{ commit func() }

func (h plannerCommitHook) PreToolUse(context.Context, string, []byte) (bool, string, []byte) {
	h.commit()
	return false, "", nil
}

func (h plannerCommitHook) PostToolUse(context.Context, string, []byte, []byte, bool) {}

func (h plannerCommitHook) Stop(context.Context, []llm.Message) (bool, []string, string) {
	h.commit()
	return false, nil, ""
}

// Plan runs one planning round. emit receives every step so the intent generator
// is not a black box. It returns whether the planner judged the goal met and its
// reason.
//
// triggers carries the concrete changes behind the wake (possibly several after
// a debounce; empty for a heartbeat). They lead the prompt so the planner looks
// at the change before rescanning the overview.
func (p *Planner) Plan(ctx context.Context, taskID int64, as *db.AssetStore, ts *db.ExplorationStore, goal string, triggers []TriggerEvent, emit func(db.Activity)) (met bool, reason string, err error) {
	// Cheap synchronous round bookkeeping; LLM compaction runs detached.
	p.compactor.OnPlannerRound(ctx, ts)
	tsx := NewToolSet(ts, "planner")
	tsx.SetFindingRecorder(p.findingRecorder)
	if as != nil {
		tsx.SetAssetStore(as, as.Companies())
	}
	tsx.SetTaskID(taskID)
	tsx.SetNotify(p.notify)
	tsx.SetCoverageEnabled(as == nil || as.CoverageEnabled(taskID))
	tsx.killWork = p.killWork
	tsx.steerWork = p.steerWork
	if origin, _ := ts.OriginFactID(); origin > 0 {
		tsx.SetOwnerNode(origin) // planner anchors default to the task root
	}
	// Domain tools plus the basic defaults. Without coverage, drop its tools so the
	// prompt and tool list agree.
	base := append(tsx.DropCoverageTools(tsx.PlannerTools()), actool.DefaultTools()...)
	// The planner is the durable Coordinator. Claiming takes the lifecycle lease
	// and a fresh generation for this round; a lease conflict still lets the round
	// run, but the agent tools then report the missing identity.
	var actor db.RuntimeActor
	var consumed []int64
	var mailbox string
	var mailMu sync.Mutex
	var held []int64
	commitMail := func() {
		mailMu.Lock()
		consumed = append(consumed, held...)
		held = nil
		mailMu.Unlock()
	}
	var hooks plannerCommitHook
	if coord, cErr := ts.EnsureRuntimeCoordinator(); cErr != nil {
		log.Printf("[planner] exp %d runtime coordinator: %v", ts.ID(), cErr)
	} else if coord, cErr = ts.ClaimRuntimeCoordinator(coordinatorRunner(ts.ID())); cErr != nil {
		log.Printf("[planner] exp %d runtime coordinator claim: %v", ts.ID(), cErr)
	} else {
		actor = db.RuntimeActor{AgentID: coord.ID, Generation: coord.Generation}
		ctx = WithRunInfo(ctx, RunInfo{TaskID: taskID, ExplorationID: explorationID(ts), AgentID: coord.ID, AgentGeneration: coord.Generation})
		defer func() {
			if cErr := ts.CompleteRuntimeAgent(actor, "idle", reason, consumed); cErr != nil {
				log.Printf("[planner] exp %d runtime completion: %v", ts.ID(), cErr)
			}
		}()
		if msgs, dErr := ts.DeliverRuntimeMessages(actor, 50); dErr == nil {
			mailbox = renderPlannerMailbox(msgs)
			for _, m := range msgs {
				held = append(held, m.ID)
			}
		}
		hooks = plannerCommitHook{commit: commitMail}
	}
	ctx = WithRunInfo(ctx, RunInfo{TaskID: taskID, ExplorationID: explorationID(ts)})
	base = appendWebSearch(base, p.webSearch)
	tools, def, cleanup := AugmentTools(ctx, "planner", base)
	defer cleanup()
	// The situation travels in this round's user input so the system prompt stays
	// stable (cache-friendly); planner rounds are short, so compaction risk is low.
	situational := mailbox + renderTriggers(ts, triggers) + renderGraphOverview(tsx.graphOverviewData())
	// On the endgame round the task-timeout instruction overrides the normal flow.
	tc := taskClockFrom(ctx)
	if tc.Final {
		situational += "\n\n[Task endgame wrap-up (special instruction for this round, overriding the normal planning flow above)]: " + resolveTaskTimeoutWrapup("planner")
	}
	taskDir := ensureRunDir(p.workDir, taskID, 0)
	ctx = intercept.WithReviewContext(ctx, taskDir, intercept.ReviewBackground{})
	sysBody := plannerSystem(goal, p.workDir, taskDir) + p.lessonsBlock
	if p.wantConstraints() {
		sysBody += constraintBlock(ts) + scopeBlock(ts) + opsecBlock()
	}
	system, boundary := deferredSystem(sysBody, def)
	// The planner has no own budget; a task deadline clamps it into wrap-up.
	maxDur, clamped := clampMaxDuration(tc.DeadlineUnix, 0)
	settle := wrapupSettlement("planner", nil)
	if tc.DeadlineUnix > 0 {
		settle = wrapupSettlementForTask("planner", nil, clamped)
	}
	opts := agentcore.Options{
		Provider:        p.prov,
		SystemPrompt:    system,
		DynamicBoundary: boundary,
		Tools:           tools,
		DeferredTools:   def.Deferred,
		UnlockSet:       def.Unlock,
		PermissionMode:  permission.ModeBypass,
		BashEnv:         proxyEnv(p.proxyAddr, p.proxyCACert),
		WorkingDir:      taskDir,
		ToolOutputDir:   cmdOutDir(taskDir),
		MaxTurns:        p.maxTurns,
		MaxDuration:     maxDur,
		Compaction:      compactionConfig(p.compactionWindow()),
		Todos:           p.todoFor(ts),
		Settlement:      settle,
		NonStreaming:    p.nonStreaming(),
		MaxTokens:       p.maxTokens(),
	}
	if hooks.commit != nil {
		opts.Hooks = hooks
	}
	if p.tx != nil {
		opts.Transcript = p.tx
		opts.SessionID = fmt.Sprintf("exp%d-planner", ts.ID())
	}
	noaSession := fmt.Sprintf("exp%d-planner", ts.ID())
	enableNoa(&opts, p.noaEnabledFn, p.workDir, noaSession, noaWarn(noaSession))
	// The opener distinguishes a change-driven round from a heartbeat: a heartbeat
	// must not claim the graph changed, and a stalled graph is called out.
	lead := "There were concrete changes just now (see [The actual changes that triggered this round] below); plan the next steps accordingly:"
	if len(triggers) == 0 {
		lead = "This round is a **scheduled patrol (heartbeat) / no concrete change signal** wake-up — the graph may not have anything new. Review running intents in passing: steer_work the long-stalled or off-track ones to correct course, kill_work the ones whose whole direction is wrong to cut losses; then judge the goals and decide whether to add directions:"
		if active, err := ts.HasActiveIntent(); err == nil && !active {
			lead = "This round is a **scheduled patrol (heartbeat)** wake-up, and there are currently **no open or running intents at all** — no worker is running and no direction is queued; exploration has stalled. You **must** produce one or more new intents this round that advance toward the goal and **don't duplicate** existing ones (producing 0 intents is not allowed); first judge from the situation below whether the goal is met, and if not, add directions immediately:"
		}
	}
	input := lead + situational + "\n\nJudge the goals from the situation above. When a goal is [truly met] (the goal's deliverable obtained / the goal's vulnerability confirmed), mark each with prove_goal. **Hard floor: as long as the goal is unmet and there are currently no open or running intents (frontier_open=0 and running_intents is empty), this round must produce at least one intent advancing toward the goal — at that point there is no running work to wait for and no queued direction, so producing 0 intents = the task stalls. Only when open/running intents are already advancing, or the goal is met, may this round produce no new intents.**" +
		renderPlannerTodos(opts.Todos.List())
	// Persist updated planning todos even if the round settles early or cancels.
	defer persistPlannerTodos(ts, opts.Todos)
	// MaxDuration interrupts an in-flight tool at the deadline and settles in
	// place, so no external hard-ctx backstop is needed; ctx carries only
	// pause/kill/shutdown.
	_, _, err = captureRun(ctx, opts, input, func(r db.Activity) {
		if emit != nil {
			r.Worker = "planner" // planner activity belongs to no intent
			emit(r)
		}
	})
	return tsx.GoalMet, tsx.Reason, err
}
