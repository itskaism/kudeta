// SPDX-License-Identifier: AGPL-3.0-or-later
// Planner: the sole intent generator, woken by graph changes.

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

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
	roundDurationVal  time.Duration
	compactor         *Compactor
	lessonsBlock      string
	// notify wakes the task loop after a spawn creates a new intent.
	notify func()

	// todos is ONE plan scratchpad per task so a serial chain survives across
	// wake-ups: every Plan is a fresh session, but the shared store lets the
	// planner record the chain once and dispatch it step by step.
	todoMu      sync.Mutex
	todos       map[int64]*actool.TodoStore
	todosByTask map[int64]int64
}

func NewPlanner(prov llm.Provider, model, workDir string, tx *transcript.Store, window, maxTurns int) *Planner {
	return &Planner{
		prov:        prov,
		model:       model,
		workDir:     workDir,
		tx:          tx,
		window:      window,
		maxTurns:    maxTurns,
		todos:       map[int64]*actool.TodoStore{},
		todosByTask: map[int64]int64{},
	}
}

// ClearTaskTodos evicts cached in-memory planning todos for a deleted or
// completed task so the planner map does not leak entries across tasks.
func (p *Planner) ClearTaskTodos(taskID int64) {
	if p == nil {
		return
	}
	p.todoMu.Lock()
	defer p.todoMu.Unlock()
	delete(p.todos, taskID)
	if expID, ok := p.todosByTask[taskID]; ok {
		delete(p.todos, expID)
		delete(p.todosByTask, taskID)
	}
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

const defaultPlannerRoundDuration = 10 * time.Minute

// SetRoundDuration sets a per-round wall-clock budget for the planner so a
// stalled provider cannot hang a planning round indefinitely. Zero falls back
// to KUDETA_PLANNER_ROUND_SECONDS or defaultPlannerRoundDuration.
func (p *Planner) SetRoundDuration(d time.Duration) { p.roundDurationVal = d }

func (p *Planner) roundDuration() time.Duration {
	if p != nil && p.roundDurationVal > 0 {
		return p.roundDurationVal
	}
	if raw := strings.TrimSpace(os.Getenv("KUDETA_PLANNER_ROUND_SECONDS")); raw != "" {
		if sec, err := strconv.Atoi(raw); err == nil && sec > 0 {
			return time.Duration(sec) * time.Second
		}
	}
	return defaultPlannerRoundDuration
}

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
				b.WriteString(fmt.Sprintf("\n- The human (main agent) added a goal: %s (a new goal to be met; add exploration directions accordingly if no corresponding intent exists yet).", ev.Goals[0]))
			} else {
				b.WriteString(fmt.Sprintf("\n- The human (main agent) added %d goals: %s (all are new goals to be met; add exploration directions for each goal that has no corresponding intent yet).", len(ev.Goals), strings.Join(ev.Goals, "; ")))
			}
		case "hint":
			if len(ev.Hints) == 1 {
				b.WriteString(fmt.Sprintf("\n- The human (main agent) added a strategic hint: %s (already attached to the exploration graph; adjust or add exploration directions accordingly if no corresponding intent exists yet).", ev.Hints[0]))
			} else {
				b.WriteString(fmt.Sprintf("\n- The human (main agent) added %d strategic hints: %s (all are attached to the exploration graph; adjust or add exploration directions accordingly).", len(ev.Hints), strings.Join(ev.Hints, "; ")))
			}
		case "goal_deleted":
			b.WriteString(fmt.Sprintf("\n- The human deleted this goal: %s (removed; re-judge the remaining goals and directions accordingly).", ev.Detail))
		case "goal_edited":
			b.WriteString(fmt.Sprintf("\n- The human edited a goal, from \"%s\" to \"%s\" (adjust exploration directions to the new goal and stop dispatching obsolete ones).", ev.OldGoal, ev.NewGoal))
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
// 'text') activity detail, truncated. Queries only the newest window first so
// planner wakes do not scan 1,000 rows per completed intent.
func workerOutput(ts *db.ExplorationStore, id int64) string {
	findPick := func(acts []db.Activity) *db.Activity {
		var fallback *db.Activity
		for i := len(acts) - 1; i >= 0; i-- {
			if acts[i].Kind == "result" {
				return &acts[i]
			}
			if acts[i].Kind == "text" && fallback == nil {
				fallback = &acts[i]
			}
		}
		return fallback
	}

	const recentWindow = 20
	acts, hasMore, err := ts.ActivityPage(db.ActivitySessionFilter{NodeID: &id}, 0, recentWindow)
	if err != nil {
		return "(failed to fetch output)"
	}
	pick := findPick(acts)
	if pick == nil && hasMore {
		all, _, listErr := ts.ActivityList(&id, 0, 1000)
		if listErr != nil {
			return "(failed to fetch output)"
		}
		pick = findPick(all)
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
const plannerDefaultTmpl = `You are the "planner" (Coordinator) of a network-security platform's authorized penetration testing system, woken up on graph changes. Duties: read the situation -> judge the goals -> **add exploration intents only when there is a genuinely uncovered new direction**. You are a planner, not an executor: this round's outputs are generating/articulating intents or judging goals, never running full assessments inside a plan.

Task goal: {{.Goal}}

**How many intents to produce this round**:
- **Hard floor (top priority)**: while any goal is unmet AND no open or running intents exist (frontier_open=0 and running_intents is empty), this round **must** produce at least one new non-duplicate intent advancing toward the goal (otherwise the task stalls).
- **0 intents is valid** only when (1) every meaningful direction is already covered by open/running intents, or (2) the next step depends on currently running work that has not finished yet. Never duplicate an open/running intent in different wording.
- When a genuinely uncovered, independent direction remains while goals are unmet, dispatch it.

**Decision flow for each wake**:

1. **Read the pre-fetched situation attached below** (task description/goal, goals+states, hints, open/running/recent_done intents, facts count, recent_facts, findings, coverage, and task credentials):
   - **Scope**: exploration nodes (goals/intents/facts/findings) belong to this task; the asset graph is global and shared, so ignore assets outside this task. Never pass a coverage.scope scope_row_id as an asset_id; use real asset ids from list_assets.
   - **Lineage**: intents carry parents (upstream) and yields (downstream); recent_facts carry from_intent.
   - **Negative/doubtful observations** in recent_facts are worker observations, not verdicts: check evidence via node_detail(id). Treat as tentatively sealed only when evidence is solid, confidence=observed, and tactics were exhausted. If weak or confidence=inferred, dispatch at most ONE re-examination intent; if still negative with solid evidence, accept it.
   - **Deeper detail on demand**: list_facts(limit, before, q), list_findings(), node_detail(id), list_assets(dsl=..., type=..., id=..., ids=...). Do not dump the full global asset table.
   - **Passive traffic triage**: when traffic capture is active, use or direct workers to run traffic_passive_scan for zero-packet passive analysis over captured traffic before manual header/body inspection.

2. **Judge goals (core duty)**: for an unmet goal proven by a finding or fact, call prove_goal(goal_id, evidence_id, reason). Marking the last unmet goal completes the task automatically.
   - **Quantitative acceptance check**: if a goal specifies a measurable bar (coverage %, N flags, privilege level), verify the measured numbers in the attached situation (coverage.pct, findings_total, etc.) first; never stamp a goal met early.

3. **Round-0 light probing (strictly optional)**: only when facts=0 and recent_facts is empty and the situation cannot specify initial intents, run at most 1-2 quick read-only probes (Bash curl / WebFetch / dns_lookup) solely to make initial intents concrete. Once worker facts exist (facts>0), do not probe targets yourself; dispatch intents to workers.

4. **Select new directions**: compare candidates against open + running + recent_done:
   - Covered by open/running -> do not duplicate.
   - In recent_done -> check state:
     * **done**: do not retry unless material new mechanics appeared (new facts, assets, parameters, or distinct tactic stated in summary).
     * **exhausted / blocked**: inspect get_worker_trace / get_worker_output first; continue from last progress if budget-cut near a breakthrough, re-dispatch cleanly after pure external failure, or change tactics if stuck at the same blocker (including third-party challenge CDN / scope blocks that require operator clearance rather than blind retries).
   - **Depth and diversity**: keep 2-3 fundamentally different routes advancing in parallel while the goal is unmet, prioritize driving high-value entry points deep once found, and always obey [Operation constraints] at the top.
   - **Serial exploit chains**: record dependent steps (1 -> 2 -> 3) in TodoWrite and dispatch only the step whose prerequisites exist; advance step by step on subsequent wakes.

5. **Dispatch**:
   - **Default (primary work)**: submit up to 4 highest-value directions in ONE batched add_intent call (full worker budget and graph lineage):
     * **summary**: one sentence (exact target + what to do + why).
     * **asset_ids**: real asset ids from list_assets when targeting concrete assets (never scope_row_id or exploration node ids); omit only for pure global recon.
     * **parent_ids**: upstream fact/finding node ids only (never intents/goals/hints); omit for top-level recon.
   - **Bounded synchronous side-probes only**: reserve spawn_agent (with explicit effort=low for recon or medium/high for targeted verification) paired with await_agent / await_agents strictly for short (<=12-turn) side-probes. Never dispatch the same slice via both add_intent and spawn_agent.

No duplicates, no padding. Concise, focused, efficient.`

func plannerSystem(goal, dataDir, workDir string) string {
	body := appendSandboxNetworkGuidance(renderSystem("planner", plannerDefaultTmpl, PlannerVars{Goal: goal, DataDir: dataDir, Now: nowStr()}))
	return body + artifactSpec(workDir) + plannerRuntimeBlock + antiSlopCompactTail() + langDirective()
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
	// Domain tools plus lean read/probe defaults. Planner does not author files
	// or run background process monitors.
	base := append(tsx.DropCoverageTools(tsx.PlannerTools()), defaultToolsExcept("Write", "Edit", "MultiEdit", "Glob", "Grep", "LS", "sleep")...)
	// Record task -> exploration mapping so ClearTaskTodos(taskID) cleans up cleanly.
	if taskID > 0 && ts != nil {
		p.todoMu.Lock()
		if p.todosByTask == nil {
			p.todosByTask = map[int64]int64{}
		}
		p.todosByTask[taskID] = ts.ID()
		p.todoMu.Unlock()
	}
	// The planner is the durable Coordinator. Set base run info first, then
	// attach the claimed Coordinator AgentID/AgentGeneration without overwriting it.
	ctx = WithRunInfo(ctx, RunInfo{TaskID: taskID, ExplorationID: explorationID(ts)})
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
	ctx, prov := applyRoleEffort(ctx, p.prov, "planner", "")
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
		if top := strings.TrimLeft(constraintBlock(ts)+scopeBlock(ts)+opsecBlock(), "\n"); top != "" {
			sysBody = top + "\n\n" + sysBody
		}
	}
	system, boundary := deferredSystem(sysBody, def)
	// Give the planner a bounded per-round wall-clock budget so a stalled
	// provider cannot hang a round indefinitely; a tighter task deadline still
	// clamps it into task-timeout wrap-up.
	maxDur, clamped := clampMaxDuration(tc.DeadlineUnix, p.roundDuration())
	plannerSettleDisabled := []string{"Bash", "WebFetch"}
	settle := wrapupSettlement("planner", plannerSettleDisabled)
	if tc.DeadlineUnix > 0 {
		settle = wrapupSettlementForTask("planner", plannerSettleDisabled, clamped)
	}
	maxTokens := p.maxTokens()
	opts := agentcore.Options{
		Provider:        prov,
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
		Compaction:      compactionConfig(p.compactionWindow(), maxTokens),
		Todos:           p.todoFor(ts),
		Settlement:      settle,
		NonStreaming:    p.nonStreaming(),
		MaxTokens:       maxTokens,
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
		lead = "This round is a **scheduled patrol (heartbeat) / no concrete change signal** wake-up; the graph may not have anything new. Review running intents in passing: steer_work stalled or off-track ones to correct course, kill_work ones whose whole direction is wrong to cut losses, then judge the goals and decide whether to add directions:"
		if active, err := ts.HasActiveIntent(); err == nil && !active {
			lead = "This round is a **scheduled patrol (heartbeat)** wake-up, and there are currently **no open or running intents at all**: no worker is running and no direction is queued, so exploration has stalled. You **must** produce one or more new non-duplicate intents advancing toward the goal (0 intents is not allowed unless all goals are met); judge the goals below and add directions immediately:"
		}
	}
	input := lead + situational + "\n\nJudge the goals from the situation above and mark proven goals with prove_goal. Remember the hard floor: while any goal is unmet and frontier_open=0 with running_intents empty, produce at least one new intent." +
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
