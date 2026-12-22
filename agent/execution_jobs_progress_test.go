// SPDX-License-Identifier: AGPL-3.0-or-later
package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/db"
)

func TestBoundedJobOutputProgressThrottlingAndLockSafety(t *testing.T) {
	outPath := filepath.Join(t.TempDir(), "job.log")
	f, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var (
		clockMu sync.Mutex
		now     = time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	)
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	var (
		emittedMu sync.Mutex
		emitted   []jobProgressPayload
		writer    *boundedJobOutput
	)
	_, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)

	writer = newBoundedJobOutput(f, sha256.New(), cancel, "tool_use_42", func(info actool.ProgressInfo) {
		// Emit must never run while writer.mu is held.
		if !writer.mu.TryLock() {
			t.Errorf("tc.Emit invoked while boundedJobOutput.mu was locked")
		} else {
			writer.mu.Unlock()
		}
		var payload jobProgressPayload
		if err := json.Unmarshal([]byte(info.Message), &payload); err != nil {
			t.Errorf("invalid progress JSON %q: %v", info.Message, err)
			return
		}
		emittedMu.Lock()
		emitted = append(emitted, payload)
		emittedMu.Unlock()
	})
	writer.nowFn = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	// First write emits immediately.
	if _, err := writer.Write([]byte("line-1\n")); err != nil {
		t.Fatal(err)
	}
	// Writes within 300ms are throttled.
	advance(50 * time.Millisecond)
	if _, err := writer.Write([]byte("line-2\n")); err != nil {
		t.Fatal(err)
	}
	advance(200 * time.Millisecond)
	if _, err := writer.Write([]byte("line-3\n")); err != nil {
		t.Fatal(err)
	}

	emittedMu.Lock()
	if len(emitted) != 1 {
		t.Fatalf("emitted after 250ms = %d, want 1", len(emitted))
	}
	emittedMu.Unlock()

	// Advancing past 300ms allows the next emit.
	advance(50 * time.Millisecond)
	if _, err := writer.Write([]byte("line-4\n")); err != nil {
		t.Fatal(err)
	}

	// A write within the next 300ms stays buffered until flushProgress.
	advance(100 * time.Millisecond)
	if _, err := writer.Write([]byte("line-5\n")); err != nil {
		t.Fatal(err)
	}

	emittedMu.Lock()
	if len(emitted) != 2 {
		t.Fatalf("emitted before flush = %d, want 2", len(emitted))
	}
	emittedMu.Unlock()

	// Final flush emits remaining buffered bytes, then a second flush is a no-op.
	writer.flushProgress()
	writer.flushProgress()

	emittedMu.Lock()
	defer emittedMu.Unlock()
	if len(emitted) != 3 {
		t.Fatalf("emitted total = %d, want 3: %+v", len(emitted), emitted)
	}
	if emitted[0].KudetaProgress != 1 || emitted[0].ToolUseID != "tool_use_42" || emitted[0].Bytes != 7 || emitted[0].Tail != "line-1\n" {
		t.Fatalf("first emit = %+v", emitted[0])
	}
	if emitted[1].Bytes != 28 || emitted[1].Tail != "line-1\nline-2\nline-3\nline-4\n" {
		t.Fatalf("second emit = %+v", emitted[1])
	}
	if emitted[2].Bytes != 35 || emitted[2].Tail != "line-1\nline-2\nline-3\nline-4\nline-5\n" {
		t.Fatalf("final flush emit = %+v", emitted[2])
	}
}

