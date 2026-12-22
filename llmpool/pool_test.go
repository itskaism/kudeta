// SPDX-License-Identifier: AGPL-3.0-or-later
package llmpool

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

func TestNewEmptyChainIsNilAndNilHealthDefaults(t *testing.T) {
	if New(nil, nil) != nil {
		t.Fatal("empty chain should produce a nil pool")
	}
	p := New([]*Member{chainMember(1, 1, succeeds("x"))}, nil)
	if p.health == nil {
		t.Fatal("nil registry was not replaced")
	}
}

func TestMembersAndHeadKeepConstructionOrder(t *testing.T) {
	a, b := chainMember(1, 9, succeeds("a")), chainMember(2, 4, succeeds("b"))
	p := chain(t, nil, a, b)
	if got := p.Members(); len(got) != 2 || got[0] != a || got[1] != b {
		t.Fatalf("members = %v, want the construction order", got)
	}
	if p.Head() != a {
		t.Fatal("Head is not the first member")
	}
}

func TestNoCreditMovesToTheNextProfile(t *testing.T) {
	a, b := failsBeforeOutput(402), succeeds("backup")
	p := chain(t, nil, chainMember(1, 10, a), chainMember(2, 5, b))

	mustSay(t, p, "backup")
	if a.count() != 1 || b.count() != 1 {
		t.Fatalf("calls a=%d b=%d, want 1/1", a.count(), b.count())
	}
}

func TestHardFailureOpensBreakerForLaterCalls(t *testing.T) {
	a, b := failsBeforeOutput(402), succeeds("ok")
	reg := NewRegistry(nil, nil)
	p := chain(t, reg, chainMember(1, 10, a), chainMember(2, 5, b))

	mustSay(t, p, "ok")
	if !reg.IsOpen(1) {
		t.Fatal("402 did not open the breaker")
	}
	mustSay(t, p, "ok")
	if a.count() != 1 {
		t.Fatalf("open profile was called again (%d calls)", a.count())
	}
	if b.count() != 2 {
		t.Fatalf("backup calls = %d, want 2", b.count())
	}
}

func TestTransientFailureTripsOnlyOnTheStreak(t *testing.T) {
	a := failsBeforeOutput(503)
	b := succeeds("ok")
	reg := NewRegistry(nil, nil)
	p := chain(t, reg, chainMember(1, 10, a), chainMember(2, 5, b))

	for call := 1; call <= softTripAfter; call++ {
		mustSay(t, p, "ok")
		if open := reg.IsOpen(1); open != (call == softTripAfter) {
			t.Fatalf("after call %d: breaker open=%v", call, open)
		}
	}
	if got := reg.Get(1).Fails; got != 0 {
		t.Fatalf("Fails after opening = %d, want reset to 0", got)
	}
}

func TestOutputBeforeErrorIsNotRetried(t *testing.T) {
	a := &fakeProvider{script: []attempt{{
		events: []llm.StreamEvent{{Type: llm.SETextDelta, Text: "half"}},
		err:    statusErr(500),
	}}}
	b := succeeds("whole")
	p := chain(t, nil, chainMember(1, 10, a), chainMember(2, 5, b))

	got, err := collect(p.Stream(context.Background(), llm.CompletionRequest{}))
	if err == nil {
		t.Fatal("mid-stream failure was swallowed")
	}
	if got != "half" {
		t.Fatalf("text = %q, want the partial %q", got, "half")
	}
	if b.count() != 0 {
		t.Fatalf("backup called %d times, would duplicate the turn", b.count())
	}
}

func TestMidStreamFailureDoesNotTripTheBreaker(t *testing.T) {
	a := &fakeProvider{script: []attempt{{
		events: []llm.StreamEvent{{Type: llm.SETextDelta, Text: "x"}},
		err:    statusErr(402),
	}}}
	reg := NewRegistry(nil, nil)
	p := chain(t, reg, chainMember(1, 10, a), chainMember(2, 5, succeeds("y")))

	_, _ = collect(p.Stream(context.Background(), llm.CompletionRequest{}))
	if reg.IsOpen(1) || reg.Get(1).Fails != 0 {
		t.Fatalf("mid-stream failure touched health: %+v", reg.Get(1))
	}
}

