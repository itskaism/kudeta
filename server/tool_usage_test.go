// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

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

func TestMeterToolAppendsNonBlockingPostToolSteer(t *testing.T) {
	base := actool.Build(actool.Spec{
		Name: "WebFetch",
		Run: func(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
			return actool.Text("HTTP 200 OK"), nil
		},
	})
	rec := &usageRecorder{}
	wrapped := meterTool(base, rec, "WebFetch", "worker", agent.RunInfo{TaskID: 1})

	msgs := []string{"focus on /api/v2 headers"}
	ctx := withPostToolSteer(context.Background(), func() []string {
		out := msgs
		msgs = nil
		return out
	})
	res, err := wrapped.Call(ctx, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Content) != 2 || res.Content[0].Text != "HTTP 200 OK" {
		t.Fatalf("unexpected tool result content: %+v", res.Content)
	}
	if got := res.Content[1].Text; got == "" || got == "HTTP 200 OK" {
		t.Fatalf("missing post-tool steering block: %+v", res.Content)
	}
}

func TestToolUsageSinkBatchesFlushesAndFallsBackOnClose(t *testing.T) {
	var (
		batchCalls int
		batched    int
		fallback   int
	)
	sink := newToolUsageSinkWithFuncs(
		context.Background(),
		4,
		50*time.Millisecond,
		func(_ context.Context, rows []*db.ToolUsage) error {
			batchCalls++
			batched += len(rows)
			return nil
		},
		func(_ *db.ToolUsage) error {
			fallback++
			return nil
		},
	)

	for i := range 6 {
		if err := sink.InsertToolUsage(&db.ToolUsage{ToolKey: "Bash", TaskID: int64(i + 1)}); err != nil {
			t.Fatal(err)
		}
	}
	sink.Close()
	if batched != 6 || batchCalls < 2 {
		t.Fatalf("batched=%d batchCalls=%d, want 6 rows across >=2 flushes", batched, batchCalls)
	}

	// Calls after Close fall back synchronously without panicking.
	if err := sink.InsertToolUsage(&db.ToolUsage{ToolKey: "Read"}); err != nil {
		t.Fatal(err)
	}
	if fallback != 1 {
		t.Fatalf("fallback=%d, want 1", fallback)
	}
}
