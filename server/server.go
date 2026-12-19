// SPDX-License-Identifier: AGPL-3.0-or-later
// Server composition, LLM/profile plumbing and the HTTP route table.

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/guard"
	"github.com/itskaism/kudeta/intercept"
	"github.com/itskaism/kudeta/llmpool"
	"github.com/itskaism/kudeta/llmrec"
	"github.com/itskaism/kudeta/report"
	"github.com/itskaism/kudeta/scope"
	"github.com/itskaism/kudeta/stealth"
	"github.com/itskaism/kudeta/traffic"
)

// BuildVersion carries the backend version stamped in by cmd/kudeta at link time
// (-ldflags "-X main.version=<tag>"). Local builds keep "dev". GET /api/health
// reports it to the UI.
var BuildVersion = "dev"

// Server owns the engine, the per-task queues and every cache behind the JSON
// API that the shadcn/ui frontend talks to.
type Server struct {
	m      *Manager
	engine *Engine
	ctx    context.Context

	skillDir string // directory holding skill subdirectories
	jwtKey   []byte // HS256 secret, loaded from or generated into keyDir

	// authMu covers the first-run setup token, the cached password hash (tokens
	// are signed from it — see auth.go signingKey) and the attempt limiter.
	// initMu serialises the check-then-set in /api/auth/init.
	authMu         sync.Mutex
	initMu         sync.Mutex
	setupToken     string
	passHash       string
	passHashLoaded bool
	passHashAt     time.Time
	loginLimiter   *authLimiter
	totpPending    map[int64]string // operator id → unverified seed (restart drops it)
	// stealth rotates the browser identity handed to spawned curl/wget (opsec).
	stealthMu sync.Mutex
	stealth   *stealth.Rotator
	// opsecMu serialises pool/config application so a settings save and a pool
	// refresh cannot interleave writes. refreshMu drops overlapping refreshes;
	// opsecRefreshExec is the refresh command and is swapped in tests.
	opsecMu          sync.Mutex
	refreshMu        sync.Mutex
	opsecRefreshExec func(ctx context.Context, dir, path string) error

	// concMu serialises admission and reconcile so both cannot read the same
	// free-slot snapshot and over-promote tasks past the cap.
	concMu sync.Mutex

	cfgMu     sync.Mutex
	chatAgent *agent.ChatAgent // chat-page runner; nil while no LLM is installed
	// llmProv is the global provider with recorder and failover applied by
	// applyLLM. Task routers fall back to it once their explicit chain is empty.
	llmProv   llm.Provider
	llmDirect llm.Provider // bare global provider, before the failover pool
	llmCfg    agent.Config // active LLM config (without exposing the key)
	llmOn     bool
	llmProf   string // active profile name, used as the llmrec tag

	// chatBusy tracks the per-task main-agent run. Chat turns are launched on the
	// server context and answered immediately, so a reload cannot kill them; the
	// map keeps one run at a time per task so turns cannot interleave in the
	// shared exp<id>-main transcript.
	chatMu   sync.Mutex
	chatBusy map[string]bool
	// chatCancel stores the cancel func of each live conversation run (keyed by
	// convBusyKey) so a stop aborts only that session. Guarded by chatMu; it does
	// not touch the P3 trigger queue, which just moves to its next fire.
	chatCancel      map[string]context.CancelCauseFunc
	operatorWaiters sync.Map // question id -> *operatorWaiter; only its originating run may consume an answer

	// triggerQ holds queued P3 fires per agent. Each agent's pump launches up to
	// the limit its policy allows: a serial policy means one run (optionally
	// merging event fires), parallel means trigger_max_parallel (0 = unbounded)
	// with no merging. triggerActive counts live runs and is decremented on
	// completion to refill the freed slot; triggerCfg remembers the last policy
	// so the pump never queries the database under queueMu. Different agents run
	// concurrently. The queue lives in memory: a restart drops pending fires and
	// the scheduler re-fires them from its watermarks.
	queueMu       sync.Mutex
	triggerQ      map[string][]triggeredRun
	triggerActive map[string]int
	triggerCfg    map[string]triggerBehavior

	// profChatAgents caches a per-profile chat runner, built on first use and
	// dropped whenever a profile is saved, activated or deleted.
	profMu         sync.Mutex
	profChatAgents map[int64]*agent.ChatAgent

	// provByProfile keeps a single provider per profile id, so agents bound or
	// pinned to one profile share an instance and therefore one rate limiter.
	// applyLLM resolves the active profile here too, keeping global fallback and
	// task chains from doubling the configured request rate. Cleared on profile
	// edits and repopulated by the active reapply.
	provCacheMu   sync.Mutex
	provByProfile map[int64]*provEntry
	provCacheGen  uint64

	// llmHealth is the process-wide circuit breaker for failover. It stays
	// outside the provider caches on purpose: rebuilding a chain must not erase
	// what is known about exhausted or throttled backends.
	llmHealth *llmpool.Registry

	// An explicit task chain is served by one task-scoped dynamic provider shared
	// by goals, planner, workers and the main agent. The bundle outlives profile
	// switches; each call reads the profile persisted as current.
	taskAgentMu sync.Mutex
	taskAgents  map[string]*taskAgentBundle

	// Cold archives are drained by one FIFO worker. The buffered wake channel
	// coalesces bursts while the database stays authoritative.
	archiveWake chan struct{}
	archiveWG   sync.WaitGroup
	retentionMu sync.Mutex
	side        *sideQuestionState
}

// provEntry pairs a cached provider with the config it was built from.
type provEntry struct {
	prov llm.Provider
	cfg  agent.Config
}

// triggeredRun is one queued P3 fire waiting for its turn. taskID plus
// mergeable let the drainer fold several event triggers of the same task into
// one conversation; interval fires never merge.
type triggeredRun struct {
	agentKey  string
	title     string
	message   string // event body (phrase + tool/args/results), without task header
	taskID    int64  // originating task for finding/goal events; 0 otherwise
	taskDesc  string // task description, shared by all fires of the task
	taskGoal  string // task goal, shared by all fires of the task
	mergeable bool   // finding/goal event that may merge by taskID
}

func New(ctx context.Context, m *Manager, skillDir string, dataDir string, keyDir string) *Server {
	key, err := loadOrCreateJWTKey(keyDir, dataDir)
	if err != nil {
		log.Fatalf("[auth] JWT key: %v", err)
	}
	s := &Server{m: m, engine: NewEngine(m), ctx: ctx, skillDir: skillDir, jwtKey: key, chatBusy: map[string]bool{},
		chatCancel: map[string]context.CancelCauseFunc{}, triggerQ: map[string][]triggeredRun{},
		triggerActive: map[string]int{}, triggerCfg: map[string]triggerBehavior{},
		profChatAgents: map[int64]*agent.ChatAgent{},
		provByProfile:  map[int64]*provEntry{}, llmHealth: newLLMHealthRegistry(m.pg),
		taskAgents: map[string]*taskAgentBundle{}, archiveWake: make(chan struct{}, 1)}
	s.initSideQuestions()
	// Warm the stored password; on a blank database seed it from
	// KUDETA_ADMIN_PASSWORD or mint the first-run setup token.
	s.bootstrapAuth()
	agent.OpsecEnabled = s.m.OpsecEnabled
	if s.m.OpsecEnabled() {
		s.startStealth()
	}
	// Strict must be in the environment before the wrappers can act on it.
	if v, ok, _ := s.m.pg.GetSetting(settingOpsecStrict); ok && v == "1" {
		_ = os.Setenv("OPSEC_STRICT", "1")
	}
	s.applyOpsecPool()
	if s.m.OpsecVPN() {
		s.startWarp()
	}
	s.startOpsecRefresh()
	// The circuit-breaker thresholds sit on the failure path: push the retry
	// policy into the registry now and again on every policy save.
	s.applyRetryPolicy()
	// Tasks all run through a stable task router. An empty chain is resolved by
	// the router through agent bindings and then the global provider, so a chain
	// added while a task runs is picked up on its next call.
	s.engine.SetAuthoritativeAgentResolver(func(t *Task) (*agent.Planner, *agent.Worker) {
		if !s.taskRuntimeAvailable(t, "planner", "worker") {
			return nil, nil
		}
		b := s.agentsForTask(t)
		return b.pl, b.wk
	})
	// Global readiness (Ready()/llm_configured) means a global provider exists.
	// Whether a particular task can run is answered by the resolver above.
	s.engine.SetReadiness(func() bool {
		s.cfgMu.Lock()
		defer s.cfgMu.Unlock()
		return s.llmOn
	})
	// Feed DB-stored prompt templates to the agents; without an override row the
	// built-in defaults stay in force.
	if m.pg != nil {
		agent.PromptOverride = func(key string) (string, bool) {
			a, err := m.pg.GetAgentByKey(key)
			if err != nil || a == nil {
				return "", false
			}
			t, err := m.pg.CurrentPrompt(a.ID)
			if err != nil || t == "" {
				return "", false
			}
			return t, true
		}
		// Wrap-up (settlement) prompt: empty column keeps the default.
		agent.WrapupOverride = func(key string) (string, bool) {
			a, err := m.pg.GetAgentByKey(key)
			if err != nil || a == nil || a.WrapupPrompt == "" {
				return "", false
			}
			return a.WrapupPrompt, true
		}
		// Wrap-up turn budget: zero or missing keeps the per-agent default.
		agent.WrapupMaxTurnsOverride = func(key string) (int, bool) {
			a, err := m.pg.GetAgentByKey(key)
			if err != nil || a == nil || a.WrapupMaxTurns <= 0 {
				return 0, false
			}
			return a.WrapupMaxTurns, true
		}
		// Timeout-triggered wrap-up prompt for worker/planner: empty keeps default.
		agent.WrapupTaskTimeoutOverride = func(key string) (string, bool) {
			a, err := m.pg.GetAgentByKey(key)
			if err != nil || a == nil || a.TaskTimeoutWrapupPrompt == "" {
				return "", false
			}
			return a.TaskTimeoutWrapupPrompt, true
		}
		agent.WrapupTaskTimeoutTurnsOverride = func(key string) (int, bool) {
			a, err := m.pg.GetAgentByKey(key)
			if err != nil || a == nil || a.TaskTimeoutWrapupMaxTurns <= 0 {
				return 0, false
			}
			return a.TaskTimeoutWrapupMaxTurns, true
		}
		guard.DefaultScopeProvider = s.scopeForContext
		agent.OpenExecutionBoundary = s.openExecutionBoundary
		recoveryCtx, recoveryCancel := context.WithTimeout(context.Background(), 5*time.Second)
		recoveryErr := m.pg.RecoverExecutionJobs(recoveryCtx)
		recoveryCancel()
		if recoveryErr != nil {
			log.Printf("recover execution receipts: %v", recoveryErr)
		}
		agent.OpenRunStore = func(context.Context, agent.RunInfo) (*db.DB, error) {
			if recoveryErr != nil {
				return nil, fmt.Errorf("execution receipt recovery failed: %w", recoveryErr)
			}
			return m.pg, nil
		}
		s.applyTargetRateLimit()
		wireAgentAugment(m.pg, s.skillDir, s.hostTools) // expose skills/MCP plus traffic and orchestration tools
		domainReg := buildDomainReg(m.Assets())
		wireTools(m.pg, domainReg)   // built-in tool table: per-agent filtering, overrides, defaults
		seedPrompts(m.pg)            // seed default prompt bodies when missing
		warnBrokenSkills(s.skillDir) // report skills whose frontmatter did not parse
		s.seedOrchestrationTools()   // seed cross-task orchestration tools
		if err := s.seedFindingRetester(); err != nil {
			log.Printf("[retester] seed: %v", err)
		}
		if err := m.pg.SeedBuiltinSkillVisibility(); err != nil {
			log.Printf("[skills] seed visibility: %v", err)
		}
		go s.evidenceStore().RunGC(s.ctx)
		s.seedPythonInterpreter()     // detect and store a python interpreter when none is set
		go newScheduler(s).Run(s.ctx) // P3 scheduling for custom agents
		// IM push runs beside the scheduler: its 3 s latency budget and the
		// scheduler's cadence differ, and neither may stall the other.
		go newNotifier(s).Run(s.ctx)
		// Prime tool caches of enabled MCPs that have none, off the startup path.
		go s.discoverEmptyMCPsOnStartup()
		logSink.SetDB(ctx, m.pg) // restore the last 100 rows and persist asynchronously
	}
	// A persisted config wins over the environment.
	if cfg, ok := s.loadLLMConfig(); ok {
		if err := s.applyLLM(cfg); err != nil {
			log.Printf("[engine] saved LLM config init failed — engine idle: %v", err)
		} else {
			log.Printf("[engine] LLM configured from DB: %s / %s", cfg.Provider(), cfg.Model)
		}
	} else if cfg, ok := agent.FromEnv(); ok {
		if err := s.applyLLM(cfg); err != nil {
			log.Printf("[engine] env provider init failed — engine idle: %v", err)
		} else {
			log.Printf("[engine] LLM configured from env: %s / %s", cfg.Provider(), cfg.Model)
		}
	} else {
		log.Printf("[engine] no LLM provider configured — engine idle until set via /api/llm or env")
	}
	s.restoreTaskRuntimes()
	go s.reconcileConcurrency()
	s.startTaskArchiveWorker()
	s.startRetentionWorker()
	s.wireInterceptReviewer() // model fallback for commands no interception rule matched
	return s
}

// restoreTaskRuntimes pauses interrupted runs, preserves explicit task pauses,
// and restores deadline coordinators and admitted-task scheduling.
func (s *Server) restoreTaskRuntimes() {
	m := s.m
	// Reload the task list from disk and honour persisted pause state so a task
	// paused before the restart comes back paused.
	for _, t := range m.LoadExisting() {
		lifecycle := t.lifecycleSnapshot()
		s.recoverAgentRuntime(t)
		if lifecycle.Paused {
			s.engine.Pause(t.ID, agent.AbortPausedOnReload)
		}
		// A deadline coordinator runs independently of the planner/worker loop,
		// so even inactive tasks get their wrap-up after a restart; an expired
		// deadline wraps up immediately.
		if !isTerminalStatus(lifecycle.Status) {
			s.engine.startDeadlineCoordinator(s.ctx, t)
		}
	}
	// Restart every task admitted before shutdown. Reviving only the UI's active
	// task would leave other non-queued tasks holding concurrency slots without
	// loops, which can block the FIFO forever. Paused loops stay idle and queued
	// tasks wait for admission below.
	for _, t := range m.List() {
		lifecycle := t.lifecycleSnapshot()
		if !lifecycle.Queued && !isTerminalStatus(lifecycle.Status) {
			s.engine.Run(s.ctx, t)
		}
	}
}

// agentMaxTurns reports max_turns for an agent key; 0 means unlimited and is
// also the fallback without a DB row.
func (s *Server) agentMaxTurns(key string) int {
	if s.m.pg == nil {
		return 0
	}
	a, err := s.m.pg.GetAgentByKey(key)
	if err != nil || a == nil {
		return 0
	}
	return a.MaxTurns
}

// agentRunSeconds reports the wall-clock run budget for an agent key. Zero means
// unlimited; the schema default of 1200 applies without a DB row.
func (s *Server) agentRunSeconds(key string) int {
	if s.m.pg == nil {
		return 1200
	}
	a, err := s.m.pg.GetAgentByKey(key)
	if err != nil || a == nil {
		return 1200
	}
	return a.RunSecs
}

// loadLLMConfig reads the active profile and turns it into an agent config.
func (s *Server) loadLLMConfig() (agent.Config, bool) {
	p, err := s.m.pg.ActiveProfile()
	if err != nil || p == nil {
		return agent.Config{}, false
	}
	cfg := agent.ConfigFrom(p.Format, p.Model, p.BaseURL, p.APIKey, p.Proxy)
	cfg.RatePerSecond, cfg.RatePerMinute = p.RatePerSecond, p.RatePerMinute
	cfg.ContextWindowK = p.ContextWindowK
	cfg.ThinkingType = p.ThinkingType
	cfg.ReasoningEffort = p.ReasoningEffort
	cfg.Stream = p.Streaming
	cfg.MaxTokens, cfg.MaxTokensField = p.MaxTokens, p.MaxTokensField
	cfg.SessionHeaderKey = p.SessionHeaderKey
	s.applyProfileRetry(&cfg, p)
	// Ollama runs keyless; the other formats need a key.
	if cfg.APIKey == "" && cfg.NeedsAPIKey() {
		return cfg, false
	}
	s.cfgMu.Lock()
	s.llmProf = p.Name
	s.cfgMu.Unlock()
	return cfg, true
}

// saveLLMConfig stores cfg as the active "default" profile.
func (s *Server) saveLLMConfig(cfg agent.Config) error {
	// Provider() yields one of the three format strings accepted by the DB CHECK
	// constraint (anthropic / openai / openai-responses).
	format := cfg.Provider()
	var id int64
	// The legacy endpoint takes no failover, streaming or output-cap fields, so
	// carry the stored values through. Otherwise every save would reset priority,
	// pool_exclude, streaming and the output caps to their zero values.
	var priority int
	var poolExclude bool
	streaming := true // legacy rows and fresh saves stream by default
	var maxTokens int
	var maxTokensField string
	var sessionHeaderKey string
	var retry db.RetryOverride
	if profs, _ := s.m.pg.ListProfiles(); profs != nil {
		for _, p := range profs {
			if p.Name == "default" {
				id, priority, poolExclude, streaming = p.ID, p.Priority, p.PoolExclude, p.Streaming
				maxTokens, maxTokensField = p.MaxTokens, p.MaxTokensField
				sessionHeaderKey = p.SessionHeaderKey
				retry = p.Retry
				break
			}
		}
	}
	newID, err := s.m.pg.SaveProfile(&db.LLMProfile{
		ID: id, Name: "default", Format: format, Model: cfg.Model, BaseURL: cfg.BaseURL, Proxy: cfg.Proxy,
		APIKey: cfg.APIKey, RatePerSecond: cfg.RatePerSecond, RatePerMinute: cfg.RatePerMinute,
		ContextWindowK: cfg.ContextWindowK, ThinkingType: cfg.ThinkingType, ReasoningEffort: cfg.ReasoningEffort, IsDefault: true,
		Priority: priority, PoolExclude: poolExclude, Streaming: streaming,
		MaxTokens: maxTokens, MaxTokensField: maxTokensField, SessionHeaderKey: sessionHeaderKey,
		Retry: retry,
	})
	if err != nil {
		return err
	}
	return s.m.pg.SetActiveProfile(newID)
}

// reapplyActiveProfile reloads the engine from the active profile after a save
// or activation. Failures are logged; the running engine stays as it was.
func (s *Server) reapplyActiveProfile() {
	cfg, ok := s.loadLLMConfig()
	if !ok {
		return
	}
	if err := s.applyLLM(cfg); err != nil {
		log.Printf("[engine] reapply active profile failed: %v", err)
		return
	}
	log.Printf("[engine] LLM reapplied from active profile: %s / %s", cfg.Provider(), cfg.Model)
}

// webSearchFor keeps the global search backend and key but lets the agent's own
// web_search flag decide whether search is on.
func (s *Server) webSearchFor(key string) agent.WebSearchOpts {
	o := s.m.WebSearchOpts()
	if a, err := s.m.pg.GetAgentByKey(key); err != nil || a == nil || !a.WebSearch {
		o.Enabled = false
	}
	return o
}

// nonStreamingResolver freezes a profile's streaming choice for the agents it
// builds; a profile change rebuilds them through applyLLM.
func nonStreamingResolver(cfg agent.Config) func() bool {
	nonStreaming := !cfg.Stream
	return func() bool { return nonStreaming }
}

// maxTokensResolver freezes a profile's per-reply output cap.
func maxTokensResolver(cfg agent.Config) func() int {
	maxTokens := cfg.MaxTokens
	return func() int { return maxTokens }
}

// applyLLM installs cfg as the global active provider and rebuilds the chat
// runner. It is safe on a live server, which is how the UI changes providers.
func (s *Server) applyLLM(cfg agent.Config) error {
	var prov llm.Provider
	// Match the provider cache when this config is the stored active profile, so
	// task chains and bindings share one rate limiter with the global path.
	if active, _ := s.m.pg.ActiveProfile(); active != nil {
		if activeCfg, ok := s.loadProfileConfig(active.ID); ok && activeCfg == cfg {
			prov, _, _ = s.providerForProfile(active.ID)
		}
	}
	if prov == nil {
		var err error
		prov, err = cfg.NewProvider()
		if err != nil {
			return err
		}
		// Configs from the environment have no profile cache key.
		s.cfgMu.Lock()
		profName := s.llmProf
		s.cfgMu.Unlock()
		prov = llmrec.Wrap(prov, s.m.PG(), cfg.Model, profName, cfg.ThinkingType, cfg.ReasoningEffort, s.m.LLMRecordEnabled)
		prov = bindSideProvider(prov, cfg, 0, profName)
	}
	s.cfgMu.Lock()
	s.llmDirect = prov
	s.cfgMu.Unlock()
	// The failover pool (off by default) wraps the active profile and walks to
	// the next one when it is unavailable. Only this global path is affected;
	// bound and pinned profiles keep their own provider unless poolForBinding
	// says otherwise. With the pool off, or without alternatives, prov is
	// returned unchanged.
	if act, err := s.m.pg.ActiveProfile(); err == nil && act != nil {
		prov = s.poolForActive(act.ID, prov, cfg)
	}
	// Plans and workers are always task-routed, so no global pair is built here.
	// Global readiness still comes from s.llmOn, set below.

	tx := transcript.NewStore(filepath.Join(s.m.dir, "transcripts"))
	win := cfg.CompactionWindow()
	// The chat runner stays global because one instance serves many agent keys;
	// its per-agent binding is resolved per turn in chatAgentForProfile. Task main
	// agents are built per task in agentsForTask.
	s.cfgMu.Lock()
	// Many agents share this runner, so it holds the global search options and
	// lets each conversation decide whether to enable them. Chat always uses the
	// active profile.
	s.chatAgent = agent.NewChatAgent(prov, cfg.Model, s.m.dir, tx, win) // chat page runner
	s.chatAgent.SetProxy(s.m.ProxyAddr(), s.m.ProxyCACert())
	s.chatAgent.SetWebSearch(s.m.WebSearchOpts())
	s.chatAgent.SetGuard(s.chatGuard())
	s.chatAgent.SetNonStreaming(nonStreamingResolver(cfg))
	s.chatAgent.SetMaxTokens(maxTokensResolver(cfg))
	s.chatAgent.SetNoaEnabled(s.m.NoaCompactionEnabled) // experimental noa compaction, read per run
	s.llmProv = prov
	s.llmCfg = cfg
	s.llmOn = true
	s.cfgMu.Unlock()
	s.invalidateTaskAgents()

	// Nudge the active task so one created while idle starts exploring.
	if t := s.m.ActiveTask(); t != nil {
		t.Notify()
	}
	return nil
}

