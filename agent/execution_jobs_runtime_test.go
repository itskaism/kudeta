// SPDX-License-Identifier: AGPL-3.0-or-later
package agent

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"iter"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/egress"
	"github.com/itskaism/kudeta/scope"
)

type jobRuntimeFixture struct {
	t            *testing.T
	store        *db.DB
	conversation int64
	dir          string
	calls        int
}

func newJobRuntimeFixture(t *testing.T) *jobRuntimeFixture {
	t.Helper()
	if os.Getenv("KUDETA_EXECUTION_SMOKE") != "1" {
		t.Skip("requires the production executor image and permissions")
	}
	if os.Getenv("KUDETA_PG_DSN") == "" {
		t.Fatal("runtime fixture must provide its database credential through the parent environment")
	}
	store := testDB(t)
	t.Cleanup(func() { _ = store.Close() })
	conversation, err := store.CreateConversation("worker", "owned execution fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = store.Exec(`DELETE FROM conversations WHERE id=$1`, conversation.ID) })
	previousBoundary, previousStore, previousAugment, previousResolve := OpenExecutionBoundary, OpenRunStore, ToolAugment, ToolResolve
	t.Cleanup(func() {
		OpenExecutionBoundary, OpenRunStore, ToolAugment, ToolResolve = previousBoundary, previousStore, previousAugment, previousResolve
	})
	ToolAugment, ToolResolve = nil, nil
	OpenRunStore = func(context.Context, RunInfo) (*db.DB, error) { return store, nil }
	policy, err := scope.Compile("allow https://fixture.invalid")
	if err != nil {
		t.Fatal(err)
	}
	OpenExecutionBoundary = func(ctx context.Context, _ RunInfo, workdir string) (*ExecutionSession, error) {
		gateway, err := egress.New(egress.Options{Policy: func(context.Context) (*scope.Policy, error) { return policy, nil }})
		if err != nil {
			return nil, err
		}
		private, err := os.MkdirTemp("", "job-gateway-")
		if err != nil {
			gateway.Close()
			return nil, err
		}
		state, err := os.MkdirTemp(workdir, ".executor-")
		if err != nil {
			gateway.Close()
			os.RemoveAll(private)
			return nil, err
		}
		socket, ca := filepath.Join(private, "proxy.sock"), filepath.Join(private, "ca.pem")
		if err = os.WriteFile(ca, gateway.RootPEM(), 0444); err != nil {
			return nil, err
		}
		listener, err := net.Listen("unix", socket)
		if err != nil {
			return nil, err
		}
		transport, err := egress.ClientTransport(socket, gateway.RootPEM())
		if err != nil {
			return nil, err
		}
		server := &http.Server{Handler: gateway, ReadHeaderTimeout: time.Second}
		go func() { _ = server.Serve(listener) }()
		return &ExecutionSession{SocketPath: socket, ProxyURL: "http://127.0.0.1:18181", CACert: ca, StateDir: state, RelayPath: "/usr/local/bin/kudeta-egress-relay", Transport: transport, Close: func() error {
			transport.CloseIdleConnections()
			_ = server.Close()
			_ = listener.Close()
			_ = gateway.Close()
			_ = os.RemoveAll(private)
			return os.RemoveAll(state)
		}}, nil
	}
	return &jobRuntimeFixture{t: t, store: store, conversation: conversation.ID, dir: t.TempDir()}
}

func (f *jobRuntimeFixture) run(conversation int64) ([]actool.CoreTool, func()) {
	f.t.Helper()
	ctx := WithRunInfo(f.t.Context(), RunInfo{SessionID: fmt.Sprintf("conv-%d", conversation)})
	tools, _, closeRun := AugmentTools(ctx, "worker", []actool.CoreTool{actool.NewBash()})
	f.t.Cleanup(closeRun)
	return tools, closeRun
}

func (f *jobRuntimeFixture) call(tools []actool.CoreTool, name string, args any) actool.Result {
	f.t.Helper()
	f.calls++
	input, err := json.Marshal(args)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, tool := range tools {
		if tool.Name() == name {
			result, err := tool.Call(f.t.Context(), input, &actool.ToolContext{WorkingDir: f.dir, ToolUseID: fmt.Sprintf("job-call-%d", f.calls)})
			if err != nil {
				f.t.Fatal(err)
			}
			return result
		}
	}
	f.t.Fatalf("tool %s was not offered", name)
	return actool.Result{}
}

func jobReceipt(t *testing.T, result actool.Result) executionJobResult {
	t.Helper()
	body := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(result.Flatten(), untrustedOpen), untrustedClose))
	var receipt executionJobResult
	if err := json.Unmarshal([]byte(body), &receipt); err != nil {
		t.Fatalf("invalid process receipt: %v\n%s", err, body)
	}
	return receipt
}

