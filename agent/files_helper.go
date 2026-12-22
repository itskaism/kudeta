// SPDX-License-Identifier: AGPL-3.0-or-later
// Client for the executor file helper.
//
// The workspace guard validates a path in the control-plane process, then the
// actual read/write runs in /usr/local/bin/kudeta-files inside a private
// bubblewrap mount namespace, spawned through the trusted executor shell in
// offline mode. The helper repeats containment with openat2(RESOLVE_BENEATH)
// and hands the tools /proc/self/fd descriptors, so a background shell swapping
// an intermediate symlink cannot race control-plane I/O outside the workspace.
//
// Inside an active run (executionState present on context), one offline
// kudeta-files --serve daemon is kept alive per canonical workspace root so
// consecutive file calls avoid repeated bwrap startup overhead. Standalone
// callers without an executionState fall back to one-shot invocation.
package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/workspacepath"
)

const (
	defaultFilesHelper   = "/usr/local/bin/kudeta-files"
	defaultExecShell     = "/usr/local/opsec/bin/bash"
	maxHelperResponse    = 16 << 20
	maxDaemonStderrBytes = 64 << 10
	daemonShutdownWait   = 2 * time.Second
)

type filesRequest struct {
	Op        string          `json:"op"`
	Workdir   string          `json:"workdir"`
	Input     json.RawMessage `json:"input"`
	MaxOutput int             `json:"max_output"`
	OutputDir string          `json:"output_dir"`
}

type filesResponse struct {
	Content *string `json:"content"`
	Error   *bool   `json:"is_error"`
}

func filesHelperPath() string {
	if p := strings.TrimSpace(os.Getenv("KUDETA_FILES_HELPER")); p != "" {
		return p
	}
	return defaultFilesHelper
}

func executionShellPath() string {
	if p := strings.TrimSpace(os.Getenv("KUDETA_EXECUTOR_SHELL")); p != "" {
		return p
	}
	return defaultExecShell
}

// callFilesHelper runs one allowlisted operation. Both executables are required;
// there is no in-process fallback.
func callFilesHelper(ctx context.Context, op string, input json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
	if tc == nil || strings.TrimSpace(tc.WorkingDir) == "" {
		return actool.Errorf("workspace fence: no working directory"), nil
	}
	work, _, err := workspacepath.ResolveWorkspacePath(tc.WorkingDir, tc.WorkingDir)
	if err != nil {
		return actool.Errorf(fmt.Sprintf("workspace fence: working directory %s is unavailable: %v", tc.WorkingDir, err)), nil
	}
	helper := filesHelperPath()
	if abs, err := filepath.Abs(helper); err == nil {
		helper = abs
	}
	if resolved, err := filepath.EvalSymlinks(helper); err == nil {
		helper = resolved
	}
	if info, err := os.Stat(helper); err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		return actool.Errorf(fmt.Sprintf("workspace fence: file helper %s is unavailable", helper)), nil
	}
	shell := executionShellPath()
	if info, err := os.Stat(shell); err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		return actool.Errorf(fmt.Sprintf("workspace fence: executor shell %s is unavailable", shell)), nil
	}

	req := filesRequest{Op: op, Workdir: work, Input: input}
	if tc.MaxOutputChars > 0 {
		req.MaxOutput = tc.MaxOutputChars
	}
	if tc.OutputDir != "" {
		req.OutputDir = absoluteFrom(work, tc.OutputDir)
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return actool.Result{}, err
	}

	if run := lifecycleFrom(ctx); run != nil && run.execution != nil {
		daemon, err := run.execution.filesDaemon(work, helper, shell, tc.Env)
		if err != nil {
			return actool.Errorf(fmt.Sprintf("workspace fence: %v", err)), nil
		}
		return daemon.call(ctx, op, payload)
	}
	return callFilesHelperOneShot(ctx, work, helper, shell, tc.Env, payload)
}

func callFilesHelperOneShot(ctx context.Context, work, helper, shell string, env []string, payload []byte) (actool.Result, error) {
	cmd := exec.CommandContext(ctx, shell, "-c", `exec "$1"`, "kudeta-files", helper)
	cmd.Dir = work
	cmd.Env = helperCommandEnv(helper, env)
	cmd.Stdin = bytes.NewReader(payload)
	var stdout cappedBuffer
	stdout.max = maxHelperResponse
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	var resp filesResponse
	if decErr := json.Unmarshal(stdout.Bytes(), &resp); decErr != nil || resp.Content == nil || resp.Error == nil {
		detail := strings.TrimSpace(stderr.String())
		if runErr != nil {
			return actool.Errorf(fmt.Sprintf("workspace fence: file helper failed: %v: %s", runErr, detail)), nil
		}
		return actool.Errorf(fmt.Sprintf("workspace fence: file helper returned invalid output: %v: %s", decErr, detail)), nil
	}
	if runErr != nil {
		return actool.Errorf(fmt.Sprintf("workspace fence: file helper failed: %v: %s", runErr, strings.TrimSpace(stderr.String()))), nil
	}
	out := actool.Text(*resp.Content)
	out.IsError = *resp.Error
	return out, nil
}

