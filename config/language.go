// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"os"
	"strings"
)

// SupportedLanguages are the display languages the product offers, in menu
// order.
var SupportedLanguages = []string{"en", "ko", "zh", "es", "ja"}

// DefaultLanguage is used when neither the environment nor the file selects a
// supported language.
const DefaultLanguage = "en"

// NormalizeLanguage folds a language code to its canonical form, returning ""
// for empty or unsupported input so callers can try the next source.
func NormalizeLanguage(code string) string {
	code = strings.ToLower(strings.TrimSpace(code))
	for _, supported := range SupportedLanguages {
		if supported == code {
			return code
		}
	}
	return ""
}

// CurrentLanguage is wired by the server to the runtime setting (settings
// table) layered over Language. It stays a hook so this package never needs DB
// access; nil means the server has not started yet.
var CurrentLanguage func() string

// ActiveLanguage is the language for backend display strings. It follows the
// runtime hook and falls back to "ko" when the hook is missing or invalid, which
// is what standalone packages and localization golden tests expect.
func ActiveLanguage() string {
	if CurrentLanguage != nil {
		if lang := NormalizeLanguage(CurrentLanguage()); lang != "" {
			return lang
		}
	}
	return "ko"
}

// Language is the bootstrap display language with precedence
//
//	KUDETA_LANG  >  file language  >  DefaultLanguage
//
// Only a valid value from the first applicable source is used. The server
// layers the runtime setting above this once it is available.
func Language() string {
	if lang := NormalizeLanguage(os.Getenv("KUDETA_LANG")); lang != "" {
		return lang
	}
	if lang := NormalizeLanguage(Load().Language); lang != "" {
		return lang
	}
	return DefaultLanguage
}
