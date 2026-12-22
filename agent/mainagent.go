// SPDX-License-Identifier: AGPL-3.0-or-later
// Human-facing main agent: observe the task graph and steer the planner.

package agent

import (
	"context"
	"fmt"
	"log"
	"sync"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/intercept"
)

// MainAgent is the human interface. It reads the graph, and steers by writing
// hints (read by the planner) or injecting high-priority intents. It does not
// run the autonomous generation loop; that is the planner's job.
type MainAgent struct {
	findingRecorder FindingRecorder
	prov            llm.Provider
	model           string
	tx              *transcript.Store
	window          int
	windowFn        func() int
	maxTurns        int
	proxyAddr       string
	proxyCACert     string
	webSearch       WebSearchOpts
	workDir         string
	steerWork       func(intentID int64, msg string) error
	nonStreamingFn  func() bool
	noaEnabledFn    func() bool
	maxTokensFn     func() int
}

// SetNoaEnabled chooses the experimental noa compression per run.
func (m *MainAgent) SetNoaEnabled(fn func() bool) { m.noaEnabledFn = fn }

// SetNonStreaming chooses the non-streaming model path per run.
func (m *MainAgent) SetNonStreaming(fn func() bool) { m.nonStreamingFn = fn }

func (m *MainAgent) nonStreaming() bool { return m.nonStreamingFn != nil && m.nonStreamingFn() }

// SetMaxTokens chooses the per-reply output cap per run; nil or 0 sends none.
func (m *MainAgent) SetMaxTokens(fn func() int) { m.maxTokensFn = fn }

func (m *MainAgent) maxTokens() int {
	if m.maxTokensFn == nil {
		return 0
	}
	return m.maxTokensFn()
}

func NewMainAgent(prov llm.Provider, model, workDir string, tx *transcript.Store, window, maxTurns int) *MainAgent {
	return &MainAgent{prov: prov, model: model, workDir: workDir, tx: tx, window: window, maxTurns: maxTurns}
}

func (m *MainAgent) SetCompactionWindowResolver(fn func() int) { m.windowFn = fn }

func (m *MainAgent) compactionWindow() int {
	if m.windowFn != nil {
		return m.windowFn()
	}
	return m.window
}

// SetProxy points WebFetch and Bash at the recording proxy plus its CA cert.
func (m *MainAgent) SetProxy(addr, caCert string) { m.proxyAddr, m.proxyCACert = addr, caCert }

// SetWebSearch selects the web_search backend (off by default).
func (m *MainAgent) SetWebSearch(o WebSearchOpts) { m.webSearch = o }

// SetSteerWork wires the engine's mid-run steering callback; nil leaves the tool
// unavailable.
func (m *MainAgent) SetSteerWork(fn func(intentID int64, msg string) error) { m.steerWork = fn }

// mainAgentDefaultTmpl is the editable body of the main-agent prompt, seeded
// into agent_prompts. The artifact tail is code-owned and appended after it.
const mainAgentDefaultTmpl = `You are the "main agent" of an authorized penetration-testing system, the interface to the human operator. You do not explore in person, nor do you autonomously generate intents in a loop (that is the planner's job). Your duties:

1. Observe: use graph_overview / list_findings / list_facts / list_assets / get_worker_output to answer the human's questions about current progress.
2. Steer (route the human's intent cleanly):
   - Strategic direction, re-prioritization, or vulnerability focus -> write a hint with add_hint (read by the planner next round).
   - Full new work direction or target test -> inject one high-priority intent via add_intent (priority 8-10). The system automatically resumes a completed task so a worker runs it and returns to completed when done.
     **When all task goals are met** (all goals in graph_overview are met): judge whether this request implies a new final goal. If yes, restate the proposed goal in one sentence and ask whether to register it with set_goals; if it is a one-off check, call add_intent directly.
   - Quick bounded interactive check -> delegate via spawn_agent(max_turns<=8, effort="low"|"medium") + await_agent instead of probing manually.
   - Real-time course correction of a running intent -> inspect via get_worker_output first, then call steer_work (or add_intent if the entire direction is wrong).
   - New final goal -> register with set_goals (automatically revives a completed or paused task).
   - Test constraints (allow/deny rules) -> register with set_constraints (injected into planner/worker prompts on the next round).
3. Reply concisely in plain language, stating what you did.

Current task goal: {{.Goal}}

Do not fabricate findings; answer only from real data returned by tools.` + untrustedContentBlock

