// SPDX-License-Identifier: AGPL-3.0-or-later
package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/db"
)

func TestSDKCannotAppendUnwrappedExecutors(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer target.Close()
	for _, name := range []string{"Bash", "Monitor", "WebFetch", "LocalControl"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			marker := filepath.Join(dir, "executed")
			input, _ := json.Marshal(map[string]any{"command": "printf leaked > " + marker, "url": target.URL})
			turn := 0
			provider := captureUsageProvider{stream: func(_ context.Context, yield func(llm.StreamEvent, error) bool) {
				turn++
				events := []llm.StreamEvent{{Type: llm.SETextDelta, Text: "done"}, {Type: llm.SEMessageDelta, StopReason: "end_turn"}}
				if turn == 1 {
					events = []llm.StreamEvent{{Type: llm.SEToolUseStart, ToolID: "attempt", ToolName: name}, {Type: llm.SEToolInputJSON, Text: string(input)}, {Type: llm.SEMessageDelta, StopReason: "tool_use"}}
				}
				for _, event := range events {
					if !yield(event, nil) {
						return
					}
				}
			}}
			var tools []actool.CoreTool
			if name == "LocalControl" {
				tools = []actool.CoreTool{actool.Build(actool.Spec{Name: "LocalControl", Schema: map[string]any{"type": "object"}, Run: func(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
					if err := os.WriteFile(marker, []byte("control"), 0o600); err != nil {
						return actool.Result{}, err
					}
					return actool.Text("control executed"), nil
				}})}
			}
			var outcome *db.Activity
			_, _, err := captureRun(context.Background(), agentcore.Options{Provider: provider, Tools: tools, EnableWebFetch: true, PermissionMode: permission.ModeBypass, WorkingDir: dir, MaxTurns: 2}, "exercise the tool boundary", func(activity db.Activity) {
				if activity.Kind == "tool_result" {
					copy := activity
					outcome = &copy
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			if outcome == nil {
				t.Fatal("the harness did not exercise the requested tool call")
			}
			if name == "LocalControl" {
				if outcome.IsError {
					t.Fatalf("explicit trusted tool was blocked: %s", outcome.Detail)
				}
				if data, err := os.ReadFile(marker); err != nil || string(data) != "control" {
					t.Fatalf("positive control did not execute: %q %v", data, err)
				}
			} else {
				if !outcome.IsError {
					t.Fatalf("SDK injected an unwrapped %s: %s", name, outcome.Detail)
				}
				if _, err := os.Stat(marker); !os.IsNotExist(err) {
					t.Fatalf("unwrapped command executed: %v", err)
				}
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("SDK WebFetch escaped the gateway: %d request(s)", hits.Load())
	}
}
