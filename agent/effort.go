// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"strings"

	"github.com/Autumn-27/norma/llm"
	"github.com/itskaism/kudeta/db"
)

// DefaultEffortForRole returns the default reasoning effort tier for a built-in
// agent role when no explicit effort override is set, or "" for unknown roles.
func DefaultEffortForRole(agentKey string) string {
	switch strings.ToLower(strings.TrimSpace(agentKey)) {
	case "goals", "reporter", "compactor":
		return "low"
	case "planner", "worker", "mainagent", "auto":
		return "medium"
	case "retester", "pentest":
		return "high"
	default:
		return ""
	}
}

// EffortProvider is an optional interface implemented by providers that can
// derive an effort-tiered provider while sharing underlying transport and
// rate-limit resources.
type EffortProvider interface {
	ProviderForEffort(effort string) llm.Provider
}

// configuredEffortProvider lets a provider declare that an operator explicitly
// configured a fixed reasoning effort on the underlying profile, so role-level
// fallback defaults do not override it.
type configuredEffortProvider interface {
	ConfiguredEffort() string
}

// applyRoleEffort resolves role-based reasoning effort for a run:
//  1. An explicit effort argument or RunInfo.ReasoningEffort on ctx always wins.
//  2. Otherwise, if the provider declares an operator-configured profile effort,
//     that profile effort is preserved untouched.
//  3. Otherwise, DefaultEffortForRole(agentKey) is applied as a non-intrusive
//     fallback to RunInfo and, when supported, via EffortProvider.
//
// Mock or test providers that do not implement EffortProvider are returned
// unchanged.
func applyRoleEffort(ctx context.Context, prov llm.Provider, agentKey, explicit string) (context.Context, llm.Provider) {
	hasExplicit := false
	effort := ""

	if norm, err := db.NormalizeRuntimeEffort(explicit); err == nil && norm != "" {
		effort = norm
		hasExplicit = true
	} else if existing := strings.TrimSpace(ReasoningEffortFrom(ctx)); existing != "" {
		if norm, err := db.NormalizeRuntimeEffort(existing); err == nil && norm != "" {
			effort = norm
		} else {
			effort = existing
		}
		hasExplicit = true
	} else {
		effort = DefaultEffortForRole(agentKey)
	}

	if effort == "" {
		return ctx, prov
	}

	if !hasExplicit {
		if cp, ok := prov.(configuredEffortProvider); ok && strings.TrimSpace(cp.ConfiguredEffort()) != "" {
			return ctx, prov
		}
		ctx = WithRunInfo(ctx, RunInfo{AgentKey: agentKey, ReasoningEffort: effort})
	} else if ReasoningEffortFrom(ctx) != effort {
		ctx = WithRunInfo(ctx, RunInfo{ReasoningEffort: effort})
	}

	if prov != nil {
		if ep, ok := prov.(EffortProvider); ok {
			if derived := ep.ProviderForEffort(effort); derived != nil {
				prov = derived
			}
		}
	}
	return ctx, prov
}
