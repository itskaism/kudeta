// SPDX-License-Identifier: AGPL-3.0-or-later

// Package llmpool fails over an LLM call across an ordered chain of profiles.
//
// A profile that cannot serve a request — no credit, revoked key, rate limit
// that outlived the SDK's retries, upstream outage — is abandoned for the next
// one. A process-wide breaker registry turns one task's discovery into a skip
// for every other task: a cooling-off profile is not attempted until its window
// expires, unless nothing else is left and the head is probed instead. The
// chain and the registry are owned by the caller; this package reads no
// configuration and holds no credentials.
//
// Streaming is special. A profile may only be abandoned before its first event
// reaches the caller, because replaying a request after partial output would
// duplicate the assistant turn. The failures failover targets exist for (401,
// 402, 429, 5xx, transport) surface while the request is being established, so
// they land in that safe window.
package llmpool

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"log"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/Autumn-27/norma/llm"
)

// Member is one profile in the chain, already built into a provider. The caller
// wraps the provider with its recorder, so a failed attempt is still attributed
// to its own profile.
type Member struct {
	ID     int64
	Name   string
	Model  string
	Format string // "anthropic" | "openai"
	// Priority and Active describe the profile for display; ordering is Rank's
	// job.
	Priority int
	Active   bool
	// Rank orders members: higher runs first, and equal ranks take turns
	// leading. The caller pins the chain head at RankActive, above every
	// user-settable priority.
	Rank int
	// WindowTokens is the profile's context window. A request estimated above it
	// is not sent. Zero disables the check.
	WindowTokens int
	Prov         llm.Provider
}

// RankActive is the rank of the chain head (the active profile, or one the
// caller bound explicitly). It outranks every configured priority.
const RankActive = int(^uint(0)>>1) - 1

// ErrExhausted is wrapped by the error returned once every member failed.
var ErrExhausted = errors.New("LLM failover: no profile is available")

// Pool is an llm.Provider over a fixed, ordered chain. Members are immutable
// after construction and all mutable state is shared or atomic, so it is safe
// for concurrent use.
type Pool struct {
	members []*Member
	health  *Registry
	rr      atomic.Uint64
}

var _ llm.Provider = (*Pool)(nil)

// New returns a Pool over members in chain order. An empty chain yields nil so
// callers can keep using the bare provider. A nil registry becomes an empty one.
func New(members []*Member, health *Registry) *Pool {
	if len(members) == 0 {
		return nil
	}
	if health == nil {
		health = NewRegistry(nil, nil)
	}
	return &Pool{members: members, health: health}
}

// Members returns the chain itself, in order.
func (p *Pool) Members() []*Member { return p.members }

// Head returns the first member of the chain.
func (p *Pool) Head() *Member { return p.members[0] }

// Unwrap returns the provider of the first healthy member in chain order, or
// the head member's provider when every breaker is open.
func (p *Pool) Unwrap() llm.Provider {
	if p == nil || len(p.members) == 0 {
		return nil
	}
	for _, m := range p.members {
		if m == nil || m.Prov == nil {
			continue
		}
		if p.health == nil || !p.health.IsOpen(m.ID) {
			return m.Prov
		}
	}
	for _, m := range p.members {
		if m != nil && m.Prov != nil {
			return m.Prov
		}
	}
	return nil
}

// Stream implements llm.Provider with failover. The order is fixed when the
// sequence is created. Each member is pumped until either it finishes, fails
// before producing output, or the caller stops consuming; see pumpMember.
func (p *Pool) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	order := p.order(req)
	return func(yield func(llm.StreamEvent, error) bool) {
		var lastErr error
		for i, m := range order {
			failed, completed := pumpMember(ctx, m, req, yield)
			switch {
			case completed:
				p.health.Pass(m.ID)
				return
			case failed == nil:
				// The caller stopped, or a terminal error was already yielded.
				return
			}

			lastErr = failed
			p.trip(m, failed)
			if next := i + 1; next < len(order) {
				n := order[next]
				log.Printf("[llmpool] LLM failover: %q(%s) → %q(%s), reason: %s",
					m.Name, m.Model, n.Name, n.Model, trimErr(failed))
			}
		}

		if lastErr == nil {
			lastErr = ErrExhausted
		}
		log.Printf("[llmpool] failover chain exhausted (all %d profiles failed), last error: %s", len(order), trimErr(lastErr))
		yield(llm.StreamEvent{}, fmt.Errorf("%w: %v", ErrExhausted, lastErr))
	}
}

// pumpMember forwards one member's stream to yield. completed reports a clean
// end; a non-nil failover error is safe to retry on the next member because
// nothing was emitted. When the caller stops, both are zero.
func pumpMember(ctx context.Context, m *Member, req llm.CompletionRequest, yield func(llm.StreamEvent, error) bool) (failover error, completed bool) {
	emitted := false
	for ev, err := range m.Prov.Stream(ctx, req) {
		if err != nil && !emitted && shouldFailover(ctx, err) {
			return err, false
		}
		if !yield(ev, err) {
			return nil, false
		}
		if err != nil {
			return nil, false
		}
		emitted = true
	}
	return nil, true
}

