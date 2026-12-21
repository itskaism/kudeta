// SPDX-License-Identifier: AGPL-3.0-or-later

package intercept

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
)

var errTest = errors.New("test failure")

var (
	testDBOnce sync.Once
	testDB     *db.DB
	testDBErr  error
)

func openDB(t *testing.T) *db.DB {
	t.Helper()
	testDBOnce.Do(func() {
		dsn, _, err := db.DSN()
		if err != nil {
			testDBErr = err
			return
		}
		testDB, testDBErr = db.Open(dsn)
	})
	if testDBErr != nil {
		t.Skipf("test database unavailable: %v", testDBErr)
	}
	return testDB
}

// preserveSetting restores a setting (or its absence) after the test.
func preserveSetting(t *testing.T, d *db.DB, key string) {
	t.Helper()
	v, ok, err := d.GetSetting(key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if ok {
			_ = d.SetSetting(key, v)
			return
		}
		_, _ = d.Exec(`DELETE FROM settings WHERE key=$1`, key)
	})
}

func newInterceptor(t *testing.T) (*Interceptor, *db.DB) {
	t.Helper()
	d := openDB(t)
	ic := New(d)
	preserveSetting(t, d, "intercept_enabled_tools")
	if err := ic.SetEnabledTools([]string{"Bash", "Write"}); err != nil {
		t.Fatal(err)
	}
	return ic, d
}

func addRule(t *testing.T, d *db.DB, name, target, matchType, pattern, action, msg string, priority int, enabled bool) db.InterceptRule {
	t.Helper()
	r, err := d.CreateInterceptRule(name, target, matchType, pattern, action, msg, priority, enabled, false, 0, "deny")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteInterceptRule(r.ID) })
	return r
}

func TestMatchUsesPriorityAndTarget(t *testing.T) {
	ic, d := newInterceptor(t)
	addRule(t, d, "low-allow", "tool_input", "string", "pwd", "allow", "low", 1, true)
	addRule(t, d, "high-deny", "tool_input", "regex", `^.*pwd.*$`, "deny", "", 9, true)
	addRule(t, d, "disabled", "tool_input", "string", "pwd", "ask", "off", 50, false)

	dec, ok := ic.Match("Bash", []byte(`{"command":"pwd"}`))
	if !ok || dec.Action != "deny" || dec.RuleName != "high-deny" {
		t.Fatalf("decision = %+v %v", dec, ok)
	}
	if dec.Message != "Intercept rule [high-deny] blocks this tool call" {
		t.Fatalf("default message = %q", dec.Message)
	}
	if dec.RuleID == 0 || dec.ConfigDigest == "" {
		t.Fatalf("rule identity missing: %+v", dec)
	}

	if _, ok := ic.Match("Read", []byte(`{"path":"/x"}`)); ok {
		t.Fatal("tool_name target must not match tool_input rules")
	}
}

func TestMatchUsesRuleMessageAndToolNameTarget(t *testing.T) {
	ic, d := newInterceptor(t)
	addRule(t, d, "name", "tool_name", "string", "Write", "ask", "confirm this write", 1, true)
	dec, ok := ic.Match("Write", []byte(`{}`))
	if !ok || dec.Action != "ask" || dec.Message != "confirm this write" {
		t.Fatalf("decision = %+v %v", dec, ok)
	}
	if _, ok := ic.Match("Edit", []byte(`{}`)); ok {
		t.Fatal("unrelated tool matched")
	}
}

func TestMatchSkipsUncompilableRegex(t *testing.T) {
	ic, d := newInterceptor(t)
	addRule(t, d, "broken", "tool_input", "regex", "(", "deny", "", 20, true)
	addRule(t, d, "good", "tool_input", "string", "pwd", "allow", "", 1, true)
	if dec, ok := ic.Match("Bash", []byte("pwd")); !ok || dec.Action != "allow" {
		t.Fatalf("valid rule was not reached: %+v %v", dec, ok)
	}
}

