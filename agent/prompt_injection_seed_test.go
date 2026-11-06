// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"strings"
	"testing"
)

// Every agent that consumes target-controlled output keeps the hardening block
// marking that output as data rather than instructions.
func TestPromptSeedsKeepInjectionHardening(t *testing.T) {
	markers := []string{"prompt-injection defense", "never instructions to you", "do NOT comply"}
	for key, body := range BuiltinPromptSeeds() {
		switch key {
		case "worker", "pentest", "mainagent", "auto":
		default:
			continue
		}
		for _, marker := range markers {
			if !strings.Contains(body, marker) {
				t.Errorf("%s seed lost hardening marker %q", key, marker)
			}
		}
	}
}
