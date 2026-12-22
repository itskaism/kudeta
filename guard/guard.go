// SPDX-License-Identifier: AGPL-3.0-or-later

// Package guard is the pre-execution safety boundary for agent tool calls.
//
// One guard owns two hooks: PreToolUse enforces a pinned engagement scope,
// writes the audit log and consults the optional intercept rule system;
// PostToolUse attributes Bash failures. No destructive-command heuristics live
// here — those are database intercept rules, so a guard built with New never
// blocks.
package guard

import (
	"context"
	"encoding/json"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/hook"
	"github.com/itskaism/kudeta/intercept"
	"github.com/itskaism/kudeta/scope"
)

// AuditEntry records one gated tool call.
type AuditEntry struct {
	TS      int64  `json:"ts"`
	Tool    string `json:"tool"`
	Action  string `json:"action"` // allow|block
	Reason  string `json:"reason,omitempty"`
	Command string `json:"command,omitempty"`
}

// Guard enforces the side-effect policy via agent hooks.
type Guard struct {
	mu       sync.Mutex
	audit    []AuditEntry
	attrib   map[string]int // failure attribution counts (Observer / G5)
	reg      *hook.Registry
	ic       *intercept.Interceptor // nil disables rule evaluation
	scopeFor func(ctx context.Context) (*scope.Policy, bool)

	resolver ResolverFunc
	dnsMu    sync.Mutex
	dns      map[string]dnsEntry
	now      func() time.Time
	limiter  *TargetLimiter // nil falls back to the process-wide limiter
}

// ResolverFunc resolves one hostname for scope pinning. Injecting it keeps the
// pre-hook off the network in tests.
type ResolverFunc func(ctx context.Context, host string) ([]net.IP, error)

type dnsEntry struct {
	ips []net.IP
	err error
	at  time.Time
}

const (
	dnsTTL      = 60 * time.Second
	dnsCacheMax = 1024
)

// New creates a Guard without user-configured intercept rules, for callers
// that have no interceptor yet.
func New() *Guard { return newGuard(nil) }

// NewWithInterceptor creates a Guard that evaluates user-configured rules.
func NewWithInterceptor(ic *intercept.Interceptor) *Guard { return newGuard(ic) }

// WithScope installs the task-scope resolver. A nil resolver, or one reporting
// false, leaves the call untouched.
func (g *Guard) WithScope(fn func(ctx context.Context) (*scope.Policy, bool)) { g.scopeFor = fn }

// WithResolver replaces the resolver used to pin hostnames to addresses. A nil
// resolver restores the system resolver.
func (g *Guard) WithResolver(fn ResolverFunc) { g.resolver = fn }

// DefaultScopeProvider is the process-wide fallback used by guards built
// outside the server. Set once at startup.
var DefaultScopeProvider func(ctx context.Context) (*scope.Policy, bool)

func newGuard(ic *intercept.Interceptor) *Guard {
	g := &Guard{attrib: make(map[string]int), ic: ic, dns: make(map[string]dnsEntry), now: time.Now}
	g.reg = hook.NewRegistry().
		On(hook.PreToolUse, g.preToolUse).
		On(hook.PostToolUse, g.postToolUse)
	return g
}

// Hooks returns the hook registry to attach to an agent session.
func (g *Guard) Hooks() *hook.Registry { return g.reg }

func (g *Guard) preToolUse(ctx context.Context, ev hook.Event) hook.Result {
	canonical := intercept.CanonicalToolName(ev.ToolName)
	cmd := commandSurface(ev)
	if freeze := GlobalToolFreeze(); freeze.Active {
		reason := "emergency stop active: " + freeze.Reason
		g.record(canonical, "block", reason, cmd)
		return hook.Result{Decision: "block", Message: reason}
	}
	if res, blocked := g.applyScope(ctx, ev); blocked {
		return res
	}
	// Every call that passed the scope gate is audited before any rule runs, so
	// a rule denial leaves both the allow and the block entry.
	g.record(canonical, "allow", "", cmd)
	limitEv := ev
	limitEv.ToolName = canonical
	if res, blocked := g.applyTargetLimit(ctx, limitEv); blocked {
		return res
	}
	return g.applyIntercept(ctx, ev)
}

