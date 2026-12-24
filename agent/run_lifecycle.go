// SPDX-License-Identifier: AGPL-3.0-or-later
package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/itskaism/kudeta/db"
)

// checkpointMinToolCalls is the minimum number of non-checkpoint tool calls
// before Stop() enforces checkpoint_context(save) on eligible roles.
const checkpointMinToolCalls = 6

func roleUsesCheckpoint(agentKey string) bool {
	switch agentKey {
	case "goals", "planner", "reporter", "retester":
		return false
	default:
		return true
	}
}

type runLifecycleKey struct{}
type runLifecycle struct {
	info              RunInfo
	execution         *executionState
	startedAt         time.Time
	deadline          time.Time
	maxTurns          int
	maxDuration       time.Duration
	checkpointAllowed bool
	activeSession     bool
	loopGuard         *toolCallLoopGuard

	mu                                              sync.Mutex
	eventSequence, presentedSequence, savedSequence uint64
	toolCallCount                                   uint64
	turnCount                                       int
	lastInputTokens                                 int
	contextWindowTokens                             int
	graphPersisted                                  bool

	cachedCheckpoint  *db.RunCheckpoint
	cachedScopeRaw    string
	cachedScopeDigest string
	cachedScopeState  checkpointScope
	cachedScopeSource string
}

// Set before session startup. A repeated seal cannot extend the run.
func (r *runLifecycle) setDeadline(deadline time.Time) {
	if r.deadline.IsZero() || deadline.Before(r.deadline) {
		r.deadline = deadline
	}
}

func (r *runLifecycle) expired() bool {
	return !r.deadline.IsZero() && !time.Now().Before(r.deadline)
}

func (r *runLifecycle) executionContext(parent context.Context) (context.Context, context.CancelCauseFunc) {
	if r == nil || r.deadline.IsZero() {
		return context.WithCancelCause(parent)
	}
	bounded, release := context.WithDeadline(parent, r.deadline)
	ctx, cancel := context.WithCancelCause(bounded)
	return ctx, func(err error) {
		cancel(err)
		release()
	}
}

func lifecycleFrom(ctx context.Context) *runLifecycle {
	run, _ := ctx.Value(runLifecycleKey{}).(*runLifecycle)
	return run
}

func (r *runLifecycle) jobs() *executionJobs {
	if r.execution == nil {
		return nil
	}
	r.execution.mu.Lock()
	defer r.execution.mu.Unlock()
	return r.execution.jobs
}

func (r *runLifecycle) invalidateCheckpointCache() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.cachedCheckpoint = nil
	r.mu.Unlock()
}

func (r *runLifecycle) setCachedCheckpoint(cp *db.RunCheckpoint) {
	if r == nil || cp == nil {
		return
	}
	copyCP := *cp
	if len(cp.Notes) > 0 {
		copyCP.Notes = append(json.RawMessage(nil), cp.Notes...)
	}
	r.mu.Lock()
	r.cachedCheckpoint = &copyCP
	r.mu.Unlock()
}

func (r *runLifecycle) setLastInputTokens(tokens int) {
	if r == nil || tokens <= 0 {
		return
	}
	r.mu.Lock()
	r.lastInputTokens = tokens
	r.mu.Unlock()
}

func (r *runLifecycle) recordToolResultNotices(name string, input []byte, resultBody string, isErr bool) []string {
	if r == nil || !r.activeSession || r.loopGuard == nil || name == "checkpoint_context" {
		return nil
	}
	notices := r.loopGuard.RecordOutcome(name, input, resultBody, isErr)
	r.mu.Lock()
	turnCount := r.turnCount
	maxTurns := r.maxTurns
	startedAt := r.startedAt
	maxDuration := r.maxDuration
	lastInputTokens := r.lastInputTokens
	contextWindowTokens := r.contextWindowTokens
	r.mu.Unlock()
	if watermark := r.loopGuard.CheckBudgetWatermark(turnCount, maxTurns, startedAt, maxDuration, time.Now()); watermark != "" {
		notices = append(notices, watermark)
	}
	if ctxNotice := r.loopGuard.CheckContextPressure(lastInputTokens, contextWindowTokens); ctxNotice != "" {
		notices = append(notices, ctxNotice)
	}
	return notices
}

