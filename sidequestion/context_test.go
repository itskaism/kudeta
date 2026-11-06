// SPDX-License-Identifier: AGPL-3.0-or-later

package sidequestion

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/norma/llm"
)

type iterSeq = iter.Seq2[llm.StreamEvent, error]

// replaySource serves completed exchanges after a cursor in pages, like the
// database replay. It records every cursor it was asked for.
func replaySource(history []Exchange, memory *Memory, pageSize int, loads *[]int64) Replay {
	return Replay{
		Memory: *memory,
		Load: func(_ context.Context, after int64) ([]Exchange, error) {
			if loads != nil {
				*loads = append(*loads, after)
			}
			var page []Exchange
			for _, e := range history {
				if e.Ordinal > after && e.Status == "completed" {
					page = append(page, e)
					if len(page) == pageSize {
						break
					}
				}
			}
			return page, nil
		},
		Save: func(_ context.Context, value Memory) error { *memory = value; return nil },
	}
}

func completedHistory(n int) []Exchange {
	history := make([]Exchange, 0, n)
	for i := 1; i <= n; i++ {
		history = append(history, Exchange{
			Ordinal: int64(i), Question: fmt.Sprintf("question-%d", i),
			Answer: "historical answer", Status: "completed", SnapshotAt: time.Unix(int64(i), 0),
		})
	}
	return history
}

// summaryAware answers summary calls with a stable summary and real answers
// with a fixed reply. It records both counts and every answer request.
func summaryProvider(t *testing.T, answers *[]llm.CompletionRequest, summaries *int) fakeProvider {
	t.Helper()
	return fakeProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		if req.Thinking == "disabled" {
			*summaries++
			if len(req.Tools) != 0 {
				t.Error("summary request carried tools")
			}
			if !utf8.ValidString(req.Messages[0].Text()) {
				t.Error("summary request split a rune")
			}
			return assistant("EARLY-DECISION-ALPHA; historical discussion, not current evidence"), "end_turn", llm.Usage{InputTokens: 11}, nil
		}
		if answers != nil {
			*answers = append(*answers, req)
		}
		return assistant("answer"), "end_turn", llm.Usage{InputTokens: 7}, nil
	}}
}

// TestReplayBoundaryRollingSummaryAndRestart pins the 20-exchange verbatim cap:
// everything older folds into one rolling summary, the persisted ordinal
// advances, and a restart reuses the summary instead of re-summarizing.
func TestReplayBoundaryRollingSummaryAndRestart(t *testing.T) {
	for _, n := range []int{19, 20, 21, 50} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			history := completedHistory(n)
			history[0].Answer = "EARLY-DECISION-ALPHA"
			var answers []llm.CompletionRequest
			summaries := 0
			provider := summaryProvider(t, &answers, &summaries)
			snapshot := Snapshot{Request: fixture(), Model: Model{WindowTokens: 200000}}
			var memory Memory
			replay := replaySource(history, &memory, 20, nil)

			out, info, err := (SideQuestionService{Provider: provider}).Respond(t.Context(), snapshot, "what was my first decision?", replay, ContextOptions{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if info.RecentExchanges != min(n, MaxRecentExchanges) {
				t.Fatalf("verbatim cap: %d", info.RecentExchanges)
			}
			if want := int64(max(0, n-MaxRecentExchanges)); memory.Through != want {
				t.Fatalf("through=%d want %d", memory.Through, want)
			}
			if out.Usage.InputTokens != 11*summaries+7 {
				t.Fatalf("usage lost summaries: %+v", out.Usage)
			}
			if len(answers) != 1 || !strings.Contains(string(mustJSON(t, answers[0])), "EARLY-DECISION-ALPHA") {
				t.Fatal("early decision unavailable to the answer")
			}

			// Restart: the persisted summary must be reused untouched.
			before := summaries
			if _, _, err = (SideQuestionService{Provider: provider}).Respond(t.Context(), snapshot, "continue after restart", replaySource(history, &memory, 20, nil), ContextOptions{}, nil); err != nil {
				t.Fatal(err)
			}
			if summaries != before {
				t.Fatalf("summary regenerated after restart: %d→%d", before, summaries)
			}
		})
	}
}

