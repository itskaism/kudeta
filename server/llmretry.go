// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"time"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
)

// Retry policy plumbing.
//
// Five layers exist. Connect, empty-response and same-provider replay are
// endpoint properties: a profile may override the global default, and an empty
// profile field inherits the global one, which may itself be unset (built-in
// default). The circuit breaker and the intent replay are process-wide, so
// there is exactly one copy of each.

// retryPolicy reads the machine-wide policy. Without a database every layer
// keeps its built-in default.
func (s *Server) retryPolicy() db.LLMRetryPolicy {
	if s == nil || s.m == nil || s.m.pg == nil {
		return db.LLMRetryPolicy{}
	}
	return s.m.pg.LLMRetryPolicy()
}

// resolveRetry applies a profile's overrides to the global policy and converts
// the result to the carrier agent.Config expects. Layering is per field: a
// profile that pins only an interval still inherits the global attempts.
func resolveRetry(override db.RetryOverride, policy db.LLMRetryPolicy) agent.RetryConfig {
	connect := override.Connect.Or(policy.Connect)
	empty := override.Empty.Or(policy.Empty)
	stream := override.Stream.Or(policy.Stream)
	// Attempts keep their raw meaning here (0 = default, negative = off); the
	// SDK understands the same scale for its own layers.
	return agent.RetryConfig{
		ConnectAttempts: connect.Attempts, ConnectInterval: connect.Interval(),
		EmptyAttempts: empty.Attempts, EmptyInterval: empty.Interval(),
		StreamAttempts: stream.Attempts, StreamInterval: stream.Interval(),
	}
}

// applyProfileRetry stores the resolved policy on a profile-derived config.
func (s *Server) applyProfileRetry(cfg *agent.Config, p *db.LLMProfile) {
	if cfg == nil || p == nil {
		return
	}
	cfg.Retry = resolveRetry(p.Retry, s.retryPolicy())
}

// applyRetryPolicy pushes the process-wide breaker parameters into the
// registry, which sees them on every failure path. Startup and settings-save
// call it.
func (s *Server) applyRetryPolicy() {
	if s == nil || s.llmHealth == nil {
		return
	}
	breaker := s.retryPolicy().Breaker
	s.llmHealth.SetPolicy(breaker.Attempts, breaker.Interval())
}

// modelErrorRetryPolicy resolves how often an intent is re-run after a
// model_error and how long to wait between runs. The engine defaults apply
// without a database; intent attempts clamp at zero.
func (e *Engine) modelErrorRetryPolicy() (retries int, backoff time.Duration) {
	retries, backoff = modelErrorRetries, modelErrorRetryBackoff
	if e == nil || e.m == nil || e.m.pg == nil {
		return retries, backoff
	}
	rule := e.m.pg.LLMRetryPolicy().Intent
	if rule.Attempts != 0 {
		retries = max(rule.Attempts, 0)
	}
	if d := rule.Interval(); d > 0 {
		backoff = d
	}
	return retries, backoff
}

// emptyTurnNudgeLimit resolves how many idle-turn continuations one work may
// inject. The knob is the empty-response attempt count — both layers exist to
// get one more substantive answer — but read globally, because failover may
// switch profiles mid-intent while the limit spans the whole intent.
//
// Scale matches the SDK: 0 keeps the built-in default, negative disables the
// continuation and a positive value is literal.
func (e *Engine) emptyTurnNudgeLimit() int {
	if e == nil || e.m == nil || e.m.pg == nil {
		return defaultEmptyTurnNudges
	}
	switch attempts := e.m.pg.LLMRetryPolicy().Empty.Attempts; {
	case attempts == 0:
		return defaultEmptyTurnNudges
	case attempts < 0:
		return 0
	default:
		return attempts
	}
}
