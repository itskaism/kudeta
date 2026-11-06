// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"strings"
	"testing"
)

// Executors check for an existing finding before registering, and the reporter
// runs an explicit duplicate pass with one finding per report.
func TestPromptSeedsCarryDedupDiscipline(t *testing.T) {
	for name, tmpl := range BuiltinPromptSeeds() {
		if name != "worker" && name != "pentest" {
			continue
		}
		if !strings.Contains(tmpl, "not registering a duplicate") {
			t.Errorf("%s seed missing pre-report duplicate check", name)
		}
	}
	for _, marker := range []string{
		"No duplicates",
		"One finding per report, no collapsing",
		"explicit duplicate pass",
	} {
		if !strings.Contains(ReporterDefaultPrompt, marker) {
			t.Errorf("reporter prompt missing dedup marker %q", marker)
		}
	}
}
