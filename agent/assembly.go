// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log"
	"runtime/debug"
	"time"

	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
)

// DeferredInfo describes the deferred MCP layer for one assembled agent: every
// MCP name whose schema is withheld, the non-skill-gated subset listed in the
// system prompt, the shared unlock gate, and the replay hook used to rebuild
// the gate after a resume. FindingGuidance is derived from the final permitted
// tools, after catalog overrides.
type DeferredInfo struct {
	FindingGuidance string
	Deferred        []string
	GlobalNames     []string
	Unlock          *actool.UnlockSet
	UnlockSkill     func(skillName string)
}

// ToolAugment is installed by the server. It returns the extra skill/MCP tools
// for an agent together with their deferral wiring. A nil hook means built-in
// tools only.
var ToolAugment func(ctx context.Context, agentKey string) (extra []actool.CoreTool, def DeferredInfo, cleanup func())

// AugmentTools produces the final tool list for one run. The order matters:
// augmentation first, then the DB resolver (the tools table has final say over
// built-ins), then finding guidance, aliases, and finally the safety fences so
// they cover every reachable tool. Built-in base tools are never removed here.
func AugmentTools(ctx context.Context, agentKey string, base []actool.CoreTool) ([]actool.CoreTool, DeferredInfo, func()) {
	info := RunInfoFrom(ctx)
	info.RunID, info.AgentKey = rand.Text(), agentKey
	ctx = WithRunInfo(ctx, info)
	run := &runLifecycle{info: info, startedAt: time.Now().UTC(), loopGuard: newToolCallLoopGuard()}
	ctx = context.WithValue(ctx, runLifecycleKey{}, run)
	base = executionBaseToolsForRole(agentKey, base)
	if OpenRunStore != nil && roleUsesCheckpoint(agentKey) {
		base = append(append([]actool.CoreTool(nil), base...), checkpointTool())
	}
	var (
		def     DeferredInfo
		cleanup = func() {}
		out     = base
	)
	if ToolAugment != nil {
		extra, augmentDef, augmentCleanup := ToolAugment(ctx, agentKey)
		def = augmentDef
		if augmentCleanup != nil {
			cleanup = augmentCleanup
		}
		if len(extra) > 0 {
			combined := make([]actool.CoreTool, 0, len(base)+len(extra))
			combined = append(combined, base...)
			out = append(combined, extra...)
		}
	}
	if ToolResolve != nil {
		out = ToolResolve(ctx, agentKey, out)
	}
	out, def.FindingGuidance = findingWorkflowTools(agentKey, out)
	// A spawned child may request a subset; intersect here, after the catalog
	// and augmentation, so only executable names can survive. Casing aliases are
	// resolved at model-call dispatch in sealedSessionOptions so 0 real deferred
	// tools never force SearchExtraTools/ExecuteExtraTool onto the wire.
	out = restrictRuntimeTools(ctx, agentKey, out)
	def.Deferred, def.GlobalNames = restrictDeferredInfo(out, def.Deferred, def.GlobalNames)
	for _, tool := range out {
		if tool.Name() == "checkpoint_context" {
			run.checkpointAllowed = true
		}
	}
	// The execution boundary opens one per-run egress broker and wraps the
	// network tools; it must cover aliases too. Its session lives until run
	// cleanup so background commands keep a live relay.
	out, boundaryCleanup := applyExecutionBoundary(ctx, out)
	if boundaryCleanup != nil {
		inner := cleanup
		cleanup = func() {
			inner()
			boundaryCleanup()
		}
	}
	// Fences cover every reachable tool, including aliases, augmentations and
	// the boundary wrappers. The workspace fence sits outside the handler so a
	// path is canonicalized before any tool reads or writes it.
	for i, tool := range out {
		out[i] = &runBoundTool{CoreTool: guardPanic(fenceUntrusted(guardWorkspace(tool))), info: info, run: run}
	}
	return out, def, cleanup
}

type runBoundTool struct {
	actool.CoreTool
	info RunInfo
	run  *runLifecycle
}

func (t *runBoundTool) Call(ctx context.Context, in json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
	ctx = context.WithValue(ctx, runInfoKey{}, t.info)
	ctx = context.WithValue(ctx, runLifecycleKey{}, t.run)
	res, err := t.CoreTool.Call(ctx, in, tc)
	if t.run != nil && t.run.activeSession {
		isErr := err != nil || res.IsError
		body := resultText(res)
		if err != nil && body == "" {
			body = err.Error()
		}
		if notices := t.run.recordToolResultNotices(t.Name(), in, body, isErr); len(notices) > 0 {
			for _, note := range notices {
				res.Content = append(res.Content, llm.TextBlock("\n"+note))
			}
		}
	}
	return res, err
}

// restrictDeferredInfo drops deferred/global names whose tool was removed by
// the executable allowlist, so the prompt never advertises a blocked MCP.
func restrictDeferredInfo(out []actool.CoreTool, deferred, global []string) ([]string, []string) {
	keep := make(map[string]bool, len(out))
	for _, tool := range out {
		keep[tool.Name()] = true
	}
	filter := func(names []string) []string {
		if len(names) == 0 {
			return names
		}
		filtered := make([]string, 0, len(names))
		for _, name := range names {
			if keep[name] {
				filtered = append(filtered, name)
			}
		}
		return filtered
	}
	return filter(deferred), filter(global)
}

// guardPanic turns a handler panic into an ordinary tool error. Tool calls run
// on harness goroutines outside the caller's recover scope, so without this a
// single bad handler takes down the process (and the replay repeats it).
func guardPanic(t actool.CoreTool) actool.CoreTool { return &guardedTool{CoreTool: t} }

type guardedTool struct{ actool.CoreTool }

func (g *guardedTool) Call(ctx context.Context, in json.RawMessage, tc *actool.ToolContext) (res actool.Result, err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[tools] %s panic: %v\n%s", g.Name(), r, debug.Stack())
			res = actool.Errorf(fmt.Sprintf("internal error in tool %s: %v (this call has failed; try different arguments or another tool)", g.Name(), r))
			err = nil
		}
	}()
	return g.CoreTool.Call(ctx, in, tc)
}