// loadProfileConfig builds a config from one profile id. ok is false when the
// profile is missing or lacks a key the format requires.
func (s *Server) loadProfileConfig(id int64) (agent.Config, bool) {
	p, err := s.m.pg.ProfileByID(id)
	if err != nil || p == nil {
		return agent.Config{}, false
	}
	cfg := agent.ConfigFrom(p.Format, p.Model, p.BaseURL, p.APIKey, p.Proxy)
	cfg.RatePerSecond, cfg.RatePerMinute = p.RatePerSecond, p.RatePerMinute
	cfg.ContextWindowK = p.ContextWindowK
	cfg.ThinkingType = p.ThinkingType
	cfg.ReasoningEffort = p.ReasoningEffort
	cfg.Stream = p.Streaming
	cfg.MaxTokens, cfg.MaxTokensField = p.MaxTokens, p.MaxTokensField
	cfg.SessionHeaderKey = p.SessionHeaderKey
	s.applyProfileRetry(&cfg, p)
	if cfg.APIKey == "" && cfg.NeedsAPIKey() {
		return cfg, false
	}
	return cfg, true
}

// effectiveProfileForAgent picks the profile an agent runs on: its binding wins,
// then the caller's pin, then nil so the caller falls back to the active profile.
// Deleted targets are nulled by the FK; unusable ones are dropped by
// loadProfileConfig downstream.
func (s *Server) effectiveProfileForAgent(agentKey string, pinID *int64) *int64 {
	if s.m.pg != nil && agentKey != "" {
		if a, _ := s.m.pg.GetAgentByKey(agentKey); a != nil && a.LLMProfileID != nil {
			return a.LLMProfileID
		}
	}
	return pinID
}

// resolveChatAgent selects the runner for one conversation: the agent binding or
// the conversation's profile first, the global config only as a fallback. The
// send precheck and the background runner must both use it, otherwise a
// conversation with a valid profile is still rejected when no global is active.
func (s *Server) resolveChatAgent(c *db.Conversation) *agent.ChatAgent {
	ca := s.chatAgentRef()
	if eff := s.effectiveProfileForAgent(c.AgentKey, c.LLMProfileID); eff != nil {
		if pa := s.chatAgentForProfile(*eff); pa != nil {
			ca = pa
		}
	}
	return ca
}

// chatUnavailableReason tells the user which step is missing — no profile, none
// active, none picked — instead of a flat "not configured".
func (s *Server) chatUnavailableReason() string {
	if s.m.pg != nil {
		if profiles, err := s.m.pg.ListProfiles(); err == nil && len(profiles) == 0 {
			return "No LLM configured yet: go to System → LLM Profiles to add one"
		}
		if active, err := s.m.pg.ActiveProfile(); err == nil && active == nil {
			return "No active LLM profile: activate one under System → LLM Profiles, or pick one for this conversation"
		}
	}
	return "Cannot start a conversation because the LLM is not ready: in System → LLM Settings, make sure there is an available and enabled configuration"
}

// providerForProfile returns the cached provider and config for a profile,
// building them once when absent. ok=false tells the caller to fall back to the
// global pair.
func (s *Server) providerForProfile(id int64) (llm.Provider, agent.Config, bool) {
	s.provCacheMu.Lock()
	if e := s.provByProfile[id]; e != nil {
		s.provCacheMu.Unlock()
		return e.prov, e.cfg, true
	}
	generation := s.provCacheGen
	s.provCacheMu.Unlock()
	cfg, ok := s.loadProfileConfig(id)
	if !ok {
		return nil, agent.Config{}, false
	}
	prov, err := cfg.NewProvider()
	if err != nil {
		log.Printf("[engine] build provider for LLM profile %d failed: %v", id, err)
		return nil, agent.Config{}, false
	}
	// Record with the profile name attached.
	if p, _ := s.m.pg.ProfileByID(id); p != nil {
		prov = llmrec.Wrap(prov, s.m.PG(), cfg.Model, p.Name, cfg.ThinkingType, cfg.ReasoningEffort, s.m.LLMRecordEnabled)
		prov = bindSideProvider(prov, cfg, id, p.Name)
	}
	s.provCacheMu.Lock()
	if generation != s.provCacheGen { // cache was dropped while building; start over
		s.provCacheMu.Unlock()
		return s.providerForProfile(id)
	}
	if e := s.provByProfile[id]; e != nil { // another caller won the race
		prov, cfg = e.prov, e.cfg
	} else {
		s.provByProfile[id] = &provEntry{prov: prov, cfg: cfg}
		log.Printf("[engine] built provider for LLM profile %d (%s / %s)", id, cfg.Provider(), cfg.Model)
	}
	s.provCacheMu.Unlock()
	return prov, cfg, true
}

// chatAgentForProfile returns the cached chat runner for a profile, or nil when
// the profile is missing or keyless.
func (s *Server) chatAgentForProfile(id int64) *agent.ChatAgent {
	s.profMu.Lock()
	cached := s.profChatAgents[id]
	s.profMu.Unlock()
	if cached != nil {
		return cached
	}
	prov, cfg, ok := s.providerForProfile(id)
	if !ok {
		return nil
	}
	tx := transcript.NewStore(filepath.Join(s.m.dir, "transcripts"))
	ca := agent.NewChatAgent(s.poolForBinding(id, prov, cfg), cfg.Model, s.m.dir, tx, cfg.CompactionWindow())
	ca.SetProxy(s.m.ProxyAddr(), s.m.ProxyCACert())
	ca.SetWebSearch(s.m.WebSearchOpts())
	ca.SetGuard(s.chatGuard())
	ca.SetNonStreaming(nonStreamingResolver(cfg))
	ca.SetMaxTokens(maxTokensResolver(cfg))
	ca.SetNoaEnabled(s.m.NoaCompactionEnabled) // experimental noa compaction, read per run
	s.profMu.Lock()
	if ex := s.profChatAgents[id]; ex != nil { // another caller won the race
		ca = ex
	} else {
		s.profChatAgents[id] = ca
	}
	s.profMu.Unlock()
	return ca
}

// invalidateProfileAgents drops the per-profile chat and provider caches so edits,
// activations, deletes and binding changes rebuild pinned task agents and
// re-resolve bound models on their next round.
func (s *Server) invalidateProfileAgents() {
	s.profMu.Lock()
	s.profChatAgents = map[int64]*agent.ChatAgent{}
	s.profMu.Unlock()
	s.provCacheMu.Lock()
	s.provCacheGen++
	s.provByProfile = map[int64]*provEntry{}
	s.provCacheMu.Unlock()
	s.invalidateTaskAgents()
}

func (s *Server) chatAgentRef() *agent.ChatAgent {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	return s.chatAgent
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.registerSideRoutes(mux)

	// Auth routes — exempt from JWT check (handled in requireAuth)
	mux.HandleFunc("GET /api/auth/status", s.authStatus)
	mux.HandleFunc("POST /api/auth/init", s.authInit)
	mux.HandleFunc("POST /api/auth/login", s.authLogin)
	mux.HandleFunc("POST /api/auth/change-password", s.authChangePassword)
	mux.HandleFunc("GET /api/auth/totp/status", s.totpStatus)
	mux.HandleFunc("POST /api/auth/totp/setup", s.totpSetup)
	mux.HandleFunc("POST /api/auth/totp/enable", s.totpEnable)
	mux.HandleFunc("POST /api/auth/totp/disable", s.totpDisable)
	// API tokens: every operator manages their own; admins manage anyone's.
	mux.HandleFunc("GET /api/auth/tokens", s.listAPITokens)
	mux.HandleFunc("POST /api/auth/tokens", s.createAPIToken)
	mux.HandleFunc("DELETE /api/auth/tokens/{id}", s.revokeAPIToken)

	// Operator accounts (admin only).
	mux.HandleFunc("GET /api/operators", s.listOperators)
	mux.HandleFunc("POST /api/operators", s.createOperator)
	mux.HandleFunc("PATCH /api/operators/{id}", s.updateOperator)
	mux.HandleFunc("DELETE /api/operators/{id}", s.deleteOperator)
	mux.HandleFunc("POST /api/operators/{id}/password", s.resetOperatorPassword)

	mux.HandleFunc("GET /api/health", s.health)
	mux.HandleFunc("GET /api/stats", s.stats)
	mux.HandleFunc("GET /api/logs", s.getLogs)
	mux.HandleFunc("GET /api/logs/history", s.getLogsHistory)
	mux.HandleFunc("GET /api/logs/stream", s.streamLogs)

	mux.HandleFunc("GET /api/tasks", s.listTasks)
	mux.HandleFunc("POST /api/tasks", s.createTaskAttributed)
	mux.HandleFunc("GET /api/skill-gaps", s.skillGaps)
	mux.HandleFunc("GET /api/task-categories", s.pgListTaskCategories)
	mux.HandleFunc("POST /api/task-categories", s.pgCreateTaskCategory)
	mux.HandleFunc("PATCH /api/task-categories/{id}", s.pgRenameTaskCategory)
	mux.HandleFunc("DELETE /api/task-categories/{id}", s.pgDeleteTaskCategory)
	mux.HandleFunc("POST /api/tasks/category/batch", s.updateTasksCategoryBatch)
	mux.HandleFunc("GET /api/task-templates", s.pgListTaskTemplates)
	mux.HandleFunc("POST /api/task-templates", s.pgCreateTaskTemplate)
	mux.HandleFunc("PATCH /api/task-templates/{id}", s.pgUpdateTaskTemplate)
	mux.HandleFunc("DELETE /api/task-templates/{id}", s.pgDeleteTaskTemplate)
	mux.HandleFunc("GET /api/tasks/{id}", s.getTask)
	mux.HandleFunc("GET /api/tasks/{id}/outcome", s.taskOutcome)
	mux.HandleFunc("GET /api/tasks/{id}/lessons", s.taskLessons)
	mux.HandleFunc("POST /api/tasks/{id}/lessons/extract", s.extractTaskLessons)
	mux.HandleFunc("PATCH /api/tasks/{id}", s.updateTaskMetadata)
	mux.HandleFunc("PATCH /api/tasks/{id}/category", s.updateTaskCategory)
	// task-level asset interception/allow rules
	mux.HandleFunc("GET /api/tasks/{id}/intercept-rules", s.taskInterceptListRules)
	mux.HandleFunc("POST /api/tasks/{id}/intercept-rules", s.taskInterceptCreateRule)
	mux.HandleFunc("PUT /api/tasks/{id}/intercept-rules/{rid}", s.taskInterceptUpdateRule)
	mux.HandleFunc("DELETE /api/tasks/{id}/intercept-rules/{rid}", s.taskInterceptDeleteRule)
	mux.HandleFunc("POST /api/tasks/{id}/intercept-rules/{rid}/toggle", s.taskInterceptToggleRule)
	mux.HandleFunc("POST /api/tasks/control/batch", s.controlTasksBatch)
	mux.HandleFunc("GET /api/task-archives", s.listTaskArchives)
	mux.HandleFunc("GET /api/task-archives/{id}", s.getTaskArchive)
	mux.HandleFunc("GET /api/tasks/{id}/credentials", s.listTaskCredentials)
	mux.HandleFunc("POST /api/tasks/{id}/credentials", s.addTaskCredential)
	mux.HandleFunc("DELETE /api/tasks/{id}/credentials/{cid}", s.deleteTaskCredential)
	mux.HandleFunc("POST /api/tasks/{id}/archive", s.queueTaskArchive)
	mux.HandleFunc("POST /api/tasks/archive/batch", s.queueTaskArchivesBatch)
	mux.HandleFunc("POST /api/task-archives/{id}/restore", s.queueTaskArchiveRestore)
	mux.HandleFunc("POST /api/task-archives/restore/batch", s.restoreTaskArchivesBatch)
	mux.HandleFunc("DELETE /api/task-archives/{id}", s.queueTaskArchiveDelete)
	mux.HandleFunc("POST /api/task-archives/delete/batch", s.deleteTaskArchivesBatch)
	mux.HandleFunc("GET /api/tasks/{id}/coverage", s.taskCoverage)
	mux.HandleFunc("GET /api/tasks/{id}/coverage-graph", s.taskCoverageGraph)
	mux.HandleFunc("GET /api/tasks/{id}/asset-refs", s.taskAssetRefs)
	mux.HandleFunc("POST /api/tasks/{id}/assets", s.attachTaskAssets)
	mux.HandleFunc("DELETE /api/tasks/{id}/assets/{assetID}", s.detachTaskAsset)
	mux.HandleFunc("GET /api/tasks/{id}/intent-assets", s.taskIntentAssets)

	// workspace file manager (over workDir)
	mux.HandleFunc("GET /api/workspace/list", s.wsList)
	mux.HandleFunc("GET /api/workspace/read", s.wsRead)
	mux.HandleFunc("POST /api/workspace/write", s.wsWrite)
	mux.HandleFunc("POST /api/workspace/mkdir", s.wsMkdir)
	mux.HandleFunc("DELETE /api/workspace/delete", s.wsDelete)
	mux.HandleFunc("GET /api/workspace/download", s.wsDownload)
	mux.HandleFunc("POST /api/workspace/upload", s.wsUpload)
	mux.HandleFunc("GET /api/tasks/{id}/scope", s.taskScopeList)
	mux.HandleFunc("POST /api/tasks/{id}/scope", s.taskScopeAdd)
	mux.HandleFunc("DELETE /api/tasks/{id}/scope/{sid}", s.taskScopeDelete)
	mux.HandleFunc("GET /api/tasks/{id}/goals", s.listGoals)                       // goal management: list all goals of this task
	mux.HandleFunc("POST /api/tasks/{id}/goals", s.addGoal)                        // goal management: human-added goal (revives the task)
	mux.HandleFunc("PATCH /api/tasks/{id}/goals/{gid}", s.editGoal)                // goal management: edit a goal (revives the task)
	mux.HandleFunc("DELETE /api/tasks/{id}/goals/{gid}", s.deleteGoal)             // goal management: hard-delete a goal (no revival)
	mux.HandleFunc("GET /api/tasks/{id}/authorized-scope", s.getTaskScope)         // authorized target scope (guard-enforced)
	mux.HandleFunc("PUT /api/tasks/{id}/authorized-scope", s.putTaskScope)         // pin a new scope revision (digest CAS)
	mux.HandleFunc("GET /api/tasks/{id}/constraints", s.listConstraints)           // constraint management: list this task's operation constraints
	mux.HandleFunc("POST /api/tasks/{id}/constraints", s.addConstraint)            // constraint management: add a constraint (planner not notified)
	mux.HandleFunc("PATCH /api/tasks/{id}/constraints/{cid}", s.editConstraint)    // constraint management: edit a constraint
	mux.HandleFunc("DELETE /api/tasks/{id}/constraints/{cid}", s.deleteConstraint) // constraint management: delete a constraint
	mux.HandleFunc("POST /api/tasks/{id}/control", s.control)
	mux.HandleFunc("PUT /api/tasks/{id}/llm", s.updateTaskLLMProfiles)
	mux.HandleFunc("GET /api/tasks/{id}/llm/resolution", s.taskLLMResolutionHandler)
	mux.HandleFunc("POST /api/tasks/{id}/intents/{iid}/control", s.controlIntent)
	s.registerAgentRuntimeRoutes(mux)
	mux.HandleFunc("POST /api/tasks/{id}/intents/{iid}/rerun", s.rerunIntent)    // rerun one blocked/exhausted/stopped intent
	mux.HandleFunc("POST /api/tasks/{id}/intents/rerun-blocked", s.rerunBlocked) // batch-rerun all blocked intents of this task
	mux.HandleFunc("POST /api/active", s.setActive)

	mux.HandleFunc("GET /api/update/check", s.updateCheck)
	mux.HandleFunc("GET /api/llm", s.getLLM)
	mux.HandleFunc("POST /api/llm", s.setLLM)
	mux.HandleFunc("POST /api/llm/test", s.testLLM)

	// asset system
	mux.HandleFunc("GET /api/assets", s.listAssets)
	mux.HandleFunc("GET /api/assets/counts", s.assetCounts)
	mux.HandleFunc("POST /api/assets", s.insertAssets)
	mux.HandleFunc("DELETE /api/assets", s.deleteAssets)

	// company system
	mux.HandleFunc("GET /api/companies", s.listCompanies)
	mux.HandleFunc("POST /api/companies", s.createCompany)
	mux.HandleFunc("GET /api/companies/{id}", s.getCompany)
	mux.HandleFunc("DELETE /api/companies/{id}", s.deleteCompany)
	mux.HandleFunc("POST /api/companies/{id}/scope", s.addCompanyScope)
	mux.HandleFunc("POST /api/companies/reattribute", s.reattribute)

	mux.HandleFunc("GET /api/exploration/frontier", s.frontier)
	mux.HandleFunc("GET /api/exploration/findings", s.findings)
	mux.HandleFunc("GET /api/exploration/findings/groups", s.findingGroups)
	mux.HandleFunc("GET /api/exploration/findings/asset-tree", s.findingAssetTree)
	mux.HandleFunc("GET /api/exploration/findings/stats", s.findingStats)
	mux.HandleFunc("GET /api/exploration/findings/export", s.findingsExport)
	s.registerFindingTraffic(mux)
	mux.HandleFunc("GET /api/exploration/findings/{id}", s.getFinding)
	mux.HandleFunc("GET /api/exploration/findings/{id}/lineage", s.findingLineage)
	mux.HandleFunc("POST /api/exploration/findings/{id}/deepen", s.deepenFinding)
	mux.HandleFunc("GET /api/exploration/findings/{id}/retests", s.listFindingRetests)
	mux.HandleFunc("GET /api/exploration/findings/retests/active", s.listActiveFindingRetests)
	mux.HandleFunc("POST /api/exploration/findings/{id}/retests", s.startFindingRetest)
	mux.HandleFunc("PATCH /api/exploration/findings/{id}", s.patchFinding)
	mux.HandleFunc("DELETE /api/exploration/findings/{id}", s.deleteFinding)
	mux.HandleFunc("GET /api/exploration/intents", s.intents)
	mux.HandleFunc("GET /api/exploration/graph", s.explorationGraph)
	mux.HandleFunc("GET /api/exploration/nodes", s.explorationNodes)
	mux.HandleFunc("GET /api/exploration/activity", s.activity)
	mux.HandleFunc("GET /api/exploration/activity/history", s.activityHistory)
	mux.HandleFunc("GET /api/exploration/main-sessions", s.mainSessions)
	mux.HandleFunc("POST /api/exploration/main-session/new", s.newMainSession)
	mux.HandleFunc("GET /api/exploration/activity/stream", s.streamActivity)
	mux.HandleFunc("GET /api/exploration/activity/{seq}", s.activityDetail)
	mux.HandleFunc("GET /api/exploration/tokens", s.tokenStats)
	mux.HandleFunc("GET /api/tokens/daily", s.tokenDailyStats)
	mux.HandleFunc("GET /api/tokens/conversations", s.conversationTokens)
	mux.HandleFunc("GET /api/tokens/usage", s.pgUsageStats) // global llm_usage aggregation (new dashboard view)

	mux.HandleFunc("GET /api/audit", s.getAudit)
	mux.HandleFunc("POST /api/gc", s.gc)
	mux.HandleFunc("GET /api/traffic", s.getTraffic)
	mux.HandleFunc("GET /api/traffic/hosts", s.getTrafficHosts)
	mux.HandleFunc("DELETE /api/traffic", s.deleteTraffic)
	mux.HandleFunc("DELETE /api/traffic/hosts", s.deleteTrafficHosts)
	mux.HandleFunc("DELETE /api/traffic/all", s.deleteAllTraffic)
	mux.HandleFunc("GET /api/traffic/exchange", s.getTrafficExchange)
	mux.HandleFunc("GET /api/traffic/blob", s.getTrafficBlob)
	mux.HandleFunc("POST /api/traffic/ingest", s.ingestTraffic)
	mux.HandleFunc("GET /api/commands", s.pgListCommands)
	mux.HandleFunc("GET /api/commands/stats", s.pgToolStats) // aggregate call counts per tool
	mux.HandleFunc("GET /api/llm/records", s.pgListLLMRecords)
	mux.HandleFunc("DELETE /api/llm/records", s.pgDeleteLLMRecords)
	mux.HandleFunc("GET /api/llm/records/tasks", s.pgLLMTasks)
	mux.HandleFunc("GET /api/llm/records/by-model", s.pgTokenByModel) // aggregate this task's token usage by model
	mux.HandleFunc("GET /api/llm/records/{id}", s.pgGetLLMRecord)
	mux.HandleFunc("GET /api/settings", s.getSettings)
	mux.HandleFunc("PUT /api/settings", s.putSettings)
	// Vulnerability IM push. Channels are "multi-instance + per-instance filter rules" resources, so they get their own group of
	// REST endpoints instead of being stuffed into the flat /api/settings key-value store.
	mux.HandleFunc("GET /api/notify/meta", s.notifyMeta)
	mux.HandleFunc("GET /api/notify/channels", s.notifyListChannels)
	mux.HandleFunc("POST /api/notify/channels", s.notifyCreateChannel)
	mux.HandleFunc("PATCH /api/notify/channels/{id}", s.notifyUpdateChannel)
	mux.HandleFunc("DELETE /api/notify/channels/{id}", s.notifyDeleteChannel)
	mux.HandleFunc("POST /api/notify/channels/{id}/test", s.notifyTestChannel)
	mux.HandleFunc("GET /api/notify/deliveries", s.notifyListDeliveries)
	mux.HandleFunc("POST /api/notify/deliveries/{id}/retry", s.notifyRetryDelivery)
	mux.HandleFunc("POST /api/settings/web-search/test", s.testWebSearch)
	mux.HandleFunc("GET /api/report", s.getReport)
	mux.HandleFunc("GET /api/chat/mentions", s.searchChatMentions)
	mux.HandleFunc("POST /api/chat", s.chat)
	mux.HandleFunc("POST /api/chat/upload", s.chatUpload) // upload method 1: files land in uploads/ under the conversation/task work dir
	mux.HandleFunc("GET /api/tasks/{id}/chat/status", s.taskChatStatus)
	mux.HandleFunc("POST /api/tasks/{id}/chat/stop", s.stopChat)
	mux.HandleFunc("GET /api/tasks/{id}/operator-questions", s.listOperatorQuestions)
	mux.HandleFunc("POST /api/tasks/{id}/operator-questions/{questionID}/answer", s.answerOperatorQuestion)
	mux.HandleFunc("GET /api/tasks/{id}/operator-questions/{questionID}/image", s.operatorQuestionImage)

	// --- Admin API (PostgreSQL data source; new database & admin console plan) ---
	mux.HandleFunc("DELETE /api/tasks/{id}", s.pgDeleteTask)
	// Agents
	// conversations (chat page)
	mux.HandleFunc("GET /api/conversations", s.pgListConversations)
	mux.HandleFunc("POST /api/conversations", s.pgCreateConversation)
	mux.HandleFunc("POST /api/conversations/delete/batch", s.pgDeleteConversationsBatch)
	mux.HandleFunc("PATCH /api/conversations/{id}", s.pgRenameConversation)
	mux.HandleFunc("PATCH /api/conversations/{id}/profile", s.pgUpdateConversation)
	mux.HandleFunc("DELETE /api/conversations/{id}", s.pgDeleteConversation)
	mux.HandleFunc("GET /api/conversations/{id}/messages", s.pgConversationMessages)
	mux.HandleFunc("POST /api/conversations/{id}/messages", s.pgSendConversationMessage)
	mux.HandleFunc("POST /api/conversations/{id}/stop", s.pgStopConversation)
	mux.HandleFunc("GET /api/conversations/{id}/messages/{seq}", s.pgConversationMsgDetail)
	mux.HandleFunc("GET /api/conversations/{id}/operator-questions", s.listOperatorQuestions)
	mux.HandleFunc("POST /api/conversations/{id}/operator-questions/{questionID}/answer", s.answerOperatorQuestion)
	mux.HandleFunc("GET /api/conversations/{id}/operator-questions/{questionID}/image", s.operatorQuestionImage)

	mux.HandleFunc("GET /api/agents", s.pgListAgents)
	mux.HandleFunc("POST /api/agents", s.pgCreateAgent)
	mux.HandleFunc("GET /api/agents/{key}", s.pgGetAgent)
	mux.HandleFunc("PATCH /api/agents/{key}", s.pgUpdateAgent)
	mux.HandleFunc("DELETE /api/agents/{key}", s.pgDeleteAgent)
	mux.HandleFunc("PUT /api/agents/{key}/config", s.pgSaveAgentConfig)
	mux.HandleFunc("PUT /api/agents/{key}/prompt", s.pgSavePrompt)
	mux.HandleFunc("POST /api/agents/{key}/prompt/reset", s.pgResetPrompt)
	mux.HandleFunc("PUT /api/agents/{key}/wrapup", s.pgSaveWrapup)
	mux.HandleFunc("POST /api/agents/{key}/wrapup/reset", s.pgResetWrapup)
	mux.HandleFunc("PUT /api/agents/{key}/wrapup/task-timeout", s.pgSaveTaskTimeoutWrapup)
	mux.HandleFunc("POST /api/agents/{key}/wrapup/task-timeout/reset", s.pgResetTaskTimeoutWrapup)
	mux.HandleFunc("GET /api/agents/{key}/triggers", s.pgListTriggers)
	mux.HandleFunc("POST /api/agents/{key}/triggers", s.pgCreateTrigger)
	mux.HandleFunc("PATCH /api/triggers/{id}", s.pgUpdateTrigger)
	mux.HandleFunc("DELETE /api/triggers/{id}", s.pgDeleteTrigger)
	mux.HandleFunc("GET /api/agents/{key}/prompts", s.pgListPromptVersions)
	mux.HandleFunc("GET /api/agents/{key}/variables", s.pgPromptVars)
	mux.HandleFunc("POST /api/agents/{key}/prompt/preview", s.pgPreviewPrompt)
	mux.HandleFunc("GET /api/agents/{key}/visibility", s.pgGetAgentVisibility)
	mux.HandleFunc("PUT /api/agents/{key}/visibility", s.pgSetAgentVisibility)
	// built-in tool catalog (description/param defaults editable, bound per agent; key and handler live in code)
	mux.HandleFunc("GET /api/tools", s.pgListTools)
	mux.HandleFunc("PUT /api/tools/{key}", s.pgUpdateTool)
	mux.HandleFunc("POST /api/tools/custom", s.pgCreateCustomTool)
	mux.HandleFunc("POST /api/tools/custom/test", s.pgTestCustomTool)
	mux.HandleFunc("PUT /api/tools/custom/{key}", s.pgUpdateCustomTool)
	mux.HandleFunc("DELETE /api/tools/custom/{key}", s.pgDeleteCustomTool)
	mux.HandleFunc("POST /api/settings/python/detect", s.pgDetectPython)
	mux.HandleFunc("POST /api/tools/{key}/reset", s.pgResetTool)
	// MCP CRUD
	mux.HandleFunc("GET /api/mcp", s.pgListMCP)
	mux.HandleFunc("POST /api/mcp", s.pgSaveMCP)
	mux.HandleFunc("DELETE /api/mcp/{id}", s.pgDeleteMCP)
	mux.HandleFunc("GET /api/mcp/{id}/tools", s.pgMCPTools)
	mux.HandleFunc("POST /api/mcp/{id}/refresh", s.pgRefreshMCP)
	// asset sync — ScopeSentry data source
	mux.HandleFunc("GET /api/sync/scopesentry/status", s.syncSSStatus)
	mux.HandleFunc("POST /api/sync/scopesentry/datasource", s.syncSSDatasource)
	mux.HandleFunc("GET /api/sync/scopesentry/projects", s.syncSSProjects)
	mux.HandleFunc("GET /api/sync/scopesentry/tasks", s.syncSSTasks)
	mux.HandleFunc("POST /api/sync/scopesentry/sync", s.syncSSRun)
	// Skill CRUD (filesystem)
	mux.HandleFunc("GET /api/skills", s.fsListSkills)
	mux.HandleFunc("POST /api/skills", s.fsCreateSkill)
	mux.HandleFunc("POST /api/skills/upload", s.fsUploadSkill)
	mux.HandleFunc("DELETE /api/skills/{name}", s.fsDeleteSkill)
	mux.HandleFunc("GET /api/skills/missing", s.fsMissingSkills)   // names of skills that were invoked but do not exist
	mux.HandleFunc("GET /api/skills/{name}/usage", s.fsSkillUsage) // recent invocations of one skill
	mux.HandleFunc("PUT /api/skills/{name}/meta", s.fsUpdateSkillMeta)
	mux.HandleFunc("POST /api/skills/{name}/dirs", s.fsCreateDir)
	mux.HandleFunc("GET /api/skills/{name}/files", s.fsListFiles)
	// {file...} captures path segments including slashes (e.g. scripts/extract.py)
	mux.HandleFunc("GET /api/skills/{name}/files/{file...}", s.fsReadFile)
	mux.HandleFunc("PUT /api/skills/{name}/files/{file...}", s.fsWriteFile)
	mux.HandleFunc("DELETE /api/skills/{name}/files/{file...}", s.fsDeletePath)
	// MCP resource-side visibility (more specific skill routes match first)
	mux.HandleFunc("GET /api/visibility/{kind}/{id}", s.pgResourceVisibility)
	mux.HandleFunc("POST /api/visibility/toggle", s.pgToggleVisibility)
	// Skill visibility (by name, more specific, takes priority over the wildcard routes above)
	mux.HandleFunc("GET /api/visibility/skill/{name}", s.pgSkillVisibility)
	mux.HandleFunc("POST /api/visibility/skill/toggle", s.pgToggleSkillVisibility)
	// LLM multi-profile
	mux.HandleFunc("GET /api/llm/profiles", s.pgListProfiles)
	mux.HandleFunc("POST /api/llm/profiles", s.pgSaveProfile)
	mux.HandleFunc("DELETE /api/llm/profiles/{id}", s.pgDeleteProfile)
	mux.HandleFunc("POST /api/llm/profiles/active", s.pgActivateProfile)
	mux.HandleFunc("GET /api/llm/retry-policy", s.pgGetLLMRetryPolicy)
	mux.HandleFunc("POST /api/llm/retry-policy", s.pgSaveLLMRetryPolicy)
	mux.HandleFunc("GET /api/llm/pool", s.pgLLMPoolStatus)
	mux.HandleFunc("POST /api/llm/pool/reset", s.pgLLMPoolReset)
	mux.HandleFunc("POST /api/llm/models", s.pgListModels)

	// interception rule management
	mux.HandleFunc("GET /api/intercept/rules", s.interceptListRules)
	mux.HandleFunc("POST /api/intercept/rules", s.interceptCreateRule)
	mux.HandleFunc("PUT /api/intercept/rules/{id}", s.interceptUpdateRule)
	mux.HandleFunc("DELETE /api/intercept/rules/{id}", s.interceptDeleteRule)
	mux.HandleFunc("POST /api/intercept/rules/{id}/toggle", s.interceptToggleRule)

	// asset interception rule management (global blocklist: domains/IPs/URLs/CIDRs)
	mux.HandleFunc("GET /api/asset-intercept/rules", s.assetInterceptListRules)
	mux.HandleFunc("POST /api/asset-intercept/rules", s.assetInterceptCreateRule)
	mux.HandleFunc("PUT /api/asset-intercept/rules/{id}", s.assetInterceptUpdateRule)
	mux.HandleFunc("DELETE /api/asset-intercept/rules/{id}", s.assetInterceptDeleteRule)
	mux.HandleFunc("POST /api/asset-intercept/rules/{id}/toggle", s.assetInterceptToggleRule)

	mux.HandleFunc("GET /api/intercept/pending", s.interceptListPending)
	mux.HandleFunc("GET /api/intercept/pending/{id}", s.interceptGetOne)
	mux.HandleFunc("POST /api/intercept/pending/{id}/decide", s.interceptDecide)
	mux.HandleFunc("GET /api/intercept/history", s.interceptHistory)
	mux.HandleFunc("GET /api/intercept/history/{id}", s.interceptDetail)
	mux.HandleFunc("GET /api/intercept/history/{id}/execution", s.interceptExecution)
	mux.HandleFunc("GET /api/intercept/task/{taskID}", s.interceptListTaskItems)
	mux.HandleFunc("GET /api/intercept/tool-config", s.interceptGetToolConfig)
	mux.HandleFunc("PUT /api/intercept/tool-config", s.interceptSetToolConfig)
	mux.HandleFunc("GET /api/intercept/judge", s.interceptGetJudgeConfig)
	mux.HandleFunc("PUT /api/intercept/judge", s.interceptSetJudgeConfig)
	mux.HandleFunc("GET /api/intercept/judge/usage", s.interceptJudgeUsage) // cumulative token usage of fallback approval

	// /api/* passes through CORS + JWT; everything else is the embedded frontend
	// (public — auth lives client-side and on the API). Without the embed build
	// the webui handler just 404s (run `next dev` separately).
	api := cors(s.requireAuth(mux))
	root := http.NewServeMux()
	root.Handle("/api/", api)
	root.Handle("/", s.webuiHandler())
	return root
}

