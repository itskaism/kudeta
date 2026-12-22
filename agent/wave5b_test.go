// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/db"
)

func TestAnthropicCacheTransportMovingBreakpoint(t *testing.T) {
	t.Run("injects_on_last_block_and_preserves_existing", func(t *testing.T) {
		body := `{"model":"claude-sonnet-4-5","system":[{"type":"text","text":"sys","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":[{"type":"text","text":"first"}]},{"role":"assistant","content":[{"type":"text","text":"ok"}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"res"}]}]}`
		var seen []byte
		tr := anthropicCacheTransport{
			base: stubTransport(func(r *http.Request) (*http.Response, error) {
				var err error
				seen, err = io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				// Verify GetBody replays identical rewritten bytes.
				rc, err := r.GetBody()
				if err != nil {
					t.Errorf("GetBody failed: %v", err)
				} else {
					replay, _ := io.ReadAll(rc)
					_ = rc.Close()
					if !bytes.Equal(replay, seen) {
						t.Errorf("GetBody mismatch")
					}
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
			}),
		}
		req, _ := http.NewRequest(http.MethodPost, "https://api.anthropic.com/v1/messages", strings.NewReader(body))
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()

		var parsed struct {
			System   []map[string]any `json:"system"`
			Messages []struct {
				Content []map[string]any `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(seen, &parsed); err != nil {
			t.Fatal(err)
		}
		if parsed.System[0]["cache_control"] == nil {
			t.Fatal("existing system cache_control was dropped")
		}
		lastMsg := parsed.Messages[len(parsed.Messages)-1]
		cc, _ := lastMsg.Content[0]["cache_control"].(map[string]any)
		if cc["type"] != "ephemeral" {
			t.Fatalf("expected ephemeral cache_control on last content block, got %v", lastMsg.Content[0])
		}
	})

	t.Run("respects_4_breakpoint_max", func(t *testing.T) {
		body := `{"model":"claude-sonnet-4-5","tools":[{"name":"t","cache_control":{"type":"ephemeral"}}],"system":[{"type":"text","text":"s1","cache_control":{"type":"ephemeral"}},{"type":"text","text":"s2","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":[{"type":"text","text":"m1","cache_control":{"type":"ephemeral"}}]},{"role":"user","content":[{"type":"text","text":"m2"}]}]}`
		out, changed := injectAnthropicMessageCacheBreakpoint([]byte(body))
		if changed {
			t.Fatalf("must not exceed 4 cache breakpoints: %s", out)
		}
	})

	t.Run("handles_string_content_and_skips_thinking_blocks", func(t *testing.T) {
		strBody := `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hello world"}]}`
		out, changed := injectAnthropicMessageCacheBreakpoint([]byte(strBody))
		if !changed || !strings.Contains(string(out), `"cache_control":{"type":"ephemeral"}`) {
			t.Fatalf("string content not converted with cache_control: changed=%v out=%s", changed, out)
		}

		thinkBody := `{"model":"claude-sonnet-4-5","messages":[{"role":"assistant","content":[{"type":"text","text":"answer"},{"type":"thinking","thinking":"hmm"}]}]}`
		out2, changed2 := injectAnthropicMessageCacheBreakpoint([]byte(thinkBody))
		if !changed2 {
			t.Fatal("expected breakpoint on preceding text block")
		}
		var parsed struct {
			Messages []struct {
				Content []map[string]any `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(out2, &parsed); err != nil {
			t.Fatal(err)
		}
		if parsed.Messages[0].Content[0]["cache_control"] == nil || parsed.Messages[0].Content[1]["cache_control"] != nil {
			t.Fatalf("thinking block must not receive cache_control: %+v", parsed.Messages[0].Content)
		}
	})

	t.Run("wired_on_anthropic_provider", func(t *testing.T) {
		var gotBody string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			gotBody = string(b)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":2}}`)
		}))
		defer srv.Close()

		prov, err := (Config{
			Format:  llm.FormatAnthropic,
			BaseURL: srv.URL,
			APIKey:  "test-key",
			Model:   "claude-sonnet-4-5",
		}).NewProvider()
		if err != nil {
			t.Fatal(err)
		}
		_, _, _, err = prov.Complete(t.Context(), llm.CompletionRequest{
			System:          []string{"shared", "mandate"},
			DynamicBoundary: 1,
			Messages:        []llm.Message{llm.UserText("ping")},
		})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(gotBody, `"cache_control":{"type":"ephemeral"}`) != 2 {
			t.Fatalf("expected 2 breakpoints (system[0] + last message), got body: %s", gotBody)
		}
	})
}

func TestWorkerSystemSegmentsTaskSharedPrefix(t *testing.T) {
	stubPrompt(t, nil)
	stubAntiSlop(t, func() bool { return true })
	prevOpsec := OpsecEnabled
	OpsecEnabled = func() bool { return true }
	t.Cleanup(func() { OpsecEnabled = prevOpsec })

	def := DeferredInfo{
		FindingGuidance: "\n\nfinding-guidance",
		GlobalNames:     []string{"mcp__browser__navigate"},
	}
	sys1, b1 := workerSystemSegments(nil, true, "http://127.0.0.1:8080", "/ca.pem", "/data", "\n\nlesson-1", "/work/tasks/1/i10", "\n\nIntent 10", def)
	sys2, b2 := workerSystemSegments(nil, true, "http://127.0.0.1:8080", "/ca.pem", "/data", "\n\nlesson-1", "/work/tasks/1/i20", "\n\nIntent 20", def)

	if b1 != 1 || b2 != 1 || len(sys1) != 2 || len(sys2) != 2 {
		t.Fatalf("expected 2 segments with boundary=1, got b1=%d len1=%d b2=%d len2=%d", b1, len(sys1), b2, len(sys2))
	}
	if sys1[0] != sys2[0] {
		t.Fatalf("sibling workers in the same task must have byte-identical System[0]")
	}
	if strings.Contains(sys1[0], "/work/tasks/1/i10") || strings.Contains(sys1[0], "Intent 10") {
		t.Fatalf("per-intent path or mandate leaked into task-shared System[0]")
	}
	if !strings.Contains(sys1[1], "/work/tasks/1/i10") || !strings.Contains(sys2[1], "/work/tasks/1/i20") {
		t.Fatalf("per-intent runDir missing from System[1]")
	}
	for _, want := range []string{"OPSEC doctrine", "Sandbox network and DNS guidance:", "traffic_search", "finding-guidance", "mcp__browser__navigate", "lesson-1", "no em dashes", "Output language contract"} {
		if !strings.Contains(sys1[0], want) {
			t.Errorf("System[0] missing %q", want)
		}
	}
	if strings.Index(sys1[0], "OPSEC doctrine") > strings.Index(sys1[0], "Sandbox network and DNS guidance:") {
		t.Fatal("OPSEC/constraint prefix must precede prompt body in System[0]")
	}
	unnamedTask := renderIntentTask(&db.Node{ID: 7, Payload: json.RawMessage(`{"summary":"test"}`)})
	if !strings.Contains(unnamedTask, `recipient: "Coordinator"`) {
		t.Fatalf("unnamed worker intent task missing Coordinator recipient instruction: %q", unnamedTask)
	}
}

func TestResolveWorkerMaxTurnsEnforcesUnnamed(t *testing.T) {
	rt12 := &RuntimeRun{Agent: &db.RuntimeAgent{MaxTurns: 12}}
	if got := resolveWorkerMaxTurns(0, rt12, false); got != 12 {
		t.Fatalf("unnamed unlimited worker with runtime_agents.max_turns=12 got %d, want 12", got)
	}
	if got := resolveWorkerMaxTurns(30, rt12, false); got != 12 {
		t.Fatalf("unnamed worker with configured=30 and runtime_agents.max_turns=12 got %d, want 12", got)
	}
	if got := resolveWorkerMaxTurns(8, rt12, false); got != 8 {
		t.Fatalf("unnamed worker with tighter configured=8 got %d, want 8", got)
	}
	if got := resolveWorkerMaxTurns(0, nil, false); got != 0 {
		t.Fatalf("legacy worker without RuntimeRun got %d, want 0", got)
	}
	if got := resolveWorkerMaxTurns(0, &RuntimeRun{Agent: &db.RuntimeAgent{MaxTurns: 6}}, true); got != 6 {
		t.Fatalf("named child with max_turns=6 got %d, want 6", got)
	}
}

func TestStopHookGatingAndSilentZeroExitJob(t *testing.T) {
	// Exempt roles never force checkpoint_context(save).
	for _, role := range []string{"planner", "reporter", "retester", "goals"} {
		run := &runLifecycle{
			info:              RunInfo{AgentKey: role},
			checkpointAllowed: true,
			eventSequence:     10,
			toolCallCount:     10,
		}
		h := &runLifecycleHooks{run: run}
		prevent, errs, _ := h.Stop(t.Context(), nil)
		if prevent || len(errs) != 0 {
			t.Fatalf("exempt role %q unexpectedly blocked by Stop: prevent=%v errs=%v", role, prevent, errs)
		}
	}

	// Worker below 6 tool calls exits cleanly without forced checkpoint turn.
	shortWorker := &runLifecycle{
		info:              RunInfo{AgentKey: "worker"},
		checkpointAllowed: true,
		eventSequence:     5,
		toolCallCount:     5,
	}
	if _, errs, _ := (&runLifecycleHooks{run: shortWorker}).Stop(t.Context(), nil); len(errs) != 0 {
		t.Fatalf("worker with 5 tool calls should not force checkpoint_context: %v", errs)
	}

	// Worker at >=6 tool calls without graph persistence IS prompted to save checkpoint.
	longWorker := &runLifecycle{
		info:              RunInfo{AgentKey: "worker"},
		checkpointAllowed: true,
		eventSequence:     6,
		toolCallCount:     6,
	}
	if _, errs, _ := (&runLifecycleHooks{run: longWorker}).Stop(t.Context(), nil); len(errs) == 0 {
		t.Fatal("worker with >=6 tool calls and no graph writeback should require checkpoint_context")
	}

	// Recording a fact or finding satisfies persistence on clean worker exit.
	h := &runLifecycleHooks{run: longWorker}
	h.PostToolUse(t.Context(), "record_fact", nil, nil, false)
	if _, errs, _ := h.Stop(t.Context(), nil); len(errs) != 0 {
		t.Fatalf("worker that persisted record_fact should exit cleanly, got: %v", errs)
	}

	// 0-byte exit_code==0 completed job does not block Stop.
	zero := 0
	nonZero := 1
	jobs := &executionJobs{
		ctx: t.Context(),
		jobs: map[string]*executionJob{
			"silent-ok": {record: db.ExecutionJob{ID: "silent-ok", Kind: "command", Status: "completed", ExitCode: &zero, OutputBytes: 0}},
			"failed-0b": {record: db.ExecutionJob{ID: "failed-0b", Kind: "command", Status: "failed", ExitCode: &nonZero, OutputBytes: 0}},
			"nonempty":  {record: db.ExecutionJob{ID: "nonempty", Kind: "command", Status: "completed", ExitCode: &zero, OutputBytes: 12}},
		},
	}
	_, unread := jobs.unsettled()
	if slices.Contains(unread, "silent-ok") {
		t.Fatalf("0-byte exit_code=0 job must not block Stop: unread=%v", unread)
	}
	if !slices.Contains(unread, "failed-0b") || !slices.Contains(unread, "nonempty") {
		t.Fatalf("non-zero or non-empty unread jobs must still be reported: unread=%v", unread)
	}
}

func TestExecutionJobsEfficiencyAndHeadTail(t *testing.T) {
	// 1. executionJobTool.Prompt() returns "" and Bash yield_ms defaults to 30000.
	base := executionBaseTools([]actool.CoreTool{actool.NewBash()})
	reg := actool.NewRegistry(base...)
	for _, tool := range base {
		if jt, ok := tool.(*executionJobTool); ok {
			if jt.Prompt() != "" {
				t.Fatalf("%s executionJobTool.Prompt() must be empty, got %q", jt.Name(), jt.Prompt())
			}
		}
	}
	for _, s := range reg.Schemas() {
		if s.Name == "Bash" {
			props := s.InputSchema["properties"].(map[string]any)
			yield := props["yield_ms"].(map[string]any)
			if yield["default"] != 30000 {
				t.Fatalf("Bash yield_ms default = %v, want 30000", yield["default"])
			}
			// Description must not be duplicated via Prompt().
			if strings.Count(s.Description, "Run a command inside the engagement sandbox.") != 1 {
				t.Fatalf("Bash description duplicated: %q", s.Description)
			}
		}
	}

	// 2. readInitialOutput uses head (60%) + tail (40%) for >16 KiB printable UTF-8 text.
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	headMarker := "HEAD_START_MARKER\n"
	middle := strings.Repeat("middle-line-data-0123456789\n", 1200) // ~33 KiB
	tailMarker := "FINAL_EOF_ERROR_SUMMARY: exit 1\n"
	content := headMarker + middle + tailMarker
	if err := root.WriteFile("big.log", []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(content))
	rec := db.ExecutionJob{
		ID:           "big-1",
		Status:       "completed",
		OutputPath:   "big.log",
		OutputBytes:  int64(len(content)),
		OutputSHA256: hex.EncodeToString(sum[:]),
	}
	jobs := &executionJobs{ctx: t.Context(), root: root, jobs: map[string]*executionJob{}}
	initial, err := jobs.readInitialOutput(rec, 16384)
	if err != nil {
		t.Fatal(err)
	}
	if !initial.Truncated || initial.Integrity != "verified" {
		t.Fatalf("expected truncated verified initial output: %+v", initial)
	}
	if !strings.Contains(initial.Output, "HEAD_START_MARKER") || !strings.Contains(initial.Output, "FINAL_EOF_ERROR_SUMMARY: exit 1") {
		t.Fatalf("head+tail slice dropped head or EOF summary: len=%d", len(initial.Output))
	}
	if !strings.Contains(initial.Output, "bytes omitted; use TaskOutput(offset_bytes=") {
		t.Fatalf("missing omission marker in head+tail slice")
	}

	// 3. TaskOutput auto-blocks when timeout_ms > 0 is passed explicitly without block=true.
	done := make(chan struct{})
	job := &executionJob{
		done: done,
		record: db.ExecutionJob{
			ID:         "bg-wait",
			Kind:       "command",
			Status:     "running",
			OutputPath: "big.log",
		},
	}
	jobs.jobs["bg-wait"] = job
	go func() {
		time.Sleep(40 * time.Millisecond)
		job.mu.Lock()
		job.record.Status = "completed"
		job.record.OutputBytes = int64(len(content))
		job.record.OutputSHA256 = hex.EncodeToString(sum[:])
		job.mu.Unlock()
		close(done)
	}()
	res, err := jobs.lookup(t.Context(), json.RawMessage(`{"task_id":"bg-wait","timeout_ms":2000}`), false)
	if err != nil || res.IsError {
		t.Fatalf("TaskOutput auto-block failed: err=%v res=%s", err, resultText(res))
	}
	got := jobReceipt(t, res)
	if got.Job.Status != "completed" {
		t.Fatalf("TaskOutput with timeout_ms=2000 did not auto-block; got status=%q", got.Job.Status)
	}
}

func TestToolCallLoopGuardAndBudgetWatermarks(t *testing.T) {
	g := newToolCallLoopGuard()
	in := []byte(`{"b":2, "a":1}`)
	inSame := []byte(`{"a":1,"b":2}`)

	// 1st failure: no warning, not blocked.
	if blk, _ := g.CheckPre("Bash", in); blk {
		t.Fatal("1st call must not be blocked")
	}
	if notes := g.RecordOutcome("Bash", in, "err", true); len(notes) != 0 {
		t.Fatalf("1st failure should not warn: %v", notes)
	}
	// 2nd consecutive identical failure (canonical key order): warns.
	if blk, _ := g.CheckPre("Bash", inSame); blk {
		t.Fatal("2nd call must not be blocked yet")
	}
	notes := g.RecordOutcome("Bash", inSame, "err", true)
	if len(notes) != 1 || !strings.Contains(notes[0], "2 consecutive identical failures") {
		t.Fatalf("expected 2nd-failure warning, got %v", notes)
	}
	// 3rd consecutive identical failure: short-circuit blocked.
	if blk, msg := g.CheckPre("Bash", in); !blk || !strings.Contains(msg, "loop guard") {
		t.Fatalf("3rd consecutive identical failure must be blocked: blk=%v msg=%q", blk, msg)
	}

	// 4 consecutive HTTP 403/429 responses trigger backoff notice.
	g2 := newToolCallLoopGuard()
	for i := range 4 {
		n := g2.RecordOutcome("WebFetch", []byte(`{"url":"https://t.example/`+string(rune('a'+i))+`"}`), "HTTP/1.1 429 Too Many Requests", false)
		if i < 3 && len(n) != 0 {
			t.Fatalf("unexpected early throttle notice on call %d: %v", i+1, n)
		}
		if i == 3 && (len(n) != 1 || !strings.Contains(n[0], "4 consecutive errors or HTTP 403/429")) {
			t.Fatalf("expected 4-streak throttle notice, got %v", n)
		}
	}

	// 4 identical error calls in last 8 (non-consecutive) also block.
	g3 := newToolCallLoopGuard()
	for i := range 4 {
		g3.RecordOutcome("Bash", []byte(`{"command":"fail"}`), "err", true)
		g3.RecordOutcome("Bash", []byte(`{"command":"ok"}`), "ok", false)
		_ = i
	}
	if blk, msg := g3.CheckPre("Bash", []byte(`{"command":"fail"}`)); !blk || !strings.Contains(msg, "last 8") {
		t.Fatalf("4 identical errors in last 8 must block: blk=%v msg=%q", blk, msg)
	}

	// 50% and 80% budget watermarks fire once each.
	g4 := newToolCallLoopGuard()
	now := time.Now()
	if got := g4.CheckBudgetWatermark(2, 10, now, 0, now); got != "" {
		t.Fatalf("20%% should not warn: %q", got)
	}
	if got := g4.CheckBudgetWatermark(5, 10, now, 0, now); !strings.Contains(got, "50% budget") {
		t.Fatalf("50%% should warn once, got %q", got)
	}
	if got := g4.CheckBudgetWatermark(6, 10, now, 0, now); got != "" {
		t.Fatalf("60%% should not repeat 50%% warning: %q", got)
	}
	if got := g4.CheckBudgetWatermark(8, 10, now, 0, now); !strings.Contains(got, "80% budget") {
		t.Fatalf("80%% should warn once, got %q", got)
	}
	if got := g4.CheckBudgetWatermark(9, 10, now, 0, now); got != "" {
		t.Fatalf("90%% should not repeat 80%% warning: %q", got)
	}
}

func TestLoopGuardEndToEndSessionNeverMutatesSystem(t *testing.T) {
	oldPolicy, oldResolve, oldAugment, oldStore := FindingTrafficBindingEnabled, ToolResolve, ToolAugment, OpenRunStore
	t.Cleanup(func() {
		FindingTrafficBindingEnabled, ToolResolve, ToolAugment, OpenRunStore = oldPolicy, oldResolve, oldAugment, oldStore
	})
	FindingTrafficBindingEnabled, ToolResolve, ToolAugment, OpenRunStore = nil, nil, nil, nil

	var execCount atomic.Int32
	failing := actool.Build(actool.Spec{
		Name:        "FlakyProbe",
		Description: "always fails",
		Schema:      map[string]any{"type": "object"},
		Run: func(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
			execCount.Add(1)
			return actool.Errorf("target error"), nil
		},
	})
	tools, _, cleanup := AugmentTools(t.Context(), "worker", []actool.CoreTool{failing})
	defer cleanup()

	var seenSystems [][]string
	var sawWarn, sawBlock bool
	turn := 0
	prov := &aliasDispatchProvider{
		onReq: func(req llm.CompletionRequest) (llm.Message, string) {
			turn++
			seenSystems = append(seenSystems, slices.Clone(req.System))
			for _, m := range req.Messages {
				for _, b := range m.Content {
					if b.Type == llm.BlockToolResult {
						txt := blocksText(b.Content)
						if strings.Contains(txt, "2 consecutive identical failures") {
							sawWarn = true
						}
						if strings.Contains(txt, "KUDETA loop guard: blocked") {
							sawBlock = true
						}
					}
				}
			}
			if turn <= 3 {
				return llm.Message{
					Role: llm.RoleAssistant,
					Content: []llm.ContentBlock{{
						Type:  llm.BlockToolUse,
						ID:    "t" + string(rune('0'+turn)),
						Name:  "FlakyProbe",
						Input: json.RawMessage(`{}`),
					}},
				}, "tool_use"
			}
			return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("pivoted")}}, "end_turn"
		},
	}

	_, _, err := captureRun(t.Context(), agentcore.Options{
		Provider:       prov,
		SystemPrompt:   []string{"static-system-prefix"},
		Tools:          tools,
		PermissionMode: permission.ModeBypass,
		WorkingDir:     t.TempDir(),
		MaxTurns:       5,
		NonStreaming:   true,
	}, "run flaky probe", nil)
	if err != nil {
		t.Fatal(err)
	}
	if execCount.Load() != 2 {
		t.Fatalf("expected 3rd identical failing call short-circuited (execCount=2), got %d", execCount.Load())
	}
	if !sawWarn || !sawBlock {
		t.Fatalf("missing loop guard signals: sawWarn=%v sawBlock=%v", sawWarn, sawBlock)
	}
	for i, sys := range seenSystems {
		if !slices.Equal(sys, []string{"static-system-prefix"}) {
			t.Fatalf("turn %d mutated System: %v", i+1, sys)
		}
	}
}