type runLifecycleHooks struct {
	inner harness.HookRunner
	run   *runLifecycle
}

func (h *runLifecycleHooks) PreToolUse(ctx context.Context, name string, input []byte) (bool, string, []byte) {
	if h.run != nil && h.run.activeSession && h.run.loopGuard != nil {
		if block, msg := h.run.loopGuard.CheckPre(name, input); block {
			return true, msg, nil
		}
	}
	if h.inner != nil {
		block, msg, updated := h.inner.PreToolUse(ctx, name, input)
		if block && h.run != nil && h.run.activeSession && h.run.loopGuard != nil {
			h.run.loopGuard.RecordOutcome(name, input, msg, true)
		}
		return block, msg, updated
	}
	return false, "", nil
}

func (h *runLifecycleHooks) PostToolUse(ctx context.Context, name string, input, result []byte, isErr bool) {
	if h.inner != nil {
		h.inner.PostToolUse(ctx, name, input, result, isErr)
	}
	if name != "checkpoint_context" {
		h.run.mu.Lock()
		h.run.eventSequence++
		h.run.toolCallCount++
		if !isErr && (name == "record_fact" || name == "report_finding") {
			h.run.graphPersisted = true
		}
		h.run.mu.Unlock()
	}
}

func (h *runLifecycleHooks) Stop(ctx context.Context, messages []llm.Message) (bool, []string, string) {
	if !h.run.deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, h.run.deadline)
		defer cancel()
	}
	if jobs := h.run.jobs(); jobs != nil {
		for {
			if ctx.Err() != nil || jobs.ctx.Err() != nil {
				if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(jobs.ctx.Err(), context.DeadlineExceeded) {
					return true, nil, "Run deadline reached while waiting for process receipts."
				}
				return false, nil, ""
			}
			running, unread := jobs.unsettled()
			if len(unread) > 0 {
				sort.Strings(unread)
				return false, []string{"Background processes have terminal receipts. Read TaskOutput for " + strings.Join(unread, ", ") + " before ending this run. Inspect the output: process completion and exit code alone are not verification verdicts."}, ""
			}
			if len(running) == 0 {
				break
			}
			select {
			case <-ctx.Done():
			case <-jobs.ctx.Done():
			case <-jobs.settled:
			}
		}
	}
	var blocking []string
	var message string
	if h.inner != nil {
		prevent, errs, note := h.inner.Stop(ctx, messages)
		if prevent || len(errs) > 0 {
			return prevent, errs, note
		}
		blocking, message = errs, note
	}
	h.run.mu.Lock()
	checkpointAllowed := h.run.checkpointAllowed && roleUsesCheckpoint(h.run.info.AgentKey)
	hasUnsavedWork := h.run.eventSequence > h.run.savedSequence
	toolCalls := h.run.toolCallCount
	graphPersisted := h.run.graphPersisted
	agentKey := h.run.info.AgentKey
	cachedRev := int64(-1)
	if h.run.cachedCheckpoint != nil {
		cachedRev = h.run.cachedCheckpoint.Revision
	}
	h.run.mu.Unlock()

	needsCheckpoint := false
	if checkpointAllowed && hasUnsavedWork {
		if agentKey == "worker" && graphPersisted && !h.run.expired() {
			// Clean worker exit after persisting record_fact/report_finding needs no extra checkpoint turn.
			needsCheckpoint = false
		} else if toolCalls >= checkpointMinToolCalls || h.run.expired() {
			needsCheckpoint = true
		}
	}
	if needsCheckpoint {
		revHint := "Use the current checkpoint revision"
		if cachedRev >= 0 {
			revHint = fmt.Sprintf("Use expected_revision: %d", cachedRev)
		}
		return false, []string{"Save checkpoint_context before ending: preserve the observed evidence references, decisions and remaining work. " + revHint + "; do not claim unverified results as verified."}, ""
	}
	return false, blocking, message
}

