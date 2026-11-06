// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import "testing"

// TestFindingRetestErrorsLocalized pins the Korean messages of startFindingRetest.
// The handler is gated by s.pg(w), so the constants are asserted directly.
// Tool descriptions, parameter descriptions, the unassociated-session error and
// the seeded agent text are agent input and intentionally keep their wording.
func TestFindingRetestErrorsLocalized(t *testing.T) {
	for _, test := range []struct {
		label string
		msg   string
	}{
		{"notes_too_long", errFindingRetestNotesTooLong},
		{"agent_missing", errFindingRetestAgentMissing},
		{"tool_required", errFindingRetestToolRequired},
		{"service_stopping", errFindingRetestServiceStopping},
	} {
		assertKoreanError(t, test.label, test.msg)
	}
}