func helperCommandEnv(helper string, extra []string) []string {
	env := make([]string, 0, len(os.Environ())+len(extra)+3)
	env = append(env, os.Environ()...)
	env = append(env, extra...)
	env = append(env,
		"KUDETA_EXECUTOR_OFFLINE=1",
		"KUDETA_FILES_HELPER="+helper,
		"KUDETA_FILES_HELPER_REQUIRED=1",
	)
	return env
}

// filesDaemon serializes requests over one persistent offline kudeta-files --serve
// process per workspace root inside an executionState.
type filesDaemon struct {
	work   string
	helper string
	shell  string
	env    []string

	mu     sync.Mutex
	closed bool
	proc   *filesDaemonProc
}

type filesDaemonProc struct {
	cmd        *exec.Cmd
	stdinW     *os.File
	stdoutR    *os.File
	stdout     *bufio.Reader
	stderr     *lockedCappedBuffer
	done       chan struct{}
	closeStdin sync.Once
	closeOut   sync.Once

	waitMu  sync.Mutex
	waitErr error
}

func newFilesDaemon(work, helper, shell string, env []string) *filesDaemon {
	return &filesDaemon{
		work:   work,
		helper: helper,
		shell:  shell,
		env:    append([]string(nil), env...),
	}
}

func (d *filesDaemon) pid() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.proc == nil || d.proc.cmd == nil || d.proc.cmd.Process == nil {
		return 0
	}
	return d.proc.cmd.Process.Pid
}

func (d *filesDaemon) close() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	p := d.proc
	d.proc = nil
	d.mu.Unlock()
	if p != nil {
		p.stop(true)
	}
}

func (d *filesDaemon) startLocked() (*filesDaemonProc, error) {
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		return nil, err
	}

	cmd := exec.Command(d.shell, "-c", `exec "$1" --serve`, "kudeta-files", d.helper)
	cmd.Dir = d.work
	cmd.Env = helperCommandEnv(d.helper, d.env)
	configureDaemonProcess(cmd)
	cmd.Stdin = stdinR
	cmd.Stdout = stdoutW
	stderr := &lockedCappedBuffer{max: maxDaemonStderrBytes}
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return nil, err
	}
	// Close child-side pipe ends in the parent so EOF propagates as soon as the
	// child exits, and keep stdoutR outside cmd.Wait to stay race-free.
	_ = stdinR.Close()
	_ = stdoutW.Close()

	p := &filesDaemonProc{
		cmd:     cmd,
		stdinW:  stdinW,
		stdoutR: stdoutR,
		stdout:  bufio.NewReaderSize(stdoutR, 64<<10),
		stderr:  stderr,
		done:    make(chan struct{}),
	}
	go func() {
		waitErr := cmd.Wait()
		p.waitMu.Lock()
		p.waitErr = waitErr
		p.waitMu.Unlock()
		close(p.done)
	}()
	return p, nil
}

// isIdempotentFilesOp reports whether op is a read-only file helper operation
// safe to auto-retry once if a reused daemon fails mid-request. Mutating
// operations (write, edit, multi_edit) must never be retried after dispatch.
func isIdempotentFilesOp(op string) bool {
	switch strings.ToLower(strings.TrimSpace(op)) {
	case "read", "ls", "glob", "grep":
		return true
	default:
		return false
	}
}

func (d *filesDaemon) call(ctx context.Context, op string, payload []byte) (actool.Result, error) {
	if err := ctx.Err(); err != nil {
		return actool.Errorf(fmt.Sprintf("workspace fence: file helper cancelled: %v", err)), nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return actool.Errorf("workspace fence: execution session is closed"), nil
	}
	if err := ctx.Err(); err != nil {
		return actool.Errorf(fmt.Sprintf("workspace fence: file helper cancelled: %v", err)), nil
	}

	retryable := isIdempotentFilesOp(op)
	for attempt := 0; attempt < 2; attempt++ {
		reused := false
		if d.proc != nil {
			select {
			case <-d.proc.done:
				d.proc.stop(false)
				d.proc = nil
			default:
				reused = true
			}
		}
		if d.proc == nil {
			p, err := d.startLocked()
			if err != nil {
				return actool.Errorf(fmt.Sprintf("workspace fence: file helper failed: %v", err)), nil
			}
			d.proc = p
		}

		p := d.proc
		line, tooLarge, err := p.roundTrip(ctx, payload)
		if ctx.Err() != nil {
			// roundTrip already killed and cleaned up the hung daemon.
			d.proc = nil
			return actool.Errorf(fmt.Sprintf("workspace fence: file helper cancelled: %v", ctx.Err())), nil
		}
		if err != nil {
			d.proc = nil
			p.stop(false)
			if reused && retryable && attempt == 0 {
				continue
			}
			detail := strings.TrimSpace(p.stderr.String())
			if waitErr := p.waitError(); waitErr != nil {
				return actool.Errorf(fmt.Sprintf("workspace fence: file helper failed: %v: %s", waitErr, detail)), nil
			}
			return actool.Errorf(fmt.Sprintf("workspace fence: file helper failed: %v: %s", err, detail)), nil
		}
		if tooLarge {
			return actool.Errorf("workspace fence: file helper response exceeded limit"), nil
		}

		var resp filesResponse
		if decErr := json.Unmarshal(line, &resp); decErr != nil || resp.Content == nil || resp.Error == nil {
			// Reset the daemon so a malformed frame cannot desynchronize later calls.
			d.proc = nil
			p.stop(false)
			detail := strings.TrimSpace(p.stderr.String())
			if waitErr := p.waitError(); waitErr != nil {
				return actool.Errorf(fmt.Sprintf("workspace fence: file helper failed: %v: %s", waitErr, detail)), nil
			}
			return actool.Errorf(fmt.Sprintf("workspace fence: file helper returned invalid output: %v: %s", decErr, detail)), nil
		}

		out := actool.Text(*resp.Content)
		out.IsError = *resp.Error
		return out, nil
	}
	return actool.Errorf("workspace fence: file helper restart limit exceeded"), nil
}

