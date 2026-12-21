// SPDX-License-Identifier: AGPL-3.0-or-later

// Package intercept evaluates user-configurable tool-call interception rules
// and the optional LLM fallback judge behind the guard's pre-tool hook.
//
// Rules are loaded from the database, cached as literal patterns or compiled
// regexes, and evaluated highest-priority first. A match yields allow, deny or
// ask; ask inserts a pending row and parks the caller until a human decides,
// the rule times out, or the work is cancelled. The judge runs only on calls no
// rule matched.
package intercept

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itskaism/kudeta/db"
)

// User-facing review and decision messages.
const (
	msgReviewContextIncomplete = "review context is incomplete, so a human needs to check: "
	msgModelApprovalFailed     = "model approval failed, so the failure policy applies: "
	msgModelOutputUnparsable   = "the model output could not be parsed, so the failure policy applies"
	msgToolApprovalRequestFmt  = "tool %s requests approval (#%d)"
	reasonWorkCanceled         = "the work was cancelled"
	reasonWorkCanceledPreExec  = "the work was cancelled before execution"
	reasonApprovalTimeout      = "approval timed out, so the timeout policy applies"
	reasonManualDeny           = "a human denied execution"
	reasonManualAllow          = "a human allowed execution"
)

// ctxKey is unexported so context keys cannot collide with other packages.
type ctxKey int

// ConvIDKey carries the active conversation id so ask rows are associated with
// the right conversation.
const ConvIDKey ctxKey = 0

// WithConvID returns a child context carrying convID.
func WithConvID(ctx context.Context, convID int64) context.Context {
	return context.WithValue(ctx, ConvIDKey, convID)
}

// ConvIDFromContext extracts the conversation id (0 when absent).
func ConvIDFromContext(ctx context.Context) int64 {
	v, _ := ctx.Value(ConvIDKey).(int64)
	return v
}

// taskCtxKey is a separate key type for task context values.
type taskCtxKey int

const (
	taskInfoCtxKey taskCtxKey = 1
	taskEmitCtxKey taskCtxKey = 2
)

type taskCtxInfo struct{ taskID, agentName string }

// WithTaskContext injects task metadata and an activity emitter, so ask rows
// carry the task and the request appears inline in the task transcript.
func WithTaskContext(ctx context.Context, taskID, agentName string, emit func(db.Activity)) context.Context {
	ctx = context.WithValue(ctx, taskInfoCtxKey, taskCtxInfo{taskID, agentName})
	if emit != nil {
		ctx = context.WithValue(ctx, taskEmitCtxKey, emit)
	}
	return ctx
}

func taskInfoFromCtx(ctx context.Context) (taskID, agentName string) {
	if v, ok := ctx.Value(taskInfoCtxKey).(taskCtxInfo); ok {
		return v.taskID, v.agentName
	}
	return "", ""
}

func taskEmitFromCtx(ctx context.Context) func(db.Activity) {
	f, _ := ctx.Value(taskEmitCtxKey).(func(db.Activity))
	return f
}

// TaskIDFromContext returns the numeric task id, reporting false outside a
// task (chat, side questions, tests).
func TaskIDFromContext(ctx context.Context) (int64, bool) {
	raw, _ := taskInfoFromCtx(ctx)
	id, err := strconv.ParseInt(raw, 10, 64)
	return id, err == nil && id > 0
}

// compiledRule is an intercept rule with its regex pre-compiled. The regex is
// nil for literal rules and for invalid patterns.
type compiledRule struct {
	db.InterceptRule
	re *regexp.Regexp
}

// pendingManager maps pending ids to the channel their waiter blocks on.
type pendingManager struct {
	mu sync.Mutex
	ch map[int64]chan bool
}

func newPendingManager() *pendingManager { return &pendingManager{ch: map[int64]chan bool{}} }

func (p *pendingManager) add(id int64) chan bool {
	ch := make(chan bool, 1)
	p.mu.Lock()
	p.ch[id] = ch
	p.mu.Unlock()
	return ch
}