func TestEnabledToolsDefaultsAndPersistence(t *testing.T) {
	d := openDB(t)
	preserveSetting(t, d, "intercept_enabled_tools")
	ic := New(d)
	if _, err := d.Exec(`DELETE FROM settings WHERE key='intercept_enabled_tools'`); err != nil {
		t.Fatal(err)
	}
	ic.Invalidate()

	tools, err := ic.GetEnabledTools()
	if err != nil || len(tools) != len(defaultEnabledTools) || tools[0] != defaultEnabledTools[0] {
		t.Fatalf("defaults = %v %v", tools, err)
	}
	if !ic.IsToolEnabled("Bash") || ic.IsToolEnabled("Read") {
		t.Fatal("default enabled set is wrong")
	}

	if err := ic.SetEnabledTools([]string{"Write"}); err != nil {
		t.Fatal(err)
	}
	if !ic.IsToolEnabled("Write") || ic.IsToolEnabled("Bash") {
		t.Fatal("cache did not follow SetEnabledTools")
	}
	got, err := ic.GetEnabledTools()
	if err != nil || len(got) != 1 || got[0] != "Write" {
		t.Fatalf("stored list = %v %v", got, err)
	}

	if err := d.SetSetting("intercept_enabled_tools", "not json"); err != nil {
		t.Fatal(err)
	}
	ic.Invalidate()
	if ic.IsToolEnabled("Write") {
		t.Fatal("invalid stored JSON must yield an empty set")
	}
	if got, err := ic.GetEnabledTools(); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("invalid stored JSON list = %#v %v", got, err)
	}
}

func TestJudgeConfigDefaultsAndRoundTrip(t *testing.T) {
	d := openDB(t)
	for _, key := range []string{"llm_judge_enabled", "llm_judge_profile_id", "llm_judge_prompt", "llm_judge_timeout_seconds", "llm_judge_fail_action", "llm_judge_ask_timeout_seconds", "llm_judge_ask_timeout_action"} {
		preserveSetting(t, d, key)
		_, _ = d.Exec(`DELETE FROM settings WHERE key=$1`, key)
	}
	ic := New(d)

	cfg := ic.GetJudgeConfig()
	if cfg.Enabled || cfg.ProfileID != 0 || cfg.TimeoutSeconds != defaultJudgeTimeoutSecs ||
		cfg.FailAction != defaultJudgeFailAction || cfg.AskTimeoutSeconds != defaultJudgeAskTimeoutSecs ||
		cfg.AskTimeoutAction != defaultJudgeAskTimeoutAction || cfg.Prompt != DefaultJudgePrompt {
		t.Fatalf("defaults = %+v", cfg)
	}

	want := JudgeConfig{Enabled: true, ProfileID: 4, Prompt: "custom policy", TimeoutSeconds: 3, FailAction: "deny", AskTimeoutSeconds: 7, AskTimeoutAction: "allow"}
	if err := ic.SetJudgeConfig(want); err != nil {
		t.Fatal(err)
	}
	if got := ic.GetJudgeConfig(); got != want {
		t.Fatalf("round trip = %+v", got)
	}

	// The built-in template stores as empty and resolves back to the template.
	want.Prompt = DefaultJudgePrompt
	want.FailAction = "bogus"
	if err := ic.SetJudgeConfig(want); err != nil {
		t.Fatal(err)
	}
	if got := ic.GetJudgeConfig(); got.Prompt != DefaultJudgePrompt || got.FailAction != defaultJudgeFailAction {
		t.Fatalf("template handling: prompt matches=%v fail action=%q", got.Prompt == DefaultJudgePrompt, got.FailAction)
	}
	if v, ok, _ := d.GetSetting("llm_judge_prompt"); !ok || v != "" {
		t.Fatalf("customized prompt stored = %q %v", v, ok)
	}
}

func TestJudgeDisabledOrUnwired(t *testing.T) {
	d := openDB(t)
	preserveSetting(t, d, "llm_judge_enabled")
	ic := New(d)

	if _, ok := ic.Judge(t.Context(), "Bash", json.RawMessage(`{}`)); ok {
		t.Fatal("unwired judge reported a verdict")
	}
	ic.SetReviewer(func(context.Context, int64, string, ReviewInput) (Decision, error) {
		return Decision{Action: "deny"}, nil
	})
	if err := d.SetSetting("llm_judge_enabled", "false"); err != nil {
		t.Fatal(err)
	}
	if _, ok := ic.Judge(t.Context(), "Bash", json.RawMessage(`{}`)); ok {
		t.Fatal("disabled judge reported a verdict")
	}
}