func TestCancellationIsTerminalAndUncounted(t *testing.T) {
	for _, err := range []error{context.Canceled, context.DeadlineExceeded, fmt.Errorf("wrapped: %w", errCanceled)} {
		t.Run(err.Error(), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			a := &fakeProvider{script: []attempt{{err: err}}}
			b := succeeds("b")
			reg := NewRegistry(nil, nil)
			p := chain(t, reg, chainMember(1, 10, a), chainMember(2, 5, b))

			_, got := collect(p.Stream(ctx, llm.CompletionRequest{}))
			if !errors.Is(got, context.Canceled) && !errors.Is(got, context.DeadlineExceeded) && !errors.Is(got, errCanceled) {
				t.Fatalf("err = %v, want the cancellation", got)
			}
			if b.count() != 0 {
				t.Fatalf("failed over on cancellation (%d backup calls)", b.count())
			}
			if reg.Get(1).Fails != 0 {
				t.Fatal("cancellation counted as a failure")
			}
		})
	}
}

// An uncancelled context must still treat a wrapped cancellation as terminal.
func TestWrappedCancellationWithoutDoneContext(t *testing.T) {
	a := &fakeProvider{script: []attempt{{err: fmt.Errorf("wrapped: %w", context.Canceled)}}}
	b := succeeds("b")
	p := chain(t, nil, chainMember(1, 10, a), chainMember(2, 5, b))
	if _, err := collect(p.Stream(context.Background(), llm.CompletionRequest{})); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if b.count() != 0 {
		t.Fatal("failed over on a wrapped cancellation")
	}
}

func TestShouldFailoverStatuses(t *testing.T) {
	cases := map[int]bool{
		400: false,
		401: true, 402: true, 403: true, 404: true, 408: true, 429: true,
		500: true, 503: true, 529: true,
		200: false, 301: false, 418: false,
	}
	for code, want := range cases {
		if got := shouldFailover(context.Background(), statusErr(code)); got != want {
			t.Errorf("status %d: shouldFailover = %v, want %v", code, got, want)
		}
	}
	if !shouldFailover(context.Background(), errors.New("read tcp: connection reset")) {
		t.Error("transport failure should fail over")
	}
	if shouldFailover(context.Background(), nil) {
		t.Error("nil error should not fail over")
	}
}

func TestStatusOf(t *testing.T) {
	cases := map[string]int{
		"anthropic: status 402: no credit": 402,
		"plain transport failure":          0,
		"status abc":                       0,
	}
	for msg, want := range cases {
		if got := statusOf(errors.New(msg)); got != want {
			t.Errorf("statusOf(%q) = %d, want %d", msg, got, want)
		}
	}
	if got := statusOf(nil); got != 0 {
		t.Errorf("statusOf(nil) = %d, want 0", got)
	}
}

func TestHardFailureClassification(t *testing.T) {
	for _, code := range []int{401, 402, 403, 404} {
		if !isHardFailure(statusErr(code)) {
			t.Errorf("status %d should be hard", code)
		}
	}
	for _, code := range []int{0, 400, 408, 429, 500, 502, 503} {
		if isHardFailure(statusErr(code)) {
			t.Errorf("status %d should be transient", code)
		}
	}
}

func TestTrimErrFlatensAndTruncatesByRunes(t *testing.T) {
	got := trimErr(errors.New("  line one\nline two  "))
	if got != "line one line two" {
		t.Fatalf("trimErr = %q", got)
	}

	long := trimErr(errors.New(strings.Repeat("한", 400)))
	if r := []rune(long); len(r) != 301 || r[300] != '…' {
		t.Fatalf("rune length = %d, last = %q; want 300 runes plus ellipsis", len(r), r[len(r)-1])
	}
	if !strings.HasPrefix(long, strings.Repeat("한", 300)) {
		t.Fatal("truncation split a rune or dropped the prefix")
	}
}

func TestEstimateTokensArithmetic(t *testing.T) {
	req := llm.CompletionRequest{
		System: []string{"1234567"},
		Messages: []llm.Message{
			llm.UserText("xy"),
			{Role: llm.RoleUser, Content: []llm.ContentBlock{
				{Type: llm.BlockToolResult, Content: []llm.ContentBlock{{Type: llm.BlockText, Text: "abc"}}},
			}},
		},
		Tools: []llm.ToolSchema{{Name: "t", Description: "dd", InputSchema: map[string]any{"a": 1, "b": 2}}},
	}
	// 7 + 2 + 3 + 1 + 2 + 2*120 = 255 chars → 255*2/7 = 72.
	if got := estimateTokens(req); got != 72 {
		t.Fatalf("estimateTokens = %d, want 72", got)
	}
}

