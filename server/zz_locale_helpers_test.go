// SPDX-License-Identifier: AGPL-3.0-or-later
// Shared locale assertion helpers for the server localization tests.

package server

import "unicode"

// hasLatin reports whether s contains at least one ASCII letter. Strings that
// were never ported still pass the localization check, which only forbids
// leftover Chinese Han.
func hasLatin(s string) bool {
	for _, r := range s {
		if r < unicode.MaxASCII && unicode.IsLetter(r) {
			return true
		}
	}
	return false
}
