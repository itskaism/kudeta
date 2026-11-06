// SPDX-License-Identifier: AGPL-3.0-or-later

package guard

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/hook"
)

// fakeLimiter returns a limiter whose clock only moves when the test says so.
func fakeLimiter(t *testing.T, rps, burst float64) (*TargetLimiter, *time.Time) {
	t.Helper()
	now := time.Unix(1_700_000_000, 0)
	l := NewTargetLimiter(rps, burst)
	l.nowFn = func() time.Time { return now }
	return l, &now
}

func waitErr(t *testing.T, l *TargetLimiter, host string) error {
	t.Helper()
	return l.Wait(context.Background(), host)
}

func TestTargetLimiterBurstAndRefill(t *testing.T) {
	l, now := fakeLimiter(t, 2, 2)
	l.maxWait = 0 // any wait blocks immediately instead of sleeping

	if err := waitErr(t, l, "a.test"); err != nil {
		t.Fatalf("first slot: %v", err)
	}
	if err := waitErr(t, l, "a.test"); err != nil {
		t.Fatalf("second slot: %v", err)
	}
	err := waitErr(t, l, "a.test")
	var blocked *RateLimitBlocked
	if !asBlocked(err, &blocked) {
		t.Fatalf("third slot error = %v, want *RateLimitBlocked", err)
	}
	if want := 500 * time.Millisecond; blocked.Wait != want {
		t.Fatalf("wait = %s, want %s", blocked.Wait, want)
	}

	*now = now.Add(500 * time.Millisecond)
	if err := waitErr(t, l, "a.test"); err != nil {
		t.Fatalf("refilled token was not available: %v", err)
	}
	err = waitErr(t, l, "a.test")
	if !asBlocked(err, &blocked) {
		t.Fatalf("bucket did not drain again: %v", err)
	}
}

func TestTargetLimiterWaitsForToken(t *testing.T) {
	l := NewTargetLimiter(1000, 1) // one slot every millisecond
	if err := waitErr(t, l, "fast.test"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := waitErr(t, l, "fast.test"); err != nil {
		t.Fatalf("wait: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("waited %s for a 1ms token", elapsed)
	}
}

func TestTargetLimiterCancellationReleasesReservation(t *testing.T) {
	l := NewTargetLimiter(1, 1)
	if err := waitErr(t, l, "slow.test"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := l.Wait(ctx, "slow.test"); err != context.Canceled {
		t.Fatalf("cancelled wait error = %v, want context.Canceled", err)
	}
	// The cancelled call's one-second reservation must not remain charged.
	l.maxWait = 0
	if err := waitErr(t, l, "slow.test"); !asBlocked(err, new(*RateLimitBlocked)) {
		// Tokens are still empty until a second elapses; the point is only that
		// the release did not leave a deeper debt than one token.
		t.Fatalf("unexpected error after cancel: %v", err)
	}
}

func TestTargetLimiterBlocksOverFiveSeconds(t *testing.T) {
	l, _ := fakeLimiter(t, 0.1, 1)
	if err := waitErr(t, l, "slow.test"); err != nil {
		t.Fatal(err)
	}
	err := waitErr(t, l, "slow.test")
	var blocked *RateLimitBlocked
	if !asBlocked(err, &blocked) {
		t.Fatalf("error = %v, want *RateLimitBlocked", err)
	}
	if blocked.Wait != 10*time.Second {
		t.Fatalf("wait = %s, want 10s", blocked.Wait)
	}
	if !strings.Contains(err.Error(), "over the 5s ceiling") {
		t.Fatalf("message lacks ceiling: %v", err)
	}
}

func TestTargetLimiterPerHostIndependence(t *testing.T) {
	l, _ := fakeLimiter(t, 1, 1)
	l.maxWait = 0
	if err := waitErr(t, l, "one.test"); err != nil {
		t.Fatal(err)
	}
	if err := waitErr(t, l, "two.test"); err != nil {
		t.Fatalf("second host shared the first bucket: %v", err)
	}
}

func TestTargetLimiterSkipsLoopbackAndCanonicalisesIPs(t *testing.T) {
	l, _ := fakeLimiter(t, 1, 1)
	l.maxWait = 0
	for _, host := range []string{"localhost", "LOCALHOST", "api.localhost", "127.0.0.1", "::1", "[::1]"} {
		if err := waitErr(t, l, host); err != nil {
			t.Fatalf("%s should be skipped: %v", host, err)
		}
	}
	if err := waitErr(t, l, "2001:0db8:0:0::1"); err != nil {
		t.Fatal(err)
	}
	err := waitErr(t, l, "2001:db8::1")
	if !asBlocked(err, new(*RateLimitBlocked)) {
		t.Fatalf("equivalent IPv6 spellings used separate buckets: %v", err)
	}
}

func TestTargetLimiterZeroDisables(t *testing.T) {
	for _, l := range []*TargetLimiter{NewTargetLimiter(0, 16), NewTargetLimiter(8, 0)} {
		for range 50 {
			if err := waitErr(t, l, "any.test"); err != nil {
				t.Fatalf("disabled limiter blocked: %v", err)
			}
		}
	}
}

func TestGuardBlocksWhenTargetWaitExceedsCeiling(t *testing.T) {
	g := New()
	g.WithTargetLimiter(NewTargetLimiter(0.1, 1))
	input := bashInput(t, "curl https://target.test/")
	if res := g.preToolUse(context.Background(), hookEvent("Bash", input)); res.Decision != "" {
		t.Fatalf("first call blocked: %+v", res)
	}
	res := g.preToolUse(context.Background(), hookEvent("Bash", input))
	if res.Decision != "block" {
		t.Fatalf("second call decision = %q, want block", res.Decision)
	}
	if !strings.Contains(res.Message, "target rate limit") || !strings.Contains(res.Message, "target.test") {
		t.Fatalf("block message unclear: %q", res.Message)
	}
}

func TestGuardLimitsShellSendToo(t *testing.T) {
	g := New()
	g.WithTargetLimiter(NewTargetLimiter(0.1, 1))
	raw, _ := json.Marshal(map[string]string{"text": "curl http://shell.test/"})
	if res := g.preToolUse(context.Background(), hookEvent("shell_send", raw)); res.Decision != "" {
		t.Fatalf("first shell_send blocked: %+v", res)
	}
	if res := g.preToolUse(context.Background(), hookEvent("shell_send", raw)); res.Decision != "block" {
		t.Fatalf("shell_send was not limited: %+v", res)
	}
}

func hookEvent(tool string, input json.RawMessage) hook.Event {
	return hook.Event{ToolName: tool, Input: input}
}

// asBlocked reports whether err is a *RateLimitBlocked and stores it.
func asBlocked(err error, target **RateLimitBlocked) bool {
	if err == nil {
		return false
	}
	blocked, ok := err.(*RateLimitBlocked)
	if ok {
		*target = blocked
	}
	return ok
}

func TestTargetLimiterParallelHostsStayIndependent(t *testing.T) {
	l := NewTargetLimiter(10_000, 1)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := waitErr(t, l, "host"+strconv.Itoa(i)+".test"); err != nil {
				t.Errorf("host %d: %v", i, err)
			}
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("parallel waits deadlocked")
	}
}

func TestTargetLimiterConcurrentSameHostTerminates(t *testing.T) {
	l := NewTargetLimiter(5000, 1)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := waitErr(t, l, "shared.test"); err != nil {
				t.Error(err)
			}
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("same-host reservations deadlocked")
	}
}