func TestOrderSkipsOpenAndOversizedMembers(t *testing.T) {
	a, b, c := chainMember(1, 9, succeeds("a")), chainMember(2, 5, succeeds("b")), chainMember(3, 3, succeeds("c"))
	b.WindowTokens = 1_000_000
	c.WindowTokens = 10
	p := chain(t, nil, a, b, c)
	reg := p.health
	reg.Trip(1, "402", true)

	req := llm.CompletionRequest{Messages: []llm.Message{llm.UserText(strings.Repeat("x", 100))}}
	got := p.order(req)
	if len(got) != 1 || got[0] != b {
		t.Fatalf("order = %v, want only the viable member b", got)
	}
}

func TestOrderProbesHeadWhenEverythingIsFiltered(t *testing.T) {
	a, b := chainMember(1, 9, succeeds("a")), chainMember(2, 5, succeeds("b"))
	p := chain(t, nil, a, b)
	p.health.Trip(1, "402", true)
	p.health.Trip(2, "402", true)

	got := p.order(llm.CompletionRequest{})
	if len(got) != 1 || got[0] != a {
		t.Fatalf("order = %v, want the head alone", got)
	}

	// The end-to-end path uses the probe and succeeds.
	mustSay(t, p, "a")
}

func TestOrderRotatesEachEqualRankRun(t *testing.T) {
	h := chainMember(1, 9, succeeds("h"))
	a, b, c := chainMember(2, 5, succeeds("a")), chainMember(3, 5, succeeds("b")), chainMember(4, 5, succeeds("c"))
	d := chainMember(5, 1, succeeds("d"))
	p := chain(t, nil, h, a, b, c, d)

	want := [][]*Member{
		{h, a, b, c, d},
		{h, b, c, a, d},
		{h, c, a, b, d},
		{h, a, b, c, d},
	}
	for call, wantOrder := range want {
		got := p.order(llm.CompletionRequest{})
		for i := range wantOrder {
			if got[i] != wantOrder[i] {
				t.Fatalf("call %d order = %v, want %v", call+1, names(got), names(wantOrder))
			}
		}
	}
}

func names(ms []*Member) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.Name
	}
	return out
}

func TestOrderDoesNotReorderTheChain(t *testing.T) {
	a, b := chainMember(1, 5, succeeds("a")), chainMember(2, 5, succeeds("b"))
	p := chain(t, nil, a, b)
	p.order(llm.CompletionRequest{})
	if p.members[0] != a || p.members[1] != b {
		t.Fatal("order mutated the chain")
	}
}

func TestEqualRankRotationServesBoth(t *testing.T) {
	head := failsBeforeOutput(402)
	a, b := succeeds("a"), succeeds("b")
	p := chain(t, nil,
		chainMember(1, RankActive, head),
		chainMember(2, 5, a),
		chainMember(3, 5, b),
	)

	seen := map[string]int{}
	for range 4 {
		text, err := collect(p.Stream(context.Background(), llm.CompletionRequest{}))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		seen[text]++
	}
	if seen["a"] == 0 || seen["b"] == 0 {
		t.Fatalf("equal-rank profiles did not take turns: %v", seen)
	}
}

func TestChainHeadAlwaysLeads(t *testing.T) {
	p := chain(t, nil,
		chainMember(1, RankActive, succeeds("H")),
		chainMember(2, 5, succeeds("a")),
		chainMember(3, 5, succeeds("b")),
	)
	for range 5 {
		mustSay(t, p, "H")
	}
}

func TestSingleMemberActsLikeTheBareProvider(t *testing.T) {
	p := chain(t, nil, chainMember(1, RankActive, succeeds("solo")))
	mustSay(t, p, "solo")
}

func TestExhaustedChainWrapsSentinel(t *testing.T) {
	a, b := failsBeforeOutput(402), failsBeforeOutput(500)
	p := chain(t, nil, chainMember(1, 10, a), chainMember(2, 5, b))

	_, err := collect(p.Stream(context.Background(), llm.CompletionRequest{}))
	if !errors.Is(err, ErrExhausted) {
		t.Fatalf("err = %v, want a wrap of ErrExhausted", err)
	}
	if a.count() != 1 || b.count() != 1 {
		t.Fatalf("calls a=%d b=%d, want each member tried once", a.count(), b.count())
	}
}

