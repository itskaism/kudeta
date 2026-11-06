// SPDX-License-Identifier: AGPL-3.0-or-later

package intercept

import (
	"context"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/itskaism/kudeta/db"
)

func TestTraceMatchesTheOnlyIdenticalCall(t *testing.T) {
	ctx, trace := WithTrace(context.Background(), "save the report", []db.InterceptContextEntry{{Kind: "user", Text: "earlier"}})
	trace.Start("call-1", "Write", []byte(`{"path":"a","n":12345678901234567890}`))
	trace.Append(db.InterceptContextEntry{Kind: "text", Text: "appended later"})
	// Different key order and whitespace still has the same identity.
	claimed := WithCall(ctx, "Write", []byte(`{ "n":12345678901234567890, "path":"a" }`))

	a := auditFor(claimed, Decision{Action: "ask"}, nil, "pending")
	if a.Correlation != "exact" || a.ToolUseID != "call-1" {
		t.Fatalf("wrong correlation: %+v", a)
	}
	if len(a.Context) != 1 || a.Context[0].Text != "earlier" || a.ContextTruncated {
		t.Fatalf("snapshot was not frozen at Start: %+v", a.Context)
	}

	var got string
	trace.bind("call-1", func(status, output string, cut bool) { got = status + ":" + output })
	trace.Complete("other-call", "wrong", false)
	if got != "" {
		t.Fatal("unrelated result was delivered")
	}
	trace.Complete("call-1", "written", false)
	trace.Finish()
	if got != "succeeded:written" {
		t.Fatalf("result = %q", got)
	}
}

// Routine allows are written per tool call, so the replay snapshot is dropped;
// the metadata and the result binding must survive.
func TestAuditAllowDropsReplayButKeepsBinding(t *testing.T) {
	ctx, trace := WithTrace(context.Background(), "long user text", []db.InterceptContextEntry{{Kind: "user", Text: "earlier"}})
	input := []byte(`{"path":"a"}`)
	trace.Start("call-a", "Write", input)
	a := auditFor(WithCall(ctx, "Write", input), Decision{Action: "allow", RuleName: "auto"}, input, "allowed")
	if a.UserMessage != "" || a.UserTruncated || a.Context != nil || a.ContextTruncated {
		t.Fatalf("allow kept the snapshot: %+v", a)
	}
	if a.Correlation != "exact" || a.ToolUseID != "call-a" || a.EffectiveAction != "allow" ||
		a.ExecutionStatus != "awaiting_result" || a.RuleName != "auto" || a.InputDigest == "" {
		t.Fatalf("allow lost metadata: %+v", a)
	}

	// A denial is rare and keeps the snapshot.
	denied := []byte(`{"path":"b"}`)
	trace.Start("call-b", "Write", denied)
	d := auditFor(WithCall(ctx, "Write", denied), Decision{Action: "deny"}, denied, "denied")
	if len(d.Context) == 0 || d.UserMessage == "" || d.EffectiveAction != "deny" || d.ExecutionStatus != "not_executed" {
		t.Fatalf("deny snapshot = %+v", d)
	}
}

// Two identical outstanding calls cannot be told apart, and the ambiguity
// survives one of them completing.
func TestTraceIdenticalParallelCallsStayAmbiguous(t *testing.T) {
	ctx, trace := WithTrace(context.Background(), "test", nil)
	input := []byte(`{"command":"pwd"}`)
	trace.Start("first", "Bash", input)
	trace.Start("second", "Bash", input)
	for range 2 {
		a := auditFor(WithCall(ctx, "Bash", input), Decision{}, input, "pending")
		if a.Correlation != "ambiguous" || a.ToolUseID != "" {
			t.Fatalf("identity was guessed: %+v", a)
		}
	}
	trace.Complete("first", "one", false)
	if a := auditFor(WithCall(ctx, "Bash", input), Decision{}, input, "pending"); a.Correlation != "ambiguous" {
		t.Fatal("ambiguity did not stick")
	}
}

