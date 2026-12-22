// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func openFindingsDB(t *testing.T) *DB {
	t.Helper()
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	return d
}

func TestFindingValidators(t *testing.T) {
	for _, status := range []string{FindingPending, FindingInProgress, FindingConfirmed, FindingResolved,
		FindingFixed, FindingFalsePositive, FindingIgnored, FindingDuplicate, FindingRiskAccepted} {
		if !ValidFindingStatus(status) {
			t.Fatalf("status %q rejected", status)
		}
	}
	for _, status := range []string{"", "open", "PENDING", "fixed "} {
		if ValidFindingStatus(status) {
			t.Fatalf("status %q accepted", status)
		}
	}
	for _, severity := range []string{SeverityCritical, SeverityHigh, SeverityMedium, SeverityLow} {
		if !ValidSeverity(severity) {
			t.Fatalf("severity %q rejected", severity)
		}
	}
	for _, severity := range []string{"", "info", "HIGH"} {
		if ValidSeverity(severity) {
			t.Fatalf("severity %q accepted", severity)
		}
	}
}

func TestAddAndGetFindingDefaults(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()

	id, err := d.AddFinding(0, 0, "XSS", "", SeverityLow, "summary", "evidence", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM findings WHERE id=$1`, id)

	f, err := d.GetFinding(id)
	if err != nil || f == nil {
		t.Fatalf("GetFinding: %+v %v", f, err)
	}
	if f.TaskID != nil || f.NodeID != nil {
		t.Fatalf("zero ids should be NULL: %+v", f)
	}
	if f.Status != FindingPending || f.Name != "" || f.Report != "" || len(f.AssetIDs) != 0 || f.TrafficCount != 0 {
		t.Fatalf("defaults: %+v", f)
	}
	if f.CreatedAt.IsZero() || f.VulnClass != "XSS" || f.Evidence != "evidence" {
		t.Fatalf("stored fields: %+v", f)
	}
	if miss, err := d.GetFinding(-1); err != nil || miss != nil {
		t.Fatalf("missing finding: %+v %v", miss, err)
	}
}

func TestFindingsPageFiltersSearchAndPaging(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()

	marker := fmt.Sprintf("__findings_page_%d__", time.Now().UnixNano())
	defer d.Exec(`DELETE FROM findings WHERE vulnclass=$1`, marker)

	seed := []struct{ severity, status, name, summary string }{
		{SeverityCritical, FindingPending, "Critical Title", "alpha"},
		{SeverityHigh, FindingResolved, "", "bravo"},
		{SeverityHigh, FindingResolved, "", "charlie"},
		{SeverityHigh, FindingPending, "", "delta"},
		{SeverityLow, FindingResolved, "", "echo"},
		{SeverityLow, FindingResolved, "", "foxtrot"},
	}
	ids := make([]int64, 0, len(seed))
	for i, item := range seed {
		id, err := d.AddFinding(0, 0, marker, item.name, item.severity, item.summary, "poc", "tester", nil)
		if err != nil {
			t.Fatalf("AddFinding[%d]: %v", i, err)
		}
		if _, err := d.SetFindingStatus(id, item.status); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}

	page, total, err := d.ListFindingsPage(FindingFilter{VulnClass: marker, Sort: "severity"}, 1, 2)
	if err != nil || total != 6 || len(page) != 2 {
		t.Fatalf("page: items=%d total=%d err=%v", len(page), total, err)
	}
	if page[0].Severity != SeverityCritical || page[0].Name != "Critical Title" || page[1].Severity != SeverityHigh {
		t.Fatalf("severity order: %+v", page)
	}
	if _, total, err := d.ListFindingsPage(FindingFilter{VulnClass: marker, Status: FindingPending}, 1, 50); err != nil || total != 2 {
		t.Fatalf("status filter total=%d err=%v", total, err)
	}
	if _, total, err := d.ListFindingsPage(FindingFilter{VulnClass: marker, Severity: SeverityHigh}, 1, 50); err != nil || total != 3 {
		t.Fatalf("severity filter total=%d err=%v", total, err)
	}
	for _, tc := range []struct {
		name, query string
		want        int
	}{
		{"name case-insensitive", "critical title", 1},
		{"summary", "bravo", 1},
		{"evidence", "poc", 6},
		{"vulnclass", strings.ToUpper(marker), 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items, total, err := d.ListFindingsPage(FindingFilter{VulnClass: marker, Query: tc.query}, 1, 20)
			if err != nil || total != tc.want || len(items) != tc.want {
				t.Fatalf("q=%q items=%d total=%d err=%v", tc.query, len(items), total, err)
			}
		})
	}
	if _, total, err := d.ListFindingsPage(FindingFilter{VulnClass: marker, Query: "  "}, 1, 20); err != nil || total != 6 {
		t.Fatalf("blank query must not filter: %d %v", total, err)
	}

	if _, err := d.Exec(`UPDATE findings SET name='literal %_ marker', report='# report body' WHERE id=$1`, ids[1]); err != nil {
		t.Fatal(err)
	}
	if items, total, err := d.ListFindingsPage(FindingFilter{VulnClass: marker, Query: "%_"}, 1, 20); err != nil ||
		total != 1 || len(items) != 1 || items[0].ID != ids[1] {
		t.Fatalf("wildcards must be literal: %+v %d %v", items, total, err)
	}
	if _, total, err := d.ListFindingsPage(FindingFilter{VulnClass: marker, Query: "report body"}, 1, 20); err != nil || total != 1 {
		t.Fatalf("report search: %d %v", total, err)
	}

	maxPage := int(^uint(0) >> 1)
	if items, total, err := d.ListFindingsPage(FindingFilter{VulnClass: marker}, maxPage, 200); err != nil ||
		total != 6 || len(items) != 0 {
		t.Fatalf("overflow page: %d %d %v", len(items), total, err)
	}
	if items, total, err := d.ListFindingsPage(FindingFilter{VulnClass: marker}, 0, 0); err != nil ||
		total != 6 || len(items) != 6 {
		t.Fatalf("defaults: %d %d %v", len(items), total, err)
	}
}

func TestFindingsPageStableTieBreak(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()

	marker := fmt.Sprintf("__findings_tie_%d__", time.Now().UnixNano())
	defer d.Exec(`DELETE FROM findings WHERE vulnclass=$1`, marker)
	var ids []int64
	for i := range 7 {
		id, err := d.AddFinding(0, 0, marker, "", SeverityMedium, fmt.Sprintf("f%d", i), "", "t", nil)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	shared := time.Date(2026, 8, 21, 8, 30, 0, 0, time.UTC)
	if _, err := d.Exec(`UPDATE findings SET created_at=$1 WHERE vulnclass=$2`, shared, marker); err != nil {
		t.Fatal(err)
	}
	want := slices.Clone(ids)
	slices.Reverse(want)
	for _, order := range []string{"time", "severity"} {
		t.Run(order, func(t *testing.T) {
			var got []int64
			for page := 1; page <= 3; page++ {
				items, total, err := d.ListFindingsPage(FindingFilter{VulnClass: marker, Sort: order}, page, 3)
				if err != nil || total != len(ids) {
					t.Fatalf("page %d: %d %v", page, total, err)
				}
				for _, item := range items {
					got = append(got, item.ID)
				}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("unstable pagination: %v want %v", got, want)
			}
		})
	}
}

func TestFindingGroupsAndUnassignedBucket(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()

	marker := fmt.Sprintf("__finding_groups_%d__", time.Now().UnixNano())
	defer d.Exec(`DELETE FROM findings WHERE vulnclass=$1`, marker)
	taskA, err := d.CreateTask("group A", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(taskA.ID)
	taskB, err := d.CreateTask("group B", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}

	for i, item := range []struct {
		taskID   int64
		severity string
		status   string
	}{
		{taskA.ID, SeverityCritical, FindingPending},
		{taskA.ID, SeverityHigh, FindingResolved},
		{taskB.ID, SeverityLow, FindingPending},
		{0, SeverityMedium, FindingPending},
	} {
		id, err := d.AddFinding(item.taskID, 0, marker, "", item.severity, fmt.Sprintf("summary %d", i), "", "t", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.SetFindingStatus(id, item.status); err != nil {
			t.Fatal(err)
		}
	}
	matched, groups, findings, err := d.ListFindingGroups(FindingFilter{VulnClass: marker, Query: "summary 0"}, 1, 10)
	if err != nil || groups != 1 || findings != 1 || len(matched) != 1 ||
		matched[0].TaskID == nil || *matched[0].TaskID != taskA.ID {
		t.Fatalf("filtered groups: %+v %d %d %v", matched, groups, findings, err)
	}
	if err := d.DeleteTask(taskB.ID); err != nil {
		t.Fatal(err)
	}

	page, groupTotal, findingTotal, err := d.ListFindingGroups(FindingFilter{VulnClass: marker, Sort: "severity"}, 1, 1)
	if err != nil || len(page) != 1 || groupTotal != 2 || findingTotal != 4 {
		t.Fatalf("page: %d %d %d %v", len(page), groupTotal, findingTotal, err)
	}
	all, _, _, err := d.ListFindingGroups(FindingFilter{VulnClass: marker}, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	var live, unassigned *FindingGroup
	for i := range all {
		if all[i].TaskID == nil {
			unassigned = &all[i]
		} else if *all[i].TaskID == taskA.ID {
			live = &all[i]
		}
	}
	if live == nil || live.Count != 2 || live.Critical != 1 || live.High != 1 || live.TaskDescription != "group A" {
		t.Fatalf("live group: %+v", live)
	}
	if unassigned == nil || unassigned.Count != 2 || unassigned.Medium != 1 || unassigned.Low != 1 {
		t.Fatalf("unassigned group: %+v", unassigned)
	}
	groupFor := func(items []FindingGroup, taskID int64) *FindingGroup {
		for i := range items {
			if items[i].TaskID != nil && *items[i].TaskID == taskID {
				return &items[i]
			}
		}
		return nil
	}
	if err := d.SetPaused(taskA.ID, true); err != nil {
		t.Fatal(err)
	}
	all, _, _, _ = d.ListFindingGroups(FindingFilter{VulnClass: marker}, 1, 10)
	if group := groupFor(all, taskA.ID); group == nil || group.TaskStatus != "paused" {
		t.Fatalf("paused status: %+v", all)
	}
	if err := d.SetPaused(taskA.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := d.Enqueue(taskA.ID, "resume"); err != nil {
		t.Fatal(err)
	}
	all, _, _, _ = d.ListFindingGroups(FindingFilter{VulnClass: marker}, 1, 10)
	if group := groupFor(all, taskA.ID); group == nil || group.TaskStatus != "queued" {
		t.Fatalf("queued status: %+v", all)
	}
	if err := d.SetStatus(taskA.ID, "done"); err != nil {
		t.Fatal(err)
	}
	all, _, _, _ = d.ListFindingGroups(FindingFilter{VulnClass: marker}, 1, 10)
	if group := groupFor(all, taskA.ID); group == nil || group.TaskStatus != "done" {
		t.Fatalf("terminal status must win: %+v", all)
	}

	orphans, total, err := d.ListFindingsPage(FindingFilter{VulnClass: marker, TaskID: FindingUnassignedTask}, 1, 10)
	if err != nil || total != 2 || len(orphans) != 2 {
		t.Fatalf("unassigned page: %d %d %v", len(orphans), total, err)
	}
	if _, sTotal, err := d.ListFindingsPage(FindingFilter{VulnClass: marker, TaskID: "not-a-number"}, 1, 10); err != nil || sTotal != 4 {
		t.Fatalf("invalid task id must not filter: %d %v", sTotal, err)
	}
	if _, total, err := d.ListFindingsPage(FindingFilter{VulnClass: marker, TaskID: fmt.Sprint(taskA.ID)}, 1, 10); err != nil || total != 2 {
		t.Fatalf("task filter: %d %v", total, err)
	}
	maxPage := int(^uint(0) >> 1)
	if items, groups, findings, err := d.ListFindingGroups(FindingFilter{VulnClass: marker}, maxPage, 100); err != nil ||
		len(items) != 0 || groups != 2 || findings != 4 {
		t.Fatalf("overflow groups: %d %d %d %v", len(items), groups, findings, err)
	}
}

func TestFindingStats(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()

	marker := fmt.Sprintf("__finding_stats_%d__", time.Now().UnixNano())
	defer d.Exec(`DELETE FROM findings WHERE vulnclass=$1`, marker)
	task, err := d.CreateTask("stats task", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	for _, item := range []struct {
		severity string
		status   string
	}{
		{SeverityCritical, FindingPending},
		{SeverityHigh, FindingPending},
		{SeverityLow, FindingResolved},
	} {
		id, err := d.AddFinding(task.ID, 0, marker, "", item.severity, "s", "", "t", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.SetFindingStatus(id, item.status); err != nil {
			t.Fatal(err)
		}
	}
	st, err := d.FindingStats()
	if err != nil {
		t.Fatal(err)
	}
	if st.Total < 3 || st.Critical < 1 || st.High < 1 || st.Low < 1 || st.Pending < 2 {
		t.Fatalf("undercount: %+v", st)
	}
	idx := slices.Index(st.VulnClasses, marker)
	if idx < 0 || !slices.IsSorted(st.VulnClasses) {
		t.Fatalf("vulnclasses: %v", st.VulnClasses)
	}
	option := -1
	for i, item := range st.Tasks {
		if item.ID == task.ID && item.Description == "stats task" && item.Count == 3 {
			option = i
			break
		}
	}
	if option < 0 {
		t.Fatalf("task option missing: %+v", st.Tasks)
	}
}

func TestFindingSettersMirrorNodePayload(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()

	task, err := d.CreateTask("setter mirror", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	store := d.Exploration(task.ExplorationID)
	nodeID, err := store.AddNode(KindFinding, map[string]any{"severity": "low"}, 5, "confirmed", "w", nil)
	if err != nil {
		t.Fatal(err)
	}
	id, err := d.AddFinding(task.ID, nodeID, "XSS", "", SeverityLow, "s", "e", "w", nil)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := d.SetFindingSeverity(id, SeverityCritical); err != nil || n != 1 {
		t.Fatalf("severity: %d %v", n, err)
	}
	if n, err := d.SetFindingName(id, "renamed"); err != nil || n != 1 {
		t.Fatalf("name: %d %v", n, err)
	}
	if n, err := d.SetFindingVulnClass(id, "SSRF"); err != nil || n != 1 {
		t.Fatalf("class: %d %v", n, err)
	}
	f, err := d.GetFinding(id)
	if err != nil || f.Severity != SeverityCritical || f.Name != "renamed" || f.VulnClass != "SSRF" {
		t.Fatalf("row: %+v %v", f, err)
	}
	node, err := store.GetNode(nodeID)
	if err != nil || node == nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(node.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["severity"] != SeverityCritical || payload["name"] != "renamed" || payload["vulnclass"] != "SSRF" {
		t.Fatalf("payload: %v", payload)
	}
	for _, set := range []func() (int64, error){
		func() (int64, error) { return d.SetFindingSeverity(-1, SeverityLow) },
		func() (int64, error) { return d.SetFindingName(-1, "x") },
		func() (int64, error) { return d.SetFindingVulnClass(-1, "x") },
	} {
		if n, err := set(); err != nil || n != 0 {
			t.Fatalf("missing row: %d %v", n, err)
		}
	}
}

func TestFindingReportCAS(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()

	task, err := d.CreateTask("report cas", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	store := d.Exploration(task.ExplorationID)
	nodeID, err := store.AddNode(KindFinding, map[string]any{"summary": "x"}, 5, "confirmed", "w", nil)
	if err != nil {
		t.Fatal(err)
	}
	id, err := d.AddFinding(task.ID, nodeID, "X", "", SeverityHigh, "s", "e", "w", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteFinding(id)

	// No evidence yet: a versionless report claims currency.
	if n, err := d.SetFindingReportByNodeID(nodeID, "first"); err != nil || n != 1 {
		t.Fatalf("report: %d %v", n, err)
	}
	f, _ := d.GetFinding(id)
	if f.Report != "first" || f.ReportEvidenceVersion != 0 {
		t.Fatalf("initial report: %+v", f)
	}
	if _, err := d.Exec(`UPDATE findings SET evidence_version=2 WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if n, err := d.SetFindingReportByNodeID(nodeID, "legacy"); err != nil || n != 1 {
		t.Fatalf("legacy report: %d %v", n, err)
	}
	f, _ = d.GetFinding(id)
	if f.ReportEvidenceVersion != -1 || f.Report != "legacy" {
		t.Fatalf("legacy must mark stale: %+v", f)
	}
	version := int64(2)
	if n, err := d.SetFindingReportVersionByNodeID(t.Context(), nodeID, "fresh", &version); err != nil || n != 1 {
		t.Fatalf("versioned report: %d %v", n, err)
	}
	f, _ = d.GetFinding(id)
	if f.ReportEvidenceVersion != 2 {
		t.Fatalf("version not copied: %+v", f)
	}
	if _, err := d.Exec(`UPDATE findings SET evidence_version=3 WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SetFindingReportVersionByNodeID(t.Context(), nodeID, "stale", &version); !errors.Is(err, ErrEvidenceConflict) {
		t.Fatalf("stale accepted: %v", err)
	}
	if n, err := d.SetFindingReportVersionByNodeID(t.Context(), 999000111, "none", nil); err != nil || n != 0 {
		t.Fatalf("missing node: %d %v", n, err)
	}
}

func TestDeleteFindingRemovesNode(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()

	task, err := d.CreateTask("delete finding", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	store := d.Exploration(task.ExplorationID)
	nodeID, err := store.AddNode(KindFinding, map[string]any{"summary": "x"}, 5, "confirmed", "w", nil)
	if err != nil {
		t.Fatal(err)
	}
	id, err := d.AddFinding(task.ID, nodeID, "XSS", "x", SeverityHigh, "s", "e", "w", nil)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := d.DeleteFinding(id); err != nil || n != 1 {
		t.Fatalf("delete: %d %v", n, err)
	}
	if f, _ := d.GetFinding(id); f != nil {
		t.Fatalf("row survived: %+v", f)
	}
	var count int
	if err := d.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE id=$1`, nodeID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("node survived: %d %v", count, err)
	}
	if n, err := d.DeleteFinding(id); err != nil || n != 0 {
		t.Fatalf("repeat delete: %d %v", n, err)
	}
}

func TestDeleteFindingsByTaskAndMeta(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()

	task, err := d.CreateTask("meta task", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	store := d.Exploration(task.ExplorationID)
	nodeID, err := store.AddNode(KindFinding, map[string]any{"summary": "x"}, 5, "confirmed", "w", nil)
	if err != nil {
		t.Fatal(err)
	}
	assetID := int64(0)
	id, err := d.AddFinding(task.ID, nodeID, "XSS", "", SeverityHigh, "s", "e", "w", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.SetFindingStatus(id, FindingConfirmed); err != nil {
		t.Fatal(err)
	}
	meta, err := d.FindingMetaByNodeID(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := meta[nodeID]; got.ID != id || got.Status != FindingConfirmed || got.TrafficCount != 0 {
		t.Fatalf("meta: %+v", meta)
	}
	fromAssetStore, err := d.Assets().FindingMetaByNodeID(task.ID)
	if err != nil || fromAssetStore[nodeID].ID != id {
		t.Fatalf("asset store delegate: %+v %v", fromAssetStore, err)
	}
	if empty, err := d.FindingMetaByNodeID(0); err != nil || len(empty) != 0 {
		t.Fatalf("zero task: %+v %v", empty, err)
	}
	if n, err := d.DeleteFindingsByTask(task.ID); err != nil || n != 1 {
		t.Fatalf("delete by task: %d %v", n, err)
	}
	_ = assetID
}

func TestListFindingsForExport(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()

	marker := fmt.Sprintf("__finding_export_%d__", time.Now().UnixNano())
	defer d.Exec(`DELETE FROM findings WHERE vulnclass=$1`, marker)
	var ids []int64
	for i, severity := range []string{SeverityLow, SeverityCritical, SeverityMedium} {
		id, err := d.AddFinding(0, 0, marker, fmt.Sprintf("f%d", i), severity, "s", "e", "w", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(`UPDATE findings SET report=$1 WHERE id=$2`, fmt.Sprintf("report %d", i), id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	all, err := d.ListFindingsForExport(FindingFilter{VulnClass: marker}, nil)
	if err != nil || len(all) != 3 || all[0].Severity != SeverityCritical || all[2].Severity != SeverityLow {
		t.Fatalf("ordered export: %+v %v", all, err)
	}
	if all[0].Report == "" {
		t.Fatal("export must carry the report")
	}
	selected, err := d.ListFindingsForExport(FindingFilter{VulnClass: "other"}, ids[:2])
	if err != nil || len(selected) != 2 {
		t.Fatalf("selected export: %+v %v", selected, err)
	}
	if selected[0].ID != ids[1] || selected[1].ID != ids[0] {
		t.Fatalf("selected must ignore filter and sort by severity: %+v", selected)
	}
}

func TestAddFindingFollowUpIntent(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()

	task, err := d.CreateTask("follow-up", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	assetID, err := d.Assets().UpsertRootDomain(UpsertRootDomainReq{
		Domain: fmt.Sprintf("follow-%d.example.test", time.Now().UnixNano()),
		TaskID: task.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM assets WHERE id=$1`, assetID)

	store := d.Exploration(task.ExplorationID)
	nodeID, err := store.AddNode(KindFinding, map[string]any{"summary": "source"}, 5, "confirmed", "w", []int64{assetID})
	if err != nil {
		t.Fatal(err)
	}
	findingID, err := d.AddFinding(task.ID, nodeID, "test", "source", SeverityHigh, "source", "", "w", []int64{assetID})
	if err != nil {
		t.Fatal(err)
	}
	auditIn := Activity{Worker: "system", Kind: "text", Summary: "deep exploit", Detail: "verify"}
	intentID, audit, err := store.AddFindingFollowUpIntent(findingID, nodeID, "verify", auditIn)
	if err != nil {
		t.Fatal(err)
	}
	secondID, _, err := store.AddFindingFollowUpIntent(findingID, nodeID, "again", Activity{Worker: "system", Kind: "text", Summary: "deep exploit"})
	if err != nil || secondID == intentID {
		t.Fatalf("second intent: %d %v", secondID, err)
	}
	if audit.ID <= 0 || audit.NodeID == nil || *audit.NodeID != intentID || audit.CreatedAt.IsZero() ||
		audit.Summary != fmt.Sprintf("deep exploit #%d", intentID) {
		t.Fatalf("audit: %+v", audit)
	}
	node, err := store.GetNode(intentID)
	if err != nil || node == nil || node.Kind != KindIntent || node.Priority != 10 || node.State != "open" || node.Origin != "human" {
		t.Fatalf("intent node: %+v %v", node, err)
	}
	var anchors, edges int
	if err := d.QueryRow(`SELECT count(*) FROM exploration_anchors WHERE node_id=$1 AND asset_id=$2`, intentID, assetID).Scan(&anchors); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM exploration_edges WHERE exploration_id=$1 AND src_id=$2 AND rel=$3 AND dst_id=$4`,
		task.ExplorationID, nodeID, RelDerivedFrom, intentID).Scan(&edges); err != nil {
		t.Fatal(err)
	}
	if anchors != 1 || edges != 1 {
		t.Fatalf("lineage: anchors=%d edges=%d", anchors, edges)
	}
	var auditRows int
	if err := d.QueryRow(`SELECT count(*) FROM activity WHERE id=$1 AND node_id=$2 AND summary=$3`,
		audit.ID, intentID, audit.Summary).Scan(&auditRows); err != nil || auditRows != 1 {
		t.Fatalf("audit row: %d %v", auditRows, err)
	}

	var nodesBefore, activitiesBefore int
	if err := d.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE exploration_id=$1`, task.ExplorationID).Scan(&nodesBefore); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM activity WHERE exploration_id=$1`, task.ExplorationID).Scan(&activitiesBefore); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AddFindingFollowUpIntent(findingID, nodeID, "bad", Activity{Worker: "system", Summary: "x", Metadata: json.RawMessage(`{`)}); err == nil {
		t.Fatal("invalid metadata should fail")
	}
	var nodesAfter, activitiesAfter int
	if err := d.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE exploration_id=$1`, task.ExplorationID).Scan(&nodesAfter); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM activity WHERE exploration_id=$1`, task.ExplorationID).Scan(&activitiesAfter); err != nil {
		t.Fatal(err)
	}
	if nodesAfter != nodesBefore || activitiesAfter != activitiesBefore {
		t.Fatalf("rollback: nodes %d→%d activity %d→%d", nodesBefore, nodesAfter, activitiesBefore, activitiesAfter)
	}
	if _, err := d.Exec(`DELETE FROM exploration_nodes WHERE id=$1`, nodeID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AddFindingFollowUpIntent(findingID, nodeID, "gone", auditIn); !errors.Is(err, ErrFindingOriginUnavailable) {
		t.Fatalf("missing origin: %v", err)
	}
}

func TestFindingStructuredScoringPersistenceAndMeta(t *testing.T) {
	d := openFindingsDB(t)
	defer d.Close()

	task, err := d.CreateTask("scoring task", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)

	store := d.Exploration(task.ExplorationID)
	nodeID, err := store.AddNode(KindFinding, map[string]any{"summary": "sqli"}, 5, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	marker := fmt.Sprintf("__scoring_%d__", time.Now().UnixNano())
	id, err := d.AddFinding(task.ID, nodeID, marker, "Auth SQLi", SeverityCritical, "summary", "evidence", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}

	vec := "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N"
	score := 9.3
	cwe := "CWE-89"
	if n, err := d.SetFindingScoring(id, &vec, &score, false, &cwe); err != nil || n != 1 {
		t.Fatalf("SetFindingScoring: n=%d err=%v", n, err)
	}

	check := func(label string, f *DBFinding) {
		t.Helper()
		if f == nil {
			t.Fatalf("%s: nil finding", label)
		}
		if f.CVSSVector != vec || f.CVSSScore == nil || *f.CVSSScore != score || f.CWEID != cwe {
			t.Fatalf("%s: got vector=%q score=%v cwe=%q", label, f.CVSSVector, f.CVSSScore, f.CWEID)
		}
	}

	got, err := d.GetFinding(id)
	if err != nil {
		t.Fatal(err)
	}
	check("GetFinding", got)

	page, total, err := d.ListFindingsPage(FindingFilter{VulnClass: marker}, 1, 10)
	if err != nil || total != 1 || len(page) != 1 {
		t.Fatalf("ListFindingsPage: len=%d total=%d err=%v", len(page), total, err)
	}
	check("ListFindingsPage", page[0])

	exported, err := d.ListFindingsForExport(FindingFilter{}, []int64{id})
	if err != nil || len(exported) != 1 {
		t.Fatalf("ListFindingsForExport(ids): len=%d err=%v", len(exported), err)
	}
	check("ListFindingsForExport(ids)", exported[0])

	allList, err := d.ListFindings(500)
	if err != nil {
		t.Fatal(err)
	}
	var foundInList *DBFinding
	for _, item := range allList {
		if item.ID == id {
			foundInList = item
			break
		}
	}
	check("ListFindings", foundInList)

	metaMap, err := d.FindingMetaByNodeID(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	meta := metaMap[nodeID]
	if meta.ID != id || meta.CVSSVector != vec || meta.CVSSScore == nil || *meta.CVSSScore != score || meta.CWEID != cwe {
		t.Fatalf("FindingMetaByNodeID: %+v", meta)
	}

	// Clearing score sets cvss_score = NULL while preserving vector and CWE.
	if n, err := d.SetFindingScoring(id, nil, nil, true, nil); err != nil || n != 1 {
		t.Fatalf("clear score: n=%d err=%v", n, err)
	}
	cleared, err := d.GetFinding(id)
	if err != nil || cleared == nil {
		t.Fatalf("GetFinding after clear: %+v %v", cleared, err)
	}
	if cleared.CVSSScore != nil || cleared.CVSSVector != vec || cleared.CWEID != cwe {
		t.Fatalf("after clear: vector=%q score=%v cwe=%q", cleared.CVSSVector, cleared.CVSSScore, cleared.CWEID)
	}
}