func TestCompleteFailsOver(t *testing.T) {
	a, b := failsBeforeOutput(402), succeeds("whole")
	p := chain(t, nil, chainMember(1, 10, a), chainMember(2, 5, b))

	msg, _, _, err := p.Complete(context.Background(), llm.CompletionRequest{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if text := msg.Text(); text != "whole" {
		t.Fatalf("text = %q, want %q", text, "whole")
	}
}

func TestCompleteTerminalErrorPassesHealth(t *testing.T) {
	a := &fakeProvider{script: []attempt{{err: statusErr(400)}}}
	reg := NewRegistry(nil, nil)
	reg.Trip(1, "503", false)
	p := chain(t, reg, chainMember(1, 10, a), chainMember(2, 5, succeeds("b")))

	_, _, _, err := p.Complete(context.Background(), llm.CompletionRequest{})
	if statusOf(err) != 400 {
		t.Fatalf("err = %v, want the 400 surfaced untouched", err)
	}
	if got := reg.Get(1); got.Fails != 0 || got.Trips != 0 {
		t.Fatalf("terminal error left state %+v, want a Pass", got)
	}
}

func TestCompleteExhaustionWrapsSentinel(t *testing.T) {
	p := chain(t, nil, chainMember(1, 10, failsBeforeOutput(429)), chainMember(2, 5, failsBeforeOutput(503)))
	_, _, _, err := p.Complete(context.Background(), llm.CompletionRequest{})
	if !errors.Is(err, ErrExhausted) {
		t.Fatalf("err = %v, want a wrap of ErrExhausted", err)
	}
}

func TestCompleteCancellationIsNotRetried(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b := succeeds("b")
	p := chain(t, nil, chainMember(1, 10, &fakeProvider{script: []attempt{{err: context.Canceled}}}), chainMember(2, 5, b))

	if _, _, _, err := p.Complete(ctx, llm.CompletionRequest{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if b.count() != 0 {
		t.Fatal("Complete failed over on cancellation")
	}
}

// A consumer may keep ranging after an error event; the generator must stop the
// member cleanly instead of pumping on or failing over after output.
func TestConsumerMayIgnoreAnErrorEvent(t *testing.T) {
	a := &fakeProvider{script: []attempt{{err: statusErr(400)}}}
	b := succeeds("b")
	p := chain(t, nil, chainMember(1, 10, a), chainMember(2, 5, b))

	var events int
	var errs []error
	for _, err := range p.Stream(context.Background(), llm.CompletionRequest{}) {
		events++
		if err != nil {
			errs = append(errs, err)
		}
	}
	if events != 1 || len(errs) != 1 || statusOf(errs[0]) != 400 {
		t.Fatalf("events=%d errs=%v, want exactly the 400", events, errs)
	}
	if b.count() != 0 {
		t.Fatal("failed over after the terminal error was delivered")
	}
}

func TestPoolUnwrap(t *testing.T) {
	if got := (*Pool)(nil).Unwrap(); got != nil {
		t.Fatalf("nil Pool.Unwrap()=%v, want nil", got)
	}

	a, b := succeeds("a"), succeeds("b")
	reg := NewRegistry(nil, nil)
	p := chain(t, reg, chainMember(1, RankActive, a), chainMember(2, 5, b))

	if got := p.Unwrap(); got != a {
		t.Fatalf("healthy pool Unwrap()=%v, want head provider", got)
	}

	// Opening the head breaker moves Unwrap to the active healthy backup.
	reg.Trip(1, "402", true)
	if got := p.Unwrap(); got != b {
		t.Fatalf("tripped head Unwrap()=%v, want backup provider", got)
	}

	// When every breaker is open, Unwrap falls back to the head probe provider.
	reg.Trip(2, "402", true)
	if got := p.Unwrap(); got != a {
		t.Fatalf("all-open pool Unwrap()=%v, want head probe provider", got)
	}

	// Resetting restores normal head selection and stays race-free under concurrent access.
	reg.Reset(1)
	reg.Reset(2)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				got := p.Unwrap()
				if got != a && got != b {
					t.Errorf("unexpected provider %v", got)
					return
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 50 {
			reg.Trip(1, "402", true)
			reg.Reset(1)
		}
	}()
	wg.Wait()
}
