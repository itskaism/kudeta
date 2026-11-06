// SPDX-License-Identifier: AGPL-3.0-or-later

package report

import (
	"encoding/csv"
	"strings"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
)

type (
	dbFinding     = db.DBFinding
	dbFindingLike = db.DBFinding
	dbBindingLike = db.FindingTrafficBinding
)

func testFinding(id int64, severity, name, class string) *dbFinding {
	return &dbFinding{ID: id, Severity: severity, Name: name, VulnClass: class, CreatedAt: time.Date(2026, 10, 4, 2, 30, 0, 0, time.UTC)}
}

func TestFindingsCSV(t *testing.T) {
	top := testFinding(2, "critical", "이름", "유형")
	top.Summary = " comma, here "
	top.TaskDescription = "task"
	top.TrafficBindings = []dbBindingLike{{ID: 7}, {ID: 8}}
	low := testFinding(1, "low", "", "")
	fs := []*dbFindingLike{low, top}

	raw := FindingsCSV(fs)
	if string(raw[:3]) != "\xEF\xBB\xBF" {
		t.Fatalf("missing BOM: %q", raw[:3])
	}
	rows, err := csv.NewReader(strings.NewReader(string(raw[3:]))).ReadAll()
	if err != nil {
		t.Fatalf("not valid CSV: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("want header + 2 rows, got %d", len(rows))
	}
	wantHeader := []string{"ID", "Name", "Type", "Severity", "Status", "Task", "Found at", "Summary", "Traffic evidence count", "Traffic evidence IDs"}
	if strings.Join(rows[0], "|") != strings.Join(wantHeader, "|") {
		t.Errorf("header = %v", rows[0])
	}
	// low ranks after high, so the defaulted row comes second.
	if rows[1][0] != "2" || rows[1][8] != "2" || rows[1][9] != "7,8" || rows[1][7] != "comma, here" {
		t.Errorf("row content = %v", rows[1])
	}
	if rows[2][0] != "1" || rows[2][3] != "low" || rows[2][4] != "pending" || rows[2][1] != "Uncategorized" {
		t.Errorf("defaults = %v", rows[2])
	}
	if fs[0].ID != 1 || fs[1].ID != 2 {
		t.Errorf("caller slice reordered")
	}

	empty := FindingsCSV(nil)
	wantEmpty := "\xEF\xBB\xBF" + strings.Join(wantHeader, ",") + "\n"
	if string(empty) != wantEmpty {
		t.Errorf("empty CSV = %q, want %q", empty, wantEmpty)
	}
}

func TestFindingFilename(t *testing.T) {
	cases := []struct {
		f    *dbFindingLike
		want string
	}{
		{testFinding(1, "", "", "a/b c"), "info_a_b_c__1.md"},
		{testFinding(2, "info", "한글#이름", ""), "info_한글_이름__2.md"},
		{testFinding(3, "critical", "..dots..", ""), "critical_..dots..__3.md"},
		{testFinding(4, "high", "a b+c(d)e", ""), "high_a_b_c_d_e__4.md"},
		{testFinding(6, "", "", ""), "info_Uncategorized__6.md"},
		{testFinding(7, "low", "-.x.-", ""), "low_-.x.-__7.md"},
	}
	for _, c := range cases {
		if got := FindingFilename(c.f); got != c.want {
			t.Errorf("FindingFilename(%d) = %q, want %q", c.f.ID, got, c.want)
		}
	}

	long := testFinding(9, "low", strings.Repeat("abcdefghij", 20), "")
	name := FindingFilename(long)
	if len(name) != 123 || !strings.HasSuffix(name, ".md") {
		t.Errorf("long filename len = %d (%q)", len(name), name)
	}
}

func TestFindingFilenameKeepsBaseOnly(t *testing.T) {
	f := testFinding(10, "info", "../x", "")
	if got := FindingFilename(f); strings.ContainsAny(got, "/\\") {
		t.Errorf("path separator survived: %q", got)
	}
}
