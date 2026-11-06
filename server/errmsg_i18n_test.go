// SPDX-License-Identifier: AGPL-3.0-or-later
// Output-language switching for the trMsg error translator.

package server

import (
	"testing"
	"unicode"

	"github.com/itskaism/kudeta/config"
)

// containsHangul reports whether s carries at least one Hangul rune.
func containsHangul(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Hangul, r) {
			return true
		}
	}
	return false
}

// TestTrMsgSwitchesLanguage pins the backend language switch: a user-facing
// Korean message is returned verbatim under ko (and when no resolver is wired)
// and translated away from Korean under en/zh/es. It proves writeErr responses
// follow the configured language instead of always answering Korean.
func TestTrMsgSwitchesLanguage(t *testing.T) {
	t.Cleanup(func() { config.CurrentLanguage = nil })

	// A representative catalog key, taken from a live server error constant.
	const koMsg = errAssetIDRequired
	if !containsHangul(koMsg) {
		t.Fatalf("precondition: source message should be Korean, got %q", koMsg)
	}

	t.Run("unwired", func(t *testing.T) {
		config.CurrentLanguage = nil
		if got := trMsg(koMsg); got != koMsg {
			t.Fatalf("unwired: trMsg must pass through Korean, got %q", got)
		}
	})

	t.Run("korean", func(t *testing.T) {
		config.CurrentLanguage = func() string { return "ko" }
		if got := trMsg(koMsg); got != koMsg {
			t.Fatalf("ko: trMsg must return the Korean source, got %q", got)
		}
	})

	for _, lang := range []string{"en", "zh", "es"} {
		t.Run(lang, func(t *testing.T) {
			config.CurrentLanguage = func() string { return lang }
			got := trMsg(koMsg)
			if got == "" || got == koMsg {
				t.Fatalf("%s: trMsg must translate away from the Korean source, got %q", lang, got)
			}
			if (lang == "en" || lang == "es") && containsHangul(got) {
				t.Fatalf("%s: translation must not contain Hangul, got %q", lang, got)
			}
		})
	}

	t.Run("unknownLanguage", func(t *testing.T) {
		// NormalizeLanguage rejects the code, so the Korean source wins.
		config.CurrentLanguage = func() string { return "fr" }
		if got := trMsg(koMsg); got != koMsg {
			t.Fatalf("unknown lang: trMsg must fall back to Korean, got %q", got)
		}
	})

	t.Run("nonCatalog", func(t *testing.T) {
		// A propagated lower-layer error has no catalog entry and passes through.
		config.CurrentLanguage = func() string { return "en" }
		const notInCatalog = "some-lower-layer-error: connection refused"
		if got := trMsg(notInCatalog); got != notInCatalog {
			t.Fatalf("non-catalog string must pass through unchanged, got %q", got)
		}
	})
}
