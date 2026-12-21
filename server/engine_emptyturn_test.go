// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

// The hooks add two behaviors on top of the guard: planner steering before a
// tool call and a bounded rerun for thinking-only turns.

func thinkingMessage(text string) llm.Message {
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
		{Type: llm.BlockThinking, Thinking: text, Signature: "sig"},
	}}
}

func TestIsThinkingOnlyTurn(t *testing.T) {
	toolCall := llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
		{Type: llm.BlockThinking, Thinking: "enumerate first"},
		{Type: llm.BlockToolUse, ID: "u1", Name: "subfinder"},
	}}
	cases := []struct {
		name     string
		messages []llm.Message
		want     bool
	}{
		{"thinking alone", []llm.Message{llm.UserText("go"), thinkingMessage("plan")}, true},
		{"thinking plus tool", []llm.Message{llm.UserText("go"), toolCall}, false},
		{"thinking plus text", []llm.Message{{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
			{Type: llm.BlockThinking, Thinking: "plan"}, llm.TextBlock("answer"),
		}}}, false},
		{"whitespace text", []llm.Message{{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
			{Type: llm.BlockThinking, Thinking: "plan"}, llm.TextBlock(" \n\t "),
		}}}, true},
		{"empty assistant message", []llm.Message{{Role: llm.RoleAssistant}}, true},
		{"tool result after tool call", []llm.Message{toolCall, {
			Role:    llm.RoleUser,
			Content: []llm.ContentBlock{{Type: llm.BlockToolResult, ToolUseID: "u1"}},
		}}, false},
		{"only a user message", []llm.Message{llm.UserText("go")}, false},
		{"no history", nil, false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := isThinkingOnlyTurn(testCase.messages); got != testCase.want {
				t.Fatalf("isThinkingOnlyTurn = %v, want %v", got, testCase.want)
			}
		})
	}
}

type stubHooks struct {
	prevent   bool
	blocking  []string
	message   string
	preCalls  int
	postCalls int
}

func (h *stubHooks) PreToolUse(context.Context, string, []byte) (bool, string, []byte) {
	h.preCalls++
	return false, "", nil
}

func (h *stubHooks) PostToolUse(context.Context, string, []byte, []byte, bool) { h.postCalls++ }

func (h *stubHooks) Stop(context.Context, []llm.Message) (bool, []string, string) {
	return h.prevent, h.blocking, h.message
}

func TestSteerHooksNonBlockingStandardAndUrgentInterrupts(t *testing.T) {
	queued := []string{"stop asking operator, retry probes", "scan the login form", "prefer curl over the browser"}
	drain := func() (string, bool) {
		if len(queued) == 0 {
			return "", false
		}
		next := queued[0]
		queued = queued[1:]
		return next, true
	}
	drainUrgent := func() (string, bool) {
		for i, msg := range queued {
			if isUrgentStopSteer(msg) {
				queued = append(queued[:i], queued[i+1:]...)
				return msg, true
			}
		}
		return "", false
	}

	inner := &stubHooks{}
	postBuf := &postSteerBuffer{}
	var seen []string
	hooks := steerHooks{
		inner:       inner,
		drainUrgent: drainUrgent,
		drain:       drain,
		postBuf:     postBuf,
		onPostSteer: func(m string) { seen = append(seen, m) },
	}

	// Standard steering (including prose starting with "stop asking...") must
	// not abort a valid in-flight tool call in PreToolUse.
	blocked, message, _ := hooks.PreToolUse(context.Background(), "WebFetch", nil)
	if blocked || message != "" || inner.preCalls != 1 {
		t.Fatalf("standard steer blocked PreToolUse: blocked=%v msg=%q inner=%d", blocked, message, inner.preCalls)
	}

	// PostToolUse delivers all queued standard messages FIFO into the post buffer.
	hooks.PostToolUse(context.Background(), "WebFetch", nil, nil, false)
	if inner.postCalls != 1 {
		t.Fatalf("inner PostToolUse calls=%d, want 1", inner.postCalls)
	}
	if len(seen) != 3 || seen[0] != "stop asking operator, retry probes" || seen[1] != "scan the login form" || seen[2] != "prefer curl over the browser" {
		t.Fatalf("post-tool steering FIFO mismatch: %v", seen)
	}
	buffered := postBuf.drain()
	if len(buffered) != 3 {
		t.Fatalf("buffered post steer=%v, want 3 entries", buffered)
	}

	// Urgent stop/abort/cancel interrupts still block immediately in PreToolUse.
	queued = []string{"ABORT: target maintenance window"}
	blocked, message, _ = hooks.PreToolUse(context.Background(), "Bash", nil)
	if !blocked || message == "" || inner.preCalls != 1 {
		t.Fatalf("urgent interrupt did not block PreToolUse: blocked=%v msg=%q inner=%d", blocked, message, inner.preCalls)
	}

	// Cancelled context always blocks PreToolUse.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	blocked, _, _ = hooks.PreToolUse(cancelled, "Bash", nil)
	if !blocked {
		t.Fatal("cancelled context must block PreToolUse")
	}

	// Undrained standard steering on a text-only turn is still delivered at Stop.
	queued = []string{"focus on /api/v2"}
	prevent, blocking, _ := hooks.Stop(context.Background(), nil)
	if prevent || len(blocking) != 1 || blocking[0] == "" {
		t.Fatalf("Stop did not deliver remaining steer: prevent=%v blocking=%v", prevent, blocking)
	}
}