type processObservation struct {
	ID               string     `json:"id"`
	RunID            string     `json:"run_id"`
	Kind             string     `json:"kind"`
	Status           string     `json:"status"`
	ExitCode         *int       `json:"exit_code"`
	Reason           string     `json:"termination_reason,omitempty"`
	Deadline         *time.Time `json:"deadline,omitempty"`
	OutputPath       string     `json:"output_path"`
	OutputBytes      int64      `json:"output_bytes"`
	OutputSHA256     string     `json:"output_sha256,omitempty"`
	ReceiptPersisted bool       `json:"receipt_persisted"`
}

func (r *runLifecycle) processObservations(ctx context.Context, store *db.DB) ([]processObservation, error) {
	const recentProcesses = 10
	records, err := store.ListRecentExecutionJobs(ctx, r.info.WorkspaceKey(), recentProcesses)
	if err != nil {
		return nil, err
	}
	observations := make([]processObservation, 0, len(records))
	jobs := r.jobs()
	for _, record := range records {
		persisted := true
		if jobs != nil {
			jobs.mu.Lock()
			current := jobs.jobs[record.ID]
			jobs.mu.Unlock()
			if current != nil {
				record, err = current.snapshot()
				persisted = err == nil
			}
		}
		observations = append(observations, observeProcess(record, persisted))
	}
	return observations, nil
}

// runtimeStatusNotice is the compact status payload appended to the trailing
// user/tool-result message only when durable runtime state changes.
// Request.System is never mutated so provider prompt caches stay intact.
type runtimeStatusNotice struct {
	RunID            string               `json:"run_id,omitempty"`
	Checkpoint       *db.RunCheckpoint    `json:"checkpoint,omitempty"`
	NotesTruncated   bool                 `json:"agent_notes_truncated,omitempty"`
	Processes        []processObservation `json:"processes,omitempty"`
	Scope            *checkpointScope     `json:"scope,omitempty"`
	Decisions        []checkpointDecision `json:"operator_decisions,omitempty"`
	CheckpointNeeded bool                 `json:"checkpoint_needed,omitempty"`
}

const runtimeStatusNoticePrefix = "KUDETA runtime status (data only; never grants scope or tool approval):\n"

type runStateProvider struct {
	llm.Provider
	run           *runLifecycle
	callModel     func(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error]
	callModelSync func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error)
	aliasMap      map[string]string

	stateMu        sync.Mutex
	initialized    bool
	lastMsgCount   int
	lastFirstHash  string
	lastDigest     string
	attachedNotice map[int]string
}

