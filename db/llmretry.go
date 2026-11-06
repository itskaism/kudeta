// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"encoding/json"
	"time"
)

// The retry policy is one machine-wide settings row. It is read on
// provider-build and work wrap-up paths, and values are clamped on both sides so
// a hand-edited row or API payload cannot exceed the sane band.
const settingLLMRetryPolicy = "llm_retry_policy"

// RetryRule configures one retry layer. Zero fields mean "unset": attempts 0
// keeps the built-in default, -1 disables the layer and a positive value is
// literal; interval 0 keeps the caller's ladder and a positive value is a fixed
// millisecond delay.
type RetryRule struct {
	Attempts   int `json:"attempts"`
	IntervalMS int `json:"interval_ms"`
}

// retry bounds: more attempts stop repairing anything transient, and an interval
// over an hour outlasts every failure worth waiting for.
const (
	maxRetryAttempts   = 20
	maxRetryIntervalMS = 3600_000
)

// Interval returns the fixed delay, or 0 when the caller should keep its ladder.
func (r RetryRule) Interval() time.Duration {
	if r.IntervalMS <= 0 {
		return 0
	}
	return time.Duration(r.IntervalMS) * time.Millisecond
}

// Or fills unset fields from fallback, keeping explicit ones. It layers a
// profile override over the global policy field by field.
func (r RetryRule) Or(fallback RetryRule) RetryRule {
	if r.Attempts == 0 {
		r.Attempts = fallback.Attempts
	}
	if r.IntervalMS == 0 {
		r.IntervalMS = fallback.IntervalMS
	}
	return r
}

// Clamped pulls the rule back into the supported band.
func (r RetryRule) Clamped() RetryRule {
	if r.Attempts < -1 {
		r.Attempts = -1
	}
	if r.Attempts > maxRetryAttempts {
		r.Attempts = maxRetryAttempts
	}
	if r.IntervalMS < 0 {
		r.IntervalMS = 0
	}
	if r.IntervalMS > maxRetryIntervalMS {
		r.IntervalMS = maxRetryIntervalMS
	}
	return r
}

// RetryOverride is a profile's optional override for the three per-endpoint
// layers. A zero rule inherits the global policy.
type RetryOverride struct {
	Connect RetryRule `json:"connect"`
	Empty   RetryRule `json:"empty"`
	Stream  RetryRule `json:"stream"`
}

// Clamped bounds every overridden layer.
func (o RetryOverride) Clamped() RetryOverride {
	o.Connect, o.Empty, o.Stream = o.Connect.Clamped(), o.Empty.Clamped(), o.Stream.Clamped()
	return o
}

// LLMRetryPolicy is the five-layer global retry configuration. Connect, Empty
// and Stream are per-endpoint and profile-overridable; Breaker and Intent are
// process-wide.
type LLMRetryPolicy struct {
	// Connect: connection setup (reset/timeout/429/5xx before streaming).
	Connect RetryRule `json:"connect"`
	// Empty: completed response with no content block (OpenAI format only).
	Empty RetryRule `json:"empty"`
	// Stream: same-provider replay before any output was delivered.
	Stream RetryRule `json:"stream"`
	// Breaker: consecutive transient failures before rotation trips; interval is
	// the fixed cooldown in place of the 1/5/30 minute ladder.
	Breaker RetryRule `json:"breaker"`
	// Intent: whole-intent rerun after model_error.
	Intent RetryRule `json:"intent"`
}

// Clamped bounds every layer.
func (p LLMRetryPolicy) Clamped() LLMRetryPolicy {
	p.Connect, p.Empty, p.Stream = p.Connect.Clamped(), p.Empty.Clamped(), p.Stream.Clamped()
	p.Breaker, p.Intent = p.Breaker.Clamped(), p.Intent.Clamped()
	return p
}

// LLMRetryPolicy reads the global policy. Missing, unreadable, empty or
// malformed values mean every layer uses its built-in default (the zero policy).
func (d *DB) LLMRetryPolicy() LLMRetryPolicy {
	var p LLMRetryPolicy
	if d == nil {
		return p
	}
	raw, ok, err := d.GetSetting(settingLLMRetryPolicy)
	if err != nil || !ok || raw == "" {
		return p
	}
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return LLMRetryPolicy{}
	}
	return p.Clamped()
}

// SetLLMRetryPolicy stores the policy after clamping.
func (d *DB) SetLLMRetryPolicy(p LLMRetryPolicy) error {
	raw, err := json.Marshal(p.Clamped())
	if err != nil {
		return err
	}
	return d.SetSetting(settingLLMRetryPolicy, string(raw))
}