// ---------------------------------------------------------------------------
// Task, engine and LLM handlers
// ---------------------------------------------------------------------------

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"ok": true, "service": "kudeta", "version": BuildVersion}
	dir := "."
	if s.m != nil && s.m.dir != "" {
		dir = s.m.dir
	}
	if free, err := diskFreeBytes(dir); err == nil {
		out["disk_free_bytes"] = free
		if free < lowDiskBytes {
			out["disk_warning"] = "free disk below 2 GiB"
		}
	} else {
		out["disk_free_bytes"] = nil
		out["disk_error"] = err.Error()
	}
	writeJSON(w, 200, out)
}

func (s *Server) stats(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{}
	out["engine_mode"] = "idle"              // spec enum, replaced below when a task is active
	out["llm_configured"] = s.engine.Ready() // whether any global provider is installed
	if tr := s.m.Traffic(); tr != nil {
		c, _ := tr.Count()
		out["traffic"] = c
		out["traffic_enabled"] = true
	}
	if counts, err := s.m.Assets().CountsByType(); err == nil {
		total := 0
		for _, n := range counts {
			total += n
		}
		out["assets"] = total
		out["asset_counts"] = counts
	}

	// An explicit ?task=<id> pins the answer to that task so a detail view does
	// not follow a globally switched active task; empty means the active task.
	taskParam := r.URL.Query().Get("task")
	t := s.m.ResolveTask(taskParam)
	if t == nil {
		if taskParam != "" && taskParam != "active" {
			writeErr(w, 404, "task not found")
			return
		}
		writeJSON(w, 200, out) // nothing selected: global fields only
		return
	}
	out["llm_configured"] = s.engine.ReadyFor(t)

	st, _ := t.Store.Stats()
	out["exploration"] = st

	// Running state and heartbeat, separate from "LLM configured".
	intents, _ := t.Store.ListByKind(db.KindIntent, 100000)
	inFlight := 0
	for _, in := range intents {
		if in.State == "running" {
			inFlight++
		}
	}
	goals, _ := t.Store.ListByKind(db.KindGoal, 10000)
	goalsMet := 0
	for _, g := range goals {
		if g.State == "met" {
			goalsMet++
		}
	}
	last := s.engine.LastActivity(t.ID)
	paused := s.engine.IsPaused(t.ID)
	activeCalls := s.engine.ActiveLLMCalls(t.ID)
	running := s.engine.ReadyFor(t) && s.engine.Started(t.ID) && !paused
	// A live event-driven engine with nothing to do is idle, not stalled. Only a
	// persisted running intent with no call behind it can be stalled.
	stalled := running && activeCalls == 0 && inFlight > 0 && last > 0 && time.Now().Unix()-last > 120

	// engine_mode uses the spec enum (exploring|paused|stalled|idle).
	engineMode := "idle"
	switch {
	case paused:
		engineMode = "paused"
	case stalled:
		engineMode = "stalled"
	case running && activeCalls > 0:
		engineMode = "exploring"
	}
	out["engine_mode"] = engineMode

	out["active_task"] = map[string]any{
		"id": t.ID, "description": t.Description, "goal": t.Goal,
		"running":       running,
		"paused":        paused,
		"engine_mode":   engineMode,
		"in_flight":     inFlight,
		"llm_in_flight": activeCalls,
		"last_activity": last,
		"stalled":       stalled,
		"goals_total":   len(goals),
		"goals_met":     goalsMet,
	}
	writeJSON(w, 200, out)
}

func (s *Server) listTasks(w http.ResponseWriter, r *http.Request) {
	identity := operatorFrom(r)
	scoped := identity != nil && identity.Role != db.RoleAdmin
	active := ""
	if t := s.m.ActiveTask(); t != nil && (!scoped || s.operatorOwns(identity, t)) {
		active = t.ID
	}
	list := s.m.List()
	metrics, err := s.m.PG().TaskListMetricsAll()
	if err != nil {
		log.Printf("[tasks] list metrics query failed — metrics zeroed: %v", err)
	}
	archiveBlockers, _ := s.m.PG().TaskArchiveBlockers()
	dtos := make([]TaskDTO, 0, len(list))
	for _, t := range list {
		if scoped && !s.operatorOwns(identity, t) {
			continue
		}
		dto := taskDTO(t, s.resolvedTaskStatus(t))
		applyTaskArchiveBlocker(&dto, archiveBlockers)
		s.applyTaskMetrics(&dto, t, metrics[t.ExpID])
		dtos = append(dtos, dto)
	}
	writeJSON(w, 200, map[string]any{"tasks": dtos, "active": active})
}

// applyTaskMetrics copies the pooled list metrics (tokens, goal progress,
// running intents, findings, activity) onto a DTO so list and detail agree. A
// failed query leaves the zero values, which is why callers log it.
func (s *Server) applyTaskMetrics(dto *TaskDTO, t *Task, metric db.TaskListMetrics) {
	dto.Tokens = tokenTotalDTO(metric.Tokens)
	// The live heartbeat is fresher; fall back to the persisted maximum (which
	// survives restarts) for run-duration display.
	dto.LastActivity = metric.LastActivity
	if live := s.engine.LastActivity(t.ID); live > dto.LastActivity {
		dto.LastActivity = live
	}
	dto.GoalsTotal = metric.Goals.Total
	dto.GoalsMet = metric.Goals.Met
	dto.InFlight = metric.RunningIntents
	dto.Findings = FindingSeverityDTO{
		Critical: metric.Findings.Critical,
		High:     metric.Findings.High,
		Medium:   metric.Findings.Medium,
		Low:      metric.Findings.Low,
	}
}

func (s *Server) resolvedTaskStatus(t *Task) string {
	if t == nil {
		return "created"
	}
	lifecycle := t.lifecycleSnapshot()
	switch {
	case isTerminalStatus(lifecycle.Status):
		return lifecycle.Status
	case lifecycle.Queued:
		return "queued"
	case lifecycle.Paused || s.engine.IsPaused(t.ID):
		return "paused"
	case t.llmStateSnapshot().FailoverState == "chain_exhausted" && s.engine.Started(t.ID):
		// LLM readiness is an execution dependency, not a lifecycle state. An
		// exhausted task stays running so its chain can be edited in place.
		return "running"
	case s.engine.ReadyFor(t) && s.engine.Started(t.ID):
		return "running"
	default:
		return "created"
	}
}

func (s *Server) setActive(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if !s.m.SetActive(req.ID) {
		writeErr(w, 404, "task not found")
		return
	}
	// Resume the opened task; already-running loops ignore the extra Run. A queued
	// task is only shown here — the concurrency cap keeps it and reconcile starts
	// it when a slot frees.
	if t, ok := s.m.Task(req.ID); ok && !t.lifecycleSnapshot().Queued {
		s.engine.Run(s.ctx, t)
	}
	writeJSON(w, 200, map[string]any{"active": req.ID})
}

