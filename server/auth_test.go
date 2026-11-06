// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"strings"
	"testing"
)

// validatePassword is the single policy source shared by setup and change.
// The minimum counts characters, the maximum counts bcrypt bytes.
func TestValidatePassword(t *testing.T) {
	cases := []struct {
		name string
		pw   string
		want string
	}{
		{"empty", "", authErrPasswordTooShort},
		{"seven characters", "1234567", authErrPasswordTooShort},
		{"eight characters", "12345678", ""},
		{"eight multibyte characters passed as runes", strings.Repeat("€", 8), ""},
		{"three multibyte characters are nine bytes but only three runes", strings.Repeat("€", 3), authErrPasswordTooShort},
		{"seventy-two bytes is bcrypt's limit", strings.Repeat("a", 72), ""},
		{"seventy-three bytes is refused before bcrypt", strings.Repeat("a", 73), authErrPasswordTooLong},
		{"seventy-two multibyte bytes are refused by the byte cap", strings.Repeat("€", 25), authErrPasswordTooLong},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := validatePassword(tc.pw); got != tc.want {
				t.Fatalf("validatePassword(%q) = %q, want %q", tc.pw, got, tc.want)
			}
		})
	}
}
