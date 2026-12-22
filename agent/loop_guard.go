// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	loopGuardWindowSize          = 12
	loopGuardRecentBlockWindow   = 8
	loopGuardRecentBlockCount    = 4
	loopGuardConsecutiveWarnAt   = 2
	loopGuardConsecutiveBlockAt  = 3
	loopGuardErrStreakThreshold  = 4
)

type loopGuardEntry struct {
	toolName string
	argsHash string
	isError  bool
}

// toolCallLoopGuard detects repeated failing tool calls and consecutive
// error/throttle streaks within a single run without mutating request.System.
type toolCallLoopGuard struct {
	mu                       sync.Mutex
	window                   []loopGuardEntry
	consecutiveErrOrThrottle int
	warned50                 bool
	warned80                 bool
	warnedCtx65              bool
	warnedCtx85              bool
}

func newToolCallLoopGuard() *toolCallLoopGuard {
	return &toolCallLoopGuard{
		window: make([]loopGuardEntry, 0, loopGuardWindowSize),
	}
}

func canonicalArgsHash(input []byte) string {
	trimmed := strings.TrimSpace(string(input))
	if trimmed == "" {
		trimmed = "{}"
	}
	var decoded any
	normalized := trimmed
	if err := json.Unmarshal([]byte(trimmed), &decoded); err == nil {
		if b, err := json.Marshal(decoded); err == nil {
			normalized = string(b)
		}
	}
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:8])
}

// CheckPre blocks a call before execution when the same (toolName, argsHash)
// already failed twice consecutively (3rd attempt) or failed 4 times within
// the last 8 calls.
func (g *toolCallLoopGuard) CheckPre(toolName string, input []byte) (bool, string) {
	if g == nil {
		return false, ""
	}
	hash := canonicalArgsHash(input)
	g.mu.Lock()
	defer g.mu.Unlock()

	consecutive := 0
	for i := len(g.window) - 1; i >= 0; i-- {
		e := g.window[i]
		if e.isError && e.toolName == toolName && e.argsHash == hash {
			consecutive++
		} else {
			break
		}
	}
	if consecutive >= loopGuardConsecutiveBlockAt-1 {
		return true, fmt.Sprintf("KUDETA loop guard: blocked repeated failing call to %s (%d consecutive identical failures). Change arguments, switch strategy, or record the observation and move on.", toolName, consecutive)
	}

	recentStart := len(g.window) - loopGuardRecentBlockWindow
	if recentStart < 0 {
		recentStart = 0
	}
	recentIdenticalErrs := 0
	for i := recentStart; i < len(g.window); i++ {
		e := g.window[i]
		if e.isError && e.toolName == toolName && e.argsHash == hash {
			recentIdenticalErrs++
		}
	}
	if recentIdenticalErrs >= loopGuardRecentBlockCount {
		return true, fmt.Sprintf("KUDETA loop guard: blocked repeated failing call to %s (%d identical failures in last %d calls). Switch approach or conclude with recorded facts.", toolName, recentIdenticalErrs, loopGuardRecentBlockWindow)
	}
	return false, ""
}

// RecordOutcome records one tool execution outcome and returns zero or more
// 1-line trailing runtime notices to append to the tool result.
func (g *toolCallLoopGuard) RecordOutcome(toolName string, input []byte, resultBody string, isErr bool) []string {
	if g == nil {
		return nil
	}
	hash := canonicalArgsHash(input)
	throttled := isNetworkToolName(toolName) && looksLikeHTTP403Or429(resultBody)

	g.mu.Lock()
	defer g.mu.Unlock()

	if len(g.window) >= loopGuardWindowSize {
		copy(g.window, g.window[1:])
		g.window[len(g.window)-1] = loopGuardEntry{toolName: toolName, argsHash: hash, isError: isErr}
	} else {
		g.window = append(g.window, loopGuardEntry{toolName: toolName, argsHash: hash, isError: isErr})
	}

	var notices []string
	if isErr {
		consecutive := 0
		for i := len(g.window) - 1; i >= 0; i-- {
			e := g.window[i]
			if e.isError && e.toolName == toolName && e.argsHash == hash {
				consecutive++
			} else {
				break
			}
		}
		if consecutive == loopGuardConsecutiveWarnAt {
			notices = append(notices, fmt.Sprintf("[KUDETA runtime notice] Repeated failing call to %s (%d consecutive identical failures). Change arguments, switch tactics, or record the observation; a 3rd identical failure will be blocked.", toolName, consecutive))
		}
	}

	if isErr || throttled {
		g.consecutiveErrOrThrottle++
		if g.consecutiveErrOrThrottle >= loopGuardErrStreakThreshold && g.consecutiveErrOrThrottle%loopGuardErrStreakThreshold == 0 {
			notices = append(notices, fmt.Sprintf("[KUDETA runtime notice] %d consecutive errors or HTTP 403/429 responses detected. Back off, check headers/status cause, switch vector, or record the negative observation and conclude.", g.consecutiveErrOrThrottle))
		}
	} else {
		g.consecutiveErrOrThrottle = 0
	}

	return notices
}

