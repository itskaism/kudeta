// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/itskaism/kudeta/db"
)

const (
	logSinkBatchSize     = 50
	logSinkFlushInterval = 250 * time.Millisecond
)

// LogLine is one captured backend log entry served by the /api/logs endpoints.
type LogLine struct {
	Seq   int64  `json:"seq"`
	DBID  int64  `json:"db_id,omitempty"`
	TS    string `json:"ts"`
	Level string `json:"level"` // info | warn | error
	Tag   string `json:"tag"`
	Text  string `json:"text"`
}

type dbWriteReq struct {
	seq int64
	ll  LogLine
}

type logBatchWriter func(ctx context.Context, batch []dbWriteReq) ([]int64, error)

// logSinkT tees the standard logger into a fixed-capacity circular buffer and
// live subscribers while still passing bytes to stderr.
type logSinkT struct {
	mu    sync.Mutex
	ring  []LogLine
	head  int
	count int
	cap   int
	seq   int64
	subs  map[chan LogLine]struct{}
	out   io.Writer

	batchSize     int
	flushInterval time.Duration

	dbOnce sync.Once
	dbCh   chan dbWriteReq
	dbDone chan struct{}
}

var logSink = &logSinkT{cap: 3000, subs: make(map[chan LogLine]struct{}), out: os.Stderr}

// StartLogCapture routes the standard logger through the sink. Call once at
// startup.
func StartLogCapture() { log.SetOutput(logSink) }

// pushRingLocked appends l into the fixed-capacity circular buffer, overwriting
// the oldest entry when full so old backing arrays are never pinned.
func (s *logSinkT) pushRingLocked(l LogLine) {
	if s.cap <= 0 {
		return
	}
	if len(s.ring) != s.cap {
		s.ring = make([]LogLine, s.cap)
		s.head = 0
		s.count = 0
	}
	if s.count < s.cap {
		idx := (s.head + s.count) % s.cap
		s.ring[idx] = l
		s.count++
		return
	}
	s.ring[s.head] = l
	s.head = (s.head + 1) % s.cap
}

func (s *logSinkT) snapshotRingLocked() []LogLine {
	if s.count == 0 || len(s.ring) == 0 {
		return nil
	}
	out := make([]LogLine, s.count)
	for i := 0; i < s.count; i++ {
		out[i] = s.ring[(s.head+i)%s.cap]
	}
	return out
}

