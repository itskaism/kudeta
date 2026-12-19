// SPDX-License-Identifier: AGPL-3.0-or-later
// System-prompt rendering: stored template first, built-in fallback always.

package agent

import (
	"strings"
	"text/template"
	"time"
)

// PromptOverride returns the stored system-prompt template for an agent key and
// whether one exists. The server binds it to the persisted prompt table. A nil
// hook, or no row for the key, means the built-in body is used unchanged.
var PromptOverride func(agentKey string) (string, bool)

// Prompt variables. Each struct matches the variables documented for its agent,
// so stored templates can reference exactly those fields; anything else fails
// execution and the built-in body is rendered instead.
type PlannerVars struct{ Goal, Scope, AssetSummary, DataDir, Now string }
type WorkerVars struct{ ProxyAddr, WorkerName, DataDir, Now string }
type MainVars struct{ Goal, AssetSummary, FindingsSummary, DataDir, Now string }
type GoalsVars struct{ EngagementDescription, DataDir, Now string }

// nowStr is the {{.Now}} value at date precision so custom prompts using
// {{.Now}} stay stable across turns and preserve prompt-cache hits.
func nowStr() string { return time.Now().Format("2006-01-02 MST") }

// renderSystem renders the editable prompt body for agentKey. A non-empty
// stored template beats the built-in default; both are executed as templates.
// Any stored-template failure falls back to the default, and a default failure
// falls back to the raw default text. Callers append code-owned tails after the
// returned body, so those remain uneditable.
func renderSystem(agentKey, def string, vars any) string {
	tmpl := def
	if PromptOverride != nil {
		if stored, ok := PromptOverride(agentKey); ok && stored != "" {
			tmpl = stored
		}
	}
	if out, err := renderTmpl(tmpl, vars); err == nil {
		return out
	}
	if out, err := renderTmpl(def, vars); err == nil {
		return out
	}
	return def
}

func renderTmpl(tmpl string, vars any) (string, error) {
	t, err := template.New("prompt").Option("missingkey=error").Parse(tmpl)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	if err := t.Execute(&out, vars); err != nil {
		return "", err
	}
	return out.String(), nil
}
