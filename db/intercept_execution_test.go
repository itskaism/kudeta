// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"errors"
	"fmt"
	"testing"
)

func TestInterceptExecutionNavigation(t *testing.T) {
	d := openTest(t)
	approval := func(conv int64, task, toolUseID string, exact bool) int64 {
		t.Helper()
		correlation := "exact"
		if !exact {
			correlation = "ambiguous"
		}
		id, err := d.CreateInterceptPending(0, conv, task, "display-name-is-not-a-session-id", "Bash",
			[]byte(`{"command":"pwd"}`), "review", &InterceptAudit{ToolUseID: toolUseID, Correlation: correlation})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM intercept_pending WHERE id=$1`, id) })
		return id
	}
	conversation := func() int64 {
		t.Helper()
		conv, err := d.CreateConversation("test", "navigation", nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM conversations WHERE id=$1`, conv.ID) })
		return conv.ID
	}
	addConversationActivity := func(conv int64, kind, toolUseID string) int64 {
		t.Helper()
		seq, err := d.AppendConvActivity(conv, Activity{Worker: "test", Kind: kind, Tool: "Bash", ToolUseID: toolUseID, Summary: "pwd"})
		if err != nil {
			t.Fatal(err)
		}
		return seq
	}

	t.Run("conversation scope and duplicate id", func(t *testing.T) {
		first, second := conversation(), conversation()
		seq := addConversationActivity(first, "tool_use", "same-id")
		addConversationActivity(first, "tool_result", "same-id")
		addConversationActivity(second, "tool_use", "same-id")
		addConversationActivity(second, "tool_result", "same-id")
		for range 210 {
			addConversationActivity(first, "text", "")
		}
		id := approval(first, "", "same-id", true)
		got, err := d.GetInterceptExecution(id)
		if err != nil || got.Seq != seq || len(got.Items) != 2 || *got.ConversationID != first || got.Session != "" {
			t.Fatalf("wrong conversation target: %+v, %v", got, err)
		}
		addConversationActivity(first, "tool_use", "same-id")
		if _, err := d.GetInterceptExecution(id); !errors.Is(err, ErrInterceptExecutionUnavailable) {
			t.Fatal("duplicate call id picked an arbitrary execution")
		}
	})

	t.Run("task sessions and result pairing", func(t *testing.T) {
		task, err := d.CreateTask("navigation", "fixture", nil, 0, 600)
		if err != nil {
			t.Fatal(err)
		}
		exp := task.ExplorationID
		t.Cleanup(func() {
			_, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, task.ID)
			_, _ = d.Exec(`DELETE FROM explorations WHERE id=$1`, exp)
		})
		store := d.Exploration(exp)
		intent, err := store.AddIntent(map[string]any{"summary": "do not parse the agent label"}, 1, nil, "planner")
		if err != nil {
			t.Fatal(err)
		}
		segment := 3
		for _, tc := range []struct {
			worker, session string
			node            *int64
			mainSegment     *int
		}{
			{"work#7", fmt.Sprintf("intent:%d", intent), &intent, nil},
			{"planner", "plan", nil, nil},
			{"mainagent", "main:3", nil, &segment},
			{"mainagent", "main:0", nil, nil},
		} {
			callID := "call-" + tc.session
			activity := Activity{Worker: tc.worker, NodeID: tc.node, MainSeg: tc.mainSegment,
				Kind: "tool_use", Tool: "Bash", ToolUseID: callID, Summary: "pwd"}
			seq, err := store.AppendActivity(activity)
			if err != nil {
				t.Fatal(err)
			}
			activity.Kind = "tool_result"
			if _, err := store.AppendActivity(activity); err != nil {
				t.Fatal(err)
			}
			got, err := d.GetInterceptExecution(approval(0, fmt.Sprint(task.ID), callID, true))
			if err != nil || got.Seq != seq || got.Session != tc.session || len(got.Items) != 2 {
				t.Fatalf("wrong task session: %+v, %v", got, err)
			}
		}

		deletedCall := "deleted-session-call"
		deletedSeq, err := store.AppendActivity(Activity{Worker: "work#9", NodeID: &intent,
			Kind: "tool_use", Tool: "Bash", ToolUseID: deletedCall})
		if err != nil {
			t.Fatal(err)
		}
		deletedApproval := approval(0, fmt.Sprint(task.ID), deletedCall, true)
		if _, err := d.Exec(`DELETE FROM activity WHERE id=$1`, deletedSeq); err != nil {
			t.Fatal(err)
		}
		if _, err := d.GetInterceptExecution(deletedApproval); !errors.Is(err, ErrInterceptSessionDeleted) {
			t.Fatalf("deleted session: %v", err)
		}
		if _, err := d.Exec(`UPDATE tasks SET archived_at=NOW() WHERE id=$1`, task.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := d.GetInterceptExecution(deletedApproval); !errors.Is(err, ErrInterceptTaskDeleted) {
			t.Fatalf("archived task: %v", err)
		}
		if _, err := d.Exec(`UPDATE tasks SET archived_at=NULL WHERE id=$1`, task.ID); err != nil {
			t.Fatal(err)
		}

		pending := Activity{Worker: "work#7", NodeID: &intent, Kind: "tool_use", Tool: "Bash",
			ToolUseID: "unpaired", Summary: "pwd"}
		if _, err := store.AppendActivity(pending); err != nil {
			t.Fatal(err)
		}
		id := approval(0, fmt.Sprint(task.ID), "unpaired", true)
		if got, err := d.GetInterceptExecution(id); err != nil || len(got.Items) != 1 {
			t.Fatal("pending call is not navigable")
		}
		pending.Kind = "tool_result"
		pending.Worker = "different-worker"
		if _, err := store.AppendActivity(pending); err != nil {
			t.Fatal(err)
		}
		if _, err := d.GetInterceptExecution(id); !errors.Is(err, ErrInterceptExecutionUnavailable) {
			t.Fatal("cross-worker result was paired")
		}
	})

	if _, err := d.GetInterceptExecution(approval(conversation(), "", "missing", true)); !errors.Is(err, ErrInterceptSessionDeleted) {
		t.Fatalf("missing call: %v", err)
	}
	for _, id := range []int64{approval(conversation(), "", "", true), approval(conversation(), "", "duplicate", false)} {
		if _, err := d.GetInterceptExecution(id); !errors.Is(err, ErrInterceptExecutionUnavailable) {
			t.Fatalf("invented execution for %d", id)
		}
	}
	if got, err := d.GetInterceptExecution(-1); err != nil || got != nil {
		t.Fatal("missing approval not reported")
	}
	if _, err := d.GetInterceptExecution(approval(0, "not-a-task", "call", true)); !errors.Is(err, ErrInterceptExecutionUnavailable) {
		t.Fatal("non-numeric task id resolved")
	}
}
