// SPDX-License-Identifier: AGPL-3.0-or-later

// Package llmrec records LLM provider calls. Every call writes a lightweight
// usage row; when body recording is enabled it also stores the request, the
// reconstructed response and the raw HTTP bytes.
package llmrec

import (
	"context"
	"encoding/json"
	"iter"
	"log"
	"strings"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"
	"github.com/itskaism/kudeta/db"
)

type taskIDContextKey struct{}
type workerContextKey struct{}

// WithTaskID records the registry task id for a call. A blank id leaves ctx
// unchanged. Session ids carry exploration ids, which are a different space.
func WithTaskID(ctx context.Context, taskID string) context.Context {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return ctx
	}
	return context.WithValue(ctx, taskIDContextKey{}, taskID)
}

// TaskIDFrom reports the explicit registry task id, or "".
func TaskIDFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	taskID, _ := ctx.Value(taskIDContextKey{}).(string)
	return strings.TrimSpace(taskID)
}

// WithWorker forces the lane label for a call that runs outside a
// worker/planner session (for example the intercept judge). A blank label
// leaves ctx unchanged.
func WithWorker(ctx context.Context, worker string) context.Context {
	worker = strings.TrimSpace(worker)
	if worker == "" {
		return ctx
	}
	return context.WithValue(ctx, workerContextKey{}, worker)
}

func workerFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	worker, _ := ctx.Value(workerContextKey{}).(string)
	return strings.TrimSpace(worker)
}

// Recorder wraps a provider. The thinking parameters are stored here because
// the transport injects them into the wire body and they never reach
// CompletionRequest.
type Recorder struct {
	inner           llm.Provider
	pg              *db.DB
	model           string
	prof            string
	thinkingType    string
	reasoningEffort string
	enabled         func() bool
}

// Wrap builds a Recorder. A nil enabled predicate records unconditionally.
func Wrap(inner llm.Provider, pg *db.DB, model, profName, thinkingType, reasoningEffort string, enabled func() bool) *Recorder {
	return &Recorder{
		inner:           inner,
		pg:              pg,
		model:           model,
		prof:            profName,
		thinkingType:    thinkingType,
		reasoningEffort: reasoningEffort,
		enabled:         enabled,
	}
}

// Unwrap returns the wrapped provider for capability inspection.
func (r *Recorder) Unwrap() llm.Provider {
	if r == nil {
		return nil
	}
	return r.inner
}

// parseSession splits "exp<N>-<role>[-suffix]" into N and role.
func parseSession(s string) (taskID, worker string) {
	if !strings.HasPrefix(s, "exp") {
		return "", ""
	}
	rest := s[3:]
	dash := strings.IndexByte(rest, '-')
	if dash < 0 {
		return rest, ""
	}
	taskID = rest[:dash]
	rest = rest[dash+1:]
	if next := strings.IndexByte(rest, '-'); next >= 0 {
		return taskID, rest[:next]
	}
	return taskID, rest
}

// attribution resolves the metering labels for one call.
func (r *Recorder) attribution(ctx context.Context) (session, taskID, worker string, expID int64) {
	session = transcript.SessionIDFrom(ctx)
	parsedID, parsedWorker := parseSession(session)
	worker = parsedWorker
	if override := workerFrom(ctx); override != "" {
		worker = override
	}
	expID = db.ParseExpID(parsedID)
	taskID = TaskIDFrom(ctx)
	if taskID == "" {
		taskID = parsedID
	}
	return session, taskID, worker, expID
}

// Stream implements llm.Provider. Body accumulation only happens when
// recording is enabled, but the whole stream is always metered.
func (r *Recorder) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	recordBodies := r.enabled == nil || r.enabled()
	start := time.Now()
	session, taskID, worker, expID := r.attribution(ctx)
	reqBody := ""
	var capt *Capture
	if recordBodies {
		reqBody = r.serializeRequest(req)
		ctx, capt = NewCapture(ctx)
	}

	return func(yield func(llm.StreamEvent, error) bool) {
		var (
			text     strings.Builder
			thinking strings.Builder
			usage    llm.Usage
			stop     string
			failure  error
		)
		settled := false
		finish := func(err error) {
			if settled {
				return
			}
			settled = true
			status := "ok"
			if err != nil {
				status = "error"
			}
			r.recordUsage(taskID, expID, worker, usage, int(time.Since(start).Milliseconds()), status)
			if recordBodies {
				r.record(req, session, taskID, worker, reqBody, capt, start, text.String(), thinking.String(), usage, stop, err)
			}
		}
		defer func() { finish(ctx.Err()) }()

		for ev, err := range r.inner.Stream(ctx, req) {
			if err != nil {
				failure = err
				finish(failure)
				if !yield(ev, err) {
					return
				}
				return
			}
			switch ev.Type {
			case llm.SETextDelta:
				if recordBodies {
					text.WriteString(ev.Text)
				}
			case llm.SEThinkingDelta:
				if recordBodies {
					thinking.WriteString(ev.Text)
				}
			case llm.SEMessageStart:
				usage.Add(ev.Usage)
			case llm.SEMessageDelta:
				if ev.StopReason != "" {
					stop = ev.StopReason
				}
				usage.Add(ev.Usage)
			}
			if !yield(ev, err) {
				return
			}
		}
		finish(failure)
	}
}