func TestExecutionJobsScrubbedCommandPreview(t *testing.T) {
	const prefix = "printf '%s' 'Bearer tok_fixture sk-ant-fixture postgres://u:pass@host/db'"
	const want = "printf '%s' 'Bearer [REDACTED] [REDACTED] postgres://u:[REDACTED]@host/db'"
	record := db.ExecutionJob{Command: prefix + strings.Repeat("界", 200), Description: "API_KEY=fixture"}
	minimizeJobPreview(&record)
	if !utf8.ValidString(record.Command) || record.Command != want+strings.Repeat("界", (512-len(want))/3) || record.Description != "API_KEY=[REDACTED]" {
		t.Fatalf("unsafe command preview: %q / %q", record.Command, record.Description)
	}
	padding := strings.Repeat("x", 512-len(" postgres://u:[REDACTED]@h"))
	record.Command = padding + " postgres://u:pass-crossing-preview-boundary@host/db"
	minimizeJobPreview(&record)
	if record.Command != padding+" postgres://u:[REDACTED]@h" {
		t.Fatal("command was truncated before credentials were removed")
	}
}

func TestExecutionJobsStoredPreview(t *testing.T) {
	store := testDB(t)
	t.Cleanup(func() { _ = store.Close() })
	conversation, err := store.CreateConversation("worker", "job metadata fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = store.Exec(`DELETE FROM conversations WHERE id=$1`, conversation.ID) })
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll("cmd-output/jobs", 0700); err != nil {
		t.Fatal(err)
	}
	info := RunInfo{SessionID: fmt.Sprintf("conv-%d", conversation.ID), RunID: "preview-test", AgentKey: "worker"}
	// A missing working directory forces a spawn failure after admission, without executing a shell.
	jobs := &executionJobs{ctx: t.Context(), store: store, info: info, root: root, workdir: filepath.Join(dir, "missing"), jobs: make(map[string]*executionJob)}
	input := commandJobInput{
		Command:     "printf '%s' 'Bearer tok_fixture sk-ant-fixture postgres://u:pass@host/db\n-----BEGIN PRIVATE KEY-----\nfixture\n-----END PRIVATE KEY-----'",
		Description: "API_KEY=fixture",
	}
	job, err := jobs.start(t.Context(), input, false, &actool.ToolContext{ToolUseID: "preview"})
	if err != nil {
		t.Fatal(err)
	}
	record, err := job.snapshot()
	if err != nil {
		t.Fatal(err)
	}
	stored, err := store.GetExecutionJob(t.Context(), record.ID, info.WorkspaceKey())
	if err != nil || stored == nil {
		t.Fatalf("missing receipt: %v", err)
	}
	if stored.Command != "printf '%s' 'Bearer [REDACTED] [REDACTED] postgres://u:[REDACTED]@host/db\n[REDACTED]'" || stored.Command != record.Command || stored.Description != "API_KEY=[REDACTED]" {
		t.Fatalf("unsafe stored metadata: %q / %q", stored.Command, stored.Description)
	}
	if stored.ID != record.ID || stored.RunID != info.RunID || stored.WorkspaceKey != info.WorkspaceKey() || stored.Kind != "command" || stored.Status != "failed" || stored.TerminationReason != "spawn_failed" ||
		stored.ExitCode != nil || stored.OutputPath != "cmd-output/jobs/"+record.ID+".log" || stored.OutputBytes != 0 || stored.OutputSHA256 != fmt.Sprintf("%x", sha256.Sum256(nil)) {
		t.Fatalf("invalid failure receipt: %+v", stored)
	}
}

func TestExecutionJobsHostDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		parent := t.Context()
		run := &runLifecycle{}
		start := time.Now()
		opts := sealedSessionOptions(agentcore.Options{MaxDuration: time.Second, Tools: []actool.CoreTool{&runBoundTool{CoreTool: actool.NewBash(), run: run}}})
		ctx, cancel := run.executionContext(parent)
		defer cancel(nil)
		job := &executionJob{record: db.ExecutionJob{ID: "test", Kind: "command", Status: "running"}, done: make(chan struct{})}
		jobs := &executionJobs{ctx: ctx, jobs: map[string]*executionJob{"test": job}, settled: make(chan struct{}, 1)}
		run.execution = &executionState{jobs: jobs}
		waited := make(chan bool, 1)
		go func() { waited <- jobs.wait(parent, job, time.Hour) }()
		prevented, _, message := opts.Hooks.Stop(parent, nil)
		if !prevented || !strings.Contains(message, "deadline") || <-waited || time.Since(start) != time.Second {
			t.Fatalf("Stop did not terminate at the run deadline: %v %q after %s", prevented, message, time.Since(start))
		}
		if ctx.Err() != context.DeadlineExceeded || parent.Err() != nil {
			t.Fatalf("execution=%v parent=%v", ctx.Err(), parent.Err())
		}
	})
}

