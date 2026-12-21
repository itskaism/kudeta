//go:build linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
)

type serveHarness struct {
	t      *testing.T
	inW    *io.PipeWriter
	outR   *bufio.Reader
	doneCh chan error
	cancel context.CancelFunc
}

func startServeHarness(t *testing.T, maxLine int) *serveHarness {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	doneCh := make(chan error, 1)
	go func() {
		err := serve(ctx, inR, outW, maxLine)
		_ = outW.Close()
		doneCh <- err
	}()
	h := &serveHarness{
		t:      t,
		inW:    inW,
		outR:   bufio.NewReaderSize(outR, 64<<10),
		doneCh: doneCh,
		cancel: cancel,
	}
	t.Cleanup(func() {
		_ = inW.Close()
		cancel()
		_ = inR.Close()
		_ = outR.Close()
	})
	return h
}

func (h *serveHarness) sendRaw(line string) response {
	h.t.Helper()
	if _, err := io.WriteString(h.inW, line+"\n"); err != nil {
		h.t.Fatalf("write request: %v", err)
	}
	raw, err := h.outR.ReadBytes('\n')
	if err != nil {
		h.t.Fatalf("read response: %v", err)
	}
	var resp response
	if err := json.Unmarshal(raw, &resp); err != nil {
		h.t.Fatalf("unmarshal response %q: %v", raw, err)
	}
	return resp
}

func (h *serveHarness) call(work, op string, args any) response {
	h.t.Helper()
	input, err := json.Marshal(args)
	if err != nil {
		h.t.Fatal(err)
	}
	reqBytes, err := json.Marshal(request{Op: op, Workdir: work, Input: input})
	if err != nil {
		h.t.Fatal(err)
	}
	return h.sendRaw(string(reqBytes))
}

func TestServeMultiRequestAndCleanEOF(t *testing.T) {
	work := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	h := startServeHarness(t, maxRequestBytes)

	// Write a nested file, read it back, edit it, list, glob, and grep in one session.
	resp := h.call(work, "Write", map[string]any{
		"file_path": filepath.Join(work, "sub", "note.txt"),
		"content":   "alpha line\nbeta target\n",
	})
	if resp.Error {
		t.Fatalf("Write failed: %s", resp.Content)
	}

	resp = h.call(work, "Read", map[string]any{"file_path": filepath.Join(work, "sub", "note.txt")})
	if resp.Error || !strings.Contains(resp.Content, "beta target") {
		t.Fatalf("Read failed: %+v", resp)
	}

	resp = h.call(work, "Edit", map[string]any{
		"file_path":  filepath.Join(work, "sub", "note.txt"),
		"old_string": "beta target",
		"new_string": "gamma target",
	})
	if resp.Error {
		t.Fatalf("Edit failed: %s", resp.Content)
	}

	resp = h.call(work, "MultiEdit", map[string]any{
		"file_path": filepath.Join(work, "sub", "note.txt"),
		"edits": []map[string]string{
			{"old_string": "alpha line", "new_string": "alpha updated"},
			{"old_string": "gamma target", "new_string": "needle token"},
		},
	})
	if resp.Error {
		t.Fatalf("MultiEdit failed: %s", resp.Content)
	}

	resp = h.call(work, "LS", map[string]any{"path": filepath.Join(work, "sub")})
	if resp.Error || !strings.Contains(resp.Content, "note.txt") {
		t.Fatalf("LS failed: %+v", resp)
	}
	// Directory ops must restore CWD so subsequent calls never stay pinned in sub/.
	if curWD, err := os.Getwd(); err != nil || curWD != origWD {
		t.Fatalf("CWD drifted after LS: got %q want %q (err %v)", curWD, origWD, err)
	}

	resp = h.call(work, "Glob", map[string]any{"path": work, "pattern": "**/*.txt"})
	if resp.Error || !strings.Contains(resp.Content, filepath.Join(work, "sub", "note.txt")) {
		t.Fatalf("Glob failed: %+v", resp)
	}

	resp = h.call(work, "Grep", map[string]any{"path": work, "pattern": "needle token"})
	if resp.Error || !strings.Contains(resp.Content, "note.txt") {
		t.Fatalf("Grep failed: %+v", resp)
	}

	// Clean EOF shutdown.
	if err := h.inW.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-h.doneCh; err != nil {
		t.Fatalf("serve returned error on clean EOF: %v", err)
	}
}

