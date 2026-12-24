// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"encoding/json"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
)

const (
	toolUsageBatchSize     = 50
	toolUsageFlushInterval = 500 * time.Millisecond
	toolUsageQueueCapacity = 2000
)

type toolUsageRecorder interface {
	InsertToolUsage(*db.ToolUsage) error
}

type toolUsageBatchFn func(ctx context.Context, batch []*db.ToolUsage) error

// toolUsageSink batches tool_usage writes off the synchronous tool execution
// path (up to 50 rows or 500ms per flush) with clean Close() drain and a
// synchronous fallback when closed or uninitialized.
type toolUsageSink struct {
	mu            sync.Mutex
	ch            chan *db.ToolUsage
	done          chan struct{}
	closed        bool
	batchSize     int
	flushInterval time.Duration
	writeBatch    toolUsageBatchFn
	fallback      func(*db.ToolUsage) error
}

func newToolUsageSink(ctx context.Context, pg *db.DB) *toolUsageSink {
	if pg == nil {
		return nil
	}
	return newToolUsageSinkWithFuncs(ctx, toolUsageBatchSize, toolUsageFlushInterval, pg.InsertToolUsageBatch, pg.InsertToolUsage)
}

func newToolUsageSinkWithFuncs(
	ctx context.Context,
	batchSize int,
	flushInterval time.Duration,
	writeBatch toolUsageBatchFn,
	fallback func(*db.ToolUsage) error,
) *toolUsageSink {
	if ctx == nil {
		ctx = context.Background()
	}
	if batchSize <= 0 {
		batchSize = toolUsageBatchSize
	}
	if flushInterval <= 0 {
		flushInterval = toolUsageFlushInterval
	}
	s := &toolUsageSink{
		ch:            make(chan *db.ToolUsage, toolUsageQueueCapacity),
		done:          make(chan struct{}),
		batchSize:     batchSize,
		flushInterval: flushInterval,
		writeBatch:    writeBatch,
		fallback:      fallback,
	}
	go s.run(ctx)
	return s
}

func (s *toolUsageSink) run(ctx context.Context) {
	defer close(s.done)
	defer func() {
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
	}()

	ticker := time.NewTicker(s.flushInterval)
	defer ticker.Stop()

	batch := make([]*db.ToolUsage, 0, s.batchSize)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := s.writeBatch(flushCtx, batch)
		cancel()
		if err != nil {
			log.Printf("[toolusage] batch insert (%d rows): %v", len(batch), err)
		}
		batch = batch[:0]
	}

	for {
		select {
		case row, ok := <-s.ch:
			if !ok {
				flush()
				return
			}
			batch = append(batch, row)
			if len(batch) >= s.batchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-ctx.Done():
			for {
				select {
				case row, ok := <-s.ch:
					if !ok {
						flush()
						return
					}
					batch = append(batch, row)
					if len(batch) >= s.batchSize {
						flush()
					}
				default:
					flush()
					return
				}
			}
		}
	}
}

// InsertToolUsage enqueues a copy of row onto the bounded async buffer, falling
// back synchronously when the sink is closed.
func (s *toolUsageSink) InsertToolUsage(u *db.ToolUsage) error {
	if s == nil || u == nil {
		return nil
	}
	cp := *u
	s.mu.Lock()
	if !s.closed && s.ch != nil {
		select {
		case s.ch <- &cp:
			s.mu.Unlock()
			return nil
		default:
			// Buffer full: drop lock and fall through to synchronous write so
			// metering never blocks while holding s.mu.
		}
	}
	fb := s.fallback
	s.mu.Unlock()
	if fb != nil {
		return fb(&cp)
	}
	return nil
}

// Close flushes all queued tool_usage rows and waits for the writer goroutine
// to exit. Safe to call multiple times.
func (s *toolUsageSink) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.closed {
		done := s.done
		s.mu.Unlock()
		if done != nil {
			<-done
		}
		return
	}
	s.closed = true
	ch := s.ch
	done := s.done
	s.mu.Unlock()
	if ch != nil {
		close(ch)
	}
	if done != nil {
		<-done
	}
}

