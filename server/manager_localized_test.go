// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import "testing"

// SetWorkers rejects a non-positive count before touching the settings store, so an
// empty Manager exercises it without a database. The rejection must stay Korean; the
// check reuses assertKoreanError (Hangul present, no CJK ideographs).
func TestSetWorkersErrorLocalized(t *testing.T) {
	err := (&Manager{}).SetWorkers(0)
	if err == nil {
		t.Fatal("zero workers must be rejected")
	}
	assertKoreanError(t, "set_workers_nonpositive", err.Error())
}
