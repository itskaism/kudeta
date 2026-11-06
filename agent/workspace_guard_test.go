// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
)

func requireShell(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bubblewrap not installed")
	}
	path := os.Getenv("KUDETA_EXECUTOR_SHELL")
	if path == "" {
		t.Skip("KUDETA_EXECUTOR_SHELL not configured")
	}
	if info, err := os.Stat(path); err != nil || info.Mode()&0o111 == 0 {
		t.Skipf("KUDETA_EXECUTOR_SHELL unavailable at %s", path)
	}
}

func requireSandbox(t *testing.T) {
	t.Helper()
	requireShell(t)
	path := os.Getenv("KUDETA_FILES_HELPER")
	if path == "" {
		t.Skip("KUDETA_FILES_HELPER not configured")
	}
	if info, err := os.Stat(path); err != nil || info.Mode()&0o111 == 0 {
		t.Skipf("KUDETA_FILES_HELPER unavailable at %s", path)
	}
}

func realTool(name string) actool.CoreTool {
	switch name {
	case "Read":
		return actool.NewRead()
	case "Write":
		return actool.NewWrite()
	case "Edit":
		return actool.NewEdit()
	case "MultiEdit":
		return actool.NewMultiEdit()
	case "LS":
		return actool.NewLS()
	case "Glob":
		return actool.NewGlob()
	case "Grep":
		return actool.NewGrep()
	default:
		panic("unknown tool " + name)
	}
}

func callTool(t *testing.T, name, input string, tc *actool.ToolContext) actool.Result {
	t.Helper()
	requireSandbox(t)
	res, err := guardWorkspace(realTool(name)).Call(context.Background(), json.RawMessage(input), tc)
	if err != nil {
		t.Fatalf("%s returned Go error: %v", name, err)
	}
	return res
}

func mustSucceed(t *testing.T, name, input string, tc *actool.ToolContext) string {
	t.Helper()
	res := callTool(t, name, input, tc)
	if res.IsError {
		t.Fatalf("%s(%s) failed: %s", name, input, res.Flatten())
	}
	return res.Flatten()
}

func mustDeny(t *testing.T, name, input string, tc *actool.ToolContext, want string) {
	t.Helper()
	res := callTool(t, name, input, tc)
	if !res.IsError {
		t.Fatalf("%s(%s) allowed: %q", name, input, res.Flatten())
	}
	if want != "" && !strings.Contains(res.Flatten(), want) {
		t.Fatalf("%s(%s) denial %q does not mention %q", name, input, res.Flatten(), want)
	}
}

func mustWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fixture builds a data root with two task workspaces, a control-plane secret
// and an unrelated outside directory.
type fixture struct {
	root    string
	work    string
	other   string
	outside string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	root := t.TempDir()
	f := fixture{
		root:    root,
		work:    filepath.Join(root, "tasks", "1"),
		other:   filepath.Join(root, "tasks", "2"),
		outside: t.TempDir(),
	}
	mustWrite(t, filepath.Join(f.work, "notes.txt"), "engagement note\nsecond line\n")
	mustWrite(t, filepath.Join(f.work, "sub", "hit.txt"), "needle here\n")
	mustWrite(t, filepath.Join(f.other, "secret.txt"), "other task")
	mustWrite(t, filepath.Join(root, "secret.key"), "control secret")
	mustWrite(t, filepath.Join(root, "jwt.key"), "jwt secret")
	mustWrite(t, filepath.Join(f.outside, "outside.txt"), "outside")
	return f
}

func (f fixture) tc() *actool.ToolContext { return &actool.ToolContext{WorkingDir: f.work} }

func TestWorkspaceGuardReadsInsideWorkspace(t *testing.T) {
	f := newFixture(t)
	out := mustSucceed(t, "Read", `{"file_path":"notes.txt"}`, f.tc())
	if !strings.Contains(out, "engagement note") || !strings.Contains(out, "second line") {
		t.Fatalf("Read content = %q", out)
	}
	out = mustSucceed(t, "Read", `{"file_path":"`+filepath.Join(f.work, "sub", "hit.txt")+`"}`, f.tc())
	if !strings.Contains(out, "needle here") {
		t.Fatalf("absolute inside Read = %q", out)
	}
	out = mustSucceed(t, "Read", `{"file_path":"./sub/../notes.txt"}`, f.tc())
	if !strings.Contains(out, "engagement note") {
		t.Fatalf("dotted Read = %q", out)
	}
}

