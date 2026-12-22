// SPDX-License-Identifier: AGPL-3.0-or-later
// Run capture: SDK events become activity records, usage and approval context.

package agent

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/intercept"
	"github.com/itskaism/kudeta/sidequestion"
)

// captureRun runs one prompt to completion on a fresh session and emits one
// coalesced activity record per step (tool_use, tool_result, text, thinking,
// result). Every LLM agent shares it so execution is visible rather than a
// black box. Only Kind/Tool/ToolUseID/IsError/Summary/Detail are set; the
// caller's emit adds run attribution. Streaming text/thinking deltas are
// merged into whole messages. Returns final text and the terminal error.
func captureRun(ctx context.Context, opts agentcore.Options, input string, emit func(db.Activity)) (string, harness.TerminalReason, error) {
	s := agentcore.NewSession(sealedSessionOptions(opts))
	defer s.Close() // release the session's task manager (temp dir + processes)
	return captureRunSession(ctx, s, input, emit)
}

// captureRunSession is captureRun on an existing session, so several prompts
// can share one conversation (e.g. a settlement round continuing a worker's
// context after max_turns).
func captureRunSession(ctx context.Context, s *agentcore.Session, input string, emit func(db.Activity)) (string, harness.TerminalReason, error) {
	ctx, trace := intercept.WithTrace(ctx, input, approvalHistory(s.Messages()))
	defer trace.Finish()
	var reason harness.TerminalReason
	rec := func(r db.Activity) {
		if r.Kind == "text" || r.Kind == "tool_result" {
			trace.Append(db.InterceptContextEntry{Kind: r.Kind, Tool: r.Tool, ToolUseID: r.ToolUseID, Text: r.Detail, IsError: r.IsError})
		}
		if emit != nil {
			emit(r)
		}
	}
	toolNames := map[string]string{} // tool_use id -> name, to label its result
	var activeTools []string         // active tool_use ids in launch order

	var pending strings.Builder
	var pendingKind string
	flush := func() {
		if pending.Len() == 0 {
			return
		}
		text := strings.TrimSpace(pending.String())
		kind := pendingKind
		pending.Reset()
		pendingKind = ""
		if text != "" {
			rec(db.Activity{Kind: kind, Summary: firstLine(text, 200), Detail: text})
		}
	}
	addDelta := func(kind, text string) {
		if text == "" {
			return
		}
		if pendingKind != "" && pendingKind != kind {
			flush()
		}
		pendingKind = kind
		pending.WriteString(text)
	}
	lastTool := &runTrace{startedAt: time.Now()}
	var lastUsage *llm.Usage

	var finalText string
	var runErr error
	for ev, err := range s.Prompt(ctx, input) {
		if err != nil {
			flush()
			if ctx.Err() != nil { // engine/user cancel, not a provider fault
				summary, detail := terminalText(ctx, &harness.Terminal{Reason: reason, Err: ctx.Err()}, lastTool)
				rec(activityWithUsage(db.Activity{Kind: "result", Summary: firstLine(summary, 400), Detail: detail}, lastUsage))
				return finalText, reason, ctx.Err()
			}
			rec(activityWithUsage(db.Activity{Kind: "result", IsError: true, Summary: "execution error: " + err.Error(), Detail: err.Error()}, lastUsage))
			return finalText, reason, err
		}
		switch ev.Kind {
		case harness.KindToolUse:
			if ev.ToolUse == nil {
				continue
			}
			flush()
			toolNames[ev.ToolUse.ID] = ev.ToolUse.Name
			activeTools = append(activeTools, ev.ToolUse.ID)
			in := string(ev.ToolUse.Input)
			lastTool.start(ev.ToolUse.ID, ev.ToolUse.Name, in)
			trace.Start(ev.ToolUse.ID, ev.ToolUse.Name, ev.ToolUse.Input)
			rec(db.Activity{Kind: "tool_use", Tool: ev.ToolUse.Name, ToolUseID: ev.ToolUse.ID,
				Summary: ev.ToolUse.Name + " " + firstLine(in, 200), Detail: in})
		case harness.KindToolResult:
			if ev.ToolResult == nil {
				continue
			}
			flush()
			out := blocksText(ev.ToolResult.Content)
			activeTools = removeActiveTool(activeTools, ev.ToolResult.ToolUseID)
			lastTool.done(ev.ToolResult.ToolUseID)
			trace.Complete(ev.ToolResult.ToolUseID, out, ev.ToolResult.IsError)
			rec(db.Activity{Kind: "tool_result", Tool: toolNames[ev.ToolResult.ToolUseID], ToolUseID: ev.ToolResult.ToolUseID,
				IsError: ev.ToolResult.IsError, Summary: firstLine(out, 200), Detail: out})
		case harness.KindProgress:
			tuid, tail := decodeProgressEvent(ev.Text, activeTools)
			if tail == "" {
				continue
			}
			if emit != nil {
				emit(db.Activity{
					Kind:      "progress",
					Tool:      toolNames[tuid],
					ToolUseID: tuid,
					Summary:   firstLine(tail, 200),
					Detail:    tail,
				})
			}
		case harness.KindText:
			addDelta("text", ev.Text)
		case harness.KindThinking:
			addDelta("thinking", ev.Text)
		case harness.KindUsage:
			// Live cumulative count per model turn: a non-rendered usage record.
			// The buffer stays because the final answer may still be in it.
			if ev.Usage != nil {
				u := *ev.Usage
				lastUsage = &u
				rec(db.Activity{Kind: "usage",
					InputTokens: &u.InputTokens, OutputTokens: &u.OutputTokens,
					CacheReadTokens: &u.CacheReadTokens, CacheWriteTokens: &u.CacheWriteTokens})
			}
		case harness.KindResult:
			if ev.Terminal == nil {
				continue
			}
			if ev.Terminal.Reason != harness.ReasonAbortedStreaming {
				sidequestion.Finish(ctx, ev.Terminal.Messages)
			}
			finalText = ev.Terminal.Text
			reason = ev.Terminal.Reason
			// The buffered tail is normally the final answer; drop it so the
			// result row is the only copy.
			if pendingKind == "text" && strings.TrimSpace(pending.String()) == strings.TrimSpace(ev.Terminal.Text) {
				pending.Reset()
				pendingKind = ""
			}
			flush() // trailing thinking or pre-result text
			summary, detail := ev.Terminal.Text, ev.Terminal.Text
			if summary == "" || ev.Terminal.Reason == harness.ReasonAbortedTools || ev.Terminal.Reason == harness.ReasonAbortedStreaming {
				summary, detail = terminalText(ctx, ev.Terminal, lastTool)
			}
			u := ev.Terminal.Usage
			rec(db.Activity{Kind: "result", IsError: ev.Terminal.Err != nil,
				Summary: firstLine(summary, 400), Detail: detail,
				InputTokens: &u.InputTokens, OutputTokens: &u.OutputTokens,
				CacheReadTokens: &u.CacheReadTokens, CacheWriteTokens: &u.CacheWriteTokens})
			if ev.Terminal.Err != nil {
				runErr = ev.Terminal.Err
			}
		}
	}
	flush() // safety for a stream that ended without a result event
	return finalText, reason, runErr
}

