// SPDX-License-Identifier: AGPL-3.0-or-later

package sidequestion

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/itskaism/kudeta/llmpool"
)

type fakeProvider struct {
	stream   func(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error]
	complete func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error)
}

func (p fakeProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return p.stream(ctx, req)
}

func (p fakeProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return p.complete(ctx, req)
}

func assistant(text string) llm.Message {
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(text)}}
}

func toolCall(id, name string) llm.Message {
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
		{Type: llm.BlockToolUse, ID: id, Name: name, Input: json.RawMessage(`{"path":"x"}`)},
	}}
}

// fixture is a main-agent request with a host reminder, a paired tool exchange
// and generation parameters so capture can prove a deep copy.
func fixture() llm.CompletionRequest {
	temp := 0.3
	return llm.CompletionRequest{
		System:      []string{"system"},
		Temperature: &temp,
		MaxTokens:   128,
		Stop:        []string{"END"},
		Messages: []llm.Message{
			llm.UserText("<system-reminder>date</system-reminder>"),
			llm.UserText("read asset"),
			{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
				{Type: llm.BlockThinking, Thinking: "reason", Signature: "signed"},
				{Type: llm.BlockToolUse, ID: "tool-1", Name: "read", Input: json.RawMessage(`{"url":"fixture"}`)},
			}},
			{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.ToolResultText("tool-1", "verified asset", false)}},
		},
		Tools: []llm.ToolSchema{{Name: "read", InputSchema: map[string]any{
			"properties": map[string]any{"url": map[string]any{"type": "string"}},
		}}},
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestCaptureDeepCopiesReminderAndFinish pins the checkpoint lifecycle: request
// published before the call, completed reply published after it, caller
// mutation invisible, unmarked auxiliary calls ignored, and Finish retaining
// the single host reminder while adding late tool results.
func TestCaptureDeepCopiesReminderAndFinish(t *testing.T) {
	var published []Snapshot
	provider := Bind(fakeProvider{complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		return assistant("finished"), "end_turn", llm.Usage{}, nil
	}}, Model{Model: "actual"})
	ctx, deps := Attach(WithPublisher(t.Context(), func(s Snapshot) { published = append(published, s) }), Parent{ConversationID: 1}, harness.QueryDeps{}, provider)

	req := fixture()
	if _, _, _, err := deps.CallModelSync(ctx, req); err != nil {
		t.Fatal(err)
	}
	if len(published) != 2 || published[0].Version != 1 || published[1].Version != 2 {
		t.Fatalf("checkpoint versions: %d", len(published))
	}
	if got := published[1].Request.Messages[len(published[1].Request.Messages)-1].Text(); got != "finished" {
		t.Fatalf("completed reply not checkpointed: %q", got)
	}

	before := mustJSON(t, published)
	req.System[0] = "mutated"
	*req.Temperature = 2
	req.Stop[0] = "bad"
	req.Messages[2].Content[1].Input[2] = 'X'
	req.Messages[3].Content[0].Content[0].Text = "mutated"
	req.Tools[0].InputSchema["properties"].(map[string]any)["url"].(map[string]any)["type"] = "number"
	if after := mustJSON(t, published); string(before) != string(after) {
		t.Fatal("published checkpoint aliases caller state")
	}

	// A bare provider call through the returned context is not a main attempt.
	if _, _, _, err := provider.Complete(ctx, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("summary")}}); err != nil {
		t.Fatal(err)
	}
	if len(published) != 2 {
		t.Fatal("auxiliary completion published a checkpoint")
	}

	terminal := append(fixture().Messages[1:], assistant("terminal answer"))
	Finish(ctx, terminal)
	if len(published) != 3 {
		t.Fatalf("Finish publish count: %d", len(published))
	}
	last := published[2].Request.Messages
	if last[0].Text() != "<system-reminder>date</system-reminder>" || len(last) != 5 {
		t.Fatalf("reminder/terminal layout: %+v", last)
	}
	if !strings.Contains(string(mustJSON(t, published[2])), "verified asset") {
		t.Fatal("late paired tool result lost")
	}
}

