// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/intercept"
	"github.com/itskaism/kudeta/llmrec"
	"github.com/itskaism/kudeta/traffic"
)

type retestProvider struct {
	complete func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error)
}

func (p retestProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return p.complete(ctx, req)
}

func (p retestProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		yield(llm.StreamEvent{}, errors.New("test expects non-streaming"))
	}
}

// newRetestServer opens the test database, seeds the retester and wires tool
// augmentation to the session-bound retest tools.
func newRetestServer(t *testing.T) (*Server, int64) {
	t.Helper()
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skip("test postgres not configured")
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{
		ctx: ctx, m: &Manager{pg: pg, dir: dir, tasks: map[string]*Task{}},
		chatBusy: map[string]bool{}, chatCancel: map[string]context.CancelCauseFunc{},
	}
	tr, err := traffic.Open(filepath.Join(dir, "traffic"), ":0")
	if err != nil {
		t.Fatal(err)
	}
	s.m.traffic = tr
	if err := s.seedFindingRetester(); err != nil {
		t.Fatal(err)
	}
	task, err := pg.CreateTask("retest evidence", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	findingID, err := pg.AddFinding(task.ID, 0, "retest-server", "retest test", "high", "summary", "original proof", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	oldAugment, oldResolve, oldPrompt := agent.ToolAugment, agent.ToolResolve, agent.PromptOverride
	oldRunStore := agent.OpenRunStore
	agent.OpenRunStore = func(context.Context, agent.RunInfo) (*db.DB, error) { return pg, nil }
	agent.ToolAugment = func(context.Context, string) ([]actool.CoreTool, agent.DeferredInfo, func()) {
		return s.findingRetestTools(), agent.DeferredInfo{}, func() {}
	}
	agent.ToolResolve = nil
	agent.PromptOverride = func(string) (string, bool) { return agent.RetesterDefaultPrompt, true }
	t.Cleanup(func() {
		cancel()
		waitRetestIdle(t, s)
		agent.ToolAugment, agent.ToolResolve, agent.PromptOverride = oldAugment, oldResolve, oldPrompt
		agent.OpenRunStore = oldRunStore
		_, _ = pg.Exec(`DELETE FROM conversations WHERE id IN (SELECT conversation_id FROM finding_retests WHERE finding_id=$1)`, findingID)
		_, _ = pg.DeleteFinding(findingID)
		_ = pg.DeleteTask(task.ID)
		_ = tr.Close()
		pg.Close()
	})
	return s, findingID
}

func setRetestProvider(s *Server, p retestProvider) {
	s.chatAgent = agent.NewChatAgent(p, "test", s.m.dir, nil, 10000)
	s.chatAgent.SetNonStreaming(func() bool { return true })
}

func retestRequest(handler http.HandlerFunc, method string, id int64, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/", strings.NewReader(body))
	r.SetPathValue("id", strconv.FormatInt(id, 10))
	recorder := httptest.NewRecorder()
	handler(recorder, r)
	return recorder
}

func waitRetestIdle(t *testing.T, s *Server) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		s.chatMu.Lock()
		busy := len(s.chatBusy)
		s.chatMu.Unlock()
		if busy == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("conversation did not become idle")
}

func TestRetestActiveStatusLifecycle(t *testing.T) {
	s, findingID := newRetestServer(t)
	check := func(want string, conversationID int64) {
		t.Helper()
		w := retestRequest(s.listActiveFindingRetests, http.MethodGet, 0, "")
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		var body struct {
			Retests []db.ActiveFindingRetest `json:"retests"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		var matches []db.ActiveFindingRetest
		for _, item := range body.Retests {
			if item.FindingID == findingID {
				matches = append(matches, item)
			}
		}
		switch want {
		case "":
			if len(matches) != 0 {
				t.Fatalf("terminal retest still active: %+v", matches)
			}
		default:
			if len(matches) != 1 || matches[0].Status != want || matches[0].ConversationID != conversationID {
				t.Fatalf("active=%+v want status=%s conversation=%d", matches, want, conversationID)
			}
		}
		for _, field := range []string{`"snapshot"`, `"evidence"`, `"notes"`, `"summary"`} {
			if strings.Contains(w.Body.String(), field) {
				t.Fatalf("status response leaks %s", field)
			}
		}
	}
	check("", 0)
	for _, terminal := range []string{"completed", "failed", "stopped"} {
		retest, conversation, _, err := s.m.pg.CreateFindingRetest(t.Context(), findingID, "private notes")
		if err != nil {
			t.Fatal(err)
		}
		check("pending", conversation.ID)
		if _, err := s.m.pg.StartFindingRetest(t.Context(), retest.ID); err != nil {
			t.Fatal(err)
		}
		check("running", conversation.ID)
		if terminal == "completed" {
			if err := s.m.pg.RecordFindingRetestResult(t.Context(), conversation.ID, db.FindingRetestResult{Verdict: "inconclusive", Summary: "summary", Evidence: "proof"}); err != nil {
				t.Fatal(err)
			}
			check("running", conversation.ID) // staged until the turn ends
		}
		if err := s.m.pg.FinishFindingRetest(retest.ID, terminal, ""); err != nil {
			t.Fatal(err)
		}
		check("", 0)
	}
}

func TestRetestConversationToolsAndDuplicateStart(t *testing.T) {
	s, findingID := newRetestServer(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	setRetestProvider(s, retestProvider{complete: func(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		n := calls.Add(1)
		if n == 1 {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return llm.Message{}, "", llm.Usage{}, ctx.Err()
			}
		}
		name, input := "get_finding_retest_context", `{}`
		if n == 2 {
			serialized, _ := json.Marshal(req.Messages)
			if !bytes.Contains(serialized, []byte("original proof")) {
				t.Error("agent did not receive the source evidence")
			}
			name = "record_finding_retest_result"
			input = `{"verdict":"inconclusive","summary":"missing test login state","evidence":"checked the original evidence; no valid login state is currently available, so the fix status cannot be confirmed."}`
		}
		if n > 2 {
			return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("retest conclusion saved")}}, "end_turn", llm.Usage{}, nil
		}
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{Type: llm.BlockToolUse, ID: strconv.Itoa(int(n)), Name: name, Input: json.RawMessage(input)}}}, "tool_use", llm.Usage{}, nil
	}})
	w := retestRequest(s.startFindingRetest, "POST", findingID, `{"notes":"only verify the original interface"}`)
	if w.Code != 202 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("provider not called")
	}
	duplicate := retestRequest(s.startFindingRetest, "POST", findingID, `{}`)
	if duplicate.Code != 200 || !strings.Contains(duplicate.Body.String(), `"created":false`) {
		t.Fatalf("duplicate: %d %s", duplicate.Code, duplicate.Body)
	}
	close(release)
	waitRetestIdle(t, s)
	rows, err := s.m.pg.ListFindingRetests(findingID)
	if err != nil || len(rows) != 1 || rows[0].Status != "completed" || rows[0].Verdict != "inconclusive" {
		t.Fatalf("history=%+v err=%v", rows, err)
	}
	finding, _ := s.m.pg.GetFinding(findingID)
	if finding.Status != db.FindingPending || finding.Evidence != "original proof" {
		t.Fatal("source finding modified")
	}
	listing := retestRequest(s.listFindingRetests, "GET", findingID, "")
	if listing.Code != 200 || strings.Contains(listing.Body.String(), `"snapshot"`) {
		t.Fatalf("history: %d %s", listing.Code, listing.Body)
	}
	result, err := retestToolJSON(t, s, *rows[0].ConversationID, "record_finding_retest_result", map[string]any{
		"verdict": "inconclusive", "summary": "bad overwrite", "evidence": "bad",
	})
	if err != nil || !result.IsError {
		t.Fatal("sealed result accepted", result, err)
	}
	sealed, err := s.m.pg.GetFindingRetest(rows[0].ID)
	if err != nil || sealed == nil || sealed.Summary != rows[0].Summary || sealed.Evidence != rows[0].Evidence {
		t.Fatalf("sealed result changed: %+v err=%v", sealed, err)
	}
}

// TestRetestUsageAttributedToOwningTask pins the billing association for
// retester runs: a conversation session id ("conv-N") encodes neither a task
// nor a lane, so the turn must bind both before any model call. The recorder
// wraps the fake provider while the real chat agent, tools and PostgreSQL
// ledger persist what an operator bills from.
func TestRetestUsageAttributedToOwningTask(t *testing.T) {
	s, findingID := newRetestServer(t)
	if err := s.m.pg.EnsureLLMUsageTable(); err != nil {
		t.Fatalf("ensure llm_usage: %v", err)
	}
	if err := s.m.pg.EnsureLLMRecordsTable(); err != nil {
		t.Fatalf("ensure llm_records: %v", err)
	}
	finding, err := s.m.pg.GetFinding(findingID)
	if err != nil || finding == nil || finding.TaskID == nil {
		t.Fatalf("fixture finding: %+v err=%v", finding, err)
	}
	owning := strconv.FormatInt(*finding.TaskID, 10)
	unrelated, err := s.m.pg.CreateTask("retest billing unrelated", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.m.pg.Exec(`DELETE FROM llm_usage WHERE task_id=$1`, owning)
		_, _ = s.m.pg.Exec(`DELETE FROM llm_records WHERE task_id=$1`, owning)
		_ = s.m.pg.DeleteTask(unrelated.ID)
	})

	var n atomic.Int32
	budgets := make([]int, 0, 2)
	provider := llmrec.Wrap(retestProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		budgets = append(budgets, req.MaxTokens)
		if n.Add(1) == 1 {
			input := `{"verdict":"inconclusive","summary":"needs a valid login state","evidence":"reviewed the original evidence; no valid login state was available"}`
			return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{
				Type: llm.BlockToolUse, ID: "1", Name: "record_finding_retest_result", Input: json.RawMessage(input),
			}}}, "tool_use", llm.Usage{InputTokens: 5, OutputTokens: 2}, nil
		}
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("retest conclusion saved")}},
			"end_turn", llm.Usage{InputTokens: 5, OutputTokens: 2}, nil
	}}, s.m.pg, "retest-billing-test", "retest-billing-profile", "", "", func() bool { return true })
	chatAgent := agent.NewChatAgent(provider, "test", s.m.dir,
		transcript.NewStore(filepath.Join(s.m.dir, "transcripts")), 10000)
	chatAgent.SetNonStreaming(func() bool { return true })
	s.chatAgent = chatAgent

	w := retestRequest(s.startFindingRetest, "POST", findingID, `{}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var launch struct {
		Retest db.FindingRetest `json:"retest"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &launch); err != nil {
		t.Fatal(err)
	}
	if launch.Retest.ConversationID == nil {
		t.Fatal("retest has no conversation")
	}
	session := s.convBusyKey(*launch.Retest.ConversationID)
	waitRetestIdle(t, s)
	calls := int(n.Load())
	if calls < 2 {
		t.Fatal("the retest did not execute its verdict tool and subsequent model response")
	}

	usageRows, err := s.m.pg.Query(`SELECT task_id, worker, input_tokens, output_tokens FROM llm_usage WHERE task_id=$1 ORDER BY id`, owning)
	if err != nil {
		t.Fatal(err)
	}
	usageCalls, inputTokens, outputTokens := 0, 0, 0
	for usageRows.Next() {
		var taskID, worker sql.NullString
		var in, out int
		if err := usageRows.Scan(&taskID, &worker, &in, &out); err != nil {
			t.Fatal(err)
		}
		usageCalls++
		inputTokens += in
		outputTokens += out
		if taskID.String != owning {
			t.Errorf("usage task=%q want %q", taskID.String, owning)
		}
		if worker.String != db.FindingRetestAgentKey {
			t.Errorf("usage worker=%q want %q", worker.String, db.FindingRetestAgentKey)
		}
	}
	if err := usageRows.Err(); err != nil {
		t.Fatal(err)
	}
	usageRows.Close()
	if usageCalls != calls || inputTokens != 5*calls || outputTokens != 2*calls {
		t.Fatalf("usage rows=%d in=%d out=%d; observed provider calls=%d at 5/2 tokens each", usageCalls, inputTokens, outputTokens, calls)
	}
	var unrelatedCalls int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM llm_usage WHERE task_id=$1`, strconv.FormatInt(unrelated.ID, 10)).Scan(&unrelatedCalls); err != nil {
		t.Fatal(err)
	}
	if unrelatedCalls != 0 {
		t.Fatalf("%d usage rows allocated to unrelated task", unrelatedCalls)
	}

	recordRows, err := s.m.pg.Query(`SELECT session_id, task_id, worker, input_tokens, output_tokens FROM llm_records WHERE task_id=$1 ORDER BY id`, owning)
	if err != nil {
		t.Fatal(err)
	}
	recordCalls := 0
	for recordRows.Next() {
		var sessionID, taskID, worker sql.NullString
		var in, out int
		if err := recordRows.Scan(&sessionID, &taskID, &worker, &in, &out); err != nil {
			t.Fatal(err)
		}
		recordCalls++
		if sessionID.String != session {
			t.Errorf("record session=%q want %q", sessionID.String, session)
		}
		if taskID.String != owning {
			t.Errorf("record task=%q want %q", taskID.String, owning)
		}
		if worker.String != db.FindingRetestAgentKey {
			t.Errorf("record worker=%q want %q", worker.String, db.FindingRetestAgentKey)
		}
	}
	if err := recordRows.Err(); err != nil {
		t.Fatal(err)
	}
	recordRows.Close()
	if recordCalls != calls {
		t.Fatalf("record rows=%d want %d", recordCalls, calls)
	}
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM llm_records WHERE task_id=$1`, strconv.FormatInt(unrelated.ID, 10)).Scan(&unrelatedCalls); err != nil {
		t.Fatal(err)
	}
	if unrelatedCalls != 0 {
		t.Fatalf("%d records allocated to unrelated task", unrelatedCalls)
	}

	for i, budget := range budgets {
		if budget != 8192 {
			t.Errorf("call %d max_tokens=%d want retester child cap 8192", i, budget)
		}
	}
	rows, err := s.m.pg.ListFindingRetests(findingID)
	if err != nil || len(rows) != 1 || rows[0].Status != "completed" || rows[0].Verdict != "inconclusive" {
		t.Fatalf("retest=%+v err=%v", rows, err)
	}
}

func TestRetestStopFailureAndMissingVerdict(t *testing.T) {
	for _, mode := range []string{"stop", "failure", "no_verdict"} {
		t.Run(mode, func(t *testing.T) {
			s, findingID := newRetestServer(t)
			setRetestProvider(s, retestProvider{complete: func(ctx context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
				switch mode {
				case "stop":
					<-ctx.Done()
					return llm.Message{}, "", llm.Usage{}, ctx.Err()
				case "failure":
					return llm.Message{}, "", llm.Usage{}, errors.New("test model failed")
				}
				return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("conclusion not saved")}}, "end_turn", llm.Usage{}, nil
			}})
			w := retestRequest(s.startFindingRetest, "POST", findingID, `{}`)
			if w.Code != 202 {
				t.Fatalf("create: %d %s", w.Code, w.Body)
			}
			if mode == "stop" {
				var body struct {
					Retest db.FindingRetest `json:"retest"`
				}
				_ = json.Unmarshal(w.Body.Bytes(), &body)
				stop := retestRequest(s.pgStopConversation, "POST", *body.Retest.ConversationID, `{}`)
				if stop.Code != 200 || !strings.Contains(stop.Body.String(), "stopping") {
					t.Fatalf("immediate stop: %d %s", stop.Code, stop.Body)
				}
			}
			waitRetestIdle(t, s)
			rows, _ := s.m.pg.ListFindingRetests(findingID)
			want := "failed"
			if mode == "stop" {
				want = "stopped"
			}
			if len(rows) != 1 || rows[0].Status != want || rows[0].Error == "" {
				actual, _ := json.Marshal(rows)
				t.Fatalf("expected %s: %s", want, actual)
			}
		})
	}
}

// captureRetest issues one real HTTP request and stores it through the same
// gateway observer entry point the execution boundary uses.
func captureRetest(t *testing.T, s *Server, retestID, taskID int64, target string) string {
	t.Helper()
	resp, err := http.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	id, err := s.m.traffic.RecordObserved(traffic.ObservedExchange{
		Method: http.MethodGet, URL: target, Status: resp.StatusCode,
		RequestHeaders: http.Header{}, ResponseHeaders: resp.Header.Clone(),
		ResponseBody: body, CapturedAt: now,
	}, traffic.ExchangeSource{TaskID: taskID, RetestID: retestID, CapturedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func retestTool(s *Server, name string) actool.CoreTool {
	for _, tool := range s.findingRetestTools() {
		if tool.Name() == name {
			return tool
		}
	}
	return nil
}

func retestToolJSON(t *testing.T, s *Server, convID int64, name string, payload any) (actool.Result, error) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return retestTool(s, name).Call(intercept.WithConvID(t.Context(), convID), raw, nil)
}

func TestRetestFixedReceiptUpdatesFinding(t *testing.T) {
	s, findingID := newRetestServer(t)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("mode") == "vuln" {
			w.WriteHeader(500)
			fmt.Fprint(w, "database error")
			return
		}
		fmt.Fprint(w, "ok")
	}))
	defer target.Close()
	finding, _ := s.m.pg.GetFinding(findingID)
	if finding == nil || finding.TaskID == nil {
		t.Fatal("fixture finding has no task")
	}
	retest, conv, _, err := s.m.pg.CreateFindingRetest(t.Context(), findingID, "")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.m.pg.StartFindingRetest(t.Context(), retest.ID); err != nil || !ok {
		t.Fatal(err)
	}
	proof := captureRetest(t, s, retest.ID, *finding.TaskID, target.URL+"/item?mode=vuln")
	baseline := captureRetest(t, s, retest.ID, *finding.TaskID, target.URL+"/item?mode=ok")

	listing, err := retestToolJSON(t, s, conv.ID, "list_retest_traffic", map[string]any{})
	if err != nil || listing.IsError {
		t.Fatalf("list: %v %+v", err, listing)
	}
	one, err := retestToolJSON(t, s, conv.ID, "get_retest_traffic", map[string]any{"traffic_id": proof})
	if err != nil || one.IsError {
		t.Fatalf("get: %v %+v", err, one)
	}
	payload := map[string]any{
		"verdict": "fixed", "summary": "trigger gone, control healthy", "evidence": "real requests",
		"proof_refs": []any{map[string]any{"traffic_id": proof, "assertions": map[string]any{
			"status": []int{500}, "body_contains": []string{"error"}, "body_not_contains": []string{"fixed"},
		}}},
		"baseline_refs": []any{map[string]any{"traffic_id": baseline, "assertions": map[string]any{
			"status": []int{200}, "body_contains": []string{"ok"},
		}}},
	}
	result, err := retestToolJSON(t, s, conv.ID, "record_finding_retest_result", payload)
	if err != nil || result.IsError {
		t.Fatalf("record: %v %+v", err, result)
	}
	// A retried identical record is idempotent while the run is still running.
	again, err := retestToolJSON(t, s, conv.ID, "record_finding_retest_result", payload)
	if err != nil || again.IsError {
		t.Fatalf("replay: %v %+v", err, again)
	}
	if err := s.m.pg.FinishFindingRetest(retest.ID, "completed", ""); err != nil {
		t.Fatal(err)
	}
	finding, err = s.m.pg.GetFinding(findingID)
	if err != nil || finding.Status != db.FindingPending || finding.VerificationState != db.VerificationFixed {
		t.Fatalf("fixed verification, triage untouched: %+v %v", finding, err)
	}
	if finding.Evidence != "original proof" {
		t.Fatal("original evidence overwritten")
	}
}

func TestRetestRejectsProseStaleAndContradictoryRefs(t *testing.T) {
	s, findingID := newRetestServer(t)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "ok")
	}))
	defer target.Close()
	finding, _ := s.m.pg.GetFinding(findingID)

	// One finished retest owns the stale capture.
	stale, _, _, err := s.m.pg.CreateFindingRetest(t.Context(), findingID, "old")
	if err != nil {
		t.Fatal(err)
	}
	staleID := captureRetest(t, s, stale.ID, *finding.TaskID, target.URL)
	if err := s.m.pg.FinishFindingRetest(stale.ID, "stopped", "old run"); err != nil {
		t.Fatal(err)
	}
	current, conv, _, err := s.m.pg.CreateFindingRetest(t.Context(), findingID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.StartFindingRetest(t.Context(), current.ID); err != nil {
		t.Fatal(err)
	}
	fresh := captureRetest(t, s, current.ID, *finding.TaskID, target.URL)
	freshBase := captureRetest(t, s, current.ID, *finding.TaskID, target.URL)

	// prose-only reproduced is rejected.
	result, _ := retestToolJSON(t, s, conv.ID, "record_finding_retest_result", map[string]any{
		"verdict": "reproduced", "summary": "looks broken", "evidence": "prose",
	})
	if !result.IsError {
		t.Fatal("prose-only reproduced accepted")
	}
	// a capture from an older retest is stale for the current one.
	result, _ = retestToolJSON(t, s, conv.ID, "record_finding_retest_result", map[string]any{
		"verdict": "reproduced", "summary": "s", "evidence": "e",
		"proof_refs":    []any{map[string]any{"traffic_id": staleID, "assertions": map[string]any{"status": []int{200}}}},
		"baseline_refs": []any{map[string]any{"traffic_id": freshBase, "assertions": map[string]any{"status": []int{200}}}},
	})
	if !result.IsError {
		t.Fatalf("cross-retest accepted: %+v", result.Flatten())
	}
	// contradictory role reuse in the current retest.
	result, _ = retestToolJSON(t, s, conv.ID, "record_finding_retest_result", map[string]any{
		"verdict": "fixed", "summary": "s", "evidence": "e",
		"proof_refs":    []any{map[string]any{"traffic_id": fresh, "assertions": map[string]any{"status_not": []int{500}}}},
		"baseline_refs": []any{map[string]any{"traffic_id": fresh, "assertions": map[string]any{"status": []int{200}}}},
	})
	if !result.IsError {
		t.Fatalf("role reuse accepted: %+v", result.Flatten())
	}
	// A reproduced control on another path is rejected.
	wrongPath := captureRetest(t, s, current.ID, *finding.TaskID, target.URL+"/other")
	result, _ = retestToolJSON(t, s, conv.ID, "record_finding_retest_result", map[string]any{
		"verdict": "reproduced", "summary": "s", "evidence": "e",
		"proof_refs":    []any{map[string]any{"traffic_id": fresh, "assertions": map[string]any{"status": []int{200}}}},
		"baseline_refs": []any{map[string]any{"traffic_id": wrongPath, "assertions": map[string]any{"status": []int{200}}}},
	})
	if !result.IsError {
		t.Fatalf("reproduced accepted unrelated path: %+v", result.Flatten())
	}
	// fresh proof plus a distinct healthy control from the current retest is accepted.
	result, _ = retestToolJSON(t, s, conv.ID, "record_finding_retest_result", map[string]any{
		"verdict": "reproduced", "summary": "s", "evidence": "e",
		"proof_refs":    []any{map[string]any{"traffic_id": fresh, "assertions": map[string]any{"status": []int{200}}}},
		"baseline_refs": []any{map[string]any{"traffic_id": freshBase, "assertions": map[string]any{"status": []int{200}}}},
	})
	if result.IsError {
		t.Fatalf("fresh proof rejected: %+v", result.Flatten())
	}
}

func TestRetestInconclusiveAndFailureDoNotConfirm(t *testing.T) {
	s, findingID := newRetestServer(t)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("mode") == "vuln" {
			w.WriteHeader(500)
			fmt.Fprint(w, "error")
			return
		}
		fmt.Fprint(w, "ok")
	}))
	defer target.Close()
	finding, _ := s.m.pg.GetFinding(findingID)
	retest, conv, _, err := s.m.pg.CreateFindingRetest(t.Context(), findingID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.StartFindingRetest(t.Context(), retest.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := retestToolJSON(t, s, conv.ID, "record_finding_retest_result", map[string]any{
		"verdict": "inconclusive", "summary": "no login state", "evidence": "checked context",
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.FinishFindingRetest(retest.ID, "completed", ""); err != nil {
		t.Fatal(err)
	}
	finding, _ = s.m.pg.GetFinding(findingID)
	if finding.Status != db.FindingPending || finding.VerificationState != db.VerificationInconclusive || finding.VerifiedAt != nil {
		t.Fatalf("inconclusive promoted: %+v", finding)
	}

	second, secondConv, _, err := s.m.pg.CreateFindingRetest(t.Context(), findingID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.pg.StartFindingRetest(t.Context(), second.ID); err != nil {
		t.Fatal(err)
	}
	proof := captureRetest(t, s, second.ID, *finding.TaskID, target.URL+"/item?mode=vuln")
	baseline := captureRetest(t, s, second.ID, *finding.TaskID, target.URL+"/item?mode=ok")
	if _, err := retestToolJSON(t, s, secondConv.ID, "record_finding_retest_result", map[string]any{
		"verdict": "fixed", "summary": "s", "evidence": "e",
		"proof_refs":    []any{map[string]any{"traffic_id": proof, "assertions": map[string]any{"status_not": []int{200}}}},
		"baseline_refs": []any{map[string]any{"traffic_id": baseline, "assertions": map[string]any{"status": []int{200}}}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.FinishFindingRetest(second.ID, "failed", "model failed"); err != nil {
		t.Fatal(err)
	}
	finding, _ = s.m.pg.GetFinding(findingID)
	if finding.Status != db.FindingPending || finding.VerificationState != db.VerificationFailed || finding.VerifiedAt != nil {
		t.Fatalf("failed run promoted: %+v", finding)
	}
	// The staged fixed receipt stays inspectable but is not valid for the finding.
	var receipt struct {
		Valid *bool `json:"valid"`
	}
	if err := json.Unmarshal(finding.VerificationReceipt, &receipt); err != nil || receipt.Valid == nil || *receipt.Valid {
		t.Fatalf("receipt should be invalid: %s", finding.VerificationReceipt)
	}
}

func TestRetestValidationSeedingAndPromptPreservation(t *testing.T) {
	s, findingID := newRetestServer(t)
	for _, test := range []struct {
		id   int64
		body string
		code int
	}{
		{0, `{}`, 400},
		{findingID, `{`, 400},
		{findingID, `{"notes":"` + strings.Repeat("x", 4001) + `"}`, 400},
		{999999999, `{}`, 404},
		{findingID, `{}`, 503},
	} {
		if w := retestRequest(s.startFindingRetest, "POST", test.id, test.body); w.Code != test.code {
			t.Fatalf("code=%d want=%d %s", w.Code, test.code, w.Body)
		}
	}
	rows, _ := s.m.pg.ListFindingRetests(findingID)
	if len(rows) != 0 {
		t.Fatal("invalid request created state")
	}
	for _, tool := range s.findingRetestTools() {
		result, err := tool.Call(t.Context(), json.RawMessage(`{"verdict":"fixed","summary":"x","evidence":"y"}`), nil)
		if err != nil || !result.IsError {
			t.Fatal("unassociated conversation accepted", tool.Name(), result, err)
		}
	}
	retester, _ := s.m.pg.GetAgentByKey(db.FindingRetestAgentKey)
	if retester == nil || retester.Builtin {
		t.Fatal("missing editable retester")
	}
	var triggers int
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM agent_triggers WHERE agent_key=$1`, db.FindingRetestAgentKey).Scan(&triggers); err != nil || triggers != 0 {
		t.Fatal("unexpected automatic trigger", triggers, err)
	}
	if _, err := s.m.pg.SavePrompt(retester.ID, "customized retest prompt", "test", "test"); err != nil {
		t.Fatal(err)
	}
	if err := s.m.pg.SetBool("finding_retester_prompt_v2_evidence", false); err != nil {
		t.Fatal(err)
	}
	if err := s.seedFindingRetester(); err != nil {
		t.Fatal(err)
	}
	var prompt string
	if err := s.m.pg.QueryRow(`SELECT p.template_text FROM agent_prompts p JOIN agents a ON a.current_prompt_id=p.id WHERE a.key=$1`, retester.Key).Scan(&prompt); err != nil || prompt != "customized retest prompt" {
		t.Fatal("seed overwrote prompt", prompt, err)
	}
	_, _ = s.m.pg.SavePrompt(retester.ID, agent.RetesterDefaultPrompt, "restore", "test")
}

func TestAutoRetestQueuesExactlyOnceAndLaunches(t *testing.T) {
	s, _ := newRetestServer(t)
	if err := s.m.pg.SetBool(settingFindingRetestAuto, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.m.pg.SetBool(settingFindingRetestAuto, false) })
	task, err := s.m.pg.CreateTask("auto retest", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.m.pg.DeleteTask(task.ID) })

	entered, release := make(chan struct{}, 1), make(chan struct{})
	setRetestProvider(s, retestProvider{complete: func(ctx context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-ctx.Done():
			return llm.Message{}, "", llm.Usage{}, ctx.Err()
		}
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("done")}}, "end_turn", llm.Usage{}, nil
	}})

	recorded, err := s.evidenceStore().Record(t.Context(), db.RecordFindingInput{
		TaskID: task.ID, ExplorationID: task.ExplorationID, Worker: "worker",
		VulnClass: "sqli", Severity: "high", Summary: "candidate", Evidence: "proof",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.m.pg.Exec(`DELETE FROM conversations WHERE id IN
(SELECT conversation_id FROM finding_retests WHERE finding_id=$1)`, recorded.FindingID)
		_, _ = s.m.pg.DeleteFinding(recorded.FindingID)
	})
	if recorded.VerificationState != db.VerificationCandidate || recorded.AutoRetest != "queued" {
		t.Fatalf("recorded=%+v", recorded)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("automatic retest did not launch")
	}
	rows, err := s.m.pg.ListFindingRetests(recorded.FindingID)
	if err != nil || len(rows) != 1 || rows[0].Origin != "auto" {
		t.Fatalf("retests=%+v err=%v", rows, err)
	}
	// A manual click while the automatic run is active rejoins it.
	w := retestRequest(s.startFindingRetest, "POST", recorded.FindingID, `{}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"created":false`) {
		t.Fatalf("duplicate launch: %d %s", w.Code, w.Body)
	}
	close(release)
	waitRetestIdle(t, s)
	if rows, _ := s.m.pg.ListFindingRetests(recorded.FindingID); len(rows) != 1 {
		t.Fatal("automatic run created a second retest")
	}
}

func TestAutoRetestRespectsDisabledSetting(t *testing.T) {
	s, _ := newRetestServer(t)
	if err := s.m.pg.SetBool(settingFindingRetestAuto, false); err != nil {
		t.Fatal(err)
	}
	task, err := s.m.pg.CreateTask("auto off", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.m.pg.DeleteTask(task.ID) })
	recorded, err := s.evidenceStore().Record(t.Context(), db.RecordFindingInput{
		TaskID: task.ID, ExplorationID: task.ExplorationID, Worker: "worker",
		VulnClass: "xss", Severity: "low", Summary: "s", Evidence: "e",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = s.m.pg.Exec(`DELETE FROM conversations WHERE id IN
(SELECT conversation_id FROM finding_retests WHERE finding_id=$1)`, recorded.FindingID)
		_, _ = s.m.pg.DeleteFinding(recorded.FindingID)
	})
	if recorded.AutoRetest != "disabled" {
		t.Fatalf("auto=%q", recorded.AutoRetest)
	}
	if rows, _ := s.m.pg.ListFindingRetests(recorded.FindingID); len(rows) != 0 {
		t.Fatal("disabled auto-start created a retest")
	}
}
