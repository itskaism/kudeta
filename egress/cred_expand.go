// SPDX-License-Identifier: AGPL-3.0-or-later

package egress

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// credPlaceholderPattern matches {{KUDETA_CRED:<identifier>}} tokens inside
// outbound HTTP request headers so agents can reference stored credentials
// without seeing or logging plaintext secrets.
var credPlaceholderPattern = regexp.MustCompile(`\{\{KUDETA_CRED:([A-Za-z0-9._:@/-]{1,128})\}\}`)

// ExpandHeaderCredentials replaces {{KUDETA_CRED:<name>}} placeholders in h
// using expand(host, name). It fails closed if any placeholder is unknown,
// unbound to host, or contains unsafe header control characters (CR/LF/NUL).
// Returns true if any placeholder was expanded.
func ExpandHeaderCredentials(host string, h http.Header, expand func(host, name string) (string, error)) (bool, error) {
	if len(h) == 0 {
		return false, nil
	}
	expandedAny := false
	for key, vals := range h {
		for i, v := range vals {
			if !strings.Contains(v, "{{KUDETA_CRED:") {
				continue
			}
			if expand == nil {
				return false, errors.New("credential placeholder expansion is not enabled for this session")
			}
			var replaceErr error
			replaced := credPlaceholderPattern.ReplaceAllStringFunc(v, func(match string) string {
				if replaceErr != nil {
					return match
				}
				sub := credPlaceholderPattern.FindStringSubmatch(match)
				if len(sub) != 2 {
					replaceErr = fmt.Errorf("malformed credential placeholder %q", match)
					return match
				}
				secret, err := expand(host, sub[1])
				if err != nil {
					replaceErr = err
					return match
				}
				if strings.ContainsAny(secret, "\r\n\x00") {
					replaceErr = fmt.Errorf("credential %q contains invalid header characters", sub[1])
					return match
				}
				expandedAny = true
				return secret
			})
			if replaceErr != nil {
				return false, replaceErr
			}
			if strings.Contains(replaced, "{{KUDETA_CRED:") {
				return false, errors.New("malformed credential placeholder in request header")
			}
			vals[i] = replaced
		}
		h[key] = vals
	}
	return expandedAny, nil
}