func (p *pendingManager) resolve(id int64, allowed bool) {
	p.mu.Lock()
	ch, ok := p.ch[id]
	delete(p.ch, id)
	p.mu.Unlock()
	if ok {
		ch <- allowed
	}
}

func (p *pendingManager) remove(id int64) {
	p.mu.Lock()
	delete(p.ch, id)
	p.mu.Unlock()
}

// Reviewer runs the LLM judge for one call and returns allow, ask or deny; an
// empty action means the reply could not be parsed. It is injected by the
// server so this package has no llm dependency. Profile 0 means active profile.
type Reviewer func(ctx context.Context, profileID int64, prompt string, input ReviewInput) (Decision, error)

// Interceptor holds the rule cache, the enabled-tool cache, the judge-config
// cache, and the in-flight approvals. It is safe for concurrent use.
type Interceptor struct {
	db               *db.DB
	mu               sync.RWMutex
	cached           []compiledRule  // priority DESC; nil = not loaded
	enabledTools     map[string]bool // nil = not loaded
	enabledToolsNorm map[string]bool // normalized fallback keys; nil = not loaded
	judgeCfg         *JudgeConfig    // nil = not loaded
	judgeCfgLoaded   time.Time
	judgeCfgGen      uint64
	judgeCfgTTL      time.Duration
	loadJudgeConfig  func() JudgeConfig
	now              func() time.Time
	pending          *pendingManager
	reviewer         Reviewer // nil = judge not wired
}

// SetReviewer installs the judge callback; nil disables it.
func (i *Interceptor) SetReviewer(r Reviewer) {
	i.mu.Lock()
	i.reviewer = r
	i.mu.Unlock()
}

// defaultEnabledTools enter the rule system when no setting has been saved.
var defaultEnabledTools = []string{
	"Bash", "Monitor", "WebFetch", "web_search",
	"shell_open", "shell_send",
	"Write", "Edit", "MultiEdit",
}

// canonicalToolNames maps normalized tool names (lowercased, underscores
// removed) to their official canonical names so model-facing aliases such as
// "bash", "web_fetch", or "monitor" resolve to the same policy surface.
var canonicalToolNames = map[string]string{
	"bash":       "Bash",
	"monitor":    "Monitor",
	"webfetch":   "WebFetch",
	"websearch":  "web_search",
	"shellopen":  "shell_open",
	"shellsend":  "shell_send",
	"shellread":  "shell_read",
	"shellclose": "shell_close",
	"shelllist":  "shell_list",
	"write":      "Write",
	"edit":       "Edit",
	"multiedit":  "MultiEdit",
	"read":       "Read",
	"ls":         "LS",
	"glob":       "Glob",
	"grep":       "Grep",
	"taskoutput": "TaskOutput",
	"taskstop":   "TaskStop",
	"tasklist":   "TaskList",
	"todowrite":  "TodoWrite",
	"skill":      "Skill",
	"dnslookup":  "dns_lookup",
}

// CanonicalToolName maps known tool aliases (case or snake_case variants) to
// their canonical name while preserving custom and MCP tool names unchanged.
func CanonicalToolName(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || strings.Contains(trimmed, "__") {
		return trimmed
	}
	if canon, ok := canonicalToolNames[toolMatchKey(trimmed)]; ok {
		return canon
	}
	return trimmed
}

// toolMatchKey builds a case-insensitive lookup key. Non-MCP names also ignore
// underscores so CamelCase and snake_case custom tool aliases match.
func toolMatchKey(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	if strings.Contains(lower, "__") {
		return lower
	}
	return strings.ReplaceAll(lower, "_", "")
}

func canonicalizeToolList(tools []string) []string {
	out := make([]string, 0, len(tools))
	seen := make(map[string]bool, len(tools))
	for _, name := range tools {
		canon := CanonicalToolName(name)
		if canon == "" {
			continue
		}
		key := toolMatchKey(canon)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, canon)
	}
	return out
}

// New creates an interceptor over d. The caches load lazily.
func New(d *db.DB) *Interceptor {
	ic := &Interceptor{
		db:          d,
		pending:     newPendingManager(),
		judgeCfgTTL: defaultJudgeConfigCacheTTL,
		now:         time.Now,
	}
	ic.loadJudgeConfig = ic.loadJudgeConfigFromDB
	return ic
}