// control pauses or resumes a task's planner and workers.
func (s *Server) control(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	var req struct {
		Action string `json:"action"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if req.Action != "pause" && req.Action != "resume" {
		writeErr(w, 400, "action must be pause|resume")
		return
	}
	result, err := s.applyTaskControl(t, req.Action)
	if err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	writeJSON(w, 200, result)
}

// controlIntent pauses, resumes or cancels one local intent. A running worker is
// stopped before any state change, so tool output arriving later cannot recreate
// rows the user just removed.
func (s *Server) controlIntent(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	if !s.engine.beginTaskOperation(t.ID) {
		writeErr(w, 409, "The intent cannot be controlled because the task is being deleted")
		return
	}
	defer s.engine.decInflight(t.ID)

	iid, err := strconv.ParseInt(r.PathValue("iid"), 10, 64)
	if err != nil || iid <= 0 {
		writeErr(w, 400, "bad intent id")
		return
	}
	var req struct {
		Action string `json:"action"`
		Reason string `json:"reason"` // cancel only: deletion reason
		Mode   string `json:"mode"`   // cancel only: soft (default) or hard (cascades into exclusively-owned descendants)
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad json: "+err.Error())
		return
	}
	if req.Action != "pause" && req.Action != "resume" && req.Action != "cancel" {
		writeErr(w, 400, "action must be pause|resume|cancel")
		return
	}

	result, err := s.applyIntentControl(r.Context(), t, iid, req.Action, req.Reason, req.Mode)
	if err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	writeJSON(w, 200, result)
}

// rerunIntent puts an intent that did not succeed (blocked, exhausted, stopped)
// back to open so a worker re-claims it from scratch; facts, findings and assets
// already written stay. A terminal or paused task is revived as a side effect.
// It backs the one-click retry after network or LLM jitter.
func restoreRerunIntent(t *Task, before *db.Node) error {
	if t == nil || before == nil {
		return fmt.Errorf("missing intent rollback snapshot")
	}
	if before.State == "blocked" && before.BlockedReason != "" {
		return t.Store.SetIntentBlockedReason(before.ID, before.BlockedReason)
	}
	return t.Store.SetIntentState(before.ID, before.State)
}

func (s *Server) rerunIntent(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	iid, err := strconv.ParseInt(r.PathValue("iid"), 10, 64)
	if err != nil {
		writeErr(w, 400, "bad intent id")
		return
	}
	if !s.engine.beginTaskOperation(t.ID) {
		writeErr(w, 409, "The task is being deleted, so the intent cannot be re-run")
		return
	}
	defer s.engine.decInflight(t.ID)
	before, err := t.Store.GetNode(iid)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	reopened, err := t.Store.ReopenIntent(iid)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !reopened {
		writeErr(w, 409, "intent is not in a rerunnable state (only blocked/exhausted/stopped can be rerun)")
		return
	}
	queued, err := s.admitTask(t, "resume")
	if err != nil {
		if rollbackErr := restoreRerunIntent(t, before); rollbackErr != nil {
			err = fmt.Errorf("%w; restore intent %d after admission failure: %v", err, iid, rollbackErr)
		}
		writeErr(w, 500, err.Error())
		return
	}
	log.Printf("[task] #%s intent #%d reopened (rerun)", t.ID, iid)
	writeJSON(w, 200, map[string]any{"id": t.ID, "reopened": iid, "queued": queued})
}

// rerunBlocked reopens every blocked intent of a task at once, reviving the task,
// and reports how many were reopened. One network or LLM drop usually blocks many
// intents, so this gives a single-click recovery.
func (s *Server) rerunBlocked(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	if !s.engine.beginTaskOperation(t.ID) {
		writeErr(w, 409, "The task is being deleted, so the intent cannot be re-run")
		return
	}
	defer s.engine.decInflight(t.ID)
	intents, err := t.Store.ListByKind(db.KindIntent, 1000000)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	before := make([]*db.Node, 0)
	for _, intent := range intents {
		if intent.State == "blocked" {
			copy := *intent
			before = append(before, &copy)
		}
	}
	n, err := t.Store.ReopenBlockedIntents()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	queued := false
	if n > 0 {
		queued, err = s.admitTask(t, "resume")
		if err != nil {
			rollbackErrors := make([]string, 0)
			for _, intent := range before {
				if rollbackErr := restoreRerunIntent(t, intent); rollbackErr != nil {
					rollbackErrors = append(rollbackErrors, fmt.Sprintf("intent %d: %v", intent.ID, rollbackErr))
				}
			}
			if len(rollbackErrors) > 0 {
				err = fmt.Errorf("%w; restore blocked intents after admission failure: %s", err, strings.Join(rollbackErrors, "; "))
			}
			writeErr(w, 500, err.Error())
			return
		}
		log.Printf("[task] #%s batch-reopened %d blocked intents", t.ID, n)
	}
	writeJSON(w, 200, map[string]any{"id": t.ID, "reopened": n, "queued": queued})
}

// getLLM returns the current LLM config; the key only appears as key_set.
func (s *Server) getLLM(w http.ResponseWriter, r *http.Request) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	writeJSON(w, 200, map[string]any{
		"configured":       s.llmOn,
		"provider":         s.llmCfg.Provider(),
		"model":            s.llmCfg.Model,
		"base_url":         s.llmCfg.BaseURL,
		"proxy":            s.llmCfg.Proxy,
		"key_set":          s.llmCfg.APIKey != "",
		"rate_per_second":  s.llmCfg.RatePerSecond,
		"rate_per_minute":  s.llmCfg.RatePerMinute,
		"context_window_k": s.llmCfg.ContextWindowK,
		"thinking_type":    s.llmCfg.ThinkingType,
		"reasoning_effort": s.llmCfg.ReasoningEffort,
	})
}

// setLLM applies a runtime LLM config. A blank api_key reuses the stored key.
func (s *Server) setLLM(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Provider        string  `json:"provider"`
		Model           string  `json:"model"`
		BaseURL         string  `json:"base_url"`
		Proxy           string  `json:"proxy"`
		APIKey          string  `json:"api_key"`
		RatePerSecond   float64 `json:"rate_per_second"`
		RatePerMinute   float64 `json:"rate_per_minute"`
		ContextWindowK  int     `json:"context_window_k"`
		ThinkingType    string  `json:"thinking_type"`
		ReasoningEffort string  `json:"reasoning_effort"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	cfg := agent.ConfigFrom(req.Provider, req.Model, req.BaseURL, req.APIKey, req.Proxy)
	cfg.RatePerSecond, cfg.RatePerMinute = req.RatePerSecond, req.RatePerMinute
	cfg.ThinkingType = req.ThinkingType
	cfg.ReasoningEffort = req.ReasoningEffort
	if k := req.ContextWindowK; k > 0 { // 0 keeps the 200K default; clamp at 1M
		if k > 1000 {
			k = 1000
		}
		cfg.ContextWindowK = k
	}
	// Keyless formats (Ollama) are fine; the rest keep or need a key.
	if cfg.APIKey == "" && cfg.NeedsAPIKey() {
		s.cfgMu.Lock()
		cfg.APIKey = s.llmCfg.APIKey // reuse the existing key when none is typed
		s.cfgMu.Unlock()
	}
	if cfg.APIKey == "" && cfg.NeedsAPIKey() {
		writeErr(w, 400, "api_key required")
		return
	}
	// Build the provider once before persisting it as the active profile.
	if _, err := cfg.NewProvider(); err != nil {
		writeErr(w, 400, "provider init failed: "+err.Error())
		return
	}
	if err := s.saveLLMConfig(cfg); err != nil {
		writeErr(w, 500, "persist provider failed: "+err.Error())
		return
	}
	s.invalidateProfileAgents()
	if _, ok := s.loadLLMConfig(); !ok {
		writeErr(w, 500, "saved provider is unavailable")
		return
	}
	if err := s.applyLLM(cfg); err != nil {
		writeErr(w, 400, "provider init failed: "+err.Error())
		return
	}
	log.Printf("[engine] LLM configured via UI: %s / %s", cfg.Provider(), cfg.Model)
	s.getLLM(w, r)
}

// testLLM sends one minimal completion to prove the config works.
func (s *Server) testLLM(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Provider         string `json:"provider"`
		Model            string `json:"model"`
		BaseURL          string `json:"base_url"`
		Proxy            string `json:"proxy"`
		APIKey           string `json:"api_key"`
		ThinkingType     string `json:"thinking_type"`
		ReasoningEffort  string `json:"reasoning_effort"`
		ProfileID        *int64 `json:"profile_id"`         // stored profile under test; a blank api_key uses its key
		Streaming        *bool  `json:"streaming"`          // omitted = stream, matching profile save defaults
		SessionHeaderKey string `json:"session_header_key"` // non-empty sends the header with a throwaway session id
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	// A stored profile is tested exactly as stored: the list-view button sends
	// only profile_id, and ConfigFrom's empty-provider default would point the
	// profile's key at the canonical host (and 401). Fill blanks from the row
	// first; explicit form values still win.
	var stored *db.LLMProfile
	if req.ProfileID != nil {
		if p, err := s.m.pg.ProfileByID(*req.ProfileID); err == nil && p != nil {
			stored = p
		}
	}
	if stored != nil {
		if strings.TrimSpace(req.Provider) == "" {
			req.Provider = stored.Format
		}
		if strings.TrimSpace(req.Model) == "" {
			req.Model = stored.Model
		}
		if strings.TrimSpace(req.BaseURL) == "" {
			req.BaseURL = stored.BaseURL
		}
		if strings.TrimSpace(req.Proxy) == "" {
			req.Proxy = stored.Proxy
		}
		if req.Streaming == nil {
			st := stored.Streaming
			req.Streaming = &st
		}
		if strings.TrimSpace(req.ThinkingType) == "" {
			req.ThinkingType = stored.ThinkingType
		}
		if strings.TrimSpace(req.ReasoningEffort) == "" {
			req.ReasoningEffort = stored.ReasoningEffort
		}
	}
	cfg := agent.ConfigFrom(req.Provider, req.Model, req.BaseURL, req.APIKey, req.Proxy)
	// Mirror production thinking params so a provider rejecting the field fails
	// here too instead of surfacing as a 400 on the first real run.
	cfg.ThinkingType = req.ThinkingType
	cfg.ReasoningEffort = req.ReasoningEffort
	// Streaming follows the profile as well: a single-channel endpoint must fail
	// now rather than mid-conversation.
	if req.Streaming != nil {
		cfg.Stream = *req.Streaming
	}
	// The test also sends the profile's custom session header (with a one-off
	// random id, see TestConnection). Endpoints such as opencode zen reject a
	// request without it, so leaving it out would show "chat works, test 400s".
	cfg.SessionHeaderKey = req.SessionHeaderKey
	// The header name belongs to the profile regardless of format; fall back to
	// the stored value when the form omits it.
	if stored != nil && cfg.SessionHeaderKey == "" {
		cfg.SessionHeaderKey = strings.TrimSpace(stored.SessionHeaderKey)
	}
	// Keyless formats skip the whole resolution.
	if cfg.NeedsAPIKey() {
		// Key precedence: form > named profile > global config. A stored key is
		// never echoed to the browser, so the form is blank and the row supplies it.
		if stored != nil && cfg.APIKey == "" {
			// Trim as ConfigFrom does: a key stored with whitespace works at
			// runtime (which re-trims) but would be sent raw and fail auth here.
			cfg.APIKey = strings.TrimSpace(stored.APIKey)
		}
		if cfg.APIKey == "" {
			s.cfgMu.Lock()
			cfg.APIKey = s.llmCfg.APIKey
			s.cfgMu.Unlock()
		}
		if cfg.APIKey == "" {
			writeJSON(w, 200, map[string]any{"ok": false, "error": "No API Key was provided"})
			return
		}
	}
	// Retry settings stay out of the test: its 30 s budget would otherwise be
	// spent on retry pacing instead of answering whether the endpoint works.
	lat, reply, err := agent.TestConnection(r.Context(), cfg)
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	// Return the reply as evidence that the model actually spoke, trimmed for
	// display (runes, so multibyte text cannot split).
	const maxReply = 200
	rp := []rune(reply)
	if len(rp) > maxReply {
		reply = string(rp[:maxReply]) + "…"
	}
	writeJSON(w, 200, map[string]any{
		"ok": true, "latency_ms": lat.Milliseconds(), "model": cfg.Model, "reply": reply,
	})
}

type createTaskReq struct {
	Name                 string   `json:"name,omitempty"` // optional; empty means unnamed
	CategoryID           *int64   `json:"category_id,omitempty"`
	Description          string   `json:"description"`
	Goal                 string   `json:"goal"`
	AuthorizedScope      string   `json:"authorized_scope,omitempty"`
	LLMProfileID         *int64   `json:"llm_profile_id,omitempty"`  // profile for this task; omitted/null uses the active one
	LLMProfileIDs        []int64  `json:"llm_profile_ids,omitempty"` // ordered task chain; the first entry starts active
	SourceTaskIDs        []string `json:"source_task_ids,omitempty"` // read-only inherited source tasks
	CompanyIDs           []int64  `json:"company_ids,omitempty"`     // link company scope and snapshot its assets; no asset copy, no forced intents
	TimeoutSeconds       int      `json:"timeout_seconds"`
	LLMRotate            *bool    `json:"llm_rotate"`                  // task timeout in seconds; 0/omitted = unlimited
	PlanHeartbeatSeconds int      `json:"plan_heartbeat_seconds"`      // planner heartbeat; 0/omitted = 600, lower values are raised to 600
	PlanQuietMode        *bool    `json:"plan_quiet_mode,omitempty"`   // planner quiet mode (#86); omitted = on, false plans every edge round
	SeedFirstIntent      *bool    `json:"seed_first_intent,omitempty"` // write one seed intent (description + goal) at creation so a worker can start without a planner round; omitted = off
	CoverageEnabled      *bool    `json:"coverage_enabled,omitempty"`  // coverage feature; omitted = on, false hides coverage, auto scope and the related tools (company links unaffected)
	// InterceptRules are task-level interception/allow rules, stored per task
	// rather than globally.
	InterceptRules []taskInterceptRuleReq `json:"intercept_rules,omitempty"`
	// Credentials are declared test accounts (#3). An empty password means the
	// agent generates one, registers it and records it back.
	Credentials []taskCredentialReq `json:"credentials,omitempty"`
}

type taskCredentialReq struct {
	Domain   string `json:"domain"`
	Username string `json:"username"`
	Password string `json:"password"`
	Note     string `json:"note"`
}

func (s *Server) createTask(w http.ResponseWriter, r *http.Request) {
	var req createTaskReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad json: "+err.Error())
		return
	}
	var authorizedPolicy *scope.Policy
	if strings.TrimSpace(req.AuthorizedScope) != "" {
		var err error
		authorizedPolicy, err = scope.Compile(req.AuthorizedScope)
		if err != nil || authorizedPolicy.Open() {
			writeErr(w, 400, "authorized_scope must contain valid explicit allow rules")
			return
		}
	}
	if strings.TrimSpace(req.Description) == "" {
		req.Description = "Unnamed task"
	}
	if len(req.LLMProfileIDs) == 0 && req.LLMProfileID != nil {
		req.LLMProfileIDs = []int64{*req.LLMProfileID}
	}
	if err := s.validateTaskProfileIDs(req.LLMProfileIDs); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if req.TimeoutSeconds < 0 {
		req.TimeoutSeconds = 0
	}
	if len(req.SourceTaskIDs) > db.MaxTaskSourceCount {
		writeErr(w, 400, fmt.Sprintf(errCreateTaskSourceLimit, db.MaxTaskSourceCount))
		return
	}
	sourceIDs := make([]int64, 0, len(req.SourceTaskIDs))
	seenSources := map[int64]bool{}
	for _, raw := range req.SourceTaskIDs {
		id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil || id <= 0 || seenSources[id] {
			writeErr(w, 400, errCreateTaskSourceInvalid)
			return
		}
		if _, ok := s.m.Task(strconv.FormatInt(id, 10)); !ok {
			writeErr(w, 400, fmt.Sprintf(errCreateTaskSourceNotFound, id))
			return
		}
		seenSources[id] = true
		sourceIDs = append(sourceIDs, id)
	}
	companyIDs, err := db.NormalizeTaskCompanyIDs(req.CompanyIDs)
	if err != nil {
		writeErr(w, 400, fmt.Sprintf(errCreateTaskCompanyLimit, db.MaxTaskCompanyCount))
		return
	}
	req.CompanyIDs = companyIDs
	if err := goalGateCheck(req.Goal); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	interceptRules, err := buildTaskInterceptRules(req.InterceptRules)
	if err != nil {
		writeErr(w, 400, "invalid task-level intercept rules: "+err.Error())
		return
	}
	t, err := s.m.CreateTaskWithOptions(req.Description, req.Goal, db.TaskCreateOptions{
		Name: strings.TrimSpace(req.Name), CategoryID: req.CategoryID,
		SourceTaskIDs: sourceIDs, CompanyIDs: req.CompanyIDs, LLMProfileIDs: req.LLMProfileIDs,
		TimeoutSeconds: req.TimeoutSeconds, PlanHeartbeatSeconds: req.PlanHeartbeatSeconds, PlanQuietMode: req.PlanQuietMode,
		CoverageEnabled: req.CoverageEnabled,
		InterceptRules:  interceptRules,
		LLMRotate:       req.LLMRotate,
	})
	if err != nil {
		if errors.Is(err, db.ErrTaskCategoryInvalid) || errors.Is(err, db.ErrTaskCategoryNotFound) {
			writeErr(w, 400, "task category not found or invalid")
			return
		}
		if errors.Is(err, db.ErrTaskCompanyIDsInvalid) || errors.Is(err, db.ErrTaskCompanyNotFound) {
			writeErr(w, 400, "linked company not found or invalid")
			return
		}
		writeErr(w, 500, err.Error())
		return
	}
	log.Printf("[task] created task #%s «%s» goal: %s", t.ID, req.Description, req.Goal)
	// Credential rows follow the committed task. A bad entry fails the request so
	// the UI never shows a half-configured task.
	if len(req.Credentials) > 0 {
		taskNum, _ := strconv.ParseInt(t.ID, 10, 64)
		for _, c := range req.Credentials {
			if _, err := s.m.PG().UpsertTaskCredential(taskNum, db.TaskCredentialInput{
				Domain: c.Domain, Username: c.Username, Password: c.Password,
				Source: "user", Note: c.Note,
			}); err != nil {
				writeErr(w, 400, "invalid credential for "+c.Domain+": "+err.Error())
				return
			}
		}
	}
	if authorizedPolicy != nil {
		if err := s.m.pg.SetTaskScope(t.ExpID, authorizedPolicy.Source(), authorizedPolicy.Digest(), ""); err != nil {
			writeErr(w, 500, "task was not launched: authorized scope could not be saved")
			return
		}
	}
	// Shared launch path (seed, optional seed intent, background goal
	// decomposition, engine.Run) — the same one spawn_task uses. It is async, so
	// the UI returns while decomposition continues in the background.
	s.launchTask(t, req.Description+" "+req.Goal, req.SeedFirstIntent != nil && *req.SeedFirstIntent)
	writeJSON(w, 201, taskDTO(t, s.resolvedTaskStatus(t)))
}

func (s *Server) validateTaskProfileIDs(ids []int64) error {
	seen := map[int64]bool{}
	for _, id := range ids {
		if id <= 0 || seen[id] {
			return fmt.Errorf("The LLM configuration id is invalid or duplicated")
		}
		seen[id] = true
		if _, ok := s.loadProfileConfig(id); !ok {
			return fmt.Errorf("LLM profile #%d not found or not usable (no API key for the key-requiring formats)", id)
		}
	}
	return nil
}

