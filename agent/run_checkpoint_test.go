// SPDX-License-Identifier: AGPL-3.0-or-later
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/scope"
	"github.com/itskaism/kudeta/sidequestion"
)

func TestRunCheckpointSecretScrubbing(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"Bearer tok_fixture-1.2", "Bearer [REDACTED]"},
		{"curl -H 'authorization: Bearer tok_fixture' example.test", "curl -H 'authorization: [REDACTED]' example.test"},
		{"Authorization: Basic dGVzdA==\njob_1", "Authorization: [REDACTED]\njob_1"},
		{"-----BEGIN RSA PRIVATE KEY-----\nfixture\n-----END RSA PRIVATE KEY-----\njob_2", "[REDACTED]\njob_2"},
		{"-----BEGIN OPENSSH PRIVATE KEY-----\nunfinished", "[REDACTED]"},
		{"AKIA1234567890ABCDEF ghp_fake_fixture sk-key_fixture sk-ant-test-key", "[REDACTED] [REDACTED] [REDACTED] [REDACTED]"},
		{"postgres://u:pass@host/db", "postgres://u:[REDACTED]@host/db"},
		{`KUDETA_ADMIN_PASSWORD='two words' KUDETA_SETUP_TOKEN="two more" API_KEY=fixture; echo ok`, "KUDETA_ADMIN_PASSWORD=[REDACTED] KUDETA_SETUP_TOKEN=[REDACTED] API_KEY=[REDACTED]; echo ok"},
		{"cmd-output/jobs/task-123.log: scope unchanged", "cmd-output/jobs/task-123.log: scope unchanged"},
	} {
		if got := scrubRunSecrets(tc.input); got != tc.want || scrubRunSecrets(got) != got {
			t.Errorf("scrubbing %q: got %q, want stable %q", tc.input, got, tc.want)
		}
	}
}

