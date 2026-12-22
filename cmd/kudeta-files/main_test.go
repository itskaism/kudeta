//go:build linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Autumn-27/norma/permission"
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

func TestHandleRequestAndServeCancelInFlightTool(t *testing.T) {
	work := t.TempDir()
	target := filepath.Join(work, "target.txt")
	if err := os.WriteFile(target, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{}, 2)
	canceled := make(chan struct{}, 2)
	operations["__CancelTest"] = operation{
		key:  "file_path",
		kind: openRead,
		tool: func() actool.CoreTool {
			return actool.Build(actool.Spec{
				Name:        "__CancelTest",
				Description: "blocks until ctx is canceled",
				Schema:      map[string]any{"type": "object"},
				Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
					return permission.Allowed()
				},
				Run: func(ctx context.Context, _ json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
					started <- struct{}{}
					<-ctx.Done()
					canceled <- struct{}{}
					return actool.Result{}, ctx.Err()
				},
			})
		},
	}
	t.Cleanup(func() { delete(operations, "__CancelTest") })

	// 1. Direct handleRequest propagates context cancellation into op.tool().Call.
	ctx, cancel := context.WithCancel(context.Background())
	input, _ := json.Marshal(map[string]any{"file_path": target})
	rawReq, _ := json.Marshal(request{Op: "__CancelTest", Workdir: work, Input: input})
	respCh := make(chan response, 1)
	go func() {
		respCh <- handleRequest(ctx, rawReq)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight tool did not start")
	}
	cancel()
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight tool did not observe context cancellation")
	}
	select {
	case resp := <-respCh:
		if !resp.Error || !strings.Contains(resp.Content, "canceled") {
			t.Fatalf("expected cancellation error response, got %+v", resp)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handleRequest did not return after cancellation")
	}

	// 2. serve() propagates cancellation into an in-flight tool and exits cleanly.
	h := startServeHarness(t, maxRequestBytes)
	if _, err := io.WriteString(h.inW, string(rawReq)+"\n"); err != nil {
		t.Fatalf("write request: %v", err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("serve in-flight tool did not start")
	}
	h.cancel()
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("serve in-flight tool did not observe cancellation")
	}
	select {
	case err := <-h.doneCh:
		if err != nil {
			t.Fatalf("serve returned unexpected error on cancel: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("serve did not exit promptly after context cancel")
	}
}

func TestServeBinaryExitsCleanlyOnSIGTERM(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "kudeta-files")
	build := exec.Command("go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build kudeta-files: %v: %s", err, out)
	}
	cmd := exec.Command(bin, "--serve")
	stdinW, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdinW.Close()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Give the process a brief moment to install signal handlers, then send SIGTERM.
	time.Sleep(100 * time.Millisecond)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("kudeta-files --serve exited with error on SIGTERM: %v", err)
		}
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("kudeta-files --serve did not exit promptly on SIGTERM")
	}
}

