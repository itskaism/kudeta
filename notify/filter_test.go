// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"strings"
	"testing"
)

// The read path of the filter must never fail: malformed configuration
// degrades to match-all, because a channel that silently delivers nothing is
// worse than one extra push.
func TestParseFilterDegradesToMatchAll(t *testing.T) {
	cases := map[string]string{
		"empty":            "",
		"garbage":          `{not json`,
		"truncated":        `{"min_severity":`,
		"wrong field type": `{"min_severity":123,"task_ids":"abc"}`,
		"top-level array":  `[1,2,3]`,
		"top-level scalar": `"high"`,
		"null":             `null`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			f := ParseFilter([]byte(raw))
			if f.MinSeverity != "" || len(f.TaskIDs) != 0 || len(f.AssetIDs) != 0 ||
				len(f.VulnClassInclude) != 0 || len(f.VulnClassExclude) != 0 || f.OnStatusChange {
				t.Fatalf("want the zero filter, got %+v", f)
			}
			// The zero filter admits every creation event, whatever its data.
			if !Match(f, Snapshot{Kind: EventFindingCreated, Severity: "critical", VulnClass: "SQLi"}) {
				t.Fatal("zero filter must match")
			}
		})
	}
}

func TestParseFilterReadsEveryField(t *testing.T) {
	raw := []byte(`{
		"min_severity":"high",
		"task_ids":[1,2],
		"asset_ids":[9],
		"vulnclass_include":["sql"],
		"vulnclass_exclude":["xss"],
		"on_status_change":true
	}`)
	f := ParseFilter(raw)
	if f.MinSeverity != "high" || len(f.TaskIDs) != 2 || f.TaskIDs[1] != 2 ||
		len(f.AssetIDs) != 1 || f.AssetIDs[0] != 9 ||
		len(f.VulnClassInclude) != 1 || f.VulnClassInclude[0] != "sql" ||
		len(f.VulnClassExclude) != 1 || f.VulnClassExclude[0] != "xss" ||
		!f.OnStatusChange {
		t.Fatalf("fields did not round trip: %+v", f)
	}
}

func TestValidMinSeverity(t *testing.T) {
	for _, ok := range []string{"", "low", "medium", "high", "critical"} {
		if !ValidMinSeverity(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"hgih", "HIGH", " high", "critical ", "severe", "0"} {
		if ValidMinSeverity(bad) {
			t.Errorf("%q should be invalid", bad)
		}
	}
}

// Validate is the write-time gate: a typo would otherwise make the channel
// look tiered while delivering everything.
func TestFilterValidate(t *testing.T) {
	for _, ok := range []string{"", "low", "medium", "high", "critical"} {
		if err := (Filter{MinSeverity: ok}).Validate(); err != nil {
			t.Errorf("%q should pass: %v", ok, err)
		}
	}
	err := (Filter{MinSeverity: "hgih"}).Validate()
	if err == nil {
		t.Fatal("a typo must be rejected")
	}
	for _, token := range []string{"low", "medium", "high", "critical", `"hgih"`} {
		if !strings.Contains(err.Error(), token) {
			t.Errorf("message should carry %q: %q", token, err)
		}
	}
}

func TestMatchSeverityGate(t *testing.T) {
	cases := []struct {
		min, sev string
		want     bool
	}{
		{"", "low", true},
		{"", "critical", true},
		{"", "", true},
		{"high", "critical", true},
		{"high", "high", true},
		{"high", "medium", false},
		{"critical", "high", false},
		{"low", "", false},
		{"low", "unknown", false},
	}
	for _, tc := range cases {
		ev := Snapshot{Kind: EventFindingCreated, Severity: tc.sev}
		if got := Match(Filter{MinSeverity: tc.min}, ev); got != tc.want {
			t.Errorf("min=%q sev=%q: got %v, want %v", tc.min, tc.sev, got, tc.want)
		}
	}
}

func TestMatchTaskAndAssetScope(t *testing.T) {
	ev := Snapshot{Kind: EventFindingCreated, Severity: "high", TaskID: 7, AssetIDs: []int64{10, 20}}
	cases := []struct {
		name   string
		filter Filter
		want   bool
	}{
		{"empty means unrestricted", Filter{}, true},
		{"task hit", Filter{TaskIDs: []int64{7}}, true},
		{"task miss", Filter{TaskIDs: []int64{8}}, false},
		{"task hit among many", Filter{TaskIDs: []int64{8, 7}}, true},
		{"asset intersection", Filter{AssetIDs: []int64{20, 99}}, true},
		{"asset miss", Filter{AssetIDs: []int64{99}}, false},
		{"both scopes hit", Filter{TaskIDs: []int64{7}, AssetIDs: []int64{10}}, true},
		{"task hit but asset miss", Filter{TaskIDs: []int64{7}, AssetIDs: []int64{99}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Match(tc.filter, ev); got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMatchVulnClassKeywords(t *testing.T) {
	ev := Snapshot{Kind: EventFindingCreated, Severity: "high", VulnClass: "SQL Injection"}
	cases := []struct {
		name   string
		filter Filter
		want   bool
	}{
		{"empty include admits", Filter{}, true},
		{"include hit", Filter{VulnClassInclude: []string{"sql"}}, true},
		{"include case-insensitive", Filter{VulnClassInclude: []string{"InJeCtIoN"}}, true},
		{"include miss", Filter{VulnClassInclude: []string{"rce"}}, false},
		{"any include keyword", Filter{VulnClassInclude: []string{"rce", "sql"}}, true},
		{"exclude hit drops", Filter{VulnClassExclude: []string{"injection"}}, false},
		{"exclude miss keeps", Filter{VulnClassExclude: []string{"xss"}}, true},
		{"exclude wins over include", Filter{
			VulnClassInclude: []string{"sql"},
			VulnClassExclude: []string{"inject"},
		}, false},
		{"keywords are trimmed", Filter{VulnClassInclude: []string{"  sql  "}}, true},
		{"blank keywords never match", Filter{VulnClassInclude: []string{"", "   "}}, false},
		{"blank exclude is harmless", Filter{VulnClassExclude: []string{"", " "}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Match(tc.filter, ev); got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMatchStatusChangeRequiresOptIn(t *testing.T) {
	statusChange := Snapshot{Kind: EventFindingStatusChanged, Severity: "critical"}
	if Match(Filter{}, statusChange) {
		t.Fatal("status-change events are opt-in")
	}
	if !Match(Filter{OnStatusChange: true}, statusChange) {
		t.Fatal("opted-in channel must receive the event")
	}
	// Creation events ignore the flag entirely.
	created := Snapshot{Kind: EventFindingCreated, Severity: "critical"}
	if !Match(Filter{}, created) {
		t.Fatal("creation events do not need the opt-in")
	}
}

// Everything else must also hold for an opted-in status change: the flag is
// only the first gate.
func TestMatchStatusChangeStillHonoursOtherGates(t *testing.T) {
	ev := Snapshot{Kind: EventFindingStatusChanged, Severity: "low", TaskID: 1}
	if Match(Filter{OnStatusChange: true, MinSeverity: "high"}, ev) {
		t.Fatal("severity gate must still apply")
	}
	if Match(Filter{OnStatusChange: true, TaskIDs: []int64{2}}, ev) {
		t.Fatal("task scope must still apply")
	}
}