func TestAttachWithoutPublisherIsInert(t *testing.T) {
	base := t.Context()
	got, deps := Attach(base, Parent{TaskID: 1, ExplorationID: 2}, harness.QueryDeps{}, fakeProvider{})
	if got != base || deps.CallModel != nil || deps.CallModelSync != nil {
		t.Fatal("Attach without a publisher modified its inputs")
	}
	Finish(base, fixture().Messages)
}

// TestBoundStreamPublishesCompletedReplyOnly exercises provider selection and
// the three suppression rules: failed members, early consumer stop and a stream
// with no message_stop never publish a partial reply.
func TestBoundStreamPublishesCompletedReplyOnly(t *testing.T) {
	var published []Snapshot
	sink := func(s Snapshot) { published = append(published, s) }

	failed := Bind(fakeProvider{stream: func(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
		return func(yield func(llm.StreamEvent, error) bool) {
			yield(llm.StreamEvent{}, errors.New("HTTP 503 unavailable"))
		}
	}}, Model{Model: "failed"})
	good := Bind(fakeProvider{stream: func(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
		return func(yield func(llm.StreamEvent, error) bool) {
			if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "complete"}, nil) {
				return
			}
			yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
		}
	}}, Model{Model: "selected"})
	pool := llmpool.New([]*llmpool.Member{
		{ID: 1, Name: "failed", Rank: 2, Prov: failed},
		{ID: 2, Name: "selected", Rank: 1, Prov: good},
	}, nil)

	ctx, deps := Attach(WithPublisher(t.Context(), sink), Parent{ConversationID: 2}, harness.QueryDeps{}, pool)
	for event, err := range deps.CallModel(ctx, fixture()) {
		if err != nil {
			t.Fatal(err)
		}
		if event.Type == llm.SETextDelta && strings.Contains(string(mustJSON(t, published[len(published)-1])), "complete") {
			t.Fatal("partial delta published")
		}
	}
	last := published[len(published)-1]
	if last.Model.Model != "selected" || last.Request.Messages[len(last.Request.Messages)-1].Text() != "complete" {
		t.Fatalf("wrong member/checkpoint: %+v", last)
	}

	count := len(published)
	for range deps.CallModel(ctx, fixture()) {
		break // consumer stops after the first event
	}
	if len(published) != count+2 { // failed member start + selected member start
		t.Fatalf("early consumer stop: %d", len(published)-count)
	}

	unfinished := Bind(fakeProvider{stream: func(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
		return func(yield func(llm.StreamEvent, error) bool) {
			yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "tail"}, nil)
		}
	}}, Model{})
	ctx2, deps2 := Attach(WithPublisher(t.Context(), sink), Parent{ConversationID: 2}, harness.QueryDeps{}, unfinished)
	count = len(published)
	for range deps2.CallModel(ctx2, fixture()) {
	}
	if len(published) != count+1 {
		t.Fatal("stream without message_stop published a reply")
	}
}