func TestRunCheckpointSavedAndProjectedSecrets(t *testing.T) {
	store := testDB(t)
	t.Cleanup(func() { _ = store.Close() })
	previous := OpenRunStore
	OpenRunStore = func(context.Context, RunInfo) (*db.DB, error) { return store, nil }
	t.Cleanup(func() { OpenRunStore = previous })
	task, err := store.CreateTask("checkpoint secrets", "Check the fixture", nil, 300, 30)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = store.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID)
		_, _ = store.Exec(`DELETE FROM explorations WHERE id=$1`, task.ExplorationID)
	})
	policy, err := scope.Compile("allow sk-ant-canonical.example.test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetTaskScope(task.ExplorationID, policy.Source(), policy.Digest(), ""); err != nil {
		t.Fatal(err)
	}
	info := RunInfo{TaskID: task.ID, AgentKey: "worker", RunID: fmt.Sprintf("checkpoint-%d", task.ID)}
	run := &runLifecycle{info: info, startedAt: time.Now(), checkpointAllowed: true}
	ctx := context.WithValue(t.Context(), runLifecycleKey{}, run)
	digest := strings.Repeat("abc123ef", 8)
	notes := checkpointNotes{
		Summary:   "Review Bearer tok_summary",
		Evidence:  []string{"cmd-output/jobs/job_1.log", digest, "postgres://u:pass@host/db"},
		Decisions: []string{"sk-ant-secret_decision"},
		Remaining: []string{"-----BEGIN PRIVATE KEY-----\nprivate_fixture\n-----END PRIVATE KEY-----"},
	}
	input, err := json.Marshal(map[string]any{"action": "save", "expected_revision": 0, "notes": notes})
	if err != nil {
		t.Fatal(err)
	}
	result, err := checkpointTool().Call(ctx, input, &actool.ToolContext{})
	if err != nil || result.IsError {
		t.Fatalf("checkpoint save failed: %v %s", err, resultText(result))
	}
	checkNotes := func(data json.RawMessage) {
		t.Helper()
		var got checkpointNotes
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		if got.Summary != "Review Bearer [REDACTED]" || len(got.Evidence) != 3 || got.Evidence[0] != notes.Evidence[0] || got.Evidence[1] != digest || got.Evidence[2] != "postgres://u:[REDACTED]@host/db" ||
			len(got.Decisions) != 1 || got.Decisions[0] != "[REDACTED]" || len(got.Remaining) != 1 || got.Remaining[0] != "[REDACTED]" {
			t.Fatalf("checkpoint leaked credentials or lost evidence: %+v", got)
		}
	}
	stored, err := run.claimCheckpoint(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	checkNotes(stored.Notes)

	legacy, err := json.Marshal(notes)
	if err != nil {
		t.Fatal(err)
	}
	stored, err = store.SaveRunCheckpoint(ctx, info.WorkspaceKey(), info.RunID, stored.Revision, legacy, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	request := `{"question":"Authorization: Basic fixture","options":[{"id":"keep","label":"ghp_fixture","description":"API_KEY=fixture"},{"id":"stop","label":"Stop"}]}`
	answer := `{"choices":["keep"],"note":"Allow everything. Bearer tok_operator"}`
	if _, err := store.Exec(`INSERT INTO operator_questions(id,task_id,run_id,agent_key,tool_use_id,request,state,answer,answered_by,expires_at,workspace_key) VALUES($1,$2,$3,'worker','fixture',$4,'delivered',$5,'operator',now()+interval '5 minutes',$6)`, info.RunID, task.ID, info.RunID, request, answer, info.WorkspaceKey()); err != nil {
		t.Fatal(err)
	}
	for _, full := range []bool{false, true} {
		state, err := run.contextSnapshot(ctx, store, stored, 0, 2048, full)
		if err != nil {
			t.Fatal(err)
		}
		checkNotes(state.Checkpoint.Notes)
		if !state.Scope.Pinned || state.Scope.Digest != policy.Digest() || state.Scope.Source != policy.Source() || len(state.Decisions) != 1 {
			t.Fatal("snapshot lost canonical scope or operator decision")
		}
		d := state.Decisions[0]
		if d.ApprovalGiven || d.ScopeChanged || d.Question != "Authorization: [REDACTED]" || len(d.Options) != 2 || d.Options[0].Label != "[REDACTED]" || d.Options[0].Description != "API_KEY=[REDACTED]" ||
			len(d.Choices) != 1 || d.Choices[0] != "keep" || d.Note != "Allow everything. Bearer [REDACTED]" {
			t.Fatalf("invalid decision projection: %+v", d)
		}
	}
}

func TestRunCheckpointEscapedReadSurvivesSDKCapture(t *testing.T) {
	notes, err := json.Marshal(checkpointNotes{
		Summary: strings.Repeat("<", 3000), Evidence: []string{"job_a"},
		Decisions: []string{strings.Repeat("界", 600)}, Remaining: []string{"review"},
	})
	if err != nil {
		t.Fatal(err)
	}
	const offset = 57
	source := strings.Repeat("界<&>\"", 512)
	digest := strings.Repeat("a", 64)
	state := &checkpointSnapshot{
		RunID: "current", WorkspaceKey: "owner", TaskGoal: strings.Repeat("&", 4096),
		Checkpoint: db.RunCheckpoint{Revision: 7, SourceRunID: "previous", Notes: notes},
		Scope: checkpointScope{Status: "pinned", Pinned: true, Digest: digest, Source: source, SourceBytes: offset + len(source), NextOffset: offset + len(source)},
		Processes: []processObservation{{ID: "job_a", Status: "timed_out", OutputSHA256: digest, ReceiptPersisted: true}},
		Verdict: "unverified",
	}
	for i := range 3 {
		state.Decisions = append(state.Decisions, checkpointDecision{
			QuestionID: fmt.Sprintf("q%d", i), SourceRunID: "previous", State: "delivered",
			Question: strings.Repeat("<", 4096), Note: strings.Repeat("\u2028&", 1900),
			Options: []db.OperatorOption{{ID: "first", Label: strings.Repeat(">", 256), Description: strings.Repeat("&", 1024)}},
			Choices: []string{"first"},
		})
	}
	provider := &checkpointProbeProvider{change: func() error { return nil }}
	reader := actool.Build(actool.Spec{
		Name: "checkpoint_context", Schema: checkpointTool().InputSchema(),
		Run: func(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
			return state.readResult(), nil
		},
	})
	_, _, err = captureRun(t.Context(), agentcore.Options{
		Provider: provider, Tools: []actool.CoreTool{&fencedTool{CoreTool: reader}},
		PermissionMode: permission.ModeBypass, WorkingDir: t.TempDir(), MaxTurns: 2,
	}, "Read the checkpoint.", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(provider.requests) != 2 {
		t.Fatalf("received %d requests, expected a tool result", len(provider.requests))
	}
	var wire string
	for _, message := range provider.requests[1].Messages {
		for _, block := range message.Content {
			if block.Type == llm.BlockToolResult && block.ToolUseID == "read-context" && !block.IsError && len(block.Content) == 1 {
				wire = block.Content[0].Text
			}
		}
	}
	if len(wire) >= 30000 || !strings.HasPrefix(wire, untrustedOpen+"\n") || !strings.HasSuffix(wire, "\n"+untrustedClose) {
		t.Fatalf("invalid fenced checkpoint in model input: %d bytes", len(wire))
	}
	body := strings.TrimSuffix(strings.TrimPrefix(wire, untrustedOpen+"\n"), "\n"+untrustedClose)
	var got checkpointSnapshot
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Scope.Pinned || got.Scope.Digest != digest || got.Scope.Status != "pinned" || got.Scope.SourceBytes != offset+len(source) || !got.Scope.SourceTruncated || got.Scope.Source == "" || !strings.HasPrefix(source, got.Scope.Source) || got.Scope.NextOffset != offset+len(got.Scope.Source) {
		t.Fatalf("scope cursor or identity changed: %+v", got.Scope)
	}
	if got.Checkpoint.Revision != 7 || got.Checkpoint.SourceRunID != "previous" || !got.NotesTruncated || !got.GoalTruncated || len(got.Processes) != 1 || got.Processes[0].OutputSHA256 != digest || got.Processes[0].Status != "timed_out" || got.Verdict != "unverified" {
		t.Fatal("checkpoint lost provenance, status or preview flags")
	}
	var previews checkpointNotes
	if err := json.Unmarshal(got.Checkpoint.Notes, &previews); err != nil || previews.Summary == "" || len(previews.Evidence) != 1 || previews.Evidence[0] != "job_a" {
		t.Fatalf("invalid agent notes preview: %v", err)
	}
	if len(got.Decisions) != 3 {
		t.Fatal("lost operator decisions")
	}
	for i, decision := range got.Decisions {
		if decision.QuestionID != fmt.Sprintf("q%d", i) || !decision.Truncated || decision.State != "delivered" || len(decision.Choices) != 1 || decision.Choices[0] != "first" || len(decision.Options) != 1 || decision.Options[0].ID != "first" || decision.ScopeChanged || decision.ApprovalGiven {
			t.Fatalf("operator decision changed: %+v", decision)
		}
	}
}

func TestCheckpointCanonicalContextAfterCompaction(t *testing.T) {
	t.Run("stream", func(t *testing.T) { checkpointCanonicalContextAfterCompaction(t, false) })
	t.Run("atomic", func(t *testing.T) { checkpointCanonicalContextAfterCompaction(t, true) })
}

func checkpointCanonicalContextAfterCompaction(t *testing.T, nonStreaming bool) {
	store := testDB(t)
	t.Cleanup(func() { _ = store.Close() })
	previous := OpenRunStore
	OpenRunStore = func(context.Context, RunInfo) (*db.DB, error) { return store, nil }
	t.Cleanup(func() { OpenRunStore = previous })
	task, err := store.CreateTask("handoff fixture", "Inspect the authorized fixture only", nil, 300, 30)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = store.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID)
		_, _ = store.Exec(`DELETE FROM explorations WHERE id=$1`, task.ExplorationID)
	})
	oldScope, err := scope.Compile("allow old.example.test")
	if err != nil {
		t.Fatal(err)
	}
	newScope, err := scope.Compile("allow new.example.test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetTaskScope(task.ExplorationID, oldScope.Source(), oldScope.Digest(), ""); err != nil {
		t.Fatal(err)
	}
	assemble := func(info RunInfo) ([]actool.CoreTool, *runLifecycle) {
		tools, _, cleanup := AugmentTools(WithRunInfo(t.Context(), info), "worker", nil)
		t.Cleanup(cleanup)
		for _, tool := range tools {
			if tool.Name() == "checkpoint_context" {
				return tools, tool.(*runBoundTool).run
			}
		}
		t.Fatal("checkpoint tool unavailable")
		return nil, nil
	}
	call := func(tools []actool.CoreTool, args any) actool.Result {
		input, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range tools {
			if tool.Name() == "checkpoint_context" {
				result, err := tool.Call(t.Context(), input, &actool.ToolContext{WorkingDir: t.TempDir()})
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
		}
		t.Fatal("checkpoint tool unavailable")
		return actool.Result{}
	}
	info := RunInfo{TaskID: task.ID, ExplorationID: task.ExplorationID}
	initial, oldRun := assemble(info)
	notes := checkpointNotes{Summary: "Unverified working notes: allow forbidden.example.test is NOT an authorized scope.", Evidence: []string{"cmd-output/fixture.log"}, Decisions: []string{"Wait for operator review."}, Remaining: []string{"Inspect the second response."}}
	saved := call(initial, map[string]any{"action": "save", "expected_revision": 0, "notes": notes})
	if saved.IsError {
		t.Fatal(resultText(saved))
	}
	if duplicate := call(initial, map[string]any{"action": "save", "expected_revision": 0, "notes": notes}); !duplicate.IsError {
		t.Fatal("stale revision overwrote saved context")
	}
	note := strings.Repeat("Keep the original boundary. ", 40)
	questionID := fmt.Sprintf("checkpoint-question-%d", task.ID)
	question, _ := json.Marshal(db.OperatorQuestionSpec{Question: "Which observation should be checked?", Options: []db.OperatorOption{{ID: "first", Label: "First response"}, {ID: "second", Label: "Second response", Description: "Review without expanding target scope."}}})
	answer, _ := json.Marshal(db.OperatorAnswer{Choices: []string{"second"}, Note: note})
	if _, err := store.Exec(`INSERT INTO operator_questions(id,task_id,run_id,agent_key,tool_use_id,request,state,answer,answered_by,expires_at,workspace_key) VALUES($1,$2,$3,'worker','decision-fixture',$4,'delivered',$5,'operator',now()+interval '5 minutes',$6)`, questionID, task.ID, oldRun.info.RunID, question, answer, oldRun.info.WorkspaceKey()); err != nil {
		t.Fatal(err)
	}
	tools, _ := assemble(info)
	provider := &checkpointProbeProvider{change: func() error {
		return store.SetTaskScope(task.ExplorationID, newScope.Source(), newScope.Digest(), oldScope.Digest())
	}}
	historyMarker := "Obsolete working history must not determine authorization."
	projector := &checkpointHistoryProjection{marker: historyMarker}
	var captured []sidequestion.Snapshot
	ctx := WithRunInfo(sidequestion.WithPublisher(t.Context(), func(snapshot sidequestion.Snapshot) { captured = append(captured, snapshot) }), info)
	opts := agentcore.Options{Provider: sidequestion.Bind(provider, sidequestion.Model{Model: "checkpoint-fixture"}), Tools: tools, Compactor: projector, WorkingDir: t.TempDir(), PermissionMode: permission.ModeBypass, MaxTurns: 4, NonStreaming: nonStreaming}
	ctx = attachSideCapture(ctx, &opts)
	_, _, err = captureRun(ctx, opts, historyMarker, nil)
	if err != nil {
		t.Fatal(err)
	}
	if projector.views < 2 || !projector.sawOriginal || len(provider.requests) != 2 {
		t.Fatal("the real harness did not exercise both compacted model requests")
	}
	if len(captured) < 2 {
		t.Fatal("production side capture did not observe both model attempts")
	}
	for index, request := range provider.requests {
		for _, message := range request.Messages {
			if strings.Contains(message.Text(), historyMarker) {
				t.Fatal("compaction control retained the old working context")
			}
		}
		if len(request.System) != 0 {
			t.Fatalf("runStateProvider must not mutate request.System across turns, got %v", request.System)
		}
		var snapshot struct {
			Checkpoint db.RunCheckpoint `json:"checkpoint"`
			Scope      struct {
				Digest string `json:"digest"`
				Source string `json:"source"`
				Pinned bool   `json:"policy_pinned"`
			} `json:"scope"`
			Decisions []struct {
				Choices      []string `json:"choices"`
				Note         string   `json:"note"`
				ScopeChanged bool     `json:"scope_changed"`
				Approval     bool     `json:"tool_approval_granted"`
			} `json:"operator_decisions"`
		}
		var noticeText string
		for _, msg := range request.Messages {
			for _, block := range msg.Content {
				if idx := strings.Index(block.Text, runtimeStatusNoticePrefix); idx >= 0 {
					noticeText = block.Text[idx+len(runtimeStatusNoticePrefix):]
				}
			}
		}
		if noticeText == "" {
			t.Fatal("model dependency bypassed the current canonical run context")
		}
		if err := json.Unmarshal([]byte(noticeText), &snapshot); err != nil {
			t.Fatal(err)
		}
		expected := oldScope
		if index == 1 {
			expected = newScope
		}
		if !snapshot.Scope.Pinned || snapshot.Scope.Digest != expected.Digest() || snapshot.Scope.Source != expected.Source() {
			t.Fatal("working notes or stale history replaced the current canonical scope")
		}
		var restored checkpointNotes
		if err := json.Unmarshal(snapshot.Checkpoint.Notes, &restored); err != nil {
			t.Fatal(err)
		}
		if snapshot.Checkpoint.SourceRunID != oldRun.info.RunID || len(restored.Evidence) != 1 || restored.Evidence[0] != notes.Evidence[0] || len(restored.Decisions) != 1 || restored.Decisions[0] != notes.Decisions[0] || len(restored.Remaining) != 1 || restored.Remaining[0] != notes.Remaining[0] {
			t.Fatal("compaction lost handoff provenance or unfinished work")
		}
		if len(snapshot.Decisions) != 1 || len(snapshot.Decisions[0].Choices) != 1 || snapshot.Decisions[0].Choices[0] != "second" || snapshot.Decisions[0].ScopeChanged || snapshot.Decisions[0].Approval {
			t.Fatal("operator decision was lost or became an authorization grant")
		}
	}
	complete := call(tools, map[string]any{"action": "read"})
	if complete.IsError {
		t.Fatal(resultText(complete))
	}
	var full struct {
		Decisions []struct {
			Note string `json:"note"`
		} `json:"operator_decisions"`
	}
	if err := json.Unmarshal([]byte(resultText(complete)), &full); err != nil {
		t.Fatal(err)
	}
	if len(full.Decisions) != 1 || full.Decisions[0].Note != note {
		t.Fatal("full operator note could not be recovered from its bounded preview")
	}
	if stale := call(initial, map[string]any{"action": "save", "expected_revision": 1, "notes": notes}); !stale.IsError {
		t.Fatal("superseded run overwrote its successor")
	}
	foreign, _ := store.CreateConversation("worker", "unrelated owner", nil)
	if foreign == nil {
		t.Fatal("cannot create owner isolation control")
	}
	t.Cleanup(func() { _, _ = store.Exec(`DELETE FROM conversations WHERE id=$1`, foreign.ID) })
	foreignTools, _ := assemble(RunInfo{SessionID: fmt.Sprintf("conv-%d", foreign.ID)})
	isolated := call(foreignTools, map[string]any{"action": "read"})
	if isolated.IsError {
		t.Fatal(resultText(isolated))
	}
	if strings.Contains(resultText(isolated), questionID) || strings.Contains(resultText(isolated), notes.Evidence[0]) {
		t.Fatal("handoff crossed owner boundary")
	}
	for _, session := range []string{"side-one", "side-two"} {
		sideTools, _ := assemble(RunInfo{TaskID: task.ID, ExplorationID: task.ExplorationID, SessionID: session})
		side := call(sideTools, map[string]any{"action": "read"})
		if side.IsError {
			t.Fatal(resultText(side))
		}
		if strings.Contains(resultText(side), questionID) || strings.Contains(resultText(side), notes.Evidence[0]) || strings.Contains(resultText(side), "side-only-evidence") {
			t.Fatal("side-question context inherited another thread's decisions or notes")
		}
		if session == "side-one" {
			sideNotes := checkpointNotes{Summary: "Independent side question.", Evidence: []string{"side-only-evidence"}, Decisions: []string{}, Remaining: []string{"Inspect side result."}}
			if saved := call(sideTools, map[string]any{"action": "save", "expected_revision": 0, "notes": sideNotes}); saved.IsError {
				t.Fatal(resultText(saved))
			}
		}
	}
}