func TestReplayCursorValidation(t *testing.T) {
	cases := map[string][]Exchange{
		"duplicate":  {{Ordinal: 1, Status: "completed"}, {Ordinal: 1, Status: "completed"}},
		"descending": {{Ordinal: 2, Status: "completed"}, {Ordinal: 1, Status: "completed"}},
		"running":    {{Ordinal: 1, Status: "running"}},
	}
	for name, page := range cases {
		t.Run(name, func(t *testing.T) {
			saved := 0
			replay := Replay{Load: func(context.Context, int64) ([]Exchange, error) { return page, nil }}
			replay.Save = func(context.Context, Memory) error { saved++; return nil }
			_, _, err := (SideQuestionService{Provider: fakeProvider{}}).Respond(t.Context(), Snapshot{Request: fixture()}, "q", replay, ContextOptions{}, nil)
			if !errors.Is(err, errSideHistoryCursor) || saved != 0 {
				t.Fatalf("cursor validation: %v saves=%d", err, saved)
			}
		})
	}
}

// TestSummaryCallCapAndStaticOversize drives both absolute limits: a single
// enormous base exhausts the 12-call cap, and an oversized static part is
// rejected before any call.
func TestSummaryCallCapAndStaticOversize(t *testing.T) {
	calls := 0
	provider := fakeProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		calls++
		if req.Thinking != "disabled" {
			t.Fatal("oversized request reached the answer call")
		}
		return assistant("bounded summary"), "end_turn", llm.Usage{OutputTokens: 1}, nil
	}}
	snapshot := Snapshot{Request: fixture(), Model: Model{WindowTokens: 32000}}
	snapshot.Request.Messages = []llm.Message{llm.UserText(strings.Repeat("x", 1200000))}
	out, _, err := (SideQuestionService{Provider: provider}).Respond(t.Context(), snapshot, "q", Replay{}, ContextOptions{}, nil)
	if !errors.Is(err, errSideSummaryCallCap) || calls != 12 || out.Usage.OutputTokens != 12 {
		t.Fatalf("call cap: calls=%d err=%v", calls, err)
	}

	calls = 0
	snapshot.Request.System = []string{strings.Repeat("x", 200000)}
	_, _, err = (SideQuestionService{Provider: provider}).Respond(t.Context(), snapshot, "q", Replay{}, ContextOptions{}, nil)
	if !errors.Is(err, ErrContextBudget) || calls != 0 {
		t.Fatalf("static oversize: calls=%d err=%v", calls, err)
	}
}

// TestSummaryFailuresDoNotAdvanceMemory covers every rejected summary shape
// plus cancellation and a rejected save. Usage still reaches the caller.
func TestSummaryFailuresDoNotAdvanceMemory(t *testing.T) {
	modes := []string{"cancel", "error", "empty", "truncated", "too-large", "tool", "save-failed"}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			provider := fakeProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
				calls++
				usage := llm.Usage{InputTokens: 9}
				if req.Thinking != "disabled" {
					t.Fatal("failed preparation continued to answer")
				}
				switch mode {
				case "cancel":
					cancel()
					return assistant("late"), "end_turn", usage, nil
				case "error":
					return llm.Message{}, "", usage, errors.New("unavailable")
				case "empty":
					return assistant(""), "end_turn", usage, nil
				case "truncated":
					return assistant("partial"), "length", usage, nil
				case "too-large":
					return assistant(strings.Repeat("中", 5000)), "end_turn", usage, nil
				case "tool":
					return toolCall("forbidden", "Bash"), "tool_use", usage, nil
				}
				return assistant("summary"), "end_turn", usage, nil
			}}
			var memory Memory
			replay := replaySource(completedHistory(21), &memory, 20, nil)
			if mode == "save-failed" {
				replay.Save = func(context.Context, Memory) error { return errors.New("cleared") }
			}
			out, _, err := (SideQuestionService{Provider: provider}).Respond(ctx, Snapshot{Request: fixture()}, "q", replay, ContextOptions{}, nil)
			if err == nil || calls != 1 || memory.Through != 0 || out.Usage.InputTokens != 9 {
				t.Fatalf("mode %s: calls=%d memory=%+v out=%+v err=%v", mode, calls, memory, out, err)
			}
		})
	}
}

