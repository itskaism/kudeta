// SPDX-License-Identifier: AGPL-3.0-or-later
// Generic conversational agent behind the chat page.

package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/guard"
	"github.com/itskaism/kudeta/intercept"
)

// ChatAgent is the task-independent runner behind the chat page. It works for
// any agent key, built in or custom, and resumes multi-turn history from the
// transcript. It is a pure assistant: the base is the SDK DefaultTools plus the
// skills/MCPs visible to that key, with no pentest graph or task context (those
// belong to MainAgent).
type ChatAgent struct {
	prov           llm.Provider
	model          string
	workDir        string
	tx             *transcript.Store
	window         int
	proxyAddr      string
	proxyCACert    string
	webSearch      WebSearchOpts
	guard          *guard.Guard // optional; nil disables intercept hooks for chat
	todoDB         *db.DB       // optional; persists ChatAgent todos across turns
	nonStreamingFn func() bool  // resolver: non-streaming (Complete) path? (nil = streaming)
	noaEnabledFn   func() bool  // resolver: experimental noa compaction? (nil = off)
	maxTokensFn    func() int   // resolver: per-reply output cap (nil/0 = no cap)
}

func NewChatAgent(prov llm.Provider, model, workDir string, tx *transcript.Store, window int) *ChatAgent {
	return &ChatAgent{prov: prov, model: model, workDir: workDir, tx: tx, window: window}
}

// SetNonStreaming chooses the non-streaming model path per run.
func (c *ChatAgent) SetNonStreaming(fn func() bool) { c.nonStreamingFn = fn }

func (c *ChatAgent) nonStreaming() bool { return c.nonStreamingFn != nil && c.nonStreamingFn() }

// SetNoaEnabled chooses the experimental noa context compression per run.
func (c *ChatAgent) SetNoaEnabled(fn func() bool) { c.noaEnabledFn = fn }

// SetMaxTokens chooses the per-reply output cap per run; nil or 0 sends none.
func (c *ChatAgent) SetMaxTokens(fn func() int) { c.maxTokensFn = fn }

func (c *ChatAgent) maxTokens() int {
	if c.maxTokensFn == nil {
		return 0
	}
	return c.maxTokensFn()
}

// SetProxy points WebFetch and Bash at the recording proxy and the CA cert used
// to verify its re-signed HTTPS certificates. Empty addr means direct egress.
func (c *ChatAgent) SetProxy(addr, caCert string) { c.proxyAddr, c.proxyCACert = addr, caCert }

// SetWebSearch selects the web_search backend; the per-turn flag still gates it.
func (c *ChatAgent) SetWebSearch(o WebSearchOpts) { c.webSearch = o }

// SetGuard attaches a guard with user intercept rules. Call before Chat; repeat
// calls replace it.
func (c *ChatAgent) SetGuard(g *guard.Guard) { c.guard = g }

// SetDB attaches the database used to hydrate and persist conversation todos.
func (c *ChatAgent) SetDB(d *db.DB) { c.todoDB = d }

// chatWorkDirSpec appends the working-directory notice to every chat prompt.
// Same intent as artifactSpec, minus pentest-specific wording.
func chatWorkDirSpec(workDir string) string {
	return "\n\n**File output rules**: whenever you need to write a file, write it to the working directory " + workDir + " (this is the default CWD; relative paths land here, and you may also use this absolute path). Do not write to /tmp or other absolute paths."
}

// chatSystem renders the prompt body stored for agentKey. Custom keys have no
// in-code default, so DefaultAssistantPrompt is both seed and fallback.
func chatSystem(agentKey, dataDir, workDir string) string {
	body := renderSystem(agentKey, DefaultAssistantPrompt, chatVars{DataDir: dataDir, Now: nowStr()})
	if agentKey == "pentest" {
		body = appendSandboxNetworkGuidance(body)
	}
	if agentKey != "reporter" {
		body += chatWorkDirSpec(workDir)
	}
	if agentKey == db.FindingRetestAgentKey {
		return body + antiSlopCompactTail() + langDirective()
	}
	return body + antiSlopDirective() + langDirective()
}

// chatVars holds the runtime variables a custom prompt may reference. Any other
// {{.X}} makes rendering fail and the default prompt is used instead.
type chatVars struct{ DataDir, Now string }

