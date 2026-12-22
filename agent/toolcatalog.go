// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
)

// The built-in tools exist as handlers first; this file adds a catalog layer
// over them. Seeds describe the handler-bound identity, description and schema
// for the server's idempotent startup insert. The runtime resolver consults the
// same catalog rows and may only change prose and defaults: keys and handlers
// stay compiled in.
//
// ToolSeed is one catalog candidate. Key is the handler name and immutable;
// Desc and Schema are the editable model-facing surface; Agents lists the
// agents bound by default.
type ToolSeed struct {
	Key    string
	Desc   string
	Schema map[string]any
	Agents []string
}

// builtinToolsByAgent constructs each agent's domain tools on a throwaway
// nil-store ToolSet. Construction only captures closures, so the stores are
// never dereferenced here; the objects are used for identity/description/schema
// only.
//
// SDK defaults (Read/Write/Edit/MultiEdit/LS/Glob/Grep/Bash) are intentionally
// absent: every agent already owns them and their documentation lives in
// Prompt(), which this catalog does not expose. With no row they pass through
// the resolver untouched.
func builtinToolsByAgent() map[string][]actool.CoreTool {
	ts := NewToolSet(nil, "")
	return map[string][]actool.CoreTool{
		"mainagent": ts.MainAgentTools(),
		"planner":   ts.PlannerTools(),
		"worker":    ts.WorkerTools(),
		// The goal decomposer needs the two submission tools it uses to write
		// goals and constraints.
		"goals": {ts.setGoals(), ts.setConstraints()},
		// Auto is a task-less platform operator (uses add_task_hint for task
		// handoff rather than task-only report_finding). Pentest keeps the full
		// solo reporting/asset baseline. Other domain tools stay manually bindable.
		"auto":    {ts.insertAssets(), ts.addCompanyScope(), ts.listAssets(), ts.listCompanies()},
		"pentest": {ts.listAssets(), ts.insertAssets(), ts.addFinding(), ts.listFindings(), ts.listCompanies(), ts.saveTaskCredential(), ts.listTaskCredentials(), ts.dnsLookup()},
	}
}

// defaultUnbound lists catalog entries that ship bound to nobody. They remain
// visible and manually bindable, and some agent's base still constructs them so
// a later rebind resolves. goal_met bypasses per-goal proof and can end the
// whole task, which is risky enough to require opt-in.
var defaultUnbound = map[string]bool{"goal_met": true}

// BuiltinToolSeeds expands and merges the agent sets. A name seen for several
// agents becomes one seed with the union of bindings; first occurrence fixes
// the order. defaultUnbound keys are emitted with an empty, non-nil binding.
func BuiltinToolSeeds() []ToolSeed {
	byAgent := builtinToolsByAgent()
	order := []string{"mainagent", "goals", "planner", "worker", "auto", "pentest"}

	type entry struct {
		tool   actool.CoreTool
		agents []string
	}
	seen := map[string]*entry{}
	var keys []string
	for _, agentKey := range order {
		for _, tool := range byAgent[agentKey] {
			name := tool.Name()
			e, ok := seen[name]
			if !ok {
				e = &entry{tool: tool}
				seen[name] = e
				keys = append(keys, name)
			}
			e.agents = append(e.agents, agentKey)
		}
	}

	out := make([]ToolSeed, 0, len(keys))
	for _, key := range keys {
		e := seen[key]
		agents := e.agents
		if defaultUnbound[key] {
			agents = []string{}
		}
		out = append(out, ToolSeed{Key: key, Desc: e.tool.Description(), Schema: e.tool.InputSchema(), Agents: agents})
	}
	checkpoint := checkpointTool()
	out = append(out, ToolSeed{Key: checkpoint.Name(), Desc: checkpoint.Description(), Schema: checkpoint.InputSchema(), Agents: []string{"mainagent", "worker", "auto", "pentest"}})
	return out
}

// ToolResolve is installed by the server. It filters the assembled list by the
// tools table (enabled + agent binding) and decorates survivors with the
// persisted description/schema/defaults. Tools without a row pass through.
var ToolResolve func(ctx context.Context, agentKey string, tools []actool.CoreTool) []actool.CoreTool

// DecorateTool shadows the model-facing description and schema and injects
// scalar defaults. Everything else, including the handler, delegates.
func DecorateTool(t actool.CoreTool, desc string, schema map[string]any) actool.CoreTool {
	if desc == "" {
		desc = t.Description()
	}
	if len(schema) == 0 {
		schema = t.InputSchema()
	}
	return &overriddenTool{CoreTool: t, desc: desc, schema: schema}
}

type overriddenTool struct {
	actool.CoreTool
	desc   string
	schema map[string]any
}

func (o *overriddenTool) Description() string         { return o.desc }
func (o *overriddenTool) InputSchema() map[string]any { return o.schema }

