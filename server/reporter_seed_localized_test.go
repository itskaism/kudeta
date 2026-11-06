// SPDX-License-Identifier: AGPL-3.0-or-later
// Seeded reporter display labels stay Korean; the agent's prompt stays model-facing.

package server

import "testing"

// The reporter name/description are pure UI labels rendered through agentDTO.
// The prompt body and trigger message are model input and intentionally not
// subject to this check.
func TestReporterSeedLabelsAreKorean(t *testing.T) {
	assertKoreanError(t, "reporter_name", reporterAgentName)
	assertKoreanError(t, "reporter_description", reporterAgentDescription)
}
