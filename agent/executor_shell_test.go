// SPDX-License-Identifier: AGPL-3.0-or-later
// Behavioral tests for the executor shell entry. They execute the real script
// under bwrap and are skipped where bubblewrap is unavailable.

package agent

import (
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func executorShellPath(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "deploy", "opsec", "opsec-bash"))
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode()&0o111 == 0 {
		t.Fatalf("executor shell missing or not executable: %s", path)
	}
	return path
}

func executorShell(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bubblewrap not installed")
	}
	return executorShellPath(t)
}

func runExecutor(t *testing.T, dir string, env []string, script string) (string, int) {
	t.Helper()
	cmd := exec.Command(executorShell(t), "-c", script)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("executor did not start: %v", err)
		}
		code = ee.ExitCode()
	}
	return string(out), code
}

func baseEnv(extra ...string) []string {
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.TempDir(), "LANG=C"}
	return append(env, extra...)
}

func TestExecutorShellFailsClosedWithoutBrokerEnv(t *testing.T) {
	dir := t.TempDir()
	out, code := runExecutor(t, dir, baseEnv(), "true")
	if code == 0 {
		t.Fatalf("unapproved execution succeeded: %q", out)
	}
	if !strings.Contains(out, "KUDETA_EGRESS_SOCKET") {
		t.Fatalf("no socket reason: %q", out)
	}
}

func TestExecutorShellFailsClosedWhenSocketIsNotASocket(t *testing.T) {
	dir := t.TempDir()
	out, code := runExecutor(t, dir, baseEnv("KUDETA_EGRESS_SOCKET=/definitely/missing", "KUDETA_EGRESS_RELAY="+os.Args[0]), "true")
	if code == 0 {
		t.Fatalf("missing socket succeeded: %q", out)
	}
	if !strings.Contains(out, "is not a socket") {
		t.Fatalf("no socket reason: %q", out)
	}
}

func TestExecutorShellFailsClosedWithoutBwrap(t *testing.T) {
	cmd := exec.Command(executorShellPath(t), "-c", "true")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"PATH=/nonexistent", "KUDETA_EXECUTOR_OFFLINE=1"}
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("ran without bwrap: %q", out)
	}
	if !strings.Contains(string(out), "bubblewrap") {
		t.Fatalf("no bwrap reason: %q", out)
	}
}

func TestExecutorShellKeepsToolStderr(t *testing.T) {
	executorShell(t)
	relay := buildRelay(t)
	work := filepath.Join(t.TempDir(), "tasks", "1")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	// The relay readiness probe only needs an accept()ing broker; it dials the
	// socket lazily and the tool never speaks to it.
	broker, err := net.Listen("unix", filepath.Join(os.TempDir(), "kudeta-exec-stderr.sock"))
	if err != nil {
		_ = os.Remove(filepath.Join(os.TempDir(), "kudeta-exec-stderr.sock"))
		broker, err = net.Listen("unix", filepath.Join(os.TempDir(), "kudeta-exec-stderr.sock"))
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close(); _ = os.Remove(broker.Addr().String()) })
	go func() {
		for {
			c, err := broker.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(io.Discard, c); _ = c.Close() }()
		}
	}()
	// The readiness probe must not leave the init shell's stderr on /dev/null:
	// the tool's diagnostics are the only way a cd/resolve failure is visible.
	out, code := runExecutor(t, work, baseEnv("KUDETA_EGRESS_SOCKET="+broker.Addr().String(), "KUDETA_EGRESS_RELAY="+relay),
		"echo stdout-visible; echo stderr-visible >&2; exit 3")
	if code != 3 {
		t.Fatalf("exit=%d out=%q", code, out)
	}
	for _, want := range []string{"stdout-visible", "stderr-visible"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %q", want, out)
		}
	}
}

func buildRelay(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain unavailable to build the relay")
	}
	bin := filepath.Join(t.TempDir(), "kudeta-egress-relay")
	cmd := exec.Command("go", "build", "-o", bin, "../cmd/kudeta-egress-relay")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build relay: %v %s", err, out)
	}
	return bin
}

func TestExecutorShellOfflineIsolation(t *testing.T) {
	executorShell(t)
	root := t.TempDir()
	work := filepath.Join(root, "tasks", "1")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tasks", "2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "secret.key"), []byte("canary"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tasks", "2", "other.txt"), []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A host home the sandbox must not inherit.
	hostHome := t.TempDir()
	if err := os.MkdirAll(filepath.Join(hostHome, ".ssh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hostHome, ".ssh", "host-only"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Host loopback listener: in a private net namespace it must be unreachable.
	ln, err := net.Listen("tcp", "127.0.0.1:18181")
	loopCheck := err == nil
	if loopCheck {
		t.Cleanup(func() { _ = ln.Close() })
	}

	script := `echo benign-ok
cat ../../secret.key 2>/dev/null || echo canary-blocked
test -e ../2/other.txt && echo cross-task-visible || echo cross-task-hidden
test -e "$HOME/.ssh/host-only" && echo host-home-visible || echo host-home-hidden
if (exec 3<>/dev/tcp/127.0.0.1/18181) 2>/dev/null; then echo loop-reachable; else echo loop-blocked; fi`
	out, code := runExecutor(t, work, baseEnv("KUDETA_EXECUTOR_OFFLINE=1", "HOME="+hostHome), script)
	if code != 0 {
		t.Fatalf("offline shell failed (%d): %s", code, out)
	}
	for _, want := range []string{"benign-ok", "canary-blocked", "cross-task-hidden", "host-home-hidden"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %q", want, out)
		}
	}
	// The sibling task directory exists on the host but is not mounted.
	if loopCheck && !strings.Contains(out, "loop-blocked") {
		t.Errorf("host loopback reached: %q", out)
	}
}