func TestExecutionJobsBoundedOutputPages(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	jobs := &executionJobs{root: root}
	for _, content := range []string{"Bearer tok_artifact\n" + strings.Repeat("\x01<&>\"\\\u2028界", 5000), strings.Repeat("\xff\x7f", 20000)} {
		if err := root.WriteFile("output", []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(content))
		digest := hex.EncodeToString(sum[:])
		record := db.ExecutionJob{ID: "receipt", Command: strings.Repeat("<", 16384), Status: "completed", OutputPath: "output", OutputBytes: int64(len(content)), OutputSHA256: digest}
		var offset int64
		for offset < record.OutputBytes {
			page, err := jobs.readOutput(record, offset, 65536)
			if err != nil {
				t.Fatal(err)
			}
			result := jobJSONResult(page, false)
			fenced := fenceBody(resultText(result))
			wire := actool.CaptureOnce(&actool.ToolContext{}, fenced)
			if result.IsError || len(fenced) >= 30000 || wire != fenced || !strings.HasSuffix(wire, untrustedClose) {
				t.Fatalf("receipt truncated by the SDK: bytes=%d", len(fenced))
			}
			got := jobReceipt(t, actool.Text(wire))
			if got.Job.Status != "completed" || got.Job.ID != record.ID || got.Job.OutputSHA256 != digest || got.ObservedSHA256 != digest || got.Integrity != "verified" || !got.PreviewTruncated {
				t.Fatal("bounded receipt lost identity, integrity or preview flags")
			}
			output := got.Output
			if got.Encoding == "base64" {
				data, err := base64.StdEncoding.DecodeString(output)
				if err != nil {
					t.Fatal(err)
				}
				output = string(data)
			}
			if got.Offset != offset || got.NextOffset <= offset || got.NextOffset > record.OutputBytes || got.Truncated != (got.NextOffset < record.OutputBytes) || output != content[offset:got.NextOffset] {
				t.Fatalf("page lost raw bytes at %d -> %d", offset, got.NextOffset)
			}
			offset = got.NextOffset
		}
	}
}

func TestExecutionJobsOversizedInlineReceipt(t *testing.T) {
	content := strings.Repeat("<&\u2029", 8000)
	for _, encoding := range []string{"utf-8", "base64"} {
		page := executionJobResult{Job: db.ExecutionJob{ID: "receipt", Status: "failed"}, Offset: 111, Output: content, Encoding: encoding, Verdict: "unverified"}
		if encoding == "base64" {
			page.Output = base64.StdEncoding.EncodeToString([]byte(content))
		}
		result := jobJSONResult(page, true)
		wire := fenceBody(resultText(result))
		if !result.IsError || len(wire) >= 30000 {
			t.Fatalf("lost failure status or exceeded SDK budget: %d", len(wire))
		}
		got := jobReceipt(t, actool.Text(wire))
		if !got.Truncated || got.Offset != page.Offset || got.NextOffset <= got.Offset || got.Job.Status != "failed" || got.Encoding != encoding {
			t.Fatal("missing or invalid inline page metadata")
		}
		output := got.Output
		if encoding == "base64" {
			data, err := base64.StdEncoding.DecodeString(output)
			if err != nil {
				t.Fatal(err)
			}
			output = string(data)
		}
		if !strings.HasPrefix(content, output) || got.NextOffset != got.Offset+int64(len(output)) {
			t.Fatal("serialized page cursor differs from the raw byte count")
		}
	}
}