func TestRoleToolSlimmingAndFindingIDGuidance(t *testing.T) {
	oldPolicy, oldResolve, oldAugment, oldStore := FindingTrafficBindingEnabled, ToolResolve, ToolAugment, OpenRunStore
	t.Cleanup(func() {
		FindingTrafficBindingEnabled, ToolResolve, ToolAugment, OpenRunStore = oldPolicy, oldResolve, oldAugment, oldStore
	})
	ToolResolve, ToolAugment, OpenRunStore = nil, nil, nil

	// 1. Reporter gets no exec/WebFetch/Monitor/Task*/checkpoint tools.
	repTools, repDef, cleanupRep := AugmentTools(t.Context(), "reporter", nil)
	defer cleanupRep()
	if len(repTools) != 0 || len(repDef.Deferred) != 0 {
		t.Fatalf("reporter with nil base should have 0 built-in exec tools, got %d tools / %d deferred", len(repTools), len(repDef.Deferred))
	}

	// 2. Planner drops graph_overview, list_goals, Monitor, Task*, checkpoint_context.
	ts := NewToolSet(nil, "planner")
	plTools, _, cleanupPl := AugmentTools(t.Context(), "planner", ts.PlannerTools())
	defer cleanupPl()
	plNames := map[string]bool{}
	for _, tool := range plTools {
		plNames[tool.Name()] = true
	}
	for _, dropped := range []string{"graph_overview", "list_goals", "Monitor", "TaskOutput", "TaskList", "TaskStop", "checkpoint_context"} {
		if plNames[dropped] {
			t.Errorf("planner should not include %q", dropped)
		}
	}
	if !plNames["add_intent"] || !plNames["prove_goal"] || !plNames["report_finding"] {
		t.Errorf("planner missing core tools: %v", plNames)
	}

	// 3. findingIDGuidance appears ONCE in system prompt, not repeated on individual tools.
	FindingTrafficBindingEnabled = func() bool { return true }
	fwTools, fwDef, cleanupFW := AugmentTools(t.Context(), "worker", []actool.CoreTool{ts.listFindings(), ts.nodeDetail(), ts.addFinding()})
	defer cleanupFW()
	if !strings.Contains(fwDef.FindingGuidance, "Finding ID conventions") {
		t.Fatalf("system FindingGuidance missing findingIDGuidance: %q", fwDef.FindingGuidance)
	}
	for _, tool := range fwTools {
		if strings.Contains(tool.Description(), "Finding ID conventions") {
			t.Errorf("tool %q should not duplicate findingIDGuidance in its description", tool.Name())
		}
	}
}