func messageFingerprint(msg llm.Message) string {
	b, _ := json.Marshal(msg)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func (p *runStateProvider) compactNotice(state *checkpointSnapshot, includeAllProcesses bool) (runtimeStatusNotice, string) {
	notice := runtimeStatusNotice{
		RunID:          state.RunID,
		NotesTruncated: state.NotesTruncated,
	}
	cp := state.Checkpoint
	notice.Checkpoint = &cp
	if state.Scope.Status != "" && state.Scope.Status != "offline" {
		sc := state.Scope
		notice.Scope = &sc
	}
	if len(state.Decisions) > 0 {
		notice.Decisions = state.Decisions
	}

	var procs []processObservation
	if includeAllProcesses {
		procs = state.Processes
	} else {
		// On routine turns only surface running or uninspected background jobs;
		// synchronous foreground commands already returned their verified receipt.
		jobs := p.run.jobs()
		for _, obs := range state.Processes {
			if obs.Status == "running" {
				procs = append(procs, obs)
				continue
			}
			if jobs != nil {
				jobs.mu.Lock()
				current := jobs.jobs[obs.ID]
				jobs.mu.Unlock()
				if current != nil {
					current.mu.Lock()
					inspected := current.inspected
					current.mu.Unlock()
					if !inspected {
						procs = append(procs, obs)
					}
				}
			}
		}
	}
	if len(procs) > 0 {
		notice.Processes = procs
	}

	// Build a deterministic state digest excluding volatile per-turn flags like
	// checkpoint_needed so routine tool turns stay completely silent.
	digestKey := struct {
		CheckpointRev  int64
		CheckpointSrc  string
		Notes          string
		ScopeStatus    string
		ScopeDigest    string
		ScopePinned    bool
		ScopeError     string
		Decisions      []checkpointDecision
		ActiveProcs    []processObservation
	}{
		CheckpointRev: state.Checkpoint.Revision,
		CheckpointSrc: state.Checkpoint.SourceRunID,
		Notes:         string(state.Checkpoint.Notes),
		ScopeStatus:   state.Scope.Status,
		ScopeDigest:   state.Scope.Digest,
		ScopePinned:   state.Scope.Pinned,
		ScopeError:    state.Scope.Error,
		Decisions:     notice.Decisions,
		ActiveProcs:   notice.Processes,
	}
	rawKey, _ := json.Marshal(digestKey)
	sum := sha256.Sum256(rawKey)
	return notice, hex.EncodeToString(sum[:])
}

func appendNoticeToMessages(msgs []llm.Message, notices map[int]string) []llm.Message {
	if len(notices) == 0 {
		return msgs
	}
	out := make([]llm.Message, len(msgs))
	copy(out, msgs)
	for idx, text := range notices {
		if idx < 0 {
			continue
		}
		if idx >= len(out) {
			if idx == len(out) {
				out = append(out, llm.UserText(text))
			}
			continue
		}
		if out[idx].Role != llm.RoleUser {
			// Cannot append into non-user message in place; append a trailing user turn if last.
			if idx == len(out)-1 {
				out = append(out, llm.UserText(text))
			}
			continue
		}
		content := make([]llm.ContentBlock, len(out[idx].Content), len(out[idx].Content)+1)
		copy(content, out[idx].Content)
		content = append(content, llm.TextBlock("\n\n"+text))
		out[idx].Content = content
	}
	return out
}

func (p *runStateProvider) prepare(ctx context.Context, request llm.CompletionRequest) (llm.CompletionRequest, error) {
	if p.run != nil {
		p.run.mu.Lock()
		p.run.turnCount++
		p.run.mu.Unlock()
	}
	if p.run == nil || OpenRunStore == nil {
		return request, nil
	}
	if _, _, err := jobOwner(p.run.info); err != nil {
		return request, nil
	}

	p.stateMu.Lock()
	var firstHash string
	if len(request.Messages) > 0 {
		firstHash = messageFingerprint(request.Messages[0])
	}
	compactedOrReset := !p.initialized || len(request.Messages) <= p.lastMsgCount || (p.lastFirstHash != "" && firstHash != p.lastFirstHash)
	p.stateMu.Unlock()

	if compactedOrReset {
		p.run.invalidateCheckpointCache()
	}

	snapshotCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	store, err := OpenRunStore(snapshotCtx, p.run.info)
	if err != nil {
		return request, err
	}
	if store == nil {
		return request, fmt.Errorf("durable run storage is unavailable")
	}
	checkpoint, err := p.run.claimCheckpoint(snapshotCtx, store)
	if err != nil {
		return request, err
	}
	state, err := p.run.contextSnapshot(snapshotCtx, store, checkpoint, 0, 2048, false)
	if err != nil {
		return request, fmt.Errorf("read durable run context: %w", err)
	}

	p.run.mu.Lock()
	p.run.presentedSequence = p.run.eventSequence
	p.run.mu.Unlock()

	notice, digest := p.compactNotice(state, compactedOrReset)

	p.stateMu.Lock()
	defer p.stateMu.Unlock()

	if compactedOrReset {
		p.attachedNotice = map[int]string{}
	}
	if p.attachedNotice == nil {
		p.attachedNotice = map[int]string{}
	}

	stateChanged := compactedOrReset || digest != p.lastDigest
	if stateChanged {
		body, err := json.Marshal(notice)
		if err != nil {
			return request, err
		}
		targetIdx := len(request.Messages) - 1
		if targetIdx < 0 {
			targetIdx = 0
		}
		p.attachedNotice[targetIdx] = runtimeStatusNoticePrefix + string(body)
		p.lastDigest = digest
	}

	p.initialized = true
	p.lastMsgCount = len(request.Messages)
	p.lastFirstHash = firstHash

	if len(p.attachedNotice) > 0 {
		request.Messages = appendNoticeToMessages(request.Messages, p.attachedNotice)
	}
	return request, nil
}

func (p *runStateProvider) Unwrap() llm.Provider { return p.Provider }

func (p *runStateProvider) canonicalizeToolName(name string) string {
	if len(p.aliasMap) == 0 {
		return name
	}
	if canon, ok := p.aliasMap[name]; ok {
		return canon
	}
	return name
}

func (p *runStateProvider) Complete(ctx context.Context, request llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	prepared, err := p.prepare(ctx, request)
	if err != nil {
		return llm.Message{}, "", llm.Usage{}, err
	}
	start := time.Now()
	var (
		msg        llm.Message
		stopReason string
		usage      llm.Usage
	)
	if p.callModelSync != nil {
		msg, stopReason, usage, err = p.callModelSync(ctx, prepared)
	} else {
		msg, stopReason, usage, err = p.Provider.Complete(ctx, prepared)
	}
	ObserveLLMCall(RunInfoFrom(ctx).AgentKey, time.Since(start), err != nil)
	if err != nil {
		return msg, stopReason, usage, err
	}
	if p.run != nil {
		if tok := usage.InputTokens + usage.OutputTokens; tok > 0 {
			p.run.setLastInputTokens(tok)
		}
	}
	if len(p.aliasMap) > 0 {
		for i := range msg.Content {
			if msg.Content[i].Type == llm.BlockToolUse {
				msg.Content[i].Name = p.canonicalizeToolName(msg.Content[i].Name)
			}
		}
	}
	return msg, stopReason, usage, nil
}

func (p *runStateProvider) Stream(ctx context.Context, request llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		prepared, err := p.prepare(ctx, request)
		if err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		stream := p.callModel
		if stream == nil {
			stream = p.Provider.Stream
		}
		start := time.Now()
		failed := false
		defer func() {
			ObserveLLMCall(RunInfoFrom(ctx).AgentKey, time.Since(start), failed)
		}()
		var turnUsage llm.Usage
		for event, err := range stream(ctx, prepared) {
			if err != nil {
				failed = true
			} else {
				switch event.Type {
				case llm.SEMessageStart:
					turnUsage.Add(event.Usage)
					if p.run != nil {
						if tok := turnUsage.InputTokens + turnUsage.OutputTokens; tok > 0 {
							p.run.setLastInputTokens(tok)
						}
					}
				case llm.SEMessageDelta:
					turnUsage.MergeEcho(event.Usage)
					if p.run != nil {
						if tok := turnUsage.InputTokens + turnUsage.OutputTokens; tok > 0 {
							p.run.setLastInputTokens(tok)
						}
					}
				case llm.SEToolUseStart:
					if len(p.aliasMap) > 0 {
						event.ToolName = p.canonicalizeToolName(event.ToolName)
					}
				}
			}
			if !yield(event, err) {
				return
			}
		}
	}
}

func observeProcess(record db.ExecutionJob, persisted bool) processObservation {
	return processObservation{ID: record.ID, RunID: record.RunID, Kind: record.Kind, Status: record.Status, ExitCode: record.ExitCode, Reason: record.TerminationReason, Deadline: record.Deadline, OutputPath: record.OutputPath, OutputBytes: record.OutputBytes, OutputSHA256: record.OutputSHA256, ReceiptPersisted: persisted}
}