type postToolSteerKey struct{}

// withPostToolSteer attaches a non-blocking steering drainer to ctx so tools
// append queued planner steering messages onto their completed result without
// aborting valid in-flight calls in PreToolUse.
func withPostToolSteer(ctx context.Context, drain func() []string) context.Context {
	if drain == nil {
		return ctx
	}
	return context.WithValue(ctx, postToolSteerKey{}, drain)
}

func drainPostToolSteer(ctx context.Context) []string {
	if ctx == nil {
		return nil
	}
	fn, ok := ctx.Value(postToolSteerKey{}).(func() []string)
	if !ok || fn == nil {
		return nil
	}
	return fn()
}

func formatPostToolSteerNote(msgs []string) string {
	if len(msgs) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, msg := range msgs {
		msg = strings.TrimSpace(msg)
		if msg == "" {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteString("\n\n")
		}
		sb.WriteString("[Planner real-time steering] ")
		sb.WriteString(msg)
	}
	if sb.Len() == 0 {
		return ""
	}
	sb.WriteString("\n(Your tool call completed normally; incorporate this planner instruction into your next step.)")
	return sb.String()
}

func appendPostToolSteerResult(ctx context.Context, res actool.Result) actool.Result {
	note := formatPostToolSteerNote(drainPostToolSteer(ctx))
	if note == "" {
		return res
	}
	res.Content = append(res.Content, llm.TextBlock("\n\n"+note))
	return res
}

// meteredTool records one usage row just before the wrapped tool runs and
// appends any non-blocking post-tool steering guidance onto the result. The
// resolved tool is embedded so schemas, defaults and permissions stay intact.
type meteredTool struct {
	actool.CoreTool
	recorder toolUsageRecorder
	toolKey  string
	agentKey string
	ri       agent.RunInfo
}

func meterTool(t actool.CoreTool, recorder toolUsageRecorder, toolKey, agentKey string, ri agent.RunInfo) actool.CoreTool {
	if recorder == nil {
		return t
	}
	return &meteredTool{CoreTool: t, recorder: recorder, toolKey: toolKey, agentKey: agentKey, ri: ri}
}

// Unwrap exposes the underlying tool so boundary checks can inspect adapters
// wrapped by metering.
func (m *meteredTool) Unwrap() actool.CoreTool { return m.CoreTool }

func (m *meteredTool) Call(ctx context.Context, input json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
	if err := m.recorder.InsertToolUsage(&db.ToolUsage{
		ToolKey:       m.toolKey,
		AgentKey:      m.agentKey,
		TaskID:        m.ri.TaskID,
		ExplorationID: m.ri.ExplorationID,
		IntentID:      m.ri.IntentID,
		SessionID:     m.ri.SessionID,
	}); err != nil {
		log.Printf("[toolusage] insert %s: %v", m.toolKey, err)
	}
	start := time.Now()
	res, err := m.CoreTool.Call(ctx, input, tc)
	agent.ObserveToolExec(m.agentKey, time.Since(start), err != nil || res.IsError)
	if err == nil {
		res = appendPostToolSteerResult(ctx, res)
	}
	return res, err
}

// steerPostTool wraps non-catalog tools (such as MCP or host tools) so they
// also receive non-blocking post-tool steering injections.
type steerPostTool struct {
	actool.CoreTool
}

func wrapPostToolSteer(t actool.CoreTool) actool.CoreTool {
	if t == nil {
		return nil
	}
	return &steerPostTool{CoreTool: t}
}

func (w *steerPostTool) Unwrap() actool.CoreTool { return w.CoreTool }

func (w *steerPostTool) Call(ctx context.Context, input json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
	res, err := w.CoreTool.Call(ctx, input, tc)
	if err == nil {
		res = appendPostToolSteerResult(ctx, res)
	}
	return res, err
}
