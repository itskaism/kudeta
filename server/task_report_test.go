// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itskaism/kudeta/db"
)

func TestTaskReportUsesCanonicalFindingsAndTaskOwnership(t *testing.T) {
	rig := newRBACRig(t)
	_, tokenA := rig.createOperator(authzName(t, "report-a"), "operator")
	_, tokenB := rig.createOperator(authzName(t, "report-b"), "operator")
	taskA := rig.createTaskAs(tokenA, "report A", nil)
	taskB := rig.createTaskAs(tokenB, "report B", nil)
	var findingIDs []int64
	t.Cleanup(func() {
		rig.cancel()
		for _, id := range findingIDs {
			_, _ = rig.s.m.pg.DeleteFinding(id)
		}
		for _, id := range []string{taskA, taskB} {
			rig.s.engine.StopTask(id)
			_, _ = rig.s.m.pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskNum(t, id))
		}
	})
	staleA := authzName(t, "stale-graph")
	currentA := authzName(t, "canonical-a")
	currentB := authzName(t, "canonical-b")
	for _, item := range []struct{ task, original, canonical string }{
		{taskA, staleA, currentA},
		{taskB, currentB, currentB},
	} {
		task, ok := rig.s.m.Task(item.task)
		if !ok {
			t.Fatal("created task not loaded")
		}
		recorded, err := task.Store.RecordFinding(context.Background(), db.RecordFindingInput{
			TaskID: taskNum(t, item.task), ExplorationID: task.ExpID,
			VulnClass: "report-source", Severity: "high", Summary: item.original,
			Evidence: item.original, Worker: "fixture",
		})
		if err != nil {
			t.Fatal(err)
		}
		findingIDs = append(findingIDs, recorded.FindingID)
		if _, err := rig.s.m.pg.Exec(`UPDATE findings SET summary=$1,evidence=$1 WHERE id=$2`, item.canonical, recorded.FindingID); err != nil {
			t.Fatal(err)
		}
	}
	readReport := func(taskID, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/api/report?task="+taskID, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		rig.s.Handler().ServeHTTP(w, r)
		return w
	}
	ownA := readReport(taskA, tokenA)
	if ownA.Code != http.StatusOK {
		t.Fatalf("owner report: %d %s", ownA.Code, ownA.Body.String())
	}
	if !strings.Contains(ownA.Body.String(), currentA) || strings.Contains(ownA.Body.String(), staleA) || strings.Contains(ownA.Body.String(), currentB) {
		t.Fatalf("report used stale graph data or another task's finding: %s", ownA.Body.String())
	}
	ownB := readReport(taskB, tokenB)
	if ownB.Code != http.StatusOK || !strings.Contains(ownB.Body.String(), currentB) || strings.Contains(ownB.Body.String(), currentA) {
		t.Fatalf("other owner's positive control: %d %s", ownB.Code, ownB.Body.String())
	}
	foreign := readReport(taskB, tokenA)
	if foreign.Code != http.StatusNotFound && foreign.Code != http.StatusForbidden {
		t.Fatalf("cross-owner report: %d", foreign.Code)
	}
}