// Invalidate drops all caches; the next use reloads from the database. Call it
// after any rule, tool-configuration, or judge-configuration change.
func (i *Interceptor) Invalidate() {
	i.mu.Lock()
	i.cached = nil
	i.enabledTools = nil
	i.enabledToolsNorm = nil
	i.judgeCfg = nil
	i.judgeCfgLoaded = time.Time{}
	i.judgeCfgGen++
	i.mu.Unlock()
}

// loadLocked fills both caches. The caller holds the write lock.
func (i *Interceptor) loadLocked() error {
	rules, err := i.db.ListInterceptRules()
	if err != nil {
		return err
	}
	var out []compiledRule
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		cr := compiledRule{InterceptRule: r}
		if r.MatchType == "regex" {
			re, err := regexp.Compile(r.Pattern)
			if err != nil {
				continue // a bad pattern must not break the whole rule set
			}
			cr.re = re
		}
		out = append(out, cr)
	}
	i.cached = out

	val, ok, _ := i.db.GetSetting("intercept_enabled_tools")
	if !ok {
		i.setEnabledToolsCacheLocked(defaultEnabledTools)
		return nil
	}
	var names []string
	if json.Unmarshal([]byte(val), &names) != nil {
		i.enabledTools = map[string]bool{}
		i.enabledToolsNorm = map[string]bool{}
		return nil
	}
	i.setEnabledToolsCacheLocked(names)
	return nil
}

func (i *Interceptor) setEnabledToolsCacheLocked(names []string) {
	m := make(map[string]bool, len(names))
	norm := make(map[string]bool, len(names))
	for _, n := range names {
		canon := CanonicalToolName(n)
		if canon == "" {
			continue
		}
		m[canon] = true
		m[strings.TrimSpace(n)] = true
		norm[toolMatchKey(canon)] = true
	}
	i.enabledTools = m
	i.enabledToolsNorm = norm
}

func (i *Interceptor) rules() ([]compiledRule, error) {
	i.mu.RLock()
	if i.cached != nil {
		out := i.cached
		i.mu.RUnlock()
		return out, nil
	}
	i.mu.RUnlock()

	i.mu.Lock()
	defer i.mu.Unlock()
	if i.cached != nil {
		return i.cached, nil
	}
	if err := i.loadLocked(); err != nil {
		return nil, err
	}
	return i.cached, nil
}

// IsToolEnabled reports whether the tool enters rule evaluation. Aliases and
// case variants resolve against canonical and normalized enabled keys.
func (i *Interceptor) IsToolEnabled(name string) bool {
	canon := CanonicalToolName(name)
	if canon == "" {
		return false
	}
	key := toolMatchKey(canon)

	i.mu.RLock()
	if i.enabledTools != nil {
		v := i.enabledTools[canon] || i.enabledToolsNorm[key]
		i.mu.RUnlock()
		return v
	}
	i.mu.RUnlock()

	i.mu.Lock()
	defer i.mu.Unlock()
	if i.enabledTools == nil {
		_ = i.loadLocked()
	}
	return i.enabledTools[canon] || i.enabledToolsNorm[key]
}

// GetEnabledTools returns the configured tool names, or a copy of the defaults
// when the setting has never been saved. Invalid stored JSON yields an empty
// list.
func (i *Interceptor) GetEnabledTools() ([]string, error) {
	val, ok, err := i.db.GetSetting("intercept_enabled_tools")
	if err != nil {
		return nil, err
	}
	if !ok {
		out := make([]string, len(defaultEnabledTools))
		copy(out, defaultEnabledTools)
		return out, nil
	}
	var names []string
	if err := json.Unmarshal([]byte(val), &names); err != nil {
		return []string{}, nil
	}
	return canonicalizeToolList(names), nil
}

// SetEnabledTools persists the canonicalized tool list and invalidates the
// caches.
func (i *Interceptor) SetEnabledTools(tools []string) error {
	b, err := json.Marshal(canonicalizeToolList(tools))
	if err != nil {
		return err
	}
	if err := i.db.SetSetting("intercept_enabled_tools", string(b)); err != nil {
		return err
	}
	i.Invalidate()
	return nil
}

