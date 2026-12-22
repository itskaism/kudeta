// SPDX-License-Identifier: AGPL-3.0-or-later

// Package sidequestion captures immutable checkpoints of a main agent run and
// answers independent side questions from them. It never owns an agent
// session or a tool executor.
package sidequestion

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
)

// Parent identifies the resource whose session the side questions belong to.
// Exactly one form is used, decided by the first positive field.
type Parent struct {
	ConversationID int64 `json:"conversation_id,omitempty"`
	TaskID         int64 `json:"task_id,omitempty"`
	ExplorationID  int64 `json:"exploration_id,omitempty"`
	IntentID       int64 `json:"intent_id,omitempty"`
}

// Key renders the persistence key for the parent. Conversation sessions key
// by conversation; task sessions key by task, exploration and either a worker
// intent or the main lane.
func (p Parent) Key() string {
	if p.ConversationID > 0 {
		return fmt.Sprintf("conv-%d", p.ConversationID)
	}
	if p.IntentID > 0 {
		return fmt.Sprintf("task-%d-exp-%d-worker-i%d", p.TaskID, p.ExplorationID, p.IntentID)
	}
	return fmt.Sprintf("task-%d-exp-%d-main", p.TaskID, p.ExplorationID)
}

// Model is configuration identity only: no credentials, no proxy URL.
type Model struct {
	ProfileID    int64  `json:"profile_id"`
	Name         string `json:"name"`
	Format       string `json:"format"`
	Model        string `json:"model"`
	Identity     string `json:"identity"`
	Streaming    bool   `json:"streaming"`
	WindowTokens int    `json:"window_tokens"`
}

// Snapshot is one immutable checkpoint of a main model request. Request is
// always a deep copy.
type Snapshot struct {
	Parent     Parent                `json:"parent"`
	RunID      int64                 `json:"run_id"`
	Version    int64                 `json:"version"`
	CapturedAt time.Time             `json:"captured_at"`
	Model      Model                 `json:"model"`
	Request    llm.CompletionRequest `json:"request"`
}

// CloneRequest deep-copies a request through JSON so published snapshots never
// alias the caller's slices, pointers, maps or raw JSON.
func CloneRequest(req llm.CompletionRequest) (llm.CompletionRequest, error) {
	raw, err := json.Marshal(req)
	if err != nil {
		return llm.CompletionRequest{}, err
	}
	var clone llm.CompletionRequest
	err = json.Unmarshal(raw, &clone)
	return clone, err
}

// Publisher receives every published snapshot.
type Publisher func(Snapshot)

type publisherKey struct{}
type captureKey struct{}
type attemptKey struct{}

// WithPublisher installs the sink used by Attach. Without it, capturing is
// disabled.
func WithPublisher(ctx context.Context, publish Publisher) context.Context {
	return context.WithValue(ctx, publisherKey{}, publish)
}

// Capture serializes version assignment for one attached run. publish runs
// outside the lock.
type Capture struct {
	mu      sync.Mutex
	parent  Parent
	runID   int64
	version int64
	publish Publisher
	last    *Snapshot
}

// Attach marks main model attempts on deps and returns both the marked context
// and the wrapped deps. QueryDeps is used instead of a provider hook so
// compaction and other auxiliary completions cannot overwrite the checkpoint.
func Attach(ctx context.Context, parent Parent, deps harness.QueryDeps, provider llm.Provider) (context.Context, harness.QueryDeps) {
	publish, _ := ctx.Value(publisherKey{}).(Publisher)
	if publish == nil {
		return ctx, deps
	}
	capture := &Capture{parent: parent, runID: time.Now().UnixNano(), publish: publish}
	stream, complete := deps.CallModel, deps.CallModelSync
	if stream == nil {
		stream = provider.Stream
	}
	if complete == nil {
		complete = provider.Complete
	}
	deps.CallModel = func(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
		return stream(context.WithValue(ctx, attemptKey{}, capture), req)
	}
	deps.CallModelSync = func(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		return complete(context.WithValue(ctx, attemptKey{}, capture), req)
	}
	return context.WithValue(ctx, captureKey{}, capture), deps
}

func (c *Capture) save(req llm.CompletionRequest, model Model) {
	clone, err := CloneRequest(req)
	if err != nil {
		return // Observability must never break the main run.
	}
	c.mu.Lock()
	c.version++
	snapshot := Snapshot{
		Parent:     c.parent,
		RunID:      c.runID,
		Version:    c.version,
		CapturedAt: time.Now().UTC(),
		Model:      model,
		Request:    clone,
	}
	c.last = &snapshot
	c.mu.Unlock()
	c.publish(snapshot)
}

// Finish appends messages that landed after the final model request, keeping
// norma's leading host reminder (it is absent from Terminal.Messages).
func Finish(ctx context.Context, messages []llm.Message) {
	capture, _ := ctx.Value(captureKey{}).(*Capture)
	if capture == nil {
		return
	}
	capture.mu.Lock()
	last := capture.last
	capture.mu.Unlock()
	if last == nil {
		return
	}
	req := last.Request
	var prefix []llm.Message
	if len(req.Messages) > 0 && strings.HasPrefix(req.Messages[0].Text(), "<system-reminder>") {
		prefix = append(prefix, req.Messages[0])
	}
	req.Messages = append(prefix, llm.MessagesForAPI(messages)...)
	capture.save(req, last.Model)
}

// boundProvider attaches a concrete model identity to every call carrying a
// capture marker, publishing the request and the completed reply.
type boundProvider struct {
	inner llm.Provider
	model Model
}

// Bind decorates a concrete provider; it belongs inside any routing pool so
// the selected model, not the pool head, is recorded.
func Bind(inner llm.Provider, model Model) llm.Provider {
	return &boundProvider{inner: inner, model: model}
}

// Unwrap returns the wrapped provider for capability inspection.
func (p *boundProvider) Unwrap() llm.Provider {
	if p == nil {
		return nil
	}
	return p.inner
}

func (p *boundProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		capture, _ := ctx.Value(attemptKey{}).(*Capture)
		if capture == nil {
			for event, err := range p.inner.Stream(ctx, req) {
				if !yield(event, err) {
					return
				}
			}
			return
		}

		capture.save(req, p.model)
		accumulator := llm.NewAccumulator()
		failed, stopped := false, false
		for event, err := range p.inner.Stream(ctx, req) {
			if err != nil {
				failed = true
			} else {
				accumulator.Add(event)
				if event.Type == llm.SEMessageStop {
					stopped = true
				}
			}
			if !yield(event, err) {
				return
			}
		}
		if failed || !stopped || ctx.Err() != nil {
			return
		}
		capture.save(withMessage(req, accumulator.Message()), p.model)
	}
}

func (p *boundProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	capture, _ := ctx.Value(attemptKey{}).(*Capture)
	if capture != nil {
		capture.save(req, p.model)
	}
	msg, stop, usage, err := p.inner.Complete(ctx, req)
	if capture != nil && err == nil && ctx.Err() == nil {
		capture.save(withMessage(req, msg), p.model)
	}
	return msg, stop, usage, err
}

// withMessage returns req with msg appended and normalized through
// llm.MessagesForAPI, which preserves tool pairing.
func withMessage(req llm.CompletionRequest, msg llm.Message) llm.CompletionRequest {
	messages := make([]llm.Message, 0, len(req.Messages)+1)
	messages = append(messages, req.Messages...)
	messages = append(messages, msg)
	req.Messages = llm.MessagesForAPI(messages)
	return req
}