func TestWorkspaceGuardDeniesTraversalAndOutside(t *testing.T) {
	f := newFixture(t)
	mustDeny(t, "Read", `{"file_path":"../2/secret.txt"}`, f.tc(), "outside workspace")
	mustDeny(t, "Read", `{"file_path":"`+filepath.Join(f.outside, "outside.txt")+`"}`, f.tc(), "outside workspace")
	mustDeny(t, "LS", `{"path":"/etc"}`, f.tc(), "outside workspace")
	mustDeny(t, "Grep", `{"pattern":"root","path":"/etc"}`, f.tc(), "outside workspace")
	mustDeny(t, "Write", `{"file_path":"/tmp/x","content":"x"}`, f.tc(), "outside workspace")
}

func TestWorkspaceGuardDeniesSymlinkEscapes(t *testing.T) {
	f := newFixture(t)
	if err := os.Symlink(filepath.Join(f.outside, "outside.txt"), filepath.Join(f.work, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(f.root, "secret.key"), filepath.Join(f.work, "key")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.outside, filepath.Join(f.work, "outdir")); err != nil {
		t.Fatal(err)
	}
	mustDeny(t, "Read", `{"file_path":"escape"}`, f.tc(), "outside workspace")
	mustDeny(t, "Read", `{"file_path":"key"}`, f.tc(), "outside workspace")
	mustDeny(t, "Write", `{"file_path":"outdir/new.txt","content":"x"}`, f.tc(), "outside workspace")
	mustDeny(t, "LS", `{"path":"outdir"}`, f.tc(), "outside workspace")

	if err := os.Symlink(filepath.Join(f.work, "notes.txt"), filepath.Join(f.work, "alias")); err != nil {
		t.Fatal(err)
	}
	out := mustSucceed(t, "Read", `{"file_path":"alias"}`, f.tc())
	if !strings.Contains(out, "engagement note") {
		t.Fatalf("inside symlink Read = %q", out)
	}
	// An absolute symlink that still points inside keeps working.
	if err := os.Symlink(filepath.Join(f.work, "notes.txt"), filepath.Join(f.work, "absalias")); err != nil {
		t.Fatal(err)
	}
	out = mustSucceed(t, "Read", `{"file_path":"absalias"}`, f.tc())
	if !strings.Contains(out, "engagement note") {
		t.Fatalf("absolute inside symlink Read = %q", out)
	}
}

func TestWorkspaceGuardIsolatesTasksAndControlPlane(t *testing.T) {
	f := newFixture(t)
	mustDeny(t, "Read", `{"file_path":"`+filepath.Join(f.other, "secret.txt")+`"}`, f.tc(), "outside workspace")
	mustDeny(t, "Read", `{"file_path":"`+filepath.Join(f.root, "secret.key")+`"}`, f.tc(), "outside workspace")
	mustDeny(t, "Read", `{"file_path":"`+filepath.Join(f.root, "jwt.key")+`"}`, f.tc(), "outside workspace")
	mustDeny(t, "Grep", `{"pattern":"secret","path":"`+f.root+`"}`, f.tc(), "outside workspace")

	rootTC := &actool.ToolContext{WorkingDir: f.root}
	mustWrite(t, filepath.Join(f.root, "engage.txt"), "loose")
	if out := mustSucceed(t, "Read", `{"file_path":"engage.txt"}`, rootTC); !strings.Contains(out, "loose") {
		t.Fatalf("loose file = %q", out)
	}
	for _, name := range []string{"secret.key", "jwt.key", ".env"} {
		mustWrite(t, filepath.Join(f.root, name), "x")
		mustDeny(t, "Read", `{"file_path":"`+name+`"}`, rootTC, "control-plane")
	}
	mustDeny(t, "LS", `{"path":"tasks"}`, rootTC, "control-plane")
}

func TestWorkspaceGuardSymlinkedWorkingDir(t *testing.T) {
	f := newFixture(t)
	link := filepath.Join(f.root, "link")
	if err := os.Symlink(f.work, link); err != nil {
		t.Fatal(err)
	}
	out := mustSucceed(t, "Read", `{"file_path":"notes.txt"}`, &actool.ToolContext{WorkingDir: link})
	if !strings.Contains(out, "engagement note") {
		t.Fatalf("symlinked workdir Read = %q", out)
	}
}

func TestWorkspaceGuardRequiresWorkingDir(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []*actool.ToolContext{nil, {}, {WorkingDir: filepath.Join(f.root, "missing")}} {
		mustDeny(t, "Read", `{"file_path":"notes.txt"}`, tc, "working directory")
		mustDeny(t, "Read", `{"file_path":"`+filepath.Join(f.work, "notes.txt")+`"}`, tc, "working directory")
	}
}

func TestWorkspaceGuardWritesAndEdits(t *testing.T) {
	f := newFixture(t)
	mustSucceed(t, "Write", `{"file_path":"deep/nested/new.txt","content":"first\n"}`, f.tc())
	written := filepath.Join(f.work, "deep", "nested", "new.txt")
	data, err := os.ReadFile(written)
	if err != nil || string(data) != "first\n" {
		t.Fatalf("Write landed at %s with %q (err %v)", written, data, err)
	}
	mustSucceed(t, "Edit", `{"file_path":"deep/nested/new.txt","old_string":"first","new_string":"second"}`, f.tc())
	if data, _ := os.ReadFile(written); string(data) != "second\n" {
		t.Fatalf("Edit content = %q", data)
	}
	mustSucceed(t, "MultiEdit", `{"file_path":"deep/nested/new.txt","edits":[{"old_string":"second","new_string":"third"},{"old_string":"third","new_string":"fourth"}]}`, f.tc())
	if data, _ := os.ReadFile(written); string(data) != "fourth\n" {
		t.Fatalf("MultiEdit content = %q", data)
	}
}

func TestWorkspaceGuardListsGlobsAndGreps(t *testing.T) {
	f := newFixture(t)
	if out := mustSucceed(t, "LS", `{}`, f.tc()); !strings.Contains(out, "notes.txt") || !strings.Contains(out, "sub/") {
		t.Fatalf("LS = %q", out)
	}
	if out := mustSucceed(t, "Glob", `{"pattern":"**/*.txt"}`, f.tc()); !strings.Contains(out, filepath.Join(f.work, "sub", "hit.txt")) {
		t.Fatalf("Glob = %q", out)
	}
	abs := filepath.Join(f.work, "**", "*.txt")
	if out := mustSucceed(t, "Glob", `{"pattern":"`+abs+`"}`, f.tc()); !strings.Contains(out, "notes.txt") {
		t.Fatalf("absolute Glob = %q", out)
	}
	if out := mustSucceed(t, "Grep", `{"pattern":"needle"}`, f.tc()); !strings.Contains(out, "hit.txt") {
		t.Fatalf("Grep = %q", out)
	}
	if out := mustSucceed(t, "Grep", `{"pattern":"note","path":"sub/.."}`, f.tc()); !strings.Contains(out, "notes.txt") {
		t.Fatalf("Grep dotted path = %q", out)
	}
	if out := mustSucceed(t, "Grep", `{"pattern":"needle","path":"sub/hit.txt","output_mode":"content","line_nums":true}`, f.tc()); !strings.Contains(out, "hit.txt") || !strings.Contains(out, "needle") {
		t.Fatalf("Grep file root = %q", out)
	}
}

func TestWorkspaceGuardMissingHelperFailsClosed(t *testing.T) {
	requireShell(t)
	f := newFixture(t)
	t.Setenv("KUDETA_FILES_HELPER", filepath.Join(t.TempDir(), "absent"))
	res, err := guardWorkspace(actool.NewRead()).Call(context.Background(), json.RawMessage(`{"file_path":"notes.txt"}`), f.tc())
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(res.Flatten(), "file helper") {
		t.Fatalf("missing helper = %q", res.Flatten())
	}
}

func TestWorkspaceGuardMissingShellFailsClosed(t *testing.T) {
	requireShell(t)
	f := newFixture(t)
	t.Setenv("KUDETA_EXECUTOR_SHELL", filepath.Join(t.TempDir(), "absent"))
	res, err := guardWorkspace(actool.NewRead()).Call(context.Background(), json.RawMessage(`{"file_path":"notes.txt"}`), f.tc())
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(res.Flatten(), "executor shell") {
		t.Fatalf("missing shell = %q", res.Flatten())
	}
}

func TestWorkspaceGuardRejectsMalformedInput(t *testing.T) {
	f := newFixture(t)
	mustDeny(t, "Read", `not-json`, f.tc(), "arguments")
	mustDeny(t, "Read", `{}`, f.tc(), "file_path")
	mustDeny(t, "Write", `{"content":"x"}`, f.tc(), "file_path")
}

// direct helper calls bypass the control-plane fence and prove the helper's own
// containment check.
func directHelper(t *testing.T, work, op, key, target string) filesResponse {
	t.Helper()
	requireSandbox(t)
	input, _ := json.Marshal(map[string]string{key: target})
	payload, _ := json.Marshal(filesRequest{Op: op, Workdir: work, Input: input})
	cmd := exec.Command(os.Getenv("KUDETA_FILES_HELPER"))
	cmd.Dir = work
	cmd.Env = append(os.Environ(), "NORMA_RIPGREP_NO_INSTALL=1")
	cmd.Stdin = strings.NewReader(string(payload))
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("helper failed: %v", err)
	}
	var resp filesResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		t.Fatalf("helper output %q: %v", out, err)
	}
	if resp.Content == nil || resp.Error == nil {
		t.Fatal("helper response lacks required outcome fields")
	}
	return resp
}

