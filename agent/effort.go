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

type providerUnwrapper interface {
	Unwrap() llm.Provider
}

type roleDefaultEffortKey struct{}

// WithReasoningEffort attaches an explicit per-run reasoning effort override to
// ctx. Explicit overrides win over both role defaults and operator-configured
// profile effort.
func WithReasoningEffort(ctx context.Context, effort string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	norm, err := db.NormalizeRuntimeEffort(effort)
	if err != nil || norm == "" {
		return ctx
	}
	return WithRunInfo(ctx, RunInfo{ReasoningEffort: norm})
}

// WithRoleDefaultEffort attaches a non-intrusive role-default reasoning effort
// fallback to ctx. Unlike WithReasoningEffort, a role default yields to any
// explicit operator-configured profile ReasoningEffort or explicit run override.
func WithRoleDefaultEffort(ctx context.Context, effort string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	norm, err := db.NormalizeRuntimeEffort(effort)
	if err != nil || norm == "" {
		return ctx
	}
	return context.WithValue(ctx, roleDefaultEffortKey{}, norm)
}

// RoleDefaultEffortFrom returns the role-default reasoning effort fallback
// attached to ctx, or "" when unset.
func RoleDefaultEffortFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	eff, _ := ctx.Value(roleDefaultEffortKey{}).(string)
	return strings.TrimSpace(eff)
}

// unwrapProvider follows Unwrap() llm.Provider links to the innermost wrapped
// provider, bounded against cycles.
func unwrapProvider(p llm.Provider) llm.Provider {
	cur := p
	for range 32 {
		if cur == nil {
			return nil
		}
		u, ok := cur.(providerUnwrapper)
		if !ok {
			return cur
		}
		next := u.Unwrap()
		if next == nil || next == cur {
			return cur
		}
		cur = next
	}
	return cur
}

// hasConfiguredEffort reports whether p or any provider reached via Unwrap()
// declares an explicit operator-configured profile reasoning effort.
func hasConfiguredEffort(p llm.Provider) bool {
	cur := p
	for range 32 {
		if cur == nil {
			return false
		}
		if cp, ok := cur.(configuredEffortProvider); ok && strings.TrimSpace(cp.ConfiguredEffort()) != "" {
			return true
		}
		u, ok := cur.(providerUnwrapper)
		if !ok {
			return false
		}
		next := u.Unwrap()
		if next == nil || next == cur {
			return false
		}
		cur = next
	}
	return false
}

// applyRoleEffort resolves role-based reasoning effort for a run without
// replacing outer provider wrappers (such as llmrec.Recorder,
// sidequestion.boundProvider, or llmpool.Pool):
//  1. An explicit effort argument or RunInfo.ReasoningEffort on ctx always wins
//     and is carried as an explicit override.
//  2. Otherwise, DefaultEffortForRole(agentKey) is always attached via
//     WithRoleDefaultEffort, even when the head provider has an explicit
//     operator-configured profile effort. Each concrete provider/pool member
//     checks its own cfg.ReasoningEffort per call so pinned profiles keep their
//     explicit effort while rotated pins and failover successors with unset
//     ReasoningEffort still receive the role default.
func applyRoleEffort(ctx context.Context, prov llm.Provider, agentKey, explicit string) (context.Context, llm.Provider) {
	if ctx == nil {
		ctx = context.Background()
	}

	if norm, err := db.NormalizeRuntimeEffort(explicit); err == nil && norm != "" {
		if ReasoningEffortFrom(ctx) != norm {
			ctx = WithReasoningEffort(ctx, norm)
		}
		return ctx, prov
	}

	if existing := strings.TrimSpace(ReasoningEffortFrom(ctx)); existing != "" {
		if norm, err := db.NormalizeRuntimeEffort(existing); err == nil && norm != "" && norm != existing {
			ctx = WithReasoningEffort(ctx, norm)
		}
		return ctx, prov
	}

	roleEffort := DefaultEffortForRole(agentKey)
	if roleEffort == "" {
		return ctx, prov
	}
	return WithRoleDefaultEffort(ctx, roleEffort), prov
}