func (o *overriddenTool) Call(ctx context.Context, in json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
	return o.CoreTool.Call(ctx, injectDefaults(in, o.schema), tc)
}

// injectDefaults merges declared scalar defaults into omitted or empty/null
// parameters. Structure is not modified. Input that is not a JSON object is
// returned unchanged.
func injectDefaults(in json.RawMessage, schema map[string]any) json.RawMessage {
	defaults := scalarDefaults(schema)
	if len(defaults) == 0 {
		return in
	}
	fields := map[string]json.RawMessage{}
	if len(in) > 0 {
		if err := json.Unmarshal(in, &fields); err != nil {
			return in
		}
	}
	changed := false
	for name, value := range defaults {
		if current, ok := fields[name]; !ok || isEmptyJSON(current) {
			fields[name] = value
			changed = true
		}
	}
	if !changed {
		return in
	}
	merged, err := json.Marshal(fields)
	if err != nil {
		return in
	}
	return merged
}

// scalarDefaults collects defaults for scalar properties. Composite defaults
// are skipped because merging them has no obvious semantics.
func scalarDefaults(schema map[string]any) map[string]json.RawMessage {
	props, _ := schema["properties"].(map[string]any)
	if len(props) == 0 {
		return nil
	}
	out := map[string]json.RawMessage{}
	for name, raw := range props {
		prop, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		value, ok := prop["default"]
		if !ok || value == nil {
			continue
		}
		switch prop["type"] {
		case "string", "integer", "number", "boolean":
			if encoded, err := json.Marshal(value); err == nil {
				out[name] = encoded
			}
		}
	}
	return out
}

func isEmptyJSON(raw json.RawMessage) bool { return string(raw) == "null" || string(raw) == `""` }

// aliasTool changes only the dispatched name. The wrapped handler, schema,
// prompt and permissions are reused, so model spelling drift reaches the same
// implementation without showing a second schema.
type aliasTool struct {
	actool.CoreTool
	name string
}

func (a *aliasTool) Name() string { return a.name }

// toolAliasNames returns the lowercase, snake_case and uppercase forms of a
// CamelCase name, minus duplicates and the original. An already-lowercase name
// needs no aliases.
func toolAliasNames(name string) []string {
	if name == strings.ToLower(name) {
		return nil
	}
	candidates := []string{strings.ToLower(name), camelToSnake(name), strings.ToUpper(name)}
	seen := map[string]bool{name: true}
	out := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate == "" || seen[candidate] {
			continue
		}
		seen[candidate] = true
		out = append(out, candidate)
	}
	return out
}

// camelToSnake separates CamelCase words and lowercases them. A run of capitals
// stays together (LS → ls) except for the boundary before a following word.
func camelToSnake(s string) string {
	runes := []rune(s)
	var b strings.Builder
	for i, r := range runes {
		if r < 'A' || r > 'Z' {
			b.WriteRune(r)
			continue
		}
		if i > 0 {
			prev := runes[i-1]
			var next rune
			if i+1 < len(runes) {
				next = runes[i+1]
			}
			if prev >= 'a' && prev <= 'z' || next >= 'a' && next <= 'z' {
				b.WriteByte('_')
			}
		}
		b.WriteRune(r + ('a' - 'A'))
	}
	return b.String()
}

// buildToolAliasMap maps casing and snake_case aliases back to their canonical
// registered tool name without duplicating tool schemas or forcing deferred
// search tools onto sessions that have no real deferred tools.
func buildToolAliasMap(tools []actool.CoreTool) map[string]string {
	if len(tools) == 0 {
		return nil
	}
	taken := make(map[string]bool, len(tools))
	for _, tool := range tools {
		taken[tool.Name()] = true
	}
	aliases := map[string]string{}
	for _, tool := range tools {
		canonical := tool.Name()
		for _, alias := range toolAliasNames(canonical) {
			if taken[alias] {
				continue
			}
			taken[alias] = true
			aliases[alias] = canonical
		}
	}
	if len(aliases) == 0 {
		return nil
	}
	return aliases
}

// addToolAliases appends callable aliases and marks them deferred so the model
// sees only the official names. An alias never shadows a real or already
// deferred name.
func addToolAliases(tools []actool.CoreTool, deferred []string) ([]actool.CoreTool, []string) {
	taken := map[string]bool{}
	for _, tool := range tools {
		taken[tool.Name()] = true
	}
	for _, name := range deferred {
		taken[name] = true
	}
	out := tools
	extra := deferred
	for _, tool := range tools {
		for _, alias := range toolAliasNames(tool.Name()) {
			if taken[alias] {
				continue
			}
			taken[alias] = true
			out = append(out, &aliasTool{CoreTool: tool, name: alias})
			extra = append(extra, alias)
		}
	}
	return out, extra
}