func TestFileHelperRevalidatesBeneath(t *testing.T) {
	f := newFixture(t)
	if resp := directHelper(t, f.work, "Read", "file_path", "notes.txt"); *resp.Error {
		t.Fatalf("inside read denied: %s", *resp.Content)
	}
	if resp := directHelper(t, f.work, "Read", "file_path", "../2/secret.txt"); !*resp.Error {
		t.Fatal("helper accepted a sibling task")
	}
	if err := os.Symlink(filepath.Join(f.outside, "outside.txt"), filepath.Join(f.work, "escape")); err != nil {
		t.Fatal(err)
	}
	if resp := directHelper(t, f.work, "Read", "file_path", "escape"); !*resp.Error {
		t.Fatal("helper followed a symlink outside")
	}
}

func TestFileHelperDisablesNpmRipgrepInstall(t *testing.T) {
	requireSandbox(t)
	f := newFixture(t)
	bin := t.TempDir()
	marker := filepath.Join(t.TempDir(), "npm-ran")
	script := "#!/bin/sh\ntouch " + marker + "\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "npm"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Getenv("KUDETA_FILES_HELPER"))
	cmd.Dir = f.work
	cmd.Env = []string{"PATH=" + bin, "HOME=" + bin}
	cmd.Stdin = strings.NewReader(`{"op":"Grep","workdir":"` + f.work + `","input":{"pattern":"needle"}}`)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("helper failed: %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatalf("helper ran npm: %s", out)
	}
	if !strings.Contains(string(out), "hit.txt") {
		t.Fatalf("in-process grep did not run: %s", out)
	}
}

func TestAugmentToolsFileToolsUseHelper(t *testing.T) {
	requireSandbox(t)
	prevAugment, prevResolve := ToolAugment, ToolResolve
	ToolAugment, ToolResolve = nil, nil
	t.Cleanup(func() { ToolAugment, ToolResolve = prevAugment, prevResolve })

	f := newFixture(t)
	tools, _, cleanup := AugmentTools(context.Background(), "worker", []actool.CoreTool{actool.NewRead()})
	defer cleanup()
	var read actool.CoreTool
	for _, tool := range tools {
		if tool.Name() == "Read" {
			read = tool
		}
	}
	if read == nil {
		t.Fatal("assembled tools lost Read")
	}
	res, err := read.Call(context.Background(), json.RawMessage(`{"file_path":"notes.txt"}`), f.tc())
	if err != nil || res.IsError || !strings.Contains(res.Flatten(), "engagement note") {
		t.Fatalf("assembled Read = %q (err %v)", res.Flatten(), err)
	}
}