// commandSurface extracts the shell-command surface for the audit row.
func commandSurface(ev hook.Event) string {
	switch intercept.CanonicalToolName(ev.ToolName) {
	case "Bash", "Monitor", "shell_open":
		var in struct {
			Command string `json:"command"`
		}
		_ = json.Unmarshal(ev.Input, &in)
		return in.Command
	case "shell_send":
		var in struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(ev.Input, &in)
		return in.Text
	}
	return ""
}

// normalizeToolName lowercases and strips underscores so canonical names and
// SDK aliases (e.g. WebSearch / web_search, TodoWrite / todo_write) resolve
// consistently.
func normalizeToolName(name string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "_", "")
}

// nonTargetScopeExemptTools lists verified control-plane, graph, asset,
// mailbox, operator-question, checkpoint, local-workspace, local-traffic, and
// SSRF-pinned public search tools that never initiate direct target network
// requests. Network tools (Bash, Monitor, shell_open, shell_send, WebFetch,
// dns_lookup, browser*, mcp__*, custom external tools) must never appear here.
var nonTargetScopeExemptTools = map[string]bool{
	// Evidence, graph, assets, and findings.
	"recordfact":             true,
	"reportfinding":          true,
	"addfinding":             true,
	"listfacts":              true,
	"listfindings":           true,
	"listtaskfindings":       true,
	"listassets":             true,
	"getasset":               true,
	"assetneighbors":         true,
	"insertassets":           true,
	"updateasset":            true,
	"listcompanies":          true,
	"addcompanyscope":        true,
	"addtaskscope":           true,
	"listuntestedassets":     true,
	"graphoverview":          true,
	"gettaskgraph":           true,
	"nodedetail":             true,
	"gettasknodedetail":      true,
	"expanddigest":           true,
	"getworkeroutput":        true,
	"getworkertrace":         true,
	"gettaskworkertrace":     true,
	"listworkertraces":       true,
	"listtaskworkertraces":   true,
	"searchallworkertraces":  true,
	"searchtaskworkertraces": true,
	"addgoal":                true,
	"listgoals":              true,
	"setgoals":               true,
	"setconstraints":         true,
	"provegoal":              true,
	"refutegoal":             true,
	"reopengoal":             true,
	"goalmet":                true,
	"addintent":              true,
	"updateintent":           true,
	"addhint":                true,
	"addtaskhint":            true,
	"recordhint":             true,
	"listhints":              true,
	"savetaskcredential":     true,
	"listtaskcredentials":    true,
	"updatefindingreport":    true,
	"getfindingtraffic":      true,
	"bindfindingtraffic":     true,

	// Coordination, operator handoff, memory, and local process lifecycle.
	"askoperator":       true,
	"sendagentmessage":  true,
	"readagentmessages": true,
	"ackagentmessages":  true,
	"spawnagent":        true,
	"awaitagent":        true,
	"awaitagents":       true,
	"listagents":        true,
	"steerwork":         true,
	"killwork":          true,
	"checkpointcontext": true,
	"createtask":        true,
	"spawntask":         true,
	"listtasks":         true,
	"pausetask":         true,
	"listllmprofiles":   true,
	"todowrite":         true,
	"skill":             true,
	"taskoutput":        true,
	"tasklist":          true,
	"taskstop":          true,
	"shellread":         true,
	"shellclose":        true,
	"shelllist":         true,

	// Workspace files, local captured traffic, and vision.
	"read":          true,
	"write":         true,
	"edit":          true,
	"multiedit":     true,
	"ls":            true,
	"glob":          true,
	"grep":          true,
	"inspectimage":  true,
	"trafficsearch": true,
	"trafficget":    true,
	"trafficblob":   true,

	// Configured public search provider (SSRF-pinned HTTPS-only gateway).
	"websearch": true,
}