// Sequential identical calls bind to their own ids, and runs are isolated.
func TestTraceSequentialCallsAndRunIsolation(t *testing.T) {
	ctx, trace := WithTrace(context.Background(), "test", nil)
	input := []byte(`{}`)
	trace.Start("a", "Read", input)
	a := auditFor(WithCall(ctx, "Read", input), Decision{}, input, "pending")
	trace.Start("b", "Read", input)
	b := auditFor(WithCall(ctx, "Read", input), Decision{}, input, "pending")
	other, next := WithTrace(context.Background(), "next", nil)
	next.Start("a", "Read", input)
	c := auditFor(WithCall(other, "Read", input), Decision{}, input, "pending")
	if a.ToolUseID != "a" || b.ToolUseID != "b" || a.RunID == c.RunID {
		t.Fatalf("identities overlap: %+v %+v %+v", a, b, c)
	}
}

func TestTraceBoundsContextAndReportsMissingResults(t *testing.T) {
	ctx, trace := WithTrace(context.Background(), strings.Repeat("ab", promptLimit), nil)
	for range contextLimit + 5 {
		trace.Append(db.InterceptContextEntry{Kind: "text", Text: strings.Repeat("xy", entryLimit)})
	}
	trace.Start("a", "Read", []byte(`{}`))
	a := auditFor(WithCall(ctx, "Read", []byte(`{}`)), Decision{}, nil, "pending")
	if !a.UserTruncated || !a.ContextTruncated || len(a.Context) != contextLimit {
		t.Fatalf("snapshot not bounded: user=%d entries=%d", len(a.UserMessage), len(a.Context))
	}
	if !utf8.ValidString(a.UserMessage) || len(a.UserMessage) > promptLimit {
		t.Fatal("user message bound is broken")
	}
	for _, e := range a.Context {
		if len(e.Text) > entryLimit || !utf8.ValidString(e.Text) {
			t.Fatal("entry bound is broken")
		}
	}
	got := ""
	trace.bind("a", func(status, _ string, _ bool) { got = status })
	trace.Finish()
	if got != "unknown" {
		t.Fatalf("missing result reported as %q", got)
	}
}

func TestTraceConcurrentDistinctCalls(t *testing.T) {
	ctx, trace := WithTrace(context.Background(), "test", nil)
	var wg sync.WaitGroup
	for _, id := range []string{"a", "b", "c", "d"} {
		wg.Go(func() {
			input := []byte(`{"path":"` + id + `"}`)
			trace.Start(id, "Read", input)
			if a := auditFor(WithCall(ctx, "Read", input), Decision{}, input, "allowed"); a.ToolUseID != id {
				t.Errorf("got %q for %q", a.ToolUseID, id)
			}
			trace.Complete(id, "ok", false)
		})
	}
	wg.Wait()
}

func TestDigestInputCanonicalisesJSON(t *testing.T) {
	a := digestInput([]byte(`{"b":2,"a":1}`))
	if a != digestInput([]byte(`{ "a": 1, "b": 2 }`)) {
		t.Fatal("key order or whitespace changed the digest")
	}
	if a == digestInput([]byte(`{"a":1,"b":3}`)) {
		t.Fatal("different values share a digest")
	}
	if digestInput([]byte(`{`)) != digestInput([]byte(`{`)) {
		t.Fatal("invalid JSON is not stable")
	}
}

func TestBoundedKeepsRunesWhole(t *testing.T) {
	text := strings.Repeat("é", 10) // two bytes each
	got, cut := bounded(text, 5)
	if !cut || len(got) != 4 || !utf8.ValidString(got) {
		t.Fatalf("bounded = %q %v", got, cut)
	}
	if got, cut := bounded("abc", 3); cut || got != "abc" {
		t.Fatalf("exact fit was truncated: %q %v", got, cut)
	}
}
