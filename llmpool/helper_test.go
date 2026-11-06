// SPDX-License-Identifier: AGPL-3.0-or-later
package llmpool

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

// attempt is one scripted provider call: events first, then err (nil finishes
// the stream with message_stop).
type attempt struct {
	events []llm.StreamEvent
	err    error
}

// fakeProvider replays attempts in order and repeats the final one, so
// "always succeeds" and "always fails" need a single entry. Its call counter is
// atomic so a test may observe it from another goroutine.
type fakeProvider struct {
	mu     sync.Mutex
	script []attempt
	calls  atomic.Int64
}

func (f *fakeProvider) next() attempt {
	n := int(f.calls.Add(1)) - 1
	f.mu.Lock()
	defer f.mu.Unlock()
	if n >= len(f.script) {
		n = len(f.script) - 1
	}
	return f.script[n]
}

func (f *fakeProvider) count() int { return int(f.calls.Load()) }

func (f *fakeProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	a := f.next()
	return func(yield func(llm.StreamEvent, error) bool) {
		for _, ev := range a.events {
			if !yield(ev, nil) {
				return
			}
		}
		if a.err != nil {
			yield(llm.StreamEvent{}, a.err)
			return
		}
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

func (f *fakeProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	acc := llm.NewAccumulator()
	for ev, err := range f.Stream(ctx, req) {
		if err != nil {
			return llm.Message{}, "", llm.Usage{}, err
		}
		acc.Add(ev)
	}
	return acc.Message(), acc.StopReason, acc.Usage, nil
}

// succeeds scripts one text delta followed by a clean stop.
func succeeds(text string) *fakeProvider {
	return &fakeProvider{script: []attempt{{events: []llm.StreamEvent{{Type: llm.SETextDelta, Text: text}}}}}
}

// statusErr builds an SDK-shaped error carrying an HTTP status.
func statusErr(code int) error {
	return fmt.Errorf("anthropic: status %d: body", code)
}

// failsBeforeOutput scripts an immediate failure with the given status.
func failsBeforeOutput(code int) *fakeProvider {
	return &fakeProvider{script: []attempt{{err: statusErr(code)}}}
}

func chainMember(id int64, rank int, p llm.Provider) *Member {
	return &Member{ID: id, Name: fmt.Sprintf("p%d", id), Model: fmt.Sprintf("model-%d", id), Rank: rank, Prov: p}
}

// collect drains a stream and returns its text plus the terminal error.
func collect(seq iter.Seq2[llm.StreamEvent, error]) (string, error) {
	var sb strings.Builder
	for ev, err := range seq {
		if err != nil {
			return sb.String(), err
		}
		if ev.Type == llm.SETextDelta {
			sb.WriteString(ev.Text)
		}
	}
	return sb.String(), nil
}

// chain builds a pool over providers in the given order and a fresh registry.
func chain(t *testing.T, health *Registry, members ...*Member) *Pool {
	t.Helper()
	if health == nil {
		health = NewRegistry(nil, nil)
	}
	p := New(members, health)
	if p == nil {
		t.Fatal("New returned nil for a non-empty chain")
	}
	return p
}

// mustSay fails unless the stream succeeds with want.
func mustSay(t *testing.T, p *Pool, want string) {
	t.Helper()
	got, err := collect(p.Stream(context.Background(), llm.CompletionRequest{}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != want {
		t.Fatalf("text = %q, want %q", got, want)
	}
}

// registryRecorder captures the persistence callbacks in call order.
type registryRecorder struct {
	mu       sync.Mutex
	persists []int64
	forgets  []int64
}

func (r *registryRecorder) persist(id int64, _ State) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.persists = append(r.persists, id)
}

func (r *registryRecorder) forget(id int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.forgets = append(r.forgets, id)
}

func (r *registryRecorder) snapshot() (persists, forgets []int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]int64(nil), r.persists...), append([]int64(nil), r.forgets...)
}

var errCanceled = errors.New("wrapped cancel")