// enableJudge wires an enabled judge with a configurable reviewer.
func enableJudge(t *testing.T, d *db.DB, rv Reviewer, cfg JudgeConfig) *Interceptor {
	t.Helper()
	for _, key := range []string{"llm_judge_enabled", "llm_judge_prompt", "llm_judge_fail_action", "llm_judge_ask_timeout_seconds", "llm_judge_ask_timeout_action", "llm_judge_timeout_seconds", "llm_judge_profile_id"} {
		preserveSetting(t, d, key)
	}
	ic := New(d)
	ic.SetReviewer(rv)
	cfg.Enabled = true
	if err := ic.SetJudgeConfig(cfg); err != nil {
		t.Fatal(err)
	}
	return ic
}

func TestJudgeVerdictsAndMetadata(t *testing.T) {
	d := openDB(t)
	var lastPrompt string
	var lastInput ReviewInput
	ic := enableJudge(t, d, func(_ context.Context, _ int64, prompt string, in ReviewInput) (Decision, error) {
		lastPrompt, lastInput = prompt, in
		return Decision{Action: "ask", Message: "confirm", ProfileID: 9}, nil
	}, JudgeConfig{AskTimeoutSeconds: 11, AskTimeoutAction: "allow"})

	dec, ok := ic.Judge(t.Context(), "Bash", json.RawMessage(`{"command":"rm x"}`))
	if !ok || dec.Action != "ask" || dec.Message != "[model] confirm" || dec.ProfileID != 9 {
		t.Fatalf("verdict = %+v %v", dec, ok)
	}
	if !dec.TimeoutEnabled || dec.TimeoutSeconds != 11 || dec.TimeoutAction != "allow" {
		t.Fatalf("ask timeout = %+v", dec)
	}
	if dec.RuleID != 0 || dec.ModelInputDigest == "" || len(dec.ModelInput) == 0 || dec.ConfigDigest == "" {
		t.Fatalf("metadata = %+v", dec)
	}
	if !strings.Contains(lastPrompt, JudgeContextBoundary) || !strings.Contains(lastPrompt, JudgeOutputContract) {
		t.Fatal("effective prompt was not applied")
	}
	if lastInput.Tool != "Bash" || string(lastInput.Arguments) != `{"command":"rm x"}` {
		t.Fatalf("review input = %+v", lastInput)
	}
	var digestInputCheck ReviewInput
	if err := json.Unmarshal(dec.ModelInput, &digestInputCheck); err != nil {
		t.Fatal(err)
	}
	if digestInput(dec.ModelInput) != dec.ModelInputDigest {
		t.Fatal("model input digest does not match")
	}
}

func TestJudgeEmptyMessageGetsALabel(t *testing.T) {
	d := openDB(t)
	ic := enableJudge(t, d, func(context.Context, int64, string, ReviewInput) (Decision, error) {
		return Decision{Action: "allow"}, nil
	}, JudgeConfig{})
	if dec, ok := ic.Judge(t.Context(), "Bash", json.RawMessage(`{}`)); !ok || dec.Message != "[model] allow" {
		t.Fatalf("label = %q %v", dec.Message, ok)
	}
}

func TestJudgeFailuresApplyTheFailAction(t *testing.T) {
	d := openDB(t)
	boom := func(context.Context, int64, string, ReviewInput) (Decision, error) {
		return Decision{ProfileID: 2}, errTest
	}
	ic := enableJudge(t, d, boom, JudgeConfig{FailAction: "deny"})
	dec, ok := ic.Judge(t.Context(), "Bash", json.RawMessage(`{}`))
	if !ok || dec.Action != "deny" || !dec.ModelFallback || dec.ProfileID != 2 ||
		!strings.HasPrefix(dec.Message, "[model] "+msgModelApprovalFailed) {
		t.Fatalf("error verdict = %+v %v", dec, ok)
	}

	ic = enableJudge(t, d, func(context.Context, int64, string, ReviewInput) (Decision, error) {
		return Decision{Action: "approve"}, nil
	}, JudgeConfig{FailAction: "ask"})
	dec, ok = ic.Judge(t.Context(), "Bash", json.RawMessage(`{}`))
	if !ok || dec.Action != "ask" || !dec.ModelFallback ||
		!strings.HasPrefix(dec.Message, "[model] "+msgModelOutputUnparsable) {
		t.Fatalf("unparsable verdict = %+v %v", dec, ok)
	}
}

