// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"strings"
	"testing"
)

// The renderers label severities and statuses through the injected Lang hook.
// These helpers identify the script a label is written in: a Korean label must
// contain Hangul and no Han, so a table that silently falls back to Chinese is
// caught even when the surrounding literals are unchanged.
func hasHan(s string) bool {
	for _, r := range s {
		if r >= 0x4E00 && r <= 0x9FFF {
			return true
		}
	}
	return false
}

func hasHangul(s string) bool {
	for _, r := range s {
		if r >= 0xAC00 && r <= 0xD7A3 {
			return true
		}
	}
	return false
}

// assertKorean requires the Korean script: Hangul present, no Han.
func assertKorean(t *testing.T, where, got string) {
	t.Helper()
	if hasHan(got) {
		t.Errorf("%s: Han characters left in a Korean label: %q", where, got)
	}
	if !hasHangul(got) {
		t.Errorf("%s: no Hangul in a Korean label: %q", where, got)
	}
}

// useLang installs a fixed output language for one test.
func useLang(t *testing.T, lang string) {
	t.Helper()
	old := Lang
	Lang = func() string { return lang }
	t.Cleanup(func() { Lang = old })
}

// severityGolden is the full severity table, per language. The emoji is part
// of the wire format and must survive byte for byte.
var severityGolden = map[string]map[string]string{
	"ko": {"critical": "🔴 심각", "high": "🟠 높음", "medium": "🟡 중간", "low": "🔵 낮음"},
	"en": {"critical": "🔴 Critical", "high": "🟠 High", "medium": "🟡 Medium", "low": "🔵 Low"},
	"zh": {"critical": "🔴 严重", "high": "🟠 高危", "medium": "🟡 中危", "low": "🔵 低危"},
	"es": {"critical": "🔴 Crítico", "high": "🟠 Alto", "medium": "🟡 Medio", "low": "🔵 Bajo"},
	"ja": {"critical": "🔴 重大", "high": "🟠 高", "medium": "🟡 中", "low": "🔵 低"},
}

func TestSeverityLabelsPerLanguage(t *testing.T) {
	for lang, table := range severityGolden {
		lang, table := lang, table
		t.Run(lang, func(t *testing.T) {
			useLang(t, lang)
			for sev, want := range table {
				if got := SeverityLabel(sev); got != want {
					t.Errorf("SeverityLabel(%q) in %s = %q, want %q", sev, lang, got, want)
				}
			}
		})
	}
}

// TestKoreanSeverityLabelsAreKorean pins the default table's script: the
// Korean table is what every renderer shows when the hook is unwired.
func TestKoreanSeverityLabelsAreKorean(t *testing.T) {
	Lang = nil
	for sev := range severityGolden["ko"] {
		assertKorean(t, "SeverityLabel("+sev+")", SeverityLabel(sev))
	}
}

var statusGolden = map[string]map[string]string{
	"ko": {
		"pending": "처리 대기", "in_progress": "처리 중", "confirmed": "확인됨",
		"resolved": "처리됨", "fixed": "수정됨", "false_positive": "오탐",
		"ignored": "무시", "duplicate": "중복", "risk_accepted": "위험 수용",
	},
	"en": {
		"pending": "Pending", "in_progress": "In progress", "confirmed": "Confirmed",
		"resolved": "Resolved", "fixed": "Fixed", "false_positive": "False positive",
		"ignored": "Ignored", "duplicate": "Duplicate", "risk_accepted": "Risk accepted",
	},
	"zh": {
		"pending": "待处理", "in_progress": "处理中", "confirmed": "已确认",
		"resolved": "已处理", "fixed": "已修复", "false_positive": "误报",
		"ignored": "忽略", "duplicate": "重复", "risk_accepted": "接受风险",
	},
	"es": {
		"pending": "Pendiente", "in_progress": "En curso", "confirmed": "Confirmado",
		"resolved": "Resuelto", "fixed": "Corregido", "false_positive": "Falso positivo",
		"ignored": "Ignorado", "duplicate": "Duplicado", "risk_accepted": "Riesgo aceptado",
	},
	"ja": {
		"pending": "対応待ち", "in_progress": "対応中", "confirmed": "確認済み",
		"resolved": "対応済み", "fixed": "修正済み", "false_positive": "誤検知",
		"ignored": "無視", "duplicate": "重複", "risk_accepted": "リスク受容",
	},
}

func TestStatusLabelsPerLanguage(t *testing.T) {
	for lang, table := range statusGolden {
		lang, table := lang, table
		t.Run(lang, func(t *testing.T) {
			useLang(t, lang)
			for status, want := range table {
				if got := StatusLabel(status); got != want {
					t.Errorf("StatusLabel(%q) in %s = %q, want %q", status, lang, got, want)
				}
			}
		})
	}
}

// TestLabelLangFallback covers the nil hook and every value outside the
// accepted set; both must land on Korean rather than an empty table.
func TestLabelLangFallback(t *testing.T) {
	Lang = nil
	if got := labelLang(); got != "ko" {
		t.Fatalf("nil hook should select ko, got %q", got)
	}
	for _, bad := range []string{"", "fr", "KO", "ko-KR", "korean"} {
		Lang = func(v string) func() string { return func() string { return v } }(bad)
		if got := labelLang(); got != "ko" {
			t.Errorf("Lang()=%q should fall back to ko, got %q", bad, got)
		}
		assertKorean(t, "SeverityLabel after fallback", SeverityLabel("critical"))
	}
	Lang = nil
}

// TestUnknownLabelsEchoInput: mapping a value the tables do not know must
// return it unchanged, never an invented label or the empty string.
func TestUnknownLabelsEchoInput(t *testing.T) {
	for _, lang := range []string{"ko", "en", "zh", "es", "ja"} {
		useLang(t, lang)
		if got := SeverityLabel("catastrophic"); got != "catastrophic" {
			t.Errorf("%s: unknown severity = %q, want echo", lang, got)
		}
		if got := StatusLabel("deferred"); got != "deferred" {
			t.Errorf("%s: unknown status = %q, want echo", lang, got)
		}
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
	placeholder := Item{}.Title()
	if placeholder == "" {
		t.Fatal("title must never be empty")
	}
	assertKorean(t, "empty item title", placeholder)
	if !strings.Contains(placeholder, "취약점") {
		t.Errorf("placeholder should name the missing subject: %q", placeholder)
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
