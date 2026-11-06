// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
)

func TestBroadcasterScopesTasks(t *testing.T) {
	b := NewBroadcaster()
	a, unsubA := b.Subscribe("task-a")
	defer unsubA()
	c, unsubC := b.Subscribe("task-c")
	defer unsubC()

	b.Publish("task-a", db.Activity{ID: 1})
	b.Publish("task-c", db.Activity{ID: 2})
	b.Publish("task-other", db.Activity{ID: 3})

	select {
	case got := <-a:
		if got.ID != 1 {
			t.Fatalf("task-a seq = %d", got.ID)
		}
	case <-time.After(time.Second):
		t.Fatal("task-a subscriber got nothing")
	}
	select {
	case got := <-c:
		if got.ID != 2 {
			t.Fatalf("task-c seq = %d", got.ID)
		}
	case <-time.After(time.Second):
		t.Fatal("task-c subscriber got nothing")
	}
}

func TestBroadcasterUnsubscribeClosesOnce(t *testing.T) {
	b := NewBroadcaster()
	ch, unsub := b.Subscribe("task")
	unsub()
	unsub()
	if _, ok := <-ch; ok {
		t.Fatal("channel should be closed")
	}
	b.Publish("task", db.Activity{ID: 9}) // no subscribers, must not panic
}

func TestBroadcasterDropsWhenFull(t *testing.T) {
	b := NewBroadcaster()
	ch, unsub := b.Subscribe("task")
	defer unsub()
	for i := 0; i < 300; i++ {
		b.Publish("task", db.Activity{ID: int64(i)})
	}
	if n := len(ch); n != 256 {
		t.Fatalf("buffered = %d, want 256", n)
	}
}

func newTestSink() *logSinkT {
	return &logSinkT{cap: 5, subs: map[chan LogLine]struct{}{}, out: io.Discard}
}

func TestLogSinkCapturesAndPages(t *testing.T) {
	s := newTestSink()
	for _, line := range []string{"2026/11/01 10:00:00 [pg] ready\n", "\n", "  \n", "[notify] failed to send\n"} {
		if n, err := s.Write([]byte(line)); err != nil || n != len(line) {
			t.Fatalf("Write(%q) = %d, %v", line, n, err)
		}
	}
	lines, cursor := s.recent(0, 0)
	if len(lines) != 2 || cursor != 2 {
		t.Fatalf("recent = %d lines, cursor %d", len(lines), cursor)
	}
	if lines[0].Tag != "pg" || lines[0].Level != "info" {
		t.Fatalf("first line = %+v", lines[0])
	}
	if lines[1].Tag != "notify" || lines[1].Level != "error" {
		t.Fatalf("second line = %+v", lines[1])
	}
	if ts, err := time.Parse(time.RFC3339, lines[1].TS); err != nil || ts.IsZero() {
		t.Fatalf("timestamp = %q", lines[1].TS)
	}

	only, _ := s.recent(1, 1)
	if len(only) != 1 || only[0].Seq != 2 {
		t.Fatalf("since/limit page = %+v", only)
	}
	_, cursor = s.recent(2, 10)
	if cursor != 2 {
		t.Fatalf("cursor = %d", cursor)
	}
}

func TestLogSinkRingTrims(t *testing.T) {
	s := newTestSink()
	for i := 0; i < 8; i++ {
		s.add(LogLine{Text: strings.Repeat("x", i+1)})
	}
	lines, _ := s.recent(0, 100)
	if len(lines) != 5 {
		t.Fatalf("ring kept %d, want cap 5", len(lines))
	}
	if lines[0].Seq != 4 || lines[4].Seq != 8 {
		t.Fatalf("kept seqs %d..%d", lines[0].Seq, lines[4].Seq)
	}
}

func TestLogSinkSubscribers(t *testing.T) {
	s := newTestSink()
	ch, unsub := s.subscribe()
	unsub()
	unsub()
	if _, ok := <-ch; ok {
		t.Fatal("channel should be closed")
	}

	ch, unsub = s.subscribe()
	defer unsub()
	s.add(parseLog("warn: retry later"))
	select {
	case got := <-ch:
		if got.Level != "warn" {
			t.Fatalf("level = %q", got.Level)
		}
	case <-time.After(time.Second):
		t.Fatal("subscriber got nothing")
	}
}

func TestLevelOf(t *testing.T) {
	cases := map[string]string{
		"panic: boom":        "error",
		"dropped connection": "error",
		"warn: slow":         "warn",
		"skipped entry":      "warn",
		"all good":           "info",
		"⚠ check this":       "warn",
		"request refused":    "error",
	}
	for msg, want := range cases {
		if got := levelOf(msg); got != want {
			t.Errorf("levelOf(%q) = %q, want %q", msg, got, want)
		}
	}
}