// Invalid arguments always escalate to a human, whatever the fail action says.
func TestJudgeUnreviewableArgumentsAsk(t *testing.T) {
	d := openDB(t)
	ic := enableJudge(t, d, func(context.Context, int64, string, ReviewInput) (Decision, error) {
		t.Fatal("reviewer ran on invalid arguments")
		return Decision{}, nil
	}, JudgeConfig{FailAction: "allow"})
	dec, ok := ic.Judge(t.Context(), "Bash", json.RawMessage(`{"broken"`))
	if !ok || dec.Action != "ask" || !dec.ModelFallback ||
		!strings.HasPrefix(dec.Message, "[model] "+msgReviewContextIncomplete) {
		t.Fatalf("invalid-argument verdict = %+v %v", dec, ok)
	}
}

func TestLogWritesADecidedRow(t *testing.T) {
	d := openDB(t)
	ic := New(d)
	taskID := t.Name()
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM intercept_pending WHERE task_id=$1`, taskID) })
	ctx := WithTaskContext(t.Context(), taskID, "tester", nil)

	dec := Decision{Action: "deny", Message: "rule says no", RuleName: "r1", ModelInput: json.RawMessage(`{"v":4}`)}
	ic.Log(ctx, 0, dec, "Bash", []byte(`{"command":"x"}`), "denied")

	rows, err := d.ListTaskIntercepts(taskID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows = %d %v", len(rows), err)
	}
	detail, err := d.GetInterceptDetail(rows[0].ID)
	if err != nil || detail == nil || detail.Audit == nil {
		t.Fatalf("detail = %+v %v", detail, err)
	}
	if detail.Status != "denied" {
		t.Errorf("status = %q", detail.Status)
	}
	if detail.Reason != "rule says no" {
		t.Errorf("reason = %q", detail.Reason)
	}
	if detail.Audit.EffectiveAction != "deny" {
		t.Errorf("effective action = %q", detail.Audit.EffectiveAction)
	}
	if detail.Audit.ExecutionStatus != "not_executed" {
		t.Errorf("execution status = %q", detail.Audit.ExecutionStatus)
	}
	var saved map[string]int
	if err := json.Unmarshal(detail.Audit.ModelInput, &saved); err != nil || saved["v"] != 4 {
		t.Errorf("model input = %s (%v)", detail.Audit.ModelInput, err)
	}
}

// waitPending returns the id HandleAsk announced through the task emitter.
func waitPending(t *testing.T, ch <-chan db.Activity) int64 {
	t.Helper()
	select {
	case a := <-ch:
		var detail struct {
			ID int64 `json:"pending_id"`
		}
		if err := json.Unmarshal([]byte(a.Detail), &detail); err != nil {
			t.Fatal(err)
		}
		return detail.ID
	case <-time.After(5 * time.Second):
		t.Fatal("no pending request was announced")
		return 0
	}
}

func askContext(t *testing.T, d *db.DB) (context.Context, <-chan db.Activity, string) {
	t.Helper()
	taskID := t.Name()
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM intercept_pending WHERE task_id=$1`, taskID) })
	ch := make(chan db.Activity, 1)
	ctx := WithTaskContext(t.Context(), taskID, "tester", func(a db.Activity) { ch <- a })
	return ctx, ch, taskID
}

func TestHandleAskHumanDecisions(t *testing.T) {
	d := openDB(t)
	ic := New(d)
	for _, tc := range []struct {
		name    string
		allow   bool
		status  string
		action  string
		want    bool
		exec    string
		wantRow string
	}{
		// No trace is bound here, so an allowed execution cannot be correlated
		// to a tool result and is recorded as unknown.
		{"allow", true, "allowed", "allow", true, "unknown", reasonManualAllow},
		{"deny", false, "denied", "deny", false, "not_executed", reasonManualDeny},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, ch, taskID := askContext(t, d)
			done := make(chan bool, 1)
			go func() {
				done <- ic.HandleAsk(ctx, 0, Decision{Action: "ask", Message: "please"}, "Bash", []byte(`{}`))
			}()
			id := waitPending(t, ch)
			if err := ic.Decide(id, tc.allow); err != nil {
				t.Fatal(err)
			}
			if got := <-done; got != tc.want {
				t.Fatalf("HandleAsk = %v", got)
			}
			rows, err := d.ListTaskIntercepts(taskID)
			if err != nil || len(rows) != 1 {
				t.Fatalf("rows = %d %v", len(rows), err)
			}
			detail, err := d.GetInterceptDetail(rows[0].ID)
			if err != nil || detail == nil || detail.Audit == nil {
				t.Fatal(err)
			}
			if detail.Status != tc.status {
				t.Errorf("status = %q", detail.Status)
			}
			if detail.Audit.EffectiveAction != tc.action {
				t.Errorf("effective action = %q", detail.Audit.EffectiveAction)
			}
			if detail.Audit.ExecutionStatus != tc.exec {
				t.Errorf("execution status = %q", detail.Audit.ExecutionStatus)
			}
			if detail.Audit.DecisionReason != tc.wantRow {
				t.Errorf("decision reason = %q", detail.Audit.DecisionReason)
			}
			if err := ic.Decide(id, tc.allow); err != ErrAlreadyDecided {
				t.Fatalf("second decide = %v", err)
			}
		})
	}
}