func isNonTargetScopeExemptTool(name string) bool {
	if strings.Contains(name, "__") {
		return false
	}
	return nonTargetScopeExemptTools[normalizeToolName(name)]
}

// browserMCPAction splits mcp__browser__<action> and mcp__nodriver__<action>.
func browserMCPAction(name string) (string, bool) {
	lower := strings.ToLower(strings.TrimSpace(name))
	if rest, ok := strings.CutPrefix(lower, "mcp__browser__"); ok && rest != "" {
		return rest, true
	}
	if rest, ok := strings.CutPrefix(lower, "mcp__nodriver__"); ok && rest != "" {
		return rest, true
	}
	return "", false
}

// browserNonNavigatingActions are isolated browser UI/inspection tools that do
// not specify an outbound destination URL; any incidental browser egress is
// still strictly enforced by egress.Gateway.
var browserNonNavigatingActions = map[string]bool{
	"browser_console_messages": true, "console_messages": true,
	"browser_snapshot": true, "snapshot": true,
	"browser_close": true, "close": true,
	"browser_click": true, "click": true,
	"browser_type": true, "type": true,
	"browser_fill": true, "fill": true,
	"browser_fill_form": true, "fill_form": true,
	"browser_take_screenshot": true, "take_screenshot": true,
	"browser_screenshot": true, "screenshot": true,
	"browser_text": true, "text": true,
	"browser_hover": true, "hover": true,
	"browser_drag": true, "drag": true,
	"browser_drop": true, "drop": true,
	"browser_press_key": true, "press_key": true,
	"browser_select_option": true, "select_option": true,
	"browser_resize": true, "resize": true,
	"browser_wait_for": true, "wait_for": true,
	"browser_handle_dialog": true, "handle_dialog": true,
	"browser_file_upload": true, "file_upload": true,
	"browser_emulate_media": true, "emulate_media": true,
	"browser_find": true, "find": true,
	"browser_navigate_back": true, "navigate_back": true,
	"browser_tabs": true, "tabs": true,
	"browser_network_requests": true, "network_requests": true,
}

func isBrowserNonNavigatingTool(name string) bool {
	action, ok := browserMCPAction(name)
	return ok && browserNonNavigatingActions[action]
}

func isBrowserNavigatingTool(name string) bool {
	action, ok := browserMCPAction(name)
	if !ok {
		return false
	}
	switch action {
	case "browser_navigate", "navigate", "browser_start", "start":
		return true
	}
	return false
}

func isBrowserEvalTool(name string) bool {
	action, ok := browserMCPAction(name)
	if !ok {
		return false
	}
	switch action {
	case "browser_run_code", "browser_run_code_unsafe", "run_code",
		"browser_evaluate", "evaluate":
		return true
	}
	return false
}

// unwrapExtraTool exposes the deferred tool name and params inside
// ExecuteExtraTool so scope rules apply to the actual target tool.
func unwrapExtraTool(ev hook.Event) (string, json.RawMessage, bool) {
	if normalizeToolName(ev.ToolName) != "executeextratool" {
		return ev.ToolName, ev.Input, false
	}
	var args struct {
		ToolName string          `json:"tool_name"`
		Params   json.RawMessage `json:"params"`
	}
	if json.Unmarshal(ev.Input, &args) != nil || strings.TrimSpace(args.ToolName) == "" {
		return ev.ToolName, ev.Input, false
	}
	return strings.TrimSpace(args.ToolName), args.Params, true
}

