// SPDX-License-Identifier: AGPL-3.0-or-later

package selfupdate

import "testing"

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b  string
		order int
		ok    bool
	}{
		{"0.3.7", "0.3.8", -1, true},
		{"0.3.8", "0.3.7", 1, true},
		{"0.3.7", "0.3.7", 0, true},
		{"v0.3.7", "0.3.8", -1, true},
		{" 0.3.7 ", "v0.3.7", 0, true},
		{"0.9.0", "0.10.0", -1, true}, // numeric, not lexical
		{"1.0.0", "0.99.99", 1, true},
		{"dev", "0.3.8", 0, false},
		{"0.3.7-2-gabc1234", "0.3.8", 0, false},
		{"0.3.7-dirty", "0.3.8", 0, false},
		{"0.3", "0.3.8", 0, false},
		{"", "0.3.8", 0, false},
		{"0.3.8", "", 0, false},
		{"0.-1.0", "0.1.0", 0, false},
		{"a.b.c", "0.1.0", 0, false},
	}
	for _, c := range cases {
		got, ok := CompareVersions(c.a, c.b)
		if ok != c.ok {
			t.Errorf("CompareVersions(%q,%q) ok=%v, want %v", c.a, c.b, ok, c.ok)
			continue
		}
		if ok && got != c.order {
			t.Errorf("CompareVersions(%q,%q)=%d, want %d", c.a, c.b, got, c.order)
		}
	}
}

func TestOrUnknown(t *testing.T) {
	if got := orUnknown(" "); got != "unknown version" {
		t.Errorf("empty = %q", got)
	}
	if got := orUnknown("1.2.3"); got != "1.2.3" {
		t.Errorf("set = %q", got)
	}
}