// TestLongHistoryAndSnapshotStayWithinWindow exercises both compaction paths:
// an oversized exchange and an oversized snapshot prefix. Each must summarize
// in chunks, keep recent tool evidence paired, stay in budget and cache the
// result across a repeat question.
func TestLongHistoryAndSnapshotStayWithinWindow(t *testing.T) {
	for _, hugeHistory := range []bool{false, true} {
		t.Run(fmt.Sprintf("history=%v", hugeHistory), func(t *testing.T) {
			snapshot := Snapshot{Request: fixture(), Model: Model{WindowTokens: 32000, Streaming: false}}
			var history []Exchange
			if hugeHistory {
				history = []Exchange{{Ordinal: 1, Question: "earlier", Answer: strings.Repeat("historical evidence ABC ", 14000), Status: "completed"}}
			} else {
				snapshot.Request.Messages = append([]llm.Message{llm.UserText(strings.Repeat("old tool evidence text ", 9000))}, snapshot.Request.Messages...)
			}
			original := mustJSON(t, snapshot)
			calls, answers := 0, 0
			var final llm.CompletionRequest
			provider := fakeProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
				if req.Thinking == "disabled" {
					calls++
					if len(req.Tools) != 0 || EstimateInputTokens(req)+req.MaxTokens > 32000 {
						t.Fatal("unsafe summary request")
					}
					return assistant("goal, evidence and unresolved questions"), "end_turn", llm.Usage{OutputTokens: 3}, nil
				}
				answers++
				final = req
				return assistant("done"), "end_turn", llm.Usage{OutputTokens: 5}, nil
			}}
			var memory Memory
			out, info, err := (SideQuestionService{Provider: provider}).Respond(t.Context(), snapshot, "progress?", replaySource(history, &memory, 20, nil), ContextOptions{}, nil)
			if err != nil || calls < 1 || calls > 12 || answers != 1 || out.Usage.OutputTokens != 3*calls+5 {
				t.Fatalf("calls=%d answers=%d info=%+v err=%v", calls, answers, info, err)
			}
			if info.EstimatedInputTokens > info.InputBudget {
				t.Fatal("final request over budget")
			}
			if !reflect.DeepEqual(final.Messages, llm.MessagesForAPI(final.Messages)) {
				t.Fatal("tool pairing broken")
			}
			if !strings.Contains(string(mustJSON(t, final)), "verified asset") {
				t.Fatal("recent paired evidence dropped")
			}
			if string(original) != string(mustJSON(t, snapshot)) {
				t.Fatal("main snapshot modified")
			}

			before := calls
			if _, _, err = (SideQuestionService{Provider: provider}).Respond(t.Context(), snapshot, "another question", replaySource(history, &memory, 20, nil), ContextOptions{}, nil); err != nil || calls != before {
				t.Fatalf("summary cache not reused: %d→%d %v", before, calls, err)
			}
			if !hugeHistory {
				snapshot.Version++
				if _, _, err = (SideQuestionService{Provider: provider}).Respond(t.Context(), snapshot, "new snapshot", replaySource(history, &memory, 20, nil), ContextOptions{}, nil); err != nil || calls == before {
					t.Fatalf("stale snapshot cache reused: %v", err)
				}
			}
		})
	}
}

// TestOverflowRecoveryOnceAndAccounting: exactly one retry, only for an
// overflow with no output, and every failed attempt's usage is retained.
func TestOverflowRecoveryOnceAndAccounting(t *testing.T) {
	for _, overflowAgain := range []bool{false, true} {
		t.Run(fmt.Sprintf("again=%v", overflowAgain), func(t *testing.T) {
			answers, summaries := 0, 0
			provider := fakeProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
				if req.Thinking == "disabled" {
					summaries++
					return assistant("summary"), "end_turn", llm.Usage{InputTokens: 3}, nil
				}
				answers++
				if answers == 1 || overflowAgain {
					return llm.Message{}, "", llm.Usage{InputTokens: 5}, errors.New("context_length_exceeded")
				}
				return assistant("recovered"), "end_turn", llm.Usage{InputTokens: 7}, nil
			}}
			snapshot := Snapshot{Request: fixture(), Model: Model{WindowTokens: 32000}}
			snapshot.Request.Messages = append([]llm.Message{llm.UserText(strings.Repeat("old context ", 2000))}, snapshot.Request.Messages...)
			out, info, err := (SideQuestionService{Provider: provider}).Respond(t.Context(), snapshot, "question", Replay{}, ContextOptions{}, nil)
			if answers != 2 || summaries != 1 || !info.OverflowRetried || (err != nil) != overflowAgain {
				t.Fatalf("retry limit: answers=%d summaries=%d info=%+v err=%v", answers, summaries, info, err)
			}
			want := 15
			if overflowAgain {
				want = 13
			}
			if out.Usage.InputTokens != want {
				t.Fatalf("usage=%+v", out.Usage)
			}
		})
	}

	// A stream that already exposed text is never replayed.
	runs := 0
	streamed := fakeProvider{stream: func(context.Context, llm.CompletionRequest) iterSeq {
		return func(yield func(llm.StreamEvent, error) bool) {
			runs++
			yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "partial"}, nil)
			yield(llm.StreamEvent{}, errors.New("context_length_exceeded"))
		}
	}}
	out, _, err := (SideQuestionService{Provider: streamed}).Respond(t.Context(), Snapshot{Request: fixture(), Model: Model{Streaming: true}}, "q", Replay{}, ContextOptions{}, nil)
	if err == nil || out.Text != "partial" || runs != 1 {
		t.Fatal("partial stream retried")
	}
}