func TestP2ToolAndBrowserAndCompactorFixes(t *testing.T) {
	// 1. record_fact schema requires summary, and node_detail omits phantom asset_neighbors.
	ts := NewToolSet(nil, "worker")
	rf := ts.recordFact()
	reqFields, _ := rf.InputSchema()["required"].([]string)
	if !slices.Contains(reqFields, "summary") {
		t.Fatalf("record_fact required=%v, want summary", rf.InputSchema()["required"])
	}
	nd := ts.nodeDetail()
	if strings.Contains(nd.Description(), "asset_neighbors") {
		t.Fatalf("node_detail description still references phantom asset_neighbors: %q", nd.Description())
	}

	// 2. list_assets empty dsl gives syntax hint.
	la := ts.listAssets()
	// With nil asset store it says AssetStore not initialized; test description and error format via non-nil stub check.
	if strings.Contains(la.Description(), "asset_neighbors") {
		t.Fatal("list_assets referenced asset_neighbors")
	}

	// 3. Planner.ClearTaskTodos removes cached todos cleanly.
	p := NewPlanner(nil, "m", t.TempDir(), nil, 0, 1)
	p.todos[7] = actool.NewTodoStore()
	p.todosByTask[99] = 7
	p.ClearTaskTodos(99)
	if len(p.todos) != 0 || len(p.todosByTask) != 0 {
		t.Fatalf("ClearTaskTodos did not evict entries: todos=%v map=%v", p.todos, p.todosByTask)
	}

	// 4. Browser default UA injected unless custom --user-agent is supplied.
	defArgs := playwrightLaunchArgs(nil, "http://127.0.0.1:18181", "/out")
	joined := strings.Join(defArgs, " ")
	if !strings.Contains(joined, "--user-agent "+defaultBrowserUserAgent) || strings.Contains(joined, "HeadlessChrome") {
		t.Fatalf("default browser UA not applied cleanly: %v", defArgs)
	}
	customArgs := playwrightLaunchArgs([]string{"--user-agent", "CustomUA/1.0"}, "http://127.0.0.1:18181", "/out")
	if strings.Count(strings.Join(customArgs, " "), "--user-agent") != 1 || !strings.Contains(strings.Join(customArgs, " "), "CustomUA/1.0") {
		t.Fatalf("custom --user-agent was overwritten or duplicated: %v", customArgs)
	}

	// 5. Browser reuses lifecycleFrom(ctx).execution when available and does not close shared state.
	shared := &executionState{ctx: t.Context()}
	run := &runLifecycle{execution: shared}
	ctx := context.WithValue(t.Context(), runLifecycleKey{}, run)
	stub := CachedBrowserToolStubs([]CachedToolSchema{{Name: "mcp__browser__browser_navigate"}})
	wrapped := IsolateBrowserToolsNamed(ctx, "browser", stub, "playwright-mcp", nil, nil)
	bt := wrapped[0].(*isolatedBrowserTool)
	if bt.browser.state != shared || !bt.browser.sharedState {
		t.Fatal("isolated browser did not reuse lifecycleFrom(ctx).execution")
	}
	bt.closeNetwork()
	if shared.isClosed() {
		t.Fatal("closing browser prematurely closed shared run executionState")
	}

	// 6. Compactor foldBlocksConcurrent runs with concurrency bounded to maxFoldConcurrency (3).
	var inFlight, maxObserved atomic.Int32
	var mu sync.Mutex
	var completed int
	blocks := make([]block, 7)
	c := NewCompactor(nil, "m")
	c.foldBlocksConcurrent(t.Context(), blocks, func(block) {
		cur := inFlight.Add(1)
		for {
			prev := maxObserved.Load()
			if cur <= prev || maxObserved.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		inFlight.Add(-1)
		mu.Lock()
		completed++
		mu.Unlock()
	})
	if completed != 7 {
		t.Fatalf("completed=%d want 7", completed)
	}
	if maxObserved.Load() > maxFoldConcurrency || maxObserved.Load() < 2 {
		t.Fatalf("concurrency maxObserved=%d want in [2, %d]", maxObserved.Load(), maxFoldConcurrency)
	}
}

func TestSandboxGuidanceCodeOwnedTailAndZeroEmDashes(t *testing.T) {
	// Even with a legacy DB override missing sandboxNetworkGuidance, code-owned
	// runtime tails ensure worker, planner, and pentest always receive it once.
	stubPrompt(t, func(key string) (string, bool) {
		return "LEGACY CUSTOM PROMPT FOR " + key, true
	})
	for name, sys := range map[string]string{
		"worker":  workerSystem("", "", "/data", "/work"),
		"planner": plannerSystem("goal", "/data", "/work"),
		"pentest": chatSystem("pentest", "/data", "/work"),
	} {
		if strings.Count(sys, "Sandbox network and DNS guidance:") != 1 {
			t.Errorf("%s expected exactly 1 sandboxNetworkGuidance tail, got %d", name, strings.Count(sys, "Sandbox network and DNS guidance:"))
		}
	}
	// Dedup check when override already contains the block.
	stubPrompt(t, func(string) (string, bool) { return workerDefaultTmpl + sandboxNetworkGuidance, true })
	if n := strings.Count(workerSystem("", "", "/data", "/work"), "Sandbox network and DNS guidance:"); n != 1 {
		t.Fatalf("sandboxNetworkGuidance duplicated (%d times)", n)
	}

	// Zero em dashes and zero phantom references across all built-in templates and edited skills.
	stubPrompt(t, nil)
	texts := map[string]string{
		"ReporterDefaultPrompt": ReporterDefaultPrompt,
		"RetesterDefaultPrompt": RetesterDefaultPrompt,
		"DefaultAssistantPrompt": DefaultAssistantPrompt,
		"workerRuntimeBlock":    workerRuntimeBlock,
		"plannerRuntimeBlock":   plannerRuntimeBlock,
		"mainAgentRuntimeBlock": mainAgentRuntimeBlock,
		"settleWrapUpPrompt":    settleWrapUpPrompt,
		"plannerWrapUpDefault":  plannerWrapUpDefault,
		"mainAgentWrapUpDefault": mainAgentWrapUpDefault,
		"workerTaskTimeoutDefault": workerTaskTimeoutDefault,
		"plannerTaskTimeoutDefault": plannerTaskTimeoutDefault,
		"compressionSystemPrompt": compressionSystemPrompt,
		"antiSlopDirective":     antiSlopDirective(),
	}
	for k, v := range BuiltinPromptSeeds() {
		texts["seed:"+k] = v
	}
	for name, txt := range texts {
		if strings.Contains(txt, "\u2014") {
			t.Errorf("%s contains em dash (U+2014)", name)
		}
		if strings.Contains(txt, "asset_neighbors") {
			t.Errorf("%s contains phantom ref asset_neighbors", name)
		}
		if strings.Contains(txt, "sites_without_endpoints") {
			t.Errorf("%s contains phantom ref sites_without_endpoints", name)
		}
	}
	if strings.Contains(autoDefaultTmpl, "update_skill ") || !strings.Contains(autoDefaultTmpl, "update_skill_file") {
		t.Fatal("autoDefaultTmpl must reference update_skill_file")
	}

	// Skill hygiene checks.
	skillRoot := filepath.Join("..", "skills")
	apiReconPath := filepath.Join(skillRoot, "api-recon", "SKILL.md")
	apiReconBytes, err := os.ReadFile(apiReconPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(apiReconBytes) > 4096 {
		t.Fatalf("skills/api-recon/SKILL.md size=%d exceeds 4 KiB", len(apiReconBytes))
	}
	if strings.Contains(string(apiReconBytes), "cp skills/api-recon/scripts/") {
		t.Fatal("skills/api-recon/SKILL.md still has broken relative scripts copy path")
	}
	for _, rel := range []string{
		filepath.Join("api-recon", "SKILL.md"),
		filepath.Join("api-recon", "reference.md"),
		filepath.Join("nodriver", "SKILL.md"),
		filepath.Join("web-browser", "SKILL.md"),
	} {
		data, err := os.ReadFile(filepath.Join(skillRoot, rel))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "\u2014") {
			t.Errorf("skills/%s contains em dash (U+2014)", rel)
		}
	}
	nodriverData, _ := os.ReadFile(filepath.Join(skillRoot, "nodriver", "SKILL.md"))
	if !strings.Contains(string(nodriverData), "ask_operator") || strings.Contains(string(nodriverData), "Solve what the challenge asks") {
		t.Fatal("skills/nodriver/SKILL.md must escalate interactive challenges to ask_operator")
	}
}

func TestWave7A2ToolFlagsAutoTrimCompactionAndContextPressure(t *testing.T) {
	// 1. list_task_credentials and expand_digest must be read-only and concurrency-safe.
	ts := NewToolSet(nil, "worker")
	for _, tool := range []actool.CoreTool{ts.listTaskCredentials(), ts.expandDigest()} {
		if !tool.IsReadOnly(nil) {
			t.Errorf("%s IsReadOnly = false, want true", tool.Name())
		}
		if !tool.IsConcurrencySafe(nil) {
			t.Errorf("%s IsConcurrencySafe = false, want true", tool.Name())
		}
	}

	// 2. spawn_agent description aligns with plannerDefaultTmpl and has no em dashes.
	spawnDesc := ts.SpawnAgentTool().Description()
	if strings.Contains(spawnDesc, "\u2014") {
		t.Fatalf("spawn_agent description contains em dash: %q", spawnDesc)
	}
	for _, want := range []string{"side-probe", "add_intent", "await_agent"} {
		if !strings.Contains(spawnDesc, want) {
			t.Errorf("spawn_agent description missing %q: %q", want, spawnDesc)
		}
	}

	// 3. auto default catalog omits report_finding, and task-less auto ChatAgent drops report_finding.
	for _, seed := range BuiltinToolSeeds() {
		if seed.Key == "report_finding" && slices.Contains(seed.Agents, "auto") {
			t.Fatalf("report_finding must not be bound to task-less auto by default: %v", seed.Agents)
		}
	}
	prevAug, prevRes, prevStore := ToolAugment, ToolResolve, OpenRunStore
	t.Cleanup(func() { ToolAugment, ToolResolve, OpenRunStore = prevAug, prevRes, prevStore })
	ToolResolve, OpenRunStore = nil, nil
	ToolAugment = func(context.Context, string) ([]actool.CoreTool, DeferredInfo, func()) {
		return []actool.CoreTool{ts.addFinding(), ts.listCompanies()}, DeferredInfo{}, nil
	}
	var autoSeenTools []string
	autoProv := &aliasDispatchProvider{
		onReq: func(req llm.CompletionRequest) (llm.Message, string) {
			for _, s := range req.Tools {
				autoSeenTools = append(autoSeenTools, s.Name)
			}
			return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("ok")}}, "end_turn"
		},
	}
	ca := NewChatAgent(autoProv, "m", t.TempDir(), nil, 100000)
	ca.SetNonStreaming(func() bool { return true })
	if _, err := ca.Chat(t.Context(), "auto", "s-auto", "status", 1, time.Minute, false, nil); err != nil {
		t.Fatalf("auto Chat failed: %v", err)
	}
	if slices.Contains(autoSeenTools, "report_finding") {
		t.Fatalf("task-less auto chat exposed broken report_finding tool: %v", autoSeenTools)
	}
	if !slices.Contains(autoSeenTools, "list_companies") {
		t.Fatalf("task-less auto chat dropped valid tool list_companies: %v", autoSeenTools)
	}

	// 4. compactionConfig propagates MaxOutputTokens cleanly when configured.
	ccDefault := compactionConfig(0)
	if ccDefault.ContextWindow != defaultWindowK*1000 || ccDefault.MaxOutputTokens != 0 {
		t.Fatalf("default compactionConfig = %+v", ccDefault)
	}
	ccCustom := compactionConfig(128000, 16384)
	if ccCustom.ContextWindow != 128000 || ccCustom.MaxOutputTokens != 16384 {
		t.Fatalf("custom compactionConfig = %+v", ccCustom)
	}

	// 5. CheckContextPressure fires once at >=65% and once at >=85%.
	g := newToolCallLoopGuard()
	if got := g.CheckContextPressure(0, 100000); got != "" {
		t.Fatalf("zero tokens should not warn: %q", got)
	}
	if got := g.CheckContextPressure(64000, 100000); got != "" {
		t.Fatalf("64%% should not warn: %q", got)
	}
	if got := g.CheckContextPressure(65000, 100000); !strings.Contains(got, "65% full") || strings.Contains(got, "\n") || strings.Contains(got, "\u2014") {
		t.Fatalf("65%% should emit single-line notice without em dash, got %q", got)
	}
	if got := g.CheckContextPressure(75000, 100000); got != "" {
		t.Fatalf("75%% should not repeat 65%% notice: %q", got)
	}
	if got := g.CheckContextPressure(85000, 100000); !strings.Contains(got, "85% full") || strings.Contains(got, "\n") || strings.Contains(got, "\u2014") {
		t.Fatalf("85%% should emit single-line notice without em dash, got %q", got)
	}
	if got := g.CheckContextPressure(95000, 100000); got != "" {
		t.Fatalf("95%% should not repeat 85%% notice: %q", got)
	}

	// Jumping straight to >=85% suppresses 65% and emits only 85% once.
	gJump := newToolCallLoopGuard()
	if got := gJump.CheckContextPressure(90000, 100000); !strings.Contains(got, "90% full") || !strings.Contains(got, "Compaction is imminent") {
		t.Fatalf("90%% jump should emit 85%%-tier notice, got %q", got)
	}
	if got := gJump.CheckContextPressure(92000, 100000); got != "" {
		t.Fatalf("subsequent call after jump should not repeat notice: %q", got)
	}
}

