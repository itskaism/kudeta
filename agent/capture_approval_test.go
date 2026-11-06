// SPDX-License-Identifier: AGPL-3.0-or-later
// Approval lifecycle: rule/model verdict, manual decision, timeout and audit.

package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/guard"
	"github.com/itskaism/kudeta/intercept"
)

// drive the real SDK event → hook → decision → execution → audit path. A probe
// tool supplies the observable execution; no network or shell is involved.
func TestCaptureApprovalLifecycle(t *testing.T) {
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skip("no test database configured")
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })

	ic := intercept.New(d)
	priorTools, err := ic.GetEnabledTools()
	if err != nil {
		t.Fatal(err)
	}
	priorJudge := ic.GetJudgeConfig()
	t.Cleanup(func() {
		_ = ic.SetEnabledTools(priorTools)
		_ = ic.SetJudgeConfig(priorJudge)
	})
	if err := ic.SetEnabledTools([]string{"ApprovalAuditProbe"}); err != nil {
		t.Fatal(err)
	}
	// A one-second ask window makes the timeout row cheap.
	if err := ic.SetJudgeConfig(intercept.JudgeConfig{Enabled: true, AskTimeoutSeconds: 1, AskTimeoutAction: "allow"}); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name       string
		action     string
		manual     bool // resolve the pending row from the activity stream
		approve    bool
		toolFails  bool
		wantStatus string
		wantExec   string
	}{
		{name: "unparsable falls back to allow", action: "invalid", wantStatus: "allowed", wantExec: "succeeded"},
		{name: "model allows", action: "allow", wantStatus: "allowed", wantExec: "succeeded"},
		{name: "model denies", action: "deny", wantStatus: "denied", wantExec: "not_executed"},
		{name: "human approves a failing tool", action: "ask", manual: true, approve: true, toolFails: true, wantStatus: "allowed", wantExec: "failed"},
		{name: "human denies", action: "ask", manual: true, wantStatus: "denied", wantExec: "not_executed"},
		{name: "ask window times out to allow", action: "ask", wantStatus: "timeout", wantExec: "succeeded"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ic.SetReviewer(func(context.Context, int64, string, intercept.ReviewInput) (intercept.Decision, error) {
				return intercept.Decision{Action: tc.action, Message: "probe review", ProfileID: 7}, nil
			})
			g := guard.NewWithInterceptor(ic)
			taskID := "approval-" + strings.ReplaceAll(tc.name, " ", "-")
			cleanup := func() { _, _ = d.Exec(`DELETE FROM intercept_pending WHERE task_id=$1`, taskID) }
			cleanup()
			t.Cleanup(cleanup)

			ctx := intercept.WithTaskContext(t.Context(), taskID, "test-agent", func(a db.Activity) {
				if !tc.manual || a.Kind != "intercept_request" {
					return
				}
				var request struct {
					PendingID int64 `json:"pending_id"`
				}
				if err := json.Unmarshal([]byte(a.Detail), &request); err != nil {
					t.Error(err)
					return
				}
				if err := ic.Decide(request.PendingID, tc.approve); err != nil {
					t.Error(err)
				}
			})

			turn, runs := 0, 0
			provider := captureUsageProvider{stream: func(_ context.Context, yield func(llm.StreamEvent, error) bool) {
				turn++
				events := []llm.StreamEvent{{Type: llm.SETextDelta, Text: "done"}, {Type: llm.SEMessageDelta, StopReason: "end_turn"}}
				if turn == 1 {
					events = []llm.StreamEvent{
						{Type: llm.SEToolUseStart, ToolID: "probe-call", ToolName: "ApprovalAuditProbe"},
						{Type: llm.SEToolInputJSON, Text: `{}`},
						{Type: llm.SEMessageDelta, StopReason: "tool_use"},
					}
				}
				for _, ev := range events {
					if !yield(ev, nil) {
						return
					}
				}
			}}
			probe := tool.Build(tool.Spec{
				Name:   "ApprovalAuditProbe",
				Schema: map[string]any{"type": "object"},
				Run: func(context.Context, json.RawMessage, *tool.ToolContext) (tool.Result, error) {
					runs++
					if tc.toolFails {
						return tool.Errorf("probe failed"), nil
					}
					return tool.Text("probe succeeded"), nil
				},
			})

			if _, _, err := captureRun(ctx, agentcore.Options{
				Provider:       provider,
				Tools:          []tool.CoreTool{probe},
				Hooks:          g.Hooks(),
				PermissionMode: permission.ModeBypass,
				WorkingDir:     t.TempDir(),
				MaxTurns:       2,
			}, "record this review", nil); err != nil {
				t.Fatal(err)
			}

			rows, err := d.ListTaskIntercepts(taskID)
			if err != nil || len(rows) != 1 {
				t.Fatalf("review rows = %d, err = %v", len(rows), err)
			}
			detail, err := d.GetInterceptDetail(rows[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			audit := detail.Audit
			initial := tc.action
			if initial == "invalid" {
				initial = "allow"
			}
			wantUser := "record this review"
			if initial == "allow" {
				// Routine allows keep decision/execution metadata but drop the
				// bulky replay context and the user message.
				wantUser = ""
			}
			switch {
			case detail.Status != tc.wantStatus:
				t.Fatalf("status = %q, want %q", detail.Status, tc.wantStatus)
			case detail.DecisionSource != "model":
				t.Fatalf("decision source = %q, want model", detail.DecisionSource)
			case audit == nil:
				t.Fatal("no audit row")
			case audit.ExecutionStatus != tc.wantExec:
				t.Fatalf("execution = %q, want %q", audit.ExecutionStatus, tc.wantExec)
			case audit.ToolUseID != "probe-call":
				t.Fatalf("tool use id = %q", audit.ToolUseID)
			case audit.InitialAction != initial:
				t.Fatalf("initial action = %q, want %q", audit.InitialAction, initial)
			case audit.ModelFallback != (tc.action == "invalid"):
				t.Fatalf("model fallback = %t", audit.ModelFallback)
			case audit.ProfileID != 7:
				t.Fatalf("profile id = %d", audit.ProfileID)
			case audit.UserMessage != wantUser:
				t.Fatalf("user message = %q, want %q", audit.UserMessage, wantUser)
			}
			if initial == "allow" && (len(audit.Context) != 0 || audit.UserTruncated || audit.ContextTruncated) {
				t.Fatalf("routine allow kept replay context: %+v", audit)
			}
			wantRuns := 1
			if tc.wantExec == "not_executed" {
				wantRuns = 0
			}
			if runs != wantRuns {
				t.Fatalf("tool ran %d times, want %d", runs, wantRuns)
			}
		})
	}
}