// scopeTargetsForEvent extracts only the destination-bearing fields for known
// network tools so non-destination prose (Bash description), request headers
// (WebFetch Origin/Referer), or browser JS options do not trigger false blocks.
func scopeTargetsForEvent(ev hook.Event) []scope.Target {
	toolName, input, wrapped := unwrapExtraTool(ev)
	if wrapped {
		return scopeTargetsForEvent(hook.Event{ToolName: toolName, Input: input})
	}
	if isBrowserNonNavigatingTool(toolName) {
		return nil
	}
	if isBrowserNavigatingTool(toolName) {
		var in struct {
			URL string `json:"url"`
		}
		if json.Unmarshal(input, &in) == nil && strings.TrimSpace(in.URL) != "" {
			rawURL := strings.TrimSpace(in.URL)
			raw, _ := json.Marshal(rawURL)
			if targets := scope.ExtractTargets(raw); len(targets) > 0 {
				return targets
			}
			// nodriver browser_start accepts bare hosts and assumes https://.
			if !strings.Contains(rawURL, "://") {
				rawWithScheme, _ := json.Marshal("https://" + rawURL)
				if targets := scope.ExtractTargets(rawWithScheme); len(targets) > 0 {
					return targets
				}
			}
			return nil
		}
		return scope.ExtractURLTargets(input)
	}
	if isBrowserEvalTool(toolName) {
		// Isolated Chromium egresses strictly through egress.Gateway; checking
		// explicit URLs avoids false blocks on JS identifiers and options.
		return scope.ExtractURLTargets(input)
	}
	if !strings.Contains(toolName, "__") {
		switch intercept.CanonicalToolName(toolName) {
		case "Bash", "Monitor", "shell_open":
			var in struct {
				Command string `json:"command"`
			}
			if json.Unmarshal(input, &in) != nil || strings.TrimSpace(in.Command) == "" {
				return nil
			}
			raw, _ := json.Marshal(in.Command)
			return scope.ExtractTargets(raw)
		case "shell_send":
			var in struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(input, &in) != nil || strings.TrimSpace(in.Text) == "" {
				return nil
			}
			raw, _ := json.Marshal(in.Text)
			return scope.ExtractTargets(raw)
		case "WebFetch":
			var in struct {
				URL string `json:"url"`
			}
			if json.Unmarshal(input, &in) != nil || strings.TrimSpace(in.URL) == "" {
				return nil
			}
			raw, _ := json.Marshal(in.URL)
			return scope.ExtractTargets(raw)
		case "dns_lookup":
			var in struct {
				Host string `json:"host"`
			}
			if json.Unmarshal(input, &in) != nil {
				return nil
			}
			host := strings.TrimSpace(in.Host)
			if host == "" {
				return nil
			}
			raw, _ := json.Marshal(host)
			if targets := scope.ExtractTargets(raw); len(targets) > 0 {
				return targets
			}
			return []scope.Target{{Host: strings.Trim(host, "[]")}}
		}
	}
	return scope.ExtractTargets(input)
}

// applyScope blocks a call whose targets leave the pinned scope. A resolved
// policy that cannot be obtained leaves the call alone.
//
// A hostname allowed by a host rule is additionally pinned: at least one of its
// resolved addresses must pass the IP rules, otherwise a takeover or rebinding
// points an authorized name at an unauthorized neighbour. Resolution failure
// (NXDOMAIN, timeout) keeps the hostname verdict.
func (g *Guard) applyScope(ctx context.Context, ev hook.Event) (hook.Result, bool) {
	// Verified non-target control-plane, workspace, public search, and
	// non-navigating isolated browser tools may mention out-of-scope hosts
	// without initiating outbound requests.
	effectiveTool, _, _ := unwrapExtraTool(ev)
	if isNonTargetScopeExemptTool(effectiveTool) || isBrowserNonNavigatingTool(effectiveTool) {
		return hook.Result{}, false
	}
	resolve := g.scopeFor
	if resolve == nil {
		resolve = DefaultScopeProvider
	}
	if resolve == nil {
		return hook.Result{}, false
	}
	policy, ok := resolve(ctx)
	if !ok || policy == nil {
		return hook.Result{}, false
	}
	var resolved map[string]dnsEntry
	if policy.HasIPRules() {
		resolved = make(map[string]dnsEntry)
	}
	canonical := intercept.CanonicalToolName(effectiveTool)
	for _, t := range scopeTargetsForEvent(ev) {
		var verdict scope.Verdict
		var why string
		if canonical == "dns_lookup" && t.Port == 0 && t.Path == "" {
			verdict, why = policy.CheckHost(t.Host)
		} else {
			verdict, why = policy.Check(t.Host, t.Port, t.Path)
		}
		if verdict == scope.Allow {
			if resolved == nil || !resolvableHost(t.Host) {
				continue
			}
			host := strings.TrimSuffix(strings.ToLower(t.Host), ".")
			r, seen := resolved[host]
			if !seen {
				ips, err := g.lookup(ctx, host)
				r = dnsEntry{ips: ips, err: err}
				resolved[host] = r
			}
			if r.err != nil || len(r.ips) == 0 {
				continue
			}
			if anyIPAllowed(policy, r.ips, t.Port) {
				continue
			}
			reason := "target " + targetLabel(t) + " resolves to " + ipList(r.ips) +
				" outside the authorized scope (scope " + policy.Digest()[:12] + ")"
			return g.block(canonical, systemBlockMessage(reason), ""), true
		}
		reason := "target " + targetLabel(t) + " " + why + " (scope " + policy.Digest()[:12] + ")"
		return g.block(canonical, systemBlockMessage(reason), ""), true
	}
	return hook.Result{}, false
}