func (s *Server) updateTaskLLMProfiles(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	// Any lifecycle state may edit the chain, terminal included: main-agent
	// conversations run on it after the task ends, and leaving an unavailable
	// model in place would lock finished tasks too.
	before := t.llmStateSnapshot()
	var req struct {
		LLMProfileIDs      []int64 `json:"llm_profile_ids"`
		ActiveLLMProfileID *int64  `json:"active_llm_profile_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad json: "+err.Error())
		return
	}
	if err := s.validateTaskProfileIDs(req.LLMProfileIDs); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	active := int64(0)
	if req.ActiveLLMProfileID != nil {
		active = *req.ActiveLLMProfileID
	}
	reopened, err := s.m.ReplaceTaskLLMProfiles(t.ID, req.LLMProfileIDs, active)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	// The edit affects later calls only; in-flight calls keep their provider.
	// Reconcile treats ActiveLLMCalls as a live slot and defers the pause/queue
	// transition of an unavailable task until the call ends, so a nudge is enough
	// to let an idle running task resume promptly.
	t.Notify()
	go s.reconcileConcurrency()
	llmState := t.llmStateSnapshot()
	result := map[string]any{
		"id": t.ID, "llm_profile_ids": llmState.ProfileIDs,
		"active_llm_profile_id": llmState.ActiveID,
		"llm_failover_state":    llmState.FailoverState, "reopened_intents": reopened,
	}
	if !sameOptionalID(before.ActiveID, llmState.ActiveID) {
		event := s.emitManualTaskLLMSwitch(t, before.ActiveID, llmState.ActiveID)
		result["switch_event"] = activityDTO(event)
	}
	writeJSON(w, 200, result)
}

var (
	reURL    = regexp.MustCompile(`https?://[^\s'"]+`)
	reIPPort = regexp.MustCompile(`\b((?:\d{1,3}\.){3}\d{1,3})(?::(\d{1,5}))?`)
	reDomain = regexp.MustCompile(`\b((?:[a-zA-Z0-9-]+\.)+[a-zA-Z]{2,})(?::(\d{1,5}))?`)
)

// parseTarget pulls a scheme, host and port out of free text: a full URL, an
// IP[:port] or a domain[:port]. ok=false when nothing parses.
func parseTarget(text string) (scheme, host string, port int, ok bool) {
	text = strings.TrimSpace(text)
	if m := reURL.FindString(text); m != "" {
		if u, err := url.Parse(m); err == nil && u.Hostname() != "" {
			scheme = strings.ToLower(u.Scheme)
			host = strings.ToLower(u.Hostname())
			dflt := 443
			if scheme == "http" {
				dflt = 80
			}
			port = portOr(u.Port(), dflt)
			return scheme, host, port, true
		}
	}
	if m := reIPPort.FindStringSubmatch(text); m != nil {
		host = m[1]
		port = portOr(m[2], 80)
		return schemeForPort(port), host, port, true
	}
	if m := reDomain.FindStringSubmatch(text); m != nil {
		host = strings.ToLower(m[1])
		if m[2] == "" {
			return "https", host, 443, true
		}
		port = portOr(m[2], 443)
		return schemeForPort(port), host, port, true
	}
	return "", "", 0, false
}

func portOr(s string, d int) int {
	if n, err := strconv.Atoi(s); err == nil && n > 0 {
		return n
	}
	return d
}

func schemeForPort(p int) string {
	if p == 443 || p == 8443 {
		return "https"
	}
	return "http"
}

// llmHost is the configured LLM endpoint host, kept out of target scope.
func (s *Server) llmHost() string {
	s.cfgMu.Lock()
	base := s.llmCfg.BaseURL
	s.cfgMu.Unlock()
	if base == "" {
		return ""
	}
	if u, err := url.Parse(base); err == nil {
		return strings.ToLower(u.Hostname())
	}
	return ""
}

func (s *Server) seed(t *Task, text string) {
	scheme, host, port, ok := parseTarget(text)
	if !ok {
		log.Printf("[seed] task %s: could not parse a target host/IP from %q; no site created (configure scope manually)", t.ID, text)
		return
	}
	// Guard: the configured LLM gateway is never a target.
	if gw := s.llmHost(); gw != "" && host == gw {
		log.Printf("[seed] task %s: target %q is the LLM gateway; refusing it as a penetration-testing target", t.ID, host)
		return
	}

	u := scheme + "://" + host
	if !(scheme == "https" && port == 443) && !(scheme == "http" && port == 80) {
		u += ":" + strconv.Itoa(port)
	}
	var rootID int64
	if as := s.m.Assets(); as != nil {
		taskID, _ := strconv.ParseInt(t.ID, 10, 64)
		if net.ParseIP(host) != nil {
			rootID, _ = as.UpsertIP(db.UpsertIPReq{IP: host, TaskID: taskID})
		} else if scheme == "https" || scheme == "http" {
			rootID, _ = as.UpsertHTTPService(db.UpsertHTTPServiceReq{URL: u, TaskID: taskID})
		} else {
			rootID, _ = as.UpsertRootDomain(db.UpsertRootDomainReq{Domain: host, TaskID: taskID})
		}
		if rootID > 0 {
			_ = as.SetTaskAssetSource(taskID, rootID, "task", "initialised from the task description or goal", nil)
		}
	}
	// Anchor seeded assets to the task's begin root for lineage/provenance; the
	// asset graph itself is global and shared, so anchoring does not gate reads.
	if rootID > 0 {
		if begin, _ := t.Store.OriginFactID(); begin > 0 {
			_ = t.Store.Anchor(begin, rootID)
		}
	}
	log.Printf("[seed] task %s: target site %s", t.ID, u)
	// No Notify here: engine.Run's HasActiveIntent alone decides whether a first
	// round fires, and seed-intent tasks skip it. Seed runs before Run, so a
	// Notify would sit in the channel until plannerLoop starts and bypass that gate.
}

// seedFirstIntent writes one open intent (description + goal) into the frontier
// so a worker can claim it before any planner round. It links back to the origin
// fact like a top-level planner intent. Best-effort; failure falls back to the
// normal planner flow.
func (s *Server) seedFirstIntent(t *Task) {
	summary := fmt.Sprintf("Complete the task goal: %s (task: %s)", t.Goal, t.Description)
	id, err := t.Store.AddIntent(map[string]any{"summary": summary}, 8, nil, "seed")
	if err != nil {
		log.Printf("[seed] task %s: failed to issue seed intent: %v", t.ID, err)
		return
	}
	if origin, _ := t.Store.OriginFactID(); origin > 0 {
		_ = t.Store.Link(origin, db.RelDerivedFrom, id)
	}
	log.Printf("[seed] task %s: seed intent #%d issued", t.ID, id)
}

func (s *Server) getTask(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	dto := taskDTO(t, s.resolvedTaskStatus(t))
	metrics, err := s.m.PG().TaskListMetricsAll()
	if err != nil {
		log.Printf("[tasks] detail metrics query failed for %s — metrics zeroed: %v", t.ID, err)
	}
	s.applyTaskMetrics(&dto, t, metrics[t.ExpID])
	archiveBlockers, _ := s.m.PG().TaskArchiveBlockers()
	applyTaskArchiveBlocker(&dto, archiveBlockers)
	writeJSON(w, 200, dto)
}

// taskCoverage reports rough asset coverage for one task: denominator, tested
// and backlog.
func (s *Server) taskCoverage(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	as := s.m.Assets()
	if as == nil {
		writeErr(w, 503, "The asset store is not enabled")
		return
	}
	// With coverage off the reply is a bare {enabled:false} and the frontend hides
	// the coverage card and progress.
	if !t.CoverageEnabled {
		writeJSON(w, 200, &db.Coverage{Enabled: false, ByType: []db.CoverageByType{}})
		return
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	cov, err := as.TaskCoverageWithSources(taskID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	cov.Enabled = true
	writeJSON(w, 200, cov)
}

// taskCoverageGraph returns the force-directed coverage graph: every in-scope
// asset plus the root-domain and company nodes linking them, each tagged
// tested/in_scope.
func (s *Server) taskCoverageGraph(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	as := s.m.Assets()
	if as == nil {
		writeErr(w, 503, "The asset store is not enabled")
		return
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	g, err := as.BuildCoverageGraph(taskID, t.ExpID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, g)
}

// taskAssetRefs lists the intents, facts and findings of this task anchored to an
// asset — the coverage graph's node drawer.
func (s *Server) taskAssetRefs(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	assetID, _ := strconv.ParseInt(r.URL.Query().Get("asset_id"), 10, 64)
	if assetID <= 0 {
		writeErr(w, 400, "asset_id is required")
		return
	}
	refs, err := t.Store.AssetRefsWithSources(assetID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	intents := []CoverageAssetRefDTO{}
	facts := []CoverageAssetRefDTO{}
	findings := []CoverageAssetRefDTO{}
	for _, ref := range refs {
		dto := coverageAssetRefDTO(ref)
		switch ref.Kind {
		case "intent":
			intents = append(intents, dto)
		case "fact":
			facts = append(facts, dto)
		case "finding":
			findings = append(findings, dto)
		}
	}
	writeJSON(w, 200, map[string]any{"intents": intents, "facts": facts, "findings": findings})
}

// taskScopeList lists a task's scope rows, the sources of the coverage
// denominator.
func (s *Server) taskScopeList(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	as := s.m.Assets()
	if as == nil {
		writeErr(w, 503, "asset store not enabled")
		return
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	rows, err := as.ListTaskScopeWithSources(taskID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"scope": rows})
}

func (s *Server) taskScopeAdd(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	as := s.m.Assets()
	if as == nil {
		writeErr(w, 503, "asset store not enabled")
		return
	}
	var body struct {
		Kind   string `json:"kind"`
		Value  string `json:"value"`
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	ts, err := as.AddAgentScope(taskID, body.Kind, body.Value, body.Reason, "manual")
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if rule, ok := scopeRuleForAsset(ts); ok {
		if err := s.repinTaskScope(t, rule, false); err != nil {
			writeErr(w, 500, "scope row saved but the pinned policy could not be updated: "+err.Error())
			return
		}
	}
	writeJSON(w, 200, ts)
}

func (s *Server) taskScopeDelete(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	as := s.m.Assets()
	if as == nil {
		writeErr(w, 503, "asset store not enabled")
		return
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	scopeID, err := strconv.ParseInt(r.PathValue("sid"), 10, 64)
	if err != nil {
		writeErr(w, 400, "invalid scope id")
		return
	}
	rows, err := as.ListTaskScopeWithSources(taskID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	var removedRule string
	for _, row := range rows {
		if row.ID == scopeID {
			if rule, ok := scopeRuleForAsset(row); ok {
				removedRule = rule
			}
			break
		}
	}
	// Another row may map to the same rule; only drop it when this was the last.
	if removedRule != "" {
		for _, row := range rows {
			if row.ID == scopeID {
				continue
			}
			if rule, ok := scopeRuleForAsset(row); ok && rule == removedRule {
				removedRule = ""
				break
			}
		}
	}
	deleted, err := as.DeleteTaskScope(taskID, scopeID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !deleted {
		writeErr(w, 404, "scope row not found")
		return
	}
	if removedRule != "" {
		if err := s.repinTaskScope(t, removedRule, true); err != nil {
			writeErr(w, 500, "scope row deleted but the pinned policy could not be updated: "+err.Error())
			return
		}
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) frontier(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.URL.Query().Get("task"))
	if t == nil {
		writeJSON(w, 200, []any{})
		return
	}
	fr, _ := t.Store.Frontier(atoiDefault(r.URL.Query().Get("limit"), 100))
	writeJSON(w, 200, taskNodeDTOs(fr))
}

func (s *Server) findings(w http.ResponseWriter, r *http.Request) {
	// Without a task this is the global Findings page, read from the standalone
	// findings table so entries outlive their task. With a task only that task's
	// exploration_nodes are read.
	q := r.URL.Query()
	taskParam := q.Get("task")
	if taskParam == "" {
		// page/limit switch to a server-paginated {items,total,...} shape; without
		// them a bare array keeps dashboard aggregation working. Filters and sort
		// are pushed into SQL either way.
		if q.Get("page") == "" && q.Get("limit") == "" {
			fs, _ := s.m.pg.ListFindings(500)
			assets := s.resolveFindingAssets(fs)
			out := make([]FindingDTO, 0, len(fs))
			for _, f := range fs {
				out = append(out, findingFromDB(f, assets))
			}
			writeJSON(w, 200, out)
			return
		}
		page := findingPaginationParam(q.Get("page"), 1, 0)
		limit := findingPaginationParam(q.Get("limit"), 20, 200)
		fs, total, err := s.m.pg.ListFindingsPage(findingFilterFromQuery(q), page, limit)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		assets := s.resolveFindingAssets(fs)
		out := make([]FindingDTO, 0, len(fs))
		for _, f := range fs {
			out = append(out, findingFromDB(f, assets))
		}
		writeJSON(w, 200, map[string]any{"items": out, "total": total, "page": page, "page_size": limit})
		return
	}
	t := s.m.ResolveTask(taskParam)
	if t == nil {
		writeJSON(w, 200, []any{})
		return
	}
	f, err := t.Store.ListByKind(db.KindFinding, 200)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	tid, _ := strconv.ParseInt(t.ID, 10, 64)
	meta, err := s.m.pg.FindingMetaByNodeID(tid)
	if err != nil {
		log.Printf("[findings] task=%s meta: %v", t.ID, err)
	}
	var aidSet []int64
	for _, m := range meta {
		aidSet = append(aidSet, m.AssetIDs...)
	}
	assets := s.resolveAssetIDs(aidSet)
	out := findingDTOsForTask(t, f, meta, assets)

	// Findings of related tasks are a live read-only view. Provenance metadata
	// lets the UI suppress mutation while keeping ids stable.
	sources, err := t.Store.DirectSourceStores()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	for _, source := range sources {
		nodes, listErr := source.Store.ListByKind(db.KindFinding, 200)
		if listErr != nil {
			writeErr(w, 500, listErr.Error())
			return
		}
		for _, node := range nodes {
			node.SourceTaskID = source.Task.TaskID
			node.Inherited = true
		}
		sourceMeta, metaErr := s.m.pg.FindingMetaByNodeID(source.Task.TaskID)
		if metaErr != nil {
			log.Printf("[findings] source_task=%d meta: %v", source.Task.TaskID, metaErr)
		}
		var sourceAssetIDs []int64
		for _, item := range sourceMeta {
			sourceAssetIDs = append(sourceAssetIDs, item.AssetIDs...)
		}
		out = append(out, findingDTOsForOwner(
			i64s(source.Task.TaskID),
			source.Task.Description,
			nodes,
			sourceMeta,
			s.resolveAssetIDs(sourceAssetIDs),
		)...)
	}
	writeJSON(w, 200, out)
}

// normFilter turns the frontend's "all" sentinel (and empty) into "" so the DB
// layer reads it as no filter.
func normFilter(v string) string {
	if v == "all" {
		return ""
	}
	return v
}

// resolveFindingAssets loads the assets anchored by the given findings, keyed by
// id, for DTO labels.
func (s *Server) resolveFindingAssets(fs []*db.DBFinding) map[int64]*db.Asset {
	var ids []int64
	for _, f := range fs {
		ids = append(ids, f.AssetIDs...)
	}
	return s.resolveAssetIDs(ids)
}

// resolveAssetIDs de-duplicates ids and loads their rows into an id→asset map.
func (s *Server) resolveAssetIDs(ids []int64) map[int64]*db.Asset {
	assets := map[int64]*db.Asset{}
	seen := map[int64]bool{}
	var uniq []int64
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			uniq = append(uniq, id)
		}
	}
	if len(uniq) == 0 {
		return assets
	}
	list, err := s.m.pg.Assets().GetByIDs(uniq)
	if err != nil {
		log.Printf("[findings] resolve assets: %v", err)
	}
	for _, a := range list {
		assets[a.ID] = a
	}
	return assets
}

// findingStats serves the whole-table aggregates behind the stat cards and the
// vulnerability-class filter of the paged Findings page.
func (s *Server) findingStats(w http.ResponseWriter, r *http.Request) {
	st, err := s.m.pg.FindingStats()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, st)
}

// getFinding returns one finding by standalone-table id (DTO finding_id) with
// its anchored assets resolved.
func (s *Server) getFinding(w http.ResponseWriter, r *http.Request) {
	id := int64(atoiDefault(r.PathValue("id"), 0))
	if id <= 0 {
		writeErr(w, 400, "bad finding id")
		return
	}
	f, err := s.m.pg.GetFinding(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if f == nil {
		writeErr(w, 404, "finding not found")
		return
	}
	assets := s.resolveAssetIDs(f.AssetIDs)
	dto := findingFromDB(f, assets)
	if contextTaskID := strings.TrimSpace(r.URL.Query().Get("context_task")); contextTaskID != "" {
		contextTask := s.m.ResolveTask(contextTaskID)
		if contextTask == nil {
			writeErr(w, 404, "context task not found")
			return
		}
		sourceTaskID, inherited, allowed := findingProvenanceInTask(contextTask, f.TaskID)
		if !allowed {
			writeErr(w, 404, "finding not available in task context")
			return
		}
		dto.SourceTaskID = sourceTaskID
		dto.Inherited = inherited
	}
	writeJSON(w, 200, dto)
}

// findingsExport streams the Findings page selection.
//
//	scope  = filtered (keep page filters) | all | selected (checked ids)
//	format = md-single | md-zip | csv | json
//	ids    = comma-separated ids, required for scope=selected
//	the filter params severity/status/vulnclass/task_id/q/sort apply to scope=filtered
func (s *Server) findingsExport(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	scope := q.Get("scope")
	format := q.Get("format")

	var ids []int64
	var filter db.FindingFilter
	switch scope {
	case "selected":
		for _, part := range strings.Split(q.Get("ids"), ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			id, err := strconv.ParseInt(part, 10, 64)
			if err != nil || id <= 0 {
				writeErr(w, 400, "bad finding id: "+part)
				return
			}
			ids = append(ids, id)
		}
		if len(ids) == 0 {
			writeErr(w, 400, "no findings selected")
			return
		}
	case "all":
		// An empty filter adds no conditions.
	case "filtered", "":
		filter = findingFilterFromQuery(q)
	default:
		writeErr(w, 400, "bad scope: "+scope)
		return
	}

	fs, err := s.m.pg.ListFindingsForExport(filter, ids)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}

	stage, err := os.MkdirTemp("", "kudeta-finding-export-")
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer os.RemoveAll(stage)
	if err = s.evidenceStore().StageFindingsExport(r.Context(), fs, stage, format == "md-zip"); err != nil {
		evidenceError(w, err)
		return
	}
	now := time.Now()
	stamp := now.Format("20060102-150405")
	setDownload := func(contentType, filename string) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	}

	switch format {
	case "md-single":
		setDownload("text/markdown; charset=utf-8", "findings-"+stamp+".md")
		_, _ = w.Write([]byte(report.FindingsMarkdown(fs, now)))
	case "md-zip":
		path := filepath.Join(stage, "findings.zip")
		if err := buildFindingsEvidenceZip(path, fs, stage, now); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		file, err := os.Open(path)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		defer file.Close()
		setDownload("application/zip", "findings-"+stamp+".zip")
		http.ServeContent(w, r, "findings.zip", now, file)
	case "csv":
		setDownload("text/csv; charset=utf-8", "findings-"+stamp+".csv")
		_, _ = w.Write(report.FindingsCSV(fs))
	case "json":
		assets := s.resolveFindingAssets(fs)
		out := make([]FindingDTO, 0, len(fs))
		for _, f := range fs {
			for i := range f.TrafficBindings {
				f.TrafficBindings[i].Snapshot.ReqHead = ""
				f.TrafficBindings[i].Snapshot.RespHead = ""
			}
			out = append(out, findingFromDB(f, assets))
		}
		setDownload("application/json; charset=utf-8", "findings-"+stamp+".json")
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
	default:
		writeErr(w, 400, "bad format: "+format)
	}
}

func findingProvenanceInTask(contextTask *Task, findingTaskID *int64) (sourceTaskID string, inherited, allowed bool) {
	if contextTask == nil || findingTaskID == nil {
		return "", false, false
	}
	contextID, err := strconv.ParseInt(contextTask.ID, 10, 64)
	if err != nil {
		return "", false, false
	}
	if *findingTaskID == contextID {
		return "", false, true
	}
	for _, sourceID := range contextTask.lifecycleSnapshot().SourceTaskIDs {
		if sourceID == *findingTaskID {
			return i64s(sourceID), true, true
		}
	}
	return "", false, false
}

// findingLineage returns the sub-DAG from the task root to this finding — its
// node, its ancestors and the edges among them — so the detail page can show the
// route taken. Empty {nodes,edges} when the originating task is gone.
func (s *Server) findingLineage(w http.ResponseWriter, r *http.Request) {
	id := int64(atoiDefault(r.PathValue("id"), 0))
	if id <= 0 {
		writeErr(w, 400, "bad finding id")
		return
	}
	f, err := s.m.pg.GetFinding(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if f == nil {
		writeErr(w, 404, "finding not found")
		return
	}
	empty := map[string]any{"nodes": []any{}, "edges": []any{}}
	if f.NodeID == nil || f.TaskID == nil {
		writeJSON(w, 200, empty)
		return
	}
	t := s.m.ResolveTask(i64s(*f.TaskID))
	if t == nil {
		writeJSON(w, 200, empty)
		return
	}
	nodes, edges, err := t.Store.FindingLineage(*f.NodeID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"nodes": taskNodeDTOs(nodes), "edges": edgeDTOs(edges)})
}

// patchFinding updates any subset of {status, severity, name, vulnclass} by
// standalone id. A severity change is mirrored to the source node so the task
// view stays consistent. The updated DTO is returned.
func (s *Server) patchFinding(w http.ResponseWriter, r *http.Request) {
	id := int64(atoiDefault(r.PathValue("id"), 0))
	if id <= 0 {
		writeErr(w, 400, "bad finding id")
		return
	}
	var body struct {
		Status    *string `json:"status"`
		Severity  *string `json:"severity"`
		Name      *string `json:"name"`
		VulnClass *string `json:"vulnclass"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "bad json: "+err.Error())
		return
	}
	if body.Status == nil && body.Severity == nil && body.Name == nil && body.VulnClass == nil {
		writeErr(w, 400, "nothing to update: provide status/severity/name/vulnclass")
		return
	}
	if body.Status != nil {
		if !db.ValidFindingStatus(*body.Status) {
			writeErr(w, 400, "bad status: "+*body.Status)
			return
		}
		// The notifying variant commits the status and the push event together,
		// leaving no window where the status changed but the event was lost. Event
		// registration failure does not block the update and is only logged.
		from, found, notified, err := s.m.pg.SetFindingStatusWithNotify(r.Context(), id, *body.Status)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if !found {
			writeErr(w, 404, "finding not found")
			return
		}
		if !notified && from != *body.Status {
			log.Printf("[notify] status-change event not registered finding=%d %s→%s (status was updated)", id, from, *body.Status)
		}
	}
	if body.Severity != nil {
		if !db.ValidSeverity(*body.Severity) {
			writeErr(w, 400, "bad severity: "+*body.Severity)
			return
		}
		n, err := s.m.pg.SetFindingSeverity(id, *body.Severity)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if n == 0 {
			writeErr(w, 404, "finding not found")
			return
		}
	}
	if body.Name != nil {
		n, err := s.m.pg.SetFindingName(id, strings.TrimSpace(*body.Name))
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if n == 0 {
			writeErr(w, 404, "finding not found")
			return
		}
	}
	if body.VulnClass != nil {
		n, err := s.m.pg.SetFindingVulnClass(id, strings.TrimSpace(*body.VulnClass))
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if n == 0 {
			writeErr(w, 404, "finding not found")
			return
		}
	}
	f, err := s.m.pg.GetFinding(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if f == nil {
		writeErr(w, 404, "finding not found")
		return
	}
	writeJSON(w, 200, findingFromDB(f, s.resolveAssetIDs(f.AssetIDs)))
}

// deleteFinding removes the findings row together with its source node, by
// standalone id.
func (s *Server) deleteFinding(w http.ResponseWriter, r *http.Request) {
	id := int64(atoiDefault(r.PathValue("id"), 0))
	if id <= 0 {
		writeErr(w, 400, "bad finding id")
		return
	}
	n, err := s.m.pg.DeleteFinding(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if n == 0 {
		writeErr(w, 404, "finding not found")
		return
	}
	writeJSON(w, 200, map[string]any{"deleted": true, "id": id})
}

// ---------------------------------------------------------------------------
// Exploration, activity and traffic handlers
// ---------------------------------------------------------------------------

func (s *Server) intents(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.URL.Query().Get("task"))
	if t == nil {
		// Keep the bare list shape for older callers when no task resolves.
		writeJSON(w, 200, []any{})
		return
	}
	q := r.URL.Query()
	limit := min(atoiDefault(q.Get("limit"), 300), 500)
	// Without paging params the legacy bare array is preserved for the poll and
	// existing callers.
	if q.Get("before") == "" && q.Get("page") == "" {
		in, err := t.Store.ListByKind(db.KindIntent, limit)
		if err != nil {
			log.Printf("[intents] task=%s limit=%d: %v", t.ID, limit, err)
			writeErr(w, 500, err.Error())
			return
		}
		writeJSON(w, 200, taskNodeDTOs(in))
		return
	}
	// Paged shape (?before=<id>, or ?page as a marker) returns {items, has_more},
	// letting the worker list scroll past the old 300 boundary. Immutable results
	// of directly related tasks are included; they never join this task's
	// frontier or claim path.
	before := int64(atoiDefault(q.Get("before"), 0))
	in, hasMore, err := taskIntentHistoryPage(t.Store, before, limit, false, 0)
	if err != nil {
		log.Printf("[intents] task=%s before=%d limit=%d: %v", t.ID, before, limit, err)
		writeErr(w, 500, err.Error())
		return
	}
	sources, err := t.Store.DirectSourceStores()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	for _, source := range sources {
		items, sourceMore, sourceErr := taskIntentHistoryPage(source.Store, before, limit, true, source.Task.TaskID)
		if sourceErr != nil {
			writeErr(w, 500, sourceErr.Error())
			return
		}
		in = append(in, items...)
		hasMore = hasMore || sourceMore
	}
	sort.Slice(in, func(i, j int) bool { return in[i].ID > in[j].ID })
	if len(in) > limit {
		in = in[:limit]
		hasMore = true
	}
	writeJSON(w, 200, map[string]any{"items": taskNodeDTOs(in), "has_more": hasMore})
}

func inheritedIntentResult(state string) bool {
	switch state {
	case "done", "blocked", "exhausted", "stopped":
		return true
	default:
		return false
	}
}

// inheritedGraphSnapshot exposes immutable source history without revealing work
// that is still open or running. Edges are filtered with the nodes so no dangling
// ids leak a live topology.
func inheritedGraphSnapshot(nodes []*db.Node, edges []db.Edge, sourceTaskID int64) ([]*db.Node, []db.Edge) {
	visible := make(map[int64]struct{}, len(nodes))
	filteredNodes := make([]*db.Node, 0, len(nodes))
	for _, node := range nodes {
		if node == nil || (node.Kind == db.KindIntent && !inheritedIntentResult(node.State)) {
			continue
		}
		node.SourceTaskID = sourceTaskID
		node.Inherited = true
		visible[node.ID] = struct{}{}
		filteredNodes = append(filteredNodes, node)
	}
	filteredEdges := make([]db.Edge, 0, len(edges))
	for _, edge := range edges {
		if _, ok := visible[edge.From]; !ok {
			continue
		}
		if _, ok := visible[edge.To]; !ok {
			continue
		}
		filteredEdges = append(filteredEdges, edge)
	}
	return filteredNodes, filteredEdges
}

// taskIntentHistoryPage returns one newest-first page of an exploration. A source
// may hold many open intents, so paging continues until enough historical
// results are gathered rather than exposing its frontier.
func taskIntentHistoryPage(store *db.ExplorationStore, before int64, limit int, inherited bool, sourceTaskID int64) ([]*db.Node, bool, error) {
	if !inherited {
		return store.ListByKindPage(db.KindIntent, before, limit)
	}
	batch := max(limit, 300)
	cursor := before
	out := make([]*db.Node, 0, limit+1)
	for {
		page, more, err := store.ListByKindPage(db.KindIntent, cursor, batch)
		if err != nil {
			return nil, false, err
		}
		for _, node := range page {
			if !inheritedIntentResult(node.State) {
				continue
			}
			node.SourceTaskID = sourceTaskID
			node.Inherited = true
			out = append(out, node)
			if len(out) > limit {
				return out[:limit], true, nil
			}
		}
		if !more || len(page) == 0 {
			return out, false, nil
		}
		cursor = page[len(page)-1].ID
	}
}

// explorationGraph returns the whole exploration chain as nodes and edges.
func (s *Server) explorationGraph(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.URL.Query().Get("task"))
	if t == nil {
		writeJSON(w, 200, map[string]any{"nodes": []any{}, "edges": []any{}})
		return
	}
	nodes, err := t.Store.Nodes(2000)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	edges, err := t.Store.Edges(5000)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	sources, err := t.Store.DirectSourceStores()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	for _, source := range sources {
		sourceNodes, nodeErr := source.Store.Nodes(2000)
		if nodeErr != nil {
			writeErr(w, 500, nodeErr.Error())
			return
		}
		sourceEdges, edgeErr := source.Store.Edges(5000)
		if edgeErr != nil {
			writeErr(w, 500, edgeErr.Error())
			return
		}
		sourceNodes, sourceEdges = inheritedGraphSnapshot(sourceNodes, sourceEdges, source.Task.TaskID)
		nodes = append(nodes, sourceNodes...)
		edges = append(edges, sourceEdges...)
	}
	writeJSON(w, 200, map[string]any{"nodes": taskNodeDTOs(nodes), "edges": edgeDTOs(edges)})
}

// explorationNodes is the broadcast board: this task's own nodes as a paged time
// series (newest first unless ?order=asc), filterable by kind/state and payload
// text. Inherited nodes are left out so the cursor stays meaningful. The reply
// also carries edges touching the page and their neighbour nodes, letting each
// row say where it came from and what it produced.
func (s *Server) explorationNodes(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page := atoiDefault(q.Get("page"), 1)
	size := atoiDefault(q.Get("size"), 20)
	t := s.m.ResolveTask(q.Get("task"))
	if t == nil {
		writeJSON(w, 200, map[string]any{
			"items": []any{}, "total": 0, "page": page, "size": size,
			"edges": []any{}, "refs": map[string]any{},
		})
		return
	}
	filter := db.NodeFilter{
		Kinds:  csvValues(q.Get("kind")),
		States: csvValues(q.Get("state")),
		Query:  q.Get("q"),
		Asc:    q.Get("order") == "asc",
	}
	nodes, total, err := t.Store.NodesPage(filter, page, size)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	ids := make([]int64, 0, len(nodes))
	onPage := make(map[int64]bool, len(nodes))
	for _, n := range nodes {
		ids = append(ids, n.ID)
		onPage[n.ID] = true
	}
	edges, err := t.Store.EdgesTouching(ids)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	neighbourSet := map[int64]bool{}
	for _, e := range edges {
		if !onPage[e.From] {
			neighbourSet[e.From] = true
		}
		if !onPage[e.To] {
			neighbourSet[e.To] = true
		}
	}
	neighbourIDs := make([]int64, 0, len(neighbourSet))
	for id := range neighbourSet {
		neighbourIDs = append(neighbourIDs, id)
	}
	neighbours, err := t.Store.NodesByIDs(neighbourIDs)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	refs := make(map[string]TaskNodeDTO, len(neighbours))
	for _, n := range neighbours {
		refs[i64s(n.ID)] = taskNodeDTO(n)
	}
	writeJSON(w, 200, map[string]any{
		"items":  taskNodeDTOs(nodes),
		"total":  total,
		"page":   page,
		"size":   size,
		"edges":  edgeDTOs(edges),
		"refs":   refs,
		"assets": s.nodeAnchoredAssets(t, append(ids, neighbourIDs...)),
	})
}

// nodeAnchoredAssets resolves node anchors into labelled assets keyed by node.
// Anchors only decorate the board, so a failure is logged and degrades to none.
func (s *Server) nodeAnchoredAssets(t *Task, nodeIDs []int64) map[string][]FindingAssetDTO {
	out := map[string][]FindingAssetDTO{}
	anchors, err := t.Store.NodeAssets(nodeIDs)
	if err != nil {
		log.Printf("[broadcast] node assets: %v", err)
		return out
	}
	var flat []int64
	for _, ids := range anchors {
		flat = append(flat, ids...)
	}
	assets := s.resolveAssetIDs(flat)
	for nodeID, ids := range anchors {
		if dtos := findingAssetDTOs(ids, assets); len(dtos) > 0 {
			out[i64s(nodeID)] = dtos
		}
	}
	return out
}

// csvValues splits a comma-separated query value and drops blanks.
func csvValues(s string) []string {
	out := []string{}
	for _, part := range strings.Split(s, ",") {
		if v := strings.TrimSpace(part); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// activity returns the worker step log, incrementally from ?since=seq.
func (s *Server) activity(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.URL.Query().Get("task"))
	if t == nil {
		writeJSON(w, 200, map[string]any{"items": []any{}, "cursor": 0})
		return
	}
	since := int64(atoiDefault(r.URL.Query().Get("since"), 0))
	limit := atoiDefault(r.URL.Query().Get("limit"), 300)
	var intentPtr *int64
	if iv := r.URL.Query().Get("intent"); iv != "" {
		if n, err := strconv.ParseInt(iv, 10, 64); err == nil {
			intentPtr = &n
		}
	}
	var (
		items  []db.Activity
		cursor int64
		err    error
	)
	if intentPtr != nil {
		items, cursor, err = t.Store.ActivityListWithSources(*intentPtr, since, limit)
	} else {
		items, cursor, err = t.Store.ActivityList(nil, since, limit)
	}
	if err != nil {
		log.Printf("[activity] task=%s since=%d limit=%d intent=%v: %v", t.ID, since, limit, intentPtr, err)
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"items": activityDTOs(items), "cursor": cursor})
}

// parseActivitySession maps a stable session key (main | plan | intent:<ID>) to a
// DB filter. Goal agent and planner share worker="planner" (one Plan session); a
// worker session is a single intent, keyed by node id.
func parseActivitySession(sess string) (db.ActivitySessionFilter, bool) {
	switch {
	case sess == "" || sess == "main":
		// Bare "main" means the current segment; the caller resolves MainSeg.
		return db.ActivitySessionFilter{Main: true}, true
	case strings.HasPrefix(sess, "main:"):
		seg, err := strconv.Atoi(strings.TrimPrefix(sess, "main:"))
		if err != nil || seg < 0 {
			return db.ActivitySessionFilter{}, false
		}
		return db.ActivitySessionFilter{Main: true, MainSeg: &seg}, true
	case sess == "plan":
		return db.ActivitySessionFilter{Worker: "planner"}, true
	case strings.HasPrefix(sess, "intent:"):
		id, err := strconv.ParseInt(strings.TrimPrefix(sess, "intent:"), 10, 64)
		if err != nil {
			return db.ActivitySessionFilter{}, false
		}
		return db.ActivitySessionFilter{NodeID: &id}, true
	}
	return db.ActivitySessionFilter{}, false
}

// activitySessionStore resolves a worker session against the task and its direct
// sources. Planner and main stay local; inherited intent sessions are immutable
// history read from the source exploration.
func activitySessionStore(t *Task, filter db.ActivitySessionFilter) (*db.ExplorationStore, int64, error) {
	if filter.NodeID == nil {
		return t.Store, 0, nil
	}
	node, err := t.Store.GetNodeWithSources(*filter.NodeID)
	if err != nil {
		return nil, 0, err
	}
	if node == nil || node.Kind != db.KindIntent {
		return nil, 0, nil
	}
	if !node.Inherited {
		return t.Store, 0, nil
	}
	if !inheritedIntentResult(node.State) {
		return nil, 0, nil
	}
	sources, err := t.Store.DirectSourceStores()
	if err != nil {
		return nil, 0, err
	}
	for _, source := range sources {
		if source.Task.TaskID == node.SourceTaskID {
			return source.Store, source.Task.TaskID, nil
		}
	}
	return nil, 0, nil
}

// activityHistory serves one reverse page of a session's history. No ?before
// opens the session at its latest page; ?before=<id> walks older pages on scroll.
// snapshot_cursor is the task-wide maximum id at query time — the client opens
// the task SSE there so history (id<=cursor) and live tail (id>cursor) meet
// without a gap or overlap.
func (s *Server) activityHistory(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.URL.Query().Get("task"))
	if t == nil {
		writeErr(w, 404, "task not found")
		return
	}
	q := r.URL.Query()
	sess := q.Get("session")
	filter, ok := parseActivitySession(sess)
	if !ok {
		writeErr(w, 400, "bad session")
		return
	}
	if filter.Main && filter.MainSeg == nil { // bare "main" opens the current segment
		seg, err := t.Store.CurrentMainSeg()
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		filter.MainSeg = &seg
	}
	before := int64(atoiDefault(q.Get("before"), 0))
	limit := min(atoiDefault(q.Get("limit"), 200), 500) // cap one page
	store, sourceTaskID, err := activitySessionStore(t, filter)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if store == nil {
		writeErr(w, 404, "session not found")
		return
	}
	// The browser tails only this task's broadcaster, so the join cursor stays
	// local even when the transcript comes from a related task.
	snapshot, err := t.Store.ActivityMaxID()
	if err != nil {
		log.Printf("[activity/history] task=%s session=%s snapshot: %v", t.ID, sess, err)
		writeErr(w, 500, err.Error())
		return
	}
	var items []db.Activity
	var hasMore bool
	if sourceTaskID > 0 {
		// Inherited sessions are readable only while the intent stays terminal;
		// the query also strips reasoning and accounting rows.
		items, hasMore, err = store.ActivityPageForTerminalIntent(*filter.NodeID, before, limit)
	} else {
		items, hasMore, err = store.ActivityPage(filter, before, limit)
	}
	if err != nil {
		log.Printf("[activity/history] task=%s session=%s before=%d limit=%d: %v", t.ID, sess, before, limit, err)
		writeErr(w, 500, err.Error())
		return
	}
	if sourceTaskID > 0 {
		for i := range items {
			items[i].SourceTaskID = sourceTaskID
			items[i].Inherited = true
		}
	}
	earliest := before
	if len(items) > 0 {
		earliest = items[0].ID
	}
	writeJSON(w, 200, map[string]any{
		"items":           activityDTOs(items),
		"snapshot_cursor": snapshot,
		"earliest_cursor": earliest,
		"has_more":        hasMore,
	})
}

// tokenStats reports per-worker token usage (input/output/cache read/write) for
// a task: main agent, planner and each work#N.
func (s *Server) tokenStats(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.URL.Query().Get("task"))
	if t == nil {
		writeJSON(w, 200, map[string]any{
			"workers":  []db.TokenUsage{},
			"sessions": []db.SessionTokenUsage{},
			"total":    tokenTotalDTO(db.TokenUsage{}),
		})
		return
	}
	stats, err := t.Store.TokenStatsByWorker()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	sessions, err := t.Store.TokenStatsBySession()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	total, err := t.Store.TokenTotal() // whole-task total across agents
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"workers": stats, "sessions": sessions, "total": tokenTotalDTO(total)})
}

// tokenDailyStats aggregates global consumption per UTC calendar day over the
// past ?days=N days (default 30).
func (s *Server) tokenDailyStats(w http.ResponseWriter, r *http.Request) {
	days := atoiDefault(r.URL.Query().Get("days"), 30)
	if s.m.pg == nil {
		writeJSON(w, 200, []any{})
		return
	}
	buckets, err := s.m.pg.TokenDailyAll(days)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if buckets == nil {
		buckets = []db.DailyTokenBucket{}
	}
	writeJSON(w, 200, buckets)
}

// conversationTokens returns per-conversation token summaries so the dashboard
// can fold chat usage into its per-profile and daily stats.
func (s *Server) conversationTokens(w http.ResponseWriter, r *http.Request) {
	if s.m.pg == nil {
		writeJSON(w, 200, []any{})
		return
	}
	rows, err := s.m.pg.ConversationTokenSummaries()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, rows)
}

// getLogs returns recent backend log lines above since, oldest first.
func (s *Server) getLogs(w http.ResponseWriter, r *http.Request) {
	since := int64(atoiDefault(r.URL.Query().Get("since"), 0))
	limit := atoiDefault(r.URL.Query().Get("limit"), 500)
	lines, cursor := logSink.recent(since, limit)
	writeJSON(w, 200, map[string]any{"items": lines, "cursor": cursor})
}

// getLogsHistory pages older persisted log lines before a given db_id, capped at
// 500, as {items, has_more}. GET /api/logs/history?before=<db_id>&limit=200
func (s *Server) getLogsHistory(w http.ResponseWriter, r *http.Request) {
	if s.m.pg == nil {
		writeJSON(w, 200, map[string]any{"items": []any{}, "has_more": false})
		return
	}
	before := int64(atoiDefault(r.URL.Query().Get("before"), 0))
	limit := atoiDefault(r.URL.Query().Get("limit"), 200)
	if limit > 500 {
		limit = 500
	}
	// Without before, return the newest DB rows, matching the ring restore.
	var (
		rows []*db.DBLog
		err  error
	)
	if before <= 0 {
		rows, err = s.m.pg.RecentLogs(limit)
	} else {
		rows, err = s.m.pg.ListLogsBefore(before, limit)
	}
	if err != nil {
		writeErr(w, 500, "db: "+err.Error())
		return
	}
	items := make([]LogLine, 0, len(rows))
	for _, r := range rows {
		items = append(items, LogLine{
			DBID:  r.ID,
			TS:    r.CreatedAt.Format(time.RFC3339),
			Level: r.Level,
			Tag:   r.Tag,
			Text:  r.Text,
		})
	}
	writeJSON(w, 200, map[string]any{"items": items, "has_more": len(rows) == limit})
}

// streamLogs is the live SSE log tail: replay after ?since=<seq>, then push each
// new line.
func (s *Server) streamLogs(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, 500, "streaming unsupported")
		return
	}
	since := int64(atoiDefault(r.URL.Query().Get("since"), 0))
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch, unsub := logSink.subscribe()
	defer unsub()
	send := func(l LogLine) {
		b, _ := json.Marshal(l)
		fmt.Fprintf(w, "data: %s\n\n", b)
		flusher.Flush()
	}
	lines, cursor := logSink.recent(since, 1000)
	for _, l := range lines {
		send(l)
	}
	if cursor > since {
		since = cursor
	}
	flusher.Flush()

	ctx := r.Context()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case l, ok := <-ch:
			if !ok {
				return
			}
			if l.Seq <= since {
				continue
			}
			since = l.Seq
			send(l)
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

// streamActivity is the live SSE tail: it replays history after ?since=<seq>,
// then pushes each newly appended task activity. The seq cursor joins history
// and live traffic without gaps, and a reconnect passes its last seq so dropped
// events are caught. ?intent=<id> narrows the stream to one worker session.
func (s *Server) streamActivity(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.URL.Query().Get("task"))
	if t == nil {
		writeErr(w, 404, "task not found")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, 500, "streaming unsupported")
		return
	}
	var intentPtr *int64
	if iv := r.URL.Query().Get("intent"); iv != "" {
		if n, err := strconv.ParseInt(iv, 10, 64); err == nil {
			intentPtr = &n
		}
	}
	// The browser's automatic reconnect sends Last-Event-ID (its last received
	// id); trust it over the query so the stream resumes exactly where it broke.
	// A manual connect has no header and sends since=<snapshot_cursor>.
	since := int64(atoiDefault(r.URL.Query().Get("since"), 0))
	if le := r.Header.Get("Last-Event-ID"); le != "" {
		if n, err := strconv.ParseInt(le, 10, 64); err == nil {
			since = n
		}
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no") // stop proxy buffering

	// Subscribe before the replay so nothing in between is lost; the overlap is
	// dropped by the id<=since check below.
	ch, unsub := s.engine.Broadcaster().Subscribe(t.ID)
	defer unsub()

	// Emit a standard SSE id line so the browser echoes it as Last-Event-ID on
	// reconnect.
	sendSSE := func(a db.Activity) {
		b, _ := json.Marshal(activityDTO(a))
		fmt.Fprintf(w, "id: %d\ndata: %s\n\n", a.ID, b)
		flusher.Flush()
	}

	// Close the DB gap between the history snapshot and the live tail, batch by
	// batch and not just one read. A query error is logged and the stream closes
	// so the client reconnects from its last id (broadcast is lossy, the DB is the
	// source of truth). The broadcaster buffers meanwhile; the skip below drops
	// anything the replay already covered.
	const replayBatch = 500
	for {
		items, cursor, err := t.Store.ActivityList(intentPtr, since, replayBatch)
		if err != nil {
			log.Printf("[activity/stream] task=%s replay since=%d: %v", t.ID, since, err)
			return
		}
		for _, a := range items {
			sendSSE(a)
		}
		if cursor > since {
			since = cursor
		}
		if len(items) < replayBatch {
			break
		}
	}
	flusher.Flush()

	ctx := r.Context()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case a, ok := <-ch:
			if !ok {
				return
			}
			if a.ID <= since {
				continue // already replayed
			}
			if intentPtr != nil && (a.NodeID == nil || *a.NodeID != *intentPtr) {
				continue // scoped session: only this intent's steps
			}
			since = a.ID
			sendSSE(a)
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

// activityDetail lazily returns the full detail blob of one step, including
// thinking rows for the local task and only terminal worker intents for
// inherited ones — a guessed global id must not expose live transcripts.
func (s *Server) activityDetail(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.URL.Query().Get("task"))
	if t == nil {
		writeErr(w, 404, "no task")
		return
	}
	seq, _ := strconv.ParseInt(r.PathValue("seq"), 10, 64)
	d, err := t.Store.ActivityDetailWithSources(seq)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"detail": d})
}

func (s *Server) getTraffic(w http.ResponseWriter, r *http.Request) {
	tr := s.m.Traffic()
	if tr == nil {
		writeJSON(w, 200, map[string]any{"enabled": false, "exchanges": []any{}})
		return
	}
	q := r.URL.Query()
	page := atoiDefault(q.Get("page"), 0)
	size := atoiDefault(q.Get("size"), 100)
	ex, matched, _ := tr.Page(traffic.PageQuery{
		Host:    q.Get("host"),
		Method:  q.Get("method"),
		Query:   q.Get("q"),
		Body:    q.Get("body"),
		Path:    q.Get("path"),
		Status:  q.Get("status"),
		RespMin: int64(atoiDefault(q.Get("resp_min"), -1)),
		RespMax: int64(atoiDefault(q.Get("resp_max"), -1)),
		Sort:    q.Get("sort"),
		Order:   q.Get("order"),
	}, page, size)
	count, _ := tr.Count() // unfiltered global total for the stat card
	writeJSON(w, 200, map[string]any{
		"enabled":   s.m.TrafficEnabled(), // mirrors the capture toggle
		"proxy":     s.m.ProxyAddr(),
		"count":     count,   // total recorded, unfiltered
		"total":     matched, // rows matching the filter, for pagination
		"page":      page,
		"size":      size,
		"exchanges": trafficDTOs(ex),
	})
}

// getTrafficHosts lists distinct hosts with counts for the target picker.
func (s *Server) getTrafficHosts(w http.ResponseWriter, r *http.Request) {
	tr := s.m.Traffic()
	if tr == nil {
		writeJSON(w, 200, map[string]any{"hosts": []any{}})
		return
	}
	hosts, err := tr.Hosts()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"hosts": hosts})
}

// deleteTraffic removes every host containing the query substring — the page
// filter is substring-based, so what was filtered is what goes: index rows and
// each host's tree, then a blob GC for unreferenced bodies. Empty host → 400.
// Returns the deletion count.
func (s *Server) deleteTraffic(w http.ResponseWriter, r *http.Request) {
	tr := s.m.Traffic()
	if tr == nil {
		writeErr(w, 404, "traffic disabled")
		return
	}
	host := strings.TrimSpace(r.URL.Query().Get("host"))
	if host == "" {
		writeErr(w, 400, "missing host")
		return
	}
	n, err := tr.DeleteHost(host)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"deleted": n})
}

// deleteTrafficHosts removes a set of exact hosts from the JSON body
// {"hosts": [...]}, the multi-select path. Exact matching keeps
// "api.example.com" from sweeping "api.example.com.cn".
func (s *Server) deleteTrafficHosts(w http.ResponseWriter, r *http.Request) {
	tr := s.m.Traffic()
	if tr == nil {
		writeErr(w, 404, "traffic disabled")
		return
	}
	var req struct {
		Hosts []string `json:"hosts"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "invalid body")
		return
	}
	hosts := make([]string, 0, len(req.Hosts))
	for _, h := range req.Hosts {
		if h = strings.TrimSpace(h); h != "" {
			hosts = append(hosts, h)
		}
	}
	if len(hosts) == 0 {
		writeErr(w, 400, "missing hosts")
		return
	}
	n, err := tr.DeleteHostsExact(hosts)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"deleted": n})
}

// deleteAllTraffic purges every exchange and compacts the index so the space
// returns to the filesystem — an empty index is the cheapest moment to rewrite
// it. Evidence already bound to findings lives elsewhere and stays. Returns the
// deletion count and reclaimed index bytes.
func (s *Server) deleteAllTraffic(w http.ResponseWriter, r *http.Request) {
	tr := s.m.Traffic()
	if tr == nil {
		writeErr(w, 404, "traffic disabled")
		return
	}
	n, reclaimed, err := tr.DeleteAll()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"deleted": n, "reclaimed": reclaimed})
}