func TestExecutionJobsRejectFIFO(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "output"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	jobs := &executionJobs{root: root}
	done := make(chan error, 1)
	go func() {
		_, err := jobs.readOutput(db.ExecutionJob{OutputPath: "output"}, 0, 4096)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("accepted a FIFO as execution evidence")
		}
	case <-time.After(time.Second):
		t.Fatal("artifact open waited for a FIFO writer")
	}
}

func TestExecutionJobsInspectionRequiresPersistedSerializedOutput(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("output", []byte("finished"), 0600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("finished"))
	_, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	job := &executionJob{cancel: cancel, done: make(chan struct{}), record: db.ExecutionJob{ID: "receipt", Kind: "command", Status: "cancelled", OutputPath: "output", OutputBytes: 8, OutputSHA256: hex.EncodeToString(digest[:])}}
	close(job.done)
	jobs := &executionJobs{ctx: t.Context(), root: root, jobs: map[string]*executionJob{"receipt": job}}
	check := func(stop, wantError, wantUnread bool) {
		t.Helper()
		result, err := jobs.lookup(t.Context(), json.RawMessage(`{"task_id":"receipt"}`), stop)
		_, unread := jobs.unsettled()
		if err != nil || result.IsError != wantError || (len(unread) != 0) != wantUnread {
			t.Fatalf("stop=%v failure=%v err=%v unread=%v", stop, result.IsError, err, unread)
		}
	}
	check(true, false, true)
	job.persistErr = context.DeadlineExceeded
	check(false, true, true)
	job.persistErr = nil
	receipt, err := jobs.readOutput(job.record, 0, 4096)
	if err != nil {
		t.Fatal(err)
	}
	receipt.Job.StartedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	if got := processResult(job, receipt, false); !got.IsError || job.inspected {
		t.Fatal("unencodable receipt was marked inspected")
	}
	check(false, false, false)
}

