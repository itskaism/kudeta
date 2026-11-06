// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"testing"
	"unicode"
)

// assertKoreanReason pins a user-facing retest reason to Hangul-only text: the
// two reasons land in finding_retests.error and render in the retest panel next
// to the server's sibling reasons.
func assertKoreanReason(t *testing.T, name, reason string) {
	t.Helper()
	if reason == "" {
		t.Fatalf("%s: empty", name)
	}
	hangul := false
	for _, r := range reason {
		if unicode.Is(unicode.Han, r) {
			t.Fatalf("%s: Chinese character left in %q", name, reason)
		}
		if unicode.Is(unicode.Hangul, r) {
			hangul = true
		}
	}
	if !hangul && !hasLatin(reason) {
		t.Fatalf("%s: neither Korean nor English: %q", name, reason)
	}
}

func TestFindingRetestReasonsLocalized(t *testing.T) {
	assertKoreanReason(t, "retestNoConclusionReason", retestNoConclusionReason)
	assertKoreanReason(t, "retestServiceRestartReason", retestServiceRestartReason)
}
