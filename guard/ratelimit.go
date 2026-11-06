// SPDX-License-Identifier: AGPL-3.0-or-later

package guard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Autumn-27/norma/hook"
	"github.com/itskaism/kudeta/scope"
)

// Default target throttle: eight requests per second with a burst of sixteen.
// A zero rate or burst disables the limiter.
const (
	DefaultTargetRPS   = 8.0
	DefaultTargetBurst = 16.0

	// rateLimitMaxWait is the longest a call may be held here. A longer wait is
	// turned into a block so the agent can pivot instead of stalling a slot.
	rateLimitMaxWait = 5 * time.Second
	// rateLimitBucketTTL drops buckets nobody touched, bounding memory for scans
	// across many discovered hosts.
	rateLimitBucketTTL = 10 * time.Minute
)

// RateLimitBlocked reports a reservation whose wait exceeds rateLimitMaxWait.
type RateLimitBlocked struct {
	Host    string
	Wait    time.Duration
	RPS     float64
	Burst   float64
	MaxWait time.Duration
}

func (e *RateLimitBlocked) Error() string {
	ceiling := e.MaxWait
	if ceiling <= 0 {
		ceiling = rateLimitMaxWait
	}
	return fmt.Sprintf("target rate limit: %s needs a %s wait, over the %s ceiling",
		e.Host, e.Wait.Round(time.Millisecond), ceiling)
}

// TargetLimiter is a process-wide, per-host token bucket. Buckets are
// independent, and reservations happen under a short lock without a sleep, so
// parallel tasks targeting different hosts never queue behind each other.
type TargetLimiter struct {
	mu      sync.Mutex
	hosts   map[string]*targetBucket
	rps     float64
	burst   float64
	ops     uint64
	nowFn   func() time.Time
	maxWait time.Duration
}

type targetBucket struct {
	tokens float64
	last   time.Time
}

// NewTargetLimiter builds a limiter. Non-positive values are treated as
// disabled; sources that want a disabled limiter can simply pass zero.
func NewTargetLimiter(rps, burst float64) *TargetLimiter {
	if rps < 0 {
		rps = 0
	}
	if burst < 0 {
		burst = 0
	}
	return &TargetLimiter{
		hosts:   make(map[string]*targetBucket),
		rps:     rps,
		burst:   burst,
		nowFn:   time.Now,
		maxWait: rateLimitMaxWait,
	}
}

// Enabled reports whether the limiter meters anything.
func (l *TargetLimiter) Enabled() bool {
	return l != nil && l.rps > 0 && l.burst > 0
}

// Wait reserves one request slot for host and waits until it is due. It blocks
// on ctx while waiting and returns ctx.Err() when the call is cancelled. A wait
// beyond maxWait returns *RateLimitBlocked without sleeping.
func (l *TargetLimiter) Wait(ctx context.Context, host string) error {
	if !l.Enabled() {
		return nil
	}
	key, ok := limitHostKey(host)
	if !ok {
		return nil
	}

	now := l.nowFn()
	l.mu.Lock()
	b := l.hosts[key]
	if b == nil {
		b = &targetBucket{tokens: l.burst, last: now}
		l.hosts[key] = b
	} else {
		elapsed := now.Sub(b.last)
		if elapsed > 0 {
			b.tokens += elapsed.Seconds() * l.rps
			if b.tokens > l.burst {
				b.tokens = l.burst
			}
			b.last = now
		}
	}
	if b.tokens >= 1 {
		b.tokens--
		l.ops++
		prune := l.ops%256 == 0
		l.mu.Unlock()
		if prune {
			l.prune(now)
		}
		return nil
	}
	// Reserve by going negative; refill during the wait repays it. This orders
	// concurrent callers without a thundering herd and without holding the lock.
	b.tokens--
	wait := time.Duration(-b.tokens / l.rps * float64(time.Second))
	l.mu.Unlock()

	if wait > l.maxWait {
		l.release(key)
		return &RateLimitBlocked{Host: key, Wait: wait, RPS: l.rps, Burst: l.burst, MaxWait: l.maxWait}
	}

	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		l.release(key)
		return ctx.Err()
	}
}

// release returns a reservation after a block or cancellation.
func (l *TargetLimiter) release(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if b := l.hosts[key]; b != nil {
		b.tokens++
		if b.tokens > l.burst {
			b.tokens = l.burst
		}
	}
}

// prune drops idle buckets. It runs at most every 256 reservations.
func (l *TargetLimiter) prune(now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for key, b := range l.hosts {
		if now.Sub(b.last) >= rateLimitBucketTTL && b.tokens >= l.burst {
			delete(l.hosts, key)
		}
	}
}

// limitHostKey canonicalises a target host. IP literals share the canonical
// address so 2001:0db8::1 and 2001:db8::1 meter together. Loopback and empty
// hosts are skipped.
func limitHostKey(host string) (string, bool) {
	h := strings.ToLower(strings.TrimSpace(host))
	h = strings.Trim(h, "[]")
	if h == "" || h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return "", false
	}
	if ip := net.ParseIP(h); ip != nil {
		if ip.IsLoopback() || ip.IsUnspecified() {
			return "", false
		}
		return ip.String(), true
	}
	return h, true
}

// defaultTargetLimiter is installed by the server from persisted settings.
var defaultTargetLimiter atomic.Pointer[TargetLimiter]

// SetTargetLimiter installs the process-wide limiter. Passing nil disables
// target throttling for guards that have no limiter of their own.
func SetTargetLimiter(l *TargetLimiter) { defaultTargetLimiter.Store(l) }

// DefaultTargetLimiter returns the process-wide limiter, if any.
func DefaultTargetLimiter() *TargetLimiter { return defaultTargetLimiter.Load() }

// WithTargetLimiter overrides the process-wide limiter for one guard.
func (g *Guard) WithTargetLimiter(l *TargetLimiter) { g.limiter = l }

// applyTargetLimit waits for every target in a shell call. A wait beyond the
// ceiling becomes a platform block with the exact delay in the reason.
func (g *Guard) applyTargetLimit(ctx context.Context, ev hook.Event) (result hook.Result, blocked bool) {
	if ev.ToolName != "Bash" && ev.ToolName != "shell_send" {
		return hook.Result{}, false
	}
	l := g.limiter
	if l == nil {
		l = DefaultTargetLimiter()
	}
	if !l.Enabled() {
		return hook.Result{}, false
	}
	for _, t := range scope.ExtractTargets(ev.Input) {
		err := l.Wait(ctx, t.Host)
		if err == nil {
			continue
		}
		var limited *RateLimitBlocked
		if errors.As(err, &limited) {
			reason := fmt.Sprintf("target rate limit: %s is saturated; next slot in %s (limit %.3g req/s, burst %.3g)",
				limited.Host, limited.Wait.Round(time.Millisecond), limited.RPS, limited.Burst)
			return g.block(ev.ToolName, systemBlockMessage(reason), commandSurface(ev)), true
		}
		reason := "target rate limit wait cancelled: " + err.Error()
		return g.block(ev.ToolName, systemBlockMessage(reason), commandSurface(ev)), true
	}
	return hook.Result{}, false
}