// Decision is the outcome of a rule match or a model verdict.
type Decision struct {
	ModelInput       json.RawMessage
	ModelInputDigest string
	ModelFallback    bool
	RuleName         string
	ConfigDigest     string
	ProfileID        int64
	Action           string // "allow" | "deny" | "ask"
	Message          string
	RuleID           int64
	TimeoutEnabled   bool
	TimeoutSeconds   int
	TimeoutAction    string // "deny" | "allow"
}

// Judge settings keys (settings KV table).
const (
	settingJudgeEnabled          = "llm_judge_enabled"
	settingJudgeProfileID        = "llm_judge_profile_id"
	settingJudgePrompt           = "llm_judge_prompt"
	settingJudgeTimeoutSecs      = "llm_judge_timeout_seconds"
	settingJudgeFailAction       = "llm_judge_fail_action"
	settingJudgeAskTimeoutSecs   = "llm_judge_ask_timeout_seconds"
	settingJudgeAskTimeoutAction = "llm_judge_ask_timeout_action"
)

// Judge defaults, applied for missing or invalid settings.
const (
	defaultJudgeTimeoutSecs      = 15
	defaultJudgeFailAction       = "allow"
	defaultJudgeAskTimeoutSecs   = 300
	defaultJudgeAskTimeoutAction = "deny"
	defaultJudgeConfigCacheTTL   = 5 * time.Second
)

// JudgeConfig is the resolved judge configuration. Prompt is never empty.
type JudgeConfig struct {
	Enabled           bool   `json:"enabled"`
	ProfileID         int64  `json:"profile_id"` // 0 = active/default
	Prompt            string `json:"prompt"`
	TimeoutSeconds    int    `json:"timeout_seconds"`
	FailAction        string `json:"fail_action"` // allow|ask|deny
	AskTimeoutSeconds int    `json:"ask_timeout_seconds"`
	AskTimeoutAction  string `json:"ask_timeout_action"` // allow|deny
}

func (i *Interceptor) nowTime() time.Time {
	if i.now != nil {
		return i.now()
	}
	return time.Now()
}

// judgeConfig returns the cached judge configuration, reloading after
// SetJudgeConfig/Invalidate or when the short safety TTL expires.
func (i *Interceptor) judgeConfig() JudgeConfig {
	now := i.nowTime()
	i.mu.RLock()
	ttl := i.judgeCfgTTL
	if i.judgeCfg != nil && (ttl <= 0 || now.Sub(i.judgeCfgLoaded) < ttl) {
		cfg := *i.judgeCfg
		i.mu.RUnlock()
		return cfg
	}
	gen := i.judgeCfgGen
	loader := i.loadJudgeConfig
	i.mu.RUnlock()

	if loader == nil {
		loader = i.loadJudgeConfigFromDB
	}
	cfg := loader()
	loadedAt := i.nowTime()

	i.mu.Lock()
	if i.judgeCfgGen == gen {
		copied := cfg
		i.judgeCfg = &copied
		i.judgeCfgLoaded = loadedAt
	}
	i.mu.Unlock()
	return cfg
}

func (i *Interceptor) loadJudgeConfigFromDB() JudgeConfig {
	c := JudgeConfig{
		Enabled:           i.db.GetBool(settingJudgeEnabled, false),
		ProfileID:         int64(i.getSettingInt(settingJudgeProfileID, 0)),
		TimeoutSeconds:    i.getSettingInt(settingJudgeTimeoutSecs, defaultJudgeTimeoutSecs),
		FailAction:        i.getSettingChoice(settingJudgeFailAction, defaultJudgeFailAction, "allow", "ask", "deny"),
		AskTimeoutSeconds: i.getSettingInt(settingJudgeAskTimeoutSecs, defaultJudgeAskTimeoutSecs),
		AskTimeoutAction:  i.getSettingChoice(settingJudgeAskTimeoutAction, defaultJudgeAskTimeoutAction, "allow", "deny"),
	}
	if v, ok, _ := i.db.GetSetting(settingJudgePrompt); ok && strings.TrimSpace(v) != "" {
		c.Prompt = v
	} else {
		c.Prompt = DefaultJudgePrompt
	}
	if c.TimeoutSeconds <= 0 {
		c.TimeoutSeconds = defaultJudgeTimeoutSecs
	}
	if c.AskTimeoutSeconds <= 0 {
		c.AskTimeoutSeconds = defaultJudgeAskTimeoutSecs
	}
	return c
}