func TestAnswerToolNoticeUsageAndInterruption(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		t.Run(map[bool]string{false: "atomic", true: "stream"}[streaming], func(t *testing.T) {
			runs := 0
			p := fakeProvider{
				complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
					runs++
					return toolCall("new", "run_shell"), "tool_use", llm.Usage{InputTokens: 11}, nil
				},
				stream: func(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
					return func(yield func(llm.StreamEvent, error) bool) {
						runs++
						yield(llm.StreamEvent{Type: llm.SEMessageStart, Usage: llm.Usage{InputTokens: 11}}, nil)
						yield(llm.StreamEvent{Type: llm.SEToolUseStart, ToolID: "new", ToolName: "run_shell"}, nil)
						yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
					}
				},
			}
			req := fixture()
			frozen, _ := CloneRequest(req)
			out, err := (SideQuestionService{Provider: p}).Answer(t.Context(), req, streaming, nil)
			if err != nil || runs != 1 || !out.ToolUse || !strings.Contains(out.Text, "cannot execute tool") || out.Usage.InputTokens != 11 {
				t.Fatalf("tool notice: %+v runs=%d err=%v", out, runs, err)
			}
			if !reflect.DeepEqual(frozen, req) {
				t.Fatal("Answer mutated the caller's request")
			}
		})
	}

	var updates []Answer
	p := fakeProvider{stream: func(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
		return func(yield func(llm.StreamEvent, error) bool) {
			yield(llm.StreamEvent{Type: llm.SEMessageStart, Usage: llm.Usage{InputTokens: 12}}, nil)
			yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "partial"}, nil)
			yield(llm.StreamEvent{}, errors.New("broken"))
		}
	}}
	out, err := (SideQuestionService{Provider: p}).Answer(t.Context(), fixture(), true, func(a Answer) { updates = append(updates, a) })
	if err == nil || out.Text != "partial" || out.Usage.InputTokens != 12 {
		t.Fatalf("failure lost partial usage: %+v %v", out, err)
	}
	if len(updates) < 2 || updates[len(updates)-1].Text != "partial" {
		t.Fatalf("progress updates: %+v", updates)
	}

	stopped := fakeProvider{stream: func(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
		return func(yield func(llm.StreamEvent, error) bool) {
			yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "dangling"}, nil)
		}
	}}
	if _, err = (SideQuestionService{Provider: stopped}).Answer(t.Context(), fixture(), true, nil); !errors.Is(err, errSideModelInterrupted) {
		t.Fatalf("missing stop: %v", err)
	}

	cancelled, stop := context.WithCancel(t.Context())
	stop()
	if _, err = (SideQuestionService{Provider: stopped}).Answer(cancelled, fixture(), true, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}

	empty := fakeProvider{complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		return assistant("  "), "end_turn", llm.Usage{}, nil
	}}
	if _, err = (SideQuestionService{Provider: empty}).Answer(t.Context(), fixture(), false, nil); !errors.Is(err, errSideNoAnswer) {
		t.Fatalf("empty answer: %v", err)
	}
}

func TestBuildRequestCompactionCapAndBudget(t *testing.T) {
	snapshot := Snapshot{Request: fixture(), Model: Model{WindowTokens: 100000}}
	snapshot.Request.Messages = append(snapshot.Request.Messages,
		llm.BoundaryMessage(llm.BoundaryMeta{Trigger: "auto"}),
		llm.UserText("compressed summary"),
		snapshot.Request.Messages[3], // orphan result: its tool_use is before the boundary
	)
	frozen, _ := CloneRequest(snapshot.Request)
	var history []Exchange
	for i := range 25 {
		status := "completed"
		if i == 3 {
			status = "failed"
		}
		history = append(history, Exchange{Ordinal: int64(i + 1), Question: strings.Repeat("q", 100), Answer: "answer", Status: status, SnapshotAt: time.Unix(int64(i), 0)})
	}

	req, err := BuildRequest(snapshot, history, "  current question  ")
	if err != nil {
		t.Fatal(err)
	}
	if len(req.Messages) != 42 { // summary + 20 kept exchanges * 2 + question; the orphan result was dropped
		t.Fatalf("history cap: %d", len(req.Messages))
	}
	if req.Messages[0].Text() != "compressed summary" {
		t.Fatalf("boundary not honored: %q", req.Messages[0].Text())
	}
	if got := req.Messages[len(req.Messages)-1].Text(); !strings.HasSuffix(got, "Question: current question") {
		t.Fatalf("question framing: %q", got)
	}
	for _, msg := range req.Messages {
		for _, block := range msg.Content {
			if block.Type == llm.BlockToolResult {
				t.Fatal("orphan tool result survived")
			}
		}
	}
	if !strings.HasPrefix(req.Messages[1].Text(), "[Historical side Q&A") {
		t.Fatalf("first history entry missing: %q", req.Messages[1].Text())
	}

	snapshot.Model.WindowTokens = 1200
	small, err := BuildRequest(snapshot, history, "current question")
	if err != nil {
		t.Fatal(err)
	}
	if len(small.Messages) >= len(req.Messages) || len(small.Messages) < 2 {
		t.Fatalf("budget did not trim history: %d", len(small.Messages))
	}

	snapshot.Model.WindowTokens = 10
	oversized, err := BuildRequest(snapshot, nil, "question")
	if !errors.Is(err, ErrContextBudget) || len(oversized.Messages) == 0 {
		t.Fatalf("budget sentinel: %v", err)
	}

	if !reflect.DeepEqual(frozen, snapshot.Request) {
		t.Fatal("BuildRequest mutated the snapshot request")
	}
}

