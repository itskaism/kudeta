// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"slices"
	"testing"
)

func TestInterceptApprovalFilters(t *testing.T) {
	d := openTest(t)
	scope := "approval-filter-" + t.Name()
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM intercept_pending WHERE task_id IN ($1,$2)`, scope, scope+"-other")
	})
	rule, err := d.CreateInterceptRule("filter fixture", "tool_name", "string", "Bash", "deny", "fixture", 1, true, false, 0, "deny")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM intercept_rules WHERE id=$1`, rule.ID) })

	filter := InterceptApprovalFilter{Status: "denied", DecisionSource: "model"}
	_, baseline, err := d.ListAllInterceptsPage(1, 20, filter)
	if err != nil {
		t.Fatal(err)
	}

	var expected []int64
	for _, task := range []string{scope, scope + "-other"} {
		copies := 3
		if task != scope {
			copies = 1
		}
		for _, status := range []string{"pending", "allowed", "denied", "timeout"} {
			for _, source := range []string{"model", "rule", "unknown"} {
				for range copies {
					var ruleID int64
					reason := "legacy reason"
					switch source {
					case "rule":
						ruleID = rule.ID
					case "model":
						reason = "[Model] fixture"
					}
					id, err := d.CreateDecidedIntercept(ruleID, 0, task, "test", "Bash",
						[]byte(`{"command":"fixture"}`), status, reason)
					if err != nil {
						t.Fatal(err)
					}
					// Legacy blank sources and tied timestamps must filter and page deterministically.
					if source == "model" {
						if _, err := d.Exec(`UPDATE intercept_pending SET decision_source='' WHERE id=$1`, id); err != nil {
							t.Fatal(err)
						}
					}
					if task == scope && status == "denied" && source == "model" {
						expected = append(expected, id)
					}
				}
			}
		}
	}
	if _, err := d.Exec(`UPDATE intercept_pending SET created_at='2099-01-01' WHERE task_id IN ($1,$2)`, scope, scope+"-other"); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		filter InterceptApprovalFilter
		want   int
	}{{"all", InterceptApprovalFilter{}, 36}}
	for _, status := range []string{"pending", "allowed", "denied", "timeout"} {
		cases = append(cases, struct {
			name   string
			filter InterceptApprovalFilter
			want   int
		}{status, InterceptApprovalFilter{Status: status}, 9})
	}
	for _, source := range []string{"model", "rule", "unknown"} {
		cases = append(cases, struct {
			name   string
			filter InterceptApprovalFilter
			want   int
		}{source, InterceptApprovalFilter{DecisionSource: source}, 12})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rows, total, err := d.ListTaskInterceptsPage(scope, 1, 100, tc.filter)
			if err != nil || total != tc.want || len(rows) != tc.want {
				t.Fatalf("total=%d rows=%d err=%v", total, len(rows), err)
			}
			for _, row := range rows {
				if row.TaskID == nil || *row.TaskID != scope ||
					(tc.filter.Status != "" && row.Status != tc.filter.Status) ||
					(tc.filter.DecisionSource != "" && row.DecisionSource != tc.filter.DecisionSource) {
					t.Fatalf("nonmatching row: %+v", row)
				}
			}
		})
	}

	slices.Reverse(expected)
	var seen []int64
	for page := 1; page <= 2; page++ {
		rows, total, err := d.ListTaskInterceptsPage(scope, page, 2, filter)
		if err != nil || total != 3 {
			t.Fatalf("page %d total=%d err=%v", page, total, err)
		}
		for _, row := range rows {
			seen = append(seen, row.ID)
		}
	}
	if !slices.Equal(seen, expected) {
		t.Fatalf("unstable pagination: got %v want %v", seen, expected)
	}
	if rows, total, err := d.ListTaskInterceptsPage(scope, 3, 2, filter); err != nil || len(rows) != 0 || total != 3 {
		t.Fatalf("empty page rows=%d total=%d err=%v", len(rows), total, err)
	}
	if _, total, err := d.ListAllInterceptsPage(1, 100, filter); err != nil || total != baseline+4 {
		t.Fatalf("global filter total=%d want=%d err=%v", total, baseline+4, err)
	}
	if rows, total, err := d.ListTaskInterceptsPage(scope, 1, 20, InterceptApprovalFilter{Status: "denied' OR 1=1 --"}); err != nil || total != 0 || len(rows) != 0 {
		t.Fatalf("invalid status escaped the filter: %+v %+v %v", total, rows, err)
	}

	// A persisted rule source survives deletion of the rule itself.
	if _, err := d.Exec(`UPDATE intercept_pending SET decision_source='rule' WHERE task_id=$1 AND rule_id=$2`, scope, rule.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteInterceptRule(rule.ID); err != nil {
		t.Fatal(err)
	}
	rows, total, err := d.ListTaskInterceptsPage(scope, 1, 100, InterceptApprovalFilter{DecisionSource: "rule"})
	if err != nil || total != 12 {
		t.Fatalf("deleted-rule source total=%d err=%v", total, err)
	}
	for _, row := range rows {
		if row.RuleID != nil || row.DecisionSource != "rule" {
			t.Fatal("deleted rule lost its source")
		}
	}
}
