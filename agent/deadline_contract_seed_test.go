// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"strings"
	"testing"
)

// No work may outlive the remaining budget, and near the deadline the smaller
// variant that lands beats a new frontier.
func TestPromptSeedsCarryDeadlineContract(t *testing.T) {
	for name, tmpl := range BuiltinPromptSeeds() {
		if name != "worker" && name != "pentest" {
			continue
		}
		for _, marker := range []string{
			"timeout can outlive",
			"prefer the smaller variant that lands",
		} {
			if !strings.Contains(tmpl, marker) {
				t.Errorf("%s seed missing deadline-contract marker %q", name, marker)
			}
		}
	}
}