type daemonReadResult struct {
	line     []byte
	tooLarge bool
	err      error
}

func (p *filesDaemonProc) roundTrip(ctx context.Context, payload []byte) ([]byte, bool, error) {
	resCh := make(chan daemonReadResult, 1)
	go func() {
		frame := make([]byte, len(payload)+1)
		copy(frame, payload)
		frame[len(payload)] = '\n'
		if _, err := p.stdinW.Write(frame); err != nil {
			resCh <- daemonReadResult{err: err}
			return
		}
		line, tooLarge, err := readBoundedHelperLine(p.stdout, maxHelperResponse)
		resCh <- daemonReadResult{line: line, tooLarge: tooLarge, err: err}
	}()

	select {
	case res := <-resCh:
		return res.line, res.tooLarge, res.err
	case <-ctx.Done():
		// Terminate the hung sandbox process group, unblock any pending read,
		// wait for the I/O goroutine to exit, then close stdoutR.
		p.terminateProcess(false)
		_ = p.stdoutR.SetReadDeadline(time.Now())
		<-resCh
		p.closeOut.Do(func() { _ = p.stdoutR.Close() })
		return nil, false, ctx.Err()
	}
}

func (p *filesDaemonProc) terminateProcess(graceful bool) {
	p.closeStdin.Do(func() { _ = p.stdinW.Close() })
	if graceful {
		timer := time.NewTimer(daemonShutdownWait)
		select {
		case <-p.done:
			timer.Stop()
			return
		case <-timer.C:
		}
	}
	if p.cmd != nil && p.cmd.Process != nil {
		_ = stopJobProcess(p.cmd.Process)
	}
	timer := time.NewTimer(daemonShutdownWait)
	defer timer.Stop()
	select {
	case <-p.done:
	case <-timer.C:
	}
}

func (p *filesDaemonProc) stop(graceful bool) {
	if p == nil {
		return
	}
	p.terminateProcess(graceful)
	p.closeOut.Do(func() { _ = p.stdoutR.Close() })
}

func (p *filesDaemonProc) waitError() error {
	p.waitMu.Lock()
	defer p.waitMu.Unlock()
	return p.waitErr
}

// readBoundedHelperLine reads one newline-delimited response up to limit bytes.
// Excess bytes up to the next newline are drained to keep stream framing intact.
func readBoundedHelperLine(br *bufio.Reader, limit int) ([]byte, bool, error) {
	var buf []byte
	tooLarge := false
	for {
		frag, err := br.ReadSlice('\n')
		if !tooLarge {
			if len(buf)+len(frag) > limit {
				tooLarge = true
				buf = nil
			} else {
				buf = append(buf, frag...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return buf, tooLarge, err
	}
}

func absoluteFrom(dir, path string) string {
	if filepath.IsAbs(path) || dir == "" {
		return path
	}
	return filepath.Join(dir, path)
}

// cappedBuffer keeps at most max bytes while always reporting a full write.
type cappedBuffer struct {
	bytes.Buffer
	max int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if remain := b.max - b.Buffer.Len(); remain > 0 {
		if len(p) > remain {
			p = p[:remain]
		}
		_, _ = b.Buffer.Write(p)
	}
	return n, nil
}

// lockedCappedBuffer synchronizes writes from exec.Cmd's stderr copy goroutine
// with reads from callers handling failures.
type lockedCappedBuffer struct {
	mu  sync.Mutex
	buf cappedBuffer
	max int
}

func (b *lockedCappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.max = b.max
	return b.buf.Write(p)
}

func (b *lockedCappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
