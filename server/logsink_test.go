// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLogSinkConcurrentAddAndUnsubscribe(t *testing.T) {
	s := &logSinkT{cap: 64, subs: make(map[chan LogLine]struct{}), out: io.Discard}

	var wg sync.WaitGroup
	stop := make(chan struct{})

	// Hammer add() concurrently while subscribers rapidly subscribe and unsubscribe.
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				s.add(LogLine{Level: "info", Tag: "race", Text: fmt.Sprintf("w%d-%d", id, i)})
			}
		}(w)
	}

	for r := 0; r < 8; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 400; i++ {
				ch, unsub := s.subscribe()
				select {
				case <-ch:
				default:
				}
				unsub()
			}
		}()
	}

	// Wait for subscriber churn to complete, then stop writers.
	doneSubs := make(chan struct{})
	go func() {
		// Let writers run alongside subscribers for a brief burst.
		time.Sleep(50 * time.Millisecond)
		close(stop)
		close(doneSubs)
	}()
	<-doneSubs
	wg.Wait()

	lines, cursor := s.recent(0, 100)
	if cursor == 0 || len(lines) == 0 || len(lines) > s.cap {
		t.Fatalf("unexpected ring state: len=%d cursor=%d cap=%d", len(lines), cursor, s.cap)
	}
	for i := 1; i < len(lines); i++ {
		if lines[i].Seq != lines[i-1].Seq+1 {
			t.Fatalf("ring sequences out of order at %d: %d -> %d", i, lines[i-1].Seq, lines[i].Seq)
		}
	}
}

func TestLogSinkCircularBufferOrderingAndFixedBacking(t *testing.T) {
	s := &logSinkT{cap: 5, subs: make(map[chan LogLine]struct{}), out: io.Discard}

	for i := 1; i <= 12; i++ {
		s.add(LogLine{Text: fmt.Sprintf("line-%d", i)})
	}

	if cap(s.ring) != 5 || len(s.ring) != 5 {
		t.Fatalf("expected fixed ring backing len=5 cap=5, got len=%d cap=%d", len(s.ring), cap(s.ring))
	}

	lines, cursor := s.recent(0, 100)
	if cursor != 12 {
		t.Fatalf("cursor=%d, want 12", cursor)
	}
	if len(lines) != 5 {
		t.Fatalf("len(lines)=%d, want 5", len(lines))
	}
	for i, wantSeq := range []int64{8, 9, 10, 11, 12} {
		if lines[i].Seq != wantSeq || lines[i].Text != fmt.Sprintf("line-%d", wantSeq) {
			t.Fatalf("lines[%d]=%+v, want seq=%d", i, lines[i], wantSeq)
		}
	}

	paged, _ := s.recent(9, 2)
	if len(paged) != 2 || paged[0].Seq != 11 || paged[1].Seq != 12 {
		t.Fatalf("paged=%+v, want seqs [11, 12]", paged)
	}
}

func TestLogSinkBatchWriterFlushesOnSizeTickerAndClose(t *testing.T) {
	s := &logSinkT{
		cap:           200,
		subs:          make(map[chan LogLine]struct{}),
		out:           io.Discard,
		batchSize:     50,
		flushInterval: 40 * time.Millisecond,
	}

	var (
		mu         sync.Mutex
		batchSizes []int
		nextID     atomic.Int64
	)
	s.startBatchWriter(context.Background(), func(_ context.Context, batch []dbWriteReq) ([]int64, error) {
		mu.Lock()
		batchSizes = append(batchSizes, len(batch))
		mu.Unlock()
		ids := make([]int64, len(batch))
		for i := range batch {
			ids[i] = nextID.Add(1)
		}
		return ids, nil
	})

	// 55 lines should trigger one full batch of 50 plus a tail flushed on Close.
	for i := 1; i <= 55; i++ {
		s.add(LogLine{Level: "info", Tag: "batch", Text: fmt.Sprintf("msg-%d", i)})
	}
	s.Close()

	mu.Lock()
	total := 0
	for _, n := range batchSizes {
		total += n
	}
	batches := len(batchSizes)
	mu.Unlock()

	if total != 55 {
		t.Fatalf("flushed total=%d, want 55 (batches=%v)", total, batchSizes)
	}
	if batches > 5 {
		t.Fatalf("expected batched writes, got %d separate flushes (%v)", batches, batchSizes)
	}

	lines, _ := s.recent(0, 100)
	if len(lines) != 55 {
		t.Fatalf("recent len=%d, want 55", len(lines))
	}
	for _, l := range lines {
		if l.DBID != l.Seq {
			t.Fatalf("line seq=%d got DBID=%d, want %d", l.Seq, l.DBID, l.Seq)
		}
	}
}
