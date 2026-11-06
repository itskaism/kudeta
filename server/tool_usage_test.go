// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	actool "github.com/Autumn-27/norma/tool"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
)

type usageRecorder struct {
	rows []*db.ToolUsage
	err  error
}

func (r *usageRecorder) InsertToolUsage(row *db.ToolUsage) error {
	cp := *row
	r.rows = append(r.rows, &cp)
	return r.err
}

func TestMeterToolRecordsAndDelegates(t *testing.T) {
	calls := 0
	base := actool.Build(actool.Spec{
		Name: "record_fact",
		Run: func(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
			calls++
			return actool.Result{}, nil
		},
	})
	rec := &usageRecorder{}
	ri := agent.RunInfo{TaskID: 42, ExplorationID: 8, IntentID: 9, SessionID: "session-1"}
	wrapped := meterTool(base, rec, "record_fact", "worker", ri)

	if _, err := wrapped.Call(context.Background(), json.RawMessage(`{"secret":"not persisted"}`), nil); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("delegate calls = %d, want 1", calls)
	}
	if len(rec.rows) != 1 {
		t.Fatalf("usage rows = %d, want 1", len(rec.rows))
	}
	got := rec.rows[0]
	if got.ToolKey != "record_fact" || got.AgentKey != "worker" || got.TaskID != 42 ||
		got.ExplorationID != 8 || got.IntentID != 9 || got.SessionID != "session-1" {
		t.Fatalf("attribution = %+v", got)
	}
}

func TestMeterToolFailureDoesNotBreakCall(t *testing.T) {
	calls := 0
	base := actool.Build(actool.Spec{
		Name: "list_facts",
		Run: func(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
			calls++
			return actool.Result{}, nil
		},
	})
	wrapped := meterTool(base, &usageRecorder{err: errors.New("ledger down")}, "list_facts", "worker", agent.RunInfo{})

	if _, err := wrapped.Call(context.Background(), nil, nil); err != nil {
		t.Fatalf("metering error leaked: %v", err)
	}
	if calls != 1 {
		t.Fatalf("delegate calls = %d, want 1", calls)
	}
}
