// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/evidence"
)

type brokenRecorder struct{}

func (brokenRecorder) Record(context.Context, db.RecordFindingInput, []db.TrafficRef) (*db.RecordedFinding, error) {
	return nil, errors.New("fixture persistence failed")
}

// Non-HTTP findings must survive all three absent-traffic encodings and still
// wake the planner exactly once per stored report.
func TestReportFindingOptionalTrafficWithoutCapture(t *testing.T) {
	d := testDB(t)
	defer d.Close()
	task, err := d.CreateTask("TCP evidence", "fixture", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	ts := NewToolSet(nil, "")
	ts.ts, ts.taskID = d.Exploration(task.ExplorationID), task.ID
	ts.SetFindingRecorder(evidence.New(d, nil, t.TempDir()))
	notices := 0
	ts.notifyFinding = func(int64, string) { notices++ }

	for _, extra := range []string{"", `,"traffic_refs":[]`, `,"traffic_refs":null`} {
		input := `{"vulnclass":"TCP","severity":"low","summary":"verified TCP fixture","evidence":"command output proves the finding"` + extra + `}`
		res, err := ts.addFinding().Call(t.Context(), json.RawMessage(input), nil)
		if err != nil || !strings.HasPrefix(res.Flatten(), "finding recorded: ") {
			t.Fatalf("optional traffic rejected: %v %s", err, res.Flatten())
		}
		var recorded db.RecordedFinding
		if err := json.Unmarshal([]byte(strings.SplitN(res.Flatten(), "\n", 2)[1]), &recorded); err != nil {
			t.Fatal(err)
		}
		f, err := d.GetFinding(recorded.FindingID)
		if err != nil || f == nil || len(recorded.Traffic.Bindings) != 0 || f.Evidence != "command output proves the finding" {
			t.Fatalf("lost non-HTTP evidence: %+v %v", f, err)
		}
	}
	if notices != 3 {
		t.Fatalf("successful reports notified %d times", notices)
	}
}

// The write is atomic from the caller's point of view: a recorder failure
// neither notifies nor counts a write, and a reference-bearing report without
// any recorder says the finding was not registered.
func TestReportFindingAtomicContract(t *testing.T) {
	saved := FindingTrafficBindingEnabled
	FindingTrafficBindingEnabled = func() bool { return true }
	t.Cleanup(func() { FindingTrafficBindingEnabled = saved })

	d := testDB(t)
	defer d.Close()
	task, err := d.CreateTask("report contract", "fixture", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	ts := NewToolSet(nil, "")
	ts.ts, ts.taskID, ts.worker = d.Exploration(task.ExplorationID), task.ID, "fixture"
	notices := 0
	ts.notifyFinding = func(int64, string) { notices++ }
	report := func(body string) string {
		t.Helper()
		res, err := ts.addFinding().Call(t.Context(), json.RawMessage(body), nil)
		if err != nil {
			t.Fatal(err)
		}
		return res.Flatten()
	}

	ts.SetFindingRecorder(brokenRecorder{})
	if got := report(`{"vulnclass":"TEST","summary":"fail","severity":"low","traffic_refs":[{"traffic_id":"x"}]}`); !strings.Contains(got, "persistence failed") {
		t.Fatal(got)
	}
	if notices != 0 || ts.writes.Findings != 0 {
		t.Fatal("notified before commit")
	}

	// Legacy path: no recorder and no references writes through the store.
	ts.SetFindingRecorder(nil)
	lines := strings.SplitN(report(`{"vulnclass":"TEST","summary":"legacy report","severity":"low"}`), "\n", 2)
	if len(lines) != 2 {
		t.Fatal(lines)
	}
	var recorded db.RecordedFinding
	if err := json.Unmarshal([]byte(lines[1]), &recorded); err != nil {
		t.Fatal(err)
	}
	if lines[0] != fmt.Sprintf("finding recorded: %d", recorded.NodeID) || recorded.FindingID <= 0 || notices != 1 {
		t.Fatal(lines)
	}
	f, err := d.GetFinding(recorded.FindingID)
	if err != nil || f == nil || f.NodeID == nil || *f.NodeID != recorded.NodeID {
		t.Fatalf("wrong finding/node mapping: %+v %v", f, err)
	}

	if got := report(`{"vulnclass":"TEST","summary":"no storage","severity":"low","traffic_refs":[{"traffic_id":"x"}]}`); !strings.Contains(got, "NOT registered") {
		t.Fatal(got)
	}
	if notices != 1 {
		t.Fatal("failed tool triggered reporter")
	}
}
