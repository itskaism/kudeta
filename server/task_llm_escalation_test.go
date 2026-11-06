// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"errors"
	"iter"
	"testing"

	"github.com/Autumn-27/norma/llm"
	"github.com/itskaism/kudeta/db"
)

type failingProvider struct{ err error }

func (f *failingProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return nil
}

func (f *failingProvider) Complete(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return llm.Message{}, "", llm.Usage{}, f.err
}

// Three consecutive ordinary failures on one chain profile advance the chain
// instead of burning the same-provider budget forever. The chain only moves on
// the third, and the reason carries the real error.
func TestEscalationAdvancesAfterConsecutiveFailures(t *testing.T) {
	resetLLMFailStreaksForTest()
	provider := &failingProvider{err: errors.New("boom: upstream 500")}
	exhaustCalls := 0
	nextProfile := int64(8)
	hooks := taskLLMStreamHooks{
		current: func(context.Context) (taskLLMSelection, error) {
			return taskLLMSelection{task: &Task{ID: "1"}, profileID: 7, revision: 1, provider: provider}, nil
		},
		exhaust: func(taskLLMSelection, error) (db.TaskLLMTransition, error) {
			exhaustCalls++
			if exhaustCalls == 1 {
				return db.TaskLLMTransition{Advanced: true, NextProfileID: &nextProfile}, nil
			}
			return db.TaskLLMTransition{ChainExhausted: true}, nil
		},
	}

	// The first two failures surface raw and leave chain state alone.
	for call := 1; call <= 2; call++ {
		if _, _, _, err := completeTaskLLM(context.Background(), "1", llm.CompletionRequest{}, hooks); err == nil {
			t.Fatalf("call %d: expected the raw failure", call)
		}
		if exhaustCalls != 0 {
			t.Fatalf("call %d: exhaust fired early (%d)", call, exhaustCalls)
		}
	}
	// Third failure trips: one advance, then the replay fails again (streak 1).
	if _, _, _, err := completeTaskLLM(context.Background(), "1", llm.CompletionRequest{}, hooks); err == nil {
		t.Fatal("expected the follow-up failure from the next profile")
	}
	if exhaustCalls != 1 {
		t.Fatalf("exhaust calls=%d want 1", exhaustCalls)
	}
	// The fake selection keeps reporting profile 7, so the counter continues:
	// one more failure is streak 2, the next one trips fully exhausted.
	if _, _, _, err := completeTaskLLM(context.Background(), "1", llm.CompletionRequest{}, hooks); err == nil {
		t.Fatal("expected raw failure at streak 2")
	}
	if exhaustCalls != 1 {
		t.Fatalf("exhaust calls=%d want 1 at streak 2", exhaustCalls)
	}
	if _, _, _, err := completeTaskLLM(context.Background(), "1", llm.CompletionRequest{}, hooks); !isTaskLLMChainExhausted(err) {
		t.Fatalf("expected chain-exhausted classification, got %v", err)
	}
	if exhaustCalls != 2 {
		t.Fatalf("exhaust calls=%d want 2", exhaustCalls)
	}
}