func insertLogBatchPG(pg *db.DB) logBatchWriter {
	return func(ctx context.Context, batch []dbWriteReq) ([]int64, error) {
		if len(batch) == 0 {
			return nil, nil
		}
		var sb strings.Builder
		sb.WriteString("INSERT INTO server_logs(level,tag,text) VALUES ")
		args := make([]any, 0, len(batch)*3)
		for i, req := range batch {
			if i > 0 {
				sb.WriteByte(',')
			}
			base := i*3 + 1
			fmt.Fprintf(&sb, "($%d,$%d,$%d)", base, base+1, base+2)
			args = append(args, req.ll.Level, req.ll.Tag, req.ll.Text)
		}
		sb.WriteString(" RETURNING id")
		rows, err := pg.QueryContext(ctx, sb.String(), args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		ids := make([]int64, 0, len(batch))
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return ids, nil
	}
}

func (s *logSinkT) applyDBIDs(batch []dbWriteReq, ids []int64) {
	n := len(batch)
	if len(ids) < n {
		n = len(ids)
	}
	if n == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.count == 0 || len(s.ring) == 0 || s.cap <= 0 {
		return
	}
	newestIdx := (s.head + s.count - 1) % s.cap
	newestSeq := s.ring[newestIdx].Seq
	oldestSeq := s.ring[s.head].Seq
	for i := 0; i < n; i++ {
		seq := batch[i].seq
		if seq < oldestSeq || seq > newestSeq {
			continue
		}
		offset := newestSeq - seq
		if offset >= 0 && offset < int64(s.count) {
			idx := (s.head + s.count - 1 - int(offset)) % s.cap
			if s.ring[idx].Seq == seq {
				s.ring[idx].DBID = ids[i]
			}
		}
	}
}

func (s *logSinkT) startBatchWriter(ctx context.Context, writeBatch logBatchWriter) {
	if ctx == nil {
		ctx = context.Background()
	}
	batchSize := s.batchSize
	if batchSize <= 0 {
		batchSize = logSinkBatchSize
	}
	interval := s.flushInterval
	if interval <= 0 {
		interval = logSinkFlushInterval
	}

	ch := make(chan dbWriteReq, 2000)
	done := make(chan struct{})
	s.mu.Lock()
	s.dbCh = ch
	s.dbDone = done
	s.mu.Unlock()

	go func() {
		defer close(done)
		defer func() {
			s.mu.Lock()
			if s.dbCh == ch {
				s.dbCh = nil
			}
			s.mu.Unlock()
		}()

		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		batch := make([]dbWriteReq, 0, batchSize)
		flush := func() {
			if len(batch) == 0 {
				return
			}
			flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			ids, err := writeBatch(flushCtx, batch)
			cancel()
			if err != nil {
				_, _ = os.Stderr.Write([]byte("[logsink] db write: " + err.Error() + "\n"))
			} else if len(ids) > 0 {
				s.applyDBIDs(batch, ids)
			}
			batch = batch[:0]
		}

		for {
			select {
			case req, ok := <-ch:
				if !ok {
					flush()
					return
				}
				batch = append(batch, req)
				if len(batch) >= batchSize {
					flush()
				}
			case <-ticker.C:
				flush()
			case <-ctx.Done():
				// Drain buffered writes without blocking so shutdown flushes them.
				for {
					select {
					case req, ok := <-ch:
						if !ok {
							flush()
							return
						}
						batch = append(batch, req)
						if len(batch) >= batchSize {
							flush()
						}
					default:
						flush()
						return
					}
				}
			}
		}
	}()
}

// SetDB wires persistence once: history is restored and later lines are queued
// for the batched async writer.
func (s *logSinkT) SetDB(ctx context.Context, pg *db.DB) {
	if pg == nil {
		return
	}
	s.dbOnce.Do(func() {
		if logs, err := pg.RecentLogs(100); err == nil && len(logs) > 0 {
			s.mu.Lock()
			existing := s.snapshotRingLocked()
			restored := make([]LogLine, 0, len(logs))
			for _, l := range logs {
				s.seq++
				restored = append(restored, LogLine{
					Seq:   s.seq,
					DBID:  l.ID,
					TS:    l.CreatedAt.Format(time.RFC3339),
					Level: l.Level,
					Tag:   l.Tag,
					Text:  l.Text,
				})
			}
			combined := append(restored, existing...)
			if s.cap > 0 && len(combined) > s.cap {
				combined = combined[len(combined)-s.cap:]
			}
			s.head = 0
			s.count = 0
			for _, entry := range combined {
				s.pushRingLocked(entry)
			}
			s.mu.Unlock()
		}

		s.startBatchWriter(ctx, insertLogBatchPG(pg))
	})
}

// Close flushes pending batched DB writes and waits for the writer goroutine to
// finish. Safe to call multiple times or when no DB writer was started.
func (s *logSinkT) Close() {
	s.mu.Lock()
	ch := s.dbCh
	s.dbCh = nil
	done := s.dbDone
	s.mu.Unlock()
	if ch != nil {
		close(ch)
	}
	if done != nil {
		<-done
	}
}

// Write implements io.Writer for the standard logger.
func (s *logSinkT) Write(p []byte) (int, error) {
	_, _ = s.out.Write(p)
	if line := strings.TrimRight(string(p), "\n"); strings.TrimSpace(line) != "" {
		s.add(parseLog(line))
	}
	return len(p), nil
}

func (s *logSinkT) add(l LogLine) {
	s.mu.Lock()
	s.seq++
	l.Seq = s.seq
	s.pushRingLocked(l)
	if s.dbCh != nil {
		select {
		case s.dbCh <- dbWriteReq{seq: l.Seq, ll: l}:
		default:
		}
	}
	// Send non-blockingly under s.mu so unsubscribe cannot close a channel
	// while add is still attempting to send to it.
	for sub := range s.subs {
		select {
		case sub <- l:
		default:
		}
	}
	s.mu.Unlock()
}

// recent returns lines after since, capped to limit from the newest side, and
// the current cursor.
func (s *logSinkT) recent(since int64, limit int) (lines []LogLine, cursor int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cursor = s.seq
	if s.cap <= 0 || s.count == 0 {
		return nil, cursor
	}
	if limit <= 0 || limit > s.cap {
		limit = s.cap
	}
	for i := 0; i < s.count; i++ {
		l := s.ring[(s.head+i)%s.cap]
		if l.Seq > since {
			lines = append(lines, l)
		}
	}
	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	return lines, cursor
}

func (s *logSinkT) subscribe() (<-chan LogLine, func()) {
	ch := make(chan LogLine, 256)
	s.mu.Lock()
	if s.subs == nil {
		s.subs = make(map[chan LogLine]struct{})
	}
	s.subs[ch] = struct{}{}
	s.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			s.mu.Lock()
			delete(s.subs, ch)
			close(ch)
			s.mu.Unlock()
		})
	}
}

// parseLog extracts a tag and level. The timestamp is capture time.
func parseLog(line string) LogLine {
	msg := line
	if len(msg) >= 20 && msg[4] == '/' && msg[7] == '/' && msg[10] == ' ' {
		msg = strings.TrimSpace(msg[19:])
	}
	tag := ""
	if strings.HasPrefix(msg, "[") {
		if i := strings.IndexByte(msg, ']'); i > 1 {
			tag = msg[1:i]
		}
	}
	return LogLine{TS: time.Now().Format(time.RFC3339), Level: levelOf(msg), Tag: tag, Text: msg}
}

func levelOf(msg string) string {
	low := strings.ToLower(msg)
	for _, k := range []string{"fatal", "panic", "error", "err:", "failed", "dropped", "refused", "✕", "unreachable"} {
		if strings.Contains(low, k) {
			return "error"
		}
	}
	for _, k := range []string{"warn", "disabled", "disable", "skip", "stopped", "⚠", "retry"} {
		if strings.Contains(low, k) {
			return "warn"
		}
	}
	return "info"
}