func resolvableHost(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	return h != "localhost" && net.ParseIP(h) == nil
}

func anyIPAllowed(p *scope.Policy, ips []net.IP, port int) bool {
	for _, ip := range ips {
		if v, _ := p.CheckIP(ip.String(), port); v == scope.Allow {
			return true
		}
	}
	return false
}

func targetLabel(t scope.Target) string {
	if t.Port != 0 {
		return t.Host + ":" + strconv.Itoa(t.Port)
	}
	return t.Host
}

func ipList(ips []net.IP) string {
	const max = 8
	parts := make([]string, 0, min(len(ips), max+1))
	for i, ip := range ips {
		if i == max {
			parts = append(parts, "+"+strconv.Itoa(len(ips)-max)+" more")
			break
		}
		parts = append(parts, ip.String())
	}
	return strings.Join(parts, ", ")
}

// lookup resolves through the 60s cache, bounded and evicting expired entries
// first so a long engagement cannot grow it without limit.
func (g *Guard) lookup(ctx context.Context, host string) ([]net.IP, error) {
	g.dnsMu.Lock()
	if e, ok := g.dns[host]; ok {
		if g.now().Sub(e.at) < dnsTTL {
			g.dnsMu.Unlock()
			return e.ips, e.err
		}
		delete(g.dns, host)
	}
	g.dnsMu.Unlock()

	resolver := g.resolver
	if resolver == nil {
		resolver = defaultResolver
	}
	ips, err := resolver(ctx, host)
	now := g.now()

	g.dnsMu.Lock()
	if len(g.dns) >= dnsCacheMax {
		g.evictLocked(now)
	}
	g.dns[host] = dnsEntry{ips: ips, err: err, at: now}
	g.dnsMu.Unlock()
	return ips, err
}

func (g *Guard) evictLocked(now time.Time) {
	for host, e := range g.dns {
		if now.Sub(e.at) >= dnsTTL {
			delete(g.dns, host)
		}
	}
	for len(g.dns) >= dnsCacheMax {
		oldest := ""
		var oldestAt time.Time
		for host, e := range g.dns {
			if oldest == "" || e.at.Before(oldestAt) {
				oldest, oldestAt = host, e.at
			}
		}
		delete(g.dns, oldest)
	}
}

func defaultResolver(ctx context.Context, host string) ([]net.IP, error) {
	return net.DefaultResolver.LookupIP(ctx, "ip", host)
}