func TestSteerHooksStopInjectsBoundedNudge(t *testing.T) {
	idle := []llm.Message{thinkingMessage("next I should enumerate subdomains")}

	t.Run("idle turn is rerun", func(t *testing.T) {
		hooks := steerHooks{nudges: &atomic.Int64{}, limit: defaultEmptyTurnNudges, label: "worker-1 · #3"}
		prevent, blocking, _ := hooks.Stop(context.Background(), idle)
		if prevent || len(blocking) != 1 || blocking[0] != emptyTurnNudge {
			t.Fatalf("stop = (%v,%v), want one nudge", prevent, blocking)
		}
	})

	t.Run("substantive turn is untouched", func(t *testing.T) {
		hooks := steerHooks{nudges: &atomic.Int64{}, limit: defaultEmptyTurnNudges}
		messages := []llm.Message{{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("nothing open")}}}
		if _, blocking, _ := hooks.Stop(context.Background(), messages); blocking != nil {
			t.Fatalf("substantive turn got nudged: %v", blocking)
		}
		if hooks.nudges.Load() != 0 {
			t.Fatalf("quota consumed without a nudge: %d", hooks.nudges.Load())
		}
	})

	t.Run("quota is a total, not per round", func(t *testing.T) {
		const limit = 3
		hooks := steerHooks{nudges: &atomic.Int64{}, limit: limit}
		for round := 1; round <= limit; round++ {
			if _, blocking, _ := hooks.Stop(context.Background(), idle); len(blocking) != 1 {
				t.Fatalf("round %d lost its nudge: %v", round, blocking)
			}
		}
		if _, blocking, _ := hooks.Stop(context.Background(), idle); blocking != nil {
			t.Fatalf("nudge continued past the cap: %v", blocking)
		}
	})

	t.Run("non-positive limit disables the layer", func(t *testing.T) {
		hooks := steerHooks{nudges: &atomic.Int64{}, limit: 0}
		if _, blocking, _ := hooks.Stop(context.Background(), idle); blocking != nil {
			t.Fatalf("disabled layer still nudged: %v", blocking)
		}
	})

	t.Run("inner hard stop wins", func(t *testing.T) {
		inner := &stubHooks{prevent: true, message: "guard veto"}
		hooks := steerHooks{inner: inner, nudges: &atomic.Int64{}, limit: defaultEmptyTurnNudges}
		prevent, blocking, message := hooks.Stop(context.Background(), idle)
		if !prevent || blocking != nil || message != "guard veto" {
			t.Fatalf("inner stop rewritten: prevent=%v blocking=%v message=%q", prevent, blocking, message)
		}
		if hooks.nudges.Load() != 0 {
			t.Fatalf("quota consumed behind an inner stop: %d", hooks.nudges.Load())
		}
	})

	t.Run("inner continuation wins", func(t *testing.T) {
		inner := &stubHooks{blocking: []string{"keep going"}}
		hooks := steerHooks{inner: inner, nudges: &atomic.Int64{}, limit: defaultEmptyTurnNudges}
		_, blocking, _ := hooks.Stop(context.Background(), idle)
		if len(blocking) != 1 || blocking[0] != "keep going" {
			t.Fatalf("inner continuation rewritten: %v", blocking)
		}
	})

	t.Run("nil counter disables the layer", func(t *testing.T) {
		hooks := steerHooks{limit: defaultEmptyTurnNudges}
		if _, blocking, _ := hooks.Stop(context.Background(), idle); blocking != nil {
			t.Fatalf("nudge without a counter: %v", blocking)
		}
	})
}

func TestSteerHooksPostToolUseDelegates(t *testing.T) {
	inner := &stubHooks{}
	hooks := steerHooks{inner: inner}
	hooks.PostToolUse(context.Background(), "curl", nil, nil, false)
	if inner.postCalls != 1 {
		t.Fatalf("inner post hook calls = %d, want 1", inner.postCalls)
	}
}
