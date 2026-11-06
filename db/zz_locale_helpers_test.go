// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import "unicode"

// hasLatin reports an ASCII letter, so fully English strings satisfy the
// localization regression checks that only forbid leftover Chinese.
func hasLatin(s string) bool {
	for _, r := range s {
		if r < unicode.MaxASCII && unicode.IsLetter(r) {
			return true
		}
	}
	return false
}
