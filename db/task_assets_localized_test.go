// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"testing"
	"unicode"
)

// manualTaskScopeSummary is stored as task_asset_links.source_summary and shown
// verbatim on the task detail tabs, so it must not fall back to Chinese.
func TestManualTaskScopeSummaryLocalized(t *testing.T) {
	if manualTaskScopeSummary == "" {
		t.Fatal("manualTaskScopeSummary is empty")
	}
	hangul := false
	for _, r := range manualTaskScopeSummary {
		if unicode.Is(unicode.Han, r) {
			t.Fatalf("manualTaskScopeSummary still contains Han: %q", manualTaskScopeSummary)
		}
		if unicode.Is(unicode.Hangul, r) {
			hangul = true
		}
	}
	if !hangul && !hasLatin(manualTaskScopeSummary) {
		t.Fatalf("manualTaskScopeSummary is neither Korean nor English: %q", manualTaskScopeSummary)
	}
}