func (i *Interceptor) invalidateJudgeConfig() {
	i.mu.Lock()
	i.judgeCfg = nil
	i.judgeCfgLoaded = time.Time{}
	i.judgeCfgGen++
	i.mu.Unlock()
}

func (i *Interceptor) getSettingInt(key string, def int) int {
	v, ok, err := i.db.GetSetting(key)
	if err != nil || !ok {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return def
	}
	return n
}

func (i *Interceptor) getSettingChoice(key, def string, allowed ...string) string {
	v, ok, err := i.db.GetSetting(key)
	if err != nil || !ok {
		return def
	}
	v = strings.TrimSpace(v)
	for _, a := range allowed {
		if v == a {
			return v
		}
	}
	return def
}

// GetJudgeConfig returns the resolved configuration for the API/UI. The prompt
// is the effective one, so the UI can prefill it.
func (i *Interceptor) GetJudgeConfig() JudgeConfig { return i.judgeConfig() }

// SetJudgeConfig persists the configuration. An empty prompt clears the
// override so the built-in template is used again; a prompt equal to the
// template is also stored as empty, so template updates reach installs that
// never customized it.
func (i *Interceptor) SetJudgeConfig(c JudgeConfig) error {
	defer i.invalidateJudgeConfig()
	if err := i.db.SetBool(settingJudgeEnabled, c.Enabled); err != nil {
		return err
	}
	if err := i.db.SetSetting(settingJudgeProfileID, strconv.FormatInt(c.ProfileID, 10)); err != nil {
		return err
	}
	promptToStore := ""
	if strings.TrimSpace(c.Prompt) != "" && strings.TrimSpace(c.Prompt) != strings.TrimSpace(DefaultJudgePrompt) {
		promptToStore = c.Prompt
	}
	if err := i.db.SetSetting(settingJudgePrompt, promptToStore); err != nil {
		return err
	}
	if err := i.db.SetSetting(settingJudgeTimeoutSecs, strconv.Itoa(c.TimeoutSeconds)); err != nil {
		return err
	}
	if err := i.db.SetSetting(settingJudgeFailAction, c.FailAction); err != nil {
		return err
	}
	if err := i.db.SetSetting(settingJudgeAskTimeoutSecs, strconv.Itoa(c.AskTimeoutSeconds)); err != nil {
		return err
	}
	return i.db.SetSetting(settingJudgeAskTimeoutAction, c.AskTimeoutAction)
}