// removeActiveTool drops the matching tool_use id from the active stack.
func removeActiveTool(active []string, id string) []string {
	for i := len(active) - 1; i >= 0; i-- {
		if active[i] == id {
			return append(active[:i], active[i+1:]...)
		}
	}
	return active
}

// decodeProgressEvent unwraps a kudeta_progress JSON envelope when present,
// otherwise falling back to ev.Text and the most recent active tool_use id.
func decodeProgressEvent(text string, activeTools []string) (toolUseID, tail string) {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "{") {
		var payload jobProgressPayload
		if json.Unmarshal([]byte(trimmed), &payload) == nil && payload.KudetaProgress > 0 {
			toolUseID = payload.ToolUseID
			if toolUseID == "" && len(activeTools) > 0 {
				toolUseID = activeTools[len(activeTools)-1]
			}
			return toolUseID, payload.Tail
		}
	}
	if len(activeTools) > 0 {
		toolUseID = activeTools[len(activeTools)-1]
	}
	return toolUseID, text
}

// activityWithUsage copies the four token pointers onto a record when usage is
// known; nil leaves it untouched.
func activityWithUsage(activity db.Activity, usage *llm.Usage) db.Activity {
	if usage == nil {
		return activity
	}
	u := *usage
	activity.InputTokens = &u.InputTokens
	activity.OutputTokens = &u.OutputTokens
	activity.CacheReadTokens = &u.CacheReadTokens
	activity.CacheWriteTokens = &u.CacheWriteTokens
	return activity
}

// blocksText joins the text blocks of a tool result with newlines.
func blocksText(blocks []llm.ContentBlock) string {
	var b strings.Builder
	for _, block := range blocks {
		if block.Type != llm.BlockText || block.Text == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(block.Text)
	}
	return b.String()
}

// firstLine is a one-line, rune-capped preview for a summary column.
func firstLine(s string, max int) string {
	s = strings.TrimSpace(s)
	if before, _, found := strings.Cut(s, "\n"); found {
		s = before
	}
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max]) + "…"
	}
	return s
}

// approvalHistory renders the visible conversation for the approval audit:
// text, tool-use and tool-result entries only; thinking is omitted. The judge
// receives a bounded pairing from this, never assistant prose wholesale.
func approvalHistory(messages []llm.Message) []db.InterceptContextEntry {
	var entries []db.InterceptContextEntry
	for _, message := range messages {
		for _, block := range message.Content {
			entry := db.InterceptContextEntry{Kind: string(message.Role)}
			switch block.Type {
			case llm.BlockText:
				entry.Text = block.Text
			case llm.BlockToolUse:
				entry.Kind, entry.Tool, entry.ToolUseID, entry.Text = "tool_use", block.Name, block.ID, string(block.Input)
			case llm.BlockToolResult:
				entry.Kind, entry.ToolUseID, entry.Text, entry.IsError = "tool_result", block.ToolUseID, blocksText(block.Content), block.IsError
			default:
				continue
			}
			entries = append(entries, entry)
		}
	}
	return entries
}
