// SPDX-License-Identifier: AGPL-3.0-or-later
// Token metering must survive both provider failure and cancellation.

package agent

import (
	"context"
	"errors"
	"iter"
	"testing"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/itskaism/kudeta/db"
)

// captureUsageProvider streams a caller-written script; Complete drains the same
// script through an accumulator.
type captureUsageProvider struct {
	stream func(context.Context, func(llm.StreamEvent, error) bool)
}

func (p captureUsageProvider) Stream(ctx context.Context, _ llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) { p.stream(ctx, yield) }
}

func (p captureUsageProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	acc := llm.NewAccumulator()
	for ev, err := range p.Stream(ctx, req) {
		if err != nil {
			return llm.Message{}, "", llm.Usage{}, err
		}
		acc.Add(ev)
	}
	return acc.Message(), acc.StopReason, acc.Usage, nil
}

// play yields events in order and stops as soon as the consumer declines.
func play(events ...llm.StreamEvent) func(context.Context, func(llm.StreamEvent, error) bool) {
	return func(_ context.Context, yield func(llm.StreamEvent, error) bool) {
		for _, ev := range events {
			if !yield(ev, nil) {
				return
			}
		}
	}
}

func TestCaptureCoalescesThinkingDeltas(t *testing.T) {
	provider := captureUsageProvider{stream: play(
		llm.StreamEvent{Type: llm.SEThinkingDelta, Text: "chain "},
		llm.StreamEvent{Type: llm.SEThinkingDelta, Text: "of "},
		llm.StreamEvent{Type: llm.SEThinkingDelta, Text: "thought"},
		llm.StreamEvent{Type: llm.SETextDelta, Text: "answer"},
		llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: "end_turn"},
	)}

	var seen []db.Activity
	if _, _, err := captureRun(context.Background(), agentcore.Options{Provider: provider, MaxTurns: 1}, "go", func(a db.Activity) {
		seen = append(seen, a)
	}); err != nil {
		t.Fatal(err)
	}
	thinking := 0
	for _, activity := range seen {
		if activity.Kind != "thinking" {
			continue
		}
		thinking++
		if activity.Detail != "chain of thought" {
			t.Fatalf("thinking detail = %q, want the fragments joined", activity.Detail)
		}
	}
	if thinking != 1 {
		t.Fatalf("thinking records = %d, want one coalesced record: %+v", thinking, seen)
	}
}

func TestCaptureMeteringSurvivesProviderFailure(t *testing.T) {
	wantErr := errors.New("provider failed after reporting usage")
	provider := captureUsageProvider{stream: func(_ context.Context, yield func(llm.StreamEvent, error) bool) {
		// The iterator contract: never touch yield again once it returned false.
		if !yield(llm.StreamEvent{Type: llm.SEMessageStart, Usage: llm.Usage{InputTokens: 21, CacheReadTokens: 8}}, nil) {
			return
		}
		if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "half"}, nil) {
			return
		}
		if !yield(llm.StreamEvent{Type: llm.SEMessageDelta, Usage: llm.Usage{OutputTokens: 13, CacheWriteTokens: 5}}, nil) {
			return
		}
		yield(llm.StreamEvent{}, wantErr)
	}}

	var seen []db.Activity
	_, _, err := captureRun(context.Background(), agentcore.Options{Provider: provider, MaxTurns: 1}, "meter me", func(a db.Activity) {
		seen = append(seen, a)
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("captureRun error = %v, want %v", err, wantErr)
	}
	assertOneResultUsage(t, seen, 21, 13, 8, 5)
}

func TestCaptureMeteringSurvivesCancellation(t *testing.T) {
	ready := make(chan struct{})
	provider := captureUsageProvider{stream: func(ctx context.Context, yield func(llm.StreamEvent, error) bool) {
		if !yield(llm.StreamEvent{Type: llm.SEMessageStart, Usage: llm.Usage{InputTokens: 34, CacheReadTokens: 5}}, nil) {
			return
		}
		if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "half"}, nil) {
			return
		}
		if !yield(llm.StreamEvent{Type: llm.SEMessageDelta, Usage: llm.Usage{OutputTokens: 12, CacheWriteTokens: 9}}, nil) {
			return
		}
		close(ready)
		<-ctx.Done()
		yield(llm.StreamEvent{}, ctx.Err())
	}}

	ctx, cancel := context.WithCancel(context.Background())
	var seen []db.Activity
	done := make(chan error, 1)
	go func() {
		_, _, err := captureRun(ctx, agentcore.Options{Provider: provider, MaxTurns: 1}, "meter me", func(a db.Activity) {
			seen = append(seen, a)
		})
		done <- err
	}()
	<-ready
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("captureRun error = %v, want context.Canceled", err)
	}
	assertOneResultUsage(t, seen, 34, 12, 5, 9)
}

func assertOneResultUsage(t *testing.T, seen []db.Activity, input, output, read, write int) {
	t.Helper()
	results := 0
	for _, activity := range seen {
		if activity.Kind != "result" {
			continue
		}
		results++
		got := []*int{activity.InputTokens, activity.OutputTokens, activity.CacheReadTokens, activity.CacheWriteTokens}
		for i, want := range []int{input, output, read, write} {
			if got[i] == nil || *got[i] != want {
				t.Fatalf("result tokens = %+v, want input=%d output=%d read=%d write=%d", activity, input, output, read, write)
			}
		}
	}
	if results != 1 {
		t.Fatalf("result rows = %d, activities = %+v", results, seen)
	}
}