// Complete implements llm.Provider with failover. A non-streaming call is
// atomic, so every failover-eligible error may be retried on the next member.
func (p *Pool) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	order := p.order(req)
	var lastErr error
	for i, m := range order {
		msg, stop, usage, err := m.Prov.Complete(ctx, req)
		if err == nil {
			p.health.Pass(m.ID)
			return msg, stop, usage, nil
		}
		if !shouldFailover(ctx, err) {
			// The answer is definitive for this profile: context cancel or a
			// deterministic request error. Record it as served, not failed.
			p.health.Pass(m.ID)
			return llm.Message{}, "", llm.Usage{}, err
		}

		lastErr = err
		p.trip(m, err)
		if next := i + 1; next < len(order) {
			n := order[next]
			log.Printf("[llmpool] LLM failover: %q(%s) → %q(%s), reason: %s",
				m.Name, m.Model, n.Name, n.Model, trimErr(err))
		}
	}

	if lastErr == nil {
		lastErr = ErrExhausted
	}
	log.Printf("[llmpool] failover chain exhausted (all %d profiles failed), last error: %s", len(order), trimErr(lastErr))
	return llm.Message{}, "", llm.Usage{}, fmt.Errorf("%w: %v", ErrExhausted, lastErr)
}

// trip records a failure and logs the one that opens the breaker.
func (p *Pool) trip(m *Member, err error) {
	if p.health.Trip(m.ID, trimErr(err), isHardFailure(err)) {
		log.Printf("[llmpool] profile %q(%s) breaker tripped: %s", m.Name, m.Model, trimErr(err))
	}
}

// order selects what one call may try, in chain order: open breakers and
// windows smaller than the request are skipped, then equal-rank runs rotate so
// duplicate keys share the load. When everything is filtered out the head is
// still probed. Never empty.
func (p *Pool) order(req llm.CompletionRequest) []*Member {
	est := estimateTokens(req)
	open := make([]*Member, 0, len(p.members))
	for _, m := range p.members {
		if p.health.IsOpen(m.ID) {
			continue
		}
		if m.WindowTokens > 0 && est > m.WindowTokens {
			continue
		}
		open = append(open, m)
	}
	if len(open) == 0 {
		return p.members[:1]
	}
	return rotate(open, p.rr.Add(1)-1)
}

// rotate offsets every maximal run of equal rank by shift, independently, so
// same-rank profiles take turns leading. Single-member runs are left as-is.
func rotate(in []*Member, shift uint64) []*Member {
	out := make([]*Member, len(in))
	for i := 0; i < len(in); {
		end := i + 1
		for end < len(in) && in[end].Rank == in[i].Rank {
			end++
		}
		size := end - i
		offset := int(shift % uint64(size))
		for k := range size {
			out[i+k] = in[i+(k+offset)%size]
		}
		i = end
	}
	return out
}

// statusRe finds the HTTP status in the SDK's "<prefix>: status <code>: <body>"
// error text; the SDK exposes no typed error.
var statusRe = regexp.MustCompile(`status (\d{3})`)

// statusOf returns the status carried by err, or 0 when there is none.
func statusOf(err error) int {
	if err == nil {
		return 0
	}
	m := statusRe.FindStringSubmatch(err.Error())
	if m == nil {
		return 0
	}
	code, _ := strconv.Atoi(m[1])
	return code
}

// shouldFailover reports whether another profile could serve this request.
//
// Cancellation is never failed over: it is the user or a task timeout, and a
// backup key would only add credit burn and noise. 400 is never failed over:
// the same malformed or over-long request fails identically everywhere.
func shouldFailover(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	switch code := statusOf(err); {
	case code == 0:
		return true // transport-level: reset, DNS, timeout
	case code == 400:
		return false
	case code == 401, code == 402, code == 403, code == 404, code == 408, code == 429:
		return true
	case code >= 500:
		return true
	}
	return false
}

// isHardFailure reports whether err is deterministic for this profile — broken
// until a human fixes it — and therefore opens the breaker immediately.
func isHardFailure(err error) bool {
	switch statusOf(err) {
	case 401, 402, 403, 404:
		return true
	}
	return false
}

// trimErr flattens and shortens an error for logs and the status view.
func trimErr(err error) string {
	s := strings.TrimSpace(strings.ReplaceAll(err.Error(), "\n", " "))
	if r := []rune(s); len(r) > 300 {
		s = string(r[:300]) + "…"
	}
	return s
}

// estimateTokens crudely sizes a request so hopelessly small context windows
// can be skipped. It over-estimates slightly (~3.5 chars per token); precision
// is not needed, only "fits" versus "nowhere near".
func estimateTokens(req llm.CompletionRequest) int {
	chars := 0
	for _, s := range req.System {
		chars += len(s)
	}
	for _, m := range req.Messages {
		chars += contentLen(m.Content)
	}
	for _, t := range req.Tools {
		// The decoded schema map has no cheap serialized size; charge a flat
		// ~120 characters per top-level property instead.
		chars += len(t.Name) + len(t.Description) + len(t.InputSchema)*120
	}
	return chars * 2 / 7
}

// contentLen counts the size of a block list, recursing into tool results.
func contentLen(bs []llm.ContentBlock) int {
	n := 0
	for _, b := range bs {
		n += len(b.Text) + len(b.Thinking) + len(b.Input) + len(b.Name)
		n += contentLen(b.Content)
	}
	return n
}