// Complete implements the atomic completion path with the same metering and
// recording as Stream.
func (r *Recorder) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	recordBodies := r.enabled == nil || r.enabled()
	start := time.Now()
	session, taskID, worker, expID := r.attribution(ctx)
	reqBody := ""
	var capt *Capture
	if recordBodies {
		reqBody = r.serializeRequest(req)
		ctx, capt = NewCapture(ctx)
	}

	msg, stop, usage, err := r.inner.Complete(ctx, req)
	status := "ok"
	if err != nil {
		status = "error"
	}
	r.recordUsage(taskID, expID, worker, usage, int(time.Since(start).Milliseconds()), status)
	if recordBodies {
		r.record(req, session, taskID, worker, reqBody, capt, start, msg.Text(), thinkingText(msg), usage, stop, err)
	}
	return msg, stop, usage, err
}

func thinkingText(msg llm.Message) string {
	var b strings.Builder
	for _, block := range msg.Content {
		if block.Type == llm.BlockThinking && block.Thinking != "" {
			b.WriteString(block.Thinking)
		}
	}
	return b.String()
}

// recordUsage appends the always-on metering row. A call with no model and no
// tokens carries nothing to meter.
func (r *Recorder) recordUsage(taskID string, expID int64, worker string, usage llm.Usage, latencyMs int, status string) {
	if r.pg == nil {
		return
	}
	if r.model == "" && usage.InputTokens == 0 && usage.OutputTokens == 0 &&
		usage.CacheReadTokens == 0 && usage.CacheWriteTokens == 0 {
		return
	}
	err := r.pg.InsertLLMUsage(&db.LLMUsage{
		TaskID:        taskID,
		ExplorationID: expID,
		Worker:        worker,
		Model:         r.model,
		ProfileName:   r.prof,
		LatencyMs:     latencyMs,
		InputTokens:   usage.InputTokens,
		OutputTokens:  usage.OutputTokens,
		CacheRead:     usage.CacheReadTokens,
		CacheWrite:    usage.CacheWriteTokens,
		Status:        status,
	})
	if err != nil {
		log.Printf("[llmusage] insert: %v", err)
	}
}

// record stores the full debug trace synchronously, so task deletion can drain
// calls and delete their rows without a late insert recreating one.
func (r *Recorder) record(req llm.CompletionRequest, session, taskID, worker, reqBody string, capt *Capture, start time.Time, text, thinking string, usage llm.Usage, stop string, callErr error) {
	status := "ok"
	errMsg := ""
	if callErr != nil {
		status = "error"
		errMsg = callErr.Error()
	}
	response := map[string]any{
		"text":        text,
		"stop_reason": stop,
		"usage": map[string]int{
			"input_tokens":       usage.InputTokens,
			"output_tokens":      usage.OutputTokens,
			"cache_read_tokens":  usage.CacheReadTokens,
			"cache_write_tokens": usage.CacheWriteTokens,
		},
	}
	if thinking != "" {
		response["thinking"] = thinking
	}
	respBody, _ := json.Marshal(response)

	rec := &db.LLMRecord{
		SessionID:    session,
		TaskID:       taskID,
		Worker:       worker,
		Model:        r.model,
		ProfileName:  r.prof,
		LatencyMs:    int(time.Since(start).Milliseconds()),
		InputTokens:  usage.InputTokens,
		OutputTokens: usage.OutputTokens,
		CacheRead:    usage.CacheReadTokens,
		CacheWrite:   usage.CacheWriteTokens,
		Status:       status,
		Error:        errMsg,
		RequestBody:  reqBody,
		ResponseBody: string(respBody),
		RawRequest:   capt.RawRequest(),
		RawResponse:  capt.RawResponse(),
	}
	if err := r.pg.InsertLLMRecord(rec); err != nil {
		log.Printf("[llmrec] insert: %v", err)
	}
}

// serializeRequest renders the debug view of a request. Tool schemas are
// reduced to names because full schemas dwarf everything else.
func (r *Recorder) serializeRequest(req llm.CompletionRequest) string {
	m := map[string]any{
		"system":     req.System,
		"messages":   req.Messages,
		"max_tokens": req.MaxTokens,
	}
	effType := r.thinkingType
	if req.Thinking != "" {
		effType = req.Thinking
	}
	if effType != "" || r.reasoningEffort != "" {
		m["thinking"] = map[string]string{"type": effType, "effort": r.reasoningEffort}
	}
	if len(req.Tools) > 0 {
		names := make([]string, len(req.Tools))
		for i, tool := range req.Tools {
			names[i] = tool.Name
		}
		m["tools"] = names
		m["tools_count"] = len(req.Tools)
	}
	if req.Temperature != nil {
		m["temperature"] = *req.Temperature
	}
	if len(req.Stop) > 0 {
		m["stop"] = req.Stop
	}
	b, _ := json.Marshal(m)
	return string(b)
}