// getTrafficExchange reads one full raw exchange on demand; bodies are not part
// of the paged list.
func (s *Server) getTrafficExchange(w http.ResponseWriter, r *http.Request) {
	tr := s.m.Traffic()
	if tr == nil {
		writeErr(w, 404, "traffic disabled")
		return
	}
	id := r.URL.Query().Get("id")
	if id == "" {
		writeErr(w, 400, "missing id")
		return
	}
	req, resp, err := tr.Get(id)
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"req": req, "resp": resp})
}

// getTrafficBlob streams an oversized body by sha256. Past the inline
// threshold an exchange carries only a preview plus an "@blob sha256:<hash>"
// pointer, and this is how the UI fetches the whole thing. It streams because
// these bodies are too large to hold in memory.
func (s *Server) getTrafficBlob(w http.ResponseWriter, r *http.Request) {
	tr := s.m.Traffic()
	if tr == nil {
		writeErr(w, 404, "traffic disabled")
		return
	}
	hash := strings.TrimSpace(r.URL.Query().Get("hash"))
	if hash == "" {
		writeErr(w, 400, "missing hash")
		return
	}
	f, size, err := tr.Blob(hash)
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", hash+".bin"))
	if _, err := io.Copy(w, f); err != nil {
		log.Printf("[traffic] blob %s download interrupted: %v", hash, err)
	}
}