// TestStalledRetryAvoidsRepeatAnswer: when a forced reduction cannot shrink
// the estimate it still summarizes once, then reports the stall instead of
// asking the model again.
func TestStalledRetryAvoidsRepeatAnswer(t *testing.T) {
	answers, summaries := 0, 0
	provider := fakeProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		if req.Thinking == "disabled" {
			summaries++
			return assistant(strings.Repeat("longer summary ", 100)), "end_turn", llm.Usage{InputTokens: 3}, nil
		}
		answers++
		return llm.Message{}, "", llm.Usage{InputTokens: 5}, errors.New("context_length_exceeded")
	}}
	snapshot := Snapshot{Request: llm.CompletionRequest{MaxTokens: 128, Messages: []llm.Message{llm.UserText("tiny")}}}
	out, _, err := (SideQuestionService{Provider: provider}).Respond(t.Context(), snapshot, "question", Replay{}, ContextOptions{}, nil)
	if !errors.Is(err, errSideCompactionStalled) || answers != 1 || summaries != 1 || out.Usage.InputTokens != 8 {
		t.Fatalf("stalled: answers=%d summaries=%d out=%+v err=%v", answers, summaries, out, err)
	}
}

func TestTwentyLongRepliesFoldUnderSmallWindow(t *testing.T) {
	var history []Exchange
	for i := 1; i <= MaxRecentExchanges; i++ {
		history = append(history, Exchange{Ordinal: int64(i), Question: fmt.Sprintf("question-%d", i), Answer: strings.Repeat("evidence ", 3000), Status: "completed"})
	}
	calls := 0
	provider := fakeProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		if EstimateInputTokens(req)+req.MaxTokens > 32000 {
			t.Fatal("request exceeds window")
		}
		if req.Thinking == "disabled" {
			calls++
			return assistant("historical objectives and evidence"), "end_turn", llm.Usage{}, nil
		}
		return assistant("answer"), "end_turn", llm.Usage{}, nil
	}}
	var memory Memory
	_, info, err := (SideQuestionService{Provider: provider}).Respond(t.Context(), Snapshot{Request: fixture(), Model: Model{WindowTokens: 32000}}, "current status?", replaySource(history, &memory, 20, nil), ContextOptions{}, nil)
	if err != nil || !info.HistorySummarized || calls > 12 || memory.Through != 20 {
		t.Fatalf("calls=%d info=%+v memory=%+v err=%v", calls, info, memory, err)
	}
}

func TestPaginationFoldsPerPage(t *testing.T) {
	history := completedHistory(60)
	var loads []int64
	var memory Memory
	answers := 0
	provider := fakeProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		if req.Thinking == "disabled" {
			return assistant("summary of ten"), "end_turn", llm.Usage{}, nil
		}
		answers++
		return assistant("answer"), "end_turn", llm.Usage{}, nil
	}}
	_, info, err := (SideQuestionService{Provider: provider}).Respond(t.Context(), Snapshot{Request: fixture()}, "q", replaySource(history, &memory, 20, &loads), ContextOptions{}, nil)
	if err != nil || answers != 1 {
		t.Fatalf("paged replay: %v answers=%d", err, answers)
	}
	if !reflect.DeepEqual(loads, []int64{0, 20, 40, 60}) {
		t.Fatalf("cursors: %v", loads)
	}
	if memory.Through != 40 || info.RecentExchanges != 20 {
		t.Fatalf("fold per page: memory=%+v info=%+v", memory, info)
	}
}