// Judge classifies a call that matched no rule. It reports false when the judge
// is disabled or unwired, so the caller keeps its allow behavior.
//
// Unreviewable arguments always ask a human. A model error or an unparsable
// reply applies the configured fail action, marked as a model fallback. An ask
// verdict carries the human-approval timeout so the normal ask path consumes
// it.
func (i *Interceptor) Judge(ctx context.Context, tool string, arguments json.RawMessage) (Decision, bool) {
	i.mu.RLock()
	rv := i.reviewer
	i.mu.RUnlock()
	if rv == nil {
		return Decision{}, false
	}
	cfg := i.judgeConfig()
	if !cfg.Enabled {
		return Decision{}, false
	}

	cctx := ctx
	if cfg.TimeoutSeconds > 0 {
		var cancel context.CancelFunc
		cctx, cancel = context.WithTimeout(ctx, time.Duration(cfg.TimeoutSeconds)*time.Second)
		defer cancel()
	}

	tool = CanonicalToolName(tool)
	input, contextErr := BuildReviewInput(cctx, tool, arguments)
	cfg.Prompt = EffectiveJudgePrompt(cfg.Prompt)
	var out Decision
	var err error
	var modelInput []byte
	if contextErr != nil {
		out = Decision{Action: "ask", ModelFallback: true, Message: msgReviewContextIncomplete + contextErr.Error()}
	} else {
		modelInput, _ = json.Marshal(input)
		out, err = rv(cctx, cfg.ProfileID, cfg.Prompt, input)
	}
	if err != nil {
		out = Decision{ProfileID: out.ProfileID, ModelFallback: true, Action: cfg.FailAction, Message: msgModelApprovalFailed + err.Error()}
	}
	switch out.Action {
	case "allow", "ask", "deny":
	default:
		out = Decision{ProfileID: out.ProfileID, ModelFallback: true, Action: cfg.FailAction, Message: msgModelOutputUnparsable}
	}
	// A model verdict never carries a rule; RuleID 0 becomes NULL in history.
	out.RuleID = 0
	if len(modelInput) > 0 {
		out.ModelInput = modelInput
		out.ModelInputDigest = digestInput(modelInput)
	}
	if out.ProfileID != 0 {
		cfg.ProfileID = out.ProfileID
	}
	out.ProfileID = cfg.ProfileID
	configJSON, _ := json.Marshal(cfg)
	out.ConfigDigest = digestInput(configJSON)
	if out.Message == "" {
		out.Message = "[model] " + judgeActionLabel(out.Action)
	} else if !strings.HasPrefix(out.Message, "[model]") {
		out.Message = "[model] " + out.Message
	}
	if out.Action == "ask" {
		out.TimeoutEnabled = true
		out.TimeoutSeconds = cfg.AskTimeoutSeconds
		out.TimeoutAction = cfg.AskTimeoutAction
	}
	return out, true
}

// Match returns the first matching enabled rule in priority order.
func (i *Interceptor) Match(toolName string, input []byte) (Decision, bool) {
	rules, err := i.rules()
	if err != nil || len(rules) == 0 {
		return Decision{}, false
	}
	for _, r := range rules {
		if !ruleMatches(r, toolName, input) {
			continue
		}
		msg := r.Message
		if msg == "" {
			msg = defaultMessage(r.Action, r.Name)
		}
		configJSON, _ := json.Marshal(r.InterceptRule)
		return Decision{
			RuleName: r.Name, ConfigDigest: digestInput(configJSON),
			Action:         r.Action,
			Message:        msg,
			RuleID:         r.ID,
			TimeoutEnabled: r.TimeoutEnabled,
			TimeoutSeconds: r.TimeoutSeconds,
			TimeoutAction:  r.TimeoutAction,
		}, true
	}
	return Decision{}, false
}

func ruleMatches(r compiledRule, toolName string, input []byte) bool {
	switch r.MatchTarget {
	case "tool_name":
		canon := CanonicalToolName(toolName)
		if matchSubject(r, canon) {
			return true
		}
		if toolName != canon {
			return matchSubject(r, toolName)
		}
		return false
	case "tool_input":
		return matchSubject(r, string(input))
	default:
		return false
	}
}

func matchSubject(r compiledRule, subject string) bool {
	if r.MatchType == "regex" {
		return r.re != nil && r.re.MatchString(subject)
	}
	return strings.Contains(subject, r.Pattern)
}

func defaultMessage(action, name string) string {
	switch action {
	case "deny":
		return "Intercept rule [" + name + "] blocks this tool call"
	case "ask":
		return "Intercept rule [" + name + "] needs user approval. Wait for the decision"
	default:
		return ""
	}
}

// Log records an allow or deny as an already-decided row for observability. It
// never blocks and needs no user action. Best effort: DB errors are swallowed
// so logging cannot change the call's outcome.
func (i *Interceptor) Log(ctx context.Context, convID int64, dec Decision, toolName string, input []byte, status string) {
	taskID, agentName := taskInfoFromCtx(ctx)
	audit := auditFor(ctx, dec, input, status)
	id, err := i.db.CreateDecidedIntercept(dec.RuleID, convID, taskID, agentName, toolName, input, status, dec.Message, audit)
	if err == nil {
		i.bindResult(ctx, id, audit)
	}
}