func TestContextPressureEndToEndOnToolResultsNeverMutatesSystem(t *testing.T) {
	oldPolicy, oldResolve, oldAugment, oldStore := FindingTrafficBindingEnabled, ToolResolve, ToolAugment, OpenRunStore
	t.Cleanup(func() {
		FindingTrafficBindingEnabled, ToolResolve, ToolAugment, OpenRunStore = oldPolicy, oldResolve, oldAugment, oldStore
	})
	FindingTrafficBindingEnabled, ToolResolve, ToolAugment, OpenRunStore = nil, nil, nil, nil

	probe := actool.Build(actool.Spec{
		Name:        "ContextProbe",
		Description: "returns ok",
		Schema:      map[string]any{"type": "object"},
		Run: func(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
			return actool.Text("probe-ok"), nil
		},
	})

	for _, nonStreaming := range []bool{true, false} {
		name := "stream"
		if nonStreaming {
			name = "complete"
		}
		t.Run(name, func(t *testing.T) {
			tools, _, cleanup := AugmentTools(t.Context(), "worker", []actool.CoreTool{probe})
			defer cleanup()

			var seenSystems [][]string
			var saw65, saw85 bool
			turn := 0
			prov := &usageScriptedProvider{
				onReq: func(req llm.CompletionRequest) (llm.Message, string, llm.Usage) {
					turn++
					seenSystems = append(seenSystems, slices.Clone(req.System))
					for _, m := range req.Messages {
						for _, b := range m.Content {
							if b.Type == llm.BlockToolResult {
								txt := blocksText(b.Content)
								if strings.Contains(txt, "[KUDETA context notice]") && strings.Contains(txt, "66% full") {
									saw65 = true
								}
								if strings.Contains(txt, "[KUDETA context notice]") && strings.Contains(txt, "86% full") {
									saw85 = true
								}
							}
						}
					}
					switch turn {
					case 1:
						return llm.Message{
							Role: llm.RoleAssistant,
							Content: []llm.ContentBlock{{Type: llm.BlockToolUse, ID: "c1", Name: "ContextProbe", Input: json.RawMessage(`{}`)}},
						}, "tool_use", llm.Usage{InputTokens: 65000, OutputTokens: 1000}
					case 2:
						return llm.Message{
							Role: llm.RoleAssistant,
							Content: []llm.ContentBlock{{Type: llm.BlockToolUse, ID: "c2", Name: "ContextProbe", Input: json.RawMessage(`{}`)}},
						}, "tool_use", llm.Usage{InputTokens: 85000, OutputTokens: 1000}
					default:
						return llm.Message{
							Role:    llm.RoleAssistant,
							Content: []llm.ContentBlock{llm.TextBlock("wrapped up")},
						}, "end_turn", llm.Usage{InputTokens: 87000, OutputTokens: 200}
					}
				},
			}

			_, _, err := captureRun(t.Context(), agentcore.Options{
				Provider:       prov,
				SystemPrompt:   []string{"static-system-prefix"},
				Tools:          tools,
				PermissionMode: permission.ModeBypass,
				WorkingDir:     t.TempDir(),
				MaxTurns:       5,
				Compaction:     compactionConfig(100000),
				NonStreaming:   nonStreaming,
			}, "probe context", nil)
			if err != nil {
				t.Fatal(err)
			}
			if !saw65 || !saw85 {
				t.Fatalf("missing context pressure notices: saw65=%v saw85=%v", saw65, saw85)
			}
			for i, sys := range seenSystems {
				if !slices.Equal(sys, []string{"static-system-prefix"}) {
					t.Fatalf("turn %d mutated System: %v", i+1, sys)
				}
			}
		})
	}
}

type usageScriptedProvider struct {
	onReq func(llm.CompletionRequest) (llm.Message, string, llm.Usage)
}

func (p *usageScriptedProvider) Complete(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	msg, stop, usage := p.onReq(req)
	return msg, stop, usage, nil
}

func (p *usageScriptedProvider) Stream(_ context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		msg, stop, usage := p.onReq(req)
		if !yield(llm.StreamEvent{Type: llm.SEMessageStart, Usage: llm.Usage{InputTokens: usage.InputTokens}}, nil) {
			return
		}
		for _, b := range msg.Content {
			switch b.Type {
			case llm.BlockText:
				if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: b.Text}, nil) {
					return
				}
			case llm.BlockToolUse:
				if !yield(llm.StreamEvent{Type: llm.SEToolUseStart, ToolID: b.ID, ToolName: b.Name}, nil) {
					return
				}
				if !yield(llm.StreamEvent{Type: llm.SEToolInputJSON, Text: string(b.Input)}, nil) {
					return
				}
			}
		}
		if !yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: stop, Usage: usage}, nil) {
			return
		}
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}
