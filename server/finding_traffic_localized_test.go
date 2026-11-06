// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import "testing"

// TestFindingTrafficErrorsLocalized pins the Korean messages of the traffic
// handlers. Their four error paths all sit behind the finding lookup, so the
// constants themselves are asserted here (as goals_api and notify_api do).
// Offset/length validation errors and the binary placeholder of
// readEvidencePreview, plus the get_finding_traffic description, are agent
// input and intentionally stay in the original wording.
func TestFindingTrafficErrorsLocalized(t *testing.T) {
	for _, test := range []struct {
		label string
		msg   string
	}{
		{"inherited_readonly", errFindingTrafficInheritedReadonly},
		{"select_required", errFindingTrafficSelectRequired},
		{"version_required", errFindingTrafficVersionRequired},
		{"binding_ids_required", errFindingTrafficBindingIDsRequired},
	} {
		assertKoreanError(t, test.label, test.msg)
	}
}