func TestHandleAskTimeout(t *testing.T) {
	d := openDB(t)
	ic := New(d)
	dec := Decision{Action: "ask", Message: "please", TimeoutEnabled: true, TimeoutSeconds: 1, TimeoutAction: "allow"}
	ctx, ch, taskID := askContext(t, d)
	done := make(chan bool, 1)
	go func() { done <- ic.HandleAsk(ctx, 0, dec, "Bash", []byte(`{}`)) }()
	waitPending(t, ch)
	if got := <-done; !got {
		t.Fatal("timeout allow did not approve")
	}
	rows, _ := d.ListTaskIntercepts(taskID)
	if len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	detail, err := d.GetInterceptDetail(rows[0].ID)
	if err != nil || detail == nil || detail.Audit == nil {
		t.Fatal(err)
	}
	if detail.Status != "timeout" {
		t.Errorf("status = %q", detail.Status)
	}
	if detail.Audit.EffectiveAction != "allow" {
		t.Errorf("effective action = %q", detail.Audit.EffectiveAction)
	}
	if detail.Audit.DecisionReason != reasonApprovalTimeout {
		t.Errorf("decision reason = %q", detail.Audit.DecisionReason)
	}
	if detail.Audit.ExecutionStatus != "unknown" {
		t.Errorf("execution status = %q", detail.Audit.ExecutionStatus)
	}
}

func TestHandleAskCancellation(t *testing.T) {
	d := openDB(t)
	ic := New(d)
	ctx, ch, taskID := askContext(t, d)
	cancelCtx, cancel := context.WithCancel(ctx)
	done := make(chan bool, 1)
	go func() { done <- ic.HandleAsk(cancelCtx, 0, Decision{Action: "ask"}, "Bash", []byte(`{}`)) }()
	waitPending(t, ch)
	cancel()
	if got := <-done; got {
		t.Fatal("cancelled ask approved")
	}
	rows, _ := d.ListTaskIntercepts(taskID)
	if len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	detail, _ := d.GetInterceptDetail(rows[0].ID)
	if detail == nil || detail.Status != "denied" || detail.Audit == nil || detail.Audit.EffectiveAction != "deny" {
		t.Fatalf("row = %+v", detail)
	}
}

func TestHandleAskWithoutTimeoutWaitsForCancellation(t *testing.T) {
	d := openDB(t)
	ic := New(d)
	ctx, ch, _ := askContext(t, d)
	cancelCtx, cancel := context.WithCancel(ctx)
	done := make(chan bool, 1)
	go func() { done <- ic.HandleAsk(cancelCtx, 0, Decision{Action: "ask"}, "Bash", []byte(`{}`)) }()
	waitPending(t, ch)
	cancel()
	if got := <-done; got {
		t.Fatal("cancelled wait approved")
	}
}