func TestEstimateCountsContentAndBudgetsClamp(t *testing.T) {
	baseline := EstimateInputTokens(llm.CompletionRequest{Messages: []llm.Message{llm.UserText("x")}})
	system := EstimateInputTokens(llm.CompletionRequest{
		Messages: []llm.Message{llm.UserText("x")},
		System:   []string{strings.Repeat("中", 3000)},
		Tools:    fixture().Tools,
	})
	if system <= baseline+3000 {
		t.Fatalf("system/tools uncharged: %d vs %d", system, baseline)
	}

	code := strings.Repeat("<script>const r = api.response;</script>", 4000)
	messageOnly := EstimateInputTokens(llm.CompletionRequest{Messages: []llm.Message{llm.UserText(code)}})
	jsonBytes := len(mustJSON(t, llm.Message{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock(code)}}))
	if messageOnly >= jsonBytes/2 {
		t.Fatalf("estimate follows escaped JSON: %d vs %d bytes", messageOnly, jsonBytes)
	}

	limit := llm.CompletionRequest{MaxTokens: 100}
	if got := outputBudget(limit, 0); got != 100 {
		t.Fatalf("request cap ignored: %d", got)
	}
	if got := outputBudget(llm.CompletionRequest{}, 40000); got != 32768 {
		t.Fatalf("upper clamp: %d", got)
	}
	if got := outputBudget(llm.CompletionRequest{}, 0); got != DefaultOutputTokens {
		t.Fatalf("default: %d", got)
	}
	if got := inputBudget(Snapshot{Model: Model{WindowTokens: 100000}}, 8192); got != 100000-8192-5000 {
		t.Fatalf("budget margin: %d", got)
	}
	if got := inputBudget(Snapshot{}, 1000); got != 200000-1000-8192 {
		t.Fatalf("unknown window: %d", got)
	}
}

func TestExchangeMessagesCarriesHistoryProvenance(t *testing.T) {
	e := Exchange{Question: "why?", Answer: "because", SnapshotAt: time.Date(2026, 9, 10, 1, 2, 3, 0, time.UTC)}
	messages := exchangeMessages(e)
	if len(messages) != 2 || messages[0].Role != llm.RoleUser || messages[1].Role != llm.RoleAssistant {
		t.Fatalf("shape: %+v", messages)
	}
	if !strings.HasPrefix(messages[0].Text(), "[Historical side Q&A, based on context at 2026-09-10T01:02:03Z]") {
		t.Fatalf("provenance: %q", messages[0].Text())
	}
	if plain := exchangeMessages(Exchange{Question: "why?"}); strings.Contains(plain[0].Text(), "Historical") {
		t.Fatal("zero snapshot time stamped")
	}
}