// CheckBudgetWatermark emits a single 1-line notice once when turn or wall-clock
// usage crosses 50%, and once when it crosses 80%.
func (g *toolCallLoopGuard) CheckBudgetWatermark(turnCount, maxTurns int, startedAt time.Time, maxDuration time.Duration, now time.Time) string {
	if g == nil || (maxTurns <= 0 && maxDuration <= 0) {
		return ""
	}
	var turnFrac, timeFrac float64
	if maxTurns > 0 && turnCount > 0 {
		turnFrac = float64(turnCount) / float64(maxTurns)
	}
	var remainingSec int
	if maxDuration > 0 && !startedAt.IsZero() {
		elapsed := now.Sub(startedAt)
		if elapsed > 0 {
			timeFrac = elapsed.Seconds() / maxDuration.Seconds()
		}
		rem := maxDuration - elapsed
		if rem > 0 {
			remainingSec = int(rem.Seconds())
		}
	}
	frac := turnFrac
	if timeFrac > frac {
		frac = timeFrac
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	var level int
	switch {
	case frac >= 0.80 && !g.warned80:
		g.warned80 = true
		g.warned50 = true
		level = 80
	case frac >= 0.50 && !g.warned50:
		g.warned50 = true
		level = 50
	default:
		return ""
	}

	var parts []string
	if maxTurns > 0 {
		parts = append(parts, fmt.Sprintf("turn %d/%d", turnCount, maxTurns))
	}
	if maxDuration > 0 {
		parts = append(parts, fmt.Sprintf("~%ds remaining", remainingSec))
	}
	detail := strings.Join(parts, ", ")
	if level == 80 {
		return fmt.Sprintf("[KUDETA budget notice] 80%% budget reached (%s). Stop opening new branches; verify and persist remaining facts/findings now.", detail)
	}
	return fmt.Sprintf("[KUDETA budget notice] 50%% budget reached (%s). Focus on verification and persist key facts/assets as you go.", detail)
}

// CheckContextPressure emits a single 1-line notice once when context fill
// crosses 65%, and once when it crosses 85%.
func (g *toolCallLoopGuard) CheckContextPressure(lastInputTokens, contextWindowTokens int) string {
	if g == nil || lastInputTokens <= 0 || contextWindowTokens <= 0 {
		return ""
	}
	frac := float64(lastInputTokens) / float64(contextWindowTokens)
	pct := int(frac * 100)

	g.mu.Lock()
	defer g.mu.Unlock()

	var level int
	switch {
	case frac >= 0.85 && !g.warnedCtx85:
		g.warnedCtx85 = true
		g.warnedCtx65 = true
		level = 85
	case frac >= 0.65 && !g.warnedCtx65:
		g.warnedCtx65 = true
		level = 65
	default:
		return ""
	}

	if level == 85 {
		return fmt.Sprintf("[KUDETA context notice] Context window %d%% full (%d/%d tokens). Compaction is imminent; persist remaining facts/findings/assets now and avoid verbose output.", pct, lastInputTokens, contextWindowTokens)
	}
	return fmt.Sprintf("[KUDETA context notice] Context window %d%% full (%d/%d tokens). Keep tool output targeted and persist key facts/findings before compaction.", pct, lastInputTokens, contextWindowTokens)
}

func isNetworkToolName(name string) bool {
	exec := executionName(name)
	switch exec {
	case "bash", "webfetch", "executeextratool", "dnslookup":
		return true
	}
	return strings.Contains(name, "browser") || strings.Contains(name, "nodriver")
}

func looksLikeHTTP403Or429(body string) bool {
	if body == "" {
		return false
	}
	lower := strings.ToLower(body)
	for _, marker := range []string{
		"http/1.0 403", "http/1.1 403", "http/2 403", "http/2.0 403", "http/3 403",
		"http/1.0 429", "http/1.1 429", "http/2 429", "http/2.0 429", "http/3 429",
		`"status":403`, `"status": 403`, `"status_code":403`, `"status_code": 403`,
		`"status":429`, `"status": 429`, `"status_code":429`, `"status_code": 429`,
		"status=403", "status=429", "429 too many requests",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}