func TestBoundedJobOutputUTF8BoundariesAndSecretScrubbing(t *testing.T) {
	outPath := filepath.Join(t.TempDir(), "utf8.log")
	f, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	now := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
	var emitted []jobProgressPayload
	_, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)

	writer := newBoundedJobOutput(f, sha256.New(), cancel, "tool_utf8", func(info actool.ProgressInfo) {
		var payload jobProgressPayload
		if err := json.Unmarshal([]byte(info.Message), &payload); err != nil {
			t.Errorf("unmarshal progress: %v", err)
			return
		}
		emitted = append(emitted, payload)
	})
	writer.nowFn = func() time.Time { return now }

	// Write more than 4096 bytes of 3-byte UTF-8 runes so rolling truncation slices
	// mid-rune at the start of the buffer, plus split a 4-byte rune across writes.
	prefix := strings.Repeat("中", 1500) // 4500 bytes (> 4096)
	fourByte := []byte("😀")
	chunk1 := append([]byte(prefix), fourByte[:2]...)
	if _, err := writer.Write(chunk1); err != nil {
		t.Fatal(err)
	}
	if len(emitted) != 1 {
		t.Fatalf("expected 1 emit after chunk1, got %d", len(emitted))
	}
	if !utf8.ValidString(emitted[0].Tail) {
		t.Fatalf("first tail is not valid UTF-8")
	}
	if len(emitted[0].Tail) > progressTailMaxBytes {
		t.Fatalf("tail length = %d, exceeds %d", len(emitted[0].Tail), progressTailMaxBytes)
	}
	if strings.ContainsRune(emitted[0].Tail, utf8.RuneError) {
		t.Fatalf("tail contains replacement rune after boundary trim")
	}

	// Complete the 4-byte rune and include constructed secrets that must be scrubbed.
	authSecret := "demo_" + "bearer_" + "value_123"
	urlSecret := "demo_" + "pass_" + "value_456"
	envSecret := "demo_" + "key_" + "value_789"
	secretLines := "\nAuthorization: " + "Bearer " + authSecret +
		"\nhttps://operator:" + urlSecret + "@target.invalid/app" +
		"\nSERVICE_API" + "_KEY=" + envSecret + "\n"
	chunk2 := append(fourByte[2:], []byte(secretLines)...)
	now = now.Add(time.Second)
	if _, err := writer.Write(chunk2); err != nil {
		t.Fatal(err)
	}

	if len(emitted) != 2 {
		t.Fatalf("expected 2 emits, got %d", len(emitted))
	}
	tail := emitted[1].Tail
	if !utf8.ValidString(tail) {
		t.Fatalf("second tail is not valid UTF-8")
	}
	if !strings.Contains(tail, "😀") {
		t.Fatalf("expected completed 4-byte rune in tail")
	}
	for _, leaked := range []string{authSecret, urlSecret, envSecret} {
		if strings.Contains(tail, leaked) {
			t.Fatalf("secret %q leaked into progress tail: %q", leaked, tail)
		}
	}
	if strings.Count(tail, "[REDACTED]") < 3 {
		t.Fatalf("expected 3 redacted markers in tail, got %q", tail)
	}
}

func TestCaptureRunSessionDecodesProgressEnvelopeAndFallback(t *testing.T) {
	probeTool := actool.Build(actool.Spec{
		Name:        "ProgressProbe",
		Description: "emits structured and fallback progress events",
		Schema:      map[string]any{"type": "object", "properties": map[string]any{}},
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: func(_ context.Context, _ json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
			if tc != nil && tc.Emit != nil {
				encoded, _ := json.Marshal(jobProgressPayload{
					KudetaProgress: 1,
					ToolUseID:      tc.ToolUseID,
					Bytes:          42,
					Tail:           "scanning port 80\nport 443 open",
				})
				tc.Emit(actool.ProgressInfo{Message: string(encoded)})
				tc.Emit(actool.ProgressInfo{Message: "plain fallback line\nsecond line"})
			}
			return actool.Text("done"), nil
		},
	})

	turn := 0
	provider := captureUsageProvider{stream: func(_ context.Context, yield func(llm.StreamEvent, error) bool) {
		turn++
		if turn == 1 {
			if !yield(llm.StreamEvent{Type: llm.SEToolUseStart, ToolID: "call_prog_1", ToolName: "ProgressProbe"}, nil) {
				return
			}
			if !yield(llm.StreamEvent{Type: llm.SEToolInputJSON, Text: `{}`}, nil) {
				return
			}
			if !yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: "tool_use"}, nil) {
				return
			}
			yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
			return
		}
		if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "all finished"}, nil) {
			return
		}
		if !yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: "end_turn"}, nil) {
			return
		}
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}}

	s := agentcore.NewSession(agentcore.Options{
		Provider:       provider,
		Tools:          []actool.CoreTool{probeTool},
		PermissionMode: permission.ModeBypass,
		WorkingDir:     t.TempDir(),
		MaxTurns:       3,
	})
	defer s.Close()

	var seen []db.Activity
	finalText, _, err := captureRunSession(context.Background(), s, "run probe", func(a db.Activity) {
		seen = append(seen, a)
	})
	if err != nil {
		t.Fatalf("captureRunSession error: %v", err)
	}
	if finalText != "all finished" {
		t.Fatalf("finalText = %q, want %q", finalText, "all finished")
	}

	var progress []db.Activity
	for _, a := range seen {
		if a.Kind == "progress" {
			progress = append(progress, a)
		}
	}
	if len(progress) != 2 {
		t.Fatalf("progress events = %d, want 2; all=%+v", len(progress), seen)
	}

	if progress[0].Tool != "ProgressProbe" || progress[0].ToolUseID != "call_prog_1" ||
		progress[0].Summary != "scanning port 80" || progress[0].Detail != "scanning port 80\nport 443 open" {
		t.Fatalf("progress[0] = %+v", progress[0])
	}
	if progress[1].Tool != "ProgressProbe" || progress[1].ToolUseID != "call_prog_1" ||
		progress[1].Summary != "plain fallback line" || progress[1].Detail != "plain fallback line\nsecond line" {
		t.Fatalf("progress[1] = %+v", progress[1])
	}
}
