// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"testing"
)

// TestUnknownLabelsEchoInput: mapping a value the tables do not know must
// return it unchanged, never an invented label or the empty string.
func TestUnknownLabelsEchoInput(t *testing.T) {
	if got := SeverityLabel("catastrophic"); got != "catastrophic" {
		t.Errorf("unknown severity = %q, want echo", got)
	}
	if got := StatusLabel("deferred"); got != "deferred" {
		t.Errorf("unknown status = %q, want echo", got)
	}
}

func TestSeverityRankAndGate(t *testing.T) {
	order := []string{"low", "medium", "high", "critical"}
	for i, sev := range order {
		if got := SeverityRank(sev); got != i+1 {
			t.Errorf("SeverityRank(%q) = %d, want %d", sev, got, i+1)
		}
	}
	if got := SeverityRank("nope"); got != 0 {
		t.Errorf("unknown severity ranks 0, got %d", got)
	}
	// An empty gate admits everything, including an unknown severity; any
	// non-empty gate blocks the unknown rank-0 value.
	if !AtLeast("", "") || !AtLeast("nope", "") || !AtLeast("low", "") {
		t.Error("empty gate must admit every severity")
	}
	if AtLeast("", "low") || AtLeast("nope", "low") {
		t.Error("a non-empty gate must block the unknown rank-0 severity")
	}
	if !AtLeast("high", "medium") || AtLeast("medium", "high") {
		t.Error("gate must compare ranks")
	}
}

func TestItemTitleFallbacks(t *testing.T) {
	if got := (Item{Name: "named", VulnClass: "XSS"}).Title(); got != "named" {
		t.Errorf("name wins, got %q", got)
	}
	if got := (Item{VulnClass: "XSS"}).Title(); got != "XSS" {
		t.Errorf("vulnclass is the fallback, got %q", got)
	}
}

func TestIsStatusChange(t *testing.T) {
	cases := []struct {
		it   Item
		want bool
	}{
		{Item{}, false},
		{Item{FromStatus: "pending"}, true},
		{Item{ToStatus: "fixed"}, true},
		{Item{FromStatus: "pending", ToStatus: "fixed"}, true},
	}
	for _, tc := range cases {
		if got := tc.it.IsStatusChange(); got != tc.want {
			t.Errorf("%+v: IsStatusChange() = %v, want %v", tc.it, got, tc.want)
		}
	}
}