// ---------------------------------------------------------------------------
// Settings, opsec and search handlers
// ---------------------------------------------------------------------------

// getSettings returns the runtime switches the UI edits. Secret search keys
// only appear as *_key_set booleans so the UI can show "configured" without the
// value being echoed.
func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.settingsPayload())
}

// startStealth starts the identity rotator once; repeated calls are no-ops.
func (s *Server) startStealth() {
	s.stealthMu.Lock()
	defer s.stealthMu.Unlock()
	if s.stealth != nil {
		return
	}
	r, err := stealth.Start(s.m.dir, 10*time.Minute)
	if err != nil {
		log.Printf("[opsec] identity rotation failed: %v", err)
		return
	}
	s.stealth = r
	log.Printf("[opsec] %s", r.Describe())
}

// opsecChainLen is the configured hop count, default 1.
func (s *Server) opsecChainLen() int {
	if s.m == nil || s.m.pg == nil {
		return 1
	}
	if v, ok, _ := s.m.pg.GetSetting(settingOpsecChainLen); ok {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return 1
}

// opsecPool reads the stored proxy pool.
func (s *Server) opsecPool() string {
	v, _, _ := s.m.pg.GetSetting(settingOpsecProxyPool)
	return v
}

// applyOpsecPool writes the pool file and points the shim at it. An empty pool
// removes the file so egress goes direct (or is refused under strict mode).
func (s *Server) applyOpsecPool() {
	dir := filepath.Join(s.m.dir, ".opsec")
	path := filepath.Join(dir, "proxies.txt")
	pool := s.opsecPool()
	_ = os.Setenv("OPSEC_HOME", dir) // the shim derives its state dir from this
	s.applyProxyChains(dir, pool)
	if strings.TrimSpace(pool) == "" {
		_ = os.Remove(path)
		_ = os.Unsetenv("OPSEC_PROXY_FILE")
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Printf("[opsec] proxy pool dir: %v", err)
		return
	}
	if err := os.WriteFile(path, []byte(pool+"\n"), 0o600); err != nil {
		log.Printf("[opsec] proxy pool write: %v", err)
		return
	}
	_ = os.Setenv("OPSEC_PROXY_FILE", path)
}

// toolWrappers get a proxychains4 hop so tools that bypass the curl shim (nmap,
// nuclei, sqlmap, ffuf, netexec …) still leave through the pool. Their own TLS
// stays in charge; only the shim impersonates a browser.
var toolWrappers = []string{
	"nmap", "masscan", "subfinder", "katana", "gobuster",
	"netexec", "nxc", "whatweb", "dnsrecon", "wafw00f", "impacket-smbclient",
}

// tlsTools go through the impersonation proxy instead of proxychains: their TLS
// defaults are exactly what must change. The value is the tool's proxy flag
// (nuclei/httpx -proxy, sqlmap --proxy=, ffuf -x).
var tlsTools = map[string]string{
	"nuclei": "-proxy", "httpx": "-proxy", "sqlmap": "--proxy=", "ffuf": "-x",
}

// proxyEntry is one normalised pool line.
type proxyEntry struct {
	kind string // proxychains dialect: http, socks4, socks5
	host string
	port string
}

// parseProxyPool normalises and deduplicates pool lines. Host names resolve to
// their first address because random_chain may drive any line as the first hop
// and a numeric hop is what proxychains can always use.
func parseProxyPool(pool string) []proxyEntry {
	seen := map[string]bool{}
	var out []proxyEntry
	for _, line := range strings.Split(pool, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		kind, rest := "http", line
		switch {
		case strings.HasPrefix(line, "socks5://"):
			kind, rest = "socks5", strings.TrimPrefix(line, "socks5://")
		case strings.HasPrefix(line, "socks5h://"):
			kind, rest = "socks5", strings.TrimPrefix(line, "socks5h://")
		case strings.HasPrefix(line, "socks4://"):
			kind, rest = "socks4", strings.TrimPrefix(line, "socks4://")
		case strings.HasPrefix(line, "http://"):
			rest = strings.TrimPrefix(line, "http://")
		case strings.HasPrefix(line, "https://"):
			rest = strings.TrimPrefix(line, "https://")
		}
		host, port := rest, "8080"
		if h, p, err := net.SplitHostPort(rest); err == nil {
			host, port = h, p
		}
		if host == "" || port == "" {
			continue
		}
		if net.ParseIP(host) == nil {
			if addrs, err := net.LookupHost(host); err == nil && len(addrs) > 0 {
				host = addrs[0]
			}
		}
		key := kind + " " + host + " " + port
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, proxyEntry{kind: kind, host: host, port: port})
	}
	return out
}

// proxyChainsConfig renders a random chain over the pool. Free-list proxies
// fail often, so the default is one random hop (per-call rotation); chainLen 2
// is opt-in for identity isolation on healthy pools.
func proxyChainsConfig(entries []proxyEntry, chainLen int) string {
	if len(entries) == 0 {
		return ""
	}
	if chainLen < 1 {
		chainLen = 1
	}
	if chainLen > len(entries) {
		chainLen = len(entries)
	}
	var b strings.Builder
	b.WriteString("random_chain\nchain_len = ")
	b.WriteString(strconv.Itoa(chainLen))
	b.WriteString("\nproxy_dns\ntcp_read_time_out 15000\ntcp_connect_time_out 8000\n[ProxyList]\n")
	for _, e := range entries {
		b.WriteString(e.kind + " " + e.host + " " + e.port + "\n")
	}
	return b.String()
}

// lookPathOutside resolves a tool while ignoring the wrapper dir, so a re-apply
// finds the real binary instead of the wrapper it wrote last time.
func lookPathOutside(name, bin string) (string, error) {
	abs, _ := filepath.Abs(bin)
	var kept []string
	for _, p := range filepath.SplitList(os.Getenv("PATH")) {
		if pabs, err := filepath.Abs(p); err == nil && pabs == abs {
			continue
		}
		kept = append(kept, p)
	}
	old := os.Getenv("PATH")
	_ = os.Setenv("PATH", strings.Join(kept, string(os.PathListSeparator)))
	defer os.Setenv("PATH", old)
	return exec.LookPath(name)
}

// shquote quotes a path as one POSIX sh word.
func shquote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (s *Server) applyProxyChains(dir, pool string) {
	chainLen := 1
	if s.m != nil && s.m.pg != nil {
		chainLen = s.opsecChainLen()
	}
	s.opsecMu.Lock()
	defer s.opsecMu.Unlock()
	bin := filepath.Join(dir, "bin")
	conf := filepath.Join(dir, "proxychains.conf")
	entries := parseProxyPool(pool)
	if len(entries) == 0 {
		_ = os.Remove(conf)
	} else if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Printf("[opsec] proxy pool dir: %v", err)
		return
	} else if err := os.WriteFile(conf, []byte(proxyChainsConfig(entries, chainLen)), 0o600); err != nil {
		log.Printf("[opsec] proxychains conf: %v", err)
		return
	}
	if _, err := exec.LookPath("proxychains4"); err != nil {
		log.Printf("[opsec] proxychains4 missing; legacy shims may run direct with OPSEC_STRICT=0; engagement tools still require the scoped sandbox gateway")
	}
	if err := os.MkdirAll(bin, 0o700); err != nil {
		return
	}
	for name, flag := range tlsTools {
		real, err := lookPathOutside(name, bin)
		if err != nil {
			continue
		}
		sep := " "
		if strings.HasSuffix(flag, "=") {
			sep = ""
		}
		w := "#!/bin/sh\nexport SSL_CERT_FILE=/etc/impersonate/ca.crt CURL_CA_BUNDLE=/etc/impersonate/ca.crt REQUESTS_CA_BUNDLE=/etc/impersonate/ca.crt\nexec " + shquote(real) + " " + flag + sep + "http://impersonate:8080 \"$@\"\n"
		_ = os.WriteFile(filepath.Join(bin, name), []byte(w), 0o700)
	}
	// Each tool wrapper chains through proxychains when the pool and the binary
	// are present; with neither it refuses direct egress under strict mode and
	// execs the real tool when strict is off. OPSEC_STRICT is read at run time,
	// so a settings flip needs no regeneration.
	for _, name := range toolWrappers {
		real, err := lookPathOutside(name, bin)
		if err != nil {
			continue
		}
		w := "#!/bin/sh\nconf=" + shquote(conf) + "\n" +
			"if [ -s \"$conf\" ] && command -v proxychains4 >/dev/null 2>&1; then\n" +
			"\texec proxychains4 -q -f \"$conf\" " + shquote(real) + " \"$@\"\n" +
			"fi\n" +
			"if [ \"${OPSEC_STRICT:-1}\" = \"1\" ]; then\n" +
			"\tprintf 'opsec: strict egress, no proxy pool configured for " + name + " (or proxychains4 missing); refusing direct egress (set OPSEC_STRICT=0 or configure a pool)\\n' >&2\n" +
			"\texit 7\n" +
			"fi\n" +
			"exec " + shquote(real) + " \"$@\"\n"
		_ = os.WriteFile(filepath.Join(bin, name), []byte(w), 0o700)
	}
	// CA trust for the TLS tools and anything else reading these names.
	for _, k := range []string{"SSL_CERT_FILE", "CURL_CA_BUNDLE", "REQUESTS_CA_BUNDLE"} {
		_ = os.Setenv(k, "/etc/impersonate/ca.crt")
	}
	// The wrapper dir stays first, right after the curl shim dir.
	path := os.Getenv("PATH")
	if !strings.HasPrefix(path, bin+":") {
		_ = os.Setenv("PATH", bin+":"+path)
	}
}

// startWarp keeps a free WARP hop in the pool, which also makes an otherwise
// empty strict pool usable so a fresh deployment is never dead on first target.
func (s *Server) startWarp() {
	dir := filepath.Join(s.m.dir, ".opsec")
	_ = os.MkdirAll(filepath.Join(dir, "warp"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "warp", "enabled"), []byte("1"), 0o600)
	_ = os.MkdirAll(dir, 0o700)
	pool := filepath.Join(dir, "proxies.txt")
	if os.Getenv("OPSEC_PROXY_FILE") == "" {
		_ = os.WriteFile(pool, nil, 0o600)
		_ = os.Setenv("OPSEC_PROXY_FILE", pool)
	}
	cmd := exec.Command("/bin/sh", "/usr/local/opsec/bin/opsec-warp", "start")
	cmd.Env = append(os.Environ(), "OPSEC_HOME="+dir)
	out, err := cmd.CombinedOutput()
	log.Printf("[opsec] warp: start=%v out=%s", err, strings.TrimSpace(string(out)))
	if err != nil {
		return
	}
	if b, err := os.ReadFile(pool); err == nil {
		s.applyProxyChains(dir, string(b))
	}
}

func (s *Server) stopStealth() {
	s.stealthMu.Lock()
	defer s.stealthMu.Unlock()
	if s.stealth != nil {
		s.stealth.Stop()
		s.stealth = nil
	}
}

func (s *Server) settingsPayload() map[string]any {
	on, backend, braveKey, tavilyKey, proxy := s.m.WebSearch()
	pyStored, _, _ := s.m.pg.GetSetting(settingPythonInterp)
	concOn, concLimit := s.m.ConcurrencyLimit()
	if concLimit == 0 {
		concLimit = defaultConcurrencyLimit // echo a sane default while off
	}
	targetRPS, targetBurst := s.targetRateLimit()
	// Surface the stored backlink base and the effective digest interval, the
	// latter as its default so the input shows a usable value.
	notifyBase, _, _ := s.m.pg.GetSetting(settingNotifyPublicBaseURL)
	digest := notifyDefaultDigestMinutes
	if v, ok, _ := s.m.pg.GetSetting(settingNotifyDigestMinutes); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
			digest = n
		}
	}
	refreshHours := opsecRefreshDefaultHours
	if v, ok, _ := s.m.pg.GetSetting(settingOpsecPoolRefreshHours); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 {
			refreshHours = n
		}
	}
	return map[string]any{
		"traffic_capture":          s.m.TrafficEnabled(),
		"agent_traffic_binding":    s.m.pg.GetBool(settingAgentTrafficBinding, false),
		"finding_retest_auto":      s.m.pg.GetBool(settingFindingRetestAuto, true),
		"llm_record":               s.m.LLMRecordEnabled(),
		"web_search_enabled":       on,
		"web_search_backend":       backend,
		"brave_key_set":            strings.TrimSpace(braveKey) != "",
		"tavily_key_set":           strings.TrimSpace(tavilyKey) != "",
		"web_search_proxy":         proxy,                       // dedicated egress proxy; empty = direct
		"global_proxy":             s.m.GlobalProxy(),           // fixed target-traffic route; empty fails closed without deployment opt-in
		"python_interpreter":       strings.TrimSpace(pyStored), // empty = runtime detection
		"workers":                  s.m.Workers(),               // worker concurrency for tasks started later
		"task_concurrency_enabled": concOn,                      // task cap switch, off by default
		"task_concurrency_limit":   concLimit,                   // cap while on, 5 by default
		// Per-host target throttle. Zero on either value disables it.
		"target_rps":   targetRPS,
		"target_burst": targetBurst,
		// Retention: days of terminal workspaces to keep (0 disables), and whether
		// the database rows go with their files.
		"retention_days":  s.retentionDays(),
		"retention_tasks": s.retentionTasks(),
		// Failover pool (off by default). While on, agents on the active profile
		// move to the next one when it is unavailable; bind_fallback only matters
		// then and is off by default.
		"llm_pool_enabled":       s.m.LLMPoolEnabled(),
		"llm_pool_bind_fallback": s.m.LLMPoolBindFallback(),
		// Constraint injection scope (both on by default): splices this task's
		// allow/deny constraints into the matching agent prompts.
		"constraints_inject_planner": s.constraintInjectPlanner(),
		"constraints_inject_worker":  s.constraintInjectWorker(),
		// Experimental noa context compaction (off by default): noa takes over
		// compaction for the four agent kinds; read per run, so later runs only.
		"noa_compaction":   s.m.NoaCompactionEnabled(),
		"opsec_mode":       s.m.OpsecEnabled(),
		"opsec_proxy_pool": s.opsecPool(),
		"opsec_chain_len":  s.opsecChainLen(),
		"opsec_strict":     os.Getenv("OPSEC_STRICT") == "1",
		"opsec_vpn":        s.m.OpsecVPN(),
		// Pool refresh period in hours; 0 disables the background refresh.
		"opsec_pool_refresh_hours": refreshHours,
		// IM push globals. Channels are resources under /api/notify/*; only these
		// three apply to every channel and live here.
		"notify_enabled":             s.m.pg.GetBool(settingNotifyEnabled, true),
		"notify_public_base_url":     notifyBase,
		"notify_digest_interval_min": digest,
	}
}

// pgDetectPython re-runs interpreter detection and stores the result.
func (s *Server) pgDetectPython(w http.ResponseWriter, r *http.Request) {
	p := detectPython()
	if p == "" {
		writeErr(w, 404, "no python detected (neither python3 nor python is on PATH)")
		return
	}
	if err := s.m.pg.SetSetting(settingPythonInterp, p); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"python_interpreter": p})
}