func TestHandleAskAlreadyDecidedBeforeRegistration(t *testing.T) {
	d := openDB(t)
	ic := New(d)
	ctx, ch, taskID := askContext(t, d)
	done := make(chan bool, 1)
	go func() { done <- ic.HandleAsk(ctx, 0, Decision{Action: "ask"}, "Bash", []byte(`{}`)) }()
	id := waitPending(t, ch)
	// Decide while HandleAsk is between INSERT and registering the channel.
	if err := ic.Decide(id, false); err != nil {
		t.Fatal(err)
	}
	if got := <-done; got {
		t.Fatal("pre-registration deny was lost")
	}
	rows, _ := d.ListTaskIntercepts(taskID)
	if len(rows) != 1 || rows[0].Status != "denied" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestTaskIDFromContext(t *testing.T) {
	if _, ok := TaskIDFromContext(t.Context()); ok {
		t.Fatal("bare context reported a task")
	}
	for _, tc := range []struct {
		raw  string
		want bool
	}{{"42", true}, {"0", false}, {"-1", false}, {"x", false}} {
		ctx := WithTaskContext(t.Context(), tc.raw, "", nil)
		if _, ok := TaskIDFromContext(ctx); ok != tc.want {
			t.Errorf("task id %q => %v", tc.raw, ok)
		}
	}
}

func TestConvIDFromContext(t *testing.T) {
	if ConvIDFromContext(t.Context()) != 0 {
		t.Fatal("bare context has a conversation")
	}
	if got := ConvIDFromContext(WithConvID(t.Context(), 12)); got != 12 {
		t.Fatalf("conversation id = %d", got)
	}
}

func TestCanonicalToolNameAndAliasEnabledTools(t *testing.T) {
	cases := map[string]string{
		"bash":                           "Bash",
		"BASH":                           "Bash",
		"Bash":                           "Bash",
		"monitor":                        "Monitor",
		"MONITOR":                        "Monitor",
		"Monitor":                        "Monitor",
		"webfetch":                       "WebFetch",
		"web_fetch":                      "WebFetch",
		"WEBFETCH":                       "WebFetch",
		"WebFetch":                       "WebFetch",
		"web_search":                     "web_search",
		"WebSearch":                      "web_search",
		"websearch":                      "web_search",
		"write":                          "Write",
		"edit":                           "Edit",
		"multi_edit":                     "MultiEdit",
		"multiedit":                      "MultiEdit",
		"taskoutput":                     "TaskOutput",
		"task_output":                    "TaskOutput",
		"taskstop":                       "TaskStop",
		"task_stop":                      "TaskStop",
		"shellopen":                      "shell_open",
		"shell_send":                     "shell_send",
		"ApprovalAuditProbe":             "ApprovalAuditProbe",
		"mcp__browser__browser_navigate": "mcp__browser__browser_navigate",
	}
	for in, want := range cases {
		if got := CanonicalToolName(in); got != want {
			t.Errorf("CanonicalToolName(%q) = %q, want %q", in, got, want)
		}
	}

	d := openDB(t)
	preserveSetting(t, d, "intercept_enabled_tools")
	ic := New(d)
	if _, err := d.Exec(`DELETE FROM settings WHERE key='intercept_enabled_tools'`); err != nil {
		t.Fatal(err)
	}
	ic.Invalidate()

	for _, name := range []string{"Bash", "bash", "BASH", "Monitor", "monitor", "MONITOR", "WebFetch", "webfetch", "web_fetch", "Write", "write", "Edit", "edit", "MultiEdit", "multi_edit", "multiedit", "web_search", "WebSearch"} {
		if !ic.IsToolEnabled(name) {
			t.Errorf("default enabled tools rejected %q", name)
		}
	}
	if ic.IsToolEnabled("Read") || ic.IsToolEnabled("read") {
		t.Fatal("Read should not be enabled by default")
	}

	if err := ic.SetEnabledTools([]string{"bash", "web_fetch", "monitor", "MyCustomTool", "Bash"}); err != nil {
		t.Fatal(err)
	}
	got, err := ic.GetEnabledTools()
	if err != nil {
		t.Fatal(err)
	}
	wantList := []string{"Bash", "WebFetch", "Monitor", "MyCustomTool"}
	if len(got) != len(wantList) {
		t.Fatalf("GetEnabledTools = %v, want %v", got, wantList)
	}
	for idx := range wantList {
		if got[idx] != wantList[idx] {
			t.Fatalf("GetEnabledTools[%d] = %q, want %q (all %v)", idx, got[idx], wantList[idx], got)
		}
	}
	for _, name := range []string{"Bash", "bash", "WebFetch", "webfetch", "web_fetch", "Monitor", "monitor", "MyCustomTool", "mycustomtool", "my_custom_tool"} {
		if !ic.IsToolEnabled(name) {
			t.Errorf("IsToolEnabled(%q) = false, want true", name)
		}
	}
	if ic.IsToolEnabled("Write") || ic.IsToolEnabled("write") {
		t.Fatal("Write should be disabled after SetEnabledTools")
	}
}

func TestMatchAliasesCannotBypassRules(t *testing.T) {
	ic, d := newInterceptor(t)
	addRule(t, d, "deny-bash-name", "tool_name", "regex", `^Bash$`, "deny", "bash blocked", 30, true)
	addRule(t, d, "deny-monitor-name", "tool_name", "string", "Monitor", "deny", "monitor blocked", 20, true)
	addRule(t, d, "deny-webfetch-name", "tool_name", "regex", `^WebFetch$`, "deny", "webfetch blocked", 10, true)

	for _, tc := range []struct {
		tool     string
		wantRule string
	}{
		{"Bash", "deny-bash-name"},
		{"bash", "deny-bash-name"},
		{"BASH", "deny-bash-name"},
		{"Monitor", "deny-monitor-name"},
		{"monitor", "deny-monitor-name"},
		{"MONITOR", "deny-monitor-name"},
		{"WebFetch", "deny-webfetch-name"},
		{"webfetch", "deny-webfetch-name"},
		{"web_fetch", "deny-webfetch-name"},
		{"WEBFETCH", "deny-webfetch-name"},
	} {
		dec, ok := ic.Match(tc.tool, []byte(`{"command":"id"}`))
		if !ok || dec.Action != "deny" || dec.RuleName != tc.wantRule {
			t.Errorf("Match(%q) = (%+v, %v), want deny by %s", tc.tool, dec, ok, tc.wantRule)
		}
	}
}

func TestJudgeConfigCacheHitInvalidateAndTTL(t *testing.T) {
	ic := New(nil)
	var clockMu sync.Mutex
	now := time.Unix(1_700_000_000, 0)
	ic.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	var loads atomic.Int32
	var cfgMu sync.Mutex
	backing := JudgeConfig{
		Enabled:           false,
		Prompt:            DefaultJudgePrompt,
		TimeoutSeconds:    defaultJudgeTimeoutSecs,
		FailAction:        defaultJudgeFailAction,
		AskTimeoutSeconds: defaultJudgeAskTimeoutSecs,
		AskTimeoutAction:  defaultJudgeAskTimeoutAction,
	}
	ic.loadJudgeConfig = func() JudgeConfig {
		loads.Add(1)
		cfgMu.Lock()
		defer cfgMu.Unlock()
		return backing
	}

	// Unwired reviewer short-circuits without loading config.
	if _, ok := ic.Judge(context.Background(), "Bash", json.RawMessage(`{}`)); ok {
		t.Fatal("unwired judge returned verdict")
	}
	if loads.Load() != 0 {
		t.Fatalf("unwired Judge loaded config %d times, want 0", loads.Load())
	}

	ic.SetReviewer(func(context.Context, int64, string, ReviewInput) (Decision, error) {
		return Decision{Action: "allow"}, nil
	})
	for range 10 {
		if _, ok := ic.Judge(context.Background(), "Bash", json.RawMessage(`{}`)); ok {
			t.Fatal("disabled judge returned verdict")
		}
		_ = ic.GetJudgeConfig()
	}
	if loads.Load() != 1 {
		t.Fatalf("repeated Judge/GetJudgeConfig loaded config %d times, want 1", loads.Load())
	}

	// Invalidation forces immediate reload.
	cfgMu.Lock()
	backing.Enabled = true
	cfgMu.Unlock()
	ic.invalidateJudgeConfig()
	if dec, ok := ic.Judge(context.Background(), "Bash", json.RawMessage(`{"command":"id"}`)); !ok || dec.Action != "allow" {
		t.Fatalf("enabled judge after invalidation = (%+v, %v)", dec, ok)
	}
	if loads.Load() != 2 {
		t.Fatalf("loads after invalidation = %d, want 2", loads.Load())
	}

	// Invalidate() also drops judge config cache.
	ic.Invalidate()
	_ = ic.GetJudgeConfig()
	if loads.Load() != 3 {
		t.Fatalf("loads after Invalidate() = %d, want 3", loads.Load())
	}

	// Advancing past TTL triggers reload even without explicit invalidation.
	advance(defaultJudgeConfigCacheTTL + time.Second)
	_ = ic.GetJudgeConfig()
	if loads.Load() != 4 {
		t.Fatalf("loads after TTL expiry = %d, want 4", loads.Load())
	}

	// Concurrent reads and invalidations remain race-free.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				_ = ic.GetJudgeConfig()
				_, _ = ic.Judge(context.Background(), "Bash", json.RawMessage(`{"command":"ls"}`))
			}
		})
	}
	wg.Go(func() {
		for range 20 {
			ic.invalidateJudgeConfig()
		}
	})
	wg.Wait()
}
