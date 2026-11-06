// SPDX-License-Identifier: AGPL-3.0-or-later

package selfupdate

import (
	"strconv"
	"strings"
)

// CompareVersions orders a and b numerically and reports whether both were
// comparable. Development builds ("dev", git-describe suffixes, partial
// versions) are not comparable so callers can disable one-click updates instead
// of replacing a working tree with a release.
func CompareVersions(a, b string) (int, bool) {
	av, aok := parseVersion(a)
	bv, bok := parseVersion(b)
	if !aok || !bok {
		return 0, false
	}
	for i := range av {
		switch {
		case av[i] < bv[i]:
			return -1, true
		case av[i] > bv[i]:
			return 1, true
		}
	}
	return 0, true
}

// parseVersion accepts a trimmed, optional-v, exactly three-part non-negative
// numeric version.
func parseVersion(s string) ([3]int, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return [3]int{}, false
	}
	var out [3]int
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return [3]int{}, false
		}
		out[i] = n
	}
	return out, true
}

// orUnknown labels a missing version for a log or state message.
func orUnknown(s string) string {
	if strings.TrimSpace(s) == "" {
		return "unknown version"
	}
	return s
}
