// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/workspacepath"
)

func daemonForWork(t *testing.T, state *executionState, workDir string) *filesDaemon {
	t.Helper()
	work, _, err := workspacepath.ResolveWorkspacePath(workDir, workDir)
	if err != nil {
		t.Fatal(err)
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.filesDaemons[work]
}

func TestFilesDaemonReuseCrashRecoveryAndCleanShutdown(t *testing.T) {
	requireSandbox(t)
	f := newFixture(t)

	state := &executionState{ctx: context.Background()}
	run := &runLifecycle{execution: state}
	ctx := context.WithValue(context.Background(), runLifecycleKey{}, run)
	t.Cleanup(state.close)

	call := func(op, raw string) actool.Result {
		t.Helper()
		res, err := guardWorkspace(realTool(op)).Call(ctx, json.RawMessage(raw), f.tc())
		if err != nil {
			t.Fatalf("%s returned Go error: %v", op, err)
		}
		return res
	}

	// 1. Write, Read, Edit, LS, Glob, Grep reuse the exact same live sandbox daemon PID.
	if res := call("Write", `{"file_path":"daemon/sample.txt","content":"first line\nsecond line\n"}`); res.IsError {
		t.Fatalf("Write failed: %s", res.Flatten())
	}
	d := daemonForWork(t, state, f.work)
	if d == nil {
		t.Fatal("expected persistent filesDaemon on executionState")
	}
	pid1 := d.pid()
	if pid1 <= 0 {
		t.Fatalf("expected live daemon PID, got %d", pid1)
	}

	if res := call("Read", `{"file_path":"daemon/sample.txt"}`); res.IsError || !strings.Contains(res.Flatten(), "second line") {
		t.Fatalf("Read failed: %s", res.Flatten())
	}
	if pid := d.pid(); pid != pid1 {
		t.Fatalf("Read forked a new daemon: got PID %d want %d", pid, pid1)
	}

	if res := call("LS", `{}`); res.IsError || !strings.Contains(res.Flatten(), "notes.txt") {
		t.Fatalf("LS failed: %s", res.Flatten())
	}
	if pid := d.pid(); pid != pid1 {
		t.Fatalf("LS forked a new daemon: got PID %d want %d", pid, pid1)
	}

	if res := call("Grep", `{"pattern":"second line"}`); res.IsError || !strings.Contains(res.Flatten(), "sample.txt") {
		t.Fatalf("Grep failed: %s", res.Flatten())
	}
	if pid := d.pid(); pid != pid1 {
		t.Fatalf("Grep forked a new daemon: got PID %d want %d", pid, pid1)
	}

	// 2. Security denials stay enforced inside --serve without tearing down the daemon.
	if err := os.Symlink(filepath.Join(f.outside, "outside.txt"), filepath.Join(f.work, "escape")); err != nil {
		t.Fatal(err)
	}
	if res := call("Read", `{"file_path":"escape"}`); !res.IsError || !strings.Contains(res.Flatten(), "outside workspace") {
		t.Fatalf("symlink escape not denied: %s", res.Flatten())
	}
	if pid := d.pid(); pid != pid1 {
		t.Fatalf("denied call disrupted daemon PID: got %d want %d", pid, pid1)
	}

	// 3. Kill the daemon unexpectedly and verify automatic restart + recovery on next call.
	d.mu.Lock()
	killedProc := d.proc
	d.mu.Unlock()
	if killedProc == nil || killedProc.cmd == nil || killedProc.cmd.Process == nil {
		t.Fatal("missing underlying daemon process")
	}
	if err := stopJobProcess(killedProc.cmd.Process); err != nil {
		t.Fatalf("kill daemon: %v", err)
	}
	select {
	case <-killedProc.done:
	case <-time.After(3 * time.Second):
		t.Fatal("killed daemon did not exit in time")
	}

	if res := call("Read", `{"file_path":"daemon/sample.txt"}`); res.IsError || !strings.Contains(res.Flatten(), "first line") {
		t.Fatalf("Read after crash recovery failed: %s", res.Flatten())
	}
	pid2 := d.pid()
	if pid2 <= 0 || pid2 == pid1 {
		t.Fatalf("expected restarted daemon with new PID, got %d (old %d)", pid2, pid1)
	}

	// 4. Clean shutdown on state.close() terminates the sandbox process cleanly.
	d.mu.Lock()
	finalProc := d.proc
	d.mu.Unlock()
	state.close()

	select {
	case <-finalProc.done:
	case <-time.After(3 * time.Second):
		t.Fatal("daemon did not exit cleanly after executionState.close()")
	}
	if err := syscall.Kill(pid2, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("daemon PID %d still alive after close (err=%v)", pid2, err)
	}

	// Calls against a closed executionState fail closed.
	if res := call("Read", `{"file_path":"notes.txt"}`); !res.IsError || !strings.Contains(res.Flatten(), "closed") {
		t.Fatalf("closed executionState allowed call: %s", res.Flatten())
	}
}

func TestFilesDaemonTimeoutKillsHungChildAndRecoversNextCall(t *testing.T) {
	shell := executorShell(t)
	work := t.TempDir()
	helper := filepath.Join(t.TempDir(), "slow-serve-helper")
	// Fake --serve helper: stalls forever when asked for "hang.txt", answers immediately otherwise.
	script := `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *hang.txt*)
      sleep 60
      ;;
    *)
      printf '{"content":"ok-after-timeout","is_error":false}\n'
      ;;
  esac
done
`
	if err := os.WriteFile(helper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUDETA_EXECUTOR_SHELL", shell)
	t.Setenv("KUDETA_FILES_HELPER", helper)

	state := &executionState{ctx: context.Background()}
	run := &runLifecycle{execution: state}
	baseCtx := context.WithValue(context.Background(), runLifecycleKey{}, run)
	defer state.close()

	tc := &actool.ToolContext{WorkingDir: work}
	inHang, _ := json.Marshal(map[string]string{"file_path": filepath.Join(work, "hang.txt")})
	inFast, _ := json.Marshal(map[string]string{"file_path": filepath.Join(work, "fast.txt")})

	// Prime the daemon so it has a known PID before the hung call.
	res, err := callFilesHelper(baseCtx, "Read", inFast, tc)
	if err != nil || res.IsError || res.Flatten() != "ok-after-timeout" {
		t.Fatalf("initial call failed: err=%v res=%s", err, res.Flatten())
	}
	d := daemonForWork(t, state, work)
	pidBefore := d.pid()
	if pidBefore <= 0 {
		t.Fatal("expected live daemon PID")
	}

	// Timed-out request must return promptly and kill the hung child.
	shortCtx, cancel := context.WithTimeout(baseCtx, 250*time.Millisecond)
	defer cancel()
	start := time.Now()
	res, err = callFilesHelper(shortCtx, "Read", inHang, tc)
	if err != nil {
		t.Fatalf("unexpected Go error: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Flatten(), "cancelled") {
		t.Fatalf("expected timeout/cancellation error, got: %s", res.Flatten())
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("hung request took %v to abort", elapsed)
	}

	// Subsequent call spawns a fresh daemon and succeeds cleanly.
	res, err = callFilesHelper(baseCtx, "Read", inFast, tc)
	if err != nil || res.IsError || res.Flatten() != "ok-after-timeout" {
		t.Fatalf("recovery call after timeout failed: err=%v res=%s", err, res.Flatten())
	}
	pidAfter := d.pid()
	if pidAfter <= 0 || pidAfter == pidBefore {
		t.Fatalf("expected fresh daemon after timeout, got PID %d (old %d)", pidAfter, pidBefore)
	}
}

func TestFilesDaemonMutatingNeverAutoRetriesAndReadOnlyRetries(t *testing.T) {
	shell := executorShell(t)
	work := t.TempDir()
	logFile := filepath.Join(work, "requests.log")
	helper := filepath.Join(t.TempDir(), "crash-on-second-helper")

	// Fake --serve helper running inside bwrap with CWD=work: logs every line
	// received on stdin to ./requests.log inside the mounted workspace.
	// Request #1 in a process succeeds; request #2 crashes the process without
	// writing a response (simulating a reused daemon dying mid-request).
	script := `#!/bin/sh
count=0
while IFS= read -r line; do
  count=$((count + 1))
  printf '%s\n' "$line" >> ./requests.log
  if [ "$count" -eq 2 ]; then
    exit 1
  fi
  printf '{"content":"ok","is_error":false}\n'
done
`
	if err := os.WriteFile(helper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUDETA_EXECUTOR_SHELL", shell)
	t.Setenv("KUDETA_FILES_HELPER", helper)

	countLogged := func(substr string) int {
		data, err := os.ReadFile(logFile)
		if err != nil {
			return 0
		}
		n := 0
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if line != "" && strings.Contains(line, substr) {
				n++
			}
		}
		return n
	}

	tc := &actool.ToolContext{WorkingDir: work}

	// Mutating operations must NEVER auto-retry when a reused daemon fails after stdin write.
	for _, op := range []string{"Write", "Edit", "MultiEdit"} {
		t.Run("no_retry_"+op, func(t *testing.T) {
			_ = os.Remove(logFile)
			state := &executionState{ctx: context.Background()}
			run := &runLifecycle{execution: state}
			ctx := context.WithValue(context.Background(), runLifecycleKey{}, run)
			defer state.close()

			inPrime, _ := json.Marshal(map[string]string{"file_path": filepath.Join(work, "prime.txt")})
			if res, err := callFilesHelper(ctx, "Read", inPrime, tc); err != nil || res.IsError {
				t.Fatalf("prime Read failed: err=%v res=%s", err, res.Flatten())
			}

			marker := "MUTATE_" + op + "_MARKER"
			inMutate, _ := json.Marshal(map[string]string{"file_path": filepath.Join(work, marker)})
			res, err := callFilesHelper(ctx, op, inMutate, tc)
			if err != nil {
				t.Fatalf("unexpected Go error: %v", err)
			}
			if !res.IsError {
				t.Fatalf("expected error on crashed reused daemon for %s, got success: %s", op, res.Flatten())
			}
			if got := countLogged(marker); got != 1 {
				t.Fatalf("%s was dispatched %d times, want exactly 1 (must never auto-retry mutating ops)", op, got)
			}
		})
	}

	// Idempotent read-only operations DO auto-retry once on a fresh daemon and succeed.
	for _, op := range []string{"Read", "LS", "Glob", "Grep"} {
		t.Run("retry_"+op, func(t *testing.T) {
			_ = os.Remove(logFile)
			state := &executionState{ctx: context.Background()}
			run := &runLifecycle{execution: state}
			ctx := context.WithValue(context.Background(), runLifecycleKey{}, run)
			defer state.close()

			inPrime, _ := json.Marshal(map[string]string{"file_path": filepath.Join(work, "prime.txt")})
			if res, err := callFilesHelper(ctx, "Read", inPrime, tc); err != nil || res.IsError {
				t.Fatalf("prime Read failed: err=%v res=%s", err, res.Flatten())
			}

			marker := "READONLY_" + op + "_MARKER"
			inRead, _ := json.Marshal(map[string]string{"file_path": filepath.Join(work, marker)})
			res, err := callFilesHelper(ctx, op, inRead, tc)
			if err != nil || res.IsError || res.Flatten() != "ok" {
				t.Fatalf("expected idempotent %s retry to succeed: err=%v res=%s", op, err, res.Flatten())
			}
			if got := countLogged(marker); got != 2 {
				t.Fatalf("%s was dispatched %d times, want 2 (reused crash + single retry)", op, got)
			}
		})
	}
}