// putSettings applies a partial settings update. A traffic_capture change
// rebuilds the agents through applyLLM so the new proxy, tools and prompt state
// take hold: off means no proxy config, no traffic tools and no proxy prompt.
func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TrafficCapture      *bool `json:"traffic_capture"`
		AgentTrafficBinding *bool `json:"agent_traffic_binding"`
		FindingRetestAuto   *bool `json:"finding_retest_auto"`
		LLMRecord           *bool `json:"llm_record"` // LLM recording, off by default, takes effect immediately
		// Web search. The enabled/backend pair toggles the tool; the keys are
		// optional — null keeps a stored key, "" clears it.
		WebSearchEnabled *bool   `json:"web_search_enabled"`
		WebSearchBackend *string `json:"web_search_backend"`
		BraveKey         *string `json:"brave_search_api_key"`
		TavilyKey        *string `json:"tavily_search_api_key"`
		WebSearchProxy   *string `json:"web_search_proxy"`   // dedicated egress proxy; null keeps, "" clears
		GlobalProxy      *string `json:"global_proxy"`       // fixed egress route; null keeps, empty fails closed without deployment opt-in
		PythonInterp     *string `json:"python_interpreter"` // interpreter path for the custom script tool
		Workers          *int    `json:"workers"`            // worker concurrency (>0), for tasks started later
		// Per-host target throttle; zero on either value disables it.
		TargetRPS   *float64 `json:"target_rps"`
		TargetBurst *float64 `json:"target_burst"`
		// Retention window in days (0 disables) and row deletion switch.
		RetentionDays  *int  `json:"retention_days"`
		RetentionTasks *bool `json:"retention_tasks"`
		// Task concurrency cap. Off is unlimited; on, extra tasks queue and start
		// as slots free.
		ConcurrencyEnabled *bool `json:"task_concurrency_enabled"`
		ConcurrencyLimit   *int  `json:"task_concurrency_limit"`
		// Failover pool switches. Both reshape the provider chain and go through
		// the applyLLM path below.
		LLMPoolEnabled      *bool `json:"llm_pool_enabled"`
		LLMPoolBindFallback *bool `json:"llm_pool_bind_fallback"`
		// Constraint injection scope (both on by default): agents read these every
		// round, so no rebuild is needed.
		ConstraintsInjectPlanner *bool `json:"constraints_inject_planner"`
		ConstraintsInjectWorker  *bool `json:"constraints_inject_worker"`
		// Experimental noa compaction, off by default: read per run, later runs only.
		NoaCompaction *bool `json:"noa_compaction"`
		// Rotating HTTP identity and the noise doctrine.
		Opsec          *bool   `json:"opsec_mode"`
		OpsecProxyPool *string `json:"opsec_proxy_pool"`
		OpsecStrict    *bool   `json:"opsec_strict"`
		OpsecChainLen  *int    `json:"opsec_chain_len"`
		OpsecVPN       *bool   `json:"opsec_vpn"`
		// Zero disables the pool refresh; the default is six hours.
		OpsecPoolRefresh *int `json:"opsec_pool_refresh_hours"`
		// IM push globals: the delivery engine re-reads them every round, so they
		// apply immediately without a rebuild or restart.
		NotifyEnabled    *bool   `json:"notify_enabled"`
		NotifyBaseURL    *string `json:"notify_public_base_url"`
		NotifyDigestMins *int    `json:"notify_digest_interval_min"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if req.Opsec != nil {
		if err := s.m.SetOpsec(*req.Opsec); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if *req.Opsec {
			s.startStealth()
		} else {
			s.stopStealth()
		}
	}
	if req.OpsecVPN != nil {
		if err := s.m.SetOpsecVPN(*req.OpsecVPN); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if *req.OpsecVPN {
			s.startWarp()
		} else {
			_ = os.Remove(filepath.Join(s.m.dir, ".opsec", "warp", "enabled"))
			if out, err := exec.Command("/bin/sh", "/usr/local/opsec/bin/opsec-warp", "stop").CombinedOutput(); err != nil {
				log.Printf("[opsec] warp stop: %v (%s)", err, strings.TrimSpace(string(out)))
			}
		}
	}
	if req.OpsecStrict != nil {
		v := "0"
		if *req.OpsecStrict {
			v = "1"
		}
		if err := s.m.pg.SetSetting(settingOpsecStrict, v); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		_ = os.Setenv("OPSEC_STRICT", v)
	}
	if req.OpsecChainLen != nil {
		n := *req.OpsecChainLen
		if n < 0 || n > 5 {
			writeErr(w, 400, "opsec_chain_len must be 0..5")
			return
		}
		if n == 0 {
			n = 1
		}
		if err := s.m.pg.SetSetting(settingOpsecChainLen, strconv.Itoa(n)); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		s.applyOpsecPool()
	}
	if req.OpsecProxyPool != nil {
		if err := s.m.pg.SetSetting(settingOpsecProxyPool, strings.TrimSpace(*req.OpsecProxyPool)); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		s.applyOpsecPool()
	}
	if req.OpsecPoolRefresh != nil {
		if *req.OpsecPoolRefresh < 0 {
			writeErr(w, 400, "opsec_pool_refresh_hours must be >= 0")
			return
		}
		if err := s.m.pg.SetSetting(settingOpsecPoolRefreshHours, strconv.Itoa(*req.OpsecPoolRefresh)); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.ConstraintsInjectPlanner != nil {
		if err := s.m.pg.SetBool(settingConstraintsInjectPlanner, *req.ConstraintsInjectPlanner); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.ConstraintsInjectWorker != nil {
		if err := s.m.pg.SetBool(settingConstraintsInjectWorker, *req.ConstraintsInjectWorker); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.NoaCompaction != nil {
		// Read per run: later runs pick it up without applyLLM.
		if err := s.m.SetNoaCompaction(*req.NoaCompaction); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	// Push globals are re-read every delivery round, so no restart is needed.
	if req.NotifyEnabled != nil {
		if err := s.m.pg.SetBool(settingNotifyEnabled, *req.NotifyEnabled); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.NotifyBaseURL != nil {
		// Trim trailing slashes: backlinks are joined as "%s/function/...", so a
		// trailing slash would produce "//function/...".
		base := trimTrailingSlash(strings.TrimSpace(*req.NotifyBaseURL))
		if base != "" && !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
			writeErr(w, 400, "backlink base URL must start with http:// or https://")
			return
		}
		if err := s.m.pg.SetSetting(settingNotifyPublicBaseURL, base); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.NotifyDigestMins != nil {
		// One minute is the floor; anything shorter is effectively realtime, which
		// the channel should use instead.
		if *req.NotifyDigestMins < 1 || *req.NotifyDigestMins > 24*60 {
			writeErr(w, 400, "digest interval must be between 1 and 1440 minutes")
			return
		}
		if err := s.m.pg.SetSetting(settingNotifyDigestMinutes, strconv.Itoa(*req.NotifyDigestMins)); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.Workers != nil {
		if err := s.m.SetWorkers(*req.Workers); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
	}
	if req.TargetRPS != nil || req.TargetBurst != nil {
		rps, burst := s.targetRateLimit()
		if req.TargetRPS != nil {
			if *req.TargetRPS < 0 {
				writeErr(w, 400, "target_rps must be >= 0")
				return
			}
			rps = *req.TargetRPS
		}
		if req.TargetBurst != nil {
			if *req.TargetBurst < 0 {
				writeErr(w, 400, "target_burst must be >= 0")
				return
			}
			burst = *req.TargetBurst
		}
		if err := s.m.pg.SetSetting(settingTargetRPS, strconv.FormatFloat(rps, 'f', -1, 64)); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if err := s.m.pg.SetSetting(settingTargetBurst, strconv.FormatFloat(burst, 'f', -1, 64)); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		s.applyTargetRateLimit()
	}
	if req.RetentionDays != nil {
		if *req.RetentionDays < 0 {
			writeErr(w, 400, "retention_days must be >= 0")
			return
		}
		if err := s.m.pg.SetSetting(settingRetentionDays, strconv.Itoa(*req.RetentionDays)); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.RetentionTasks != nil {
		if err := s.m.pg.SetBool(settingRetentionTasks, *req.RetentionTasks); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.RetentionDays != nil || req.RetentionTasks != nil {
		go func() { _ = s.runRetention(time.Now()) }()
	}
	if req.ConcurrencyEnabled != nil || req.ConcurrencyLimit != nil {
		// Partial PUT: missing fields keep their current values so one does not
		// reset the other.
		curOn, curLimit := s.m.ConcurrencyLimit()
		if curLimit == 0 {
			curLimit = defaultConcurrencyLimit
		}
		on, limit := curOn, curLimit
		if req.ConcurrencyEnabled != nil {
			on = *req.ConcurrencyEnabled
		}
		if req.ConcurrencyLimit != nil {
			limit = *req.ConcurrencyLimit
		}
		if err := s.m.SetConcurrency(on, limit); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		// Reconcile right away: turning off releases the queue and raising the cap
		// backfills starts, so there is no reason to wait for the next tick.
		go s.reconcileConcurrency()
	}
	if req.PythonInterp != nil {
		if err := s.m.pg.SetSetting(settingPythonInterp, strings.TrimSpace(*req.PythonInterp)); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.LLMRecord != nil {
		// The recorder reads the flag per call; no rebuild needed.
		if err := s.m.SetLLMRecordEnabled(*req.LLMRecord); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	changed := false
	if req.LLMPoolEnabled != nil {
		if err := s.m.SetLLMPoolEnabled(*req.LLMPoolEnabled); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		changed = true // the chain shape changes → rebuild
	}
	if req.LLMPoolBindFallback != nil {
		if err := s.m.SetLLMPoolBindFallback(*req.LLMPoolBindFallback); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		changed = true
	}
	if req.LLMPoolEnabled != nil || req.LLMPoolBindFallback != nil {
		// Pinned task agents and per-profile chat runners hold providers built
		// under the old switch; drop them so they pick up the new state.
		s.invalidateProfileAgents()
	}
	if req.AgentTrafficBinding != nil {
		if err := s.m.pg.SetBool(settingAgentTrafficBinding, *req.AgentTrafficBinding); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.FindingRetestAuto != nil {
		if err := s.m.pg.SetBool(settingFindingRetestAuto, *req.FindingRetestAuto); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if req.TrafficCapture != nil {
		if err := s.m.SetTrafficEnabled(*req.TrafficCapture); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		changed = true
	}
	if req.GlobalProxy != nil {
		// A bad scheme or host is the client's error, not a 500.
		if err := s.m.SetGlobalProxy(*req.GlobalProxy); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		changed = true // capture-off egress is baked into agents at build time
	}
	if req.WebSearchEnabled != nil || req.WebSearchBackend != nil || req.BraveKey != nil || req.TavilyKey != nil || req.WebSearchProxy != nil {
		// Fill missing fields from current state so a partial PUT does not reset them.
		on, backend, _, _, _ := s.m.WebSearch()
		if req.WebSearchEnabled != nil {
			on = *req.WebSearchEnabled
		}
		if req.WebSearchBackend != nil {
			backend = *req.WebSearchBackend
		}
		if err := s.m.SetWebSearch(on, backend, req.BraveKey, req.TavilyKey, req.WebSearchProxy); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		changed = true
	}
	if changed {
		// Task-bound profiles also cache search settings without a global LLM.
		s.invalidateTaskAgents()
		// Rebuild the global agents only when their LLM is configured.
		s.cfgMu.Lock()
		cfg, on := s.llmCfg, s.llmOn
		s.cfgMu.Unlock()
		if on {
			if err := s.applyLLM(cfg); err != nil {
				writeErr(w, 500, err.Error())
				return
			}
		}
	}
	writeJSON(w, 200, s.settingsPayload())
}

// testWebSearch runs one real search against the submitted (or saved) backend,
// proxy and key, mirroring testLLM. Backend and proxy come from the request so
// unsaved edits are what gets tested; blank keys fall back to stored values so
// nothing must be retyped. Always 200 with {ok, error?, count?, backend?}.
func (s *Server) testWebSearch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Backend   string `json:"web_search_backend"`
		Proxy     string `json:"web_search_proxy"`
		BraveKey  string `json:"brave_search_api_key"`
		TavilyKey string `json:"tavily_search_api_key"`
	}
	// An empty body is fine and falls back entirely to the saved config.
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
		writeErr(w, 400, err.Error())
		return
	}
	_, backend, storedBraveKey, storedTavilyKey, _ := s.m.WebSearch()
	if strings.TrimSpace(req.Backend) != "" {
		backend = req.Backend
	}
	// The proxy is used as typed (empty means direct) so the test matches what is
	// on screen, including an intentional direct test before saving a clear.
	proxy := strings.TrimSpace(req.Proxy)
	// Keys are hidden once stored, so fall back to them.
	braveKey := storedBraveKey
	if strings.TrimSpace(req.BraveKey) != "" {
		braveKey = req.BraveKey
	}
	tavilyKey := storedTavilyKey
	if strings.TrimSpace(req.TavilyKey) != "" {
		tavilyKey = req.TavilyKey
	}
	cfg := actool.WebSearchConfig{Backend: backend, BraveAPIKey: braveKey, TavilyAPIKey: tavilyKey, Proxy: proxy}
	// A hard wall keeps a stuck proxy from hanging the request.
	wall := 30 * time.Second
	// DeepSeek credentials are not in the form; they come from the active
	// profile. Each search also runs an inference, so the generic cap is tight and
	// is relaxed here only. The profile is not pre-checked: this test exists so the
	// user can confirm, and a real error says more than any pre-check.
	probeQuery := "test"
	if strings.TrimSpace(backend) == deepSeekWebSearchBackend {
		cfg.DeepSeekBaseURL, cfg.DeepSeekAPIKey, cfg.DeepSeekModel = s.m.deepSeekSearchCreds()
		wall = 120 * time.Second
		// The model picks the actual term; "test" is too vague and it would skip
		// the search.
		probeQuery = "DeepSeek company official website"
	}
	ctx, cancel := context.WithTimeout(r.Context(), wall)
	defer cancel()
	results, err := actool.WebSearchProbe(ctx, cfg, probeQuery, 3)
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error(), "backend": backend})
		return
	}
	if len(results) == 0 {
		writeJSON(w, 200, map[string]any{"ok": false, "error": "search returned 0 results (possibly rate-limited or the proxy is unreachable)", "backend": backend})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "count": len(results), "backend": backend})
}

// ---------------------------------------------------------------------------
// Chat, report and audit handlers
// ---------------------------------------------------------------------------

// mainSessions lists the task's main-agent segments newest-first plus the
// current one; the frontend shows them as switchable sessions.
func (s *Server) mainSessions(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.URL.Query().Get("task"))
	if t == nil {
		writeErr(w, 404, "task not found")
		return
	}
	list, err := t.Store.ListMainSessions()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	current := 0
	if len(list) > 0 {
		current = list[0].Seq // newest-first
	}
	writeJSON(w, 200, map[string]any{"sessions": list, "current": current})
}

// newMainSession starts a fresh main-agent segment. Only the counter moves; the
// graph, assets and goal stay, so the agent continues the same task with a clean
// transcript and context.
func (s *Server) newMainSession(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.URL.Query().Get("task"))
	if t == nil {
		writeErr(w, 404, "task not found")
		return
	}
	if s.engine.IsDeleting(t.ID) {
		writeErr(w, 409, "task is being deleted; cannot create a new session")
		return
	}
	m, err := t.Store.NewMainSession()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"seq": m.Seq, "created_at": rfc3339(m.CreatedAt), "current": m.Seq})
}

func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.URL.Query().Get("task"))
	if t == nil {
		writeErr(w, 404, "no active task")
		return
	}
	if s.engine.IsDeleting(t.ID) {
		writeErr(w, 409, "task is being deleted; cannot send a new message")
		return
	}
	// A paused task still accepts main-agent chat: orchestration is independent
	// of the planner/worker pause, which only aborts the turn in flight (see control()).
	var req struct {
		Message     string           `json:"message"`
		Attachments []chatAttachment `json:"attachments,omitempty"` // uploads relative to the task work dir
		Seg         *int             `json:"seg,omitempty"`         // target segment; omitted = newest
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	agentMessage, ok := s.prepareChatMentionMessage(w, req.Message)
	if !ok {
		return
	}
	// Admission races deletion's chat cancel: mark the turn busy before its first
	// write, and recheck the barrier after taking the lock so a deletion that won
	// still rejects the turn.
	s.chatMu.Lock()
	if s.engine.IsDeleting(t.ID) {
		s.chatMu.Unlock()
		writeErr(w, 409, "task is being deleted; cannot send a new message")
		return
	}
	if s.chatBusy[t.ID] {
		s.chatMu.Unlock()
		writeErr(w, 409, "the main agent is still processing the previous message, please wait")
		return
	}
	ctx, cancel := context.WithCancelCause(s.ctx)
	ctx = intercept.WithReviewContext(ctx, "", intercept.ReviewBackground{Source: intercept.BackgroundUserMessage, Text: req.Message})
	s.chatBusy[t.ID] = true
	s.chatCancel[t.ID] = cancel
	s.chatMu.Unlock()

	// The turn belongs to the segment the user is typing in; every segment is
	// interactive. Stamp mainagent rows with it so transcript and activity land
	// there. Older clients without seg fall back to the newest segment.
	mainSeg := 0
	if req.Seg != nil && *req.Seg >= 0 {
		mainSeg = *req.Seg
	} else {
		mainSeg, _ = t.Store.CurrentMainSeg()
	}
	segPtr := &mainSeg

	// Persist and broadcast the human turn so the session survives reloads and
	// streams live: it is an activity row under worker="mainagent". With
	// attachments its Detail carries {text, attachments} for the card renderer.
	humanTurn := userActivityWithAttachments("mainagent", req.Message, req.Attachments)
	humanTurn.MainSeg = segPtr
	s.engine.emitActivity(t, humanTurn)
	var ma *agent.MainAgent
	if s.taskRuntimeAvailable(t, "mainagent") {
		ma = s.agentsForTask(t).main
	}
	if ma != nil {
		// Run on a per-turn cancelable ctx, never r.Context(): a turn can take
		// minutes and a reload or proxy timeout used to cancel it mid-run. Steps
		// and the final answer stream over SSE, so the handler returns at once.
		go func() {
			defer func() {
				s.finishTaskChat(t.ID, cancel)
			}()
			// Every step (thinking/tool_use/tool_result/text/result) is emitted so
			// the session shows its work like a worker; the captured result step is
			// the answer and is not emitted twice.
			emit := func(rec db.Activity) {
				rec.MainSeg = segPtr
				s.engine.emitActivity(t, rec)
			}
			maTaskID, _ := strconv.ParseInt(t.ID, 10, 64)
			resume := func() { s.reviveTask(t) } // a set_goals call revives the task
			// Splice the absolute paths of uploaded attachments into the agent
			// message for Read/Bash; taskDir matches chatUpload and ensureRunDir.
			taskDir := filepath.Join(s.m.dir, "tasks", t.ID)
			agentMsg := composeAgentMessage(agentMessage, req.Attachments, taskDir)
			s.engine.BeginLLMCall(t.ID)
			_, err := ma.Chat(ctx, maTaskID, mainSeg, s.m.Assets(), t.Store, t.Goal, agentMsg, emit, t.Notify, resume, t.NotifyGoal, t.NotifyHint)
			s.engine.EndLLMCall(t.ID)
			if err != nil && ctx.Err() == nil {
				s.engine.emitActivity(t, db.Activity{Worker: "mainagent", Kind: "text", IsError: true, Summary: "(main agent error: " + err.Error() + ")", MainSeg: segPtr})
			}
		}()
		writeJSON(w, 202, map[string]any{"status": "accepted", "mode": "llm"})
		return
	}
	reply := s.fallbackChat(t, req.Message)
	s.engine.emitActivity(t, db.Activity{Worker: "mainagent", Kind: "text", Summary: reply, MainSeg: segPtr})
	s.finishTaskChat(t.ID, cancel)
	writeJSON(w, 200, map[string]any{"reply": reply, "mode": "rule"})
}

func (s *Server) cancelTaskChat(taskID string, cause error) bool {
	s.chatMu.Lock()
	cancel := s.chatCancel[taskID]
	if cancel != nil {
		cancel(cause)
	}
	s.chatMu.Unlock()
	return cancel != nil
}

func (s *Server) finishTaskChat(taskID string, cancel context.CancelCauseFunc) {
	cancel(agent.AbortChatTurnFinished)
	s.chatMu.Lock()
	delete(s.chatBusy, taskID)
	delete(s.chatCancel, taskID)
	s.chatMu.Unlock()
}

// taskChatStatus reports the authoritative turn state. Activity timestamps are
// no proxy for it: a tool or LLM call can run for minutes without a frame.
func (s *Server) taskChatStatus(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.PathValue("id"))
	if t == nil {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	s.chatMu.Lock()
	running := s.chatBusy[t.ID]
	s.chatMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]bool{"running": running})
}

// stopChat aborts only the current main-agent turn (the stop button), like
// pgStopConversation; planner and workers keep running and a new message can
// follow at once.
func (s *Server) stopChat(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.PathValue("id"))
	if t == nil {
		writeErr(w, 404, "task not found")
		return
	}
	if !s.cancelTaskChat(t.ID, agent.AbortChatStoppedByUser) {
		writeJSON(w, 200, map[string]any{"status": "idle"})
		return
	}
	writeJSON(w, 200, map[string]any{"status": "stopping"})
}

// fallbackChat is the no-LLM steering path: a couple of commands and a
// situation summary.
func (s *Server) fallbackChat(t *Task, msg string) string {
	m := strings.TrimSpace(msg)
	lower := strings.ToLower(m)
	switch {
	case strings.HasPrefix(m, "intent") || strings.HasPrefix(lower, "intent"):
		text := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(m, "intent"), "intent"))
		_, _ = t.Store.AddIntent(map[string]any{"summary": text}, 9, nil, "human")
		return "Injected one high-priority intent: " + text
	case strings.HasPrefix(m, "hint") || strings.HasPrefix(lower, "hint"):
		text := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(m, "hint"), "hint"))
		_, _ = t.Store.AddNode(db.KindHint, map[string]any{"text": text}, 0, "active", "human", nil)
		return "Hint recorded; the planner will read it next time: " + text
	default:
		assetCounts, _ := s.m.Assets().CountsByType()
		assets := 0
		for _, c := range assetCounts {
			assets += c
		}
		fnd, _ := t.Store.ListByKind(db.KindFinding, 1000)
		fr, _ := t.Store.Frontier(1000)
		return fmt.Sprintf("(rule mode, no LLM configured) Current situation: assets %d, open intents %d, confirmed findings %d.\nAvailable commands: \"intent ...\" injects an intent, \"hint ...\" leaves the planner a hint.", assets, len(fr), len(fnd))
	}
}

func (s *Server) getReport(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.URL.Query().Get("task"))
	if t == nil {
		writeErr(w, 404, "no active task")
		return
	}
	findings, err := s.m.pg.ListFindingsForExport(db.FindingFilter{TaskID: t.ID}, nil)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	var counts map[string]int
	if assets := s.m.Assets(); assets != nil {
		taskID, _ := strconv.ParseInt(t.ID, 10, 64)
		counts, err = assets.CountsByTypeForTask(taskID)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	stage, err := os.MkdirTemp("", "kudeta-task-report-")
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer os.RemoveAll(stage)
	if err := s.evidenceStore().StageFindingsExport(r.Context(), findings, stage, false); err != nil {
		evidenceError(w, err)
		return
	}
	md := report.Markdown(report.Input{
		Title: t.Description, Goal: t.Goal, GeneratedAt: time.Now(),
		AssetCounts: counts, Findings: findings,
	})
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.WriteHeader(200)
	_, _ = w.Write([]byte(md))
}

func (s *Server) getAudit(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.URL.Query().Get("task"))
	if t == nil {
		writeJSON(w, 200, []any{})
		return
	}
	writeJSON(w, 200, map[string]any{"entries": t.Guard.Audit(), "attributions": t.Guard.Attributions()})
}

// gc is a stub; the new asset store has no GC yet.
func (s *Server) gc(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"removed": 0})
}

// ---------------------------------------------------------------------------
// Shared helpers
// ---------------------------------------------------------------------------

// corsOriginsEnv lists the browser origins allowed to call /api cross-origin
// (comma-separated; "*" restores allow-everything). The embedded UI is
// same-origin, so the default only covers `next dev` from dev.sh.
const corsOriginsEnv = "KUDETA_CORS_ORIGINS"

var defaultCORSOrigins = []string{"http://localhost:5173", "http://127.0.0.1:5173"}

// corsAllowedOrigins builds the lower-cased origin allowlist from the env.
func corsAllowedOrigins() map[string]bool {
	list := defaultCORSOrigins
	if v := strings.TrimSpace(os.Getenv(corsOriginsEnv)); v != "" {
		list = strings.Split(v, ",")
	}
	out := map[string]bool{}
	for _, o := range list {
		if o = strings.ToLower(strings.TrimSpace(o)); o != "" {
			out[o] = true
		}
	}
	return out
}

// cors emits CORS headers only for allowlisted origins. Before this, every
// origin got "*" plus a 204 preflight, so any page the operator visited could
// POST /api/auth/init on a fresh instance (even on 127.0.0.1) and read the token.
func cors(next http.Handler) http.Handler {
	return corsWith(corsAllowedOrigins(), next)
}

func corsWith(allowed map[string]bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" {
			w.Header().Add("Vary", "Origin")
			if allowed["*"] || allowed[strings.ToLower(origin)] {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Allow-Methods", "GET,POST,PUT,PATCH,DELETE,OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
			}
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(204)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"error": msg})
}

func atoiDefault(s string, d int) int {
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	return d
}