func TestOpenCreateCancelAndFailureCleanup(t *testing.T) {
	work := t.TempDir()

	t.Run("canceling openCreate before writing bytes unlinks newly created empty file", func(t *testing.T) {
		started := make(chan struct{}, 1)
		operations["__CancelWriteTest"] = operation{
			key:  "file_path",
			kind: openCreate,
			tool: func() actool.CoreTool {
				return actool.Build(actool.Spec{
					Name:        "__CancelWriteTest",
					Description: "blocks without writing until ctx cancels",
					Schema:      map[string]any{"type": "object"},
					Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
						return permission.Allowed()
					},
					Run: func(ctx context.Context, _ json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
						started <- struct{}{}
						<-ctx.Done()
						return actool.Result{}, ctx.Err()
					},
				})
			},
		}
		t.Cleanup(func() { delete(operations, "__CancelWriteTest") })

		target := filepath.Join(work, "nested", "canceled.txt")
		ctx, cancel := context.WithCancel(context.Background())
		input, _ := json.Marshal(map[string]any{"file_path": target})
		rawReq, _ := json.Marshal(request{Op: "__CancelWriteTest", Workdir: work, Input: input})

		respCh := make(chan response, 1)
		go func() {
			respCh <- handleRequest(ctx, rawReq)
		}()
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("in-flight openCreate tool did not start")
		}
		// File exists while tool is in-flight; canceling before any bytes are written must unlink it.
		if _, err := os.Stat(target); err != nil {
			t.Fatalf("expected newly created file to exist while in-flight: %v", err)
		}
		cancel()
		resp := <-respCh
		if !resp.Error {
			t.Fatalf("expected error on cancel, got %+v", resp)
		}
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Fatalf("newly created empty file was not cleaned up after cancel: err=%v", err)
		}
	})

	t.Run("failed tool before writing bytes unlinks new file but preserves preexisting empty file", func(t *testing.T) {
		operations["__FailWriteTest"] = operation{
			key:  "file_path",
			kind: openCreate,
			tool: func() actool.CoreTool {
				return actool.Build(actool.Spec{
					Name:        "__FailWriteTest",
					Description: "returns an error without writing",
					Schema:      map[string]any{"type": "object"},
					Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
						return permission.Allowed()
					},
					Run: func(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
						return actool.Errorf("simulated write validation failure"), nil
					},
				})
			},
		}
		t.Cleanup(func() { delete(operations, "__FailWriteTest") })

		// 1. Brand-new file must be unlinked when tool returns IsError with 0 bytes written.
		newTarget := filepath.Join(work, "failed-new.txt")
		inNew, _ := json.Marshal(map[string]any{"file_path": newTarget})
		rawNew, _ := json.Marshal(request{Op: "__FailWriteTest", Workdir: work, Input: inNew})
		resp := handleRequest(context.Background(), rawNew)
		if !resp.Error {
			t.Fatalf("expected tool error, got %+v", resp)
		}
		if _, err := os.Stat(newTarget); !os.IsNotExist(err) {
			t.Fatalf("newly created empty file remained after failed tool: err=%v", err)
		}

		// 2. Pre-existing empty file must NOT be unlinked when tool fails.
		existingTarget := filepath.Join(work, "existing-empty.txt")
		if err := os.WriteFile(existingTarget, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		inExist, _ := json.Marshal(map[string]any{"file_path": existingTarget})
		rawExist, _ := json.Marshal(request{Op: "__FailWriteTest", Workdir: work, Input: inExist})
		resp = handleRequest(context.Background(), rawExist)
		if !resp.Error {
			t.Fatalf("expected tool error, got %+v", resp)
		}
		if _, err := os.Stat(existingTarget); err != nil {
			t.Fatalf("pre-existing empty file was unexpectedly removed: %v", err)
		}
	})

	t.Run("successful empty write keeps 0-byte file", func(t *testing.T) {
		target := filepath.Join(work, "intentional-empty.txt")
		in, _ := json.Marshal(map[string]any{"file_path": target, "content": ""})
		raw, _ := json.Marshal(request{Op: "Write", Workdir: work, Input: in})
		resp := handleRequest(context.Background(), raw)
		if resp.Error {
			t.Fatalf("empty Write failed: %+v", resp)
		}
		info, err := os.Stat(target)
		if err != nil {
			t.Fatalf("intentional empty file missing: %v", err)
		}
		if info.Size() != 0 {
			t.Fatalf("intentional empty file size = %d, want 0", info.Size())
		}
	})

	t.Run("pre-canceled context does not touch filesystem", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		target := filepath.Join(work, "never-created", "file.txt")
		in, _ := json.Marshal(map[string]any{"file_path": target, "content": "x"})
		raw, _ := json.Marshal(request{Op: "Write", Workdir: work, Input: in})
		resp := handleRequest(ctx, raw)
		if !resp.Error {
			t.Fatalf("expected cancel error, got %+v", resp)
		}
		if _, err := os.Stat(filepath.Dir(target)); !os.IsNotExist(err) {
			t.Fatalf("parent dir created despite pre-canceled ctx: err=%v", err)
		}
	})
}

func TestOpenCreateInRootRejectsSymlinkParentEscape(t *testing.T) {
	work := t.TempDir()
	outside := t.TempDir()

	escapeDir := filepath.Join(work, "escape-dir")
	if err := os.Symlink(outside, escapeDir); err != nil {
		t.Fatal(err)
	}

	// Directly invoke openCreateInRoot (simulating a TOCTOU symlink swap after
	// ResolveWorkspacePath) and verify os.Root prevents directory creation and
	// file creation outside the workspace root.
	f, cleanup, err := openCreateInRoot(work, filepath.Join("escape-dir", "nested", "pwn.txt"))
	if err == nil {
		if cleanup != nil {
			cleanup(false)
		}
		_ = f.Close()
		t.Fatal("openCreateInRoot allowed symlink escape outside workspace")
	}
	if _, statErr := os.Stat(filepath.Join(outside, "nested")); !os.IsNotExist(statErr) {
		t.Fatalf("nested directory was created outside workspace: err=%v", statErr)
	}
}