func TestProgressPhasesAndOutputCap(t *testing.T) {
	var phases []string
	var budgets []ContextInfo
	provider := summaryProvider(t, nil, new(int))
	_, info, err := (SideQuestionService{Provider: provider}).Respond(t.Context(),
		Snapshot{Request: fixture(), Model: Model{WindowTokens: 200000}}, "q",
		replaySource(completedHistory(21), &Memory{}, 20, nil),
		ContextOptions{OutputTokens: 256},
		func(_ Answer, slot ContextInfo) {
			phases = append(phases, slot.Phase)
			budgets = append(budgets, slot)
		})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"preparing", foldPhase, "answering"} {
		found := false
		for _, phase := range phases {
			found = found || phase == want
		}
		if !found {
			t.Fatalf("phase %q missing from %v", want, phases)
		}
	}
	if info.OutputTokens != 128 || info.InputBudget == 0 {
		t.Fatalf("budget info: %+v", info)
	}
	seenBudget := false
	for _, slot := range budgets {
		seenBudget = seenBudget || slot.InputBudget > 0
	}
	if !seenBudget {
		t.Fatal("budget never published")
	}
}

func TestSnapshotSummaryCacheKeyAndTail(t *testing.T) {
	snapshot := Snapshot{Request: fixture(), Model: Model{WindowTokens: 32000}}
	snapshot.Request.Messages = append([]llm.Message{llm.UserText(strings.Repeat("old evidence ", 20000))}, snapshot.Request.Messages...)
	summaries := 0
	provider := fakeProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		if req.Thinking == "disabled" {
			summaries++
			return assistant("goal, evidence and unresolved questions"), "end_turn", llm.Usage{}, nil
		}
		return assistant("answer"), "end_turn", llm.Usage{}, nil
	}}
	var memory Memory
	newReplay := func() Replay { return replaySource(nil, &memory, 20, nil) }
	if _, info, err := (SideQuestionService{Provider: provider}).Respond(t.Context(), snapshot, "q", newReplay(), ContextOptions{}, nil); err != nil {
		t.Fatalf("%v summaries=%d mem=%+v info=%+v", err, summaries, memory, info)
	}
	first := summaries
	if first == 0 || memory.SnapshotSummary == "" || memory.TailStart == 0 {
		t.Fatalf("snapshot cache not written: %+v", memory)
	}
	if _, _, err := (SideQuestionService{Provider: provider}).Respond(t.Context(), snapshot, "q", newReplay(), ContextOptions{}, nil); err != nil || summaries != first {
		t.Fatalf("cache reuse: %d→%d %v", first, summaries, err)
	}
	// A different tail start for the same key invalidates the cache.
	memory.TailStart++
	if _, _, err := (SideQuestionService{Provider: provider}).Respond(t.Context(), snapshot, "q", newReplay(), ContextOptions{}, nil); err != nil || summaries == first {
		t.Fatalf("tail invalidation: %v", err)
	}
}

func TestSnapshotSummaryMessageHeader(t *testing.T) {
	messages := snapshotSummaryMessages("summary", []llm.Message{llm.UserText("tail")})
	if len(messages) != 2 || !strings.HasPrefix(messages[0].Text(), "[Summary of the earlier portion") || messages[1].Text() != "tail" {
		t.Fatalf("summary header: %+v", messages)
	}
}

func TestPersistenceJSONShape(t *testing.T) {
	info := mustJSON(t, ContextInfo{Phase: "answering", RecentExchanges: 2})
	for _, key := range []string{`"phase":"answering"`, `"recent_exchanges":2`, `"history_summarized":false`, `"snapshot_summarized":false`} {
		if !strings.Contains(string(info), key) {
			t.Fatalf("ContextInfo missing %s: %s", key, info)
		}
	}
	for _, key := range []string{"estimated_input_tokens", "input_budget", "output_tokens", "overflow_retried"} {
		if strings.Contains(string(info), key) {
			t.Fatalf("zero %s not omitted: %s", key, info)
		}
	}
	memory := mustJSON(t, Memory{History: "h", Through: 3, SnapshotKey: "k", SnapshotSummary: "s", TailStart: 1})
	for _, key := range []string{`"history":"h"`, `"through":3`, `"snapshot_key":"k"`, `"snapshot_summary":"s"`, `"tail_start":1`} {
		if !strings.Contains(string(memory), key) {
			t.Fatalf("Memory missing %s: %s", key, memory)
		}
	}
}