// Chat runs one conversational turn for agentKey, resuming history keyed by
// sessionID. maxTurns is this turn's step budget (0 = unlimited). maxDuration is
// its wall-clock budget (0 = unlimited); each call starts the clock afresh.
// webSearch gates search for this agent even when a backend is configured. emit
// receives every step tagged with agentKey.
func (c *ChatAgent) Chat(ctx context.Context, agentKey, sessionID, message string, maxTurns int, maxDuration time.Duration, webSearch bool, emit func(db.Activity)) (string, error) {
	ws := c.webSearch
	if !webSearch {
		ws.Enabled = false
	}

	// One directory per conversation, mirroring workers' per-intent dirs.
	sessionWorkDir := filepath.Join(c.workDir, "sessions", sessionID)
	_ = os.MkdirAll(sessionWorkDir, 0o755)
	ctx = intercept.WithReviewWorkingDirectory(ctx, sessionWorkDir)

	var base []actool.CoreTool
	useTodos := true
	switch agentKey {
	case "reporter":
		// Reporter writes reports strictly from stored graph/trace/traffic tools.
		ws.Enabled = false
		useTodos = false
	case db.FindingRetestAgentKey:
		// Retester verifies one finding with minimal execution/read tools.
		base = defaultToolsExcept("Write", "Edit", "MultiEdit", "Glob", "Grep", "LS", "sleep")
		ws.Enabled = false
		useTodos = false
	case "auto":
		base = defaultToolsExcept("MultiEdit", "sleep")
	default:
		base = actool.DefaultTools()
	}
	ctx = WithRunInfo(ctx, RunInfo{SessionID: sessionID, AgentKey: agentKey})
	ctx, prov := applyRoleEffort(ctx, c.prov, agentKey, "")
	base = appendWebSearch(base, ws)
	tools, def, cleanup := AugmentTools(ctx, agentKey, base)
	defer cleanup()
	if agentKey == "auto" && RunInfoFrom(ctx).TaskID <= 0 {
		// report_finding requires an active task exploration graph and always
		// errors in task-less auto chat; drop it even when legacy DB bindings carry it.
		tools = dropToolsByName(tools, "report_finding")
		def.Deferred, def.GlobalNames = restrictDeferredInfo(tools, def.Deferred, def.GlobalNames)
	}

	system, boundary := deferredSystem(chatSystem(agentKey, c.workDir, sessionWorkDir), def)
	maxTokens := c.maxTokens()
	if agentKey == db.FindingRetestAgentKey {
		maxTurns = clampChildTurns(maxTurns, 0)
		maxTokens = clampChildTokens(maxTokens)
		if maxDuration <= 0 || maxDuration > 20*time.Minute {
			maxDuration = 20 * time.Minute
		}
	}
	var todos *actool.TodoStore
	if useTodos {
		todos = actool.NewTodoStore()
		if c.todoDB != nil && strings.TrimSpace(sessionID) != "" {
			todoKey := "chat:" + strings.TrimSpace(sessionID)
			hadInitialTodos := false
			if saved, tErr := c.todoDB.LoadAgentTodos(todoKey); tErr == nil && len(saved) > 0 {
				hydrateTodoStore(todos, saved)
				hadInitialTodos = true
			}
			defer persistDBAgentTodos(c.todoDB, todoKey, todos, hadInitialTodos)
		}
	}
	opts := agentcore.Options{
		Provider:        prov,
		SystemPrompt:    system,
		DynamicBoundary: boundary,
		Tools:           tools,
		DeferredTools:   def.Deferred,
		UnlockSet:       def.Unlock,
		PermissionMode:  permission.ModeBypass,
		BashEnv:         proxyEnv(c.proxyAddr, c.proxyCACert),
		WorkingDir:      sessionWorkDir,
		MaxTurns:        maxTurns,
		MaxDuration:     maxDuration,
		Compaction:      compactionConfig(c.window, maxTokens),
		Todos:           todos,
		ToolOutputDir:   filepath.Join(sessionWorkDir, "cmd-output"),
		Settlement:      wrapupSettlement(agentKey, nil),
		NonStreaming:    c.nonStreaming(),
		MaxTokens:       maxTokens,
	}
	if c.guard != nil {
		opts.Hooks = c.guard.Hooks()
	}
	if c.tx != nil {
		opts.Transcript = c.tx
		opts.SessionID = sessionID
	}
	enableNoa(&opts, c.noaEnabledFn, c.workDir, "chat-"+sessionID, noaWarn("chat-"+sessionID))
	ctx = attachSideCapture(ctx, &opts)
	s := agentcore.NewSession(sealedSessionOptions(opts))
	defer s.Close()
	// Each turn opens a fresh session; replay the transcript so prior messages are
	// in context. A first turn simply loads nothing.
	if c.tx != nil {
		_ = s.Resume(sessionID)
	}
	// Re-unlock skill-gated MCPs revealed earlier so they remain callable.
	seedUnlockFromHistory(s.Messages(), def.UnlockSkill)
	text, _, err := captureRunSession(ctx, s, message, func(r db.Activity) {
		if emit != nil {
			r.Worker = agentKey
			emit(r)
		}
	})
	return text, err
}

func dropToolsByName(tools []actool.CoreTool, names ...string) []actool.CoreTool {
	if len(tools) == 0 || len(names) == 0 {
		return tools
	}
	drop := make(map[string]bool, len(names))
	for _, name := range names {
		drop[name] = true
	}
	out := make([]actool.CoreTool, 0, len(tools))
	for _, tool := range tools {
		if drop[tool.Name()] {
			continue
		}
		out = append(out, tool)
	}
	return out
}