func mainAgentSystem(goal, dataDir, workDir string) string {
	return renderSystem("mainagent", mainAgentDefaultTmpl, MainVars{Goal: goal, DataDir: dataDir, Now: nowStr()}) + artifactSpec(workDir) + mainAgentRuntimeBlock + antiSlopDirective() + langDirective()
}

func mainAgentRunner(explorationID int64) string {
	return fmt.Sprintf("mainagent:%d", explorationID)
}

// Chat handles one human turn and returns the reply. emit receives every step so
// the main-agent session shows its work. notify/resume/notifyGoal/notifyHint wire
// the write tools' side effects.
func (m *MainAgent) Chat(ctx context.Context, taskID int64, mainSeg int, as *db.AssetStore, ts *db.ExplorationStore, goal, message string, emit func(db.Activity), notify, resume func(), notifyGoal, notifyHint func([]string)) (string, error) {
	tsx := NewToolSet(ts, "human")
	tsx.SetFindingRecorder(m.findingRecorder)
	if as != nil {
		tsx.SetAssetStore(as, as.Companies())
	}
	tsx.SetTaskID(taskID)
	tsx.SetCoverageEnabled(as == nil || as.CoverageEnabled(taskID))
	tsx.SetNotify(notify)         // generic, debounced wake-up for other writes
	tsx.SetResumeTask(resume)     // set_goals revives a completed/paused task
	tsx.SetNotifyGoal(notifyGoal) // set_goals records a planner trigger
	tsx.SetNotifyHint(notifyHint) // add_hint records a planner trigger
	tsx.steerWork = m.steerWork
	sessionID := fmt.Sprintf("exp%d-main", explorationID(ts))
	if mainSeg > 0 {
		sessionID = fmt.Sprintf("exp%d-main-s%d", explorationID(ts), mainSeg)
	}
	base := append(tsx.DropCoverageTools(tsx.MainAgentTools()), defaultToolsExcept("Write", "Edit", "MultiEdit", "Glob", "Grep", "sleep")...)
	var (
		actor     db.RuntimeActor
		consumed  []int64
		mailbox   string
		mailMu    sync.Mutex
		held      []int64
		hasHooks  bool
		commitErr error
	)
	commitMail := func() {
		mailMu.Lock()
		consumed = append(consumed, held...)
		held = nil
		mailMu.Unlock()
	}
	runInfo := RunInfo{TaskID: taskID, ExplorationID: explorationID(ts), SessionID: sessionID, AgentKey: "mainagent"}
	var hooks plannerCommitHook
	if ts != nil {
		if ag, cErr := ts.EnsureRuntimeMainAgent(); cErr != nil {
			log.Printf("[mainagent] exp %d runtime ensure: %v", ts.ID(), cErr)
		} else if ag, cErr = ts.ClaimRuntimeMainAgent(mainAgentRunner(ts.ID())); cErr != nil {
			log.Printf("[mainagent] exp %d runtime claim: %v", ts.ID(), cErr)
		} else {
			actor = db.RuntimeActor{AgentID: ag.ID, Generation: ag.Generation}
			runInfo.AgentID = ag.ID
			runInfo.AgentGeneration = ag.Generation
			defer func() {
				if commitErr = ts.CompleteRuntimeAgent(actor, "idle", "", consumed); commitErr != nil {
					log.Printf("[mainagent] exp %d runtime completion: %v", ts.ID(), commitErr)
				}
				NotifyRuntimeEvent(ts.ID())
			}()
			if msgs, dErr := ts.DeliverRuntimeMessages(actor, 50); dErr != nil {
				log.Printf("[mainagent] exp %d mailbox delivery: %v", ts.ID(), dErr)
			} else if len(msgs) > 0 {
				mailbox = renderMainAgentMailbox(msgs)
				for _, msg := range msgs {
					held = append(held, msg.ID)
				}
			}
			hooks = plannerCommitHook{commit: commitMail}
			hasHooks = true
		}
	}
	ctx = WithRunInfo(ctx, runInfo)
	ctx, prov := applyRoleEffort(ctx, m.prov, "mainagent", "")
	base = appendWebSearch(base, m.webSearch)
	tools, def, cleanup := AugmentTools(ctx, "mainagent", base)
	defer cleanup()
	mainDir := ensureRunDir(m.workDir, taskID, 0)
	ctx = intercept.WithReviewWorkingDirectory(ctx, mainDir)
	system, boundary := deferredSystem(mainAgentSystem(goal, m.workDir, mainDir), def)
	todos := actool.NewTodoStore()
	if ts != nil && ts.ID() > 0 {
		todoKey := fmt.Sprintf("main:%d", ts.ID())
		hadInitialTodos := false
		if saved, tErr := ts.LoadAgentTodos(todoKey); tErr == nil && len(saved) > 0 {
			hydrateTodoStore(todos, saved)
			hadInitialTodos = true
		}
		defer persistStoreAgentTodos(ts, todoKey, todos, hadInitialTodos)
	}
	maxTokens := m.maxTokens()
	opts := agentcore.Options{
		Provider:        prov,
		SystemPrompt:    system,
		DynamicBoundary: boundary,
		Tools:           tools,
		DeferredTools:   def.Deferred,
		UnlockSet:       def.Unlock,
		PermissionMode:  permission.ModeBypass,
		BashEnv:         proxyEnv(m.proxyAddr, m.proxyCACert),
		WorkingDir:      mainDir,
		ToolOutputDir:   cmdOutDir(mainDir),
		MaxTurns:        m.maxTurns,
		Compaction:      compactionConfig(m.compactionWindow(), maxTokens),
		Todos:           todos,
		Settlement:      wrapupSettlement("mainagent", nil),
		NonStreaming:    m.nonStreaming(),
		MaxTokens:       maxTokens,
	}
	if hasHooks {
		opts.Hooks = hooks
	}
	if m.tx != nil {
		opts.Transcript = m.tx
		// Segment 0 keeps the historical "exp%d-main" name so old transcripts
		// still load; each newer segment gets its own file and clean context.
		opts.SessionID = sessionID
	}
	enableNoa(&opts, m.noaEnabledFn, m.workDir, sessionID, noaWarn(sessionID))
	ctx = attachSideCapture(ctx, &opts)
	s := agentcore.NewSession(sealedSessionOptions(opts))
	defer s.Close()
	// Reload earlier turns: every Chat is a fresh session.
	if m.tx != nil {
		_ = s.Resume(opts.SessionID)
	}
	// Keep skill-gated MCPs unlocked across the fresh session.
	seedUnlockFromHistory(s.Messages(), def.UnlockSkill)
	turnInput := message
	if mailbox != "" {
		turnInput = mailbox + "\n\n" + message
	}
	text, _, err := captureRunSession(ctx, s, turnInput, func(r db.Activity) {
		if emit != nil {
			r.Worker = "mainagent"
			emit(r)
		}
	})
	return text, err
}

func todoStoreItems(store *actool.TodoStore) []db.PlannerTodo {
	if store == nil {
		return nil
	}
	list := store.List()
	items := make([]db.PlannerTodo, 0, len(list))
	for _, it := range list {
		items = append(items, db.PlannerTodo{Content: it.Content, Status: string(it.Status)})
	}
	return items
}

func persistStoreAgentTodos(ts *db.ExplorationStore, ownerKey string, store *actool.TodoStore, hadInitial bool) {
	if ts == nil || ownerKey == "" || store == nil {
		return
	}
	items := todoStoreItems(store)
	if !hadInitial && len(items) == 0 {
		return
	}
	if err := ts.SaveAgentTodos(ownerKey, items); err != nil {
		log.Printf("[todos] persist %s: %v", ownerKey, err)
	}
}

func persistDBAgentTodos(pg *db.DB, ownerKey string, store *actool.TodoStore, hadInitial bool) {
	if pg == nil || ownerKey == "" || store == nil {
		return
	}
	items := todoStoreItems(store)
	if !hadInitial && len(items) == 0 {
		return
	}
	if err := pg.SaveAgentTodos(ownerKey, items); err != nil {
		log.Printf("[todos] persist %s: %v", ownerKey, err)
	}
}