func TestMainAndSideCancellationAreIndependent(t *testing.T) {
	for _, stopMain := range []bool{false, true} {
		t.Run(map[bool]string{false: "stop-side", true: "stop-main"}[stopMain], func(t *testing.T) {
			started := make(chan struct{}, 2)
			p := fakeProvider{stream: func(ctx context.Context, _ llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
				return func(yield func(llm.StreamEvent, error) bool) {
					started <- struct{}{}
					yield(llm.StreamEvent{Type: llm.SEMessageStart, Usage: llm.Usage{InputTokens: 7}}, nil)
					<-ctx.Done()
					yield(llm.StreamEvent{}, ctx.Err())
				}
			}}
			mainCtx, cancelMain := context.WithCancel(t.Context())
			defer cancelMain()
			sideCtx, cancelSide := context.WithCancel(t.Context())
			defer cancelSide()

			bound := Bind(p, Model{Model: "blocking"})
			mainCtx, deps := Attach(WithPublisher(mainCtx, func(Snapshot) {}), Parent{ConversationID: 3}, harness.QueryDeps{}, bound)
			mainDone, sideDone := make(chan struct{}), make(chan Answer, 1)
			go func() {
				defer close(mainDone)
				for range deps.CallModel(mainCtx, fixture()) {
				}
			}()
			go func() {
				answer, _ := (SideQuestionService{Provider: bound}).Answer(sideCtx, fixture(), true, nil)
				sideDone <- answer
			}()
			for range 2 {
				select {
				case <-started:
				case <-time.After(time.Second):
					t.Fatal("main and side did not run concurrently")
				}
			}

			if stopMain {
				cancelMain()
				select {
				case <-mainDone:
				case <-time.After(time.Second):
					t.Fatal("main cancellation stuck")
				}
				select {
				case <-sideDone:
					t.Fatal("main cancellation stopped the side request")
				default:
				}
				cancelSide()
				return
			}
			cancelSide()
			select {
			case answer := <-sideDone:
				if answer.Usage.InputTokens != 7 {
					t.Fatalf("cancelled usage: %+v", answer)
				}
			case <-time.After(time.Second):
				t.Fatal("side cancellation stuck")
			}
			select {
			case <-mainDone:
				t.Fatal("side cancellation stopped the main request")
			default:
			}
			cancelMain()
		})
	}
}

func TestParentKeys(t *testing.T) {
	cases := []struct {
		p    Parent
		want string
	}{
		{Parent{ConversationID: 42, TaskID: 9}, "conv-42"},
		{Parent{TaskID: 1, ExplorationID: 2, IntentID: 3}, "task-1-exp-2-worker-i3"},
		{Parent{TaskID: 1, ExplorationID: 2}, "task-1-exp-2-main"},
	}
	for _, c := range cases {
		if got := c.p.Key(); got != c.want {
			t.Fatalf("%+v: %q", c.p, got)
		}
	}
	if (Parent{ConversationID: 1}) != (Parent{ConversationID: 1}) {
		t.Fatal("Parent must stay comparable")
	}
}

func TestBoundProviderUnwrap(t *testing.T) {
	inner := &fakeProvider{}
	bound := Bind(inner, Model{Model: "actual"})
	unwrapper, ok := bound.(interface{ Unwrap() llm.Provider })
	if !ok {
		t.Fatalf("Bind() returned %T without Unwrap() llm.Provider", bound)
	}
	if got := unwrapper.Unwrap(); got != inner {
		t.Fatalf("Unwrap()=%T, want inner %T", got, inner)
	}
	if got := (*boundProvider)(nil).Unwrap(); got != nil {
		t.Fatalf("nil boundProvider.Unwrap()=%v, want nil", got)
	}
}

// Ensure the fake provider still satisfies llm.Provider when only one half is
// set, so tests never panic on a nil func by accident.
var _ llm.Provider = fakeProvider{
	stream: func(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] { return nil },
	complete: func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		return llm.Message{}, "", llm.Usage{}, nil
	},
}