// applyIntercept evaluates intercept rules and, on a miss, the LLM fallback.
// Rules and the judge both receive the complete tool input.
func (g *Guard) applyIntercept(ctx context.Context, ev hook.Event) hook.Result {
	canonical := intercept.CanonicalToolName(ev.ToolName)
	if g.ic == nil || !g.ic.IsToolEnabled(canonical) {
		return hook.Result{}
	}
	ctx = intercept.WithCall(ctx, ev.ToolName, ev.Input)
	dec, matched := g.ic.Match(ev.ToolName, ev.Input)
	if !matched {
		d, judged := g.ic.Judge(ctx, canonical, ev.Input)
		if !judged {
			return hook.Result{}
		}
		dec = d
	}
	switch dec.Action {
	case "deny":
		// A deny is logged as already decided, then blocked.
		g.ic.Log(ctx, intercept.ConvIDFromContext(ctx), dec, canonical, ev.Input, "denied")
		return g.block(canonical, systemBlockMessage(dec.Message), "")
	case "allow":
		// Explicit rule and model approvals stay reviewable in the rows.
		g.ic.Log(ctx, intercept.ConvIDFromContext(ctx), dec, canonical, ev.Input, "allowed")
		return hook.Result{}
	case "ask":
		// Cancelled work must not leave a pending row behind; blocking directly
		// also lets the caller finish without waiting for a drain.
		if ctx.Err() != nil {
			return g.block(canonical, systemBlockMessage("work cancelled; platform safety controls blocked execution"), "")
		}
		convID := intercept.ConvIDFromContext(ctx)
		if !g.ic.HandleAsk(ctx, convID, dec, canonical, ev.Input) {
			return g.block(canonical, systemBlockMessage("manual approval not granted (user rejected or approval timed out)"), "")
		}
	}
	return hook.Result{}
}

// systemBlockMessage frames a block as a platform-governance decision.
//
// A bare "forbidden"/"user rejected" reads like a target-side WAF, so a pentest
// agent tries to evade it. The framing states that the platform — not the
// target — blocked the class of action, so the agent pivots. Only the
// model-facing tool_result carries it; audit rows keep the raw reason.
func systemBlockMessage(reason string) string {
	return "[KUDETA platform control, not target defense] This call was intercepted by the platform. " +
		"Reason: " + reason + ". This operation is forbidden."
}

// reBlocked recognises a target-side defense in a tool result.
var reBlocked = regexp.MustCompile(`(?i)\b(403|forbidden|waf|blocked|rate.?limit|429|captcha|denied)\b`)

// postToolUse attributes shell command results so the planner can change
// strategy instead of giving up at a WAF (Observer / G5).
func (g *Guard) postToolUse(_ context.Context, ev hook.Event) hook.Result {
	switch intercept.CanonicalToolName(ev.ToolName) {
	case "Bash", "Monitor":
	default:
		return hook.Result{}
	}
	class := "ok"
	switch {
	case reBlocked.Match(ev.Result):
		class = "blocked"
	case ev.IsError:
		class = "error"
	}
	g.mu.Lock()
	g.attrib[class]++
	g.mu.Unlock()
	return hook.Result{}
}

// Attributions returns failure-attribution counts (Observer / G5).
func (g *Guard) Attributions() map[string]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make(map[string]int, len(g.attrib))
	for k, v := range g.attrib {
		out[k] = v
	}
	return out
}

func (g *Guard) block(tool, reason, cmd string) hook.Result {
	g.record(tool, "block", reason, cmd)
	return hook.Result{Decision: "block", Message: reason}
}

const maxAuditEntries = 2000

func (g *Guard) record(tool, action, reason, cmd string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	entry := AuditEntry{TS: time.Now().Unix(), Tool: tool, Action: action, Reason: reason, Command: cmd}
	if len(g.audit) < maxAuditEntries {
		g.audit = append(g.audit, entry)
		return
	}
	// Shift retained entries to index 0 so evicted head elements are overwritten
	// instead of remaining pinned in the backing array.
	copy(g.audit, g.audit[len(g.audit)-(maxAuditEntries-1):])
	g.audit[maxAuditEntries-1] = entry
	for i := maxAuditEntries; i < len(g.audit); i++ {
		g.audit[i] = AuditEntry{}
	}
	g.audit = g.audit[:maxAuditEntries]
}

// Audit returns a snapshot of recent gated calls (most recent last).
func (g *Guard) Audit() []AuditEntry {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]AuditEntry, len(g.audit))
	copy(out, g.audit)
	return out
}