func TestExecutionJobsRuntime(t *testing.T) {
	t.Run("redacted_command_keeps_original_artifact", func(t *testing.T) {
		f := newJobRuntimeFixture(t)
		tools, _ := f.run(f.conversation)
		output := "Bearer tok_artifact " + strings.Repeat("界", 180)
		result := jobReceipt(t, f.call(tools, "Bash", map[string]any{"command": "printf '%s' '" + output + "'"}))
		stored, err := f.store.GetExecutionJob(t.Context(), result.Job.ID, result.Job.WorkspaceKey)
		if err != nil || stored == nil {
			t.Fatalf("missing receipt: %v", err)
		}
		data, err := os.ReadFile(filepath.Join(f.dir, stored.OutputPath))
		if err != nil || string(data) != output || result.Output != output || stored.OutputBytes != int64(len(output)) || stored.OutputSHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(output))) || result.Integrity != "verified" {
			t.Fatalf("command minimization altered execution evidence: %v", err)
		}
		if stored.Status != "completed" || stored.ExitCode == nil || *stored.ExitCode != 0 || len(stored.Command) > 512 || !strings.HasPrefix(stored.Command, "printf '%s' 'Bearer [REDACTED] ") || stored.Command != result.Job.Command {
			t.Fatal("command preview or exit status was not preserved")
		}
	})
	t.Run("workspace_below_private_foreign_owned_parent", func(t *testing.T) {
		f := newJobRuntimeFixture(t)
		if os.Geteuid() != 0 {
			t.Skip("requires the production root executor")
		}
		parent := filepath.Join(f.dir, "private-data")
		workdir := filepath.Join(parent, "workspace")
		if err := os.MkdirAll(workdir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(parent, "control-plane-secret"), []byte("MUST_NOT_LEAK"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(parent, 1000, 1000); err != nil {
			t.Fatal(err)
		}
		f.dir = workdir
		tools, _ := f.run(f.conversation)
		result := jobReceipt(t, f.call(tools, "Bash", map[string]any{"command": "test ! -e ../control-plane-secret && printf WORKSPACE_WRITE > local-result && printf PINNED_WORKSPACE"}))
		if result.Job.Status != "completed" || result.Output != "PINNED_WORKSPACE" || result.Integrity != "verified" {
			t.Fatalf("private ancestor blocked the owned workspace or leaked control-plane data: %+v", result)
		}
		written, err := os.ReadFile(filepath.Join(workdir, "local-result"))
		if err != nil || string(written) != "WORKSPACE_WRITE" {
			t.Fatalf("sandbox did not write the actual workspace: %q %v", written, err)
		}
	})
	t.Run("success_failure_and_wait_deadline", func(t *testing.T) {
		f := newJobRuntimeFixture(t)
		tools, _ := f.run(f.conversation)
		start := jobReceipt(t, f.call(tools, "Bash", map[string]any{"command": "printf START; sleep 2; printf FINISH", "run_in_background": true, "timeout_ms": 10000}))
		waiting := jobReceipt(t, f.call(tools, "TaskOutput", map[string]any{"task_id": start.Job.ID, "block": true, "timeout_ms": 10}))
		if waiting.Job.Status != "running" || !waiting.Job.Deadline.Equal(*start.Job.Deadline) {
			t.Fatalf("wait changed process deadline or stopped it: %+v", waiting)
		}
		finished := jobReceipt(t, f.call(tools, "TaskOutput", map[string]any{"task_id": start.Job.ID, "block": true, "timeout_ms": 15000}))
		hash := sha256.Sum256([]byte("STARTFINISH"))
		if finished.Job.Status != "completed" || finished.Output != "STARTFINISH" || finished.Job.ExitCode == nil || *finished.Job.ExitCode != 0 || finished.Job.OutputSHA256 != hex.EncodeToString(hash[:]) || finished.Integrity != "verified" || !finished.ReceiptPersisted || finished.Verdict != "unverified" {
			t.Fatalf("wrong completion evidence: %+v", finished)
		}
		failedResult := f.call(tools, "Bash", map[string]any{"command": "printf NEGATIVE_CONTROL; exit 7"})
		failed := jobReceipt(t, failedResult)
		if !failedResult.IsError || failed.Job.Status != "failed" || failed.Job.ExitCode == nil || *failed.Job.ExitCode != 7 || failed.Output != "NEGATIVE_CONTROL" || failed.Verdict != "unverified" {
			t.Fatalf("nonzero process mislabeled: %+v", failed)
		}
		secret := jobReceipt(t, f.call(tools, "Bash", map[string]any{"command": "printf '%s' \"${KUDETA_PG_DSN-unset}\""}))
		if secret.Job.Status != "completed" || secret.Output != "unset" {
			t.Fatal("control-plane environment crossed the sandbox boundary")
		}
	})
	t.Run("host_deadline_with_live_parent", func(t *testing.T) {
		f := newJobRuntimeFixture(t)
		tools, closeRun := f.run(f.conversation)
		opts := sealedSessionOptions(agentcore.Options{Tools: tools, MaxDuration: time.Second})
		start := jobReceipt(t, f.call(tools, "Bash", map[string]any{"command": "(sleep 30) & wait", "run_in_background": true, "timeout_ms": 60000}))
		if start.Job.Deadline == nil || start.Job.Deadline.After(time.Now().Add(time.Second)) {
			t.Fatal("run deadline did not cap the command deadline")
		}
		prevented, _, reason := opts.Hooks.Stop(t.Context(), nil)
		if !prevented || !strings.Contains(reason, "deadline") || t.Context().Err() != nil {
			t.Fatalf("Stop did not enforce the host budget: %v %q", prevented, reason)
		}
		closeRun()
		stored, err := f.store.GetExecutionJob(t.Context(), start.Job.ID, start.Job.WorkspaceKey)
		if err != nil || stored == nil || stored.Status != "timed_out" || stored.TerminationReason != "timeout" {
			t.Fatalf("missing run timeout receipt: %+v %v", stored, err)
		}
	})
	t.Run("background_and_foreground_hard_timeout", func(t *testing.T) {
		f := newJobRuntimeFixture(t)
		tools, _ := f.run(f.conversation)
		for _, background := range []bool{false, true} {
			result := f.call(tools, "Bash", map[string]any{"command": "printf START; sleep 30; printf MUST_NOT_FINISH", "run_in_background": background, "timeout_ms": 500})
			receipt := jobReceipt(t, result)
			if background {
				receipt = jobReceipt(t, f.call(tools, "TaskOutput", map[string]any{"task_id": receipt.Job.ID, "block": true, "timeout_ms": 10000}))
			}
			if receipt.Job.Status != "timed_out" || receipt.Job.TerminationReason != "timeout" || strings.Contains(receipt.Output, "MUST_NOT_FINISH") || !receipt.ReceiptPersisted {
				t.Fatalf("deadline not enforced: %+v", receipt)
			}
		}
	})
	t.Run("monitor_environment_cleanup_and_resumed_evidence", func(t *testing.T) {
		f := newJobRuntimeFixture(t)
		tools, closeRun := f.run(f.conversation)
		monitor := jobReceipt(t, f.call(tools, "Monitor", map[string]any{"command": "printf MONITOR_READY", "timeout_ms": 10000}))
		monitor = jobReceipt(t, f.call(tools, "TaskOutput", map[string]any{"task_id": monitor.Job.ID, "block": true, "timeout_ms": 15000}))
		if monitor.Job.Status != "completed" || monitor.Output != "MONITOR_READY" {
			t.Fatalf("monitor did not use the sandbox environment: %+v", monitor)
		}
		running := jobReceipt(t, f.call(tools, "Monitor", map[string]any{"command": "sleep 30"}))
		closeRun()
		record, err := f.store.GetExecutionJob(t.Context(), running.Job.ID, running.Job.WorkspaceKey)
		if err != nil || record == nil || record.Status != "cancelled" || record.TerminationReason != "run_closed" {
			t.Fatalf("cleanup lost terminal receipt: %+v %v", record, err)
		}
		resumed, _ := f.run(f.conversation)
		old := jobReceipt(t, f.call(resumed, "TaskOutput", map[string]any{"task_id": monitor.Job.ID}))
		if old.Output != "MONITOR_READY" || old.Integrity != "verified" {
			t.Fatal("completed evidence did not survive run cleanup")
		}
		if result := f.call(resumed, "TaskStop", map[string]any{"task_id": monitor.Job.ID}); !result.IsError {
			t.Fatal("new run could control an old run's process")
		}
		if err = os.WriteFile(filepath.Join(f.dir, monitor.Job.OutputPath), []byte("TAMPERED"), 0600); err != nil {
			t.Fatal(err)
		}
		altered := f.call(resumed, "TaskOutput", map[string]any{"task_id": monitor.Job.ID})
		if !altered.IsError || jobReceipt(t, altered).Integrity == "verified" {
			t.Fatal("changed artifact was accepted as original evidence")
		}
		other, err := f.store.CreateConversation("worker", "foreign owner", nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = f.store.Exec(`DELETE FROM conversations WHERE id=$1`, other.ID) })
		foreign, _ := f.run(other.ID)
		if result := f.call(foreign, "TaskOutput", map[string]any{"task_id": monitor.Job.ID}); !result.IsError {
			t.Fatal("another conversation could read the receipt")
		}
	})
	t.Run("automatic_completion_attention", func(t *testing.T) {
		f := newJobRuntimeFixture(t)
		tools, _ := f.run(f.conversation)
		provider := &jobLifecycleProvider{}
		var output *db.Activity
		_, _, err := captureRun(t.Context(), agentcore.Options{Provider: provider, Tools: tools, PermissionMode: permission.ModeBypass, WorkingDir: f.dir, MaxTurns: 8}, "Run the owned process fixture.", func(activity db.Activity) {
			if activity.Kind == "tool_result" && activity.Tool == "TaskOutput" {
				copy := activity
				output = &copy
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if output == nil || output.IsError {
			t.Fatal("the actual agent loop ended without collecting the completed job")
		}
		receipt := jobReceipt(t, actool.Text(output.Detail))
		if receipt.Output != "COMPLETION_NOTICE" || receipt.Job.Status != "completed" || receipt.Integrity != "verified" || !provider.sawTerminalContext {
			t.Fatal("the resumed model did not receive the actual terminal evidence")
		}
		resumed, _ := f.run(f.conversation)
		resumedRun := resumed[0].(*runBoundTool).run
		snapshot, err := (&runStateProvider{run: resumedRun}).prepare(t.Context(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("Continue after compaction.")}})
		if err != nil {
			t.Fatal(err)
		}
		var recovered struct {
			Checkpoint db.RunCheckpoint     `json:"checkpoint"`
			Processes  []processObservation `json:"processes"`
		}
		var noticeJSON string
		for _, msg := range snapshot.Messages {
			for _, block := range msg.Content {
				if idx := strings.Index(block.Text, runtimeStatusNoticePrefix); idx >= 0 {
					noticeJSON = block.Text[idx+len(runtimeStatusNoticePrefix):]
				}
			}
		}
		if len(snapshot.System) != 0 {
			t.Fatalf("runStateProvider must not mutate request.System, got %v", snapshot.System)
		}
		if err := json.Unmarshal([]byte(noticeJSON), &recovered); err != nil {
			t.Fatal(err)
		}
		var notes checkpointNotes
		if err := json.Unmarshal(recovered.Checkpoint.Notes, &notes); err != nil {
			t.Fatal(err)
		}
		if len(notes.Evidence) != 1 || notes.Evidence[0] != receipt.Job.ID || len(recovered.Processes) != 1 || recovered.Processes[0].OutputSHA256 != receipt.Job.OutputSHA256 {
			t.Fatal("resumed context lost the actual process evidence")
		}
		if stale := f.call(tools, "checkpoint_context", map[string]any{"action": "save", "expected_revision": recovered.Checkpoint.Revision, "notes": notes}); !stale.IsError {
			t.Fatal("superseded run overwrote the handoff")
		}
	})
	t.Run("cancel_all_retains_bounded_receipts", func(t *testing.T) {
		f := newJobRuntimeFixture(t)
		tools, _ := f.run(f.conversation)
		var ids []string
		for range 4 {
			started := jobReceipt(t, f.call(tools, "Monitor", map[string]any{"command": "sleep 60; #" + strings.Repeat("x", 16000)}))
			if started.Job.Status != "running" {
				t.Fatal("monitor did not start")
			}
			ids = append(ids, started.Job.ID)
		}
		stopped := f.call(tools, "TaskStop", map[string]any{})
		if stopped.IsError {
			t.Fatalf("stop-all lost its receipts: %s", resultText(stopped))
		}
		var summary struct {
			Jobs []processObservation `json:"jobs"`
		}
		if err := json.Unmarshal([]byte(resultText(stopped)), &summary); err != nil {
			t.Fatal(err)
		}
		if len(summary.Jobs) != len(ids) {
			t.Fatal("stop-all omitted a cancelled process")
		}
		for _, id := range ids {
			output := jobReceipt(t, f.call(tools, "TaskOutput", map[string]any{"task_id": id}))
			if output.Job.Status != "cancelled" || output.Integrity != "verified" {
				t.Fatal("stop-all did not preserve terminal process evidence")
			}
		}
	})
	t.Run("bounded_binary_pages_and_output_limit", func(t *testing.T) {
		f := newJobRuntimeFixture(t)
		tools, _ := f.run(f.conversation)
		raw := f.call(tools, "Bash", map[string]any{"command": "python3 -c 'import sys; sys.stdout.buffer.write(bytes([1])*20000)'"})
		receipt := jobReceipt(t, raw)
		if raw.IsError || receipt.Job.Status != "completed" || !receipt.Truncated {
			t.Fatalf("bounded page not returned: %+v", receipt)
		}
		data := receipt.Output
		for receipt.Truncated {
			receipt = jobReceipt(t, f.call(tools, "TaskOutput", map[string]any{"task_id": receipt.Job.ID, "offset_bytes": receipt.NextOffset, "max_bytes": 65536}))
			data += receipt.Output
		}
		if data != strings.Repeat(string([]byte{1}), 20000) {
			t.Fatal("paging lost or duplicated raw output")
		}
		limited := jobReceipt(t, f.call(tools, "Bash", map[string]any{"command": "yes x", "timeout_ms": 10000}))
		if limited.Job.Status != "failed" || limited.Job.TerminationReason != "output_limit" || limited.Job.OutputBytes != executionOutputLimit || limited.Integrity != "verified" {
			t.Fatalf("output cap not enforced: %+v", limited)
		}
	})
	t.Run("cancellation_stops_descendants", func(t *testing.T) {
		f := newJobRuntimeFixture(t)
		tools, _ := f.run(f.conversation)
		process := jobReceipt(t, f.call(tools, "Bash", map[string]any{"command": "(sleep 2; printf SURVIVED > survived) & printf READY > ready; wait", "run_in_background": true, "timeout_ms": 10000}))
		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, err := os.Stat(filepath.Join(f.dir, "ready")); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("sandbox process never became ready")
			}
			time.Sleep(10 * time.Millisecond)
		}
		stopped := jobReceipt(t, f.call(tools, "TaskStop", map[string]any{"task_id": process.Job.ID}))
		if stopped.Job.Status != "cancelled" || stopped.Job.TerminationReason != "stopped" || !stopped.ReceiptPersisted {
			t.Fatalf("process did not stop: %+v", stopped)
		}
		time.Sleep(2100 * time.Millisecond)
		if _, err := os.Stat(filepath.Join(f.dir, "survived")); !os.IsNotExist(err) {
			t.Fatal("descendant survived cancellation")
		}
		control := jobReceipt(t, f.call(tools, "Bash", map[string]any{"command": "(sleep 0.01; printf SURVIVED > survived) & wait"}))
		data, err := os.ReadFile(filepath.Join(f.dir, "survived"))
		if control.Job.Status != "completed" || err != nil || string(data) != "SURVIVED" {
			t.Fatal("survivor marker positive control is invalid")
		}
	})
}

