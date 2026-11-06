// SPDX-License-Identifier: AGPL-3.0-or-later
// Settlement prompts: per-run budget exhaustion and whole-task timeout.

package agent

import (
	"strings"

	"github.com/Autumn-27/norma/harness"
)

// A settlement prompt is injected when a run stops on MaxTurns or timeout. It
// makes the agent persist pending work and give one plain-text summary. Only the
// body is editable; the disabled-tool policy and turn budget are code-owned.

// WrapupOverride returns an agent's stored per-run wrap-up prompt. A nil hook or
// empty value uses the built-in default.
var WrapupOverride func(agentKey string) (string, bool)

// WrapupMaxTurnsOverride returns an agent's stored wrap-up turn budget. Nil or a
// non-positive value uses the built-in default.
var WrapupMaxTurnsOverride func(agentKey string) (int, bool)

var wrapupDefaults = map[string]string{
	"worker":    settleWrapUpPrompt,
	"planner":   plannerWrapUpDefault,
	"mainagent": mainAgentWrapUpDefault,
}

var wrapupTurnDefaults = map[string]int{
	"worker":    10,
	"planner":   10,
	"mainagent": 10,
}

const genericWrapupTurns = 10

const plannerWrapUpDefault = "Your turn budget for THIS planning round is about to run out — note that only [this round] ends; the system will wake you again as the situation changes to keep planning, the task is not terminated, and you don't need to converge the whole plan here. Land the conclusions this round has already figured out — don't let this round go to waste — but [don't force intents just for the wrap-up] (0 intents this round is still a perfectly normal outcome): (1) if you've identified exploration directions [due for dispatch now], submit them with one add_intent batch call (don't sit on ones you've figured out); (2) for goals proven met by some finding/fact, call prove_goal to mark met (don't miss any); (3) if you've identified a serial exploit chain needing steps, record it with TodoWrite so you can continue dispatching at the next wake. Finish the round directly when done; no summary text needed."

const mainAgentWrapUpDefault = "Your turn budget is about to run out and this interaction is about to end. Do not start any new exploration/operation. Please summarize for the user **in a single standalone sentence of plain text**: current progress, key conclusions, and the suggested next step."

const genericWrapUpDefault = "You are about to be terminated because your budget is exhausted. First write back completed-but-unpersisted results, then summarize **in a single standalone sentence of plain text** what you did and which key conclusions you reached (this sentence is shown as this run's result)."

// WrapupDefault returns the built-in per-run wrap-up body for agentKey.
func WrapupDefault(agentKey string) string {
	if body, ok := wrapupDefaults[agentKey]; ok {
		return body
	}
	return genericWrapUpDefault
}

// WrapupTurnsDefault returns the built-in wrap-up turn budget for agentKey.
func WrapupTurnsDefault(agentKey string) int {
	if turns, ok := wrapupTurnDefaults[agentKey]; ok {
		return turns
	}
	return genericWrapupTurns
}

func resolveWrapup(agentKey string) string {
	if WrapupOverride != nil {
		if body, ok := WrapupOverride(agentKey); ok && strings.TrimSpace(body) != "" {
			return body
		}
	}
	return WrapupDefault(agentKey)
}

func resolveWrapupTurns(agentKey string) int {
	if WrapupMaxTurnsOverride != nil {
		if turns, ok := WrapupMaxTurnsOverride(agentKey); ok && turns > 0 {
			return turns
		}
	}
	return WrapupTurnsDefault(agentKey)
}

// wrapupSettlement resolves one per-run settlement. Resolution happens per run,
// so edits apply on the next run without a restart.
func wrapupSettlement(agentKey string, disabledTools []string) *harness.Settlement {
	return &harness.Settlement{
		Prompt:        resolveWrapup(agentKey),
		DisabledTools: disabledTools,
		MaxTurns:      resolveWrapupTurns(agentKey),
	}
}

// The task-timeout set is separate from the per-run set: it says the whole task
// ends, not that one run ran out. Only worker and planner define it.
var (
	WrapupTaskTimeoutOverride      func(agentKey string) (string, bool)
	WrapupTaskTimeoutTurnsOverride func(agentKey string) (int, bool)
)

var taskTimeoutWrapupDefaults = map[string]string{
	"worker":  workerTaskTimeoutDefault,
	"planner": plannerTaskTimeoutDefault,
}

const workerTaskTimeoutDefault = "**The entire task has reached its timeout limit and is about to end** (not your run's budget — the whole engagement is out of time). This is the last chance: (1) write back [ALL] content you've identified but not yet persisted — new assets with insert_assets, exploration conclusions/facts with record_fact, confirmed findings with report_finding; (2) do not start any new commands/probes; (3) **finally, in a single standalone sentence of plain text** summarize your key conclusions on this intent."

const plannerTaskTimeoutDefault = "**The entire task has reached its timeout limit and is about to end** (not this round — the whole task terminates). Based on the current [full] set of facts and findings, make the final goal judgment: for goals proven met by evidence, call prove_goal to mark met (don't miss any). **Do not generate any new intents** (any intent dispatched now won't be executed). Conclude once judged; no summary text needed."

// TaskTimeoutWrapupDefault returns the built-in timeout body, or "" when the
// agent has no task-timeout prompt.
func TaskTimeoutWrapupDefault(agentKey string) string {
	return taskTimeoutWrapupDefaults[agentKey]
}

// resolveTaskTimeoutWrapup returns an override when non-empty, else the default.
// An empty result means the caller keeps the per-run prompt.
func resolveTaskTimeoutWrapup(agentKey string) string {
	if WrapupTaskTimeoutOverride != nil {
		if body, ok := WrapupTaskTimeoutOverride(agentKey); ok && strings.TrimSpace(body) != "" {
			return body
		}
	}
	return TaskTimeoutWrapupDefault(agentKey)
}

func resolveTaskTimeoutTurns(agentKey string) int {
	if WrapupTaskTimeoutTurnsOverride != nil {
		if turns, ok := WrapupTaskTimeoutTurnsOverride(agentKey); ok && turns > 0 {
			return turns
		}
	}
	return resolveWrapupTurns(agentKey)
}

// wrapupSettlementForTask builds a settlement aware of the task deadline. When
// the run is clamped, the prompt is selected at settlement time by the real
// reason: task timeout gets the task-timeout body, while MaxTurns inside the
// clamped window keeps the per-run body.
func wrapupSettlementForTask(agentKey string, disabledTools []string, clamped bool) *harness.Settlement {
	perRun := resolveWrapup(agentKey)
	settlement := &harness.Settlement{
		Prompt:        perRun,
		DisabledTools: disabledTools,
		MaxTurns:      resolveWrapupTurns(agentKey),
	}
	if !clamped {
		return settlement
	}
	timeoutBody := resolveTaskTimeoutWrapup(agentKey)
	if timeoutBody == "" {
		return settlement
	}
	settlement.PromptByReason = map[harness.TerminalReason]string{
		harness.ReasonTimeout:  timeoutBody,
		harness.ReasonMaxTurns: perRun,
	}
	settlement.MaxTurns = resolveTaskTimeoutTurns(agentKey)
	return settlement
}