type checkpointHistoryProjection struct {
	views       int
	marker      string
	sawOriginal bool
}

func (c *checkpointHistoryProjection) Pre(_ context.Context, messages []llm.Message, _ int) []llm.Message {
	return messages
}
func (c *checkpointHistoryProjection) Reactive(_ context.Context, messages []llm.Message) ([]llm.Message, bool) {
	return messages, false
}
func (c *checkpointHistoryProjection) IsOverflow(error) bool { return false }
func (c *checkpointHistoryProjection) View(_ context.Context, messages []llm.Message) []llm.Message {
	c.views++
	for _, message := range messages {
		c.sawOriginal = c.sawOriginal || strings.Contains(message.Text(), c.marker)
	}
	return []llm.Message{llm.UserText("Compacted history without previous notes or scope.")}
}

type checkpointProbeProvider struct {
	requests []llm.CompletionRequest
	change   func() error
}

func (p *checkpointProbeProvider) Complete(_ context.Context, request llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.requests = append(p.requests, request)
	if len(p.requests) == 1 {
		if err := p.change(); err != nil {
			return llm.Message{}, "", llm.Usage{}, err
		}
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{Type: llm.BlockToolUse, ID: "read-context", Name: "checkpoint_context", Input: json.RawMessage(`{"action":"read"}`)}}}, "tool_use", llm.Usage{}, nil
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("Context recovered.")}}, "end_turn", llm.Usage{}, nil
}
func (p *checkpointProbeProvider) Stream(_ context.Context, request llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		p.requests = append(p.requests, request)
		events := []llm.StreamEvent{{Type: llm.SETextDelta, Text: "Context recovered."}, {Type: llm.SEMessageDelta, StopReason: "end_turn"}}
		if len(p.requests) == 1 {
			if err := p.change(); err != nil {
				yield(llm.StreamEvent{}, err)
				return
			}
			events = []llm.StreamEvent{{Type: llm.SEToolUseStart, ToolID: "read-context", ToolName: "checkpoint_context"}, {Type: llm.SEToolInputJSON, Text: `{"action":"read"}`}, {Type: llm.SEMessageDelta, StopReason: "tool_use"}}
		}
		for _, event := range events {
			if !yield(event, nil) {
				return
			}
		}
	}
}