type jobLifecycleProvider struct {
	turn               int
	sawTerminalContext bool
}

func (p *jobLifecycleProvider) Complete(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return llm.Message{}, "", llm.Usage{}, fmt.Errorf("runtime fixture requires the streaming agent entrypoint")
}

func (p *jobLifecycleProvider) Stream(_ context.Context, request llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		p.turn++
		var events []llm.StreamEvent
		switch p.turn {
		case 1:
			events = []llm.StreamEvent{{Type: llm.SEToolUseStart, ToolID: "owned-command", ToolName: "Bash"}, {Type: llm.SEToolInputJSON, Text: `{"command":"sleep 1; printf COMPLETION_NOTICE","run_in_background":true,"timeout_ms":10000}`}, {Type: llm.SEMessageDelta, StopReason: "tool_use"}}
		case 2:
			events = []llm.StreamEvent{{Type: llm.SETextDelta, Text: "Waiting for the process."}, {Type: llm.SEMessageDelta, StopReason: "end_turn"}}
		case 3:
			var processes []processObservation
			for _, msg := range request.Messages {
				for _, block := range msg.Content {
					if idx := strings.Index(block.Text, runtimeStatusNoticePrefix); idx >= 0 {
						var state struct {
							Processes []processObservation `json:"processes"`
						}
						if json.Unmarshal([]byte(block.Text[idx+len(runtimeStatusNoticePrefix):]), &state) == nil && len(state.Processes) > 0 {
							processes = state.Processes
						}
					}
				}
			}
			if len(processes) != 1 || processes[0].Status != "completed" || !processes[0].ReceiptPersisted {
				yield(llm.StreamEvent{}, fmt.Errorf("agent resumed without authoritative terminal process context"))
				return
			}
			p.sawTerminalContext = true
			input, _ := json.Marshal(map[string]any{"task_id": processes[0].ID})
			events = []llm.StreamEvent{{Type: llm.SEToolUseStart, ToolID: "owned-output", ToolName: "TaskOutput"}, {Type: llm.SEToolInputJSON, Text: string(input)}, {Type: llm.SEMessageDelta, StopReason: "tool_use"}}
		case 4:
			var checkpoint *db.RunCheckpoint
			var jobs []processObservation
			for _, msg := range request.Messages {
				for _, block := range msg.Content {
					if idx := strings.Index(block.Text, runtimeStatusNoticePrefix); idx >= 0 {
						var state struct {
							Checkpoint *db.RunCheckpoint    `json:"checkpoint"`
							Processes  []processObservation `json:"processes"`
						}
						if json.Unmarshal([]byte(block.Text[idx+len(runtimeStatusNoticePrefix):]), &state) == nil && state.Checkpoint != nil {
							checkpoint = state.Checkpoint
							if len(state.Processes) > 0 {
								jobs = state.Processes
							}
						}
					}
				}
			}
			if checkpoint == nil || len(jobs) != 1 {
				yield(llm.StreamEvent{}, fmt.Errorf("missing host handoff revision"))
				return
			}
			input, _ := json.Marshal(map[string]any{"action": "save", "expected_revision": checkpoint.Revision, "notes": checkpointNotes{Summary: "Collected the owned process output; task verdict remains unverified.", Evidence: []string{jobs[0].ID}, Decisions: []string{}, Remaining: []string{}}})
			events = []llm.StreamEvent{{Type: llm.SEToolUseStart, ToolID: "owned-checkpoint", ToolName: "checkpoint_context"}, {Type: llm.SEToolInputJSON, Text: string(input)}, {Type: llm.SEMessageDelta, StopReason: "tool_use"}}
		case 5:
			events = []llm.StreamEvent{{Type: llm.SETextDelta, Text: "Process evidence and handoff are saved."}, {Type: llm.SEMessageDelta, StopReason: "end_turn"}}
		default:
			yield(llm.StreamEvent{}, fmt.Errorf("agent did not settle after collecting its process evidence"))
			return
		}
		for _, event := range events {
			if !yield(event, nil) {
				return
			}
		}
	}
}
