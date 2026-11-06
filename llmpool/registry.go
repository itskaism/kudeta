// SPDX-License-Identifier: AGPL-3.0-or-later
package llmpool

import (
	"sync"
	"time"
)

// State is one profile's circuit-breaker state.
type State struct {
	Fails     int       // consecutive failures; reset by a success or by a trip
	Trips     int       // times opened; indexes the cooldown ladder
	OpenUntil time.Time // zero or past = closed
	LastError string
	LastAt    time.Time
}

// Open reports whether the breaker is in its cooling-off window.
func (s State) Open() bool { return time.Now().Before(s.OpenUntil) }

// softTripAfter is the default number of consecutive transient failures that
// open a breaker. Deterministic failures open it on the first one regardless.
const softTripAfter = 3

// backoff is the cooldown ladder indexed by opening count. Later openings cool
// longer, and the final rung repeats, so a persistently broken profile stops
// being probed every round.
var backoff = [...]time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute}

// Registry stores every profile's breaker by id. It is process-wide and
// outlives any Pool, so rebuilding a chain keeps what earlier requests learned.
type Registry struct {
	mu sync.Mutex
	m  map[int64]*State

	// persist and forget mirror state to durable storage. Both are optional and
	// always called outside the lock.
	persist func(id int64, st State)
	forget  func(id int64)

	// softTrip and cooldown hold the operator overrides verbatim; zero means
	// "use the built-in default", negative softTrip means "never soft-trip".
	softTrip int
	cooldown time.Duration
}

// NewRegistry returns an empty registry. Either callback may be nil.
func NewRegistry(persist func(id int64, st State), forget func(id int64)) *Registry {
	return &Registry{m: make(map[int64]*State), persist: persist, forget: forget}
}

// SetPolicy replaces both breaker knobs. softTrip: 0 keeps the default of three
// consecutive transient failures, a negative value disables transient tripping,
// and a positive value is the new threshold. cooldown > 0 replaces the ladder
// with one fixed window. Safe at any time; it does not retime open breakers.
func (r *Registry) SetPolicy(softTrip int, cooldown time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.softTrip, r.cooldown = softTrip, cooldown
}

// tripAfter is the effective transient threshold. A zero/negative result means
// transient failures never trip; the caller holds the lock.
func (r *Registry) tripAfter() int {
	if r.softTrip == 0 {
		return softTripAfter
	}
	return max(r.softTrip, 0)
}

// coolFor is the window for the n-th opening (1-based); the caller holds the
// lock. A non-positive override falls through to the ladder, whose last rung
// repeats forever.
func (r *Registry) coolFor(n int) time.Duration {
	if r.cooldown > 0 {
		return r.cooldown
	}
	if n <= len(backoff) {
		return backoff[n-1]
	}
	return backoff[len(backoff)-1]
}

// Restore seeds a profile from durable storage without calling persist.
func (r *Registry) Restore(id int64, st State) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := st
	r.m[id] = &cp
}

// Get returns a copy of one profile's state, or the zero state.
func (r *Registry) Get(id int64) State {
	r.mu.Lock()
	defer r.mu.Unlock()
	if st := r.m[id]; st != nil {
		return *st
	}
	return State{}
}

// IsOpen reports whether a profile is cooling off.
func (r *Registry) IsOpen(id int64) bool { return r.Get(id).Open() }

// Pass records a success: a clean profile is left alone, otherwise its state is
// dropped and the persisted row forgotten. Success means the streak is over.
func (r *Registry) Pass(id int64) {
	r.mu.Lock()
	st := r.m[id]
	if st == nil || (st.Fails == 0 && st.Trips == 0 && st.OpenUntil.IsZero()) {
		r.mu.Unlock()
		return
	}
	delete(r.m, id)
	forget := r.forget
	r.mu.Unlock()
	if forget != nil {
		forget(id)
	}
}

// Trip records a failure. A hard (deterministic) failure opens the breaker at
// once; a transient one opens it only on the configured consecutive failure.
// The result reports that this call opened it, so the caller can log once. Every
// failure is persisted, not only openings.
func (r *Registry) Trip(id int64, errMsg string, hard bool) (tripped bool) {
	r.mu.Lock()
	st := r.m[id]
	if st == nil {
		st = &State{}
		r.m[id] = st
	}
	st.Fails++
	st.LastError = errMsg
	st.LastAt = time.Now()

	threshold := r.tripAfter()
	if hard || (threshold > 0 && st.Fails >= threshold) {
		st.Trips++
		st.OpenUntil = time.Now().Add(r.coolFor(st.Trips))
		st.Fails = 0
		tripped = true
	}
	snap := *st
	persist := r.persist
	r.mu.Unlock()

	if persist != nil {
		persist(id, snap)
	}
	return tripped
}

// Reset discards a profile's state unconditionally — the operator's "recover
// now" action.
func (r *Registry) Reset(id int64) {
	r.mu.Lock()
	delete(r.m, id)
	forget := r.forget
	r.mu.Unlock()
	if forget != nil {
		forget(id)
	}
}

// Snapshot returns a copy of every tracked state, for the status view.
func (r *Registry) Snapshot() map[int64]State {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[int64]State, len(r.m))
	for id, st := range r.m {
		out[id] = *st
	}
	return out
}