// HandleAsk creates a pending row and blocks until a human decides, the rule
// timeout elapses, or the work is cancelled. It returns true only on approval.
//
// convID 0 (background task) still inserts the row with a NULL conversation, so
// the approvals page shows it and the badge lights up; the worker blocks until
// someone visits that page.
func (i *Interceptor) HandleAsk(ctx context.Context, convID int64, dec Decision, toolName string, input []byte) bool {
	taskID, agentName := taskInfoFromCtx(ctx)
	taskEmit := taskEmitFromCtx(ctx)

	audit := auditFor(ctx, dec, input, "pending")
	pendingID, err := i.db.CreateInterceptPending(dec.RuleID, convID, taskID, agentName, toolName, input, dec.Message, audit)
	if err != nil {
		return false
	}

	i.bindResult(ctx, pendingID, audit)
	ch := i.pending.add(pendingID)
	defer i.pending.remove(pendingID)
	// A polling client can decide after the INSERT commits but before the
	// channel exists. Re-reading after registration catches that decision;
	// later ones arrive through ch.
	if saved, err := i.db.GetInterceptDetail(pendingID); err == nil && saved != nil && saved.Status != "pending" {
		return saved.Status == "allowed" || (saved.Audit != nil && saved.Audit.EffectiveAction == "allow")
	}

	detail, _ := json.Marshal(map[string]any{
		"pending_id": pendingID,
		"tool":       toolName,
		"input":      json.RawMessage(input),
	})
	activity := db.Activity{
		Kind:    "intercept_request",
		Summary: fmt.Sprintf(msgToolApprovalRequestFmt, toolName, pendingID),
		Detail:  string(detail),
	}

	if convID != 0 {
		// Chat: write an inline card into the conversation stream.
		_, _ = i.db.AppendConvActivity(convID, activity)
	} else if taskEmit != nil {
		// Task worker: emit into the exploration stream where the emitter
		// stamps node and worker.
		taskEmit(activity)
	}

	cancel := func() bool {
		_, _ = i.db.ResolveIntercept(pendingID, "denied", "deny", reasonWorkCanceled)
		_ = i.db.CompleteIntercept(pendingID, audit.RunID, audit.ToolUseID, "not_executed", reasonWorkCanceledPreExec, false)
		return false
	}

	if !dec.TimeoutEnabled {
		select {
		case allowed := <-ch:
			return allowed
		case <-ctx.Done():
			return cancel()
		}
	}

	secs := dec.TimeoutSeconds
	if secs <= 0 {
		secs = 60
	}
	timer := time.NewTimer(time.Duration(secs) * time.Second)
	defer timer.Stop()
	select {
	case allowed := <-ch:
		return allowed
	case <-timer.C:
		allowed := dec.TimeoutAction == "allow"
		action := "deny"
		if allowed {
			action = "allow"
		}
		resolved, err := i.db.ResolveIntercept(pendingID, "timeout", action, reasonApprovalTimeout)
		if err != nil {
			return false
		}
		if !resolved {
			// A human decided concurrently; their verdict wins.
			detail, err := i.db.GetInterceptDetail(pendingID)
			return err == nil && detail != nil && (detail.Status == "allowed" || (detail.Audit != nil && detail.Audit.EffectiveAction == "allow"))
		}
		return allowed
	case <-ctx.Done():
		return cancel()
	}
}

// ErrAlreadyDecided is returned when a request is no longer pending.
var ErrAlreadyDecided = errors.New("approval request was already decided or does not exist")

// Decide resolves a pending request from the HTTP decide endpoint.
func (i *Interceptor) Decide(pendingID int64, allowed bool) error {
	status := "denied"
	if allowed {
		status = "allowed"
	}
	action, reason := "deny", reasonManualDeny
	if allowed {
		action, reason = "allow", reasonManualAllow
	}
	resolved, err := i.db.ResolveIntercept(pendingID, status, action, reason)
	if err != nil {
		return err
	}
	if !resolved {
		return ErrAlreadyDecided
	}
	i.pending.resolve(pendingID, allowed)
	return nil
}