func TestServeLargeFileWriteAndRead(t *testing.T) {
	work := t.TempDir()
	h := startServeHarness(t, maxRequestBytes)

	// 2 MiB payload far exceeds bufio.Scanner's default 64 KiB token cap.
	payload := strings.Repeat("0123456789abcdef", 128*1024) + "\nTAIL_MARKER\n"
	target := filepath.Join(work, "large.txt")

	resp := h.call(work, "Write", map[string]any{
		"file_path": target,
		"content":   payload,
	})
	if resp.Error {
		t.Fatalf("large Write failed: %s", resp.Content)
	}

	gotBytes, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotBytes) != payload {
		t.Fatalf("large file mismatch: len=%d want=%d", len(gotBytes), len(payload))
	}

	resp = h.call(work, "Read", map[string]any{"file_path": target, "limit": 5})
	if resp.Error || !strings.Contains(resp.Content, "0123456789abcdef") {
		t.Fatalf("large Read failed: %+v", resp)
	}

	_ = h.inW.Close()
	if err := <-h.doneCh; err != nil {
		t.Fatalf("serve EOF error: %v", err)
	}
}

func TestServeSymlinkEscapeDeniedAndKeepsServing(t *testing.T) {
	work := t.TempDir()
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	insideFile := filepath.Join(work, "ok.txt")
	if err := os.WriteFile(insideFile, []byte("workspace-ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(work, "escape.txt")
	if err := os.Symlink(outsideFile, escapeLink); err != nil {
		t.Fatal(err)
	}

	h := startServeHarness(t, maxRequestBytes)

	denied := h.call(work, "Read", map[string]any{"file_path": escapeLink})
	if !denied.Error || !strings.Contains(denied.Content, "outside workspace") {
		t.Fatalf("symlink escape was not denied: %+v", denied)
	}

	deniedTraversal := h.call(work, "Read", map[string]any{"file_path": filepath.Join(work, "..", filepath.Base(outside), "secret.txt")})
	if !deniedTraversal.Error {
		t.Fatalf("traversal was not denied: %+v", deniedTraversal)
	}

	// Session stays healthy after denials.
	ok := h.call(work, "Read", map[string]any{"file_path": insideFile})
	if ok.Error || !strings.Contains(ok.Content, "workspace-ok") {
		t.Fatalf("valid Read after denial failed: %+v", ok)
	}

	_ = h.inW.Close()
	if err := <-h.doneCh; err != nil {
		t.Fatalf("serve EOF error: %v", err)
	}
}

func TestServeInvalidJSONOversizedAndPanicRecovery(t *testing.T) {
	work := t.TempDir()
	insideFile := filepath.Join(work, "alive.txt")
	if err := os.WriteFile(insideFile, []byte("still-alive"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Install a temporary panicking op to verify per-request panic recovery.
	operations["__PanicTest"] = operation{
		key:  "file_path",
		kind: openRead,
		tool: func() actool.CoreTool { panic("simulated tool panic") },
	}
	t.Cleanup(func() { delete(operations, "__PanicTest") })

	h := startServeHarness(t, 1024)

	badJSON := h.sendRaw(`{not valid json`)
	if !badJSON.Error || !strings.Contains(badJSON.Content, "invalid file helper request") {
		t.Fatalf("expected invalid JSON error, got %+v", badJSON)
	}

	oversized := h.sendRaw(`{"op":"Read","workdir":"` + work + `","input":{"file_path":"` + strings.Repeat("a", 2048) + `"}}`)
	if !oversized.Error || !strings.Contains(oversized.Content, "exceeds") {
		t.Fatalf("expected oversized error, got %+v", oversized)
	}

	panicked := h.call(work, "__PanicTest", map[string]any{"file_path": insideFile})
	if !panicked.Error || !strings.Contains(panicked.Content, "panic") {
		t.Fatalf("expected panic recovery error, got %+v", panicked)
	}

	// Subsequent valid request still succeeds on the same stream.
	ok := h.call(work, "Read", map[string]any{"file_path": insideFile})
	if ok.Error || !strings.Contains(ok.Content, "still-alive") {
		t.Fatalf("serve did not recover after errors/panic: %+v", ok)
	}

	_ = h.inW.Close()
	if err := <-h.doneCh; err != nil {
		t.Fatalf("serve EOF error: %v", err)
	}
}
