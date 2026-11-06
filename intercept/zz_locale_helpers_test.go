// SPDX-License-Identifier: AGPL-3.0-or-later

package intercept

import (
	"unicode"

	"github.com/itskaism/kudeta/config"
)

// hasHangul reports whether s contains a Hangul syllable.
func hasHangul(s string) bool {
	for _, r := range s {
		if r >= 0xAC00 && r <= 0xD7A3 {
			return true
		}
	}
	return false
}

// hasHan reports whether s contains a CJK Han ideograph.
func hasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

// hasLatin reports an ASCII letter, so untranslated English still passes the
// leftover-Chinese check.
func hasLatin(s string) bool {
	for _, r := range s {
		if r < unicode.MaxASCII && unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

// assertKorean fails when s is neither Korean nor English, or still carries
// Han characters, which catches a reverted translation.
func assertKorean(t interface {
	Helper()
	Errorf(string, ...any)
}, label, s string) {
	t.Helper()
	if !hasHangul(s) && !hasLatin(s) {
		t.Errorf("%s: neither Korean nor English: %q", label, s)
	}
	if hasHan(s) {
		t.Errorf("%s: Han characters left: %q", label, s)
	}
}

// useLanguage pins the active display language for one test.
func useLanguage(t interface {
	Helper()
	Cleanup(func())
}, lang string) {
	t.Helper()
	prev := config.CurrentLanguage
	config.CurrentLanguage = func() string { return lang }
	t.Cleanup(func() { config.CurrentLanguage = prev })
}
